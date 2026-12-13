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
	"flag"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"znkr.io/diff/internal/block"
)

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
	// Probe gap-crossing Line() and Size() in fuzz-controlled order before full scan.
	for i := 0; i+1 < len(probe); i += 2 {
		idx := int(probe[i]) * max(1, n/255) % n
		if got.Line(idx) != want.Line(idx) {
			t.Fatalf("probe Line(%d) = %q, want %q", idx, got.Line(idx), want.Line(idx))
		}
		a := int(probe[i]) % (n + 1)
		b := int(probe[i+1]) % (n + 1)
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

	// Verify active block invariants and Offsets() inside active blocks BEFORE materializing lazy spans.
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
		xs, xoffs := xl.Offsets(b.X0, b.X1)
		for k := range b.X1 - b.X0 {
			if got := xs[xoffs[k]:xoffs[k+1]]; got != wx.Line(b.X0+k) {
				t.Fatalf("xl.Offsets line %d = %q, want %q (block %+v)", b.X0+k, got, wx.Line(b.X0+k), b)
			}
		}
		ys, yoffs := yl.Offsets(b.Y0, b.Y1)
		for k := range b.Y1 - b.Y0 {
			if got := ys[yoffs[k]:yoffs[k+1]]; got != wy.Line(b.Y0+k) {
				t.Fatalf("yl.Offsets line %d = %q, want %q (block %+v)", b.Y0+k, got, wy.Line(b.Y0+k), b)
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

// FuzzSplitBlocksGrammar decodes compact bytecode into multi-block files
// (up to >40 interior blocks and >2 MiB parallel splits) to stress interior
// block skipping, spanBuf/extraSpans overflow, and lazy span materialization.
func FuzzSplitBlocksGrammar(f *testing.F) {
	// Seed 1: >35 interior blocks (exercises >32 matchedBuf/spanBuf fallback).
	f.Add([]byte{3, 40, 140, 1, 2, 10}, []byte{0, 200, 100, 50})
	// Seed 2: Mixed shared blocks, edits without trailing newline, long lines >128B.
	f.Add([]byte{0, 180, 40, 1, 5, 130, 0, 160, 50, 2, 3, 20, 4, 1, 0}, []byte{7, 99, 250, 3})
	// Seed 3: Large parallel active split (>2 MiB middle bytes).
	f.Add([]byte{5, 220, 90, 5, 220, 90, 0, 150, 48}, []byte{12, 240})

	f.Fuzz(func(t *testing.T, prog, probe []byte) {
		if len(prog) > 96 {
			prog = prog[:96]
		}
		var xb, yb strings.Builder
		var numBuf [16]byte
		seq := 0
		appendBlock := func(dst *strings.Builder, tag byte, lines, lineLen int) {
			pad := strings.Repeat(string([]byte{'a' + tag%26, '0' + tag%10}), (lineLen+1)/2)[:lineLen]
			for i := range lines {
				dst.WriteByte('L')
				dst.Write(strconv.AppendInt(numBuf[:0], int64(seq+i), 10))
				dst.WriteByte('_')
				dst.WriteString(pad)
				dst.WriteByte('\n')
			}
		}

		for i := 0; i+2 < len(prog) && xb.Len() < 1_500_000 && yb.Len() < 1_500_000; i += 3 {
			op, a, b := prog[i]%6, int(prog[i+1]), int(prog[i+2])
			switch op {
			case 0: // Shared identical block (up to ~12 KiB)
				lines := 1 + a
				lineLen := 8 + (b % 96)
				var blk strings.Builder
				appendBlock(&blk, prog[i+1], lines, lineLen)
				s := blk.String()
				xb.WriteString(s)
				yb.WriteString(s)
				seq += lines
			case 1: // Divergent edit in both x and y
				appendBlock(&xb, 'x', 1+(a%32), b%140)
				appendBlock(&yb, 'y', 1+(b%32), a%140)
				seq += 40
			case 2: // Pure deletion or insertion
				if a&1 == 0 {
					appendBlock(&xb, 'd', 1+(a%40), b%80)
				} else {
					appendBlock(&yb, 'i', 1+(a%40), b%80)
				}
				seq += 40
			case 3: // Many repeated shared blocks separated by 1-line edits (>32 blocks!)
				count := 1 + (a % 48)
				lines := 80 + (b % 80)
				for k := range count {
					if xb.Len() > 1_200_000 {
						break
					}
					xb.WriteString("old_sep_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(k), 10))
					xb.WriteByte('\n')
					yb.WriteString("new_sep_")
					yb.Write(strconv.AppendInt(numBuf[:0], int64(k), 10))
					yb.WriteByte('\n')
					var blk strings.Builder
					appendBlock(&blk, byte(k), lines, 42)
					s := blk.String()
					xb.WriteString(s)
					yb.WriteString(s)
					seq += lines + 1
				}
			case 4: // Unterminated trailing fragment (no '\n') if at end
				if a&1 == 0 {
					xb.WriteString("unterminated_x")
				}
				if b&1 == 0 {
					yb.WriteString("unterminated_y")
				}
			case 5: // Large divergent span to cross 2 MiB parallel split threshold
				nLines := 2000 + a*20
				appendBlock(&xb, 'X', nLines, 64+(b%64))
				appendBlock(&yb, 'Y', nLines, 64+(b%64))
				seq += nLines
			}
		}

		x, y := xb.String(), yb.String()
		checkSplitBlocksInvariants(t, x, y, SkipInterior, probe)
		checkSplitBlocksInvariants(t, x, y, SkipEdges, probe)
	})
}

func linesFuzzing() bool {
	if f := flag.Lookup("test.fuzz"); f != nil && f.Value.String() != "" {
		return true
	}
	if f := flag.Lookup("test.fuzzworker"); f != nil && f.Value.String() == "true" {
		return true
	}
	return false
}

func linesPerfCheckEnabled() bool {
	return os.Getenv("DIFF_PERF_CHECK") == "1" || linesFuzzing()
}

func confirmLinesSlower(cand, ref func(), ratio float64, minDelta time.Duration) (time.Duration, time.Duration, bool) {
	t0 := time.Now()
	cand()
	dc := time.Since(t0)
	if dc < minDelta {
		return dc, 0, false
	}
	t1 := time.Now()
	ref()
	dr := time.Since(t1)
	if float64(dc) <= ratio*float64(dr) || dc-dr < minDelta {
		return dc, dr, false
	}

	cand()
	ref()
	runtime.GC()
	const rounds = 9
	var cTimes, rTimes [rounds]time.Duration
	wins := 0
	for r := range rounds {
		if r&1 == 0 {
			s0 := time.Now()
			cand()
			cTimes[r] = time.Since(s0)
			s1 := time.Now()
			ref()
			rTimes[r] = time.Since(s1)
		} else {
			s1 := time.Now()
			ref()
			rTimes[r] = time.Since(s1)
			s0 := time.Now()
			cand()
			cTimes[r] = time.Since(s0)
		}
		if cTimes[r] > rTimes[r] {
			wins++
		}
	}
	slices.Sort(cTimes[:])
	slices.Sort(rTimes[:])
	cMed, rMed := cTimes[rounds/2], rTimes[rounds/2]
	return cMed, rMed, wins >= 7 && float64(cMed) > ratio*float64(rMed) && cMed-rMed >= minDelta
}

// FuzzSplitBlocksPerf hunts for inputs where interior block skipping
// (skipBlocks=true) significantly regresses against full splitting (skipBlocks=false).
func FuzzSplitBlocksPerf(f *testing.F) {
	f.Add([]byte{0, 120, 40, 1, 10, 30, 0, 120, 40})
	f.Add([]byte{2, 30, 90, 1, 5, 20})
	f.Add([]byte{3, 200, 35, 1, 20, 40})
	f.Add([]byte("0001000\xc70200702"))
	f.Add([]byte("0001000\xc70\x1000702"))

	f.Fuzz(func(t *testing.T, prog []byte) {
		if len(prog) > 72 {
			prog = prog[:72]
		}
		var xb, yb strings.Builder
		var numBuf [16]byte
		seq := 0
		for i := 0; i+2 < len(prog) && xb.Len() < 400_000 && yb.Len() < 400_000; i += 3 {
			op, a, b := prog[i]%4, int(prog[i+1]), int(prog[i+2])
			switch op {
			case 0: // Shared block (varying around 4 KiB threshold)
				n := 10 + a
				pad := strings.Repeat("x", 16+(b%48))
				for k := range n {
					s := strconv.AppendInt(numBuf[:0], int64(seq+k), 10)
					xb.Write(s)
					xb.WriteString(pad)
					xb.WriteByte('\n')
					yb.Write(s)
					yb.WriteString(pad)
					yb.WriteByte('\n')
				}
				seq += n
			case 1: // Divergent block
				nx, ny := 1+(a%80), 1+(b%80)
				for k := range nx {
					xb.WriteString("dx_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					xb.WriteString("_0123456789abcdef\n")
				}
				for k := range ny {
					yb.WriteString("dy_")
					yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					yb.WriteString("_fedcba9876543210\n")
				}
				seq += max(nx, ny)
			case 2: // Near-miss sub-4KiB blocks (tests candidate probe overhead when skipBytes < 8192)
				cnt := 1 + (a % 20)
				for k := range cnt {
					if xb.Len() > 350_000 {
						break
					}
					xb.WriteString("sep_old\n")
					yb.WriteString("sep_new\n")
					lines := 20 + (b % 70)
					for j := range lines {
						xb.WriteString("sub4k_line_")
						xb.Write(strconv.AppendInt(numBuf[:0], int64(k*100+j), 10))
						xb.WriteString("_padding_abcd\n")
						yb.WriteString("sub4k_line_")
						yb.Write(strconv.AppendInt(numBuf[:0], int64(k*100+j), 10))
						yb.WriteString("_padding_abcd\n")
					}
				}
			case 3: // Repetitive periodic boilerplate (tests false-hit retry & wide budget)
				n := 100 + a*8
				for k := range n {
					s := "boilerplate_line_" + strconv.Itoa((k+b)%7) + "_0123456789abcdef\n"
					xb.WriteString(s)
					if k%13 == 0 {
						yb.WriteString("changed_" + s)
					} else {
						yb.WriteString(s)
					}
				}
			}
		}

		x, y := xb.String(), yb.String()
		var buf1, buf2 [8]block.Block
		xl1, yl1, _ := AppendSplit(buf1[:0], x, y, SkipInterior)
		xl2, yl2, _ := AppendSplit(buf2[:0], x, y, SkipEdges)
		if xl1.Len() != xl2.Len() || yl1.Len() != yl2.Len() {
			t.Fatalf("Len mismatch: skip=(%d,%d) noskip=(%d,%d)", xl1.Len(), yl1.Len(), xl2.Len(), yl2.Len())
		}
		xl1.Release()
		yl1.Release()
		xl2.Release()
		yl2.Release()

		if !linesPerfCheckEnabled() {
			return
		}
		runSkip := func() {
			var b [8]block.Block
			xl, yl, _ := AppendSplit(b[:0], x, y, SkipInterior)
			xl.Release()
			yl.Release()
		}
		runNoSkip := func() {
			var b [8]block.Block
			xl, yl, _ := AppendSplit(b[:0], x, y, SkipEdges)
			xl.Release()
			yl.Release()
		}
		minDelta := 900 * time.Microsecond
		if linesFuzzing() {
			minDelta = 1800 * time.Microsecond
		}
		if cMed, rMed, bad := confirmLinesSlower(runSkip, runNoSkip, 5.0, minDelta); bad {
			t.Fatalf("AppendSplit(SkipInterior) regressed vs SkipEdges: %v vs %v (len %d,%d)", cMed, rMed, len(x), len(y))
		}
	})
}
