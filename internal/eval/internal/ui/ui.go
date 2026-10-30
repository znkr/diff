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
// single-line progress bar pinned at the bottom when stdout/stderr is an
// interactive TTY, with aligned log lines scrolling above it, and clean plain
// output when non-interactive.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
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

// Start creates and starts a Task writing to w. When w is an interactive TTY,
// a live progress bar is pinned to the bottom until Done, Fail, or Stop is
// called. When w is not a TTY (or TERM=dumb), no ANSI escapes or carriage
// returns are written.
func Start(w io.Writer, label string, total int64) *Task {
	tty := isTTY(w)
	color := tty && os.Getenv("NO_COLOR") == ""
	return start(w, label, total, tty, color)
}

// Info writes a single aligned informational line (outside a live Task).
func Info(w io.Writer, name, summary string) {
	color := isTTY(w) && os.Getenv("NO_COLOR") == ""
	fmt.Fprintln(w, formatItem(name, summary, color))
}

func start(w io.Writer, label string, total int64, tty, color bool) *Task {
	t := &Task{
		w:      w,
		tty:    tty,
		color:  color,
		start:  time.Now(),
		label:  label,
		total:  total,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	if tty {
		fmt.Fprint(w, cCursorHide)
		go t.loop()
	} else {
		close(t.doneCh)
	}
	return t
}

func isTTY(w io.Writer) bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	return isTerminal(f.Fd())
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

// Set updates the completed count.
func (t *Task) Set(done int64) {
	t.mu.Lock()
	t.done = done
	t.mu.Unlock()
}

// SetTotal updates the total count.
func (t *Task) SetTotal(total int64) {
	t.mu.Lock()
	t.total = total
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
func (t *Task) Done(summary string) {
	t.stop()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tty {
		fmt.Fprint(t.w, cClearLine)
	}
	elapsed := strings.TrimSpace(FormatTimer(time.Since(t.start)))
	if summary != "" {
		if t.color {
			fmt.Fprintf(t.w, "%s✓%s %s%s%s  %s  %s%s%s\n", cGreen, cReset, cBold, t.label, cReset, summary, cDim, elapsed, cReset)
		} else {
			fmt.Fprintf(t.w, "%s: %s (%s)\n", t.label, summary, elapsed)
		}
	}
	if t.tty {
		fmt.Fprint(t.w, cCursorShow)
	}
}

// Fail stops the live bar, prints a failure summary, and returns err.
func (t *Task) Fail(err error) error {
	t.stop()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tty {
		fmt.Fprint(t.w, cClearLine)
	}
	elapsed := strings.TrimSpace(FormatTimer(time.Since(t.start)))
	if t.color {
		fmt.Fprintf(t.w, "%s✗%s %s%s%s  %s%s%s\n", cRed, cReset, cBold, t.label, cReset, cDim, elapsed, cReset)
	}
	if t.tty {
		fmt.Fprint(t.w, cCursorShow)
	}
	return err
}

// Stop stops and clears the live bar without printing a summary line.
func (t *Task) Stop() {
	t.Done("")
}

func (t *Task) stop() {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	close(t.stopCh)
	t.mu.Unlock()
	<-t.doneCh
}

func (t *Task) renderLocked() {
	if !t.tty {
		return
	}
	line := FormatLine(t.label, t.done, t.total, barCells, t.tick, time.Since(t.start), t.detail, t.color)
	fmt.Fprint(t.w, cClearLine, line)
}

// DrawBar draws a progress bar of cells columns in three parts: unlit track,
// lit segment, and unlit track. A determinate bar (total > 0) uses half-cell
// resolution ("╸" for a half-full cell); an indeterminate bar (total <= 0)
// advances a 4-cell lit segment with tick.
func DrawBar(done, total int64, cells, tick int) (before, lit, after string) {
	if cells <= 0 {
		return "", "", ""
	}
	if total <= 0 {
		const seg = 4
		pos := tick % (cells + seg)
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

// FormatTimer renders d as a fixed 7-char right-aligned string.
func FormatTimer(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	pad := func(s string) string {
		if len(s) >= timerWidth {
			return s
		}
		return strings.Repeat(" ", timerWidth-len(s)) + s
	}
	switch {
	case d < time.Minute:
		return pad(fmt.Sprintf("%.1fs", d.Seconds()))
	case d < 10*time.Minute:
		m := int(d / time.Minute)
		secs := (d - time.Duration(m)*time.Minute).Seconds()
		return pad(fmt.Sprintf("%dm%04.1fs", m, secs))
	case d < time.Hour:
		m := int(d / time.Minute)
		secs := int((d - time.Duration(m)*time.Minute) / time.Second)
		return pad(fmt.Sprintf("%dm%02ds", m, secs))
	default:
		h := int(d / time.Hour)
		rem := d - time.Duration(h)*time.Hour
		m := int(rem / time.Minute)
		rem -= time.Duration(m) * time.Minute
		s := int(rem / time.Second)
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
}

// FormatLine formats one frame of the progress bar.
func FormatLine(label string, done, total int64, cells, tick int, elapsed time.Duration, detail string, color bool) string {
	before, lit, after := DrawBar(done, total, cells, tick)
	var barStr string
	if color {
		barStr = cDim + before + cReset + cCyan + lit + cReset + cDim + after + cReset
	} else {
		barStr = before + lit + after
	}

	var countStr string
	if total > 0 {
		pct := int(100 * min(max(done, 0), total) / total)
		countStr = fmt.Sprintf("%d/%d (%3d%%)", done, total, pct)
	}

	timer := FormatTimer(elapsed)
	var b strings.Builder
	if label != "" {
		if color {
			b.WriteString(cBold)
			b.WriteString(label)
			b.WriteString(cReset)
		} else {
			b.WriteString(label)
		}
		b.WriteString("  ")
	}
	b.WriteString(barStr)
	if countStr != "" {
		b.WriteString("  ")
		b.WriteString(countStr)
	}
	b.WriteString("  ")
	if color {
		b.WriteString(cDim)
		b.WriteString(timer)
		b.WriteString(cReset)
	} else {
		b.WriteString(timer)
	}
	if detail != "" {
		b.WriteString("  ")
		b.WriteString(detail)
	}
	return b.String()
}
