package front

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/clients"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
)

// noMemory never gets a model loaded.
type noMemory struct{ instant }

func (noMemory) Load(ctx context.Context, _ string, onWait func(string), wanted func() bool) error {
	onWait("Not enough memory free for Big: it needs about 90.0 GiB.")
	for wanted() && ctx.Err() == nil {
		time.Sleep(2 * time.Millisecond)
	}
	return sched.ErrCancelled
}

type instant struct{ err error }

func (i instant) Load(context.Context, string, func(string), func() bool) error { return i.err }
func (instant) Stop(context.Context, string) error                              { return nil }

// fakeUpstream records what reached the model server.
type fakeUpstream struct {
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	paths   []string
	hold    chan struct{}
}

func (u *fakeUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	u.mu.Lock()
	u.bodies = append(u.bodies, body)
	u.headers = append(u.headers, r.Header.Clone())
	u.paths = append(u.paths, r.URL.RequestURI())
	hold := u.hold
	u.mu.Unlock()
	if hold != nil {
		<-hold
	}
	switch {
	case r.URL.Path == "/v1/messages" && body["stream"] == true:
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hal"}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}`,
			`{"type":"message_delta","usage":{"output_tokens":2}}`,
		} {
			fmt.Fprintf(w, "event: x\ndata: %s\n\n", ev)
			w.(http.Flusher).Flush()
		}
	case body["stream"] == true:
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`{"choices":[{"delta":{"role":"assistant"}}]}`,
			`{"choices":[{"delta":{"reasoning_content":"hm"}}]}`,
			`{"choices":[{"delta":{"content":"Hi"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", ev)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	default:
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"Hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	}
}

type door struct {
	url   string
	key   string
	up    *fakeUpstream
	sched *sched.Scheduler
	stats *stats.Stats
}

func newDoor(t *testing.T, extra string, life sched.Lifecycle) *door {
	t.Helper()
	up := &fakeUpstream{}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return newDoorFor(t, srv.URL, up, extra, life)
}

func newDoorFor(t *testing.T, upURL string, up *fakeUpstream, extra string, life sched.Lifecycle) *door {
	t.Helper()
	cfg, err := config.Parse(fmt.Sprintf(`
state_dir = %q
%s
[[models]]
id = "big-model"
aliases = ["big"]
upstream = %q
slots = 1
start = ["true"]
stop = ["true"]
`, t.TempDir(), extra, upURL))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := clients.Open(filepath.Join(t.TempDir(), "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := cs.Create("editor", "Editor", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := sched.New(life, sched.Options{Slots: func(string) int { return 1 }, Logger: log})
	t.Cleanup(s.Close)
	st := stats.New(10)
	f, err := New(cfg, cs, s, st, log)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &door{url: srv.URL, key: key, up: up, sched: s, stats: st}
}

func (d *door) post(t *testing.T, path, body string, headers ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, d.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.key)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHealthNeedsNoKeyButEverythingElseDoes(t *testing.T) {
	d := newDoor(t, "", instant{})
	resp, err := http.Get(d.url + "/health")
	if err != nil || resp.StatusCode != 200 || readAll(t, resp) != "ok" {
		t.Fatalf("health: %v %v", resp, err)
	}
	for _, auth := range []string{"", "Bearer pf_wrong", "Basic abc"} {
		req, _ := http.NewRequest(http.MethodGet, d.url+"/v1/models", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, resp)
		if resp.StatusCode != 401 || !strings.Contains(body, "authentication_error") {
			t.Fatalf("%q: %d %s", auth, resp.StatusCode, body)
		}
	}
	// unknown paths do not tell anything without a key either
	resp, _ = http.Get(d.url + "/admin")
	if resp.StatusCode != 401 {
		t.Fatalf("unknown path without key: %d", resp.StatusCode)
	}
}

func TestModelsListsIdsAndAliases(t *testing.T) {
	d := newDoor(t, "", instant{})
	req, _ := http.NewRequest(http.MethodGet, d.url+"/v1/models", nil)
	req.Header.Set("X-Api-Key", d.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Data []struct{ ID, DisplayName string } `json:"data"`
	}
	if err := json.Unmarshal([]byte(readAll(t, resp)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 2 || out.Data[0].ID != "big-model" || out.Data[1].ID != "big" {
		t.Fatalf("models = %+v", out.Data)
	}
}

func TestForwardsWithTheIdAndWithoutTheKey(t *testing.T) {
	d := newDoor(t, "", instant{})
	resp := d.post(t, "/v1/messages?beta=true", `{"model":"big","max_tokens":5,"messages":[{"role":"user","content":"x"}],"metadata":{"z":1,"a":2}}`,
		"Anthropic-Version", "2023-06-01", "User-Agent", "secret-agent")
	body := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(body, `"Hi"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Pforte-Queue-Ms") == "" || resp.Header.Get("X-Pforte-Model") != "big-model" {
		t.Fatalf("headers = %v", resp.Header)
	}
	d.up.mu.Lock()
	defer d.up.mu.Unlock()
	if d.up.bodies[0]["model"] != "big-model" {
		t.Fatalf("model = %v", d.up.bodies[0]["model"])
	}
	h := d.up.headers[0]
	if h.Get("Authorization") != "" || h.Get("X-Api-Key") != "" || h.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("upstream headers = %v", h)
	}
	if strings.Contains(h.Get("User-Agent"), "secret-agent") {
		t.Fatal("user agent passed on")
	}
	if d.up.paths[0] != "/v1/messages?beta=true" {
		t.Fatalf("path = %s", d.up.paths[0])
	}
	_, _, recent := d.stats.Snapshot()
	if len(recent) != 1 || recent[0].Status != 200 || recent[0].TokensIn != 5 || recent[0].TokensOut != 1 || recent[0].Client != "editor" {
		t.Fatalf("recent = %+v", recent)
	}
}

