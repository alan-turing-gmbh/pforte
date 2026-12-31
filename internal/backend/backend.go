// Package backend starts and stops the model servers: it waits for free
// memory, runs the start command (or the server itself), waits until the
// server is ready and warms it up. Its memory guard stops the model at
// once when the RAM runs short.
//
// What runs is written to loaded.json in the state directory, so a
// restarted Pforte adopts a server started with start (a deploy does not
// unload the model); a server the Pforte runs itself (cmd) ends with it.
package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/memory"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/upstream"
)

// Manager runs the model servers of a configuration.
type Manager struct {
	cfg   *config.Config
	probe memory.Probe
	log   *slog.Logger
	ups   map[string]*upstream.Client

	// how often to look again: for free memory, for readiness, whether a
	// started server still runs
	PollMemory time.Duration
	PollReady  time.Duration
	AliveEvery time.Duration
	// Gone hears of a server that ended outside the Pforte's doing.
	Gone func(model, reason string)
	Now  func() time.Time

	mu           sync.Mutex
	starting     string
	proc         *exec.Cmd
	procModel    string
	procDone     chan struct{}
	procTail     *tail
	stoppingProc bool
	eviction     *api.Eviction
}

// loadedState is loaded.json.
type loadedState struct {
	Model     string    `json:"model"`
	Hash      string    `json:"hash"`
	StartedAt time.Time `json:"started_at"`
}

// New makes a manager; probe nil means no memory checks.
func New(cfg *config.Config, probe memory.Probe, log *slog.Logger) (*Manager, error) {
	m := &Manager{
		cfg:        cfg,
		probe:      probe,
		log:        log,
		ups:        map[string]*upstream.Client{},
		PollMemory: 10 * time.Second,
		PollReady:  time.Second,
		AliveEvery: 5 * time.Second,
		Now:        time.Now,
	}
	for _, model := range cfg.Models {
		c, err := upstream.New(model.Upstream, 0)
		if err != nil {
			return nil, err
		}
		m.ups[model.ID] = c
	}
	return m, nil
}

// Load makes a model ready: see sched.Lifecycle.
func (m *Manager) Load(ctx context.Context, id string, onWait func(string), wanted func() bool) error {
	model, ok := m.cfg.Model(id)
	if !ok {
		return fmt.Errorf("the model %s is not configured", id)
	}
	wait := m.cfg.Memory.Wait.Duration
	deadline := m.Now().Add(wait)
	again := false
	for {
		if cur := m.current(); cur != nil {
			if cur.Model == id && m.reusable(ctx, model) {
				onWait("")
				m.log.Info("model still running with the same settings, using it", "model", id)
				return nil
			}
			// another model, or this one with other settings or without an
			// answer: it goes first, and with it the memory it holds
			m.log.Info("stopping the server left running", "model", cur.Model)
			if err := m.Stop(ctx, cur.Model); err != nil {
				m.log.Warn("stopping the server left running failed", "model", cur.Model, "err", err)
			}
		}
		reason, err := m.memoryShort(model)
		if err != nil {
			onWait("")
			return err
		}
		if reason != "" {
			if !wanted() {
				onWait("")
				return sched.ErrCancelled
			}
			if !m.Now().Before(deadline) {
				onWait("")
				return fmt.Errorf("%s Waited %s.", reason, wait)
			}
			onWait(reason)
			// a load nobody waits for any more must not hold up the next one
			for left := m.PollMemory; left > 0 && wanted(); left -= m.PollReady {
				if err := sleep(ctx, min(left, m.PollReady)); err != nil {
					return err
				}
			}
			continue
		}
		onWait("")
		t0 := m.Now()
		err = m.start(ctx, model)
		if err == nil {
			return nil
		}
		// the guard stopped it while it loaded: someone else took the
		// memory meanwhile, wait for it again
		if ev := m.LastEviction(); ev != nil && !ev.At.Before(t0) {
			onWait(EvictionReason(ev))
			if err := sleep(ctx, m.PollMemory); err != nil {
				return err
			}
			continue
		}
		// a server that ended by itself gets one more try
		if d := (died{}); !again && errors.As(err, &d) && ctx.Err() == nil && wanted() {
			again = true
			m.log.Warn("the model server died while it started, trying once more", "model", id, "err", err)
			continue
		}
		return err
	}
}

// died is the error of a server that ended by itself while it started. That
// may be a passing trouble: a graphics driver can find no memory for a moment
// right after a big model has gone, and the next start works.
type died struct{ error }

