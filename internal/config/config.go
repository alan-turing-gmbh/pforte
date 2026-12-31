// Package config reads pforte.toml: where the Pforte listens, how much
// memory it leaves free, and the models it serves with the commands that
// start and stop them.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a time.Duration written as "30m" or "1h30m".
type Duration struct{ time.Duration }

// UnmarshalText reads "30m".
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// MarshalText writes "30m0s".
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// Config is the whole file.
type Config struct {
	// Listen is the address of the door for the clients.
	Listen string `toml:"listen"`
	// AdminSocket is the Unix socket of the admin API (status, clients,
	// leases), reachable only for this user.
	AdminSocket string `toml:"admin_socket"`
	// StateDir keeps the clients and what is loaded.
	StateDir string `toml:"state_dir"`
	// IdleStop stops the model this long after the last request (0: never).
	IdleStop Duration `toml:"idle_stop"`
	// QueueTimeout is how long a request waits for a slot before it gets a
	// 503; a client may ask for longer with the header X-Pforte-Max-Wait
	// (seconds), up to MaxQueueTimeout.
	QueueTimeout    Duration `toml:"queue_timeout"`
	MaxQueueTimeout Duration `toml:"max_queue_timeout"`
	// UpstreamTimeout is how long the model server may take for the first
	// byte of its answer (a long prompt takes a while).
	UpstreamTimeout Duration `toml:"upstream_timeout"`
	// MaxBodyMB limits the size of a request.
	MaxBodyMB int `toml:"max_body_mb"`

	Memory Memory  `toml:"memory"`
	Models []Model `toml:"models"`

	// Path is where the file was read from.
	Path string `toml:"-"`
}

// Memory says how much memory a model must leave free and when the guard
// stops it.
type Memory struct {
	// Probe is "auto" (amdgpu when there is such a card, else ram),
	// "amdgpu" (VRAM and GTT from sysfs, plus the RAM), "ram" (only
	// /proc/meminfo) or "none" (no checks, no guard).
	Probe string `toml:"probe"`
	// Card is the amdgpu card ("card0"); empty: the first one found.
	Card string `toml:"card"`
	// ReserveGB is kept free on top of what a model needs (GiB).
	ReserveGB float64 `toml:"reserve_gb"`
	// RAMReserveGB is RAM kept free beside a model: on unified memory the
	// GPU's GTT comes out of the RAM (GiB).
	RAMReserveGB float64 `toml:"ram_reserve_gb"`
	// GuardGB: when the free RAM falls below this, the guard stops the
	// model at once, before the machine runs out of memory (GiB, 0: off).
	GuardGB       float64  `toml:"guard_gb"`
	GuardInterval Duration `toml:"guard_interval"`
	// Wait is how long a load waits for free memory before it fails.
	Wait Duration `toml:"wait"`
}

// Model is one model and how to run it.
type Model struct {
	// ID is the name clients ask for and the model server serves.
	ID string `toml:"id"`
	// Name is shown in the status.
	Name string `toml:"name"`
	// Aliases are further names clients may use; requests go on with the ID.
	Aliases []string `toml:"aliases"`
	// Upstream is the base URL of the model server: http://127.0.0.1:8080
	// or unix:///path/to/server.sock.
	Upstream string `toml:"upstream"`
	// Slots is how many requests the server works on at once.
	Slots int `toml:"slots"`
	// NeedsGB is the memory the model takes when loaded (GiB); 0: no check.
	NeedsGB float64 `toml:"needs_gb"`
	// Linger keeps the model loaded this long after a request for the next
	// one of the same client, although others want another model. Clients
	// with a higher priority do not wait for it, the others at most half of
	// QueueTimeout.
	Linger Duration `toml:"linger"`

	// Either Cmd, a server the Pforte runs and stops itself (llama-server,
	// say), or Start and Stop, commands that start a server in the
	// background and stop it (docker run -d, say).
	Cmd   []string `toml:"cmd"`
	Start []string `toml:"start"`
	Stop  []string `toml:"stop"`
	// Alive (optional) exits 0 while a started server still runs, so a
	// crash during the start shows at once; Logs (optional) prints its last
	// lines for the error message.
	Alive []string          `toml:"alive"`
	Logs  []string          `toml:"logs"`
	Env   map[string]string `toml:"env"`

	// ReadyPath answers 200 once the server can serve.
	ReadyPath    string   `toml:"ready_path"`
	StartTimeout Duration `toml:"start_timeout"`
	StopTimeout  Duration `toml:"stop_timeout"`
	// Warmup sends one short request after the start, so the first real
	// one does not pay for it.
	Warmup bool `toml:"warmup"`
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// DefaultPath is $PFORTE_CONFIG, else pforte/pforte.toml in the user's
// config directory.
func DefaultPath() string {
	if p := os.Getenv("PFORTE_CONFIG"); p != "" {
		return p
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "pforte", "pforte.toml")
	}
	return filepath.Join(home(), ".config", "pforte", "pforte.toml")
}

