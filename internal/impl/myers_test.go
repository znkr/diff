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

package impl

import (
	"crypto/sha256"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/rvecs"
)

func initTestSolverFunc[T any](x, y []T, eq func(a, b T) bool) (s solverFunc[T], b block.Block) {
	b = trimBoundsEq(x, y, block.Make(0, 0, len(x), len(y)), eq)
	rx, ry := rvecs.Make(len(x), len(y))
	s.init(x, y, rx, ry)
	s.myers.prepare(x, y, b)
	return
}

func initTestSolverInt(x, y []int, numIDs int) (s solverInt, b block.Block) {
	b = trimBounds(x, y, block.Make(0, 0, len(x), len(y)))
	xidx := make([]int, len(x))
	for i := range xidx {
		xidx[i] = i
	}
	yidx := make([]int, len(y))
	for i := range yidx {
		yidx[i] = i
	}
	rx, ry := rvecs.Make(len(x), len(y))
	s.init(x, y, xidx, yidx, rx, ry, numIDs, b.Size())
	return
}

func TestMyersSplit(t *testing.T) {
	tests := []struct {
		inX, inY     string
		wantX, wantY string
	}{
		// The input and output of this tests are strings containing markers
		// that define ranges. For example, ab[cde]fg represents the string
		// abcdefg and the range [2, 5]. The input consists of two strings and
		// must always define a single range (the area of interest). The output
		// are two strings representing the split areas. Everything in between
		// the two splits must be identical in both output strings.
		//
		// In the diffing algorithm, the outputs ranges will be used as input
		// ranges recursively. This pattern is emulated below.
		//
		// I realize that this is a bit unconventional, but I wanted a way to
		// understand the test at a glace without looking up strings parts from
		// indices and this is the best I could come up with.
		//
		//     inX          inY          wantX         wantY
		{"[ABCABBA]", "[CBABAC]", "[ABC]AB[BA]", "[CB]AB[AC]"},
		{"[ABC]ABBA", "[CB]ABAC", "[A]B[C]ABBA", "[C]B[]ABAC"},
		{"ABCAB[BA]", "CBAB[AC]", "ABCAB[B]A[]", "CBAB[]A[C]"},
		{"[A]BCABBA", "[C]BABAC", "[][A]BCABBA", "[C][]BABAC"},
		{"AB[C]ABBA", "CB[]ABAC", "AB[C][]ABBA", "CB[][]ABAC"},

		{"[Florian]", "[Zenker]", "[F][lorian]", "[Zenke][r]"},
		{"F[lorian]", "[Zenke]r", "F[lor][ian]", "[Ze][nke]r"},
		{"F[lor]ian", "[Ze]nker", "F[l][or]ian", "[Ze][]nker"},
		{"Flor[ian]", "Ze[nke]r", "Flor[ia]n[]", "Ze[]n[ke]r"},

		{"[axxxxxxxxb]", "[cxxxxxxxxd]", "[a]xxxxxxxx[b]", "[c]xxxxxxxx[d]"},
		{"[axxxyyxxxb]", "[cxxxzzxxxd]", "[axxx][yyxxxb]", "[cxxxzz][xxxd]"},
		{"[axxx]yyxxxb", "[cxxxzz]xxxd", "[a]xxx[]yyxxxb", "[c]xxx[zz]xxxd"},
		{"axxx[yyxxxb]", "cxxxzz[xxxd]", "axxx[yy]xxx[b]", "cxxxzz[]xxx[d]"},

		// For performance and simplicity, split skips the d=0 diagonal that
		// handles matches in prefixes, suffixes and fully identical inputs.
		// These are handled at a higher level, this test only makes sure that
		// prefix and postfix are handled correctly
		{"abcdefg[0]", "abcdefg[]", "abcdefg[0][]", "abcdefg[][]"},
		{"[0]abcdefg", "[]abcdefg", "[0][]abcdefg", "[][]abcdefg"},
		{"abcd[0]efg", "abcd[]efg", "abcd[0][]efg", "abcd[][]efg"},

		// Differently sized inputs will cause the algorithm to walk over the
		// edge of the grid. The tests below test that this edge condition is
		// handled correctly.
		{"[abcdefghijklmnoparstuvzxyz]", "[x]", "[abcdefghijklm][noparstuvzxyz]", "[][x]"},
		{"[abcdefghijklmnoparstuvzxyz]", "[]", "[abcdefghijklm][noparstuvzxyz]", "[][]"},
		{"[x]", "[abcdefghijklmnoparstuvzxyz]", "[][x]", "[abcdefghijklm][noparstuvzxyz]"},
		{"[]", "[abcdefghijklmnoparstuvzxyz]", "[][]", "[abcdefghijklm][noparstuvzxyz]"},

		// We're not testing the case that both x and y are empty, because we're
		// never going to call it with an empty input.
	}

	eq := func(a, b byte) bool { return a == b }
	for _, tt := range tests {
		x, smin, smax := parseSplitInput(tt.inX)
		y, tmin, tmax := parseSplitInput(tt.inY)

		m, b0 := initTestSolverFunc([]byte(x), []byte(y), eq)
		defer rvecs.Release(&m.rx, &m.ry)
		defer m.release()
		if smin < b0.X0 || smax > b0.X1 {
			t.Fatalf("invalid test case: s outside of valid range: [%v, %v] not in [%v, %v]", smin, smax, b0.X0, b0.X1)
		}
		if tmin < b0.Y0 || tmax > b0.Y1 {
			t.Fatalf("invalid test case: t outside of valid range: [%v, %v] not in [%v, %v]", tmin, tmax, b0.Y0, b0.Y1)
		}
		if smin == smax && tmin == tmax {
			t.Fatalf("invalid test case: both ranges are empty.")
		}
		r := m.myers.splitMyers(block.Make(smin, tmin, smax, tmax), true, eq)

		gotX := renderSplitResult(x, smin, r.mid.X0, r.mid.X1, smax)
		gotY := renderSplitResult(y, tmin, r.mid.Y0, r.mid.Y1, tmax)
		if gotX != tt.wantX || gotY != tt.wantY {
			t.Errorf("splitting %v, %v -> %v, %v, want %v, %v", tt.inX, tt.inY, gotX, gotY, tt.wantX, tt.wantY)
		}

		if x[r.mid.X0:r.mid.X1] != y[r.mid.Y0:r.mid.Y1] {
			t.Errorf("splitting %v, %v resulted in inconsistent middle: %v != %v", tt.inX, tt.inY, x[r.mid.X0:r.mid.X1], y[r.mid.Y0:r.mid.Y1])
		}
	}
}

