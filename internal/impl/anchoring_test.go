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
		active, _ := splitAtAnchors(b, nanchors, counts, x, y)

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

func TestSzymanskiLISMovedBlocks(t *testing.T) {
	// Contiguous moved blocks exercise szymanskiLIS's consecutive-run fast path.
	var vals []int
	for _, start := range []int{200, 300, 0, 100, 400, 50} {
		for i := range 40 {
			vals = append(vals, start+i)
		}
	}
	tScratch := make([]int, len(vals))
	lScratch := make([]int, len(vals))
	got := szymanskiLIS(vals, tScratch, lScratch)

	// Verify strictly increasing and optimal length via O(n^2) DP.
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] || vals[got[i]] <= vals[got[i-1]] {
			t.Fatalf("non-increasing LIS at %d: idx=(%d,%d) val=(%d,%d)", i, got[i-1], got[i], vals[got[i-1]], vals[got[i]])
		}
	}
	dp := make([]int, len(vals))
	wantLen := 0
	for i := range vals {
		dp[i] = 1
		for j := range i {
			if vals[j] < vals[i] && dp[j]+1 > dp[i] {
				dp[i] = dp[j] + 1
			}
		}
		if dp[i] > wantLen {
			wantLen = dp[i]
		}
	}
	if len(got) != wantLen {
		t.Fatalf("szymanskiLIS len = %d, want %d", len(got), wantLen)
	}
}
