package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeRoot is a machine with 121 GiB RAM and an amdgpu card as card1.
func fakeRoot(t *testing.T) string {
	root := t.TempDir()
	write(t, filepath.Join(root, "proc", "meminfo"), "MemTotal:       126877696 kB\nMemFree:         1000 kB\nMemAvailable:   52428800 kB\nCmaFree:          1048576 kB\n")
	dev := filepath.Join(root, "sys", "class", "drm", "card1", "device")
	write(t, filepath.Join(dev, "mem_info_vram_total"), "2147483648\n")
	write(t, filepath.Join(dev, "mem_info_vram_used"), "1073741824\n")
	write(t, filepath.Join(dev, "mem_info_gtt_total"), "103079215104\n")
	write(t, filepath.Join(dev, "mem_info_gtt_used"), "42949672960\n")
	if err := os.MkdirAll(filepath.Join(root, "sys", "class", "drm", "card0"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReadsRAMAndTheCard(t *testing.T) {
	r, err := (&Linux{Root: fakeRoot(t), GPU: true}).Read()
	if err != nil {
		t.Fatal(err)
	}
	if r.Card != "card1" || r.RAMAvailable != 49*GiB || r.GTTTotal != 96*GiB || r.VRAMUsed != GiB || r.RAMTotal != 126877696*1024 {
		t.Fatalf("reading = %+v", r)
	}
	if _, err := (&Linux{Root: t.TempDir(), GPU: true}).Read(); err == nil {
		t.Fatal("read a machine without meminfo")
	}
}

func TestUsableAndCheck(t *testing.T) {
	r, _ := (&Linux{Root: fakeRoot(t), GPU: true}).Read()
	// 1 GiB VRAM free; GTT: 56 GiB free, but only 49 - 8 = 41 GiB of RAM
	if got := Usable(r, 8); got != 42*GiB {
		t.Fatalf("usable = %d GiB", got/GiB)
	}
	res := Reserves{ReserveGB: 2, RAMReserveGB: 8}
	if ok, why := Check(r, "Small", 40, res); !ok {
		t.Fatalf("40 GiB should fit: %s", why)
	}
	ok, why := Check(r, "Big", 84.5, res)
	if ok || !strings.Contains(why, "Not enough memory free for Big: it needs about 84.5 GiB plus 2.0 GiB reserve, 42.0 GiB are free") ||
		!strings.Contains(why, "41.0 GiB GTT: 56.0 of 96.0 GiB free, but at most the free RAM of 49.0 GiB minus the 8.0 GiB RAM reserve") {
		t.Fatalf("check = %v %s", ok, why)
	}
	ram := Reading{RAMTotal: 64 * GiB, RAMAvailable: 20 * GiB}
	if ok, why := Check(ram, "Mid", 16, res); ok || !strings.Contains(why, "20.0 GiB RAM available minus the 8.0 GiB RAM reserve") {
		t.Fatalf("ram check = %v %s", ok, why)
	}
}