func TestMyersCompare_commonPrefixSuffix(t *testing.T) {
	// compare is called on pieces of the inputs that can start or end with
	// matches. The first and last elements of x and y differ, so init doesn't
	// strip anything, and compare gets the piece between them.
	tests := []struct {
		x, y string
		want int // number of edits
	}{
		{"zabz", "yacy", 2}, // common prefix "a"
		{"zbaz", "ycay", 2}, // common suffix "a"
		{"zaabz", "yaacy", 2},
		{"zabcz", "yaxcy", 2}, // common prefix "a" and suffix "c"
	}
	eq := func(a, b byte) bool { return a == b }
	for _, tt := range tests {
		x, y := []byte(tt.x), []byte(tt.y)
		m, _ := initTestSolverFunc(x, y, eq)
		m.solve(block.Make(0, 0, len(x), len(y)).Trim(1, 1), true, eq)
		got := 0
		for i := 1; i < len(x)-1; i++ {
			if m.rx.Get(i) {
				got++
			}
		}
		for i := 1; i < len(y)-1; i++ {
			if m.ry.Get(i) {
				got++
			}
		}
		rvecs.Release(&m.rx, &m.ry)
		m.release()
		if got != tt.want {
			t.Errorf("compare(%q, %q) between the first and last element = %d edits, want %d", tt.x, tt.y, got, tt.want)
		}
	}
}

