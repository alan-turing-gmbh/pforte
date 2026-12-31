// Package sched is the queue of the Pforte: one queue for every request to
// the model server, ordered by the priority of its client.
//
// A model works on Slots requests at once; the scheduler hands out that
// many slots. Whoever waits for one queues, higher priority first, then by
// arrival. A client holds at most MaxParallel slots at once, so one busy
// client leaves room for the others.
//
// The scheduler also decides when a model is loaded and stopped: the first
// request for a model loads it (with the wait for free memory); when the
// first in line wants another model, nobody gets a new slot until the
// loaded model has nothing left to do, then the other one is loaded.
// IdleStop after the last request the model is stopped. A lease keeps the
// model loaded; it holds no slot and does not stop a switch to another
// model.
//
// A model may linger: for a while after a request it stays loaded for the
// next one of the same client, so a conversation does not load it anew for
// every message when others want another model. Only the others wait, not a
// client with a higher priority, and none longer than LingerLimit.
//
// It remembers who worked when (the last two hours), so that a client can
// tell whether others used the model meanwhile: then its timings were
// shared.
package sched

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
)

// Kind tells a request from a lease.
type Kind int

const (
	// Request holds a slot until it is released.
	Request Kind = iota
	// Lease holds the model loaded until it is released.
	Lease
)

func (k Kind) String() string {
	if k == Lease {
		return "lease"
	}
	return "request"
}

// Client is what the scheduler knows of a client.
type Client struct {
	Name        string
	Label       string
	Priority    int
	MaxParallel int
}

// Lifecycle loads and stops models.
type Lifecycle interface {
	// Load makes the model ready to serve. While it waits for free memory
	// it says why through onWait ("" once the wait is over) and gives up
	// with ErrCancelled once wanted returns false.
	Load(ctx context.Context, model string, onWait func(reason string), wanted func() bool) error
	// Stop stops the model.
	Stop(ctx context.Context, model string) error
}

// ErrCancelled ends a load nobody waits for any more.
var ErrCancelled = errors.New("nobody waits for the model any more")

// ErrReleased answers a ticket that left the queue before its turn.
var ErrReleased = errors.New("left the queue")

// ErrNotLoaded is the end of a wait for a model that could not be loaded in
// time. Reason says what the load waited for and names no client.
type ErrNotLoaded struct {
	Reason string
	err    error
}

func (e ErrNotLoaded) Error() string { return e.Reason }

// Unwrap gives the error of the context that ended the wait.
func (e ErrNotLoaded) Unwrap() error { return e.err }

// Options configure a Scheduler.
type Options struct {
	// IdleStop stops the model this long after the last request; 0: never.
	IdleStop time.Duration
	// Slots tells how many requests a model works on at once.
	Slots func(model string) int
	// Name is the display name of a model.
	Name func(model string) string
	// Known tells whether a model is configured.
	Known func(model string) bool
	// Linger is how long a model stays loaded for the client of its last
	// request although others want another one; 0: not at all.
	Linger func(model string) time.Duration
	// LingerLimit is how long a ticket waits at most, from its arrival, for
	// a model that lingers; 0: no limit.
	LingerLimit time.Duration

	Logger *slog.Logger
	Now    func() time.Time
}

// Ticket is a request or a lease in the queue or holding its grant.
type Ticket struct {
	ID     uint64
	Kind   Kind
	Client Client
	Model  string
	Since  time.Time
	// Live follows the answer of a request (set before it is queued).
	Live *stats.Live

	granted time.Time
	done    chan struct{}
	closed  bool
	err     error
}

// GrantedAt is when the ticket got its slot or lease; zero before.
func (t *Ticket) GrantedAt() time.Time { return t.granted }

