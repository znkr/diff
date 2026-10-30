// Copyright 2025 Florian Zenker (flo@znkr.io)
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package ui provides a consistent terminal UI for eval commands: a live
// single-line progress bar pinned at the bottom when stderr is an interactive
// TTY, with aligned log lines scrolling above it, and plain output when
// non-interactive.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
	"znkr.io/diff/internal/eval/internal/command"
)

const (
	cReset = "\x1b[0m"
	cBold  = "\x1b[1m"
	cDim   = "\x1b[2m"
	cRed   = "\x1b[31m"
	cGreen = "\x1b[32m"
	cYell  = "\x1b[33m"
	cCyan  = "\x1b[36m"

	cClearLine  = "\r\x1b[2K"
	cCursorHide = "\x1b[?25l"
	cCursorShow = "\x1b[?25h"

	barCells     = 24
	timerWidth   = 7
	itemNameW    = 12
	tickInterval = 100 * time.Millisecond
)

// Task manages one live progress bar and scrolling log output above it.
type Task struct {
	w     io.Writer
	tty   bool
	color bool
	width func() int
	start time.Time

	mu      sync.Mutex
	label   string
	done    int64
	total   int64
	detail  string
	tick    int
	stopped bool

	stopCh chan struct{}
	doneCh chan struct{}
}

// Start creates and starts a Task writing to e.Stderr (or io.Discard when e or
// e.Stderr is nil). When e.Stderr is an interactive TTY (and TERM != "dumb"), a
// live progress bar is pinned to the bottom until Done, Fail, or Stop is
// called. Otherwise no ANSI escapes or carriage returns are written.
func Start(e *command.Env, label string, total int64) *Task {
	w := stderrWriter(e)
	fd, tty := ttyFD(e, w)
	color := tty && e.Get("NO_COLOR") == ""
	var width func() int
	if tty {
		width = func() int {
			cols, _, err := term.GetSize(fd)
			if err != nil {
				return 0
			}
			return cols
		}
	}
	return start(w, label, total, tty, color, width)
}

// Info writes a single aligned informational line to e.Stderr outside a live
// Task.
func Info(e *command.Env, name, summary string) {
	w := stderrWriter(e)
	_, tty := ttyFD(e, w)
	color := tty && e.Get("NO_COLOR") == ""
	fmt.Fprintln(w, formatItem(name, summary, color))
}

func stderrWriter(e *command.Env) io.Writer {
	if e == nil || e.Stderr == nil {
		return io.Discard
	}
	return e.Stderr
}

func ttyFD(e *command.Env, w io.Writer) (int, bool) {
	if e.Get("TERM") == "dumb" {
		return 0, false
	}
	f, ok := w.(*os.File)
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return 0, false
	}
	return fd, true
}

func start(w io.Writer, label string, total int64, tty, color bool, width func() int) *Task {
	t := &Task{
		w:     w,
		tty:   tty,
		color: color,
		width: width,
		start: time.Now(),
		label: label,
		total: total,
	}
	if tty {
		t.stopCh = make(chan struct{})
		t.doneCh = make(chan struct{})
		fmt.Fprint(w, cCursorHide)
		go t.loop()
	}
	return t
}

func (t *Task) loop() {
	defer close(t.doneCh)
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	t.mu.Lock()
	t.renderLocked()
	t.mu.Unlock()
	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			t.mu.Lock()
			t.tick++
			t.renderLocked()
			t.mu.Unlock()
		}
	}
}

// Add increments the completed count by n.
func (t *Task) Add(n int64) {
	t.mu.Lock()
	t.done += n
	t.mu.Unlock()
}

// SetDetail updates the trailing status text shown next to the timer.
func (t *Task) SetDetail(detail string) {
	t.mu.Lock()
	t.detail = detail
	t.mu.Unlock()
}

func (t *Task) writeLine(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tty {
		fmt.Fprint(t.w, cClearLine)
	}
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	fmt.Fprint(t.w, line)
	if t.tty && !t.stopped {
		t.renderLocked()
	}
}

func formatItem(name, summary string, color bool) string {
	padded := fmt.Sprintf("%-*s", itemNameW, name)
	if color {
		return fmt.Sprintf("  %s·%s %s%s%s  %s", cDim, cReset, cBold, padded, cReset, summary)
	}
	return fmt.Sprintf("  %s  %s", padded, summary)
}

// Item prints an aligned per-item scrollback row above the progress bar.
func (t *Task) Item(name, summary string) {
	t.writeLine(formatItem(name, summary, t.color))
}

// Logf prints a plain scrollback line above the progress bar.
func (t *Task) Logf(format string, args ...any) {
	t.writeLine(fmt.Sprintf(format, args...))
}

// Warnf prints a warning scrollback line above the progress bar.
func (t *Task) Warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if t.color {
		t.writeLine(fmt.Sprintf("  %s!%s %s", cYell, cReset, msg))
		return
	}
	t.writeLine("  WARN: " + msg)
}

// Errorf prints an error scrollback line above the progress bar.
func (t *Task) Errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if t.color {
		t.writeLine(fmt.Sprintf("  %s✗%s %s", cRed, cReset, msg))
		return
	}
	t.writeLine("  FAIL: " + msg)
}

