// Package top is `pforte top`: a live view of the Pforte in the terminal,
// like top. It reads the status from the admin API every second and shows
// the model, the memory, what runs, what waits and why, the clients and
// the latest requests.
package top

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/alan-turing-gmbh/pforte/internal/api"
)

// Source gives the status (the admin client; a fake in tests).
type Source interface {
	Status(ctx context.Context) (api.Status, error)
}

// Run shows the live view until q or Ctrl-C.
func Run(ctx context.Context, src Source, interval time.Duration) error {
	in, out := os.Stdin, os.Stdout
	fd := int(in.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(out.Fd())) {
		return errors.New("pforte top needs a terminal; use pforte status for a snapshot")
	}
	old, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, old)
	fmt.Fprint(out, "\x1b[?1049h\x1b[?25l")
	defer fmt.Fprint(out, "\x1b[?25h\x1b[?1049l")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	keys := make(chan byte, 8)
	go func() {
		buf := make([]byte, 16)
		for {
			n, err := in.Read(buf)
			if err != nil {
				close(keys)
				return
			}
			for _, b := range buf[:n] {
				keys <- b
			}
		}
	}()

	type result struct {
		st  api.Status
		err error
	}
	updates := make(chan result, 1)
	fetch := func() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		st, err := src.Status(c)
		select {
		case updates <- result{st, err}:
		case <-ctx.Done():
		}
	}
	go func() {
		fetch()
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				fetch()
			}
		}
	}()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	var last *api.Status
	var lastErr error
	paused := false
	style := Style{Color: os.Getenv("NO_COLOR") == ""}
	draw := func() {
		w, h, err := term.GetSize(int(out.Fd()))
		if err != nil {
			w, h = 100, 40
		}
		lines := Render(last, lastErr, w, h, time.Now(), paused, style)
		var b strings.Builder
		b.WriteString("\x1b[H")
		for i, l := range lines {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(l)
			b.WriteString("\x1b[K")
		}
		b.WriteString("\x1b[J")
		_, _ = io.WriteString(out, b.String())
	}
	draw()
	for {
		select {
		case <-ctx.Done():
			return nil
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			switch k {
			case 'q', 'Q', 3, 4: // Ctrl-C, Ctrl-D
				return nil
			case 'p', 'P', ' ':
				paused = !paused
				draw()
			}
		case r := <-updates:
			if paused {
				continue
			}
			if r.err == nil {
				st := r.st
				last = &st
			}
			lastErr = r.err
			draw()
		case <-winch:
			draw()
		}
	}
}

// Style switches colors on and off.
type Style struct{ Color bool }

func (s Style) wrap(code, text string) string {
	if !s.Color || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s Style) bold(t string) string   { return s.wrap("1", t) }
func (s Style) dim(t string) string    { return s.wrap("2", t) }
func (s Style) red(t string) string    { return s.wrap("31", t) }
func (s Style) green(t string) string  { return s.wrap("32", t) }
func (s Style) yellow(t string) string { return s.wrap("33", t) }
func (s Style) cyan(t string) string   { return s.wrap("36", t) }
func (s Style) head(t string) string   { return s.wrap("1;7", t) }