// Scheduler is the queue.
type Scheduler struct {
	mu   sync.Mutex
	opts Options
	life Lifecycle
	log  *slog.Logger

	model    *loaded
	loader   *loader
	stopping bool
	running  map[uint64]*Ticket
	leases   map[uint64]*Ticket
	waiting  []*Ticket
	seq      uint64
	gen      uint64

	idle    *time.Timer
	idleGen uint64
	idleAt  time.Time

	used   use
	linger *time.Timer

	activity []activity

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type loaded struct {
	id    string
	state string // "ready" or "unverified"
	since time.Time
}

type loader struct {
	model  string
	reason string
	since  time.Time
	gen    uint64
}

// use is the last request a model got: whose it was and when it ended (or
// began, while it runs).
type use struct {
	model  string
	client Client
	at     time.Time
}

type activity struct {
	client, label string
	end           time.Time
}

// how long finished requests are remembered for Activity
const activityKeep = 2 * time.Hour

// New makes a scheduler.
func New(life Lifecycle, opts Options) *Scheduler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Slots == nil {
		opts.Slots = func(string) int { return 1 }
	}
	if opts.Name == nil {
		opts.Name = func(m string) string { return m }
	}
	if opts.Known == nil {
		opts.Known = func(string) bool { return true }
	}
	if opts.Linger == nil {
		opts.Linger = func(string) time.Duration { return 0 }
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		opts:    opts,
		life:    life,
		log:     opts.Logger,
		running: map[uint64]*Ticket{},
		leases:  map[uint64]*Ticket{},
		ctx:     ctx,
		cancel:  cancel,
	}
}

// Close cancels a load in progress and waits for it. A loaded model keeps
// running: a restarted Pforte adopts it.
func (s *Scheduler) Close() {
	s.mu.Lock()
	s.cancelIdle()
	s.wakeAt(time.Time{})
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
}

// Adopt notes a model still running from before the start: it is checked
// before its next use and stopped when nobody asks for it.
func (s *Scheduler) Adopt(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model = &loaded{id: model, state: "unverified", since: s.opts.Now()}
	s.maybeIdle()
}

// Enqueue queues a ticket of client for model. live follows the answer of
// a request; nil for leases.
func (s *Scheduler) Enqueue(kind Kind, c Client, model string, live *stats.Live) *Ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	t := &Ticket{
		ID:     s.seq,
		Kind:   kind,
		Client: c,
		Model:  model,
		Since:  s.opts.Now(),
		Live:   live,
		done:   make(chan struct{}),
	}
	s.waiting = append(s.waiting, t)
	s.cancelIdle()
	s.dispatch()
	return t
}

// Wait blocks until the ticket is granted or failed. When ctx ends first,
// the ticket leaves the queue (or gives back what it just got); the error is
// an ErrNotLoaded when its model was waiting for memory.
func (s *Scheduler) Wait(ctx context.Context, t *Ticket) error {
	select {
	case <-t.done:
		return t.err
	case <-ctx.Done():
		s.mu.Lock()
		reason := ""
		if s.loader != nil && s.loader.model == t.Model {
			reason = s.loader.reason
		}
		s.mu.Unlock()
		s.Release(t)
		if reason != "" {
			return ErrNotLoaded{Reason: reason, err: ctx.Err()}
		}
		return ctx.Err()
	}
}

// Granted reports without blocking whether the ticket has its grant; err
// is set when it failed.
func (s *Scheduler) Granted(t *Ticket) (granted bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return t.closed && t.err == nil, t.err
}

// Release frees the slot of a request, gives a lease back or leaves the queue.
func (s *Scheduler) Release(t *Ticket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop(t)
	s.dispatch()
}

// Why tells why a ticket still waits; "" when it does not.
func (s *Scheduler) Why(t *Ticket) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.waiting, t) {
		return ""
	}
	return s.reason(t)
}

// ModelGone says the model stopped outside the scheduler (the memory guard
// stopped it, its process ended): the next request loads it again.
func (s *Scheduler) ModelGone(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.model == nil {
		return
	}
	s.log.Warn("model gone, loading it again on the next request", "model", s.model.id, "reason", reason)
	s.model = nil
	s.cancelIdle()
	s.dispatch()
}

// UpstreamFailed says a request found the model server unreachable: it is
// checked before the next one.
func (s *Scheduler) UpstreamFailed(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.model != nil && s.model.id == model {
		s.model.state = "unverified"
	}
}