// Done stops the live bar and prints a final success line with elapsed time.
// Subsequent calls to Done, Fail, or Stop are no-ops.
func (t *Task) Done(summary string) {
	if summary == "" {
		t.finish(nil)
		return
	}
	t.finish(func(elapsed string) string {
		if t.color {
			return fmt.Sprintf("%s✓%s %s%s%s  %s  %s%s%s", cGreen, cReset, cBold, t.label, cReset, summary, cDim, elapsed, cReset)
		}
		return fmt.Sprintf("%s: %s (%s)", t.label, summary, elapsed)
	})
}

// Fail stops the live bar, prints a failure summary, and returns err.
// Subsequent calls to Done, Fail, or Stop emit no output; Fail still returns err.
func (t *Task) Fail(err error) error {
	t.finish(func(elapsed string) string {
		if t.color {
			return fmt.Sprintf("%s✗%s %s%s%s  %s%s%s", cRed, cReset, cBold, t.label, cReset, cDim, elapsed, cReset)
		}
		return fmt.Sprintf("%s: failed (%s)", t.label, elapsed)
	})
	return err
}

// Stop stops and clears the live bar without printing a summary line.
func (t *Task) Stop() {
	t.finish(nil)
}

func (t *Task) finish(line func(elapsed string) string) {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	if t.tty {
		close(t.stopCh)
	}
	t.mu.Unlock()

	if t.tty {
		<-t.doneCh
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tty {
		fmt.Fprint(t.w, cClearLine)
	}
	if line != nil {
		elapsed := strings.TrimSpace(formatTimer(time.Since(t.start)))
		fmt.Fprintln(t.w, line(elapsed))
	}
	if t.tty {
		fmt.Fprint(t.w, cCursorShow)
	}
}

func (t *Task) renderLocked() {
	if !t.tty {
		return
	}
	maxCols := 0
	if t.width != nil {
		if cols := t.width(); cols > 0 {
			maxCols = max(cols-1, 1)
		}
	}
	line := formatLine(t.label, t.done, t.total, barCells, t.tick, time.Since(t.start), t.detail, t.color, maxCols)
	fmt.Fprint(t.w, cClearLine, line)
}

func drawBar(done, total int64, cells, tick int) (before, lit, after string) {
	if cells <= 0 {
		return "", "", ""
	}
	if total <= 0 {
		const seg = 4
		span := cells + seg
		pos := ((tick % span) + span) % span
		start, end := max(pos-seg, 0), min(pos, cells)
		return strings.Repeat("─", start), strings.Repeat("━", end-start), strings.Repeat("─", cells-end)
	}
	done = min(max(done, 0), total)
	halves := int(int64(2*cells) * done / total)
	full, half := halves/2, halves%2
	lit = strings.Repeat("━", full)
	if half == 1 {
		lit += "╸"
	}
	return "", lit, strings.Repeat("─", cells-full-half)
}

func formatTimer(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(100 * time.Millisecond)
	var s string
	switch {
	case d < time.Minute:
		s = fmt.Sprintf("%.1fs", d.Seconds())
	case d < 10*time.Minute:
		m := int(d / time.Minute)
		secs := (d - time.Duration(m)*time.Minute).Seconds()
		s = fmt.Sprintf("%dm%04.1fs", m, secs)
	case d < time.Hour:
		m := int(d / time.Minute)
		secs := int((d - time.Duration(m)*time.Minute) / time.Second)
		s = fmt.Sprintf("%dm%02ds", m, secs)
	default:
		h := int(d / time.Hour)
		rem := d - time.Duration(h)*time.Hour
		m := int(rem / time.Minute)
		rem -= time.Duration(m) * time.Minute
		sec := int(rem / time.Second)
		s = fmt.Sprintf("%dh%02dm%02ds", h, m, sec)
	}
	return fmt.Sprintf("%*s", timerWidth, s)
}

func formatLine(label string, done, total int64, cells, tick int, elapsed time.Duration, detail string, color bool, maxCols int) string {
	before, lit, after := drawBar(done, total, cells, tick)

	var countStr string
	if total > 0 {
		clamped := min(max(done, 0), total)
		pct := int(100 * clamped / total)
		countStr = fmt.Sprintf("%d/%d (%3d%%)", clamped, total, pct)
	}

	timer := formatTimer(elapsed)
	prefixCols := cells + 2 + utf8.RuneCountInString(timer)
	if label != "" {
		prefixCols += utf8.RuneCountInString(label) + 2
	}
	if countStr != "" {
		prefixCols += utf8.RuneCountInString(countStr) + 2
	}

	if maxCols > 0 && detail != "" {
		avail := maxCols - prefixCols - 2
		if avail <= 0 {
			detail = ""
		} else if utf8.RuneCountInString(detail) > avail {
			detail = truncateRunes(detail, avail-1) + "…"
		}
	}

	var b strings.Builder
	rem := maxCols
	write := func(code, s string) {
		if s == "" || (maxCols > 0 && rem <= 0) {
			return
		}
		if maxCols > 0 {
			n := utf8.RuneCountInString(s)
			if n > rem {
				s = truncateRunes(s, rem)
				rem = 0
			} else {
				rem -= n
			}
		}
		if color && code != "" {
			b.WriteString(code)
			b.WriteString(s)
			b.WriteString(cReset)
		} else {
			b.WriteString(s)
		}
	}

	if label != "" {
		write(cBold, label)
		write("", "  ")
	}
	write(cDim, before)
	write(cCyan, lit)
	write(cDim, after)
	if countStr != "" {
		write("", "  ")
		write("", countStr)
	}
	write("", "  ")
	write(cDim, timer)
	if detail != "" {
		write("", "  ")
		write("", detail)
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}
