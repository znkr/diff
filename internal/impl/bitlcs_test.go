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
	"math/rand/v2"
	"slices"
	"testing"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/rvecs"
)

func TestBitLCSBailout(t *testing.T) {
	t.Run("Myers", func(t *testing.T) {
		tests := []struct {
			name             string
			d                int
			b                block.Block
			fwdMidS, bwdMidS int
			want             bool
		}{
			{
				name:    "below_min_side",
				d:       64,
				b:       block.Make(0, 0, bitLCSMinSide-1, 1000),
				fwdMidS: 0, bwdMidS: bitLCSMinSide - 1,
				want: false,
			},
			{
				name:    "d32_small_high_churn_bails",
				d:       32,
				b:       block.Make(0, 0, 100, 100),
				fwdMidS: 20, bwdMidS: 80, // cov = 40 < 50 (N/2), estD = 80 >= 64
				want: true,
			},
			{
				name:    "d32_small_high_coverage_no_bail",
				d:       32,
				b:       block.Make(0, 0, 100, 100),
				fwdMidS: 30, bwdMidS: 70, // cov = 60 >= 50 (N/2)
				want: false,
			},
			{
				name:    "d32_large_low_d_no_bail",
				d:       32,
				b:       block.Make(0, 0, 100_000, 100_000),
				fwdMidS: 32, bwdMidS: 99_968, // cov = 64; must not bail at d=32 on large N
				want: false,
			},
			{
				name:    "d64_high_coverage_no_bail",
				d:       64,
				b:       block.Make(0, 0, 2000, 2000),
				fwdMidS: 300, bwdMidS: 1700, // cov = 600 >= N/4 (500)
				want: false,
			},
			{
				name:    "d64_low_coverage_bails",
				d:       64,
				b:       block.Make(0, 0, 2000, 2000),
				fwdMidS: 100, bwdMidS: 1900, // cov = 200 < 500, estD = 640
				want: true,
			},
			{
				name:    "d64_small_projected_d_no_bail",
				d:       64,
				b:       block.Make(0, 0, 200, 200),
				fwdMidS: 20, bwdMidS: 180, // cov = 40 < 50, estD = 320 >= 256 -> bails
				want: true,
			},
			{
				name:    "d64_estD_below_proj_min",
				d:       64,
				b:       block.Make(0, 0, 100, 100),
				fwdMidS: 10, bwdMidS: 90, // cov = 20 < 25, estD = min(200, 320) = 200 < 256
				want: false,
			},
			{
				name:    "below_min_cost_safety_net",
				d:       bitLCSMinCost - 1,
				b:       block.Make(0, 0, 1000, 1000),
				fwdMidS: 500, bwdMidS: 500,
				want: false,
			},
			{
				name:    "safety_net_bails",
				d:       bitLCSMinCost,
				b:       block.Make(0, 0, 4000, 4000),
				fwdMidS: 2000, bwdMidS: 2000, // 128^2 = 16384 >= 16M/2048 = 7812
				want: true,
			},
			{
				name:    "safety_net_below_threshold",
				d:       bitLCSMinCost,
				b:       block.Make(0, 0, 10000, 10000),
				fwdMidS: 5000, bwdMidS: 5000, // 128^2 = 16384 < 100M/2048 = 48828
				want: false,
			},
		}
		for _, tc := range tests {
			if got := shouldBailMyers(tc.d, tc.b, tc.fwdMidS, tc.bwdMidS); got != tc.want {
				t.Errorf("%s: shouldBailMyers = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("Wu", func(t *testing.T) {
		tests := []struct {
			name               string
			q, delta           int
			b                  block.Block
			fwdBandT, bwdBandT int
			want               bool
		}{
			{
				name:  "below_min_side",
				q:     8,
				delta: 1000,
				b:     block.Make(0, 0, 1000+bitLCSMinSide-1, bitLCSMinSide-1),
				want:  false,
			},
			{
				name:     "q2_narrow_delta_no_bail",
				q:        2,
				delta:    4095,
				b:        block.Make(0, 0, 5095, 1000),
				fwdBandT: 10, bwdBandT: 990,
				want: false,
			},
			{
				name:     "q2_wide_delta_bails",
				q:        2,
				delta:    4096,
				b:        block.Make(0, 0, 5096, 1000),
				fwdBandT: 10, bwdBandT: 990, // cov = 20 < 250, estQ = 100
				want: true,
			},
			{
				name:     "q4_narrow_delta_no_bail",
				q:        4,
				delta:    511,
				b:        block.Make(0, 0, 695, 184),
				fwdBandT: 10, bwdBandT: 174,
				want: false,
			},
			{
				name:     "q4_wide_delta_bails",
				q:        4,
				delta:    750,
				b:        block.Make(0, 0, 934, 184),
				fwdBandT: 10, bwdBandT: 174, // cov = 20 < 46, estQ = 36, estWork = 28296 >= 8192
				want: true,
			},
			{
				name:     "q8_high_coverage_no_bail",
				q:        8,
				delta:    200,
				b:        block.Make(0, 0, 1200, 1000),
				fwdBandT: 150, bwdBandT: 850, // cov = 300 >= 250
				want: false,
			},
			{
				name:     "q8_low_coverage_no_bail",
				q:        8,
				delta:    200,
				b:        block.Make(0, 0, 1200, 1000),
				fwdBandT: 50, bwdBandT: 950, // cov = 100 < 250, deferred past q == 8
				want: false,
			},
			{
				name:     "q16_moderate_delta_no_bail",
				q:        16,
				delta:    200,
				b:        block.Make(0, 0, 1200, 1000),
				fwdBandT: 500, bwdBandT: 500, // 16*216 = 3456 < 8192
				want: false,
			},
			{
				name:     "q16_wide_delta_safety_net_bails",
				q:        16,
				delta:    750,
				b:        block.Make(0, 0, 934, 184),
				fwdBandT: 50, bwdBandT: 134, // cov = 100 >= 46, 16*766 = 12256 >= 8192
				want: true,
			},
			{
				name:     "safety_net_non_multiple_of_16",
				q:        bitLCSMinP + 1,
				delta:    200,
				b:        block.Make(0, 0, 1200, 1000),
				fwdBandT: 500, bwdBandT: 500,
				want: false,
			},
			{
				name:     "q2_large_M_low_P_no_bail",
				q:        2,
				delta:    60_000,
				b:        block.Make(0, 0, 100_000, 40_000),
				fwdBandT: 0, bwdBandT: 40_000, // cov = 0, but spent work << Bit-LCS cost
				want: false,
			},
			{
				name:     "safety_net_bails",
				q:        bitLCSMinP,
				delta:    200,
				b:        block.Make(0, 0, 1200, 1000),
				fwdBandT: 500, bwdBandT: 500, // 32*232 = 7424 >= 1.2M/4096 = 292
				want: true,
			},
		}
		for _, tc := range tests {
			if got := shouldBailWu(tc.q, tc.delta, tc.b, tc.fwdBandT, tc.bwdBandT); got != tc.want {
				t.Errorf("%s: shouldBailWu = %v, want %v", tc.name, got, tc.want)
			}
		}
	})
}

func TestBitLCSChildNoPingPong(t *testing.T) {
	// For near-square children (|N - M| < 4), any (N, M, p) that would trigger
	// shouldBailMyers's unconditional safety net must stay in Bit-LCS via
	// shouldKeepBitLCSChild rather than bouncing to Myers and losing pBound.
	for _, tc := range []struct{ N, M, p int }{
		{10_000, 10_000, 222}, // p^2 = 49,284 >= 1e8/2048 = 48,828 (previously ping-ponged)
		{10_000, 10_000, 260},
		{10_000, 10_003, 260},
		{4_000, 4_000, 128},
		{20_000, 20_000, 450},
	} {
		b := block.Make(0, 0, tc.N, tc.M)
		if !shouldBailMyers(tc.p, b, tc.N/2, tc.N/2) {
			t.Fatalf("(%d,%d,p=%d): expected shouldBailMyers=true", tc.N, tc.M, tc.p)
		}
		if !shouldKeepBitLCSChild(tc.N, tc.M, tc.p) {
			t.Errorf("(%d,%d,p=%d): shouldKeepBitLCSChild=false would ping-pong with shouldBailMyers", tc.N, tc.M, tc.p)
		}
	}
	// Small p below Myers bailout should still return to Myers.
	if shouldKeepBitLCSChild(10_000, 10_000, 50) {
		t.Error("expected low-p near-square child to return to Myers")
	}
}

func TestBitLCSSplitStripSparseCompaction(t *testing.T) {
	// Exercise the compacted splitStrip path (numIDs >> active) and verify
	// exactness against dense bitLCS.split plus full idMap zeroing.
	const n = 2000
	const k = 120
	rng := rand.New(rand.NewPCG(77, 88))
	xDense := make([]int, n)
	yDense := make([]int, n)
	for i := range n {
		xDense[i] = rng.IntN(k)
		yDense[i] = rng.IntN(k)
	}
	// Inject a few common singletons and one-sided symbols.
	xDense[10], yDense[20] = k, k
	xDense[30] = k + 1 // x-only
	yDense[40] = k + 2 // y-only

	const sparseNumIDs = 20_000
	stride := sparseNumIDs / (k + 4)
	xSparse := make([]int, n)
	ySparse := make([]int, n)
	for i := range n {
		xSparse[i] = xDense[i] * stride
		ySparse[i] = yDense[i] * stride
	}

	var ref, got bitLCS
	defer ref.release()
	defer got.release()

	_, refF, refB := ref.split(k+4, xDense, yDense, n, false)
	refLCS := refF + refB

	// Force the compacted splitStrip path directly via split by ensuring
	// K*Wpe > bitLCSMaxWords on a larger input, and also test splitStrip
	// directly with skipLast=true on the exact same compacted encoding.
	W := (n + 63) >> 6
	for _, allowPar := range []bool{false, true} {
		// Build a slice that triggers need > bitLCSMaxWords via split().
		_, sf, sb := got.split(sparseNumIDs, xSparse, ySparse, n, allowPar)
		if sf+sb != refLCS {
			t.Fatalf("allowPar=%v: sparse split LCS = %d, want %d", allowPar, sf+sb, refLCS)
		}
		for i, v := range got.idMap {
			if v != 0 {
				t.Fatalf("idMap[%d] = %d after split, want 0", i, v)
			}
		}
		_, cf, cb := got.splitStrip(k+4, xDense, yDense, W, W, W, allowPar)
		if cf+cb != refLCS {
			t.Fatalf("allowPar=%v: splitStrip LCS = %d, want %d", allowPar, cf+cb, refLCS)
		}
	}

	// Trigger the real split() -> compacted splitStrip() branch end-to-end.
	const bigN = 30_000
	const bigK = 6_000
	const bigSparse = 100_000
	xb, yb := makeBenchBitLCSInputs(99, bigN, bigK)
	xbs := make([]int, bigN)
	ybs := make([]int, bigN)
	sStride := bigSparse / (bigK + 2)
	for i := range bigN {
		xbs[i] = xb[i] * sStride
		ybs[i] = yb[i] * sStride
	}
	// Add a common singleton and one-sided symbols.
	xbs[5], ybs[15] = bigK*sStride, bigK*sStride
	xbs[7] = (bigK + 1) * sStride

	var blSparse, blDirect bitLCS
	defer blSparse.release()
	defer blDirect.release()
	_, f1, b1 := blSparse.split(bigSparse, xbs, ybs, bigN, true)
	bigW := (bigN + 63) >> 6
	_, f2, b2 := blDirect.splitStrip(bigSparse, xbs, ybs, bigW, bigW, bigW, true)
	if f1+b1 != f2+b2 {
		t.Fatalf("compacted splitStrip LCS = %d, want %d", f1+b1, f2+b2)
	}
	for i, v := range blSparse.idMap {
		if v != 0 {
			t.Fatalf("blSparse.idMap[%d] = %d after compacted splitStrip, want 0", i, v)
		}
	}
}

// Carry skips multiple all-ones words and sets the lowest 0-bit in word 3.
func TestBitLCSPropagateCarry(t *testing.T) {
	s := []uint64{^uint64(0), ^uint64(0), ^uint64(0), 0x0f, 0}
	bitLCSPropagateCarry(s, 1, 4)
	want := []uint64{^uint64(0), ^uint64(0), ^uint64(0), 0x1f, 0}
	if !slices.Equal(s, want) {
		t.Fatalf("bitLCSPropagateCarry = %#x, want %#x", s, want)
	}

	// Carry stops at wCap without writing to s[wCap].
	s2 := []uint64{^uint64(0), ^uint64(0), 0}
	bitLCSPropagateCarry(s2, 0, 2)
	want2 := []uint64{^uint64(0), ^uint64(0), 0}
	if !slices.Equal(s2, want2) {
		t.Fatalf("bitLCSPropagateCarry clipped = %#x, want %#x", s2, want2)
	}
}

func TestBitLCSExact(t *testing.T) {
	rng := rand.New(rand.NewPCG(12345, 67890))

	type tc struct {
		x, y []int
	}
	var cases []tc

	// Exact word-boundary sizes (1..20, 63, 64, 65, 127, 128, 129, 255, 256, 257).
	sizes := []int{1, 2, 3, 7, 15, 16, 63, 64, 65, 127, 128, 129, 191, 192, 193, 255, 256, 257}
	alphas := []int{2, 3, 5, 20, 200}

	// Edge cases: disjoint, identical, reversed, subsequence, single repeated symbol.
	cases = append(cases,
		tc{slices.Repeat([]int{0}, 130), slices.Repeat([]int{1}, 130)},
		tc{slices.Repeat([]int{0}, 130), slices.Repeat([]int{0}, 130)},
		tc{[]int{0, 1, 2, 3, 4}, []int{4, 3, 2, 1, 0}},
	)
	{
		a := make([]int, 150)
		b := make([]int, 0, 300)
		for i := range a {
			a[i] = i % 11
			b = append(b, 12+(i%5), a[i])
		}
		cases = append(cases, tc{a, b}, tc{b, a})
	}
	// W == 1 (len 64) with unique singletons at bit 0 and bit 63.
	{
		a := make([]int, 64)
		for i := 1; i < 63; i++ {
			a[i] = 2 + (i % 5)
		}
		a[0], a[63] = 100, 101
		b := append([]int{101, 2, 3, 100}, a[1:63]...)
		b = append(b, 101, 2, 3, 100)
		cases = append(cases, tc{a, b}, tc{b, a})
	}
	// Early all-zero exit (wZero == W) in forward and backward bitLCSRun:
	// x (len 192, W=3, all repeated so anchor shortcut does not trigger)
	// appears completely inside y[:yMid] (with leading/trailing mismatches so
	// trimBounds does not strip it) and mirrored in y[yMid:].
	{
		a := make([]int, 192)
		for i := range a {
			a[i] = i % 7
		}
		yFwd := slices.Concat([]int{98}, a, slices.Repeat([]int{99}, 260))
		yBwd := slices.Concat(slices.Repeat([]int{99}, 260), a, []int{98})
		cases = append(cases, tc{a, yFwd}, tc{a, yBwd})
	}
	// Multi-word zero jump: word 1 clears before word 0, so clearing word 0
	// advances wZero across multiple consecutive zero words at once.
	{
		a := slices.Concat(
			slices.Repeat([]int{0}, 64),
			slices.Repeat([]int{1}, 64),
			slices.Repeat([]int{2}, 64),
		)
		y := slices.Concat(
			slices.Repeat([]int{1}, 64),
			slices.Repeat([]int{2}, 64),
			slices.Repeat([]int{0}, 64),
			slices.Repeat([]int{1}, 64),
			slices.Repeat([]int{2}, 64),
			slices.Repeat([]int{3}, 64),
		)
		cases = append(cases, tc{a, y}, tc{y, a})
	}
	// Pure-singleton (K == 0, singles > 0) inputs at W = 1, 2, 5.
	for _, n := range []int{64, 128, 300} {
		a := make([]int, n)
		for i := range a {
			a[i] = i
		}
		b := slices.Clone(a)
		// Reverse chunks of 17 elements so every symbol is a common singleton
		// with many inversions and no repeated symbols in x.
		for lo := 0; lo < len(b); lo += 17 {
			slices.Reverse(b[lo:min(lo+17, len(b))])
		}
		cases = append(cases, tc{a, b})
	}

	// Exhaustive word-boundary combinations across both N <= M and N > M.
	for i, n := range sizes {
		m := sizes[(i*5+3)%len(sizes)]
		alpha := alphas[i%len(alphas)]
		x := make([]int, n)
		for k := range x {
			x[k] = rng.IntN(alpha)
		}
		y := make([]int, m)
		for k := range y {
			y[k] = rng.IntN(alpha)
		}
		cases = append(cases, tc{x, y}, tc{y, x})
	}

	// 250 randomized pairs including large multi-word cases (up to 320x320).
	for i := range 250 {
		n := 1 + rng.IntN(320)
		m := 1 + rng.IntN(320)
		alpha := alphas[i%len(alphas)]
		x := make([]int, n)
		for k := range x {
			x[k] = rng.IntN(alpha)
		}
		y := make([]int, m)
		for k := range y {
			y[k] = rng.IntN(alpha)
		}
		cases = append(cases, tc{x, y})
	}

	for idx, c := range cases {
		want := dpEditDistance(c.x, c.y)
		maxID := 0
		for _, v := range c.x {
			maxID = max(maxID, v)
		}
		for _, v := range c.y {
			maxID = max(maxID, v)
		}

		s, b := initTestSolverInt(c.x, c.y, maxID+1)
		s.solveBitLCS(b, min(b.X1-b.X0, b.Y1-b.Y0), true, true)
		for k, v := range s.bitLCS.idMap {
			if v != 0 {
				t.Fatalf("case %d: idMap[%d] = %d after solveBitLCS, want 0", idx, k, v)
			}
		}
		got := applyAndCount(t, c.x, c.y, s.rx, s.ry)
		rvecs.Release(&s.rx, &s.ry)
		s.release()
		if got != want {
			t.Fatalf("case %d (len %d vs %d): solveBitLCS edits = %d, want %d", idx, len(c.x), len(c.y), got, want)
		}
	}
}

func TestBitLCSAnchorBound(t *testing.T) {
	t.Run("SubsequenceShortcut", func(t *testing.T) {
		// W >= 8 (len 520) and singles >= 8 with x a subsequence of y:
		// bitLCSAnchorBound proves LCS == len(x) and split returns (0, 0, len(x)).
		const n = 520
		x := make([]int, n)
		for i := range x {
			x[i] = i
		}
		y := make([]int, 0, n+100)
		for i, v := range x {
			if i%5 == 0 {
				y = append(y, n+i)
			}
			y = append(y, v)
		}
		numIDs := n + n + 1

		var bl bitLCS
		xSplit, fwd, bwd := bl.split(numIDs, x, y, len(x), true)
		for k, v := range bl.idMap {
			if v != 0 {
				t.Fatalf("idMap[%d] = %d after subsequence shortcut, want 0", k, v)
			}
		}
		bl.release()
		if xSplit != 0 || fwd != 0 || bwd != len(x) {
			t.Fatalf("split = (%d, %d, %d), want (0, 0, %d)", xSplit, fwd, bwd, len(x))
		}

		s, blk := initTestSolverInt(x, y, numIDs)
		s.solveBitLCS(blk, len(x), true, true)
		edits := applyAndCount(t, x, y, s.rx, s.ry)
		rvecs.Release(&s.rx, &s.ry)
		s.release()
		if want := len(y) - len(x); edits != want {
			t.Fatalf("solveBitLCS edits = %d, want %d", edits, want)
		}
	})

	t.Run("CapNHitInY", func(t *testing.T) {
		// x has 8 unique singletons plus repeated symbols (len 520, W=9).
		// Each singleton appears 12 times in y (96 > capN=64), hitting the
		// len(px) == capN cap inside bitLCSAnchorBound.
		const n = 520
		const numSingle = 8
		x := make([]int, n)
		for i := range x {
			x[i] = numSingle + (i % 16)
		}
		for i := range numSingle {
			x[i*60+5] = i
		}
		rng := rand.New(rand.NewPCG(11, 22))
		y := make([]int, 0, n+200)
		for i := range n + 100 {
			if i%6 == 0 {
				y = append(y, (i/6)%numSingle)
			} else {
				y = append(y, numSingle+rng.IntN(16))
			}
		}
		const numIDs = numSingle + 16

		var b1, b2 bitLCS
		s1, f1, bw1 := b1.split(numIDs, x, y, len(x), false)
		for k, v := range b1.idMap {
			if v != 0 {
				t.Fatalf("idMap[%d] = %d after split, want 0", k, v)
			}
		}
		W := (len(x) + 63) >> 6
		s2, f2, bw2 := b2.splitStrip(numIDs, x, y, W, W, W, false)
		b1.release()
		b2.release()
		if s1 != s2 || f1 != f2 || bw1 != bw2 {
			t.Fatalf("split = (%d,%d,%d) != splitStrip = (%d,%d,%d)", s1, f1, bw1, s2, f2, bw2)
		}
	})

	t.Run("PartialAnchorTightening", func(t *testing.T) {
		// W >= 8 (len 600) with ~100 common singletons and moderate churn.
		rng := rand.New(rand.NewPCG(33, 44))
		const n = 600
		x := make([]int, n)
		y := make([]int, n)
		nextUnique := 100
		for i := range n {
			if i%6 == 0 {
				x[i] = nextUnique
				y[i] = nextUnique
				nextUnique++
			} else {
				x[i] = rng.IntN(40)
				if rng.IntN(3) == 0 {
					y[i] = rng.IntN(40)
				} else {
					y[i] = x[i]
				}
			}
		}
		// Swap a middle chunk to break full subsequence and force partial LCS.
		slices.Reverse(y[200:350])

		var b1, b2 bitLCS
		s1, f1, bw1 := b1.split(nextUnique, x, y, len(x), false)
		W := (len(x) + 63) >> 6
		s2, f2, bw2 := b2.splitStrip(nextUnique, x, y, W, W, W, false)
		b1.release()
		b2.release()
		if s1 != s2 || f1 != f2 || bw1 != bw2 {
			t.Fatalf("split = (%d,%d,%d) != splitStrip = (%d,%d,%d)", s1, f1, bw1, s2, f2, bw2)
		}
	})
}

// Sizes large enough to exercise both parallel bitLCS.split (parWork >= 65536)
// and dispatchBitLCSParallel (w1, w2 >= 250_000).
func TestBitLCSParallelParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(555, 666))

	makeRandom := func(n, m, alpha int) (x, y []int) {
		x = make([]int, n)
		y = make([]int, m)
		for i := range x {
			x[i] = rng.IntN(alpha)
		}
		for i := range y {
			y[i] = rng.IntN(alpha)
		}
		return x, y
	}

	makeShuffledSingletons := func(n int) (x, y []int) {
		x = make([]int, n)
		for i := range x {
			x[i] = i
		}
		y = slices.Clone(x)
		// Reverse 60-element chunks so both halves have high edit distance and
		// non-trivial LCS without collapsing to a single trivial child.
		for lo := 0; lo < len(y); lo += 60 {
			slices.Reverse(y[lo:min(lo+60, len(y))])
		}
		return x, y
	}

	xLow, yLow := makeRandom(2100, 2100, 8)
	xMix, yMix := makeRandom(1200, 1200, 256)
	xSing, ySing := makeShuffledSingletons(1200)
	xAsym, yAsym := makeRandom(1100, 1500, 32)

	cases := []struct {
		name   string
		x, y   []int
		numIDs int
	}{
		{"low_alpha", xLow, yLow, 8},
		{"mixed", xMix, yMix, 256},
		{"singletons", xSing, ySing, 1200},
		{"asym_n_lt_m", xAsym, yAsym, 32},
		{"asym_n_gt_m", yAsym, xAsym, 32},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Verify bitLCS.split parallel == sequential == splitStrip.
			sx, sy := tc.x, tc.y
			if len(sx) > len(sy) {
				sx, sy = sy, sx
			}
			var bSeq, bPar, bStrip bitLCS
			sSeq, fSeq, bwSeq := bSeq.split(tc.numIDs, sx, sy, len(sx), false)
			sPar, fPar, bwPar := bPar.split(tc.numIDs, sx, sy, len(sx), true)
			W := (len(sx) + 63) >> 6
			sStr, fStr, bwStr := bStrip.splitStrip(tc.numIDs, sx, sy, W, W, W, true)
			bSeq.release()
			bPar.release()
			bStrip.release()
			if sSeq != sPar || fSeq != fPar || bwSeq != bwPar {
				t.Fatalf("split par=(%d,%d,%d) != seq=(%d,%d,%d)", sPar, fPar, bwPar, sSeq, fSeq, bwSeq)
			}
			if sSeq != sStr || fSeq != fStr || bwSeq != bwStr {
				t.Fatalf("split strip=(%d,%d,%d) != seq=(%d,%d,%d)", sStr, fStr, bwStr, sSeq, fSeq, bwSeq)
			}

			// Verify solveBitLCS parallel == sequential.
			s1, blk1 := initTestSolverInt(tc.x, tc.y, tc.numIDs)
			s1.solveBitLCS(blk1, min(blk1.X1-blk1.X0, blk1.Y1-blk1.Y0), true, false)
			eSeq := applyAndCount(t, tc.x, tc.y, s1.rx, s1.ry)
			for k, v := range s1.bitLCS.idMap {
				if v != 0 {
					t.Fatalf("seq idMap[%d] = %d, want 0", k, v)
				}
			}
			rvecs.Release(&s1.rx, &s1.ry)
			s1.release()

			s2, blk2 := initTestSolverInt(tc.x, tc.y, tc.numIDs)
			s2.solveBitLCS(blk2, min(blk2.X1-blk2.X0, blk2.Y1-blk2.Y0), true, true)
			ePar := applyAndCount(t, tc.x, tc.y, s2.rx, s2.ry)
			for k, v := range s2.bitLCS.idMap {
				if v != 0 {
					t.Fatalf("par idMap[%d] = %d, want 0", k, v)
				}
			}
			rvecs.Release(&s2.rx, &s2.ry)
			s2.release()

			if ePar != eSeq {
				t.Fatalf("solveBitLCS par edits = %d != seq edits = %d", ePar, eSeq)
			}
		})
	}
}