// Active tells whether a model is loaded or on its way (for the guard).
func (s *Scheduler) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model != nil || s.loader != nil
}

// ErrBusy refuses to stop a model someone works with.
type ErrBusy struct{ Message string }

func (e ErrBusy) Error() string { return e.Message }

// Unload stops the model now, unless someone works with it or waits for it.
// Who waits for another model does not keep it, so this ends a lingering.
func (s *Scheduler) Unload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	busy := s.busy()
	switch {
	case len(busy) > 0:
		return ErrBusy{fmt.Sprintf("%s works with the model; it stays loaded.", labels(busy))}
	case s.loader != nil:
		return ErrBusy{fmt.Sprintf("%s is loading.", s.opts.Name(s.loader.model))}
	case s.model == nil:
		return nil
	}
	s.stopModel()
	return nil
}

func (s *Scheduler) busy() []*Ticket {
	out := slices.Collect(maps.Values(s.running))
	for _, t := range s.waiting {
		if s.model == nil || t.Model == s.model.id {
			out = append(out, t)
		}
	}
	return out
}

// Activity counts the requests of every client but exclude that ended at
// or after since, or still run.
func (s *Scheduler) Activity(since time.Time, exclude string) []api.ClientActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]*api.ClientActivity{}
	add := func(name, label string) {
		if name == exclude {
			return
		}
		a := counts[name]
		if a == nil {
			a = &api.ClientActivity{Client: name, Label: label}
			counts[name] = a
		}
		a.Requests++
	}
	for _, a := range s.activity {
		if !a.end.Before(since) {
			add(a.client, a.label)
		}
	}
	for _, t := range s.running {
		add(t.Client.Name, t.Client.Label)
	}
	out := make([]api.ClientActivity, 0, len(counts))
	for _, a := range counts {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Client < out[j].Client })
	return out
}

// --- scheduling ---------------------------------------------------------------

// dispatch hands out what can be handed out. Leases of the loaded model go
// first (they hold no slot); then the slots by priority. While a model
// loads or stops, everyone waits.
func (s *Scheduler) dispatch() {
	if s.loader != nil || s.stopping {
		return
	}
	rest := s.waiting[:0:0]
	for _, t := range s.waiting {
		if t.Kind == Lease && s.ready(t.Model) {
			s.grant(t)
		} else {
			rest = append(rest, t)
		}
	}
	s.waiting = rest

	var wake time.Time // when the first one stops waiting for a lingering model
	for _, t := range s.inLine() {
		if s.ready(t.Model) {
			if !wake.IsZero() && t.Client.Name != s.used.client.Name {
				continue // only the conversation the model lingers for overtakes
			}
			if s.freeSlots() == 0 {
				break
			}
			if s.overLimit(t.Client) {
				continue
			}
			s.removeWaiting(t)
			s.grant(t)
			continue
		}
		if until := s.lingersUntil(t); !until.IsZero() {
			if wake.IsZero() || until.Before(wake) {
				wake = until
			}
			continue
		}
		// the first in line wants another model, or the loaded one is not
		// checked yet: once the loaded model has nothing left to do, load it
		if len(s.running) == 0 {
			s.startLoader(t.Model)
		}
		break
	}
	s.wakeAt(wake)
	s.maybeIdle()
}

// lingersUntil is how long t, who wants another model, waits because the
// loaded one lingers for the client of its last request; zero: it does not.
func (s *Scheduler) lingersUntil(t *Ticket) time.Time {
	if s.model == nil || !s.ready(s.model.id) || s.used.model != s.model.id || t.Model == s.model.id {
		return time.Time{}
	}
	linger := s.opts.Linger(s.model.id)
	if linger <= 0 || t.Client.Priority > s.used.client.Priority {
		return time.Time{}
	}
	for _, w := range s.waiting {
		if w.Client.Name == s.used.client.Name && w.Model != s.model.id {
			return time.Time{} // the conversation goes on with another model
		}
	}
	now := s.opts.Now()
	until := s.used.at.Add(linger)
	if len(s.running) > 0 {
		until = now.Add(linger) // it lingers from the end of the answer
	}
	if limit := t.Since.Add(s.opts.LingerLimit); s.opts.LingerLimit > 0 && limit.Before(until) {
		until = limit
	}
	if !until.After(now) {
		return time.Time{}
	}
	return until
}

