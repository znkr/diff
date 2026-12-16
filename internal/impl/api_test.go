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
	"hash/maphash"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

func TestDiff(t *testing.T) {
	tests := []struct {
		name string
		x, y []string
		want string
	}{
		{
			name: "identical",
			x:    []string{"foo", "bar", "baz"},
			y:    []string{"foo", "bar", "baz"},
			want: "MMM",
		},
		{
			name: "empty",
			x:    nil,
			y:    nil,
			want: "",
		},
		{
			name: "x-empty",
			x:    nil,
			y:    []string{"foo", "bar", "baz"},
			want: "III",
		},
		{
			name: "y-empty",
			x:    []string{"foo", "bar", "baz"},
			y:    nil,
			want: "DDD",
		},
		{
			name: "ABCABBA_to_CBABAC",
			x:    strings.Split("ABCABBA", ""),
			y:    strings.Split("CBABAC", ""),
			want: "DIMDMMDMI",
		},
		{
			name: "same-prefix",
			x:    []string{"foo", "bar"},
			y:    []string{"foo", "baz"},
			want: "MDI",
		},
		{
			name: "same-suffix",
			x:    []string{"foo", "bar"},
			y:    []string{"loo", "bar"},
			want: "DIM",
		},
		{
			name: "largish",
			x:    strings.Split("xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaay", ""),
			y:    strings.Split("waaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaait", ""),
			want: "DIMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMMDII",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("diff", func(t *testing.T) {
				cfg := config.Default
				rx, ry := Diff(tt.x, tt.y, cfg)
				got := render(rx, ry, len(tt.x), len(tt.y))
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("Diff(...) differs [-want,+got]:\n%s", diff)
				}
			})

			t.Run("diff_with_anchoring", func(t *testing.T) {
				cfg := config.Default
				cfg.ForceAnchoringHeuristic = true
				rx, ry := Diff(tt.x, tt.y, cfg)
				got := render(rx, ry, len(tt.x), len(tt.y))
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("Diff(...) differs [-want,+got]:\n%s", diff)
				}
			})

			t.Run("diff_func", func(t *testing.T) {
				cfg := config.Default
				rx, ry := DiffFunc(tt.x, tt.y, func(a, b string) bool { return a == b }, cfg)
				got := render(rx, ry, len(tt.x), len(tt.y))
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("DiffFunc(...) differs [-want,+got]:\n%s", diff)
				}
			})
		})
	}
}

func TestDiffMatchesDiffFunc(t *testing.T) {
	// Diff assigns IDs with ==, DiffFunc compares with ==. For types where ==
	// is unusual, both must produce valid edit scripts, and in minimal mode
	// both must produce the same number of edits.
	type withPtr struct {
		p *int
		n int
	}
	rng := rand.New(rand.NewPCG(7, 8))
	nan := math.NaN()
	floats := []float64{0, math.Copysign(0, -1), 1, nan, math.Inf(1), 2.5}
	anys := []any{1, "1", 1.0, int64(1), nil, [2]int{1, 2}, struct{}{}, nan}
	ptrs := []*int{new(int), new(int), nil}
	for range 300 {
		n, m := rng.IntN(30), rng.IntN(30)
		fx, fy := make([]float64, n), make([]float64, m)
		ax, ay := make([]any, n), make([]any, m)
		px, py := make([]withPtr, n), make([]withPtr, m)
		for i := range n {
			fx[i] = floats[rng.IntN(len(floats))]
			ax[i] = anys[rng.IntN(len(anys))]
			px[i] = withPtr{ptrs[rng.IntN(len(ptrs))], rng.IntN(2)}
		}
		for i := range m {
			fy[i] = floats[rng.IntN(len(floats))]
			ay[i] = anys[rng.IntN(len(anys))]
			py[i] = withPtr{ptrs[rng.IntN(len(ptrs))], rng.IntN(2)}
		}
		checkDiffMatchesDiffFunc(t, fx, fy)
		checkDiffMatchesDiffFunc(t, ax, ay)
		checkDiffMatchesDiffFunc(t, px, py)
	}
}