// memoryShort says why the model does not fit now; "" when it does.
func (m *Manager) memoryShort(model *config.Model) (string, error) {
	if m.probe == nil || model.NeedsGB <= 0 {
		return "", nil
	}
	r, err := m.probe.Read()
	if err != nil {
		return "", fmt.Errorf("cannot read the free memory: %w", err)
	}
	ok, reason := memory.Check(r, model.Name, model.NeedsGB, memory.Reserves{
		ReserveGB:    m.cfg.Memory.ReserveGB,
		RAMReserveGB: m.cfg.Memory.RAMReserveGB,
	})
	if ok {
		return "", nil
	}
	return reason, nil
}

// reusable tells whether the server of the model runs with the current
// settings and answers.
func (m *Manager) reusable(ctx context.Context, model *config.Model) bool {
	cur := m.current()
	if cur == nil || cur.Model != model.ID || cur.Hash != model.Hash() {
		return false
	}
	if len(model.Cmd) > 0 && m.procExited(model.ID) {
		return false
	}
	return m.ready(ctx, model)
}

func (m *Manager) start(ctx context.Context, model *config.Model) error {
	m.mu.Lock()
	m.starting = model.ID
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.starting = ""
		m.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, model.StartTimeout.Duration)
	defer cancel()
	t0 := m.Now()
	env := environ(model.Env)
	m.log.Info("starting model server", "model", model.ID)

	if len(model.Cmd) > 0 {
		if m.taken(ctx, model) {
			return fmt.Errorf("%s did not start: another server already answers at %s; stop that one or give the model another address", model.Name, model.Upstream)
		}
		if err := m.spawn(model, env); err != nil {
			return fmt.Errorf("%s did not start: %w", model.Name, err)
		}
	} else {
		// whatever is left of an earlier start goes first
		if out, err := run(ctx, model.Stop, env); err != nil {
			m.log.Warn("stop command before the start failed", "model", model.ID, "err", err, "output", lastLines(out, 3))
		}
		if out, err := run(ctx, model.Start, env); err != nil {
			m.cleanup(model)
			return fmt.Errorf("the start command of %s failed: %v%s", model.Name, err, block(out))
		}
	}
	if err := m.waitReady(ctx, model, env); err != nil {
		logs := m.logs(model, env)
		m.cleanup(model)
		return fmt.Errorf("%s did not get ready: %w%s", model.Name, err, block(logs))
	}
	if model.Warmup {
		if err := m.warmup(ctx, model); err != nil {
			if ctx.Err() == nil && !m.ready(ctx, model) {
				err = died{err}
			}
			logs := m.logs(model, env)
			m.cleanup(model)
			return fmt.Errorf("%s failed the warm-up: %w%s", model.Name, err, block(logs))
		}
	}
	if err := m.save(&loadedState{Model: model.ID, Hash: model.Hash(), StartedAt: m.Now().UTC()}); err != nil {
		m.log.Warn("cannot write loaded.json", "err", err)
	}
	m.log.Info("model server ready", "model", model.ID, "took_ms", m.Now().Sub(t0).Milliseconds())
	return nil
}

// taken tells whether a server that is not ours answers at the address of the
// model: one started by hand, or left by a Pforte that was killed. Ours could
// not bind there, and the other one would pass for it. A server just stopped
// gets a moment to go.
func (m *Manager) taken(ctx context.Context, model *config.Model) bool {
	for range 3 {
		if !m.ready(ctx, model) {
			return false
		}
		if sleep(ctx, m.PollReady) != nil {
			return false // the start reports the end of ctx
		}
	}
	return true
}

func (m *Manager) waitReady(ctx context.Context, model *config.Model, env []string) error {
	lastAlive := m.Now()
	for {
		if m.ready(ctx, model) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("not ready after %s", model.StartTimeout.Duration)
			}
			return err
		}
		if len(model.Cmd) > 0 && m.procExited(model.ID) {
			return died{errors.New("the server exited")}
		}
		if len(model.Alive) > 0 && m.Now().Sub(lastAlive) >= m.AliveEvery {
			lastAlive = m.Now()
			if _, err := run(ctx, model.Alive, env); err != nil && ctx.Err() == nil {
				return died{errors.New("the server is not running any more")}
			}
		}
		if err := sleep(ctx, m.PollReady); err != nil {
			continue // the next round reports the end of ctx
		}
	}
}

