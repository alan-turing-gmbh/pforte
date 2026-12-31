package sched

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLife loads at once unless told otherwise.
type fakeLife struct {
	mu     sync.Mutex
	loads  []string
	stops  []string
	block  chan struct{}
	err    error
	onLoad func(onWait func(string), wanted func() bool) error
}

func (f *fakeLife) Load(ctx context.Context, model string, onWait func(string), wanted func() bool) error {
	f.mu.Lock()
	f.loads = append(f.loads, model)
	fn, block, err := f.onLoad, f.block, f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(onWait, wanted)
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeLife) Stop(_ context.Context, model string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, model)
	return nil
}

func (f *fakeLife) Loads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.loads)
}

func (f *fakeLife) Stops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stops)
}

func newSched(t *testing.T, life Lifecycle, idle time.Duration) *Scheduler {
	t.Helper()
	s := New(life, Options{
		IdleStop: idle,
		Slots:    func(string) int { return 2 },
		Known:    func(m string) bool { return m != "unknown" },
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(s.Close)
	return s
}

func client(name string, prio, maxParallel int) Client {
	return Client{Name: name, Label: strings.ToUpper(name[:1]) + name[1:], Priority: prio, MaxParallel: maxParallel}
}

func granted(t *testing.T, s *Scheduler, tk *Ticket) {
	t.Helper()
	select {
	case <-tk.done:
		if tk.err != nil {
			t.Fatalf("ticket %d of %s failed: %v", tk.ID, tk.Client.Name, tk.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ticket %d of %s not granted: %s", tk.ID, tk.Client.Name, s.Why(tk))
	}
}

func waits(t *testing.T, tk *Ticket) {
	t.Helper()
	select {
	case <-tk.done:
		t.Fatalf("ticket %d of %s should wait (err %v)", tk.ID, tk.Client.Name, tk.err)
	case <-time.After(30 * time.Millisecond):
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// loaded makes model x ready and returns with nothing running.
func loadX(t *testing.T, s *Scheduler) {
	t.Helper()
	tk := s.Enqueue(Request, client("setup", 0, 1), "x", nil)
	granted(t, s, tk)
	s.Release(tk)
}

func TestFirstRequestLoadsTheModel(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	tk := s.Enqueue(Request, client("editor", 20, 1), "x", nil)
	granted(t, s, tk)
	if got := life.Loads(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("loads = %v", got)
	}
	st := s.Status()
	if st.Model == nil || st.Model.ID != "x" || st.Model.State != "ready" || len(st.Running) != 1 {
		t.Fatalf("status = %+v", st)
	}
	if tk.GrantedAt().IsZero() {
		t.Fatal("no grant time")
	}
}

func TestHigherPriorityFirstThenArrival(t *testing.T) {
	s := newSched(t, &fakeLife{}, 0)
	loadX(t, s)
	busy := client("busy", 10, 2)
	a1 := s.Enqueue(Request, busy, "x", nil)
	a2 := s.Enqueue(Request, busy, "x", nil)
	granted(t, s, a1)
	granted(t, s, a2)

	low := s.Enqueue(Request, client("low", 10, 1), "x", nil)
	high1 := s.Enqueue(Request, client("high1", 30, 1), "x", nil)
	high2 := s.Enqueue(Request, client("high2", 30, 1), "x", nil)
	waits(t, low)
	if r := s.Why(low); !strings.Contains(r, "All 2 slots are busy (Busy)") {
		t.Fatalf("reason = %q", r)
	}
	st := s.Status()
	order := []string{st.Waiting[0].Client, st.Waiting[1].Client, st.Waiting[2].Client}
	if !slices.Equal(order, []string{"high1", "high2", "low"}) {
		t.Fatalf("waiting order = %v", order)
	}

	s.Release(a1)
	granted(t, s, high1)
	waits(t, high2)
	s.Release(a2)
	granted(t, s, high2)
	waits(t, low)
	s.Release(high1)
	granted(t, s, low)
}

func TestAClientHoldsAtMostItsSlots(t *testing.T) {
	s := newSched(t, &fakeLife{}, 0)
	loadX(t, s)
	editor := client("editor", 50, 1)
	e1 := s.Enqueue(Request, editor, "x", nil)
	e2 := s.Enqueue(Request, editor, "x", nil)
	other := s.Enqueue(Request, client("other", 10, 1), "x", nil)
	granted(t, s, e1)
	// the editor's second request waits for its first, the other client takes the slot
	granted(t, s, other)
	waits(t, e2)
	if r := s.Why(e2); r != "Editor already uses its 1 slot." {
		t.Fatalf("reason = %q", r)
	}
	s.Release(e1)
	granted(t, s, e2)
}

func TestSwitchesModelOnceTheLoadedOneIsDrained(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	loadX(t, s)
	running := s.Enqueue(Request, client("a", 10, 2), "x", nil)
	granted(t, s, running)

	wantsY := s.Enqueue(Request, client("b", 50, 1), "y", nil)
	moreX := s.Enqueue(Request, client("c", 10, 1), "x", nil)
	waits(t, wantsY)
	// a slot is free, but the first in line wants y: x gets no new requests
	waits(t, moreX)
	if r := s.Why(moreX); !strings.Contains(r, "switched to y for B") {
		t.Fatalf("reason = %q", r)
	}

	s.Release(running)
	granted(t, s, wantsY)
	if got := life.Stops(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("stops = %v", got)
	}
	waits(t, moreX)
	s.Release(wantsY)
	granted(t, s, moreX)
	if got := life.Loads(); !slices.Equal(got, []string{"x", "y", "x"}) {
		t.Fatalf("loads = %v", got)
	}
}

func TestALeaseKeepsTheModelWithoutASlot(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 40*time.Millisecond)
	lease := s.Enqueue(Lease, client("bench", 10, 1), "x", nil)
	granted(t, s, lease)

	r1 := s.Enqueue(Request, client("a", 20, 2), "x", nil)
	r2 := s.Enqueue(Request, client("a", 20, 2), "x", nil)
	granted(t, s, r1)
	granted(t, s, r2)
	s.Release(r1)
	s.Release(r2)
	time.Sleep(100 * time.Millisecond)
	if len(life.Stops()) != 0 {
		t.Fatal("stopped the model while a lease holds it")
	}
	s.Release(lease)
	eventually(t, "idle stop after the lease", func() bool { return len(life.Stops()) == 1 })
	if st := s.Status(); st.Model != nil {
		t.Fatalf("model still there: %+v", st.Model)
	}
}

func TestIdleStopAndNewRequestCancelsIt(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 60*time.Millisecond)
	loadX(t, s)
	if st := s.Status(); st.IdleStopAt == nil {
		t.Fatal("no idle stop planned")
	}
	time.Sleep(30 * time.Millisecond)
	tk := s.Enqueue(Request, client("a", 20, 1), "x", nil)
	granted(t, s, tk)
	time.Sleep(60 * time.Millisecond)
	if len(life.Stops()) != 0 {
		t.Fatal("stopped while a request runs")
	}
	s.Release(tk)
	eventually(t, "idle stop", func() bool { return slices.Equal(life.Stops(), []string{"x"}) })
}

func TestFailedLoadAnswersEveryoneWaitingForTheModel(t *testing.T) {
	life := &fakeLife{err: errors.New("no GPU")}
	s := newSched(t, life, 0)
	a := s.Enqueue(Request, client("a", 20, 1), "x", nil)
	b := s.Enqueue(Lease, client("b", 20, 1), "x", nil)
	for _, tk := range []*Ticket{a, b} {
		select {
		case <-tk.done:
			if tk.err == nil || tk.err.Error() != "no GPU" {
				t.Fatalf("err = %v", tk.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("not answered")
		}
	}
	if st := s.Status(); len(st.Waiting) != 0 || st.Model != nil || st.Loading != nil {
		t.Fatalf("status = %+v", st)
	}
}

func TestUnknownModelFails(t *testing.T) {
	s := newSched(t, &fakeLife{}, 0)
	tk := s.Enqueue(Request, client("a", 20, 1), "unknown", nil)
	err := s.Wait(context.Background(), tk)
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitGivesUpAndLeavesTheQueue(t *testing.T) {
	s := newSched(t, &fakeLife{}, 0)
	loadX(t, s)
	busy := client("busy", 10, 2)
	granted(t, s, s.Enqueue(Request, busy, "x", nil))
	granted(t, s, s.Enqueue(Request, busy, "x", nil))
	tk := s.Enqueue(Request, client("a", 20, 1), "x", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Wait(ctx, tk); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if st := s.Status(); len(st.Waiting) != 0 {
		t.Fatalf("still waiting: %+v", st.Waiting)
	}
}

// Who gives up while the model waits for memory hears why, and nothing about
// the other clients.
func TestWaitTellsWhatTheLoadWaitedFor(t *testing.T) {
	life := &fakeLife{onLoad: func(onWait func(string), wanted func() bool) error {
		onWait("Not enough memory free.")
		for wanted() {
			time.Sleep(2 * time.Millisecond)
		}
		return ErrCancelled
	}}
	s := newSched(t, life, 0)
	tk := s.Enqueue(Request, client("editor", 20, 1), "x", nil)
	eventually(t, "a reason", func() bool { return s.Why(tk) == "Not enough memory free." })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := s.Wait(ctx, tk)
	why := ErrNotLoaded{}
	if !errors.As(err, &why) || why.Reason != "Not enough memory free." || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %#v", err)
	}
	if n := len(s.Status().Waiting); n != 0 {
		t.Fatalf("%d still wait", n)
	}

	// a busy model is no trouble with loading
	s = newSched(t, &fakeLife{}, 0)
	loadX(t, s)
	granted(t, s, s.Enqueue(Request, client("a", 20, 2), "x", nil))
	granted(t, s, s.Enqueue(Request, client("a", 20, 2), "x", nil))
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.Wait(ctx, s.Enqueue(Request, client("b", 20, 1), "x", nil)); err != context.DeadlineExceeded {
		t.Fatalf("err = %#v", err)
	}
}

func TestReasonForASingleSlot(t *testing.T) {
	s := New(&fakeLife{}, Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(s.Close)
	loadX(t, s)
	granted(t, s, s.Enqueue(Request, client("bench", 10, 1), "x", nil))
	if r := s.Why(s.Enqueue(Request, client("editor", 20, 1), "x", nil)); r != "The only slot is busy (Bench)." {
		t.Fatalf("reason = %q", r)
	}
}

func TestLoadStopsWaitingForMemoryWhenNobodyWants(t *testing.T) {
	life := &fakeLife{}
	reasons := make(chan string, 1)
	life.onLoad = func(onWait func(string), wanted func() bool) error {
		onWait("Not enough memory free for x.")
		reasons <- "waiting"
		for wanted() {
			time.Sleep(2 * time.Millisecond)
		}
		return ErrCancelled
	}
	s := newSched(t, life, 0)
	tk := s.Enqueue(Request, client("a", 20, 1), "x", nil)
	<-reasons
	eventually(t, "reason shown", func() bool { return s.Why(tk) == "Not enough memory free for x." })
	if st := s.Status(); st.Loading == nil || st.Loading.Reason != "Not enough memory free for x." {
		t.Fatalf("loading = %+v", st.Loading)
	}
	s.Release(tk)
	eventually(t, "load cancelled", func() bool { return s.Status().Loading == nil })
	if st := s.Status(); st.Model != nil {
		t.Fatalf("model = %+v", st.Model)
	}
}

func TestModelGoneLoadsAgain(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	loadX(t, s)
	s.ModelGone("the guard stopped it")
	if st := s.Status(); st.Model != nil {
		t.Fatal("model still there")
	}
	tk := s.Enqueue(Request, client("a", 20, 1), "x", nil)
	granted(t, s, tk)
	if got := life.Loads(); !slices.Equal(got, []string{"x", "x"}) {
		t.Fatalf("loads = %v", got)
	}
}

func TestUpstreamFailureChecksTheModelBeforeTheNextRequest(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	loadX(t, s)
	s.UpstreamFailed("x")
	if st := s.Status(); st.Model == nil || st.Model.State != "unverified" {
		t.Fatalf("model = %+v", st.Model)
	}
	granted(t, s, s.Enqueue(Request, client("a", 20, 1), "x", nil))
	if got := life.Loads(); len(got) != 2 {
		t.Fatalf("loads = %v", got)
	}
}

func TestAdoptedModelIsCheckedBeforeUse(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	s.Adopt("x")
	if st := s.Status(); st.Model == nil || st.Model.State != "unverified" {
		t.Fatalf("model = %+v", st.Model)
	}
	granted(t, s, s.Enqueue(Request, client("a", 20, 1), "x", nil))
	if got := life.Loads(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("loads = %v", got)
	}
	if got := life.Stops(); len(got) != 0 {
		t.Fatalf("stops = %v", got)
	}
}

func TestUnloadOnlyWhenNobodyWorks(t *testing.T) {
	life := &fakeLife{}
	s := newSched(t, life, 0)
	loadX(t, s)
	tk := s.Enqueue(Request, client("editor", 20, 1), "x", nil)
	granted(t, s, tk)
	err := s.Unload()
	if err == nil || !strings.Contains(err.Error(), "Editor works with the model") {
		t.Fatalf("err = %v", err)
	}
	s.Release(tk)
	if err := s.Unload(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "stopped", func() bool { return slices.Equal(life.Stops(), []string{"x"}) })
}

func TestActivityCountsOtherClients(t *testing.T) {
	s := newSched(t, &fakeLife{}, 0)
	loadX(t, s)
	since := time.Now()
	for _, name := range []string{"bench", "editor", "editor"} {
		tk := s.Enqueue(Request, client(name, 20, 2), "x", nil)
		granted(t, s, tk)
		s.Release(tk)
	}
	running := s.Enqueue(Request, client("agent", 20, 1), "x", nil)
	granted(t, s, running)
	got := s.Activity(since, "bench")
	if len(got) != 2 || got[0].Client != "agent" || got[0].Requests != 1 || got[1].Client != "editor" || got[1].Requests != 2 {
		t.Fatalf("activity = %+v", got)
	}
	if got := s.Activity(time.Now().Add(time.Hour), "bench"); len(got) != 1 {
		t.Fatalf("later activity = %+v", got)
	}
}

// newLingering is a scheduler with one slot whose model x lingers.
func newLingering(t *testing.T, life Lifecycle, linger, limit time.Duration) *Scheduler {
	t.Helper()
	s := New(life, Options{
		Linger: func(m string) time.Duration {
			if m == "x" {
				return linger
			}
			return 0
		},
		LingerLimit: limit,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(s.Close)
	return s
}

// chat sends one message of c to model and returns when it is answered.
func chat(t *testing.T, s *Scheduler, c Client, model string) {
	t.Helper()
	tk := s.Enqueue(Request, c, model, nil)
	granted(t, s, tk)
	s.Release(tk)
}

func TestALingeringModelStaysForTheNextMessage(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, 400*time.Millisecond, time.Minute)
	me, other := client("chat", 15, 1), client("other", 15, 1)
	chat(t, s, me, "x")

	wantsY := s.Enqueue(Request, other, "y", nil)
	waits(t, wantsY)
	if r := s.Why(wantsY); !strings.HasPrefix(r, "x stays loaded for Chat until ") {
		t.Fatalf("reason = %q", r)
	}
	st := s.Status()
	if st.Model == nil || st.Model.LingersFor != "Chat" || st.Model.LingersUntil == nil {
		t.Fatalf("model = %+v", st.Model)
	}
	// the next message goes first although the other client came earlier,
	// and the model lingers anew after it
	time.Sleep(150 * time.Millisecond)
	next := s.Enqueue(Request, me, "x", nil)
	granted(t, s, next)
	if r := s.Why(wantsY); r != "x still works for Chat." {
		t.Fatalf("reason = %q", r)
	}
	if st := s.Status(); st.Model.LingersUntil != nil {
		t.Fatalf("lingers while it works: %+v", st.Model)
	}
	s.Release(next)
	time.Sleep(250 * time.Millisecond)
	waits(t, wantsY)

	granted(t, s, wantsY)
	if got := life.Loads(); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatalf("loads = %v", got)
	}
}

func TestAModelLingersFromTheEndOfTheAnswer(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, 300*time.Millisecond, time.Minute)
	me := client("chat", 15, 1)
	chat(t, s, me, "x")
	long := s.Enqueue(Request, me, "x", nil)
	granted(t, s, long)
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	time.Sleep(350 * time.Millisecond)
	s.Release(long)
	start := time.Now()
	granted(t, s, wantsY)
	if took := time.Since(start); took < 250*time.Millisecond || took > 1500*time.Millisecond {
		t.Fatalf("waited %s after the answer", took)
	}
}

func TestWithoutOthersALingeringModelJustStays(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, 500*time.Millisecond, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	time.Sleep(550 * time.Millisecond)
	if st := s.Status(); st.Model == nil || st.Model.ID != "x" || st.Model.LingersUntil != nil || len(life.Stops()) != 0 {
		t.Fatalf("model = %+v, stops = %v", st.Model, life.Stops())
	}
	// long after the last message nobody has to wait for it
	start := time.Now()
	chat(t, s, client("other", 15, 1), "y")
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Fatalf("waited %s", took)
	}
}

func TestNobodyWaitsLongerThanTheLimitForALingeringModel(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, time.Minute, 300*time.Millisecond)
	me := client("chat", 15, 1)
	chat(t, s, me, "x")
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	running := s.Enqueue(Request, me, "x", nil)
	granted(t, s, running)
	time.Sleep(350 * time.Millisecond)
	// the limit is over: the running answer ends, but the next message waits
	next := s.Enqueue(Request, me, "x", nil)
	s.Release(running)
	granted(t, s, wantsY)
	waits(t, next)
	s.Release(wantsY)
	granted(t, s, next)
	if got := life.Loads(); !slices.Equal(got, []string{"x", "y", "x"}) {
		t.Fatalf("loads = %v", got)
	}

	// without a running answer the limit ends the wait by itself
	s.Release(next)
	start := time.Now()
	granted(t, s, s.Enqueue(Request, client("third", 15, 1), "y", nil))
	if took := time.Since(start); took < 250*time.Millisecond || took > 1500*time.Millisecond {
		t.Fatalf("waited %s", took)
	}
}

func TestAHigherPriorityDoesNotWaitForALingeringModel(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, time.Minute, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	low := s.Enqueue(Request, client("low", 5, 1), "z", nil)
	waits(t, low)
	granted(t, s, s.Enqueue(Request, client("editor", 20, 1), "y", nil))
	if got := life.Loads(); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatalf("loads = %v", got)
	}
}

func TestAnotherModelForTheSameClientEndsTheLingering(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, time.Minute, time.Minute)
	me := client("chat", 15, 1)
	chat(t, s, me, "x")
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	waits(t, wantsY)
	// the chat goes on with z: nothing to keep x for, and who came first
	// goes first
	wantsZ := s.Enqueue(Request, me, "z", nil)
	granted(t, s, wantsY)
	waits(t, wantsZ)
	s.Release(wantsY)
	granted(t, s, wantsZ)
	if got := life.Loads(); !slices.Equal(got, []string{"x", "y", "z"}) {
		t.Fatalf("loads = %v", got)
	}
}

func TestOnlyTheLastClientOvertakesWhileAModelLingers(t *testing.T) {
	s := newLingering(t, &fakeLife{}, 400*time.Millisecond, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	third := s.Enqueue(Request, client("third", 15, 1), "x", nil)
	waits(t, third)
	if r := s.Why(third); !strings.Contains(r, "x stays loaded for Chat until ") || !strings.HasSuffix(r, ", then it is switched to y for Other.") {
		t.Fatalf("reason = %q", r)
	}
	granted(t, s, wantsY)
	waits(t, third)
}

func TestALingeringModelForgetsWhoGaveUpWaiting(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, 200*time.Millisecond, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	waits(t, wantsY)
	s.Release(wantsY)
	time.Sleep(250 * time.Millisecond)
	if st := s.Status(); st.Model == nil || st.Model.ID != "x" || st.Model.LingersUntil != nil || len(life.Loads()) != 1 {
		t.Fatalf("model = %+v, loads = %v", st.Model, life.Loads())
	}
}

func TestALeaseDoesNotMakeAModelLinger(t *testing.T) {
	s := newLingering(t, &fakeLife{}, time.Minute, time.Minute)
	lease := s.Enqueue(Lease, client("bench", 15, 1), "x", nil)
	granted(t, s, lease)
	granted(t, s, s.Enqueue(Request, client("other", 15, 1), "y", nil))
}

func TestAModelInDoubtDoesNotLinger(t *testing.T) {
	s := newLingering(t, &fakeLife{}, time.Minute, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	s.UpstreamFailed("x")
	granted(t, s, s.Enqueue(Request, client("other", 15, 1), "y", nil))
}

func TestUnloadEndsTheLingering(t *testing.T) {
	life := &fakeLife{}
	s := newLingering(t, life, time.Minute, time.Minute)
	chat(t, s, client("chat", 15, 1), "x")
	// it waits for y and does not use x, so it is no reason to keep x
	wantsY := s.Enqueue(Request, client("other", 15, 1), "y", nil)
	waits(t, wantsY)
	if err := s.Unload(); err != nil {
		t.Fatal(err)
	}
	granted(t, s, wantsY)
	if got := life.Stops(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("stops = %v", got)
	}
}
