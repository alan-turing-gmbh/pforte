package config

import (
	"strings"
	"testing"
	"time"
)

const minimal = `
[[models]]
id = "m"
upstream = "unix:///run/m.sock"
cmd = ["llama-server", "-m", "~/models/m.gguf"]
`

func TestDefaults(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7")
	c, err := Parse(minimal)
	if err != nil {
		t.Fatal(err)
	}
	m := c.Models[0]
	if c.Listen != "127.0.0.1:7810" || c.IdleStop.Duration != 30*time.Minute || c.QueueTimeout.Duration != 10*time.Minute ||
		c.AdminSocket != "/run/user/7/pforte/admin.sock" || c.Memory.Probe != "auto" || c.Memory.GuardGB != 0 {
		t.Fatalf("config = %+v", c)
	}
	if m.Name != "m" || m.Slots != 1 || m.ReadyPath != "/health" || strings.HasPrefix(m.Cmd[2], "~") || m.Linger.Duration != 0 {
		t.Fatalf("model = %+v", m)
	}
	if c.Memory.ReserveGB != 2 || c.Memory.RAMReserveGB != 8 {
		t.Fatalf("memory = %+v", c.Memory)
	}
}

// Where zero says something, the default must not replace it.
func TestAZeroInTheFileStays(t *testing.T) {
	c, err := Parse("idle_stop = \"0s\"\n[memory]\nreserve_gb = 0\nram_reserve_gb = 0.0\n" + minimal)
	if err != nil {
		t.Fatal(err)
	}
	if c.IdleStop.Duration != 0 || c.Memory.ReserveGB != 0 || c.Memory.RAMReserveGB != 0 {
		t.Fatalf("config = %+v", c)
	}
}

func TestModelLookupAndHash(t *testing.T) {
	c, err := Parse(`
[[models]]
id = "big-model-3.8-next"
aliases = ["big-model"]
upstream = "http://127.0.0.1:8080"
start = ["start.sh"]
stop = ["stop.sh"]
slots = 2
`)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Model("big-model")
	if !ok || m.ID != "big-model-3.8-next" {
		t.Fatalf("lookup = %+v", m)
	}
	h := m.Hash()
	m.Slots, m.Linger.Duration = 4, 3*time.Minute
	if m.Hash() != h {
		t.Fatal("slots or linger changed the hash")
	}
	m.Start = []string{"start.sh", "-x"}
	if m.Hash() == h {
		t.Fatal("the start command did not change the hash")
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"listn = \"x\"\n" + minimal: "unknown settings: listn",
		"":                          "no models",
		`[[models]]
id = "a"
upstream = "ftp://x"
cmd = ["x"]`: "must be http://, https:// or unix://",
		`[[models]]
id = "a"
upstream = "unix://rel.sock"
cmd = ["x"]`: "unix:///absolute",
		`[[models]]
id = "a"
upstream = "http://x"
start = ["x"]`: "start needs a stop command",
		`[[models]]
id = "a"
upstream = "http://x"`: "needs cmd, or start and stop",
		`[[models]]
id = "a"
aliases = ["b"]
upstream = "http://x"
cmd = ["x"]
[[models]]
id = "b"
upstream = "http://y"
cmd = ["y"]`: `the name "b" is taken by model "a"`,
		"[memory]\nprobe = \"gpu\"\n" + minimal: "memory.probe must be",
		minimal + "linger = \"-1m\"\n":          "linger must not be negative",
	}
	for text, want := range cases {
		_, err := Parse(text)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: err = %v, want %q", text, err, want)
		}
	}
}
