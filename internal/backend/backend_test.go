package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/memory"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
)

// fakeProbe returns what the test sets.
type fakeProbe struct {
	mu  sync.Mutex
	r   memory.Reading
	err error
}

func (p *fakeProbe) Read() (memory.Reading, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.r, p.err
}

func (p *fakeProbe) set(r memory.Reading) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.r = r
}

const gib = memory.GiB

// plenty of memory: 100 GiB available
var roomy = memory.Reading{RAMTotal: 128 * gib, RAMAvailable: 100 * gib}

type rig struct {
	dir     string
	m       *Manager
	probe   *fakeProbe
	warmups atomic.Int32
	// the next warm-up kills the server of the model
	dieInWarmup atomic.Bool
}

// newRig makes models a and b whose start and stop scripts touch and
// remove marker files that a fake server reads for its readiness.
func newRig(t *testing.T, extra string) *rig {
	t.Helper()
	r := &rig{dir: t.TempDir(), probe: &fakeProbe{r: roomy}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		model, rest, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
		switch rest {
		case "health":
			if _, err := os.Stat(filepath.Join(r.dir, "up-"+model)); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "v1/chat/completions":
			r.warmups.Add(1)
			if r.dieInWarmup.CompareAndSwap(true, false) {
				os.Remove(filepath.Join(r.dir, "up-"+model))
				panic(http.ErrAbortHandler) // the connection breaks off
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("RIG", r.dir)
	model := func(id string) string {
		return fmt.Sprintf(`
[[models]]
id = %[1]q
upstream = "%[2]s/%[1]s"
needs_gb = 50
start = ["sh", "-c", "echo start-%[1]s >> $RIG/log; touch $RIG/up-%[1]s"]
stop = ["sh", "-c", "echo stop-%[1]s >> $RIG/log; rm -f $RIG/up-%[1]s"]
alive = ["sh", "-c", "test -f $RIG/up-%[1]s"]
logs = ["sh", "-c", "echo 'server log of %[1]s'"]
warmup = true
start_timeout = "2s"
%[3]s
`, id, srv.URL, extra)
	}
	cfg, err := config.Parse(fmt.Sprintf("state_dir = %q\n[memory]\nwait = \"1s\"\nguard_gb = 6\nguard_interval = \"10ms\"\n", r.dir) + model("a") + model("b"))
	if err != nil {
		t.Fatal(err)
	}
	r.m, err = New(cfg, r.probe, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.m.PollMemory, r.m.PollReady, r.m.AliveEvery = 5*time.Millisecond, 5*time.Millisecond, 10*time.Millisecond
	return r
}

func (r *rig) log(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

func always() bool { return true }

func TestLoadStartsWarmsUpAndReuses(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	if err := r.m.Load(ctx, "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	// a leftover goes first: the stop command runs before every start
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a" {
		t.Fatalf("log = %s", got)
	}
	if r.warmups.Load() != 1 {
		t.Fatalf("warm-ups = %d", r.warmups.Load())
	}
	if cur := r.m.current(); cur == nil || cur.Model != "a" {
		t.Fatalf("loaded.json = %+v", cur)
	}
	if err := r.m.Load(ctx, "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a" {
		t.Fatalf("started again: %s", got)
	}
}

func TestLoadStopsAnotherModelFirst(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	if err := r.m.Load(ctx, "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Load(ctx, "b", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a stop-b start-b" {
		t.Fatalf("log = %s", got)
	}
}

func TestLoadWaitsForMemory(t *testing.T) {
	r := newRig(t, "")
	r.probe.set(memory.Reading{RAMTotal: 128 * gib, RAMAvailable: 40 * gib})
	var reasons []string
	var mu sync.Mutex
	onWait := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		reasons = append(reasons, s)
	}
	// nobody wants it after a while
	var asked atomic.Int32
	err := r.m.Load(context.Background(), "a", onWait, func() bool { return asked.Add(1) < 3 })
	if !errors.Is(err, sched.ErrCancelled) {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	if len(reasons) < 2 || !strings.Contains(reasons[0], "Not enough memory free for a") || reasons[len(reasons)-1] != "" {
		t.Fatalf("reasons = %q", reasons)
	}
	mu.Unlock()
	if len(r.log(t)) != 0 {
		t.Fatalf("started anyway: %v", r.log(t))
	}

	// the memory frees up while it waits
	go func() {
		time.Sleep(30 * time.Millisecond)
		r.probe.set(roomy)
	}()
	if err := r.m.Load(context.Background(), "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
}

func TestNoticesSoonThatNobodyWaitsForTheMemory(t *testing.T) {
	r := newRig(t, "")
	r.m.PollMemory = time.Minute
	r.probe.set(memory.Reading{RAMTotal: 128 * gib, RAMAvailable: 10 * gib})
	r.m.cfg.Memory.Wait.Duration = time.Hour
	start := time.Now()
	err := r.m.Load(context.Background(), "a", func(string) {}, func() bool { return time.Since(start) < 30*time.Millisecond })
	if !errors.Is(err, sched.ErrCancelled) || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestLoadGivesUpAfterTheWait(t *testing.T) {
	r := newRig(t, "")
	r.probe.set(memory.Reading{RAMTotal: 128 * gib, RAMAvailable: 10 * gib})
	err := r.m.Load(context.Background(), "a", func(string) {}, always)
	if err == nil || !strings.Contains(err.Error(), "Waited 1s") {
		t.Fatalf("err = %v", err)
	}
}

func TestFailedStartShowsTheLogsAndCleansUp(t *testing.T) {
	// the start command succeeds, but the server dies at once
	r := newRig(t, "")
	r.m.cfg.Models[0].Start = []string{"sh", "-c", "echo start-a >> " + r.dir + "/log"}
	err := r.m.Load(context.Background(), "a", func(string) {}, always)
	if err == nil || !strings.Contains(err.Error(), "not running any more") || !strings.Contains(err.Error(), "server log of a") {
		t.Fatalf("err = %v", err)
	}
	// it dies twice: a second try, not a third
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a stop-a start-a stop-a" {
		t.Fatalf("log = %s", got)
	}
	if r.m.current() != nil {
		t.Fatal("loaded.json left")
	}
}

// dieOnce makes the server of a die while it starts, the first time only.
func (r *rig) dieOnce() {
	r.m.cfg.Models[0].Start = []string{"sh", "-c", "echo start-a >> $RIG/log; if test -f $RIG/died; then touch $RIG/up-a; else touch $RIG/died; fi"}
}

func TestAServerThatDiesWhileItStartsGetsASecondTry(t *testing.T) {
	r := newRig(t, "")
	r.dieOnce()
	if err := r.m.Load(context.Background(), "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a stop-a start-a" {
		t.Fatalf("log = %s", got)
	}
	if cur := r.m.current(); cur == nil || cur.Model != "a" {
		t.Fatalf("loaded.json = %+v", cur)
	}
}

func TestAServerThatDiesInTheWarmUpGetsASecondTry(t *testing.T) {
	r := newRig(t, "")
	r.dieInWarmup.Store(true)
	if err := r.m.Load(context.Background(), "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a stop-a start-a" {
		t.Fatalf("log = %s", got)
	}
}

func TestNoSecondTryWhenNobodyWaitsAnyMore(t *testing.T) {
	r := newRig(t, "")
	r.dieOnce()
	err := r.m.Load(context.Background(), "a", func(string) {}, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "not running any more") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a" {
		t.Fatalf("log = %s", got)
	}
}

func TestNoSecondTryForAServerThatNeverGetsReady(t *testing.T) {
	// it runs, but does not answer: that took the whole start_timeout
	r := newRig(t, "")
	r.m.cfg.Models[0].Start = []string{"sh", "-c", "echo start-a >> $RIG/log"}
	r.m.cfg.Models[0].Alive = []string{"true"}
	r.m.cfg.Models[0].StartTimeout.Duration = 60 * time.Millisecond
	err := r.m.Load(context.Background(), "a", func(string) {}, always)
	if err == nil || !strings.Contains(err.Error(), "not ready after 60ms") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a" {
		t.Fatalf("log = %s", got)
	}
}

func TestNoSecondTryWhenTheStartCommandFails(t *testing.T) {
	r := newRig(t, "")
	r.m.cfg.Models[0].Start = []string{"sh", "-c", "echo start-a >> $RIG/log; exit 1"}
	err := r.m.Load(context.Background(), "a", func(string) {}, always)
	if err == nil || !strings.Contains(err.Error(), "the start command of a failed") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(r.log(t), " "); got != "stop-a start-a stop-a" {
		t.Fatalf("log = %s", got)
	}
}

func TestServerRunByThePforte(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if _, err := os.Stat(filepath.Join(dir, "up")); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	cfg, err := config.Parse(fmt.Sprintf(`
state_dir = %q
[[models]]
id = "c"
upstream = %q
cmd = ["sh", "-c", "touch %s/up; exec sleep 30"]
stop_timeout = "2s"
`, dir, srv.URL, dir))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	m.PollReady = 5 * time.Millisecond
	gone := make(chan string, 1)
	m.Gone = func(model, _ string) { gone <- model }
	if err := m.Load(context.Background(), "c", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	pid := m.proc.Process.Pid
	m.mu.Unlock()
	if err := m.Stop(context.Background(), "c"); err != nil {
		t.Fatal(err)
	}
	if !m.procExited("c") {
		t.Fatal("process still running")
	}
	_ = os.Remove(filepath.Join(dir, "up"))
	select {
	case model := <-gone:
		t.Fatalf("a stop reported as gone: %s", model)
	default:
	}

	// a server that ends by itself is reported
	if err := m.Load(context.Background(), "c", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	newPid := m.proc.Process.Pid
	m.mu.Unlock()
	if newPid == pid {
		t.Fatal("same process")
	}
	_ = m.proc.Process.Kill()
	select {
	case model := <-gone:
		if model != "c" {
			t.Fatalf("gone = %s", model)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exit not reported")
	}
}

// A server started by hand, or left by a Pforte that was killed, sits at the
// address: ours could not bind there, and the other one would pass for it.
func TestAnotherServerAtTheAddress(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	cfg, err := config.Parse(fmt.Sprintf(`
state_dir = %q
[[models]]
id = "c"
upstream = %q
cmd = ["touch", "%s/started"]
`, dir, srv.URL, dir))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	m.PollReady = time.Millisecond
	err = m.Load(context.Background(), "c", func(string) {}, always)
	if err == nil || err.Error() != "c did not start: another server already answers at "+srv.URL+"; stop that one or give the model another address" {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Fatal("started anyway")
	}
}

func TestAdoptsOnlyAServerThatAnswers(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	if err := r.m.Load(ctx, "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	if id, ok := r.m.Adopted(ctx); !ok || id != "a" {
		t.Fatalf("adopted = %q %v", id, ok)
	}
	// the server died meanwhile: it is cleaned up, not adopted
	os.Remove(filepath.Join(r.dir, "up-a"))
	if id, ok := r.m.Adopted(ctx); ok {
		t.Fatalf("adopted %s", id)
	}
	if r.m.current() != nil {
		t.Fatal("loaded.json left")
	}
	if got := r.log(t); got[len(got)-1] != "stop-a" {
		t.Fatalf("log = %v", got)
	}
}

func TestGuardStopsTheModelWhenTheRAMRunsShort(t *testing.T) {
	r := newRig(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := r.m.Load(ctx, "a", func(string) {}, always); err != nil {
		t.Fatal(err)
	}
	reasons := make(chan string, 1)
	go r.m.Guard(ctx, func() bool { return true }, func(reason string) { reasons <- reason })
	time.Sleep(30 * time.Millisecond)
	select {
	case reason := <-reasons:
		t.Fatalf("stopped with enough memory: %s", reason)
	default:
	}
	r.probe.set(memory.Reading{RAMTotal: 128 * gib, RAMAvailable: 5 * gib})
	select {
	case reason := <-reasons:
		if !strings.Contains(reason, "The RAM ran short (5.0 GiB free); the Pforte stopped a") {
			t.Fatalf("reason = %s", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the guard did nothing")
	}
	if ev := r.m.LastEviction(); ev == nil || ev.Model != "a" || ev.AvailableBytes != 5*gib {
		t.Fatalf("eviction = %+v", ev)
	}
	if r.m.current() != nil {
		t.Fatal("still loaded")
	}
}
