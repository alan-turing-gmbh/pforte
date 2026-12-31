// Package front is the door of the Pforte for the clients: the OpenAI and
// the Anthropic API, every request with the key of its client
// (Authorization: Bearer … or x-api-key).
//
// Passed on through the queue: POST /v1/chat/completions, /v1/completions,
// /v1/embeddings, /v1/responses, /v1/messages and
// /v1/messages/count_tokens. GET /v1/models lists the models without
// loading one; GET /health answers without a key. The model of a request
// is an id or an alias of the configuration; the request goes on with the
// id.
//
// Nothing of a request is stored or logged but its client, model, path,
// status, times and token counts: no bodies, no addresses.
package front

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/clients"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
	"github.com/alan-turing-gmbh/pforte/internal/upstream"
)

// Paths are passed on to the model server.
var Paths = []string{
	"/v1/chat/completions",
	"/v1/completions",
	"/v1/embeddings",
	"/v1/responses",
	"/v1/messages",
	"/v1/messages/count_tokens",
}

// what goes on besides the body; never the key of the client
var requestHeaders = []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta"}

// Front serves the door.
type Front struct {
	cfg     *config.Config
	clients *clients.Store
	sched   *sched.Scheduler
	stats   *stats.Stats
	ups     map[string]*upstream.Client
	log     *slog.Logger
	paths   map[string]bool
	now     func() time.Time
}

// New makes the door.
func New(cfg *config.Config, cs *clients.Store, s *sched.Scheduler, st *stats.Stats, log *slog.Logger) (*Front, error) {
	f := &Front{
		cfg:     cfg,
		clients: cs,
		sched:   s,
		stats:   st,
		ups:     map[string]*upstream.Client{},
		log:     log,
		paths:   map[string]bool{},
		now:     time.Now,
	}
	for _, m := range cfg.Models {
		c, err := upstream.New(m.Upstream, cfg.UpstreamTimeout.Duration)
		if err != nil {
			return nil, err
		}
		f.ups[m.ID] = c
	}
	for _, p := range Paths {
		f.paths[p] = true
	}
	return f, nil
}