func TestDiffLinesPrefixSuffix(t *testing.T) {
	// DiffLines with prefix and suffix returns the diff of the lines in
	// between, and matches for the prefix and suffix. The prefix and suffix
	// lines differ between x and y, so comparing them changes the result.
	rng := rand.New(rand.NewPCG(1, 2))
	gen := func(n int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = strings.Repeat("a", 1+rng.IntN(3))
		}
		return s
	}
	for range 500 {
		npre, nsuf := rng.IntN(5), rng.IntN(5)
		xmid, ymid := gen(rng.IntN(10)), gen(rng.IntN(10))
		// The prefix and suffix passed to DiffLines are maximal, so the middles
		// start and end with different lines.
		for len(xmid) > 0 && len(ymid) > 0 && xmid[0] == ymid[0] {
			xmid, ymid = xmid[1:], ymid[1:]
		}
		for len(xmid) > 0 && len(ymid) > 0 && xmid[len(xmid)-1] == ymid[len(ymid)-1] {
			xmid, ymid = xmid[:len(xmid)-1], ymid[:len(ymid)-1]
		}
		x, y, _ := lines.AppendSplit(
			nil,
			text(slices.Concat(fill(npre, "x"), xmid, fill(nsuf, "x"))),
			text(slices.Concat(fill(npre, "y"), ymid, fill(nsuf, "y"))),
			lines.SkipEdges,
		)
		for _, cfg := range []config.Config{
			{Mode: config.ModeMinimal},
			{Mode: config.ModeDefault},
			{Mode: config.ModeDefault, ForceAnchoringHeuristic: true},
		} {
			rx, ry := Diff(xmid, ymid, cfg)
			want := strings.Repeat("M", npre) + render(rx, ry, len(xmid), len(ymid)) + strings.Repeat("M", nsuf)
			active := []block.Block{block.Make(0, 0, x.Len(), y.Len()).Trim(npre, nsuf)}
			rx, ry = DiffLines(&x, &y, active, cfg)
			got := render(rx, ry, x.Len(), y.Len())
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("DiffLines(%v, %v) with prefix %d and suffix %d differs [-want,+got]:\n%s", x, y, npre, nsuf, diff)
			}
		}
		x.Release()
		y.Release()
	}
}

func TestDiffLinesMatchesDiff(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	gen := func(n, alpha int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = strings.Repeat("a", rng.IntN(alpha))
		}
		return s
	}
	for range 500 {
		alpha := 1 + rng.IntN(20)
		xl, yl := gen(rng.IntN(200), alpha), gen(rng.IntN(200), alpha)
		var blkBufS, blkBufB [4]block.Block
		x, y, blkS := lines.AppendSplit(blkBufS[:0], text(xl), text(yl), lines.SkipEdges)
		xb, yb, blkB := lines.AppendSplit(blkBufB[:0], []byte(text(xl)), []byte(text(yl)), lines.SkipEdges)
		for _, cfg := range []config.Config{
			{Mode: config.ModeMinimal},
			{Mode: config.ModeDefault},
			{Mode: config.ModeDefault, ForceAnchoringHeuristic: true},
		} {
			rx, ry := Diff(xl, yl, cfg)
			want := render(rx, ry, len(xl), len(yl))
			rx, ry = DiffLines(&x, &y, blkS, cfg)
			got := render(rx, ry, x.Len(), y.Len())
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("DiffLines(%q, %q) differs from Diff [-want,+got]:\n%s", xl, yl, diff)
			}
			rx, ry = DiffLines(&xb, &yb, blkB, cfg)
			got = render(rx, ry, xb.Len(), yb.Len())
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("DiffLines([]byte(%q), []byte(%q)) differs from Diff [-want,+got]:\n%s", xl, yl, diff)
			}
		}
		x.Release()
		y.Release()
		xb.Release()
		yb.Release()
	}
}