func (m *Manager) ready(ctx context.Context, model *config.Model) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	up := m.ups[model.ID]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, up.URL(model.ReadyPath), nil)
	if err != nil {
		return false
	}
	resp, err := up.HTTP.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// warmup sends one short request: the first one prepares the kernels.
func (m *Manager) warmup(ctx context.Context, model *config.Model) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	body, _ := json.Marshal(map[string]any{
		"model":      model.ID,
		"messages":   []map[string]string{{"role": "user", "content": "Hi"}},
		"max_tokens": 8,
		"stream":     false,
	})
	up := m.ups[model.ID]
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, up.URL("/v1/chat/completions"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := up.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(io.LimitReader(resp.Body, 2000))
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(buf.String()))
	}
	return nil
}

// Stop stops the server of a model.
func (m *Manager) Stop(ctx context.Context, id string) error {
	model, ok := m.cfg.Model(id)
	if !ok {
		m.forget(id)
		return fmt.Errorf("the model %s is not configured any more; stop its server by hand", id)
	}
	err := m.stopModel(ctx, model)
	m.forget(id)
	if err == nil {
		m.log.Info("model server stopped", "model", id)
	}
	return err
}

func (m *Manager) stopModel(ctx context.Context, model *config.Model) error {
	if len(model.Cmd) > 0 {
		m.killProc(model.ID, model.StopTimeout.Duration)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, model.StopTimeout.Duration)
	defer cancel()
	if out, err := run(ctx, model.Stop, environ(model.Env)); err != nil {
		return fmt.Errorf("the stop command failed: %v%s", err, block(out))
	}
	return nil
}

// cleanup stops what a failed start left, even when its context ended.
func (m *Manager) cleanup(model *config.Model) {
	ctx, cancel := context.WithTimeout(context.Background(), model.StopTimeout.Duration)
	defer cancel()
	if err := m.stopModel(ctx, model); err != nil {
		m.log.Warn("cleaning up after a failed start failed", "model", model.ID, "err", err)
	}
	m.forget(model.ID)
}

// Adopted checks the server left by the last Pforte: the model when it
// still answers. One that does not answer is stopped.
func (m *Manager) Adopted(ctx context.Context) (string, bool) {
	cur := m.current()
	if cur == nil {
		return "", false
	}
	model, ok := m.cfg.Model(cur.Model)
	switch {
	case !ok:
		m.log.Warn("a model that is not configured any more may still run", "model", cur.Model)
		m.forget(cur.Model)
		return "", false
	case len(model.Cmd) > 0:
		// its process ended with the last Pforte
		m.forget(cur.Model)
		return "", false
	case m.ready(ctx, model):
		m.log.Info("model still running from before the start, keeping it", "model", model.ID)
		return model.ID, true
	}
	m.log.Info("stopping a model server that does not answer", "model", model.ID)
	if err := m.Stop(ctx, model.ID); err != nil {
		m.log.Warn("stopping it failed", "model", model.ID, "err", err)
	}
	return "", false
}

// Shutdown ends a server the Pforte runs itself; servers started with
// start keep running for the next Pforte.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	id := m.procModel
	running := m.proc != nil
	m.mu.Unlock()
	if !running {
		return
	}
	if model, ok := m.cfg.Model(id); ok {
		m.killProc(id, model.StopTimeout.Duration)
	}
	m.forget(id)
}

// --- the memory guard -------------------------------------------------------------

// Guard reads the free RAM every guard_interval. Below guard_gb someone
// loads on top of the model and the machine is about to run out of memory:
// memory the GPU holds can neither be swapped nor be seen by the OOM
// killer, so it would hang. Then the guard stops the model at once (when
// active says one is loaded or loading) and tells gone why.
func (m *Manager) Guard(ctx context.Context, active func() bool, gone func(reason string)) {
	gb := m.cfg.Memory.GuardGB
	if m.probe == nil || gb <= 0 {
		return
	}
	threshold := int64(gb * memory.GiB)
	tick := time.NewTicker(m.cfg.Memory.GuardInterval.Duration)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		r, err := m.probe.Read()
		// a sensor that fails is no reason to stop anything
		if err != nil || r.RAMAvailable >= threshold || !active() {
			continue
		}
		m.log.Warn("memory low, stopping the model", "available_mib", r.RAMAvailable>>20)
		if m.Evict(r.RAMAvailable) {
			gone(EvictionReason(m.LastEviction()))
		}
	}
}

