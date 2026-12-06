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

package lines

import (
	"strings"
	"testing"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/fuzzprog"
)

// FuzzSplitRaw fuzzes Split on arbitrary byte strings
// (covering SIMD span boundaries, empty lines, and missing EOF newlines).
func FuzzSplitRaw(f *testing.F) {
	f.Add("", "", []byte{0, 1})
	f.Add("\n", "\n\n", []byte{1, 0})
	f.Add("abc", "abd", []byte{0, 0})
	f.Add(strings.Repeat("a\n", 70)+"x", strings.Repeat("a\n", 70)+"y", []byte{35, 70})
	f.Add("p\n"+strings.Repeat("0123456789abcdef", 9)+"\nq", "p\n"+strings.Repeat("0123456789abcdef", 9)+"\nr", []byte{1, 2})

	f.Fuzz(func(t *testing.T, x, y string, probe []byte) {
		checkSplitBlocksInvariants(t, x, y, SkipEdges, probe)
		checkSplitBlocksInvariants(t, x, y, SkipInterior, probe)
	})
}

// FuzzSplitBlocksGrammar runs a fuzzprog bytecode program and verifies
// AppendSplit invariants for both SkipInterior and SkipEdges.
func FuzzSplitBlocksGrammar(f *testing.F) {
	// Many shared blocks separated by single-line edits, then a short divergent
	// edit.
	f.Add(fuzzprog.Build(
		fuzzprog.Blocks(40, 80),
		fuzzprog.Dense(2, 10),
	), []byte{0, 200, 100, 50}, uint8(0))
	// Mixed shared blocks, divergent edit, pure insertion, and missing trailing
	// newline on x.
	f.Add(fuzzprog.Build(
		fuzzprog.Shared(180, 40),
		fuzzprog.Dense(5, 100),
		fuzzprog.Shared(160, 50),
		fuzzprog.Single(15, 2),
	), []byte{7, 99, 250, 3}, uint8(1))
	// Large divergent span (> 2 MiB combined) followed by a shared block.
	f.Add(fuzzprog.Build(
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Dense(255, 100),
		fuzzprog.Shared(150, 48),
	), []byte{12, 240}, uint8(0))
	// Repetitive low-alphabet lines with sparse edits, then a divergent edit.
	f.Add(fuzzprog.Build(
		fuzzprog.Repeat(120, 35),
		fuzzprog.Dense(10, 20),
	), []byte{5, 100}, uint8(0))

	f.Fuzz(func(t *testing.T, prog, probe []byte, tail uint8) {
		x, y := fuzzprog.RunText(prog, fuzzprog.TextConfig{
			MaxBytes:   1_500_000,
			NoNewlineX: tail&1 != 0,
			NoNewlineY: tail&2 != 0,
		})
		checkSplitBlocksInvariants(t, x, y, SkipInterior, probe)
		checkSplitBlocksInvariants(t, x, y, SkipEdges, probe)
	})
}