func TestMyersSplit_largeRandomInputs(t *testing.T) {
	eq := func(x, y int32) bool { return x == y }
	for i := range 20 {
		seed := sha256.Sum256(fmt.Append(nil, i))
		t.Run(fmt.Sprintf("seed=%x", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewChaCha8(seed))
			// must be large enough to beat the min cost limit
			x := make([]int32, 1<<16-rng.IntN(1<<10))
			for s := range x {
				x[s] = int32(rng.IntN(10))
			}
			// must be large enough to beat the min cost limit
			y := make([]int32, 1<<16-rng.IntN(1<<10))
			for t := range y {
				y[t] = int32(rng.IntN(10))
			}

			m, b := initTestSolverFunc(x, y, eq)
			defer rvecs.Release(&m.rx, &m.ry)
			defer m.release()
			r := m.myers.splitMyers(b, false, eq)
			if !slices.Equal(x[r.mid.X0:r.mid.X1], y[r.mid.Y0:r.mid.Y1]) {
				t.Errorf("splitting resulted in non-matching middle in iteration %d, %+v", i, r)
			}
		})
	}
}

func TestMyersSplit_largeSimilarInputs(t *testing.T) {
	eq := func(x, y int32) bool { return x == y }
	for i := range 20 {
		seed := sha256.Sum256(fmt.Append(nil, i))
		t.Run(fmt.Sprintf("seed=%x", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewChaCha8(seed))
			// must be large enough to beat the min cost limit
			x := make([]int32, 1<<16-rng.IntN(1<<10))
			for s := range x {
				x[s] = int32(rng.IntN(10))
			}
			// must be large enough to beat the min cost limit
			y := make([]int32, 1<<16-rng.IntN(1<<10))
			for t := range y {
				if t%30 < 5 || t+3 >= len(x) {
					// Five lines of noise
					y[t] = int32(rng.IntN(10))
				} else {
					// 25 lines of equality
					y[t] = x[t+3]
				}
			}

			m, b := initTestSolverFunc(x, y, eq)
			defer rvecs.Release(&m.rx, &m.ry)
			defer m.release()
			r := m.myers.splitMyers(b, false, eq)
			if !slices.Equal(x[r.mid.X0:r.mid.X1], y[r.mid.Y0:r.mid.Y1]) {
				t.Errorf("splitting resulted in non-matching middle in iteration %d, %+v", i, r)
			}
			// The inputs share runs of 25 elements, so the GOOD_DIAGONAL
			// heuristic finds a middle of at least goodDiagMinLen.
			if r.mid.X1-r.mid.X0 < goodDiagMinLen {
				t.Errorf("splitting resulted in a middle of %d elements in iteration %d, want at least %d", r.mid.X1-r.mid.X0, i, goodDiagMinLen)
			}
		})
	}
}