// Render draws one screen of width × height: one string per line.
func Render(st *api.Status, fetchErr error, width, height int, now time.Time, paused bool, s Style) []string {
	if width < 40 {
		width = 40
	}
	var lines []string
	add := func(l string) { lines = append(lines, fit(l, width)) }

	// header
	left := " pforte"
	right := now.Format("15:04:05") + " "
	if st != nil {
		left = fmt.Sprintf(" pforte %s · %s · up %s", st.Version, st.Listen, dur(now.Sub(st.StartedAt)))
	}
	if paused {
		right = "PAUSED · " + right
	}
	add(s.head(pad(left, width-visibleLen(right)) + right))
	if fetchErr != nil {
		add(s.red(" Cannot reach the Pforte: " + fetchErr.Error()))
	}
	if st == nil {
		return lines
	}

	// the model
	switch {
	case st.Loading != nil:
		add(fmt.Sprintf(" Model   %s %s  %s", s.yellow("◌"), s.bold(st.Loading.Model), s.yellow("loading for "+dur(now.Sub(st.Loading.Since)))))
		if st.Loading.Reason != "" {
			for _, l := range wrap(st.Loading.Reason, width-10) {
				add("         " + s.yellow(l))
			}
		}
	case st.Stopping:
		add(fmt.Sprintf(" Model   %s %s", s.yellow("◌"), s.yellow("stopping the model…")))
	case st.Model != nil && st.Model.State == "ready":
		line := fmt.Sprintf(" Model   %s %s  ready for %s", s.green("●"), s.bold(st.Model.ID), dur(now.Sub(st.Model.Since)))
		if st.IdleStopAt != nil {
			line += s.dim(" · stops when idle in " + dur(st.IdleStopAt.Sub(now)))
		}
		if st.Model.LingersUntil != nil {
			line += s.yellow(" · kept another " + dur(st.Model.LingersUntil.Sub(now)) + " for " + st.Model.LingersFor)
		}
		add(line)
	case st.Model != nil:
		add(fmt.Sprintf(" Model   %s %s  %s", s.yellow("●"), s.bold(st.Model.ID), s.yellow("running from before, checked on the next request")))
	default:
		add(fmt.Sprintf(" Model   %s %s", s.dim("○"), s.dim("none loaded, the next request loads one")))
	}

	// the memory
	if m := st.Memory; m != nil {
		used := m.RAMTotal - m.RAMAvailable
		add(fmt.Sprintf(" Memory  RAM  %s %s", bar(s, used, m.RAMTotal, 20),
			fmt.Sprintf("%s/%s GiB used · %s free", gib(used), gib(m.RAMTotal), gib(m.RAMAvailable))))
		if m.GPU {
			add(fmt.Sprintf("         GTT  %s %s/%s GiB used", bar(s, m.GTTUsed, m.GTTTotal, 20), gib(m.GTTUsed), gib(m.GTTTotal)))
			add(fmt.Sprintf("         VRAM %s %s/%s GiB used", bar(s, m.VRAMUsed, m.VRAMTotal, 20), gib(m.VRAMUsed), gib(m.VRAMTotal)))
		}
	} else if st.MemoryError != "" {
		add(" Memory  " + s.red(st.MemoryError))
	}
	if ev := st.LastEviction; ev != nil && now.Sub(ev.At) < 24*time.Hour {
		add(" " + s.red(fmt.Sprintf("Guard   stopped %s at %s: only %s GiB RAM were free", ev.Model, ev.At.Local().Format("15:04:05"), gib(ev.AvailableBytes))))
	}

	// the queue in one line
	rate := 0.0
	for _, t := range st.Running {
		rate += tokRate(t, now)
	}
	summary := fmt.Sprintf(" Queue   %d/%d slots busy · %d waiting · %d %s · %s requests · %s errors",
		len(st.Running), st.Slots, len(st.Waiting), len(st.Leases), pluralWord(len(st.Leases), "lease"),
		num(st.Totals.Requests), num(st.Totals.Errors))
	if rate > 0 {
		summary += fmt.Sprintf(" · ~%.0f tok/s", rate)
	}
	add(summary)

	// running
	add("")
	add(s.bold(" RUNNING"))
	if len(st.Running) == 0 {
		add(s.dim("   nothing"))
	} else {
		add(s.dim(" " + cols([]col{{"CLIENT", 14}, {"PRIO", -4}, {"MODEL", 22}, {"PATH", 18}, {"PHASE", 10}, {"TIME", -7}, {"IN", -7}, {"OUT", -7}, {"TOK/S", -6}})))
		for _, t := range st.Running {
			phase, phaseColor := "working", s.cyan
			if t.Stream {
				if t.FirstTokenAt == nil {
					phase, phaseColor = "prefill", s.yellow
				} else {
					phase, phaseColor = "generating", s.green
				}
			}
			elapsed := ""
			if t.GrantedAt != nil {
				elapsed = dur(now.Sub(*t.GrantedAt))
			}
			out := "–"
			if t.TokensOut > 0 {
				out = num(t.TokensOut)
			} else if t.Chunks > 0 {
				out = "~" + num(t.Chunks)
			}
			in := "–"
			if t.TokensIn > 0 {
				in = num(t.TokensIn)
			}
			r := "–"
			if v := tokRate(t, now); v > 0 {
				r = fmt.Sprintf("%.1f", v)
			}
			row := cols([]col{{t.Client, 14}, {strconv.Itoa(t.Priority), -4}, {t.Model, 22}, {shortPath(t.Path), 18}, {phase, 10}, {elapsed, -7}, {in, -7}, {out, -7}, {r, -6}})
			add(" " + colorCol(row, phase, phaseColor))
		}
	}

	// waiting
	if len(st.Waiting) > 0 {
		add("")
		add(s.bold(" WAITING") + s.dim("  in the order they will be served"))
		add(s.dim(" " + cols([]col{{"CLIENT", 14}, {"PRIO", -4}, {"KIND", 8}, {"MODEL", 22}, {"WAITED", -7}, {"REASON", 0}})))
		for _, t := range st.Waiting {
			row := cols([]col{{t.Client, 14}, {strconv.Itoa(t.Priority), -4}, {t.Kind, 8}, {t.Model, 22}, {dur(now.Sub(t.Since)), -7}, {"", 0}})
			add(" " + row + s.yellow(t.Reason))
		}
	}

	// leases
	if len(st.Leases) > 0 {
		add("")
		add(s.bold(" LEASES") + s.dim("  keep the model loaded, take no slot"))
		for _, t := range st.Leases {
			held := ""
			if t.GrantedAt != nil {
				held = "held " + dur(now.Sub(*t.GrantedAt))
			}
			add(" " + cols([]col{{t.Client, 14}, {strconv.Itoa(t.Priority), -4}, {"", 8}, {t.Model, 22}, {held, 0}}))
		}
	}

	// clients
	add("")
	add(s.bold(" CLIENTS"))
	add(s.dim(" " + cols([]col{{"CLIENT", 14}, {"PRIO", -4}, {"SLOTS", -5}, {"RUN", -4}, {"WAIT", -4}, {"REQS", -7}, {"ERR", -5}, {"TOKENS IN", -10}, {"OUT", -8}, {"AVG WAIT", -8}, {"LAST", -10}, {"LABEL", 0}})))
	for _, c := range st.Clients {
		avg := "–"
		if c.Stats.Requests > 0 {
			avg = durMs(c.Stats.QueueMs / c.Stats.Requests)
		}
		last := "never"
		if c.LastUsedAt != nil {
			last = dur(now.Sub(*c.LastUsedAt)) + " ago"
		}
		label := c.Label
		if !c.Active {
			label += " (locked)"
		}
		row := " " + cols([]col{{c.Name, 14}, {strconv.Itoa(c.Priority), -4}, {strconv.Itoa(c.MaxParallel), -5}, {strconv.Itoa(c.Running), -4}, {strconv.Itoa(c.Waiting), -4}, {num(c.Stats.Requests), -7}, {num(c.Stats.Errors), -5}, {short(c.Stats.TokensIn), -10}, {short(c.Stats.TokensOut), -8}, {avg, -8}, {last, -10}, {label, 0}})
		if !c.Active {
			row = s.dim(row)
		}
		add(row)
	}

	// recent requests, as many as fit
	room := height - len(lines) - 4
	if room > 0 && len(st.Recent) > 0 {
		add("")
		add(s.bold(" RECENT"))
		add(s.dim(" " + cols([]col{{"TIME", 8}, {"CLIENT", 14}, {"MODEL", 22}, {"PATH", 18}, {"STATUS", -6}, {"WAITED", -7}, {"TOOK", -7}, {"TTFT", -6}, {"IN", -7}, {"OUT", -7}})))
		for i, r := range st.Recent {
			if i >= room {
				break
			}
			status := strconv.Itoa(r.Status)
			ttft := "–"
			if r.TTFTMs > 0 {
				ttft = durMs(r.TTFTMs)
			}
			row := cols([]col{{r.At.Local().Format("15:04:05"), 8}, {r.Client, 14}, {r.Model, 22}, {shortPath(r.Path), 18}, {status, -6}, {durMs(r.QueueMs), -7}, {durMs(r.DurationMs), -7}, {ttft, -6}, {dash(r.TokensIn), -7}, {dash(r.TokensOut), -7}})
			color := s.green
			switch {
			case r.Status == 499:
				color = s.dim
			case r.Status >= 500:
				color = s.red
			case r.Status >= 400:
				color = s.yellow
			}
			add(" " + colorCol(row, status, color))
		}
	}

	// the footer on the last line
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	if len(lines) > height-1 {
		lines = lines[:height-1]
	}
	lines = append(lines, fit(s.dim(" q quit · p pause"), width))
	return lines
}

