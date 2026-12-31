// Package stats watches the answers going through the Pforte: it counts the
// streamed chunks while a request runs and reads the token usage at its
// end, and it adds up what each client did. It never keeps the content.
package stats

import (
	"bytes"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
)

// Live follows one answer while it is copied to the client. Observe and
// Finish are called by the copying goroutine only; the getters may be
// called by anyone.
type Live struct {
	Path   string
	Stream bool

	firstToken atomic.Int64 // unix nanoseconds, 0 until the first token
	chunks     atomic.Int64
	tokensIn   atomic.Int64
	tokensOut  atomic.Int64

	sse  bool
	line []byte
	body []byte
	now  func() time.Time
}

// keep at most this much of a JSON answer to read its usage
const maxBody = 8 << 20

// NewLive starts following a request.
func NewLive(path string, stream bool) *Live {
	return &Live{Path: path, Stream: stream, now: time.Now}
}

// Begin tells what comes: an event stream or a JSON body.
func (l *Live) Begin(contentType string) {
	l.sse = bytes.HasPrefix([]byte(contentType), []byte("text/event-stream"))
}

// Observe sees the next piece of the answer.
func (l *Live) Observe(p []byte) {
	if !l.sse {
		if len(l.body)+len(p) <= maxBody {
			l.body = append(l.body, p...)
		}
		return
	}
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if len(l.line)+len(p) <= maxBody {
				l.line = append(l.line, p...)
			}
			return
		}
		l.line = append(l.line, p[:i]...)
		l.event(l.line)
		l.line = l.line[:0]
		p = p[i+1:]
	}
}

// Finish reads the usage of a JSON answer.
func (l *Live) Finish() {
	if l.sse {
		if len(l.line) > 0 {
			l.event(l.line)
			l.line = nil
		}
		return
	}
	var body struct {
		Usage       *usage `json:"usage"`
		InputTokens int64  `json:"input_tokens"` // count_tokens
	}
	if json.Unmarshal(l.body, &body) == nil {
		if body.Usage != nil {
			l.setUsage(body.Usage)
		} else if body.InputTokens > 0 {
			l.tokensIn.Store(body.InputTokens)
		}
	}
	l.body = nil
}

type usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
}

// event is one line of the stream; only data lines count.
type event struct {
	// Anthropic
	Type    string `json:"type"`
	Message *struct {
		Usage *usage `json:"usage"`
	} `json:"message"`
	// OpenAI
	Choices []struct {
		Delta *struct {
			Content          *string         `json:"content"`
			ReasoningContent *string         `json:"reasoning_content"`
			Reasoning        *string         `json:"reasoning"`
			ToolCalls        json.RawMessage `json:"tool_calls"`
		} `json:"delta"`
		Text *string `json:"text"`
	} `json:"choices"`
	Usage *usage `json:"usage"`
	// llama.cpp ends a stream with its timings, also when the client did
	// not ask for the usage (stream_options.include_usage)
	Timings *struct {
		CacheN     int64 `json:"cache_n"`
		PromptN    int64 `json:"prompt_n"`
		PredictedN int64 `json:"predicted_n"`
	} `json:"timings"`
}

func (l *Live) event(line []byte) {
	line = bytes.TrimRight(line, "\r")
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return // [DONE]
	}
	var ev event
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	token := false
	switch ev.Type {
	case "content_block_delta":
		token = true
	case "message_start":
		if ev.Message != nil && ev.Message.Usage != nil {
			l.setUsage(ev.Message.Usage)
		}
	}
	for _, c := range ev.Choices {
		if c.Text != nil && *c.Text != "" {
			token = true
		}
		if d := c.Delta; d != nil {
			if nonEmpty(d.Content) || nonEmpty(d.ReasoningContent) || nonEmpty(d.Reasoning) ||
				(len(d.ToolCalls) > 0 && string(d.ToolCalls) != "null") {
				token = true
			}
		}
	}
	if token {
		l.chunks.Add(1)
		l.firstToken.CompareAndSwap(0, l.now().UnixNano())
	}
	switch t := ev.Timings; {
	case ev.Usage != nil:
		l.setUsage(ev.Usage)
	case t != nil:
		l.setUsage(&usage{PromptTokens: t.CacheN + t.PromptN, CompletionTokens: t.PredictedN})
	}
}

func (l *Live) setUsage(u *usage) {
	if in := max(u.PromptTokens, u.InputTokens); in > 0 {
		l.tokensIn.Store(in)
	}
	if out := max(u.CompletionTokens, u.OutputTokens); out > 0 {
		l.tokensOut.Store(out)
	}
}

func nonEmpty(s *string) bool { return s != nil && *s != "" }

// FirstToken is when the first token came, zero before.
func (l *Live) FirstToken() time.Time {
	if ns := l.firstToken.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// Chunks is the number of streamed pieces with tokens so far.
func (l *Live) Chunks() int64 { return l.chunks.Load() }

// Tokens is the usage the server reported: input and output tokens.
func (l *Live) Tokens() (in, out int64) { return l.tokensIn.Load(), l.tokensOut.Load() }

// Stats adds up the requests of every client since the start and keeps the
// latest ones.
type Stats struct {
	mu       sync.Mutex
	byClient map[string]*api.Counters
	totals   api.Counters
	recent   []api.Request
	keep     int
}

// New keeps the latest keep requests.
func New(keep int) *Stats {
	return &Stats{byClient: map[string]*api.Counters{}, keep: keep}
}

// Record adds a finished request.
func (s *Stats) Record(r api.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.byClient[r.Client]
	if c == nil {
		c = &api.Counters{}
		s.byClient[r.Client] = c
	}
	for _, x := range []*api.Counters{c, &s.totals} {
		x.Requests++
		if IsError(r.Status) {
			x.Errors++
		}
		x.TokensIn += r.TokensIn
		x.TokensOut += r.TokensOut
		x.QueueMs += r.QueueMs
		x.BusyMs += r.DurationMs
	}
	s.recent = append(s.recent, r)
	if len(s.recent) > s.keep {
		s.recent = append(s.recent[:0:0], s.recent[len(s.recent)-s.keep:]...)
	}
}

// IsError tells whether a status counts as an error: 499 means the client
// went away, which is its own business.
func IsError(status int) bool { return status >= 400 && status != 499 }

// Snapshot returns the counters per client, the totals and the latest
// requests, newest first.
func (s *Stats) Snapshot() (map[string]api.Counters, api.Counters, []api.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	by := make(map[string]api.Counters, len(s.byClient))
	for name, c := range s.byClient {
		by[name] = *c
	}
	recent := make([]api.Request, len(s.recent))
	for i, r := range s.recent {
		recent[len(s.recent)-1-i] = r
	}
	return by, s.totals, recent
}