func FuzzMyersSplit(f *testing.F) {
	f.Add([]byte("abc"), []byte("axc"), true)
	f.Add([]byte("abcdef"), []byte("abxdef"), false)
	f.Add([]byte("a"), []byte("b"), true)
	f.Add([]byte("aaaaaa"), []byte("aaabaaa"), false)
	eq := func(a, b byte) bool { return a == b }
	f.Fuzz(func(t *testing.T, x, y []byte, optimal bool) {
		m, b := initTestSolverFunc(x, y, eq)
		defer rvecs.Release(&m.rx, &m.ry)
		defer m.release()

		if b.X0 == b.X1 && b.Y0 == b.Y1 {
			t.Skip("invalid test case: both ranges are empty (e.g. because the inputs are identical)")
		}

		r := m.myers.splitMyers(b, optimal, eq)
		if r.mid.X0 < b.X0 || r.mid.X0 > r.mid.X1 || r.mid.X1 > b.X1 ||
			r.mid.Y0 < b.Y0 || r.mid.Y0 > r.mid.Y1 || r.mid.Y1 > b.Y1 {
			t.Fatalf("splitMyers mid %v out of bounds %v", r.mid, b)
		}
		if !slices.Equal(x[r.mid.X0:r.mid.X1], y[r.mid.Y0:r.mid.Y1]) {
			t.Errorf("found a middle that didn't match: %q vs %q", x[r.mid.X0:r.mid.X1], y[r.mid.Y0:r.mid.Y1])
		}
		if b.X1-b.X0 >= 2 && b.Y1-b.Y0 >= 2 {
			if (r.mid.X0 == b.X0 && r.mid.Y0 == b.Y0 && r.mid.X1 == b.X0 && r.mid.Y1 == b.Y0) ||
				(r.mid.X0 == b.X1 && r.mid.Y0 == b.Y1 && r.mid.X1 == b.X1 && r.mid.Y1 == b.Y1) {
				t.Fatalf("splitMyers made no progress: mid=%v b=%v", r.mid, b)
			}
			// Also exercise myersInt.splitMyers and splitWu on integer IDs.
			xi := make([]int, len(x))
			yi := make([]int, len(y))
			for i, c := range x {
				xi[i] = int(c)
			}
			for i, c := range y {
				yi[i] = int(c)
			}
			si, bi := initTestSolverInt(xi, yi, 256)
			defer rvecs.Release(&si.rx, &si.ry)
			defer si.release()
			if bi.X1-bi.X0 >= 2 && bi.Y1-bi.Y0 >= 2 {
				si.myers.prepare(si.x, si.y, bi, si.maxDiag, si.costDiag)
				var ri splitResult
				switch {
				case (bi.X1-bi.X0)-(bi.Y1-bi.Y0) >= 4:
					ri = si.myers.splitWu(bi, optimal, false)
				case (bi.Y1-bi.Y0)-(bi.X1-bi.X0) >= 4:
					si.myers.swapXY()
					ri = si.myers.splitWu(bi.Swap(), optimal, false)
					si.myers.swapXY()
					ri.mid = ri.mid.Swap()
				default:
					ri = si.myers.splitMyers(bi, optimal, false)
				}
				if ri.outcome == splitMidpoint {
					if !slices.Equal(xi[ri.mid.X0:ri.mid.X1], yi[ri.mid.Y0:ri.mid.Y1]) {
						t.Fatalf("myersInt split mid mismatch: %v vs %v", xi[ri.mid.X0:ri.mid.X1], yi[ri.mid.Y0:ri.mid.Y1])
					}
				}
			}
		}
	})
}

func parseSplitInput(in string) (out string, min, max int) {
	var sb strings.Builder
	sb.Grow(len(in) - 2)

	min, max = math.MinInt, math.MaxInt
	offs := 0
	for i, c := range in {
		switch c {
		case '[':
			if min != math.MinInt {
				panic("invalid split input spec: " + in)
			}
			min = i
			offs++
		case ']':
			if max != math.MaxInt {
				panic("invalid split input spec: " + in)
			}
			max = i - offs
			offs++
		default:
			sb.WriteRune(c)
		}
	}
	if min == math.MinInt || max == math.MaxInt {
		panic("invalid split input spec: " + in)
	}
	out = sb.String()
	return
}

func renderSplitResult(in string, min0, max0, min1, max1 int) string {
	var sb strings.Builder
	sb.Grow(len(in) + 4)

	for i := min(min0, 0); i < max(max1+1, len(in)); i++ {
		if min0 == i {
			sb.WriteRune('[')
		}
		if max0 == i {
			sb.WriteRune(']')
		}

		if min1 == i {
			sb.WriteRune('[')
		}
		if max1 == i {
			sb.WriteRune(']')
		}
		if i >= 0 && i < len(in) {
			sb.WriteByte(in[i])
		}

	}
	return sb.String()
}

