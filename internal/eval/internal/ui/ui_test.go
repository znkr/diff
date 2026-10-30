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

package ui

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"znkr.io/diff/internal/eval/internal/command"
)

func TestDrawBarDeterminate(t *testing.T) {
	before, lit, after := drawBar(0, 10, 10, 0)
	if before != "" || lit != "" || after != "──────────" {
		t.Fatalf("0/10 = (%q, %q, %q)", before, lit, after)
	}

	before, lit, after = drawBar(1, 20, 10, 0)
	if before != "" || lit != "╸" || after != "─────────" {
		t.Fatalf("1/20 = (%q, %q, %q)", before, lit, after)
	}

	before, lit, after = drawBar(10, 10, 10, 0)
	if before != "" || lit != "━━━━━━━━━━" || after != "" {
		t.Fatalf("10/10 = (%q, %q, %q)", before, lit, after)
	}
}

func TestDrawBarIndeterminate(t *testing.T) {
	before, lit, after := drawBar(0, 0, 10, 2)
	if before != "" || lit != "━━" || after != "────────" {
		t.Fatalf("tick=2 = (%q, %q, %q)", before, lit, after)
	}

	for _, tick := range []int{-1, -5, -14, -100} {
		before, lit, after := drawBar(0, 0, 10, tick)
		gotCols := utf8.RuneCountInString(before + lit + after)
		if gotCols != 10 {
			t.Errorf("drawBar(tick=%d) width = %d, want 10 (%q, %q, %q)", tick, gotCols, before, lit, after)
		}
	}
}

func TestFormatTimer(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{-time.Second, "   0.0s"},
		{1400 * time.Millisecond, "   1.4s"},
		{59*time.Second + 940*time.Millisecond, "  59.9s"},
		{59*time.Second + 960*time.Millisecond, "1m00.0s"},
		{2*time.Minute + 5100*time.Millisecond, "2m05.1s"},
		{9*time.Minute + 59*time.Second + 940*time.Millisecond, "9m59.9s"},
		{9*time.Minute + 59*time.Second + 960*time.Millisecond, " 10m00s"},
		{12*time.Minute + 5*time.Second, " 12m05s"},
		{time.Hour + 2*time.Minute + 5*time.Second, "1h02m05s"},
	}
	for _, tc := range cases {
		if got := formatTimer(tc.d); got != tc.want {
			t.Errorf("formatTimer(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestFormatLineClampAndTruncate(t *testing.T) {
	over := formatLine("bench", 105, 100, 10, 0, time.Second, "", false, 0)
	if !strings.Contains(over, "100/100 (100%)") {
		t.Errorf("over-done line = %q, want clamped 100/100 (100%%)", over)
	}
	under := formatLine("bench", -5, 100, 10, 0, time.Second, "", false, 0)
	if !strings.Contains(under, "0/100 (  0%)") {
		t.Errorf("negative-done line = %q, want clamped 0/100 (  0%%)", under)
	}

	// Detail truncation with ellipsis.
	detail := "very/long/path/to/some/deeply/nested/file.go"
	line := formatLine("bench", 5, 10, 10, 0, time.Second, detail, false, 50)
	if cols := utf8.RuneCountInString(line); cols > 50 {
		t.Errorf("formatLine width = %d, want <= 50: %q", cols, line)
	}
	if !strings.HasSuffix(line, "…") {
		t.Errorf("formatLine = %q, want ellipsis suffix", line)
	}

	// Narrow width drops detail and truncates prefix without exceeding maxCols.
	narrow := formatLine("bench", 5, 10, 10, 0, time.Second, detail, true, 12)
	if cols := visibleWidth(narrow); cols > 12 {
		t.Errorf("narrow visible width = %d, want <= 12: %q", cols, narrow)
	}
	if !strings.HasSuffix(narrow, cReset) {
		t.Errorf("narrow colored line = %q, want trailing reset", narrow)
	}
}

func visibleWidth(s string) int {
	cols := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j < len(s) {
				j++
			}
			i = j
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		cols++
		i += size
	}
	return cols
}

func TestIdempotentFinishAndFailNonColor(t *testing.T) {
	t.Run("done_then_stop_tty", func(t *testing.T) {
		var buf bytes.Buffer
		task := start(&buf, "bench", 10, true, true, func() int { return 80 })
		task.Done("ok")
		task.Stop()
		task.Done("duplicate")
		_ = task.Fail(errors.New("ignored"))

		got := buf.String()
		if n := strings.Count(got, cCursorHide); n != 1 {
			t.Errorf("cursor hide count = %d, want 1", n)
		}
		if n := strings.Count(got, cCursorShow); n != 1 {
			t.Errorf("cursor show count = %d, want 1", n)
		}
		if strings.Contains(got, "duplicate") {
			t.Errorf("second Done emitted output: %q", got)
		}
	})

	t.Run("fail_non_color_then_stop", func(t *testing.T) {
		var buf bytes.Buffer
		task := start(&buf, "report", 0, true, false, func() int { return 80 })
		wantErr := errors.New("boom")
		if gotErr := task.Fail(wantErr); gotErr != wantErr {
			t.Fatalf("Fail returned %v, want %v", gotErr, wantErr)
		}
		task.Stop()

		got := buf.String()
		if !strings.Contains(got, "report: failed (") {
			t.Errorf("non-color Fail missing summary: %q", got)
		}
		if n := strings.Count(got, cCursorShow); n != 1 {
			t.Errorf("cursor show count = %d, want 1", n)
		}
	})
}

func TestConcurrentAddAndSetDetail(t *testing.T) {
	var buf bytes.Buffer
	task := start(&buf, "work", 100, true, false, func() int { return 60 })
	defer task.Stop()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				task.Add(1)
				task.SetDetail(strings.Repeat("x", id+i))
			}
		}(g)
	}
	wg.Wait()
	task.Done("complete")
}

func TestNonTTYFallback(t *testing.T) {
	var buf bytes.Buffer
	e := &command.Env{Stderr: &buf}
	task := Start(e, "validate", 10)
	task.Add(5)
	task.SetDetail("go")
	task.Item("go", "400 diffs")
	task.Warnf("skipped %d", 1)
	task.Done("10 diffs, 0 failures")
	got := buf.String()
	for _, want := range []string{"go", "400 diffs", "WARN: skipped 1", "validate: 10 diffs, 0 failures"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in non-TTY output:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("non-TTY output contains ANSI escapes: %q", got)
	}
}

func TestEnvNoColorAndTermDumb(t *testing.T) {
	// Nil env and nil Stderr do not panic.
	nilTask := Start(nil, "nil-env", 0)
	nilTask.Done("ok")
	Info(nil, "meta", "ok")

	var buf bytes.Buffer
	noColorEnv := &command.Env{
		Stderr: &buf,
		Getenv: func(k string) string {
			if k == "NO_COLOR" {
				return "1"
			}
			return ""
		},
	}
	Info(noColorEnv, "meta", "summary")
	if strings.Contains(buf.String(), "\x1b[") {
		t.Errorf("Info with NO_COLOR=1 emitted ANSI: %q", buf.String())
	}

	dumbEnv := &command.Env{
		Getenv: func(k string) string {
			if k == "TERM" {
				return "dumb"
			}
			return ""
		},
	}
	if _, ok := ttyFD(dumbEnv, os.Stderr); ok {
		t.Errorf("ttyFD(TERM=dumb) = true, want false")
	}
}

func TestDevNullIsNotTTY(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, ok := ttyFD(&command.Env{}, f); ok {
		t.Fatalf("ttyFD(%s) = true, want false", os.DevNull)
	}
}