// text returns the lines in l, each followed by a newline character.
func text(l []string) string {
	var sb strings.Builder
	for _, s := range l {
		sb.WriteString(s)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func fill(n int, s string) []string {
	r := make([]string, n)
	for i := range r {
		r[i] = s
	}
	return r
}

func checkDiffMatchesDiffFunc[T comparable](t *testing.T, x, y []T) {
	t.Helper()
	eq := func(a, b T) bool { return a == b }
	for _, cfg := range []config.Config{
		{Mode: config.ModeMinimal},
		{Mode: config.ModeDefault},
		{Mode: config.ModeDefault, ForceAnchoringHeuristic: true},
	} {
		rx, ry := Diff(x, y, cfg)
		got := countEdits(t, x, y, rx, ry)
		hx, hy := DiffHash(x, y, maphash.ComparableHasher[T]{}, cfg)
		for i := range len(x) {
			if rx.Get(i) != hx.Get(i) {
				t.Fatalf("DiffHash(%v, %v, %+v) differs from Diff at x[%d]", x, y, cfg, i)
			}
		}
		for j := range len(y) {
			if ry.Get(j) != hy.Get(j) {
				t.Fatalf("DiffHash(%v, %v, %+v) differs from Diff at y[%d]", x, y, cfg, j)
			}
		}
		rx, ry = DiffFunc(x, y, eq, cfg)
		want := countEdits(t, x, y, rx, ry)
		if cfg.Mode == config.ModeMinimal && got != want {
			t.Fatalf("Diff(%v, %v) has %d edits, DiffFunc has %d", x, y, got, want)
		}
	}
}

func TestDiffMinimal(t *testing.T) {
	// In minimal mode, the number of edits is the number of elements that
	// aren't part of a longest common subsequence.
	rng := rand.New(rand.NewPCG(9, 10))
	eq := func(a, b int) bool { return a == b }
	cfg := config.Config{Mode: config.ModeMinimal}
	for range 5000 {
		alphabet := 2 + rng.IntN(4)
		gen := func() []int {
			x := make([]int, rng.IntN(40))
			for i := range x {
				x[i] = rng.IntN(alphabet)
			}
			return x
		}
		x, y := gen(), gen()
		want := len(x) + len(y) - 2*lcsLen(x, y)
		rx, ry := Diff(x, y, cfg)
		if got := countEdits(t, x, y, rx, ry); got != want {
			t.Fatalf("Diff(%v, %v) has %d edits, want %d", x, y, got, want)
		}
		rx, ry = DiffFunc(x, y, eq, cfg)
		if got := countEdits(t, x, y, rx, ry); got != want {
			t.Fatalf("DiffFunc(%v, %v) has %d edits, want %d", x, y, got, want)
		}
		rx, ry = DiffHash(x, y, maphash.ComparableHasher[int]{}, cfg)
		if got := countEdits(t, x, y, rx, ry); got != want {
			t.Fatalf("DiffHash(%v, %v) has %d edits, want %d", x, y, got, want)
		}
	}
}

// lcsLen returns the length of a longest common subsequence of x and y.
func lcsLen(x, y []int) int {
	next := make([]int, len(y)+1)
	cur := make([]int, len(y)+1)
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				cur[j] = next[j+1] + 1
			} else {
				cur[j] = max(next[j], cur[j+1])
			}
		}
		next, cur = cur, next
	}
	return next[0]
}

// countEdits returns the number of edits in rx and ry. It fails the test if rx
// and ry are not an edit script from x to y.
func countEdits[T comparable](t *testing.T, x, y []T, rx, ry rvecs.Vec) int {
	t.Helper()
	edits := 0
	for i, j := 0, 0; i < len(x) || j < len(y); {
		switch {
		case i < len(x) && rx.Get(i):
			edits++
			i++
		case j < len(y) && ry.Get(j):
			edits++
			j++
		case i == len(x) || j == len(y):
			t.Fatalf("edit script from %v to %v has unmatched elements", x, y)
		case x[i] != y[j]:
			t.Fatalf("edit script from %v to %v matches x[%d] = %v with y[%d] = %v", x, y, i, x[i], j, y[j])
		default:
			i++
			j++
		}
	}
	return edits
}

func render(rx, ry rvecs.Vec, n, m int) string {
	var sb strings.Builder
	for s, t := 0, 0; s < n || t < m; {
		if rx.Get(s) {
			sb.WriteRune('D')
			s++
		} else if ry.Get(t) {
			sb.WriteRune('I')
			t++
		} else {
			sb.WriteRune('M')
			s++
			t++
		}
	}
	return sb.String()
}