// TestMyersCompare_vArrayBounds runs compare on random inputs, including
// heavily skewed ones. The v-arrays are sized for k in [-M-1, N+1], so a split
// that leaves that range fails a bounds check.
func TestMyersCompare_vArrayBounds(t *testing.T) {
	eq := func(x, y int32) bool { return x == y }
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 200 {
		n := rng.IntN([]int{10, 100, 1000, 5000}[i%4])
		m := rng.IntN([]int{10, 100, 1000, 5000}[(i/4)%4])
		alpha := []int{2, 5, 50}[i%3]
		x := make([]int32, n)
		for s := range x {
			x[s] = int32(rng.IntN(alpha))
		}
		y := make([]int32, m)
		for t := range y {
			if t < n && rng.IntN(4) != 0 {
				y[t] = x[t]
			} else {
				y[t] = int32(rng.IntN(alpha))
			}
		}
		for _, optimal := range []bool{true, false} {
			my, b := initTestSolverFunc(x, y, eq)
			if got, want := len(my.myers.vf), b.Size()+3; got != want {
				t.Fatalf("len(vf) = %d, want %d", got, want)
			}
			my.solve(b, optimal, eq)
			rvecs.Release(&my.rx, &my.ry)
			my.release()
		}
	}
}

func TestMyersTooExpensiveBounds(t *testing.T) {
	b := block.Make(10, 20, 20, 30)
	vlen := b.Size() + 3
	v0 := (b.Y1 - b.X0) + 1
	vf := make([]int, vlen)
	vb := make([]int, vlen)
	for i := range vf {
		vf[i] = math.MinInt
		vb[i] = math.MaxInt
	}
	// Forward stuck at (smin, tmin) and backward stuck at (smin, tmin) or
	// (smax, tmax) must not produce a non-shrinking split or panic; fallback
	// returns the geometric midpoint.
	fmid := b.X0 - b.Y0
	vf[v0+fmid] = b.X0
	vb[v0+fmid] = b.X0
	r := myersTooExpensive(vf, vb, v0, fmid, fmid, fmid, fmid, b)
	if r.mid != block.Make(15, 25, 15, 25) {
		t.Fatalf("got mid %+v, want geometric midpoint (15,25)-(15,25)", r.mid)
	}
}

// dpEditDistance computes the exact minimal edit distance (deletions +
// insertions) between x and y.
// between x and y via standard O(NM) dynamic programming for test verification.
func dpEditDistance(x, y []int) int {
	n, m := len(x), len(y)
	prev := make([]int, m+1)
	curr := make([]int, m+1)
	for j := 0; j <= m; j++ {
		prev[j] = j
	}
	for i := 1; i <= n; i++ {
		curr[0] = i
		xi := x[i-1]
		for j := 1; j <= m; j++ {
			if xi == y[j-1] {
				curr[j] = prev[j-1]
			} else {
				curr[j] = 1 + min(prev[j], curr[j-1])
			}
		}
		prev, curr = curr, prev
	}
	return prev[m]
}

func applyAndCount(t *testing.T, x, y []int, rx, ry interface {
	Get(int) bool
}) int {
	t.Helper()
	var got []int
	edits := 0
	s, u := 0, 0
	for s < len(x) || u < len(y) {
		if s < len(x) && rx.Get(s) {
			edits++
			s++
		} else if u < len(y) && ry.Get(u) {
			got = append(got, y[u])
			edits++
			u++
		} else {
			if s >= len(x) || u >= len(y) || x[s] != y[u] {
				t.Fatalf("mismatch at s=%d u=%d", s, u)
			}
			got = append(got, x[s])
			s++
			u++
		}
	}
	if !slices.Equal(got, y) {
		t.Fatalf("reconstructed slice != y")
	}
	return edits
}

