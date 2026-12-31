// Package admin is the admin API of the Pforte on a Unix socket that only
// its user may open: the status for `pforte top`, the clients and their
// keys, leases and the activity of the clients.
package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/backend"
	"github.com/alan-turing-gmbh/pforte/internal/clients"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/memory"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
)

// Version is set by main.
var Version = "dev"

// Server answers the admin API.
type Server struct {
	cfg       *config.Config
	clients   *clients.Store
	sched     *sched.Scheduler
	stats     *stats.Stats
	probe     memory.Probe
	backend   *backend.Manager
	log       *slog.Logger
	startedAt time.Time
	now       func() time.Time

	mu     sync.Mutex
	leases map[uint64]*lease
}

type lease struct {
	ticket  *sched.Ticket
	ttl     time.Duration
	expires time.Time
}

// New makes the admin API; backend may be nil (tests).
func New(cfg *config.Config, cs *clients.Store, s *sched.Scheduler, st *stats.Stats, probe memory.Probe, b *backend.Manager, log *slog.Logger) *Server {
	return &Server{
		cfg:       cfg,
		clients:   cs,
		sched:     s,
		stats:     st,
		probe:     probe,
		backend:   b,
		log:       log,
		startedAt: time.Now(),
		now:       time.Now,
		leases:    map[uint64]*lease{},
	}
}

// Listen opens the Unix socket: the directory for this user only, the
// socket with mode 0600.
func Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return nil, fmt.Errorf("another Pforte answers on %s", path)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Handler is the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("GET /v1/clients", s.listClients)
	mux.HandleFunc("POST /v1/clients", s.createClient)
	mux.HandleFunc("PATCH /v1/clients/{name}", s.updateClient)
	mux.HandleFunc("POST /v1/clients/{name}/key", s.renewKey)
	mux.HandleFunc("DELETE /v1/clients/{name}", s.deleteClient)
	mux.HandleFunc("POST /v1/leases", s.createLease)
	mux.HandleFunc("GET /v1/leases/{id}", s.getLease)
	mux.HandleFunc("DELETE /v1/leases/{id}", s.deleteLease)
	mux.HandleFunc("GET /v1/activity", s.activity)
	mux.HandleFunc("POST /v1/unload", s.unload)
	return mux
}

// --- status ----------------------------------------------------------------------

// Status puts together what `pforte top` shows.
func (s *Server) Status() api.Status {
	st := s.sched.Status()
	st.Version = Version
	st.StartedAt = s.startedAt
	st.Now = s.now()
	st.Listen = s.cfg.Listen
	if st.Slots == 0 && len(s.cfg.Models) > 0 {
		st.Slots = s.cfg.Models[0].Slots
	}

	byClient, totals, recent := s.stats.Snapshot()
	st.Totals = totals
	st.Recent = recent
	if len(st.Recent) > 50 {
		st.Recent = st.Recent[:50]
	}
	running, waiting := map[string]int{}, map[string]int{}
	for _, t := range st.Running {
		running[t.Client]++
	}
	for _, t := range st.Waiting {
		waiting[t.Client]++
	}
	st.Clients = []api.Client{}
	for _, c := range s.clients.List() {
		v := clientView(c)
		v.Running, v.Waiting, v.Stats = running[c.Name], waiting[c.Name], byClient[c.Name]
		st.Clients = append(st.Clients, v)
	}

	if s.probe != nil {
		if r, err := s.probe.Read(); err == nil {
			st.Memory = &api.Memory{
				RAMTotal: r.RAMTotal, RAMAvailable: r.RAMAvailable, GPU: r.GPU, Card: r.Card,
				VRAMTotal: r.VRAMTotal, VRAMUsed: r.VRAMUsed, GTTTotal: r.GTTTotal, GTTUsed: r.GTTUsed,
			}
		} else {
			st.MemoryError = err.Error()
		}
	}
	if s.backend != nil {
		st.LastEviction = s.backend.LastEviction()
	}
	st.Models = s.modelInfos()
	return st
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Status())
}

func (s *Server) modelInfos() []api.ModelInfo {
	out := []api.ModelInfo{}
	for _, m := range s.cfg.Models {
		aliases := m.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		out = append(out, api.ModelInfo{
			ID: m.ID, Name: m.Name, Aliases: aliases, Slots: m.Slots, NeedsGB: m.NeedsGB,
			Upstream: m.Upstream, Cmd: m.Cmd, Start: m.Start, Stop: m.Stop, ConfigHash: m.Hash(),
		})
	}
	return out
}

func (s *Server) models(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.modelInfos())
}

// --- clients ---------------------------------------------------------------------

func clientView(c clients.Client) api.Client {
	return api.Client{
		Name: c.Name, Label: c.Label, Priority: c.Priority, MaxParallel: c.MaxParallel,
		Active: c.Active, KeyHint: c.KeyHint, CreatedAt: c.CreatedAt, LastUsedAt: c.LastUsedAt,
	}
}

