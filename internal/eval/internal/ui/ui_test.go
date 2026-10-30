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
	"os"
	"strings"
	"testing"
	"time"
)

func TestDrawBarDeterminate(t *testing.T) {
	before, lit, after := DrawBar(0, 10, 10, 0)
	if before != "" || lit != "" || after != "──────────" {
		t.Fatalf("0/10 = (%q, %q, %q)", before, lit, after)
	}

	before, lit, after = DrawBar(1, 20, 10, 0)
	if before != "" || lit != "╸" || after != "─────────" {
		t.Fatalf("1/20 = (%q, %q, %q)", before, lit, after)
	}

	before, lit, after = DrawBar(10, 10, 10, 0)
	if before != "" || lit != "━━━━━━━━━━" || after != "" {
		t.Fatalf("10/10 = (%q, %q, %q)", before, lit, after)
	}
}

func TestDrawBarIndeterminate(t *testing.T) {
	before, lit, after := DrawBar(0, 0, 10, 2)
	if before != "" || lit != "━━" || after != "────────" {
		t.Fatalf("tick=2 = (%q, %q, %q)", before, lit, after)
	}
}

func TestFormatTimer(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{1400 * time.Millisecond, "   1.4s"},
		{2*time.Minute + 5100*time.Millisecond, "2m05.1s"},
		{12*time.Minute + 5*time.Second, " 12m05s"},
		{time.Hour + 2*time.Minute + 5*time.Second, "1h02m05s"},
	}
	for _, tc := range cases {
		if got := FormatTimer(tc.d); got != tc.want {
			t.Errorf("FormatTimer(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestNonTTYFallback(t *testing.T) {
	var buf bytes.Buffer
	task := Start(&buf, "validate", 10)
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

func TestDevNullIsNotTTY(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTTY(f) {
		t.Fatalf("isTTY(%s) = true, want false", os.DevNull)
	}
}
