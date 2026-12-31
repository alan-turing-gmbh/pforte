// Command pforte is a gate in front of local language models: one queue
// with priorities for every client, models loaded on demand and stopped
// when idle, a guard for the memory, and `pforte top` to watch it all.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/alan-turing-gmbh/pforte/examples"
	"github.com/alan-turing-gmbh/pforte/internal/admin"
	"github.com/alan-turing-gmbh/pforte/internal/api"
	"github.com/alan-turing-gmbh/pforte/internal/backend"
	"github.com/alan-turing-gmbh/pforte/internal/clients"
	"github.com/alan-turing-gmbh/pforte/internal/config"
	"github.com/alan-turing-gmbh/pforte/internal/front"
	"github.com/alan-turing-gmbh/pforte/internal/memory"
	"github.com/alan-turing-gmbh/pforte/internal/sched"
	"github.com/alan-turing-gmbh/pforte/internal/stats"
	"github.com/alan-turing-gmbh/pforte/internal/top"
)

// version is set at build time: -ldflags "-X main.version=…". The linker only
// fills a variable without a value, so main asks for the version Go wrote into
// the binary when it is empty.
var version string

// builtVersion is the tag for `go install …@v0.1.0`, and a version with date
// and commit in between.
func builtVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev"
}

const usage = `pforte: a gate in front of local language models

Usage:
  pforte example                     print a configuration to start from
  pforte serve                       run the Pforte
  pforte top                         watch it live, like top
  pforte status [-json]              what runs right now
  pforte client list                 the clients
  pforte client add NAME [-label TEXT] [-priority N] [-slots N] [-key-file FILE]
  pforte client set NAME [-label TEXT] [-priority N] [-slots N] [-lock|-unlock]
  pforte client key NAME [-key-file FILE]
  pforte client rm NAME
  pforte load MODEL -client NAME [-hold DURATION]
  pforte unload                      stop the model unless someone uses it
  pforte version

Every command takes -config FILE (default: $PFORTE_CONFIG or
~/.config/pforte/pforte.toml); the commands besides serve also take
-socket PATH for the admin socket of a running Pforte.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if version == "" {
		version = builtVersion()
	}
	admin.Version = version
	var err error
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "example":
		fmt.Print(examples.Config)
	case "serve":
		err = serve(args)
	case "top":
		err = topCmd(args)
	case "status":
		err = statusCmd(args)
	case "client", "clients":
		err = clientCmd(args)
	case "load":
		err = loadCmd(args)
	case "unload":
		err = unloadCmd(args)
	case "version", "-version", "--version":
		fmt.Println("pforte", version)
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "pforte: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pforte:", err)
		os.Exit(1)
	}
}

// --- serve -------------------------------------------------------------------------

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "configuration file")
	_ = fs.Parse(args)

	cfg, err := config.Load(*path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no configuration at %s; `pforte example` prints one to start from", *path)
	}
	if err != nil {
		return err
	}
	logger := newLogger()
	slog.SetDefault(logger)

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	cs, err := clients.Open(filepath.Join(cfg.StateDir, "clients.json"))
	if err != nil {
		return err
	}
	probe, err := memory.New(cfg.Memory.Probe, cfg.Memory.Card)
	if err != nil {
		return fmt.Errorf("cannot measure the memory: %w (memory.probe = \"none\" runs without the checks and the guard)", err)
	}
	mgr, err := backend.New(cfg, probe, logger)
	if err != nil {
		return err
	}
	st := stats.New(200)
	model := func(id string) *config.Model { m, _ := cfg.Model(id); return m }
	s := sched.New(mgr, sched.Options{
		IdleStop: cfg.IdleStop.Duration,
		Slots: func(id string) int {
			if m := model(id); m != nil {
				return m.Slots
			}
			return 1
		},
		Name: func(id string) string {
			if m := model(id); m != nil {
				return m.Name
			}
			return id
		},
		Known: func(id string) bool { return model(id) != nil },
		Linger: func(id string) time.Duration {
			if m := model(id); m != nil {
				return m.Linger.Duration
			}
			return 0
		},
		// half, so there is time left to load the other model and answer
		LingerLimit: cfg.QueueTimeout.Duration / 2,
		Logger:      logger,
	})
	mgr.Gone = func(_, reason string) { s.ModelGone(reason) }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	adoptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if id, ok := mgr.Adopted(adoptCtx); ok {
		s.Adopt(id)
	}
	cancel()

	door, err := front.New(cfg, cs, s, st, logger)
	if err != nil {
		return err
	}
	adm := admin.New(cfg, cs, s, st, probe, mgr, logger)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	aln, err := admin.Listen(cfg.AdminSocket)
	if err != nil {
		ln.Close()
		return err
	}
	srv := &http.Server{
		Handler:           door,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          log.New(redacting{os.Stderr}, "http: ", 0),
	}
	asrv := &http.Server{Handler: adm.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go func() { _ = asrv.Serve(aln) }()
	go mgr.Guard(ctx, s.Active, s.ModelGone)
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				adm.ExpireLeases()
			}
		}
	}()
	logger.Info("pforte started", "version", version, "listen", cfg.Listen, "admin", cfg.AdminSocket, "models", len(cfg.Models))

	<-ctx.Done()
	logger.Info("pforte stopping")
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
	_ = srv.Close()
	_ = asrv.Close()
	s.Close()
	mgr.Shutdown()
	_ = os.Remove(cfg.AdminSocket)
	return nil
}

func newLogger() *slog.Logger {
	level := slog.LevelInfo
	if os.Getenv("PFORTE_LOG") == "debug" {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	// journald stamps every line itself
	if os.Getenv("JOURNAL_STREAM") != "" {
		opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

// redacting drops addresses from the error log of the HTTP server: no IP
// addresses in the logs.
type redacting struct{ w io.Writer }

var addrPattern = regexp.MustCompile(`\[[0-9a-fA-F:.]+\](:\d+)?|\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`)

func (r redacting) Write(p []byte) (int, error) {
	_, err := r.w.Write(addrPattern.ReplaceAll(p, []byte("<address>")))
	return len(p), err
}

// --- the admin commands --------------------------------------------------------------

// connect finds the admin socket: -socket, $PFORTE_SOCKET, the
// configuration, or the default.
func connect(fs *flag.FlagSet, args []string) (*admin.Client, []string) {
	path := fs.String("config", config.DefaultPath(), "configuration file")
	socket := fs.String("socket", os.Getenv("PFORTE_SOCKET"), "admin socket of the Pforte")
	_ = fs.Parse(args)
	if *socket == "" {
		if cfg, err := config.Load(*path); err == nil {
			*socket = cfg.AdminSocket
		} else if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			*socket = filepath.Join(dir, "pforte", "admin.sock")
		} else {
			*socket = config.Expand("~/.local/share/pforte/admin.sock")
		}
	}
	return admin.Dial(*socket), fs.Args()
}

func topCmd(args []string) error {
	fs := flag.NewFlagSet("top", flag.ExitOnError)
	interval := fs.Duration("interval", time.Second, "refresh interval")
	once := fs.Bool("once", false, "print one screen and exit")
	c, _ := connect(fs, args)
	if *once {
		st, err := c.Status(context.Background())
		if err != nil {
			return err
		}
		w, h := 120, 50
		color := false
		if term.IsTerminal(int(os.Stdout.Fd())) {
			if tw, th, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
				w, h = tw, th
			}
			color = os.Getenv("NO_COLOR") == ""
		}
		lines := top.Render(&st, nil, w, h, time.Now(), false, top.Style{Color: color})
		lines = lines[:len(lines)-1] // the keys of the live view
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		for _, l := range lines {
			fmt.Println(strings.TrimRight(l, " "))
		}
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return top.Run(ctx, c, *interval)
}

func statusCmd(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the whole status as JSON")
	c, _ := connect(fs, args)
	st, err := c.Status(context.Background())
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	switch {
	case st.Loading != nil:
		fmt.Printf("model:   %s loading", st.Loading.Model)
		if st.Loading.Reason != "" {
			fmt.Printf(" (%s)", st.Loading.Reason)
		}
		fmt.Println()
	case st.Model != nil:
		fmt.Printf("model:   %s %s\n", st.Model.ID, st.Model.State)
	default:
		fmt.Println("model:   none loaded")
	}
	fmt.Printf("slots:   %d of %d busy, %d waiting, %d leases\n", len(st.Running), st.Slots, len(st.Waiting), len(st.Leases))
	fmt.Printf("since start: %d requests, %d errors\n", st.Totals.Requests, st.Totals.Errors)
	return nil
}

func clientCmd(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	ctx := context.Background()
	switch sub {
	case "list", "ls":
		c, _ := connect(flag.NewFlagSet("client list", flag.ExitOnError), rest)
		list, err := c.Clients(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tPRIO\tSLOTS\tACTIVE\tKEY\tLAST USED\tLABEL")
		for _, cl := range list {
			last := "never"
			if cl.LastUsedAt != nil {
				last = cl.LastUsedAt.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "%s\t%d\t%d\t%v\t…%s\t%s\t%s\n", cl.Name, cl.Priority, cl.MaxParallel, cl.Active, cl.KeyHint, last, cl.Label)
		}
		return tw.Flush()

	case "add":
		name, rest := nameArg(rest)
		fs := flag.NewFlagSet("client add", flag.ExitOnError)
		label := fs.String("label", "", "what the client is (shown in the status)")
		prio := fs.Int("priority", clients.DefaultPriority, "priority, higher goes first (0 to 100)")
		slots := fs.Int("slots", 1, "slots the client may hold at once (1 to 16)")
		keyFile := fs.String("key-file", "", "write the key into this file (mode 0600) instead of printing it")
		c, _ := connect(fs, rest)
		if name == "" {
			return errors.New("client add needs a NAME")
		}
		res, err := c.CreateClient(ctx, api.NewClient{Name: name, Label: *label, Priority: prio, MaxParallel: slots})
		if err != nil {
			return err
		}
		return showKey(res, *keyFile)

	case "set":
		name, rest := nameArg(rest)
		fs := flag.NewFlagSet("client set", flag.ExitOnError)
		label := fs.String("label", "", "what the client is")
		prio := fs.Int("priority", -1, "priority (0 to 100)")
		slots := fs.Int("slots", 0, "slots the client may hold at once")
		lock := fs.Bool("lock", false, "turn the client away")
		unlock := fs.Bool("unlock", false, "let the client in again")
		c, _ := connect(fs, rest)
		if name == "" {
			return errors.New("client set needs a NAME")
		}
		var p api.ClientPatch
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "label":
				p.Label = label
			case "priority":
				p.Priority = prio
			case "slots":
				p.MaxParallel = slots
			}
		})
		if *lock || *unlock {
			active := *unlock
			p.Active = &active
		}
		cl, err := c.UpdateClient(ctx, name, p)
		if err != nil {
			return err
		}
		fmt.Printf("%s: priority %d, %d slots, active %v\n", cl.Name, cl.Priority, cl.MaxParallel, cl.Active)
		return nil

	case "key":
		name, rest := nameArg(rest)
		fs := flag.NewFlagSet("client key", flag.ExitOnError)
		keyFile := fs.String("key-file", "", "write the key into this file (mode 0600) instead of printing it")
		c, _ := connect(fs, rest)
		if name == "" {
			return errors.New("client key needs a NAME")
		}
		res, err := c.RenewKey(ctx, name)
		if err != nil {
			return err
		}
		return showKey(res, *keyFile)

	case "rm", "delete":
		name, rest := nameArg(rest)
		c, _ := connect(flag.NewFlagSet("client rm", flag.ExitOnError), rest)
		if name == "" {
			return errors.New("client rm needs a NAME")
		}
		return c.DeleteClient(ctx, name)
	}
	return fmt.Errorf("unknown client command %q", sub)
}

// nameArg takes the NAME before the flags.
func nameArg(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

// showKey prints a new key once, or writes it into a file only its owner
// may read.
func showKey(res api.ClientWithKey, keyFile string) error {
	if keyFile == "" {
		fmt.Fprintf(os.Stderr, "Key of %s (shown only now):\n", res.Client.Name)
		fmt.Println(res.Key)
		return nil
	}
	f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("the key of %s is lost, make a new one with pforte client key: %w", res.Client.Name, err)
	}
	if _, err := f.WriteString(res.Key + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Key of %s written to %s (…%s).\n", res.Client.Name, keyFile, res.Client.KeyHint)
	return nil
}

func loadCmd(args []string) error {
	model, rest := nameArg(args)
	fs := flag.NewFlagSet("load", flag.ExitOnError)
	client := fs.String("client", "", "the client the lease belongs to")
	hold := fs.Duration("hold", 0, "keep the model loaded this long (default: until Ctrl-C)")
	c, _ := connect(fs, rest)
	if model == "" || *client == "" {
		return errors.New("usage: pforte load MODEL -client NAME [-hold DURATION]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	l, err := c.Lease(ctx, api.NewLease{Client: *client, Model: model})
	if err != nil {
		return err
	}
	defer func() { _ = c.ReleaseLease(context.Background(), l.ID) }()
	lastReason := ""
	for l.State == "waiting" {
		if l.Reason != lastReason {
			fmt.Fprintln(os.Stderr, l.Reason)
			lastReason = l.Reason
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
		if l, err = c.LeaseState(ctx, l.ID); err != nil {
			return err
		}
	}
	if l.State == "failed" {
		return errors.New(l.Error)
	}
	if *hold > 0 {
		fmt.Fprintf(os.Stderr, "%s is ready; held for %s.\n", l.Model, *hold)
	} else {
		fmt.Fprintf(os.Stderr, "%s is ready; held until Ctrl-C.\n", l.Model)
	}
	var until <-chan time.Time
	if *hold > 0 {
		until = time.After(*hold)
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-until:
			return nil
		case <-tick.C:
			if _, err := c.LeaseState(ctx, l.ID); err != nil {
				return err
			}
		}
	}
}

func unloadCmd(args []string) error {
	c, _ := connect(flag.NewFlagSet("unload", flag.ExitOnError), args)
	return c.Unload(context.Background())
}