func TestBitLCSStripExact(t *testing.T) {
	rng := rand.New(rand.NewPCG(98765, 43210))

	sizes := []int{1, 2, 7, 63, 64, 65, 127, 128, 129, 255, 256, 257, 400, 520}
	alphas := []int{2, 5, 30, 300}

	for i, n := range sizes {
		mLen := max(n, sizes[(i*3+5)%len(sizes)])
		alpha := alphas[i%len(alphas)]
		a := make([]int, n)
		for k := range a {
			a[k] = rng.IntN(alpha)
		}
		b := make([]int, mLen)
		for k := range b {
			b[k] = rng.IntN(alpha)
		}

		wantEdits := dpEditDistance(a, b)
		wantLCS := (len(a) + len(b) - wantEdits) / 2
		exactP := len(a) - wantLCS

		for _, allowPar := range []bool{false, true} {
			for _, pBound := range []int{len(a), exactP, min(len(a), exactP+7)} {
				var buf1, buf2 bitLCS

				s1, f1, b1 := buf1.split(alpha, a, b, pBound, allowPar)

				W := (len(a) + 63) >> 6
				bMid := len(b) / 2
				bRem := len(b) - bMid
				Wf := min(W, ((max(0, bMid-1)+pBound)>>6)+1)
				Wb := min(W, ((max(0, bRem-1)+pBound)>>6)+1)
				s2, f2, b2 := buf2.splitStrip(alpha, a, b, W, Wf, Wb, allowPar)
				buf1.release()
				buf2.release()

				if f2+b2 != wantLCS {
					t.Fatalf("case %d (n=%d m=%d par=%v pBound=%d): strip LCS = %d+%d=%d, want %d", i, n, mLen, allowPar, pBound, f2, b2, f2+b2, wantLCS)
				}
				if s1 != s2 || f1 != f2 || b1 != b2 {
					t.Fatalf("case %d (n=%d m=%d par=%v pBound=%d): strip=(%d,%d,%d) != dense=(%d,%d,%d)", i, n, mLen, allowPar, pBound, s2, f2, b2, s1, f1, b1)
				}
			}
		}
	}

	{
		const kSym = 17000
		a := make([]int, 0, 2*kSym)
		b := make([]int, 0, 2*kSym)
		for i := range kSym {
			a = append(a, i, i)
		}
		for i := kSym - 1; i >= 0; i-- {
			b = append(b, i, i)
		}
		s, blk := initTestSolverInt(a, b, kSym)
		s.solveBitLCS(blk, min(blk.X1-blk.X0, blk.Y1-blk.Y0), true, true)
		edits := applyAndCount(t, a, b, s.rx, s.ry)
		rvecs.Release(&s.rx, &s.ry)
		s.release()
		if want := 4*kSym - 4; edits != want {
			t.Fatalf("high-cardinality strip fallback edits = %d, want %d", edits, want)
		}
	}
}