// Evict stops the model now, the running one or the one starting, and
// notes why first, so whoever sees it gone also sees the reason.
func (m *Manager) Evict(available int64) bool {
	m.mu.Lock()
	target := m.starting
	m.mu.Unlock()
	if target == "" {
		if cur := m.current(); cur != nil {
			target = cur.Model
		}
	}
	if target == "" {
		return false
	}
	m.mu.Lock()
	m.eviction = &api.Eviction{At: m.Now(), Model: target, AvailableBytes: available}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.Stop(ctx, target); err != nil {
		m.log.Error("stopping the model for the guard failed", "model", target, "err", err)
	}
	return true
}

// LastEviction is the last stop by the guard, nil before.
func (m *Manager) LastEviction() *api.Eviction {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.eviction == nil {
		return nil
	}
	ev := *m.eviction
	return &ev
}

// EvictionReason says why the guard stopped the model.
func EvictionReason(ev *api.Eviction) string {
	if ev == nil {
		return "The RAM ran short; the Pforte stopped the model so the machine would not hang."
	}
	return fmt.Sprintf("The RAM ran short (%.1f GiB free); the Pforte stopped %s so the machine would not hang. It is loaded again once the memory is free.",
		float64(ev.AvailableBytes)/memory.GiB, ev.Model)
}

// --- a server the Pforte runs itself (cmd) ------------------------------------------

func (m *Manager) spawn(model *config.Model, env []string) error {
	cmd := exec.Command(model.Cmd[0], model.Cmd[1:]...)
	cmd.Env = env
	t := newTail(64 << 10)
	cmd.Stdout, cmd.Stderr = t, t
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	m.mu.Lock()
	m.proc, m.procModel, m.procDone, m.procTail, m.stoppingProc = cmd, model.ID, done, t, false
	m.mu.Unlock()
	go func() {
		err := cmd.Wait()
		close(done)
		m.mu.Lock()
		expected := m.stoppingProc || m.proc != cmd
		if m.proc == cmd {
			m.proc = nil
		}
		m.mu.Unlock()
		if expected {
			return
		}
		m.forget(model.ID)
		m.log.Warn("model server exited", "model", model.ID, "err", err)
		if m.Gone != nil {
			m.Gone(model.ID, "its process exited")
		}
	}()
	return nil
}

func (m *Manager) procExited(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc == nil || m.procModel != id {
		return true
	}
	select {
	case <-m.procDone:
		return true
	default:
		return false
	}
}

func (m *Manager) killProc(id string, grace time.Duration) {
	m.mu.Lock()
	cmd, done := m.proc, m.procDone
	if cmd == nil || m.procModel != id {
		m.mu.Unlock()
		return
	}
	m.stoppingProc = true
	m.mu.Unlock()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(grace):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

func (m *Manager) logs(model *config.Model, env []string) string {
	if len(model.Cmd) > 0 {
		m.mu.Lock()
		t := m.procTail
		m.mu.Unlock()
		if t != nil {
			return t.String()
		}
		return ""
	}
	if len(model.Logs) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := run(ctx, model.Logs, env)
	return out
}

// --- loaded.json ---------------------------------------------------------------------

func (m *Manager) statePath() string { return filepath.Join(m.cfg.StateDir, "loaded.json") }

func (m *Manager) current() *loadedState {
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		return nil
	}
	var st loadedState
	if json.Unmarshal(data, &st) != nil || st.Model == "" {
		return nil
	}
	return &st
}

func (m *Manager) save(st *loadedState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.cfg.StateDir, 0o700); err != nil {
		return err
	}
	tmp := m.statePath() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath())
}

func (m *Manager) forget(id string) {
	if cur := m.current(); cur != nil && cur.Model == id {
		_ = os.Remove(m.statePath())
	}
}

// --- helpers -----------------------------------------------------------------------

// run runs a command to its end and returns the end of its output.
func run(ctx context.Context, argv []string, env []string) (string, error) {
	if len(argv) == 0 {
		return "", nil
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	out := newTail(64 << 10)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	return out.String(), err
}

func environ(extra map[string]string) []string {
	env := os.Environ()
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+config.Expand(extra[k]))
	}
	return env
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// block is the end of an output for an error message.
func block(out string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	if len(out) > 2000 {
		out = "…" + out[len(out)-2000:]
	}
	return "\n" + out
}

func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// tail keeps the last bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTail(max int) *tail { return &tail{max: max} }

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