// wakeAt looks at the queue again at that time: a model has lingered long
// enough then. Zero: no need to.
func (s *Scheduler) wakeAt(at time.Time) {
	if s.linger != nil {
		s.linger.Stop()
		s.linger = nil
	}
	if at.IsZero() || s.loader != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(at.Sub(s.opts.Now()), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.linger == timer { // else it was stopped too late
			s.linger = nil
			s.dispatch()
		}
	})
	s.linger = timer
}

// inLine is the queue in the order it is served.
func (s *Scheduler) inLine() []*Ticket {
	line := slices.Clone(s.waiting)
	sort.SliceStable(line, func(i, j int) bool {
		if line[i].Client.Priority != line[j].Client.Priority {
			return line[i].Client.Priority > line[j].Client.Priority
		}
		return line[i].ID < line[j].ID
	})
	return line
}

func (s *Scheduler) grant(t *Ticket) {
	t.granted = s.opts.Now()
	s.close(t, nil)
	if t.Kind == Request {
		s.running[t.ID] = t
		s.used = use{t.Model, t.Client, t.granted}
	} else {
		s.leases[t.ID] = t
	}
}

func (s *Scheduler) close(t *Ticket, err error) {
	if t.closed {
		return
	}
	t.err = err
	t.closed = true
	close(t.done)
}

func (s *Scheduler) drop(t *Ticket) {
	if _, ok := s.running[t.ID]; ok {
		delete(s.running, t.ID)
		now := s.opts.Now()
		s.used = use{t.Model, t.Client, now}
		kept := s.activity[:0]
		for _, a := range s.activity {
			if now.Sub(a.end) < activityKeep {
				kept = append(kept, a)
			}
		}
		s.activity = append(kept, activity{t.Client.Name, t.Client.Label, now})
		return
	}
	if _, ok := s.leases[t.ID]; ok {
		delete(s.leases, t.ID)
		return
	}
	if s.removeWaiting(t) {
		s.close(t, ErrReleased)
	}
}

func (s *Scheduler) removeWaiting(t *Ticket) bool {
	i := slices.Index(s.waiting, t)
	if i < 0 {
		return false
	}
	s.waiting = slices.Delete(s.waiting, i, i+1)
	return true
}

func (s *Scheduler) ready(model string) bool {
	return s.model != nil && s.model.id == model && s.model.state == "ready"
}

func (s *Scheduler) freeSlots() int {
	if s.model == nil {
		return 0
	}
	return max(s.opts.Slots(s.model.id)-len(s.running), 0)
}

func (s *Scheduler) overLimit(c Client) bool {
	n := 0
	for _, t := range s.running {
		if t.Client.Name == c.Name {
			n++
		}
	}
	return n >= max(c.MaxParallel, 1)
}

// wanted tells the loader whether anyone still waits for its model.
func (s *Scheduler) wanted(model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.waiting {
		if t.Model == model {
			return true
		}
	}
	for _, t := range s.leases {
		if t.Model == model {
			return true
		}
	}
	return false
}

// --- loading and stopping -------------------------------------------------------

func (s *Scheduler) startLoader(model string) {
	if !s.opts.Known(model) {
		s.failWaiting(model, fmt.Errorf("the model %s is not configured", model))
		s.dispatch()
		return
	}
	previous := ""
	if s.model != nil {
		previous = s.model.id
	}
	s.gen++
	gen := s.gen
	s.model = nil
	s.loader = &loader{model: model, since: s.opts.Now(), gen: gen}
	s.cancelIdle()
	s.log.Info("loading model", "model", model)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if previous != "" && previous != model {
			s.log.Info("stopping model for another", "model", previous, "next", model)
			if err := s.life.Stop(s.ctx, previous); err != nil {
				s.log.Error("stopping model failed", "model", previous, "err", err)
			}
		}
		err := s.life.Load(s.ctx, model,
			func(reason string) { s.loaderReason(gen, reason) },
			func() bool { return s.wanted(model) })
		s.loaderDone(gen, model, err)
	}()
}