// Load reads and checks a file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Path = path
	return c, nil
}

// Parse reads and checks a configuration.
func Parse(text string) (*Config, error) {
	var c Config
	md, err := toml.Decode(text, &c)
	if err != nil {
		return nil, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("unknown settings: %s", strings.Join(keys, ", "))
	}
	c.defaults(md.IsDefined)
	if err := c.check(); err != nil {
		return nil, err
	}
	return &c, nil
}

// defaults fills in what the file leaves out. Where a zero says something
// (no idle stop, no reserve), only a missing setting gets the default.
func (c *Config) defaults(set func(key ...string) bool) {
	or := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	orDur := func(d *Duration, v time.Duration) {
		if d.Duration == 0 {
			d.Duration = v
		}
	}
	or(&c.Listen, "127.0.0.1:7810")
	if c.StateDir == "" {
		if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
			c.StateDir = filepath.Join(dir, "pforte")
		} else {
			c.StateDir = filepath.Join(home(), ".local", "share", "pforte")
		}
	}
	c.StateDir = Expand(c.StateDir)
	if c.AdminSocket == "" {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			c.AdminSocket = filepath.Join(dir, "pforte", "admin.sock")
		} else {
			c.AdminSocket = filepath.Join(c.StateDir, "admin.sock")
		}
	}
	c.AdminSocket = Expand(c.AdminSocket)
	if !set("idle_stop") {
		c.IdleStop.Duration = 30 * time.Minute
	}
	orDur(&c.QueueTimeout, 10*time.Minute)
	orDur(&c.MaxQueueTimeout, 4*time.Hour)
	orDur(&c.UpstreamTimeout, 15*time.Minute)
	if c.MaxBodyMB == 0 {
		c.MaxBodyMB = 50
	}

	or(&c.Memory.Probe, "auto")
	if !set("memory", "reserve_gb") {
		c.Memory.ReserveGB = 2
	}
	if !set("memory", "ram_reserve_gb") {
		c.Memory.RAMReserveGB = 8
	}
	orDur(&c.Memory.GuardInterval, time.Second)
	orDur(&c.Memory.Wait, 2*time.Hour)

	for i := range c.Models {
		m := &c.Models[i]
		or(&m.Name, m.ID)
		if m.Slots == 0 {
			m.Slots = 1
		}
		or(&m.ReadyPath, "/health")
		orDur(&m.StartTimeout, 10*time.Minute)
		orDur(&m.StopTimeout, time.Minute)
		m.Upstream = Expand(m.Upstream)
		for _, argv := range [][]string{m.Cmd, m.Start, m.Stop, m.Alive, m.Logs} {
			for j := range argv {
				argv[j] = Expand(argv[j])
			}
		}
	}
}