func (s *Server) listClients(w http.ResponseWriter, _ *http.Request) {
	out := []api.Client{}
	for _, c := range s.clients.List() {
		out = append(out, clientView(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createClient(w http.ResponseWriter, r *http.Request) {
	var req api.NewClient
	if !readJSON(w, r, &req) {
		return
	}
	c, key, err := s.clients.Create(req.Name, req.Label, req.Priority, req.MaxParallel)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.log.Info("client created", "client", c.Name, "priority", c.Priority, "max_parallel", c.MaxParallel)
	writeJSON(w, http.StatusCreated, api.ClientWithKey{Client: clientView(c), Key: key})
}

func (s *Server) updateClient(w http.ResponseWriter, r *http.Request) {
	var req api.ClientPatch
	if !readJSON(w, r, &req) {
		return
	}
	c, err := s.clients.Update(r.PathValue("name"), clients.Patch{
		Label: req.Label, Priority: req.Priority, MaxParallel: req.MaxParallel, Active: req.Active,
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.log.Info("client changed", "client", c.Name, "priority", c.Priority, "max_parallel", c.MaxParallel, "active", c.Active)
	writeJSON(w, http.StatusOK, clientView(c))
}

func (s *Server) renewKey(w http.ResponseWriter, r *http.Request) {
	c, key, err := s.clients.RenewKey(r.PathValue("name"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.log.Info("client got a new key", "client", c.Name)
	writeJSON(w, http.StatusOK, api.ClientWithKey{Client: clientView(c), Key: key})
}

func (s *Server) deleteClient(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.clients.Delete(name); err != nil {
		writeStoreError(w, err)
		return
	}
	s.log.Info("client deleted", "client", name)
	w.WriteHeader(http.StatusNoContent)
}

func writeStoreError(w http.ResponseWriter, err error) {
	var verr clients.ValidationError
	switch {
	case errors.Is(err, clients.ErrNotFound):
		writeJSON(w, http.StatusNotFound, api.Error{Error: "no such client"})
	case errors.As(err, &verr):
		writeJSON(w, http.StatusUnprocessableEntity, api.Error{Error: verr.Error(), Fields: verr})
	default:
		writeJSON(w, http.StatusInternalServerError, api.Error{Error: err.Error()})
	}
}

// --- leases ----------------------------------------------------------------------

// A lease keeps a model loaded for a client: it waits like a request, but
// holds no slot. It ends when it is deleted or not asked for within its
// time to live (2 minutes by default), so a lease of a program that died
// does not keep the model forever.
func (s *Server) createLease(w http.ResponseWriter, r *http.Request) {
	var req api.NewLease
	if !readJSON(w, r, &req) {
		return
	}
	c, err := s.clients.Get(req.Client)
	if err != nil || !c.Active {
		writeJSON(w, http.StatusUnprocessableEntity, api.Error{Error: fmt.Sprintf("no active client %q", req.Client)})
		return
	}
	model, ok := s.cfg.Model(req.Model)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, api.Error{Error: fmt.Sprintf("unknown model %q", req.Model)})
		return
	}
	ttl := 2 * time.Minute
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	t := s.sched.Enqueue(sched.Lease, sched.Client{
		Name: c.Name, Label: c.Label, Priority: c.Priority, MaxParallel: c.MaxParallel,
	}, model.ID, nil)
	l := &lease{ticket: t, ttl: ttl, expires: s.now().Add(ttl)}
	s.mu.Lock()
	s.leases[t.ID] = l
	s.mu.Unlock()
	writeJSON(w, http.StatusCreated, s.leaseView(l))
}

func (s *Server) getLease(w http.ResponseWriter, r *http.Request) {
	l := s.findLease(w, r)
	if l == nil {
		return
	}
	s.mu.Lock()
	l.expires = s.now().Add(l.ttl)
	s.mu.Unlock()
	v := s.leaseView(l)
	if v.State == "failed" {
		s.mu.Lock()
		delete(s.leases, l.ticket.ID)
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deleteLease(w http.ResponseWriter, r *http.Request) {
	l := s.findLease(w, r)
	if l == nil {
		return
	}
	s.mu.Lock()
	delete(s.leases, l.ticket.ID)
	s.mu.Unlock()
	s.sched.Release(l.ticket)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) findLease(w http.ResponseWriter, r *http.Request) *lease {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err == nil {
		s.mu.Lock()
		l := s.leases[id]
		s.mu.Unlock()
		if l != nil {
			return l
		}
	}
	writeJSON(w, http.StatusNotFound, api.Error{Error: "no such lease"})
	return nil
}

func (s *Server) leaseView(l *lease) api.Lease {
	t := l.ticket
	v := api.Lease{ID: t.ID, Client: t.Client.Name, Model: t.Model}
	s.mu.Lock()
	v.ExpiresAt = l.expires
	s.mu.Unlock()
	granted, err := s.sched.Granted(t)
	switch {
	case err != nil:
		v.State, v.Error = "failed", err.Error()
	case granted:
		v.State = "ready"
	default:
		v.State, v.Reason = "waiting", s.sched.Why(t)
	}
	return v
}

// ExpireLeases ends the leases nobody asked for within their time to live.
func (s *Server) ExpireLeases() {
	now := s.now()
	var expired []*lease
	s.mu.Lock()
	for id, l := range s.leases {
		if now.After(l.expires) {
			expired = append(expired, l)
			delete(s.leases, id)
		}
	}
	s.mu.Unlock()
	for _, l := range expired {
		s.log.Info("lease expired", "client", l.ticket.Client.Name, "model", l.ticket.Model)
		s.sched.Release(l.ticket)
	}
}

// --- activity and unload ---------------------------------------------------------

// activity counts the requests of the other clients since a time: GET
// /v1/activity?since=2026-12-19T18:00:00Z&exclude=bench.
func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	since, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("since"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, api.Error{Error: "since must be an RFC 3339 time"})
		return
	}
	writeJSON(w, http.StatusOK, s.sched.Activity(since, r.URL.Query().Get("exclude")))
}

func (s *Server) unload(w http.ResponseWriter, _ *http.Request) {
	if err := s.sched.Unload(); err != nil {
		writeJSON(w, http.StatusConflict, api.Error{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- helpers ---------------------------------------------------------------------

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, api.Error{Error: "bad JSON: " + err.Error()})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
