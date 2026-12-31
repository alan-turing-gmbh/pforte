package sched

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// gate loads a model when the test opens it.
type gate chan struct{}

func (g gate) Load(ctx context.Context, _ string, _ func(string), _ func() bool) error {
	select {
	case <-g:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (gate) Stop(context.Context, string) error { return nil }

// replay plays the steps on the queue of the website and prints what it shows.
const replay = `
const { Queue } = await import(process.argv[1])
let raw = ''
for await (const part of process.stdin) raw += part
for (const { slots, steps } of JSON.parse(raw)) {
  const q = new Queue({ model: null, slots, names: { x: 'X', y: 'Y', z: 'Z' } }), all = {}
  for (const { op, id, client, model } of steps) {
    if (op === 'ask') { const t = q.ask(client, model); all[t.id] = t }
    if (op === 'done') q.done(all[id])
    if (op === 'loaded') q.loaded()
    console.log([q.loading ?? '', q.model ?? '', q.running.map((t) => t.id).sort((a, b) => a - b).join(), ...q.line().map((t) => t.id + ' ' + q.why(t))].join('|'))
  }
}`

// The website shows a queue "by the real rules" (site/queue.js): it must do and
// say the same as the scheduler. Needs a node that starts; without it the test
// is skipped.
func TestTheWebsiteQueuesTheSame(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	if err := exec.Command(node, "--version").Run(); err != nil {
		t.Skip("node does not start:", err) // e.g. a version manager without a version
	}
	page, err := filepath.Abs("../../site/queue.js")
	if err != nil {
		t.Fatal(err)
	}
	type who struct {
		Name     string `json:"name"`
		Label    string `json:"label"`
		Priority int    `json:"priority"`
		Slots    int    `json:"slots"`
	}
	type step struct {
		Op     string `json:"op"`
		ID     uint64 `json:"id"`
		Client who    `json:"client"`
		Model  string `json:"model"`
	}
	type scenario struct {
		Slots int    `json:"slots"`
		Steps []step `json:"steps"`
	}
	rnd := rand.New(rand.NewPCG(2026, 12))
	var scenarios []scenario
	var want []string
	for range 100 {
		sc := scenario{Slots: 1 + rnd.IntN(3)}
		people := []who{{"editor", "Editor", 20, 1}, {"agent", "Agent", 15, 1}, {"chat", "Chat", 15, 1}, {"bench", "Benchmark", 10, 1}}
		for i := range people {
			people[i].Slots += rnd.IntN(3)
		}
		g := make(gate)
		s := New(g, Options{
			Slots:  func(string) int { return sc.Slots },
			Name:   func(m string) string { return map[string]string{"x": "X", "y": "Y", "z": "Z"}[m] },
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		tickets := map[uint64]*Ticket{}
		for range 40 {
			st, now, dice := step{Op: "ask"}, s.Status(), rnd.IntN(10)
			switch {
			case now.Loading != nil && dice < 4:
				st.Op = "loaded"
				g <- struct{}{}
				eventually(t, "the model", func() bool {
					x := s.Status() // it may load the next one at once
					return x.Loading == nil || x.Loading.Model != now.Loading.Model
				})
			case len(now.Running) > 0 && dice < 6:
				st.Op, st.ID = "done", now.Running[rnd.IntN(len(now.Running))].ID
				s.Release(tickets[st.ID])
			default:
				st.Client, st.Model = people[rnd.IntN(4)], []string{"x", "x", "x", "y", "z"}[rnd.IntN(5)]
				tk := s.Enqueue(Request, Client{st.Client.Name, st.Client.Label, st.Client.Priority, st.Client.Slots}, st.Model, nil)
				tickets[tk.ID] = tk
			}
			sc.Steps = append(sc.Steps, st)
			now = s.Status()
			line := "|"
			if now.Loading != nil {
				line = now.Loading.Model + "|"
			}
			if now.Model != nil {
				line += now.Model.ID
			}
			line += "|"
			for i, r := range now.Running {
				if i > 0 {
					line += ","
				}
				line += fmt.Sprint(r.ID)
			}
			for _, w := range now.Waiting {
				line += fmt.Sprintf("|%d %s", w.ID, w.Reason)
			}
			want = append(want, line)
		}
		s.Close()
		scenarios = append(scenarios, sc)
	}
	in, err := json.Marshal(scenarios)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--input-type=module", "-e", replay, "file://"+page)
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if len(got) != len(want) {
		t.Fatalf("%d steps, want %d: %s", len(got), len(want), got[0])
	}
	for i := range want {
		if string(got[i]) != want[i] {
			t.Fatalf("step %d\n website %s\n Pforte  %s", i, got[i], want[i])
		}
	}
}