// Construct a Default-mode subproblem whose first Myers/Wu split produces a
// left child that bails into solveBitLCS -> dispatchBitLCSChild (low-edit
// Myers leaf) followed by a large right sibling that reuses s.myers.
func TestMyersBitLCSSiblingWorkspace(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 13))
	const alpha = 64
	var x, y []int
	// Left region (~1,500 elems): dense random edits -> bails to Bit-LCS, whose
	// Hirschberg leaf hands back to Myers.
	for i := range 1500 {
		v := rng.IntN(alpha)
		x = append(x, v)
		if i%3 == 0 {
			y = append(y, rng.IntN(alpha))
		} else {
			y = append(y, v)
		}
	}
	// Good diagonal of 30 matching elements so Default-mode Myers/Wu splits here.
	for range 30 {
		v := rng.IntN(alpha)
		x = append(x, v)
		y = append(y, v)
	}
	// Right region (~8,000 asymmetric elems): exercises splitWu on s.myers after
	// the left child returned from solveBitLCS.
	for range 8000 {
		v := rng.IntN(alpha)
		r := rng.IntN(15)
		if r == 0 {
			x = append(x, v)
		} else if r == 1 {
			x = append(x, v)
			y = append(y, v, rng.IntN(alpha))
		} else {
			x = append(x, v)
			y = append(y, v)
		}
	}

	s, blk := initTestSolverInt(x, y, alpha)
	s.solve(blk, false)
	_ = applyAndCount(t, x, y, s.rx, s.ry)
	rvecs.Release(&s.rx, &s.ry)
	s.release()
}