func TestStreamsAndCountsTokens(t *testing.T) {
	d := newDoor(t, "", instant{})
	resp := d.post(t, "/v1/chat/completions", `{"model":"big-model","stream":true,"messages":[]}`)
	body := readAll(t, resp)
	if resp.Header.Get("Content-Type") != "text/event-stream" || !strings.Contains(body, "[DONE]") {
		t.Fatalf("%v %s", resp.Header, body)
	}
	resp = d.post(t, "/v1/messages", `{"model":"big","stream":true,"messages":[]}`)
	readAll(t, resp)
	_, totals, recent := d.stats.Snapshot()
	if totals.Requests != 2 || totals.TokensIn != 19 || totals.TokensOut != 5 {
		t.Fatalf("totals = %+v", totals)
	}
	for _, r := range recent {
		if !r.Stream || r.TTFTMs < 0 {
			t.Fatalf("recent = %+v", r)
		}
	}
}

func TestBadRequests(t *testing.T) {
	d := newDoor(t, "max_body_mb = 1", instant{})
	cases := []struct {
		body   string
		status int
		text   string
	}{
		{`[1,2]`, 400, "no JSON object"},
		{`{"messages":[]}`, 400, "names no model"},
		{`{"model":"tiny"}`, 404, "available: big-model, big"},
		{`{"model":"big","pad":"` + strings.Repeat("x", 2<<20) + `"}`, 413, "too large"},
	}
	for _, c := range cases {
		resp := d.post(t, "/v1/chat/completions", c.body)
		body := readAll(t, resp)
		if resp.StatusCode != c.status || !strings.Contains(body, c.text) {
			t.Fatalf("%.30s: %d %s", c.body, resp.StatusCode, body)
		}
	}
}

func TestUnreachableModelServer(t *testing.T) {
	d := newDoorFor(t, "http://127.0.0.1:1", &fakeUpstream{}, "", instant{})
	resp := d.post(t, "/v1/chat/completions", `{"model":"big"}`)
	body := readAll(t, resp)
	if resp.StatusCode != 502 || !strings.Contains(body, "not reachable") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if st := d.sched.Status(); st.Model == nil || st.Model.State != "unverified" {
		t.Fatalf("model = %+v", st.Model)
	}
}

// A model server that dies in the middle of its answer must not leave the
// client with a part that looks like the whole.
func TestModelServerDiesMidAnswer(t *testing.T) {
	answers := map[string]struct {
		body  string
		write func(w http.ResponseWriter)
	}{
		"stream": {`{"model":"big","stream":true}`, func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hal\"}}]}\n\n")
		}},
		"whole": {`{"model":"big"}`, func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "500")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Hal`)
		}},
	}
	for name, a := range answers {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a.write(w)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}))
			t.Cleanup(srv.Close)
			d := newDoorFor(t, srv.URL, nil, "", instant{})
			resp := d.post(t, "/v1/chat/completions", a.body)
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err == nil || !strings.Contains(string(got), "Hal") {
				t.Fatalf("err = %v, got %q", err, got)
			}
			_, totals, recent := d.stats.Snapshot()
			if totals.Errors != 1 || len(recent) != 1 || recent[0].Status != 502 {
				t.Fatalf("totals = %+v, recent = %+v", totals, recent)
			}
			// the slot is free again and the model is checked before its next use
			if st := d.sched.Status(); len(st.Running) != 0 || st.Model == nil || st.Model.State != "unverified" {
				t.Fatalf("status = %+v", st)
			}
		})
	}
}

func TestQueueTimeoutAndLoadFailure(t *testing.T) {
	d := newDoor(t, `queue_timeout = "50ms"`, instant{})
	hold := make(chan struct{})
	d.up.mu.Lock()
	d.up.hold = hold
	d.up.mu.Unlock()
	first := make(chan int)
	go func() {
		resp := d.post(t, "/v1/chat/completions", `{"model":"big"}`)
		readAll(t, resp)
		first <- resp.StatusCode
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(d.sched.Status().Running) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	resp := d.post(t, "/v1/chat/completions", `{"model":"big"}`)
	body := readAll(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, "No free slot") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	close(hold)
	if status := <-first; status != 200 {
		t.Fatalf("first = %d", status)
	}

	// a model that finds no memory: the client hears that, not only that it waited
	short := newDoor(t, `queue_timeout = "50ms"`, noMemory{})
	resp = short.post(t, "/v1/chat/completions", `{"model":"big"}`)
	body = readAll(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, `"No free slot at the Pforte after 50ms. Not enough memory free for Big: it needs about 90.0 GiB."`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}

	failing := newDoor(t, "", instant{err: errors.New("the GPU is gone")})
	resp = failing.post(t, "/v1/chat/completions", `{"model":"big"}`)
	body = readAll(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, `"the GPU is gone"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}

	// what the model server wrote before it died is for the log, not for a chat
	failing = newDoor(t, "", instant{err: errors.New("Big did not get ready: the server exited\nlibggml.so(+0x182e6)\nterminate called")})
	resp = failing.post(t, "/v1/chat/completions", `{"model":"big"}`)
	body = readAll(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, `"Big did not get ready: the server exited (more in the log of the Pforte)"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