func TestParallelSplit(t *testing.T) {
	bs := []block.Block{
		{X0: 0, X1: 64, Y0: 0, Y1: 64},
		{X0: 64, X1: 65, Y0: 64, Y1: 65},
		{X0: 90, X1: 150, Y0: 90, Y1: 150},
	}
	if got := parallelSplit(bs, 100); got != 1 {
		t.Fatalf("parallelSplit = %d, want 1", got)
	}
	if got := parallelSplit(bs, 1000); got != 0 {
		t.Fatalf("parallelSplit(minElems=1000) = %d, want 0", got)
	}
}

type blockSolverFunc func(rx, ry rvecs.Vec, b block.Block)

func (f blockSolverFunc) solveBlock(rx, ry rvecs.Vec, b block.Block) { f(rx, ry, b) }

func TestSolveBlocks(t *testing.T) {
	// Include adjacent blocks that share a 64-bit word (10..40 and 50..70 both
	// touch word 0) to exercise scratch-bitvector merging under -race.
	bs := []block.Block{
		{X0: 10, X1: 40, Y0: 5, Y1: 35},
		{X0: 50, X1: 70, Y0: 45, Y1: 65},
		{X0: 130, X1: 160, Y0: 125, Y1: 155},
	}
	for _, minElems := range []int{1, 10_000} {
		rx, ry := rvecs.Make(200, 200)
		solveBlocks(rx, ry, bs, minElems, blockSolverFunc(func(rx, ry rvecs.Vec, b block.Block) {
			rx.SetRange(b.X0, b.X1)
			ry.SetRange(b.Y0, b.Y1)
		}))
		for i := range 200 {
			wantX, wantY := false, false
			for _, b := range bs {
				if i >= b.X0 && i < b.X1 {
					wantX = true
				}
				if i >= b.Y0 && i < b.Y1 {
					wantY = true
				}
			}
			if rx.Get(i) != wantX || ry.Get(i) != wantY {
				rvecs.Release(rx, ry)
				t.Fatalf("minElems=%d index %d: got (%v,%v), want (%v,%v)", minElems, i, rx.Get(i), ry.Get(i), wantX, wantY)
			}
		}
		rvecs.Release(rx, ry)
	}
}

func TestDiffDegenerateAnchor(t *testing.T) {
	// Prefix of 20 sub-threshold runs (<64) separated by one-sided mismatches
	// creates 520 prefix anchors stripped after preprocessing, followed by a
	// 900-element repetitive tail with a single isolated corner anchor.
	var x, y []int
	seq := 1000
	for k := range 20 {
		x = append(x, -100-k)
		y = append(y, -500-k)
		for range 26 {
			x = append(x, seq)
			y = append(y, seq)
			seq++
		}
	}
	tailStart := len(x)
	for i := range 900 {
		v := i % 8
		x = append(x, v)
		if i%31 == 0 {
			y = append(y, (v+1)%8)
		} else {
			y = append(y, v)
		}
	}
	// Place one isolated 1:1 anchor connecting the last element of x to an
	// interior position of y's tail.
	x[len(x)-1] = 99_999
	y[tailStart+180] = 99_999

	rxMin, ryMin := Diff(x, y, config.Config{Mode: config.ModeMinimal})
	minEdits := countEdits(t, x, y, rxMin, ryMin)
	rvecs.Release(rxMin, ryMin)

	rxDef, ryDef := Diff(x, y, config.Config{Mode: config.ModeDefault})
	defEdits := countEdits(t, x, y, rxDef, ryDef)
	rvecs.Release(rxDef, ryDef)

	if defEdits != minEdits {
		t.Fatalf("ModeDefault edits = %d, want %d (degenerate anchor split)", defEdits, minEdits)
	}

	// ForceAnchoringHeuristic must still honor the anchor even when coverage is tiny.
	rxForced, ryForced := Diff(x, y, config.Config{Mode: config.ModeDefault, ForceAnchoringHeuristic: true})
	forcedEdits := countEdits(t, x, y, rxForced, ryForced)
	rvecs.Release(rxForced, ryForced)
	if forcedEdits <= minEdits {
		t.Fatalf("ForceAnchoringHeuristic edits = %d, expected > %d when forced through corner anchor", forcedEdits, minEdits)
	}
}