func TestWuMinimalExact(t *testing.T) {
	eq := func(a, b int) bool { return a == b }

	// Explicit edge cases: p=0 right-wall hit, M=1, N=1, P=0 subsequence,
	// disjoint.
	edgeCases := [][2][]int{
		// p=0 right-wall hit: x ends with match to y[0], y has extra tail.
		{append(slices.Repeat([]int{0}, 300), 1), {1, 2}},
		{{1, 2}, append(slices.Repeat([]int{0}, 300), 1)},
		// M == 1 with match in middle and without match.
		{append(append(slices.Repeat([]int{0}, 150), 7), slices.Repeat([]int{0}, 150)...), {7}},
		{slices.Repeat([]int{0}, 300), {7}},
		{{7}, append(append(slices.Repeat([]int{0}, 150), 7), slices.Repeat([]int{0}, 150)...)},
		{{7}, slices.Repeat([]int{0}, 300)},
		// Small disjoint and near-disjoint asymmetric inputs.
		{slices.Repeat([]int{0}, 20), slices.Repeat([]int{1}, 6)},
		{slices.Repeat([]int{1}, 6), slices.Repeat([]int{0}, 20)},
		{slices.Repeat([]int{0}, 12), slices.Repeat([]int{1}, 4)},
		{slices.Repeat([]int{1}, 4), slices.Repeat([]int{0}, 12)},
		{slices.Repeat([]int{0}, 80), slices.Repeat([]int{1}, 12)},
		{slices.Repeat([]int{1}, 12), slices.Repeat([]int{0}, 80)},
		{append(slices.Repeat([]int{1}, 19), 9), append(slices.Repeat([]int{2}, 5), 9)},
		{append([]int{9}, slices.Repeat([]int{1}, 19)...), append([]int{9}, slices.Repeat([]int{2}, 5)...)},
		{append(slices.Repeat([]int{1}, 10), append([]int{9}, slices.Repeat([]int{1}, 15)...)...), append(slices.Repeat([]int{2}, 3), append([]int{9}, slices.Repeat([]int{2}, 4)...)...)},
	}

	rng := rand.New(rand.NewPCG(42, 99))
	for i := range 120 {
		longLen := 64 + rng.IntN(320)
		shortLen := 1 + rng.IntN(longLen-16)
		alpha := []int{2, 3, 5, 20}[i%4]
		a := make([]int, longLen)
		for k := range a {
			a[k] = rng.IntN(alpha)
		}
		b := make([]int, shortLen)
		for k := range b {
			b[k] = rng.IntN(alpha)
		}
		if i%2 == 0 {
			edgeCases = append(edgeCases, [2][]int{a, b})
		} else {
			edgeCases = append(edgeCases, [2][]int{b, a})
		}
	}

	for idx, tc := range edgeCases {
		x, y := tc[0], tc[1]
		want := dpEditDistance(x, y)

		mi, b := initTestSolverInt(x, y, 0)
		mi.solveTrimmed(b, true)
		gotInt := applyAndCount(t, x, y, mi.rx, mi.ry)
		rvecs.Release(&mi.rx, &mi.ry)
		mi.release()
		if gotInt != want {
			t.Fatalf("case %d (len %d vs %d): solverInt minimal edits = %d, want %d", idx, len(x), len(y), gotInt, want)
		}

		mg, b := initTestSolverFunc(x, y, eq)
		mg.solveTrimmed(b, true, eq)
		gotGen := applyAndCount(t, x, y, mg.rx, mg.ry)
		rvecs.Release(&mg.rx, &mg.ry)
		mg.release()
		if gotGen != want {
			t.Fatalf("case %d (len %d vs %d): solverFunc[int] minimal edits = %d, want %d", idx, len(x), len(y), gotGen, want)
		}
	}
}

