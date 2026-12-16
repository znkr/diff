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
	"testing"

	"znkr.io/diff/internal/block"
)

func TestSplitAtAnchors(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for iter := range 4000 {
		// IDs below 8 are anchors if they occur once in x and once in y.
		gen := func() []int {
			x := make([]int, rng.IntN(40))
			for i := range x {
				x[i] = rng.IntN(12)
			}
			return x
		}
		x, y := gen(), gen()
		// counts follows the encoding of preprocess: occurrences in x count
		// 1 up to 2, occurrences in y count 4 up to 8.
		counts := make([]byte, 12)
		for _, e := range x {
			counts[e] = min(counts[e]+1, 2)
		}
		for _, e := range y {
			if counts[e] > 0 && counts[e] < 8 {
				counts[e] += 4
			}
		}
		nanchors := 0
		for _, c := range counts {
			if c == 1+4 {
				nanchors++
			}
		}

		// Callers strip the common prefix and suffix of x and y. splitAtAnchors
		// also works for other ranges, in which an anchor's match can be
		// outside the range of the other input.
		b := trimBounds(x, y, block.Make(0, 0, len(x), len(y)))
		if iter%2 == 1 {
			b.X0 = rng.IntN(len(x) + 1)
			b.X1 = b.X0 + rng.IntN(len(x)-b.X0+1)
			b.Y0 = rng.IntN(len(y) + 1)
			b.Y1 = b.Y0 + rng.IntN(len(y)-b.Y0+1)
		}
		smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
		active, _ := splitAtAnchors(x, y, b, nanchors, counts)

		// Verify every active block is non-empty and ordered, every complement
		// span is an exact match, and all LIS anchors are matched.
		px, py := smin, tmin
		matchedAnchors := 0
		checkMatch := func(mx, my, n int) {
			for k := range n {
				if x[mx+k] != y[my+k] {
					t.Fatalf("splitAtAnchors(%v, %v) matched unequal elements at (%d,%d)", x, y, mx+k, my+k)
				}
				if counts[x[mx+k]] == 1+4 {
					matchedAnchors++
				}
			}
		}
		for _, a := range active {
			if a.X0 < px || a.Y0 < py || a.X1 < a.X0 || a.Y1 < a.Y0 || a.X1 > smax || a.Y1 > tmax || (a.X0 == a.X1 && a.Y0 == a.Y1) {
				t.Fatalf("splitAtAnchors(%v, %v) invalid active block %+v in [%d,%d)x[%d,%d)", x, y, a, smin, smax, tmin, tmax)
			}
			if a.X0-px != a.Y0-py {
				t.Fatalf("splitAtAnchors(%v, %v) unequal matched span before %+v: dx=%d dy=%d", x, y, a, a.X0-px, a.Y0-py)
			}
			checkMatch(px, py, a.X0-px)
			px, py = a.X1, a.Y1
		}
		if smax-px != tmax-py {
			t.Fatalf("splitAtAnchors(%v, %v) unequal trailing matched span: dx=%d dy=%d", x, y, smax-px, tmax-py)
		}
		checkMatch(px, py, smax-px)
		blockPool.Put(active)

		if want := longestAnchorSequence(x[:smax], y[:tmax], smin, tmin, counts); matchedAnchors != want {
			t.Fatalf("splitAtAnchors(%v, %v) matched %d anchors, want %d", x, y, matchedAnchors, want)
		}
	}
}

// longestAnchorSequence returns the length of the longest sequence of anchors
// in x[smin:] and y[tmin:] that is increasing in x and y.
func longestAnchorSequence(x, y []int, smin, tmin int, counts []byte) int {
	type pos struct{ s, t int }
	var ps []pos
	for s := smin; s < len(x); s++ {
		if counts[x[s]] != 1+4 {
			continue
		}
		for t := tmin; t < len(y); t++ {
			if y[t] == x[s] {
				ps = append(ps, pos{s, t})
			}
		}
	}
	best := 0
	l := make([]int, len(ps))
	for i := range ps {
		l[i] = 1
		for j := range i {
			if ps[j].s < ps[i].s && ps[j].t < ps[i].t {
				l[i] = max(l[i], l[j]+1)
			}
		}
		best = max(best, l[i])
	}
	return best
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
