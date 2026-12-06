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

package blockmatch

import (
	"slices"
	"strconv"
	"testing"

	"znkr.io/diff/internal/block"
)

func TestInvertBlocks(t *testing.T) {
	tests := []struct {
		name    string
		outer   block.Block
		matched []block.Block
		want    []block.Block
	}{
		{
			name:    "empty_matched_nonempty_outer",
			outer:   block.Make(10, 10, 60, 55),
			matched: nil,
			want:    []block.Block{block.Make(10, 10, 60, 55)},
		},
		{
			name:    "empty_matched_empty_outer",
			outer:   block.Make(10, 20, 10, 20),
			matched: nil,
			want:    nil,
		},
		{
			name:    "full_cover",
			outer:   block.Make(10, 10, 60, 60),
			matched: []block.Block{block.Make(10, 10, 60, 60)},
			want:    nil,
		},
		{
			name:  "insertion_and_trailing_deletion",
			outer: block.Make(10, 10, 60, 55),
			matched: []block.Block{
				block.Make(10, 10, 30, 30),
				block.Make(30, 35, 50, 55), // 0x5 insertion before second block
			},
			want: []block.Block{
				block.Make(30, 30, 30, 35),
				block.Make(50, 55, 60, 55),
			},
		},
		{
			name:  "leading_middle_trailing",
			outer: block.Make(0, 0, 100, 110),
			matched: []block.Block{
				block.Make(5, 10, 25, 30),
				block.Make(40, 45, 70, 75),
				block.Make(70, 75, 90, 95), // directly touches previous block
			},
			want: []block.Block{
				block.Make(0, 0, 5, 10),
				block.Make(25, 30, 40, 45),
				block.Make(90, 95, 100, 110),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Test both exact-capacity (forces append growth) and +1 capacity (in-place).
			for _, extraCap := range []int{0, 1} {
				buf := make([]block.Block, len(tt.matched), len(tt.matched)+extraCap)
				copy(buf, tt.matched)
				got := invertBlocks(tt.outer, buf)
				if !slices.Equal(got, tt.want) {
					t.Fatalf("extraCap=%d: invertBlocks = %+v, want %+v", extraCap, got, tt.want)
				}
			}
		})
	}
}

func verifyActiveValid[T comparable](t *testing.T, x, y []T, outer block.Block, active []block.Block) {
	t.Helper()
	if len(active) == 0 {
		t.Fatalf("expected non-empty active blocks")
	}
	cx, cy := outer.X0, outer.Y0
	skipped := 0
	for i, a := range active {
		if a.X0 < cx || a.Y0 < cy || a.X0 > a.X1 || a.Y0 > a.Y1 || a.X1 > outer.X1 || a.Y1 > outer.Y1 {
			t.Fatalf("active[%d]=%+v out of order/bounds (cx=%d, cy=%d, outer=%+v)", i, a, cx, cy, outer)
		}
		if a.Empty() {
			t.Fatalf("active[%d]=%+v is empty", i, a)
		}
		// Skipped gap [cx..a.X0) vs [cy..a.Y0) must have equal lengths and equal elements.
		gx, gy := a.X0-cx, a.Y0-cy
		if gx != gy {
			t.Fatalf("skipped gap before active[%d] has mismatched lengths (%d vs %d)", i, gx, gy)
		}
		for k := range gx {
			if x[cx+k] != y[cy+k] {
				t.Fatalf("skipped gap mismatch at (%d, %d): %v != %v", cx+k, cy+k, x[cx+k], y[cy+k])
			}
		}
		skipped += gx
		cx, cy = a.X1, a.Y1
	}
	gx, gy := outer.X1-cx, outer.Y1-cy
	if gx != gy {
		t.Fatalf("trailing skipped gap has mismatched lengths (%d vs %d)", gx, gy)
	}
	for k := range gx {
		if x[cx+k] != y[cy+k] {
			t.Fatalf("trailing skipped gap mismatch at (%d, %d): %v != %v", cx+k, cy+k, x[cx+k], y[cy+k])
		}
	}
	skipped += gx
	if skipped < DefaultOptions.MinSkip {
		t.Fatalf("skipped %d < DefaultOptions.MinSkip %d", skipped, DefaultOptions.MinSkip)
	}
}