func makeBenchBitLCSInputs(seed uint64, n, alpha int) (x, y []int) {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	x = make([]int, n)
	y = make([]int, n)
	for i := range n {
		x[i] = rng.IntN(alpha)
		y[i] = rng.IntN(alpha)
	}
	return x, y
}

func makeBenchBitLCSSingletons(n, chunk int) (x, y []int) {
	x = make([]int, n)
	for i := range n {
		x[i] = i
	}
	y = slices.Clone(x)
	for lo := 0; lo < len(y); lo += chunk {
		slices.Reverse(y[lo:min(lo+chunk, len(y))])
	}
	return x, y
}

func makeBenchBitLCSBanded(seed uint64, n, alpha int) (x, y []int) {
	rng := rand.New(rand.NewPCG(seed, seed^0xbf58476d1ce4e5b9))
	x = make([]int, n)
	y = make([]int, n)
	for i := range n {
		v := rng.IntN(alpha)
		x[i] = v
		if rng.IntN(8) == 0 {
			y[i] = rng.IntN(alpha)
		} else {
			y[i] = v
		}
	}
	return x, y
}

func BenchmarkBitLCSSplit(b *testing.B) {
	const n = 4096
	xLow, yLow := makeBenchBitLCSInputs(1, n, 16)
	xMix, yMix := makeBenchBitLCSInputs(2, n, 1024)
	xSing, ySing := makeBenchBitLCSSingletons(n, 64)
	xBand, yBand := makeBenchBitLCSBanded(3, n, 256)

	// High-cardinality input with repeated symbols that triggers splitStrip.
	const kStrip = 17000
	xStrip := make([]int, 0, 2*kStrip)
	yStrip := make([]int, 0, 2*kStrip)
	for i := range kStrip {
		xStrip = append(xStrip, i, i)
	}
	for i := kStrip - 1; i >= 0; i-- {
		yStrip = append(yStrip, i, i)
	}

	cases := []struct {
		name     string
		x, y     []int
		numIDs   int
		pBound   int
		allowPar bool
	}{
		{"dense/low-alpha/seq", xLow, yLow, 16, n, false},
		{"dense/low-alpha/par", xLow, yLow, 16, n, true},
		{"dense/mixed/seq", xMix, yMix, 1024, n, false},
		{"dense/mixed/par", xMix, yMix, 1024, n, true},
		{"dense/singletons/seq", xSing, ySing, n, n, false},
		{"dense/singletons/par", xSing, ySing, n, n, true},
		{"dense/banded/par", xBand, yBand, 256, n / 4, true},
		{"strip/par", xStrip, yStrip, kStrip, len(xStrip), true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var bl bitLCS
				bl.split(tc.numIDs, tc.x, tc.y, tc.pBound, tc.allowPar)
				bl.release()
			}
		})
	}
}