func (s *Scheduler) loaderReason(gen uint64, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loader != nil && s.loader.gen == gen {
		s.loader.reason = reason
	}
}

func (s *Scheduler) loaderDone(gen uint64, model string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loader == nil || s.loader.gen != gen {
		return
	}
	took := s.opts.Now().Sub(s.loader.since)
	s.loader = nil
	switch {
	case err == nil:
		s.model = &loaded{id: model, state: "ready", since: s.opts.Now()}
		s.log.Info("model ready", "model", model, "took_ms", took.Milliseconds())
	case errors.Is(err, ErrCancelled):
		s.log.Info("loading cancelled, nobody waits for the model any more", "model", model)
	default:
		s.log.Error("loading model failed", "model", model, "err", err)
		s.failWaiting(model, err)
	}
	s.dispatch()
}

// failWaiting answers every ticket for the model with err.
func (s *Scheduler) failWaiting(model string, err error) {
	rest := s.waiting[:0:0]
	for _, t := range s.waiting {
		if t.Model == model {
			s.close(t, err)
		} else {
			rest = append(rest, t)
		}
	}
	s.waiting = rest
}

func (s *Scheduler) stopModel() {
	model := s.model.id
	s.model = nil
	s.stopping = true
	s.cancelIdle()
	s.log.Info("stopping model", "model", model)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		err := s.life.Stop(s.ctx, model)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.log.Error("stopping model failed", "model", model, "err", err)
		}
		s.stopping = false
		s.dispatch()
	}()
}

func (s *Scheduler) isIdle() bool {
	return len(s.running) == 0 && len(s.leases) == 0 && len(s.waiting) == 0 && s.loader == nil
}

func (s *Scheduler) maybeIdle() {
	if s.idle != nil || s.model == nil || s.stopping || s.opts.IdleStop <= 0 || !s.isIdle() {
		return
	}
	s.idleGen++
	gen := s.idleGen
	s.idleAt = s.opts.Now().Add(s.opts.IdleStop)
	s.idle = time.AfterFunc(s.opts.IdleStop, func() { s.idleFired(gen) })
}

func (s *Scheduler) cancelIdle() {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.idleGen++
}

func (s *Scheduler) idleFired(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.idleGen {
		return
	}
	s.idle = nil
	if s.isIdle() && s.model != nil && !s.stopping {
		s.log.Info("nobody asked for the model, stopping it", "model", s.model.id, "idle", s.opts.IdleStop.String())
		s.stopModel()
	}
}

// --- reasons and status ---------------------------------------------------------

func (s *Scheduler) reason(t *Ticket) string {
	name := s.opts.Name
	switch {
	case s.loader != nil && s.loader.model == t.Model && s.loader.reason != "":
		return s.loader.reason
	case s.loader != nil && s.loader.model == t.Model:
		return fmt.Sprintf("Loading %s.", name(t.Model))
	case s.stopping:
		return "A model is being stopped."
	case s.loader != nil:
		return fmt.Sprintf("Loading %s first.", name(s.loader.model))
	case s.ready(t.Model):
		running := slices.Collect(maps.Values(s.running))
		if s.overLimit(t.Client) {
			return fmt.Sprintf("%s already uses its %s.", t.Client.Label, plural(max(t.Client.MaxParallel, 1), "slot"))
		}
		if s.freeSlots() == 0 {
			if s.opts.Slots(t.Model) == 1 {
				return fmt.Sprintf("The only slot is busy (%s).", labels(running))
			}
			return fmt.Sprintf("All %s are busy (%s).", plural(s.opts.Slots(t.Model), "slot"), labels(running))
		}
		if first := s.firstElsewhere(); first != nil {
			if until := s.lingersUntil(first); !until.IsZero() {
				return fmt.Sprintf("%s, then it is switched to %s for %s.", s.lingers(until), name(first.Model), first.Client.Label)
			}
			return fmt.Sprintf("The model is switched to %s for %s once the running requests are done.", name(first.Model), first.Client.Label)
		}
		return "Waiting for a slot."
	case s.model != nil && len(s.running) > 0:
		return fmt.Sprintf("%s still works for %s.", name(s.model.id), labels(slices.Collect(maps.Values(s.running))))
	default:
		if until := s.lingersUntil(t); !until.IsZero() {
			return s.lingers(until) + "."
		}
		return fmt.Sprintf("Waiting for %s.", name(t.Model))
	}
}