// --- helpers -----------------------------------------------------------------------

type col struct {
	text  string
	width int // negative: right-aligned; 0: as it is
}

func cols(cs []col) string {
	var b strings.Builder
	for i, c := range cs {
		if i > 0 {
			b.WriteString(" ")
		}
		w := c.width
		switch {
		case w == 0:
			b.WriteString(c.text)
		case w > 0:
			b.WriteString(pad(cut(c.text, w), w))
		default:
			t := cut(c.text, -w)
			b.WriteString(strings.Repeat(" ", -w-utf8.RuneCountInString(t)) + t)
		}
	}
	return b.String()
}

// colorCol colors the first cell holding text.
func colorCol(row, text string, color func(string) string) string {
	i := strings.Index(row, " "+text)
	if text == "" || i < 0 {
		return row
	}
	i++
	return row[:i] + color(text) + row[i+len(text):]
}

func pad(s string, w int) string {
	n := visibleLen(s)
	if n >= w {
		return s
	}
	return s + strings.Repeat(" ", w-n)
}

func cut(s string, w int) string {
	if utf8.RuneCountInString(s) <= w {
		return s
	}
	r := []rune(s)
	return string(r[:w-1]) + "…"
}

// visibleLen counts the runes of s outside escape sequences.
func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			if r >= '@' && r <= '~' && r != '[' {
				esc = false
			}
		case r == '\x1b':
			esc = true
		default:
			n++
		}
	}
	return n
}