func checkSplitBlocksInvariants(t *testing.T, x, y string, skip SkipMode, probe []byte) {
	t.Helper()
	var buf [8]block.Block
	xl, yl, active := AppendSplit(buf[:0], x, y, skip)
	defer xl.Release()
	defer yl.Release()

	wx, wy := splitOne(x), splitOne(y)
	defer wx.Release()
	defer wy.Release()

	if xl.Len() != wx.Len() || yl.Len() != wy.Len() {
		t.Fatalf("Len mismatch: got (%d,%d), want (%d,%d)", xl.Len(), yl.Len(), wx.Len(), wy.Len())
	}

	// Verify active block invariants and Offsets() inside active blocks before
	// materializing lazy spans.
	px, py := 0, 0
	for _, b := range active {
		if b.X0 < px || b.Y0 < py || b.X1 < b.X0 || b.Y1 < b.Y0 || b.X1 > xl.Len() || b.Y1 > yl.Len() {
			t.Fatalf("invalid active block %+v (prev %d,%d lens %d,%d)", b, px, py, xl.Len(), yl.Len())
		}
		if b.X0 == b.X1 && b.Y0 == b.Y1 {
			t.Fatalf("empty active block %+v", b)
		}
		if b.X0-px != b.Y0-py {
			t.Fatalf("unequal skipped gap before %+v: dx=%d dy=%d", b, b.X0-px, b.Y0-py)
		}
		xs, xoffs := xl.ActiveOffsets(b.X0, b.X1)
		for k := range b.X1 - b.X0 {
			if got := xs[xoffs[k]:xoffs[k+1]]; got != wx.Line(b.X0+k) {
				t.Fatalf("xl.ActiveOffsets line %d = %q, want %q (block %+v)", b.X0+k, got, wx.Line(b.X0+k), b)
			}
		}
		ys, yoffs := yl.ActiveOffsets(b.Y0, b.Y1)
		for k := range b.Y1 - b.Y0 {
			if got := ys[yoffs[k]:yoffs[k+1]]; got != wy.Line(b.Y0+k) {
				t.Fatalf("yl.ActiveOffsets line %d = %q, want %q (block %+v)", b.Y0+k, got, wy.Line(b.Y0+k), b)
			}
		}
		if b.X0 < b.X1 && b.Y0 < b.Y1 {
			if xs[xoffs[0]:xoffs[1]] == ys[yoffs[0]:yoffs[1]] {
				t.Fatalf("active block %+v has matching first line %q", b, xs[xoffs[0]:xoffs[1]])
			}
			nx, ny := b.X1-b.X0, b.Y1-b.Y0
			if xs[xoffs[nx-1]:xoffs[nx]] == ys[yoffs[ny-1]:yoffs[ny]] {
				t.Fatalf("active block %+v has matching last line %q", b, xs[xoffs[nx-1]:xoffs[nx]])
			}
		}
		for k := range b.X0 - px {
			if wx.Line(px+k) != wy.Line(py+k) {
				t.Fatalf("skipped line (%d,%d) differs: %q vs %q", px+k, py+k, wx.Line(px+k), wy.Line(py+k))
			}
		}
		px, py = b.X1, b.Y1
	}
	if xl.Len()-px != yl.Len()-py {
		t.Fatalf("unequal trailing gap: dx=%d dy=%d", xl.Len()-px, yl.Len()-py)
	}
	for k := range xl.Len() - px {
		if wx.Line(px+k) != wy.Line(py+k) {
			t.Fatalf("trailing skipped line (%d,%d) differs: %q vs %q", px+k, py+k, wx.Line(px+k), wy.Line(py+k))
		}
	}

	verifySplitEquiv(t, x, &xl, &wx, probe)
	verifySplitEquiv(t, y, &yl, &wy, probe)
}

func verifySplitEquiv(t *testing.T, s string, got, want *Lines, probe []byte) {
	t.Helper()
	n := want.Len()
	if got.Len() != n {
		t.Fatalf("Len() = %d, want %d (len(s)=%d)", got.Len(), n, len(s))
	}
	if n == 0 {
		if got.Size(0, 0) != 0 {
			t.Fatalf("empty Size(0,0) = %d", got.Size(0, 0))
		}
		return
	}
	// Probe gap-crossing Line() and Size() in fuzz-controlled order before the
	// full scan.
	scale := max(1, n/255)
	for i := 0; i+1 < len(probe); i += 2 {
		idx := int(probe[i]) * scale % n
		if got.Line(idx) != want.Line(idx) {
			t.Fatalf("probe Line(%d) = %q, want %q", idx, got.Line(idx), want.Line(idx))
		}
		a := int(probe[i]) * scale % (n + 1)
		b := int(probe[i+1]) * scale % (n + 1)
		if a > b {
			a, b = b, a
		}
		if got.Size(a, b) != want.Size(a, b) {
			t.Fatalf("probe Size(%d,%d) = %d, want %d", a, b, got.Size(a, b), want.Size(a, b))
		}
	}
	// Check first, middle, last, then full sweep.
	for _, i := range []int{0, n / 2, n - 1} {
		if got.Line(i) != want.Line(i) {
			t.Fatalf("Line(%d) = %q, want %q", i, got.Line(i), want.Line(i))
		}
	}
	if got.Size(0, n) != len(s) {
		t.Fatalf("Size(0,%d) = %d, want %d", n, got.Size(0, n), len(s))
	}
	src, offs := got.Offsets(0, n)
	if len(offs) != n+1 {
		t.Fatalf("Offsets(0,%d) len = %d, want %d", n, len(offs), n+1)
	}
	for i := range n {
		if src[offs[i]:offs[i+1]] != want.Line(i) {
			t.Fatalf("Offsets line %d = %q, want %q", i, src[offs[i]:offs[i+1]], want.Line(i))
		}
	}
}
