package top

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
)

func sample(now time.Time) *api.Status {
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	later := now.Add(27 * time.Minute)
	return &api.Status{
		Version: "0.1.0", Listen: "0.0.0.0:7810", StartedAt: now.Add(-3 * time.Hour),
		Model:      &api.ModelState{ID: "big-model-3.8-next", State: "ready", Since: now.Add(-2 * time.Hour)},
		Slots:      2,
		IdleStopAt: &later,
		Running: []api.Ticket{
			{Client: "editor", Priority: 20, Model: "big-model-3.8-next", Path: "/v1/chat/completions", Stream: true,
				GrantedAt: ago(12 * time.Second), FirstTokenAt: ago(10 * time.Second), Chunks: 450, TokensIn: 0},
			{Client: "bench", Priority: 10, Model: "big-model-3.8-next", Path: "/v1/messages", Stream: true, GrantedAt: ago(3 * time.Second)},
		},
		Waiting: []api.Ticket{{Client: "agent", Priority: 20, Kind: "request", Model: "big-model-3.8-next", Since: now.Add(-4 * time.Second),
			Reason: "All 2 slots are busy (Bench, Editor)."}},
		Leases: []api.Ticket{{Client: "bench", Priority: 10, Model: "big-model-3.8-next", GrantedAt: ago(time.Hour)}},
		Clients: []api.Client{
			{Name: "editor", Label: "Editor on a laptop", Priority: 20, MaxParallel: 1, Active: true, Running: 1, LastUsedAt: ago(3 * time.Second),
				Stats: api.Counters{Requests: 312, TokensIn: 1_200_000, TokensOut: 88_000, QueueMs: 312 * 400}},
			{Name: "old", Label: "Old laptop", Priority: 5, MaxParallel: 1, Active: false},
			{Name: "agent", Label: "Coding agent", Priority: 20, MaxParallel: 1, Active: true, LastUsedAt: ago(51 * time.Minute)},
		},
		Recent: []api.Request{{At: now.Add(-5 * time.Second), Client: "agent", Model: "big-model-3.8-next", Path: "/v1/messages", Status: 200, DurationMs: 11722, TTFTMs: 900, TokensIn: 3201, TokensOut: 812},
			{At: now.Add(-9 * time.Second), Client: "editor", Model: "big-model-3.8-next", Path: "/v1/chat/completions", Status: 503, QueueMs: 600000}},
		Totals: api.Counters{Requests: 1234, Errors: 5},
		Memory: &api.Memory{RAMTotal: 121 << 30, RAMAvailable: 30 << 30, GPU: true, GTTTotal: 96 << 30, GTTUsed: 85 << 30, VRAMTotal: 2 << 30, VRAMUsed: 1 << 29},
	}
}

func TestRenderShowsEverything(t *testing.T) {
	now := time.Date(2026, 12, 19, 18, 42, 7, 0, time.Local)
	lines := Render(sample(now), nil, 130, 50, now, false, Style{})
	if len(lines) != 50 {
		t.Fatalf("%d lines", len(lines))
	}
	screen := strings.Join(lines, "\n")
	for _, want := range []string{
		"pforte 0.1.0 · 0.0.0.0:7810 · up 3h00m", "18:42:07",
		"● big-model-3.8-next  ready for 2h00m · stops when idle in 27m00s",
		"91.0/121.0 GiB used · 30.0 free", "85.0/96.0 GiB used",
		"2/2 slots busy · 1 waiting · 1 lease · 1,234 requests · 5 errors · ~45 tok/s",
		"generating", "prefill", "~450", "chat/completions",
		"All 2 slots are busy (Bench, Editor).",
		"held 1h00m",
		"1.2M", "88.0k", "400ms", "3.0s ago", "Old laptop (locked)", "51m00s ago",
		"11.7s", "3,201", "503", "10m00s",
		"q quit · p pause",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("missing %q in\n%s", want, screen)
		}
	}
	for i, l := range lines {
		if n := visibleLen(l); n > 130 {
			t.Fatalf("line %d is %d wide: %q", i, n, l)
		}
	}
}

func TestRenderShowsForWhomAModelIsKept(t *testing.T) {
	now := time.Now()
	until := now.Add(130 * time.Second)
	st := sample(now)
	st.IdleStopAt = nil
	st.Model.LingersUntil, st.Model.LingersFor = &until, "Chat"
	if screen := strings.Join(Render(st, nil, 130, 40, now, false, Style{}), "\n"); !strings.Contains(screen, "kept another 2m10s for Chat") {
		t.Fatalf("screen =\n%s", screen)
	}
}

func TestRenderFitsSmallScreensAndShowsErrors(t *testing.T) {
	now := time.Now()
	lines := Render(sample(now), errors.New("connection refused"), 60, 12, now, true, Style{Color: true})
	if len(lines) != 12 {
		t.Fatalf("%d lines", len(lines))
	}
	if !strings.Contains(lines[0], "PAUSED") || !strings.Contains(lines[1], "connection refused") {
		t.Fatalf("head = %q / %q", lines[0], lines[1])
	}
	for i, l := range lines {
		if n := visibleLen(l); n > 60 {
			t.Fatalf("line %d is %d wide", i, n)
		}
	}
	loading := &api.Status{Loading: &api.Loading{Model: "big", Since: now.Add(-time.Minute), Reason: "Not enough memory free for Big: it needs about 84.5 GiB."}}
	screen := strings.Join(Render(loading, nil, 80, 20, now, false, Style{}), "\n")
	if !strings.Contains(screen, "◌ big  loading for 1m00s") || !strings.Contains(screen, "Not enough memory free") {
		t.Fatalf("loading screen:\n%s", screen)
	}
}

func TestFormats(t *testing.T) {
	cases := map[string]string{
		dur(4200 * time.Millisecond): "4.2s", dur(185 * time.Second): "3m05s", dur(125 * time.Minute): "2h05m",
		dur(76 * time.Hour): "3d04h", num(1234567): "1,234,567", num(12): "12", short(88_000): "88.0k",
		short(999): "999", durMs(400): "400ms",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