func TestActiveEarlyHitsAndSubthresholdTail(t *testing.T) {
	// Early matched blocks (>= MinBlock) followed by a large asymmetric deletion
	// (shifting endShift past medWin) and sub-threshold (< MinBlock) runs.
	var xi, yi []int
	seq := 0
	for k := range 216 {
		if k == 72 || k == 144 {
			xi = append(xi, -1000-k)
			yi = append(yi, -2000-k)
		} else {
			xi = append(xi, seq)
			yi = append(yi, seq)
			seq++
		}
	}
	for k := range 1800 {
		v := 10000 + (k % 128)
		xi = append(xi, v)
		if k%5 != 0 {
			yi = append(yi, v)
		}
	}
	for k := range 30 {
		xi = append(xi, -3000-k)
		yi = append(yi, -4000-k)
		for j := range 59 {
			v := 20000 + k*64 + j
			xi = append(xi, v)
			yi = append(yi, v)
		}
	}
	xs := make([]string, len(xi))
	ys := make([]string, len(yi))
	for i, v := range xi {
		if v < 0 {
			xs[i] = "x_uniq_" + string(rune('A'+(-v)%26)) + string(rune('a'+i%26))
		} else {
			xs[i] = "line_" + string([]byte{
				byte('0' + (v/10000)%10),
				byte('0' + (v/1000)%10),
				byte('0' + (v/100)%10),
				byte('0' + (v/10)%10),
				byte('0' + v%10),
			})
		}
	}
	for i, v := range yi {
		if v < 0 {
			ys[i] = "y_uniq_" + string(rune('A'+(-v)%26)) + string(rune('a'+i%26))
		} else {
			ys[i] = "line_" + string([]byte{
				byte('0' + (v/10000)%10),
				byte('0' + (v/1000)%10),
				byte('0' + (v/100)%10),
				byte('0' + (v/10)%10),
				byte('0' + v%10),
			})
		}
	}

	b := block.Make(0, 0, len(xi), len(yi))
	var buf [33]block.Block
	if active, ok := AppendActive(buf[:0], xi, yi, b, DefaultOptions); !ok {
		t.Fatalf("AppendActive[int] returned false, want true")
	} else {
		verifyActiveValid(t, xi, yi, b, active)
	}
	if active, ok := AppendActive(buf[:0], xs, ys, b, DefaultOptions); !ok {
		t.Fatalf("AppendActive[string] returned false, want true")
	} else {
		verifyActiveValid(t, xs, ys, b, active)
	}
	eq := func(a, b string) bool { return a == b }
	if active, ok := AppendActiveFunc(buf[:0], xs, ys, b, eq, DefaultOptions); !ok {
		t.Fatalf("AppendActiveFunc[string] returned false, want true")
	} else {
		verifyActiveValid(t, xs, ys, b, active)
	}
	// Verify AppendActive preserves existing elements in dst.
	sentinel := block.Make(1, 2, 3, 4)
	buf[0] = sentinel
	if active, ok := AppendActive(buf[:1], xi, yi, b, DefaultOptions); !ok {
		t.Fatalf("AppendActive[int] with prefix returned false, want true")
	} else {
		if len(active) < 1 || active[0] != sentinel {
			t.Fatalf("AppendActive did not preserve dst prefix: got %v", active)
		}
		verifyActiveValid(t, xi, yi, b, active[1:])
	}
}

