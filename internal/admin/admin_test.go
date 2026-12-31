package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/clients"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
)

type instant struct{}

func (instant) Load(context.Context, string, func(string), func() bool) error { return nil }
func (instant) Stop(context.Context, string) error                            { return nil }

type rig struct {
	srv    *Server
	client *Client
	sched  *sched.Scheduler
	stats  *stats.Stats
	socket string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "pforte-admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg, err := config.Parse(fmt.Sprintf(`
state_dir = %q
[[models]]
id = "big-model"
aliases = ["big"]
upstream = "http://127.0.0.1:1"
slots = 2
needs_gb = 80
start = ["true"]
stop = ["true"]
`, dir))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := clients.Open(filepath.Join(dir, "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := sched.New(instant{}, sched.Options{Slots: func(string) int { return 2 }, Logger: log})
	t.Cleanup(s.Close)
	st := stats.New(10)
	srv := New(cfg, cs, s, st, nil, nil, log)
	socket := filepath.Join(dir, "run", "admin.sock")
	ln, err := Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { hs.Close() })
	return &rig{srv: srv, client: Dial(socket), sched: s, stats: st, socket: socket}
}

func TestTheSocketIsOnlyForTheUser(t *testing.T) {
	r := newRig(t)
	info, err := os.Stat(r.socket)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v %v", info.Mode(), err)
	}
	dir, _ := os.Stat(filepath.Dir(r.socket))
	if dir.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", dir.Mode())
	}
	if _, err := Listen(r.socket); err == nil {
		t.Fatal("a second Pforte took the socket")
	}
}

func TestClients(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	prio := 30
	res, err := r.client.CreateClient(ctx, api.NewClient{Name: "editor", Label: "Editor", Priority: &prio})
	if err != nil || res.Key == "" || res.Client.Priority != 30 || res.Client.KeyHint != res.Key[len(res.Key)-4:] {
		t.Fatalf("create = %+v %v", res, err)
	}
	_, err = r.client.CreateClient(ctx, api.NewClient{Name: "editor"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 422 || apiErr.Fields["name"] != "is taken" {
		t.Fatalf("duplicate: %v", err)
	}
	active := false
	c, err := r.client.UpdateClient(ctx, "editor", api.ClientPatch{Active: &active})
	if err != nil || c.Active {
		t.Fatalf("lock = %+v %v", c, err)
	}
	renewed, err := r.client.RenewKey(ctx, "editor")
	if err != nil || renewed.Key == res.Key {
		t.Fatalf("renew = %v", err)
	}
	list, err := r.client.Clients(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "editor" {
		t.Fatalf("list = %+v %v", list, err)
	}
	if err := r.client.DeleteClient(ctx, "editor"); err != nil {
		t.Fatal(err)
	}
	if err := r.client.DeleteClient(ctx, "editor"); !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestLeases(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.client.Lease(ctx, api.NewLease{Client: "nobody", Model: "big"}); err == nil {
		t.Fatal("lease for an unknown client")
	}
	if _, _, err := r.srv.clients.Create("bench", "Bench", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Lease(ctx, api.NewLease{Client: "bench", Model: "tiny"}); err == nil {
		t.Fatal("lease for an unknown model")
	}
	l, err := r.client.Lease(ctx, api.NewLease{Client: "bench", Model: "big", TTLSeconds: 60})
	if err != nil || l.Model != "big-model" {
		t.Fatalf("lease = %+v %v", l, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for l.State == "waiting" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		l, err = r.client.LeaseState(ctx, l.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if l.State != "ready" {
		t.Fatalf("lease = %+v", l)
	}
	st, _ := r.client.Status(ctx)
	if len(st.Leases) != 1 || st.Leases[0].Client != "bench" {
		t.Fatalf("leases = %+v", st.Leases)
	}
	if err := r.client.ReleaseLease(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.client.Status(ctx); len(st.Leases) != 0 {
		t.Fatalf("leases after release = %+v", st.Leases)
	}

	// a lease nobody asks for runs out
	l, _ = r.client.Lease(ctx, api.NewLease{Client: "bench", Model: "big", TTLSeconds: 60})
	r.srv.ExpireLeases()
	if _, err := r.client.LeaseState(ctx, l.ID); err != nil {
		t.Fatalf("expired too early: %v", err)
	}
	r.srv.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	r.srv.ExpireLeases()
	if _, err := r.client.LeaseState(ctx, l.ID); err == nil {
		t.Fatal("lease still there")
	}
}

func TestStatusActivityAndUnload(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, _, err := r.srv.clients.Create("editor", "Editor", nil, nil); err != nil {
		t.Fatal(err)
	}
	since := time.Now().UTC()
	tk := r.sched.Enqueue(sched.Request, sched.Client{Name: "editor", Label: "Editor", Priority: 20, MaxParallel: 1}, "big-model", stats.NewLive("/v1/chat/completions", true))
	if err := r.sched.Wait(ctx, tk); err != nil {
		t.Fatal(err)
	}
	st, err := r.client.Status(ctx)
	if err != nil || len(st.Running) != 1 || st.Running[0].Path != "/v1/chat/completions" || st.Clients[0].Running != 1 || st.Slots != 2 {
		t.Fatalf("status = %+v %v", st, err)
	}
	if err := r.client.Unload(ctx); err == nil {
		t.Fatal("unloaded while busy")
	}
	r.sched.Release(tk)
	r.stats.Record(api.Request{Client: "editor", Model: "big-model", Status: 200, TokensIn: 10, TokensOut: 5, At: time.Now()})
	st, _ = r.client.Status(ctx)
	if st.Clients[0].Stats.Requests != 1 || len(st.Recent) != 1 || st.Totals.TokensOut != 5 || len(st.Models) != 1 || st.Models[0].ConfigHash == "" {
		t.Fatalf("status = %+v", st)
	}

	var got []api.ClientActivity
	err = r.client.do(ctx, http.MethodGet, "/v1/activity?since="+since.Format(time.RFC3339Nano)+"&exclude=bench", nil, &got)
	if err != nil || len(got) != 1 || got[0].Client != "editor" || got[0].Requests != 1 {
		t.Fatalf("activity = %+v %v", got, err)
	}
	if err := r.client.Unload(ctx); err != nil {
		t.Fatal(err)
	}
}