func TestWuDefaultHeuristics(t *testing.T) {
	eq := func(a, b int) bool { return a == b }

	rng := rand.New(rand.NewPCG(777, 888))
	makeSeq := func(n, base int) []int {
		s := make([]int, n)
		for i := range s {
			s[i] = base + rng.IntN(500)
		}
		return s
	}

	// Case 1: high-similarity asymmetric sequences with a 40-element matching
	// run reachable once wuCells >= goodDiagCostLimit^2 (GOOD_DIAGONAL in Wu).
	a1 := make([]int, 3600)
	b1 := make([]int, 3000)
	for i := range a1 {
		a1[i] = 10000 + i
	}
	for i := range b1 {
		b1[i] = 20000 + i
	}
	for i := range 2800 {
		if i%4 != 0 {
			b1[i] = a1[i+300]
		}
	}
	for i := range 40 {
		b1[250+i] = a1[550+i]
	}

	// Case 2: completely disjoint sequences with capped costLimit
	// (TOO_EXPENSIVE).
	a2 := makeSeq(3500, 0)
	b2 := makeSeq(2900, 1000)

	for _, tc := range [][2][]int{{a1, b1}, {b1, a1}} {
		x, y := tc[0], tc[1]

		mi, b := initTestSolverInt(x, y, 100000)
		mi.solveTrimmed(b, false)
		editsInt := applyAndCount(t, x, y, mi.rx, mi.ry)
		rvecs.Release(&mi.rx, &mi.ry)
		mi.release()
		if editsInt > 3000 {
			t.Fatalf("solverInt GOOD_DIAGONAL produced unexpectedly large diff: edits=%d", editsInt)
		}

		mg, b := initTestSolverFunc(x, y, eq)
		mg.solveTrimmed(b, false, eq)
		editsGen := applyAndCount(t, x, y, mg.rx, mg.ry)
		rvecs.Release(&mg.rx, &mg.ry)
		mg.release()
		if editsGen > 3000 {
			t.Fatalf("solverFunc[int] GOOD_DIAGONAL produced unexpectedly large diff: edits=%d", editsGen)
		}
	}

	for _, tc := range [][2][]int{{a2, b2}, {b2, a2}} {
		x, y := tc[0], tc[1]

		mi, b := initTestSolverInt(x, y, 0)
		mi.myers.costLimit = 320
		mi.solveTrimmed(b, false)
		applyAndCount(t, x, y, mi.rx, mi.ry)
		rvecs.Release(&mi.rx, &mi.ry)
		mi.release()

		mg, b := initTestSolverFunc(x, y, eq)
		mg.myers.costLimit = 320
		mg.solveTrimmed(b, false, eq)
		applyAndCount(t, x, y, mg.rx, mg.ry)
		rvecs.Release(&mg.rx, &mg.ry)
		mg.release()
	}
}

// TestWuOverlapSplitCorners verifies that empty Wu overlap splits at the grid
// corners step inward along the incoming edge and that outer-band backward
// splits clamp out-of-bounds neighbors to wuPosInf.
func TestWuOverlapSplitCorners(t *testing.T) {
	// Forward corner step-back at (smax, tmax).
	smax, tmax := 20, 12
	k := smax - tmax
	if got := wuOverlapSplitForward(smax, smax, k, smax, tmax, true); got != block.Make(smax-1, tmax, smax-1, tmax) {
		t.Fatalf("wuOverlapSplitForward(cameFromX=true) = %+v, want (%d,%d)", got, smax-1, tmax)
	}
	if got := wuOverlapSplitForward(smax, smax, k, smax, tmax, false); got != block.Make(smax, tmax-1, smax, tmax-1) {
		t.Fatalf("wuOverlapSplitForward(cameFromX=false) = %+v, want (%d,%d)", got, smax, tmax-1)
	}

	// Backward corner step-forward at (smin, tmin).
	smin, tmin := 4, 7
	kb := smin - tmin
	if got := wuOverlapSplitBackward(smin, smin, kb, smin, tmin, true); got != block.Make(smin+1, tmin, smin+1, tmin) {
		t.Fatalf("wuOverlapSplitBackward(cameFromX=true) = %+v, want (%d,%d)", got, smin+1, tmin)
	}
	if got := wuOverlapSplitBackward(smin, smin, kb, smin, tmin, false); got != block.Make(smin, tmin+1, smin, tmin+1) {
		t.Fatalf("wuOverlapSplitBackward(cameFromX=false) = %+v, want (%d,%d)", got, smin, tmin+1)
	}

	// wuOuterSplitBackward with b-k < tmin (vertical neighbor out of top wall)
	// and with vb[v0+k+1] <= smin (horizontal neighbor out of left wall).
	vb := make([]int, 32)
	for i := range vb {
		vb[i] = wuPosInf
	}
	v0 := 16
	vb[v0+kb] = smin
	vb[v0+kb+1] = smin + 2 // a = smin + 1
	vb[v0+kb-1] = smin - 1 // b-kb = tmin-1 < tmin -> clamped to wuPosInf
	if got := wuOuterSplitBackward(vb, v0, kb, smin, tmin); got != block.Make(smin, tmin, smin+1, tmin+1) {
		t.Fatalf("wuOuterSplitBackward(b clamped) = %+v, want (%d,%d)-(%d,%d)", got, smin, tmin, smin+1, tmin+1)
	}
	vb[v0+kb+1] = smin     // a clamped to wuPosInf
	vb[v0+kb-1] = smin + 1 // b = smin + 1, b-kb = tmin + 1 >= tmin
	if got := wuOuterSplitBackward(vb, v0, kb, smin, tmin); got != block.Make(smin, tmin, smin+1, tmin+1) {
		t.Fatalf("wuOuterSplitBackward(a clamped) = %+v, want (%d,%d)-(%d,%d)", got, smin, tmin, smin+1, tmin+1)
	}
}