// fit cuts a line to width visible runes, keeping escape sequences.
func fit(s string, width int) string {
	if visibleLen(s) <= width {
		return s
	}
	var b strings.Builder
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			if r >= '@' && r <= '~' && r != '[' {
				esc = false
			}
		case r == '\x1b':
			esc = true
			b.WriteRune(r)
		default:
			if n < width {
				b.WriteRune(r)
			}
			n++
		}
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

func wrap(text string, width int) []string {
	if width < 20 {
		width = 20
	}
	var lines []string
	line := ""
	for _, w := range strings.Fields(text) {
		if line != "" && utf8.RuneCountInString(line)+1+utf8.RuneCountInString(w) > width {
			lines = append(lines, line)
			line = w
			continue
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

func bar(s Style, used, total int64, width int) string {
	if total <= 0 {
		return s.dim(strings.Repeat("░", width))
	}
	frac := min(max(float64(used)/float64(total), 0), 1)
	full := int(frac*float64(width) + 0.5)
	color := s.green
	switch {
	case frac >= 0.9:
		color = s.red
	case frac >= 0.7:
		color = s.yellow
	}
	return color(strings.Repeat("█", full)) + s.dim(strings.Repeat("░", width-full))
}

func tokRate(t api.Ticket, now time.Time) float64 {
	if t.FirstTokenAt == nil || t.Chunks < 2 {
		return 0
	}
	secs := now.Sub(*t.FirstTokenAt).Seconds()
	if secs <= 0.2 {
		return 0
	}
	return float64(t.Chunks) / secs
}

func shortPath(p string) string { return strings.TrimPrefix(p, "/v1/") }

func gib(b int64) string { return strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64) }

// dur writes a duration in its two largest units: 4.2s, 3m05s, 2h05m, 3d04h.
func dur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
}

func durMs(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return dur(time.Duration(ms) * time.Millisecond)
}

// num writes 1234567 as 1,234,567.
func num(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	parts = append([]string{s}, parts...)
	out := strings.Join(parts, ",")
	if neg {
		out = "-" + out
	}
	return out
}

// short writes 1234567 as 1.2M.
func short(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fG", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return num(n)
}

func dash(n int64) string {
	if n == 0 {
		return "–"
	}
	return num(n)
}

func pluralWord(n int, w string) string {
	if n == 1 {
		return w
	}
	return w + "s"
}