func (s *Scheduler) lingers(until time.Time) string {
	return fmt.Sprintf("%s stays loaded for %s until %s", s.opts.Name(s.model.id), s.used.client.Label, until.Local().Format("15:04:05"))
}

// firstElsewhere is the first in line for a model that is not ready.
func (s *Scheduler) firstElsewhere() *Ticket {
	for _, t := range s.inLine() {
		if !s.ready(t.Model) {
			return t
		}
		if !s.overLimit(t.Client) {
			return nil
		}
	}
	return nil
}

// Status is the scheduler's part of the status.
func (s *Scheduler) Status() api.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	var st api.Status
	if s.model != nil {
		st.Model = &api.ModelState{ID: s.model.id, Name: s.opts.Name(s.model.id), State: s.model.state, Since: s.model.since}
		st.Slots = s.opts.Slots(s.model.id)
		if len(s.running) == 0 {
			for _, t := range s.waiting {
				if until := s.lingersUntil(t); !until.IsZero() && (st.Model.LingersUntil == nil || until.Before(*st.Model.LingersUntil)) {
					st.Model.LingersUntil, st.Model.LingersFor = &until, s.used.client.Label
				}
			}
		}
	}
	if s.loader != nil {
		st.Loading = &api.Loading{Model: s.loader.model, Name: s.opts.Name(s.loader.model), Since: s.loader.since, Reason: s.loader.reason}
		st.Slots = s.opts.Slots(s.loader.model)
	}
	st.Stopping = s.stopping
	st.IdleStopSeconds = int(s.opts.IdleStop / time.Second)
	if s.idle != nil {
		at := s.idleAt
		st.IdleStopAt = &at
	}
	st.Running = []api.Ticket{}
	for _, t := range sortedByID(s.running) {
		st.Running = append(st.Running, s.ticket(t))
	}
	st.Leases = []api.Ticket{}
	for _, t := range sortedByID(s.leases) {
		st.Leases = append(st.Leases, s.ticket(t))
	}
	st.Waiting = []api.Ticket{}
	for _, t := range s.inLine() {
		v := s.ticket(t)
		v.Reason = s.reason(t)
		st.Waiting = append(st.Waiting, v)
	}
	return st
}

func (s *Scheduler) ticket(t *Ticket) api.Ticket {
	v := api.Ticket{
		ID:          t.ID,
		Kind:        t.Kind.String(),
		Client:      t.Client.Name,
		ClientLabel: t.Client.Label,
		Priority:    t.Client.Priority,
		Model:       t.Model,
		Since:       t.Since,
	}
	if !t.granted.IsZero() {
		g := t.granted
		v.GrantedAt = &g
	}
	if l := t.Live; l != nil {
		v.Path, v.Stream = l.Path, l.Stream
		if ft := l.FirstToken(); !ft.IsZero() {
			v.FirstTokenAt = &ft
		}
		v.Chunks = l.Chunks()
		v.TokensIn, v.TokensOut = l.Tokens()
	}
	return v
}

func sortedByID(m map[uint64]*Ticket) []*Ticket {
	out := slices.Collect(maps.Values(m))
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func labels(tickets []*Ticket) string {
	var out []string
	for _, t := range tickets {
		if !slices.Contains(out, t.Client.Label) {
			out = append(out, t.Client.Label)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