func BenchmarkBitLCSSolve(b *testing.B) {
	const n = 4096
	xLow, yLow := makeBenchBitLCSInputs(11, n, 16)
	xMix, yMix := makeBenchBitLCSInputs(12, n, 1024)
	xSing, ySing := makeBenchBitLCSSingletons(n, 64)

	cases := []struct {
		name   string
		x, y   []int
		numIDs int
	}{
		{"low-alpha", xLow, yLow, 16},
		{"mixed", xMix, yMix, 1024},
		{"singletons", xSing, ySing, n},
	}

	for _, tc := range cases {
		xidx := make([]int, len(tc.x))
		for i := range xidx {
			xidx[i] = i
		}
		yidx := make([]int, len(tc.y))
		for i := range yidx {
			yidx[i] = i
		}
		blk := block.Make(0, 0, len(tc.x), len(tc.y))

		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rx, ry := rvecs.Make(len(tc.x), len(tc.y))
				var s solverInt
				s.init(tc.x, tc.y, xidx, yidx, rx, ry, tc.numIDs, blk.Size())
				s.solveBitLCS(blk, len(tc.x), true, true)
				s.release()
				rvecs.Release(&rx, &ry)
			}
		})
	}
}

func BenchmarkBitLCSChildPingPong(b *testing.B) {
	// Near-square 10k x 10k child with p = 260 edits in the
	// [sqrt(N*M/2048), sqrt(N*M/1024)) band where Myers unconditionally bails
	// back into Bit-LCS.
	const n = 10_000
	const p = 260
	rng := rand.New(rand.NewPCG(701, 702))
	x := make([]int, n)
	y := make([]int, n)
	for i := range n {
		v := rng.IntN(16)
		x[i], y[i] = v, v
	}
	// Introduce p non-matching replacements spaced across the block (using
	// disjoint values 16..31 on x and 32..47 on y) so exact LCS == n - p.
	for k := range p {
		pos := k * (n / p)
		x[pos] = 16 + (k & 15)
		y[pos] = 32 + (k & 15)
	}
	xidx := make([]int, n)
	yidx := make([]int, n)
	for i := range n {
		xidx[i], yidx[i] = i, i
	}
	blk := block.Make(0, 0, n, n)

	b.ReportAllocs()
	for b.Loop() {
		rx, ry := rvecs.Make(n, n)
		var s solverInt
		s.init(x, y, xidx, yidx, rx, ry, 48, blk.Size())
		s.dispatchBitLCSChild(blk, n-p, true, false)
		s.release()
		rvecs.Release(&rx, &ry)
	}
}