func (c *Config) check() error {
	var errs []error
	if c.MaxBodyMB < 1 {
		errs = append(errs, errors.New("max_body_mb must be at least 1"))
	}
	switch c.Memory.Probe {
	case "auto", "amdgpu", "ram", "none":
	default:
		errs = append(errs, fmt.Errorf("memory.probe must be auto, amdgpu, ram or none, not %q", c.Memory.Probe))
	}
	if c.Memory.GuardGB < 0 || c.Memory.ReserveGB < 0 || c.Memory.RAMReserveGB < 0 {
		errs = append(errs, errors.New("memory sizes must not be negative"))
	}
	if len(c.Models) == 0 {
		errs = append(errs, errors.New("no models: add at least one [[models]]"))
	}
	names := map[string]string{}
	for _, m := range c.Models {
		where := fmt.Sprintf("model %q", m.ID)
		if !idPattern.MatchString(m.ID) {
			errs = append(errs, fmt.Errorf("%s: id must be 1 to 128 letters, digits or ._:/@+-", where))
		}
		for _, name := range append([]string{m.ID}, m.Aliases...) {
			if other, ok := names[name]; ok {
				errs = append(errs, fmt.Errorf("%s: the name %q is taken by model %q", where, name, other))
			}
			names[name] = m.ID
		}
		if err := checkUpstream(m.Upstream); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		switch {
		case len(m.Cmd) > 0 && (len(m.Start) > 0 || len(m.Stop) > 0):
			errs = append(errs, fmt.Errorf("%s: either cmd or start and stop, not both", where))
		case len(m.Cmd) == 0 && len(m.Start) == 0:
			errs = append(errs, fmt.Errorf("%s: needs cmd, or start and stop", where))
		case len(m.Start) > 0 && len(m.Stop) == 0:
			errs = append(errs, fmt.Errorf("%s: start needs a stop command", where))
		}
		if m.Slots < 1 || m.Slots > 64 {
			errs = append(errs, fmt.Errorf("%s: slots must be 1 to 64", where))
		}
		if m.NeedsGB < 0 {
			errs = append(errs, fmt.Errorf("%s: needs_gb must not be negative", where))
		}
		if m.Linger.Duration < 0 {
			errs = append(errs, fmt.Errorf("%s: linger must not be negative", where))
		}
		if !strings.HasPrefix(m.ReadyPath, "/") {
			errs = append(errs, fmt.Errorf("%s: ready_path must start with /", where))
		}
	}
	return errors.Join(errs...)
}

func checkUpstream(raw string) error {
	if raw == "" {
		return errors.New("upstream is missing")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("upstream: %w", err)
	}
	switch u.Scheme {
	case "http", "https":
		if u.Host == "" {
			return fmt.Errorf("upstream %q has no host", raw)
		}
	case "unix":
		if !filepath.IsAbs(u.Path) {
			return fmt.Errorf("upstream %q: write unix:///absolute/path.sock", raw)
		}
	default:
		return fmt.Errorf("upstream %q must be http://, https:// or unix://", raw)
	}
	return nil
}

// Model finds a model by its id or an alias.
func (c *Config) Model(name string) (*Model, bool) {
	for i := range c.Models {
		m := &c.Models[i]
		if m.ID == name {
			return m, true
		}
		for _, a := range m.Aliases {
			if a == name {
				return m, true
			}
		}
	}
	return nil, false
}

// Names lists every id and alias, for error messages.
func (c *Config) Names() []string {
	var names []string
	for _, m := range c.Models {
		names = append(names, m.ID)
		names = append(names, m.Aliases...)
	}
	return names
}

// Hash identifies how a model is run: a running server with another hash
// was started with other settings and is started again before use.
func (m *Model) Hash() string {
	data, _ := json.Marshal(struct {
		Upstream string
		Cmd      []string
		Start    []string
		Env      map[string]string
	}{m.Upstream, m.Cmd, m.Start, m.Env})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// Expand replaces a leading ~/ with the home directory and $VAR or ${VAR}
// with the environment.
func Expand(s string) string {
	if s == "~" {
		return home()
	}
	if strings.HasPrefix(s, "~/") {
		s = filepath.Join(home(), s[2:])
	}
	return os.ExpandEnv(s)
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}
