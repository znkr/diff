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

package fuzzprog

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildAndRun(t *testing.T) {
	prog := Build(
		Shared(10, 0),
		Single(5, 2),
		Dense(8, 3),
		Repeat(2, 1),
		Unique(2, 4),
		Drift(4, 3),
		Blocks(3, 12),
	)
	if len(prog) != 7*3 {
		t.Fatalf("Build len = %d, want 21", len(prog))
	}

	x1, y1 := RunInts(prog)
	x2, y2 := RunInts(prog)
	if !slices.Equal(x1, x2) || !slices.Equal(y1, y2) {
		t.Fatalf("RunInts is not deterministic")
	}
	if len(x1) == 0 || len(y1) == 0 {
		t.Fatalf("RunInts returned empty slices: len=(%d,%d)", len(x1), len(y1))
	}

	tx, ty := RunText(prog, TextConfig{MaxBytes: 1 << 20, NoNewlineX: true, NoNewlineY: false})
	if strings.HasSuffix(tx, "\n") {
		t.Fatalf("NoNewlineX left trailing newline")
	}
	if !strings.HasSuffix(ty, "\n") {
		t.Fatalf("expected trailing newline on y")
	}
}

func TestRunTextInjective(t *testing.T) {
	seen := make(map[string]int)
	for v := -2000; v < 2000; v++ {
		line := renderLines([]int{v}, 1024, false)
		if prev, ok := seen[line]; ok {
			t.Fatalf("collision between %d and %d: %q", prev, v, line)
		}
		seen[line] = v
	}
}

func TestRunTextLargeExceeds1MiB(t *testing.T) {
	prog := Build(
		Dense(255, 100),
		Dense(255, 100),
		Dense(255, 100),
		Dense(255, 100),
		Dense(255, 100),
		Shared(150, 0),
	)
	x, y := RunText(prog, TextConfig{MaxBytes: 1_500_000})
	if len(x)+len(y) <= 1<<20 {
		t.Fatalf("len(x)+len(y) = %d, want > 1 MiB", len(x)+len(y))
	}
}

// Mutating op by +numOps keeps the same opcode but varies the RNG stream.
func TestRunIntsReseed(t *testing.T) {
	p1 := Build(Dense(0, 3))
	p2 := append([]byte(nil), p1...)
	p2[0] += numOps
	x1, y1 := RunInts(p1)
	x2, y2 := RunInts(p2)
	if slices.Equal(x1, x2) && slices.Equal(y1, y2) {
		t.Fatalf("expected op += numOps to vary random draw")
	}

	// Appending a later instruction does not change earlier elements.
	p3 := Build(Dense(0, 3), Shared(3, 0))
	x3, y3 := RunInts(p3)
	if !slices.Equal(x1, x3[:len(x1)]) || !slices.Equal(y1, y3[:len(y1)]) {
		t.Fatalf("appending instruction changed prefix")
	}
}