func BenchmarkWuBailoutCliff(b *testing.B) {
	b.Run("large-M-low-P-edge-edits", func(b *testing.B) {
		const N, M = 100_000, 40_000
		rng := rand.New(rand.NewPCG(801, 802))
		y := make([]int, M)
		for i := range y {
			y[i] = rng.IntN(16)
		}
		x := make([]int, 0, N)
		// 3 edits at the start, 3 at the end, and extra x elements in the middle.
		x = append(x, 16, 17, 18)
		x = append(x, y[3:M-3]...)
		for len(x) < N-3 {
			x = append(x, rng.IntN(16))
		}
		x = append(x, 19, 20, 21)
		y[0], y[1], y[2] = 22, 23, 24
		y[M-3], y[M-2], y[M-1] = 25, 26, 27

		xidx := make([]int, len(x))
		for i := range xidx {
			xidx[i] = i
		}
		yidx := make([]int, len(y))
		for i := range yidx {
			yidx[i] = i
		}
		blk := block.Make(0, 0, len(x), len(y))

		b.ReportAllocs()
		for b.Loop() {
			rx, ry := rvecs.Make(len(x), len(y))
			var s solverInt
			s.init(x, y, xidx, yidx, rx, ry, 32, blk.Size())
			s.solveTrimmed(blk, false)
			s.release()
			rvecs.Release(&rx, &ry)
		}
	})

	b.Run("asymmetric-high-P", func(b *testing.B) {
		const N, M = 20_000, 5_000
		rng := rand.New(rand.NewPCG(803, 804))
		x := make([]int, N)
		y := make([]int, M)
		for i := range x {
			x[i] = rng.IntN(64)
		}
		for i := range y {
			y[i] = rng.IntN(64)
		}
		xidx := make([]int, N)
		for i := range xidx {
			xidx[i] = i
		}
		yidx := make([]int, M)
		for i := range yidx {
			yidx[i] = i
		}
		blk := trimBounds(x, y, block.Make(0, 0, N, M))

		b.ReportAllocs()
		for b.Loop() {
			rx, ry := rvecs.Make(N, M)
			var s solverInt
			s.init(x, y, xidx, yidx, rx, ry, 64, blk.Size())
			s.solveTrimmed(blk, true)
			s.release()
			rvecs.Release(&rx, &ry)
		}
	})
}

func BenchmarkBitLCSSplitStrip(b *testing.B) {
	// 30,000 elements with K = 6,000 multi-occurrence symbols ->
	// K * ceil(30000/64) ≈ 2.8M > bitLCSMaxWords (2M), forcing splitStrip.
	const n = 30_000
	const k = 6_000
	xDense, yDense := makeBenchBitLCSInputs(901, n, k)
	// Same symbols shifted/scattered across a sparse numIDs space of 500,000.
	const sparseNumIDs = 500_000
	stride := sparseNumIDs / k
	xSparse := make([]int, n)
	ySparse := make([]int, n)
	for i := range n {
		xSparse[i] = xDense[i] * stride
		ySparse[i] = yDense[i] * stride
	}

	cases := []struct {
		name   string
		x, y   []int
		numIDs int
	}{
		{"dense-numIDs", xDense, yDense, k},
		{"sparse-numIDs", xSparse, ySparse, sparseNumIDs},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var bl bitLCS
				bl.split(tc.numIDs, tc.x, tc.y, n, true)
				bl.release()
			}
		})
	}
}
