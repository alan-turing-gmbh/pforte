package stats

import "testing"

func follow(lines ...string) *Live {
	l := NewLive("/v1/chat/completions", true)
	l.Begin("text/event-stream; charset=utf-8")
	for _, s := range lines {
		l.Observe([]byte("data: " + s + "\n\n"))
	}
	l.Finish()
	return l
}

// llama.cpp sends its timings with the last chunk; the usage only when the
// client asked for it.
func TestTokensOfAStream(t *testing.T) {
	const (
		text    = `{"choices":[{"delta":{"content":"Hi"}}]}`
		timings = `{"choices":[{"finish_reason":"stop","delta":{}}],"timings":{"cache_n":6,"prompt_n":8,"predicted_n":16,"predicted_ms":286.4}}`
		usage   = `{"choices":[],"usage":{"prompt_tokens":14,"completion_tokens":17},"timings":{"cache_n":1,"prompt_n":1,"predicted_n":1}}`
	)
	cases := map[string]struct {
		lines   []string
		in, out int64
	}{
		"timings alone":   {[]string{text, timings, "[DONE]"}, 14, 16},
		"the usage wins":  {[]string{text, timings, usage, "[DONE]"}, 14, 17},
		"neither of them": {[]string{text, "[DONE]"}, 0, 0},
	}
	for name, c := range cases {
		l := follow(c.lines...)
		if in, out := l.Tokens(); in != c.in || out != c.out || l.Chunks() != 1 {
			t.Errorf("%s: %d in, %d out, %d chunks", name, in, out, l.Chunks())
		}
	}
}