func TestActiveTiersAndOutOfBoundsShift(t *testing.T) {
	// Exercise tiny, med (shift +120 and -120), wide (shift +500), and end
	// (large shift +2500) tiers, plus out-of-bounds endShift windows.
	makeSeq := func(start, n int) []string {
		out := make([]string, n)
		for i := range n {
			v := start + i
			out[i] = "item_" + string([]byte{
				byte('0' + (v/10000)%10),
				byte('0' + (v/1000)%10),
				byte('0' + (v/100)%10),
				byte('0' + (v/10)%10),
				byte('0' + v%10),
			})
		}
		return out
	}

	var xs, ys []string
	// Tiny-shifted prefix block (120 matched after 5 edits)
	xs = append(xs, makeSeq(0, 5)...)
	ys = append(ys, makeSeq(9000, 12)...)
	xs = append(xs, makeSeq(100, 120)...)
	ys = append(ys, makeSeq(100, 120)...)
	// Med-shifted block (+120 inserted in y)
	xs = append(xs, makeSeq(500, 10)...)
	ys = append(ys, makeSeq(8000, 120)...)
	xs = append(xs, makeSeq(600, 150)...)
	ys = append(ys, makeSeq(600, 150)...)
	// Wide-shifted block (+500 inserted in y)
	xs = append(xs, makeSeq(1000, 10)...)
	ys = append(ys, makeSeq(7000, 500)...)
	xs = append(xs, makeSeq(1100, 150)...)
	ys = append(ys, makeSeq(1100, 150)...)
	// Large end-shifted block (+2500 inserted in y)
	xs = append(xs, makeSeq(2000, 200)...)
	ys = append(ys, makeSeq(3000, 2500)...)
	xs = append(xs, makeSeq(4000, 200)...)
	ys = append(ys, makeSeq(4000, 200)...)

	b := block.Make(0, 0, len(xs), len(ys))
	var buf [33]block.Block
	active, ok := AppendActive(buf[:0], xs, ys, b, DefaultOptions)
	if !ok {
		t.Fatalf("AppendActive returned false, want true")
	}
	verifyActiveValid(t, xs, ys, b, active)

	// Empty-string probes
	xe := make([]string, 600)
	ye := make([]string, 600)
	copy(xe[200:350], makeSeq(5000, 150))
	copy(ye[210:360], makeSeq(5000, 150))
	be := block.Make(0, 0, len(xe), len(ye))
	if active, ok := AppendActive(buf[:0], xe, ye, be, DefaultOptions); !ok {
		t.Fatalf("AppendActive with empty-string gaps returned false, want true")
	} else {
		verifyActiveValid(t, xe, ye, be, active)
	}
}

func TestClampWideDist(t *testing.T) {
	const medWin = 256
	cases := []struct {
		name         string
		y0, maxY, cy int
		dist, rem    int
		wantSpan     int
	}{
		{"unclamped", 0, 2000, 1000, 600, 1000, 688},
		{"both-wings-sym", 0, 2000, 1000, 1024, 400, 400},
		{"both-wings-sym-odd-rem", 0, 2000, 1000, 1024, 401, 400},
		{"left-clipped", 0, 2000, 350, 1024, 400, 400},
		{"right-clipped", 0, 800, 500, 1024, 200, 200},
		{"left-only-cy-past-maxY", 0, 800, 900, 1024, 200, 200},
		{"left-only-clipped-at-y0", 0, 800, 700, 1024, 100, 100},
		{"right-only-cy-before-y0", 500, 2000, 100, 1024, 300, 300},
		{"right-only-cy-near-y0", 128, 1778, 228, 1024, 413, 413},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotDist, gotSpan := clampWideDist(tc.y0, tc.maxY, tc.cy, medWin, tc.dist, tc.rem)
			if gotDist > tc.dist {
				t.Fatalf("gotDist=%d > dist=%d", gotDist, tc.dist)
			}
			if gotSpan > tc.rem {
				t.Fatalf("gotSpan=%d > rem=%d", gotSpan, tc.rem)
			}
			rSpan := max(0, min(tc.maxY, tc.cy+gotDist)-max(tc.y0, tc.cy+medWin+1)+1)
			lSpan := max(0, min(tc.maxY, tc.cy-medWin-1)-max(tc.y0, tc.cy-gotDist)+1)
			if rSpan+lSpan != gotSpan {
				t.Fatalf("actual ring span %d+%d=%d != gotSpan=%d (gotDist=%d)",
					lSpan, rSpan, lSpan+rSpan, gotSpan, gotDist)
			}
			if gotSpan != tc.wantSpan {
				t.Fatalf("gotSpan=%d, want %d", gotSpan, tc.wantSpan)
			}
		})
	}
}