// ServeHTTP answers a request at the door.
func (f *Front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/health" {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
		return
	}
	c, ok := f.authenticate(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="pforte"`)
		writeError(w, http.StatusUnauthorized, "Missing or unknown key (Pforte).", "authentication_error")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		f.models(w)
	case r.Method == http.MethodPost && f.paths[r.URL.Path]:
		f.forward(w, r, c)
	default:
		writeError(w, http.StatusNotFound, "Not found (Pforte).", "not_found_error")
	}
}

func (f *Front) authenticate(r *http.Request) (clients.Client, bool) {
	key := ""
	if auth := r.Header.Get("Authorization"); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		key = auth[7:]
	} else if k := r.Header.Get("X-Api-Key"); k != "" {
		key = k
	}
	if key == "" {
		return clients.Client{}, false
	}
	return f.clients.Authenticate(key)
}

func (f *Front) models(w http.ResponseWriter) {
	type entry struct {
		ID          string `json:"id"`
		Object      string `json:"object"`
		Type        string `json:"type"`
		Created     int64  `json:"created"`
		OwnedBy     string `json:"owned_by"`
		DisplayName string `json:"display_name"`
	}
	data := []entry{}
	for _, m := range f.cfg.Models {
		for _, name := range append([]string{m.ID}, m.Aliases...) {
			data = append(data, entry{ID: name, Object: "model", Type: "model", OwnedBy: "pforte", DisplayName: m.Name})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (f *Front) forward(w http.ResponseWriter, r *http.Request, c clients.Client) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(f.cfg.MaxBodyMB)<<20))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "Request too large (Pforte).", "request_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "Cannot read the request.", "invalid_request_error")
		return
	}
	model, body, stream, status, msg := f.resolve(body)
	if status != 0 {
		typ := "invalid_request_error"
		if status == http.StatusNotFound {
			typ = "not_found_error"
		}
		writeError(w, status, msg, typ)
		return
	}

	path := r.URL.Path
	live := stats.NewLive(path, stream)
	t := f.sched.Enqueue(sched.Request, sched.Client{
		Name: c.Name, Label: c.Label, Priority: c.Priority, MaxParallel: c.MaxParallel,
	}, model.ID, live)
	wait := f.maxWait(r)
	wctx, cancel := context.WithTimeout(r.Context(), wait)
	err = f.sched.Wait(wctx, t)
	cancel()
	queueMs := f.now().Sub(t.Since).Milliseconds()
	rec := api.Request{Client: c.Name, Model: model.ID, Path: path, Stream: stream, QueueMs: queueMs}
	if err != nil {
		switch {
		case r.Context().Err() != nil:
			rec.Status = 499 // the client gave up waiting
		case errors.Is(err, context.DeadlineExceeded):
			rec.Status = http.StatusServiceUnavailable
			msg := fmt.Sprintf("No free slot at the Pforte after %s.", wait)
			if why := (sched.ErrNotLoaded{}); errors.As(err, &why) {
				msg += " " + why.Reason
			}
			writeError(w, rec.Status, msg, "overloaded_error")
		default:
			rec.Status = http.StatusServiceUnavailable
			writeError(w, rec.Status, firstLine(err.Error()), "overloaded_error")
		}
		f.finish(rec, live)
		return
	}
	defer f.sched.Release(t)
	granted := t.GrantedAt()
	rec.QueueMs = granted.Sub(t.Since).Milliseconds()
	var broken bool
	rec.Status, broken = f.pass(w, r, model, body, live, rec.QueueMs)
	rec.DurationMs = f.now().Sub(granted).Milliseconds()
	if ft := live.FirstToken(); !ft.IsZero() {
		rec.TTFTMs = ft.Sub(granted).Milliseconds()
	}
	f.finish(rec, live)
	if broken {
		// The status is out already. Cutting the connection is the only way
		// left to tell the client that this is not the whole answer.
		panic(http.ErrAbortHandler)
	}
}

// maxWait is the queue timeout, longer when the client asks for it.
func (f *Front) maxWait(r *http.Request) time.Duration {
	wait := f.cfg.QueueTimeout.Duration
	if h := r.Header.Get("X-Pforte-Max-Wait"); h != "" {
		if secs, err := strconv.Atoi(h); err == nil && secs > 0 {
			wait = min(time.Duration(secs)*time.Second, f.cfg.MaxQueueTimeout.Duration)
		}
	}
	return wait
}

func (f *Front) finish(rec api.Request, live *stats.Live) {
	rec.At = f.now()
	rec.TokensIn, rec.TokensOut = live.Tokens()
	f.stats.Record(rec)
	f.log.Info("request", "client", rec.Client, "model", rec.Model, "path", rec.Path,
		"status", rec.Status, "waited_ms", rec.QueueMs, "took_ms", rec.DurationMs,
		"tokens_in", rec.TokensIn, "tokens_out", rec.TokensOut)
}

// resolve reads the model of a request: its configuration, the body to
// pass on (with the id for an alias) and whether the answer streams.
func (f *Front) resolve(body []byte) (*config.Model, []byte, bool, int, string) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return nil, nil, false, http.StatusBadRequest, "The body is no JSON object."
	}
	var name string
	if raw, ok := req["model"]; !ok || json.Unmarshal(raw, &name) != nil || name == "" {
		return nil, nil, false, http.StatusBadRequest, "The request names no model."
	}
	model, ok := f.cfg.Model(name)
	if !ok {
		return nil, nil, false, http.StatusNotFound,
			fmt.Sprintf("Unknown model %q (Pforte); available: %s.", name, strings.Join(f.cfg.Names(), ", "))
	}
	var stream bool
	if raw, ok := req["stream"]; ok {
		_ = json.Unmarshal(raw, &stream)
	}
	if name != model.ID {
		// only the top level is decoded again: everything below goes on
		// byte for byte
		req["model"], _ = json.Marshal(model.ID)
		body, _ = json.Marshal(req)
	}
	return model, body, stream, 0, ""
}

// pass sends the request to the model server and copies its answer back,
// chunk by chunk. When the client goes away, the model server stops too.
// broken says that the model server went away in the middle of its answer
// (the memory guard stopped it, say): the client has only a part of it.
func (f *Front) pass(w http.ResponseWriter, r *http.Request, model *config.Model, body []byte, live *stats.Live, queueMs int64) (status int, broken bool) {
	up := f.ups[model.ID]
	target := up.URL(r.URL.Path)
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Cannot make the request.", "api_error")
		return http.StatusInternalServerError, false
	}
	for _, h := range requestHeaders {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := up.HTTP.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return 499, false
		}
		f.sched.UpstreamFailed(model.ID)
		writeError(w, http.StatusBadGateway, "The model server is not reachable (Pforte): "+err.Error(), "api_error")
		return http.StatusBadGateway, false
	}
	defer resp.Body.Close()

	ctype := resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "application/json"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Pforte-Queue-Ms", strconv.FormatInt(queueMs, 10))
	h.Set("X-Pforte-Model", model.ID)
	if strings.HasPrefix(ctype, "text/event-stream") {
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
	}
	live.Begin(ctype)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			live.Observe(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				live.Finish()
				return 499, false
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			live.Finish()
			if r.Context().Err() != nil {
				return 499, false
			}
			f.sched.UpstreamFailed(model.ID)
			return http.StatusBadGateway, true
		}
	}
	live.Finish()
	if r.Context().Err() != nil {
		return 499, false
	}
	return resp.StatusCode, false
}

// firstLine leaves out what the model server wrote before it died: that is for
// the log, which has it, and not for someone who chats.
func firstLine(message string) string {
	first, rest, _ := strings.Cut(message, "\n")
	if strings.TrimSpace(rest) == "" {
		return first
	}
	return first + " (more in the log of the Pforte)"
}

// errors in the shape both APIs know: OpenAI reads error.message, Anthropic
// also type
func writeError(w http.ResponseWriter, status int, message, typ string) {
	writeJSON(w, status, map[string]any{
		"type":  "error",
		"error": map[string]string{"type": typ, "message": message},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
