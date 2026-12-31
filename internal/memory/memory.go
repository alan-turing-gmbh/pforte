// Package memory reads the free memory of a Linux machine, with the VRAM
// and GTT of an amdgpu card, and decides whether a model fits.
//
// On unified memory (AMD Strix Halo, say) the GPU takes VRAM, set aside by
// the firmware, and GTT, RAM the driver maps for it. GTT comes out of the
// RAM, so it counts only as far as the RAM is free beyond a reserve.
// Memory the GPU holds can neither be swapped nor be seen by the OOM
// killer: when it runs out, the machine hangs. Hence the guard.
package memory

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// GiB is 2^30 bytes.
const GiB = 1 << 30

// Reading is the memory at one moment.
type Reading struct {
	RAMTotal int64
	// RAMAvailable is MemAvailable minus CmaFree: the CMA pool counts as
	// available, but only movable pages may go there.
	RAMAvailable int64

	GPU       bool
	Card      string
	VRAMTotal int64
	VRAMUsed  int64
	GTTTotal  int64
	GTTUsed   int64
}

// Probe reads the memory.
type Probe interface {
	Read() (Reading, error)
}

// Linux reads /proc/meminfo and, with GPU set, the amdgpu files in sysfs.
type Linux struct {
	// Root is "/" (a directory of fake files in tests).
	Root string
	// Card is "card0"; empty: the first card with VRAM files.
	Card string
	GPU  bool
}

// New makes the probe of memory.probe: nil for "none".
func New(kind, card string) (Probe, error) {
	switch kind {
	case "none":
		return nil, nil
	case "ram":
		return &Linux{Root: "/"}, nil
	case "amdgpu":
		p := &Linux{Root: "/", Card: card, GPU: true}
		if _, err := p.Read(); err != nil {
			return nil, err
		}
		return p, nil
	case "auto":
		p := &Linux{Root: "/", Card: card, GPU: true}
		if _, err := p.Read(); err == nil {
			return p, nil
		}
		ram := &Linux{Root: "/"}
		if _, err := ram.Read(); err != nil {
			return nil, err
		}
		return ram, nil
	}
	return nil, fmt.Errorf("unknown memory probe %q", kind)
}

// Read reads the memory now.
func (p *Linux) Read() (Reading, error) {
	var r Reading
	info, err := meminfo(filepath.Join(p.Root, "proc", "meminfo"))
	if err != nil {
		return r, err
	}
	total, okTotal := info["MemTotal"]
	avail, okAvail := info["MemAvailable"]
	if !okTotal || !okAvail {
		return r, errors.New("/proc/meminfo lacks MemTotal or MemAvailable")
	}
	r.RAMTotal = total
	r.RAMAvailable = max(avail-info["CmaFree"], 0)
	if !p.GPU {
		return r, nil
	}
	card := p.Card
	if card == "" {
		if card, err = findCard(p.Root); err != nil {
			return r, err
		}
	}
	dir := filepath.Join(p.Root, "sys", "class", "drm", card, "device")
	vals := map[string]*int64{
		"mem_info_vram_total": &r.VRAMTotal,
		"mem_info_vram_used":  &r.VRAMUsed,
		"mem_info_gtt_total":  &r.GTTTotal,
		"mem_info_gtt_used":   &r.GTTUsed,
	}
	for name, dst := range vals {
		v, err := readInt(filepath.Join(dir, name))
		if err != nil {
			return r, fmt.Errorf("amdgpu %s: %w", card, err)
		}
		*dst = v
	}
	r.GPU, r.Card = true, card
	return r, nil
}

var cardPattern = regexp.MustCompile(`^card[0-9]+$`)

// findCard is the first card with VRAM files: the number may change with a
// reboot (card1 became card0).
func findCard(root string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "sys", "class", "drm"))
	if err != nil {
		return "", fmt.Errorf("no amdgpu card: %w", err)
	}
	var cards []string
	for _, e := range entries {
		if cardPattern.MatchString(e.Name()) {
			cards = append(cards, e.Name())
		}
	}
	sort.Strings(cards)
	for _, c := range cards {
		if _, err := os.Stat(filepath.Join(root, "sys", "class", "drm", c, "device", "mem_info_vram_total")); err == nil {
			return c, nil
		}
	}
	return "", errors.New("no amdgpu card with mem_info_vram_total in /sys/class/drm")
}

// meminfo reads /proc/meminfo in bytes.
func meminfo(path string) (map[string]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fields) > 1 && fields[1] == "kB" {
			v *= 1024
		}
		out[name] = v
	}
	return out, sc.Err()
}

func readInt(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

// Reserves is what stays free beside a model.
type Reserves struct {
	// ReserveGB is kept free on top of what the model needs.
	ReserveGB float64
	// RAMReserveGB is RAM kept free beside GTT.
	RAMReserveGB float64
}

// Usable is what a new model may take: with a GPU the free VRAM plus what
// GTT can still take, at most the free RAM beyond the RAM reserve; without
// one the free RAM beyond the reserve.
func Usable(r Reading, ramReserveGB float64) int64 {
	room := max(r.RAMAvailable-int64(ramReserveGB*GiB), 0)
	if !r.GPU {
		return room
	}
	vramFree := max(r.VRAMTotal-r.VRAMUsed, 0)
	gttFree := max(r.GTTTotal-r.GTTUsed, 0)
	return vramFree + min(gttFree, room)
}

// Check tells whether a model of needsGB fits now; if not, why, in a
// sentence for the people waiting.
func Check(r Reading, name string, needsGB float64, res Reserves) (bool, string) {
	usable := Usable(r, res.RAMReserveGB)
	need := int64((needsGB + res.ReserveGB) * GiB)
	if usable >= need {
		return true, ""
	}
	var detail string
	if r.GPU {
		gttFree := max(r.GTTTotal-r.GTTUsed, 0)
		detail = fmt.Sprintf("%s of %s GiB VRAM, and %s GiB GTT: %s of %s GiB free, but at most the free RAM of %s GiB minus the %s GiB RAM reserve",
			gb(max(r.VRAMTotal-r.VRAMUsed, 0)), gb(r.VRAMTotal),
			gb(min(gttFree, max(r.RAMAvailable-int64(res.RAMReserveGB*GiB), 0))), gb(gttFree), gb(r.GTTTotal),
			gb(r.RAMAvailable), gbf(res.RAMReserveGB))
	} else {
		detail = fmt.Sprintf("%s GiB RAM available minus the %s GiB RAM reserve", gb(r.RAMAvailable), gbf(res.RAMReserveGB))
	}
	return false, fmt.Sprintf("Not enough memory free for %s: it needs about %s GiB plus %s GiB reserve, %s GiB are free (%s).",
		name, gbf(needsGB), gbf(res.ReserveGB), gb(usable), detail)
}

func gb(bytes int64) string { return strconv.FormatFloat(float64(bytes)/GiB, 'f', 1, 64) }
func gbf(v float64) string  { return strconv.FormatFloat(v, 'f', 1, 64) }