func TestActiveFuncMissScanBounded(t *testing.T) {
	// Asymmetric miss input (every 5th element omitted in y, so endShift > medWin
	// and no >= MinBlock identical runs exist). Verify miss-path scan stays
	// bounded rather than overshooting wide and end budgets.
	const n = 2069
	x := make([]int, n)
	y := make([]int, 0, n*4/5)
	for i := range n {
		v := (i * 73) % 128
		x[i] = v
		if i%5 != 0 {
			y = append(y, v)
		}
	}
	eqCalls := 0
	eq := func(a, b int) bool {
		eqCalls++
		return a == b
	}
	b := block.Make(0, 0, len(x), len(y))
	var buf [33]block.Block
	if _, ok := AppendActiveFunc(buf[:0], x, y, b, eq, DefaultOptions); ok {
		t.Fatalf("AppendActiveFunc unexpectedly matched on miss input")
	}
	// Total miss budget across med (<= minNM/3), end (<= minNM/4), wide
	// (<= minNM/4), plus tiny/pickProbe stays well under 1.5*min(N,M).
	if limit := (len(y) * 3) / 2; eqCalls > limit {
		t.Fatalf("ActiveFunc miss scan made %d eq calls, want <= %d", eqCalls, limit)
	}
}

func TestActiveEndShiftTailReach(t *testing.T) {
	// Long unmatched prefix with |endShift| > medWin (both negative and positive)
	// followed by matching tail blocks >= MinBlock. Tier 3 must skip
	// out-of-bounds ey probes and spread endBudget across probes so the tail
	// blocks are still discovered.
	for _, swap := range []bool{false, true} {
		var xi, yi []int
		for i := range 1380 {
			v := (i * 29) % 128
			xi = append(xi, v)
			if i%4 != 0 {
				yi = append(yi, v)
			}
		}
		for k := range 4 {
			xi = append(xi, 5000+k)
			yi = append(yi, 6000+k)
			for j := range 200 {
				v := 10000 + k*256 + j
				xi = append(xi, v)
				yi = append(yi, v)
			}
		}
		if swap {
			xi, yi = yi, xi
		}

		xs := make([]string, len(xi))
		ys := make([]string, len(yi))
		for i, v := range xi {
			xs[i] = "line_" + strconv.Itoa(v)
		}
		for i, v := range yi {
			ys[i] = "line_" + strconv.Itoa(v)
		}

		b := block.Make(0, 0, len(xi), len(yi))
		var buf [33]block.Block
		if active, ok := AppendActive(buf[:0], xi, yi, b, DefaultOptions); !ok {
			t.Fatalf("swap=%v AppendActive[int] returned false, want true", swap)
		} else {
			verifyActiveValid(t, xi, yi, b, active)
		}
		if active, ok := AppendActive(buf[:0], xs, ys, b, DefaultOptions); !ok {
			t.Fatalf("swap=%v AppendActive[string] returned false, want true", swap)
		} else {
			verifyActiveValid(t, xs, ys, b, active)
		}
		eq := func(a, b string) bool { return a == b }
		if active, ok := AppendActiveFunc(buf[:0], xs, ys, b, eq, DefaultOptions); !ok {
			t.Fatalf("swap=%v AppendActiveFunc[string] returned false, want true", swap)
		} else {
			verifyActiveValid(t, xs, ys, b, active)
		}
	}
}