func TestDiffSparseAnchors(t *testing.T) {
	// Construct a (2000, 1600) subsequence diff (P == 0, 400 edits) whose
	// unique anchors are sparse (nanchors*128 < totalDiag) and form a skewed
	// expanded match connecting x[:60] to y[len(y)-60:] (large enough to pass
	// matched*64 >= totalDiag if splitAtAnchors ran). ModeDefault must skip
	// splitAtAnchors and match ModeMinimal, while ForceAnchoringHeuristic
	// still honors the anchor split.
	var x, y []int
	for i := range 2000 {
		v := i % 64
		x = append(x, v)
		if i%5 != 0 {
			y = append(y, v)
		}
	}
	// Replace the middle of a 60-element common tail/head block with unique
	// skewed anchors connecting start of x to end of y.
	for k := range 60 {
		v := 500 + (k % 8)
		if k == 30 {
			v = 99_999
		}
		x[10+k] = v
		y[len(y)-70+k] = v
	}

	rxMin, ryMin := Diff(x, y, config.Config{Mode: config.ModeMinimal})
	minEdits := countEdits(t, x, y, rxMin, ryMin)
	rvecs.Release(rxMin, ryMin)

	rxDef, ryDef := Diff(x, y, config.Config{Mode: config.ModeDefault})
	defEdits := countEdits(t, x, y, rxDef, ryDef)
	rvecs.Release(rxDef, ryDef)
	if defEdits != minEdits {
		t.Fatalf("ModeDefault edits = %d, want %d (sparse anchor split should be skipped)", defEdits, minEdits)
	}

	rxForced, ryForced := Diff(x, y, config.Config{Mode: config.ModeDefault, ForceAnchoringHeuristic: true})
	forcedEdits := countEdits(t, x, y, rxForced, ryForced)
	rvecs.Release(rxForced, ryForced)
	if forcedEdits <= minEdits {
		t.Fatalf("ForceAnchoringHeuristic edits = %d, expected > %d when forced through skewed sparse anchor", forcedEdits, minEdits)
	}
}

func TestDiffTrimmedPrefixAnchors(t *testing.T) {
	// Prefix of 100 unique anchors interleaved with one-sided elements survives
	// raw trimBounds(x, y) and inflates p.nanchors, then gets stripped by
	// trimBounds(p.x0, p.y0), leaving a dense active block with only 1 skewed
	// anchor expanding to a 60-element match. ModeDefault must compute active
	// anchors inside b (n=1, 1*128 < totalDiag) and skip splitAtAnchors.
	var x, y []int
	for i := range 100 {
		x = append(x, -1000-i, 100+i)
		y = append(y, -2000-i, 100+i)
	}
	baseX := len(x)
	for i := range 1200 {
		v := i % 32
		x = append(x, v)
		if i%5 != 0 {
			y = append(y, v)
		}
	}
	// Replace a 60-element span at the start of the active region of x and end
	// of y with a skewed match containing one 1:1 anchor.
	for k := range 60 {
		v := 5000 + (k % 8)
		if k == 30 {
			v = 99_999
		}
		x[baseX+10+k] = v
		y[len(y)-70+k] = v
	}

	rxPre, ryPre := rvecs.Make(len(x), len(y))
	bRaw := trimBounds(x, y, block.Make(0, 0, len(x), len(y)))
	p := preprocess(rxPre, ryPre, bRaw, x, y)
	bTrim := trimBounds(p.x0, p.y0, block.Make(0, 0, len(p.x0), len(p.y0)))
	if p.nanchors != 101 {
		t.Fatalf("p.nanchors = %d, want 101", p.nanchors)
	}
	if got := activeAnchors(bTrim, &p); got != 1 {
		t.Fatalf("activeAnchors = %d, want 1", got)
	}
	p.release()
	rvecs.Release(rxPre, ryPre)

	rxMin, ryMin := Diff(x, y, config.Config{Mode: config.ModeMinimal})
	minEdits := countEdits(t, x, y, rxMin, ryMin)
	rvecs.Release(rxMin, ryMin)

	rxDef, ryDef := Diff(x, y, config.Config{Mode: config.ModeDefault})
	defEdits := countEdits(t, x, y, rxDef, ryDef)
	rvecs.Release(rxDef, ryDef)
	if defEdits != minEdits {
		t.Fatalf("ModeDefault edits = %d, want %d (trimmed prefix anchors must not defeat sparsity gate)", defEdits, minEdits)
	}

	rxForced, ryForced := Diff(x, y, config.Config{Mode: config.ModeDefault, ForceAnchoringHeuristic: true})
	forcedEdits := countEdits(t, x, y, rxForced, ryForced)
	rvecs.Release(rxForced, ryForced)
	if forcedEdits <= minEdits {
		t.Fatalf("ForceAnchoringHeuristic edits = %d, expected > %d when forced through skewed anchor", forcedEdits, minEdits)
	}
}