// TestWuTooExpensive verifies all three selection branches of wuTooExpensive:
// geometric midpoint fallback when frontiers sit on the boundary, forward
// frontier winning, and backward frontier winning.
func TestWuTooExpensive(t *testing.T) {
	b := block.Make(10, 20, 30, 32)
	vlen := b.Size() + 5
	v0 := (b.Y1 - b.X0) + 2
	bandLo := b.X0 - b.Y0
	bandHi := b.X1 - b.Y1

	makeV := func() ([]int, []int) {
		vf := make([]int, vlen)
		vb := make([]int, vlen)
		for i := range vf {
			vf[i] = wuNegInf
			vb[i] = wuPosInf
		}
		return vf, vb
	}

	// Case 1: geometric midpoint fallback when all frontiers are on boundary.
	vf, vb := makeV()
	vf[v0+bandLo] = b.X0
	vb[v0+bandHi] = b.X1
	r := wuTooExpensive(vf, vb, v0, bandLo, bandHi, bandLo, bandHi, bandLo, bandHi, b)
	if r.mid != block.Make(20, 26, 20, 26) {
		t.Fatalf("midpoint fallback = %+v, want (20,26)", r.mid)
	}

	// Case 2: forward interior endpoint wins over backward.
	vf, vb = makeV()
	vf[v0+bandLo] = 18 // t = 28, progress = 16
	vb[v0+bandHi] = 28 // t = 30, progress = 4
	r = wuTooExpensive(vf, vb, v0, bandLo, bandHi, bandLo, bandHi, bandLo, bandHi, b)
	if r.mid != block.Make(18, 28, 18, 28) {
		t.Fatalf("fbest wins = %+v, want (18,28)", r.mid)
	}

	// Case 3: backward interior endpoint wins over forward.
	vf, vb = makeV()
	vf[v0+bandLo] = 12 // t = 22, progress = 4
	vb[v0+bandHi] = 20 // t = 22, progress = 20
	r = wuTooExpensive(vf, vb, v0, bandLo, bandHi, bandLo, bandHi, bandLo, bandHi, b)
	if r.mid != block.Make(20, 22, 20, 22) {
		t.Fatalf("bbest wins = %+v, want (20,22)", r.mid)
	}
}

// TestMyersIntTooExpensive verifies that myersInt.splitMyers aborts at
// costLimit and returns a shrinking midpoint when Bit-LCS bailout is disabled.
func TestMyersIntTooExpensive(t *testing.T) {
	x := slices.Repeat([]int{1}, 400)
	y := slices.Repeat([]int{2}, 400)
	mi, b := initTestSolverInt(x, y, 4)
	defer rvecs.Release(&mi.rx, &mi.ry)
	defer mi.release()
	mi.myers.prepare(mi.x, mi.y, b, mi.maxDiag, mi.costDiag)
	mi.myers.costLimit = 32
	r := mi.myers.splitMyers(b, false, false)
	if r.outcome != splitMidpoint {
		t.Fatalf("splitMyers outcome = %v, want splitMidpoint", r.outcome)
	}
	if r.mid.X0 <= b.X0 && r.mid.Y0 <= b.Y0 || r.mid.X1 >= b.X1 && r.mid.Y1 >= b.Y1 {
		t.Fatalf("splitMyers TOO_EXPENSIVE did not shrink: mid=%+v b=%+v", r.mid, b)
	}
}