func TestActiveAnchors(t *testing.T) {
	// Verify both the subtract-trimmed branch (trimmed <= active) and the
	// scan-active branch (trimmed > active) return exact counts.
	for _, tc := range []struct {
		name           string
		preAnc, actAnc int
		actDup, sufAnc int
	}{
		{"untrimmed", 0, 5, 4, 0},
		{"trimmed_smaller", 3, 2, 10, 2},
		{"trimmed_larger", 20, 1, 3, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var x, y []int
			id := 100
			for range tc.preAnc {
				x = append(x, id)
				y = append(y, id)
				id++
			}
			for i := range tc.actDup {
				x = append(x, i%2)
				y = append(y, 1-(i%2))
			}
			for range tc.actAnc {
				x = append(x, id)
				y = append(y, id)
				id++
			}
			// Keep the active range trimmed at the boundary before suffix.
			x = append(x, 0, 1)
			y = append(y, 1, 0)
			for range tc.sufAnc {
				x = append(x, id)
				y = append(y, id)
				id++
			}

			rx, ry := rvecs.Make(len(x), len(y))
			p := preprocess(rx, ry, block.Make(0, 0, len(x), len(y)), x, y)
			b := trimBounds(p.x0, p.y0, block.Make(0, 0, len(p.x0), len(p.y0)))
			got := activeAnchors(b, &p)
			p.release()
			rvecs.Release(rx, ry)
			if got != tc.actAnc {
				t.Fatalf("activeAnchors = %d, want %d", got, tc.actAnc)
			}
		})
	}
}

func TestIsSubseq(t *testing.T) {
	cases := []struct {
		name string
		a, b []int
		want bool
	}{
		{"empty_b", []int{1, 2, 3}, nil, true},
		{"both_empty", nil, nil, true},
		{"a_shorter", []int{1, 2}, []int{1, 2, 3}, false},
		{"equal", []int{1, 2, 3}, []int{1, 2, 3}, true},
		{"subseq_scattered", []int{9, 1, 8, 2, 7, 3, 6}, []int{1, 2, 3}, true},
		{"early_skip_exhausted", []int{9, 8, 1, 2, 3}, []int{1, 2, 3, 4}, false},
		{"out_of_order", []int{1, 3, 2, 4}, []int{1, 2, 3, 4}, false},
		{"tail_mismatch", []int{1, 2, 9, 4, 5}, []int{1, 2, 3, 4}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSubseq(tc.a, tc.b); got != tc.want {
				t.Fatalf("isSubseq(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestSolverIntSmallDeltaWu(t *testing.T) {
	// Exercise solverInt.solveTrimmed across |N - M| in [4, 15] (both X > Y
	// and Y > X) for P == 0 and P > 0, verifying exact minimal edits in both
	// optimal and default modes.
	rng := rand.New(rand.NewPCG(13, 37))
	for _, delta := range []int{4, 7, 15} {
		for _, pEdits := range []int{0, 1, 3} {
			for _, swap := range []bool{false, true} {
				const m = 40
				n := m + delta
				x := make([]int, 0, n)
				y := make([]int, 0, m)
				x = append(x, 1001)
				y = append(y, 2001)
				for i := range m - pEdits - 2 {
					v := 10 + rng.IntN(16)
					x = append(x, v)
					y = append(y, v)
					if i%3 == 0 && len(x) < n-1 {
						x = append(x, 3000+len(x))
					}
				}
				for len(x) < n-1 {
					x = append(x, 3000+len(x))
				}
				for len(y) < m-1 {
					y = append(y, 4000+len(y))
				}
				x = append(x, 5001)
				y = append(y, 6001)
				if swap {
					x, y = y, x
				}
				want := lcsLen(x, y)
				wantEdits := len(x) + len(y) - 2*want
				for _, opt := range []bool{true, false} {
					s, b := initTestSolverInt(x, y, 7000)
					s.solveTrimmed(b, opt)
					got := countEdits(t, x, y, s.rx, s.ry)
					rvecs.Release(s.rx, s.ry)
					s.release()
					if got != wantEdits {
						t.Fatalf("delta=%d pEdits=%d swap=%v opt=%v: edits=%d, want %d",
							delta, pEdits, swap, opt, got, wantEdits)
					}
				}
			}
		}
	}
}

func TestDiffAnchorSubseqBypass(t *testing.T) {
	// Construct a subsequence diff (> anchoringHeuristicMinInputLen) whose
	// repeated symbols (present on both sides) create anchor-separated active
	// blocks while P == 0 globally, in both N > M and M > N orientations.
	var x, y []int
	for i := range 2000 {
		if i%5 == 0 {
			// Repeated symbol (not 1-sided) deleted from x.
			x = append(x, i%10)
			continue
		}
		v := 100 + i
		x = append(x, v)
		y = append(y, v)
	}
	wantEdits := len(x) - len(y)
	for _, swap := range []bool{false, true} {
		a, b := x, y
		if swap {
			a, b = b, a
		}
		for _, cfg := range []config.Config{
			{Mode: config.ModeMinimal},
			{Mode: config.ModeDefault},
			{Mode: config.ModeDefault, ForceAnchoringHeuristic: true},
		} {
			rx, ry := Diff(a, b, cfg)
			got := countEdits(t, a, b, rx, ry)
			rvecs.Release(rx, ry)
			if got != wantEdits {
				t.Fatalf("swap=%v cfg=%+v: edits=%d, want %d", swap, cfg, got, wantEdits)
			}
		}
	}
}

func TestAcceptAnchorSplit(t *testing.T) {
	cases := []struct {
		name    string
		b       block.Block
		active  []block.Block
		matched int
		want    bool
	}{
		{
			name:    "zero_matched",
			b:       block.Make(0, 0, 10000, 10000),
			active:  []block.Block{block.Make(0, 0, 10000, 10000)},
			matched: 0,
			want:    false,
		},
		{
			// Asymmetric block (10802x1500) with 4 matched elements inside the
			// corridor (skewPenalty == 0) cutting DP area by ~4.9x (large_02).
			name: "zero_skew_asymmetric_area_reduction",
			b:    block.Make(0, 0, 10802, 1500),
			active: []block.Block{
				block.Make(0, 0, 2182, 1486),
				block.Make(2186, 1490, 10802, 1500),
			},
			matched: 4,
			want:    true,
		},
		{
			// Sparse corner anchor connecting start of x to end of y: even with
			// 60 matched elements (> totalDiag/64), skewPenalty == 3040 >> 60.
			name: "skewed_corner_anchor_rejected",
			b:    block.Make(0, 0, 2000, 1600),
			active: []block.Block{
				block.Make(0, 0, 10, 1530),
				block.Make(70, 1590, 2000, 1600),
			},
			matched: 60,
			want:    false,
		},
		{
			// Zero-skew singleton near corner that barely reduces DP area.
			name: "zero_skew_negligible_area_reduction",
			b:    block.Make(0, 0, 10000, 10000),
			active: []block.Block{
				block.Make(0, 0, 10, 10),
				block.Make(11, 11, 10000, 10000),
			},
			matched: 1,
			want:    false,
		},
		{
			// Dense anchor chain with mild skew (skewPenalty <= matched).
			name: "dense_mild_skew_accepted",
			b:    block.Make(0, 0, 6000, 6000),
			active: []block.Block{
				block.Make(0, 0, 2900, 2950),
				block.Make(3100, 3150, 6000, 6000),
			},
			matched: 200,
			want:    true,
		},
		{
			// High-churn split with opposing deletion/insertion hunks:
			// matched = 3862, skewPenalty = 7080 <= 2*matched.
			name: "high_churn_opposing_hunks_accepted",
			b:    block.Make(0, 0, 8907, 8913),
			active: []block.Block{
				block.Make(0, 0, 4000, 457),
				block.Make(7862, 4319, 8907, 8913),
			},
			matched: 3862,
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := acceptAnchorSplit(tc.b, tc.active, tc.matched); got != tc.want {
				t.Fatalf("acceptAnchorSplit = %v, want %v", got, tc.want)
			}
		})
	}
}
