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

package block

import (
	"slices"
	"testing"
	"unsafe"
)

func TestBlock(t *testing.T) {
	b := Make(1, 2, 10, 20)
	if b != (Block{X0: 1, Y0: 2, X1: 10, Y1: 20}) {
		t.Fatalf("Make = %+v", b)
	}
	if got := b.Size(); got != 27 {
		t.Fatalf("Size = %d, want 27", got)
	}
	if b.Empty() || !Make(5, 6, 5, 6).Empty() || Make(5, 6, 6, 6).Empty() || Make(5, 6, 5, 7).Empty() {
		t.Fatalf("Empty returned unexpected result")
	}
	if got, want := b.Trim(2, 3), Make(3, 4, 7, 17); got != want {
		t.Fatalf("Trim = %+v, want %+v", got, want)
	}
	if got, want := b.Before(4, 8), Make(1, 2, 4, 8); got != want {
		t.Fatalf("Before = %+v, want %+v", got, want)
	}
	if got, want := b.After(4, 8), Make(4, 8, 10, 20); got != want {
		t.Fatalf("After = %+v, want %+v", got, want)
	}
	if got, want := b.Swap(), Make(2, 1, 20, 10); got != want {
		t.Fatalf("Swap = %+v, want %+v", got, want)
	}
}

func TestExpand(t *testing.T) {
	x := []int{9, 1, 2, 3, 4, 5, 8}
	y := []int{7, 0, 1, 2, 3, 4, 5, 6}
	b := Make(1, 1, 6, 7)
	want := Make(1, 2, 6, 7)
	if got := b.Expand(x, y, 3, 4, 1); got != want {
		t.Fatalf("Expand = %+v, want %+v", got, want)
	}
	if got := b.ExpandFunc(x, y, 2, 3, 2, func(a, b int) bool { return a == b }); got != want {
		t.Fatalf("ExpandFunc = %+v, want %+v", got, want)
	}
}

func TestChain(t *testing.T) {
	tests := []struct {
		name   string
		x, y   []int
		b      Block
		px, py []int
		want   []Block
	}{
		{
			name: "empty",
			x:    []int{1, 2, 3},
			y:    []int{1, 2, 3},
			b:    Make(0, 0, 3, 3),
			want: nil,
		},
		{
			name: "crossing_and_overlapping",
			// Anchors: (1,5) crosses (2,1),(5,2); (5,2) is absorbed into (2,1)'s expansion.
			x:    []int{9, 50, 1, 2, 3, 4, 9, 10, 11},
			y:    []int{8, 1, 2, 3, 4, 50, 7, 10, 11},
			b:    Make(0, 0, 9, 9),
			px:   []int{1, 2, 4, 7},
			py:   []int{5, 1, 3, 7},
			want: []Block{Make(2, 1, 6, 5), Make(7, 7, 9, 9)},
		},
		{
			name: "bounded_by_outer_block",
			x:    []int{1, 2, 3, 4, 5},
			y:    []int{1, 2, 3, 4, 5},
			b:    Make(1, 1, 4, 4),
			px:   []int{2},
			py:   []int{2},
			want: []Block{Make(1, 1, 4, 4)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slices.Collect(tt.b.Chain(tt.x, tt.y, tt.px, tt.py))
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Chain = %+v, want %+v", got, tt.want)
			}
		})
	}

	t.Run("early_break", func(t *testing.T) {
		x := []int{1, 0, 2, 0, 3}
		y := []int{1, 9, 2, 9, 3}
		var got []Block
		for m := range Make(0, 0, len(x), len(y)).Chain(x, y, []int{0, 2, 4}, []int{0, 2, 4}) {
			got = append(got, m)
			break
		}
		if want := []Block{Make(0, 0, 1, 1)}; !slices.Equal(got, want) {
			t.Fatalf("Chain early break = %+v, want %+v", got, want)
		}
	})
}

// Contiguous moved blocks exercise szymanskiLIS's consecutive-run fast path.
func TestSzymanskiLISMovedBlocks(t *testing.T) {
	var vals []int
	for _, start := range []int{200, 300, 0, 100, 400, 50} {
		for i := range 40 {
			vals = append(vals, start+i)
		}
	}
	got := slices.Collect(szymanskiLIS(vals))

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

func TestInvert(t *testing.T) {
	tests := []struct {
		name    string
		outer   Block
		matched []Block
		want    []Block
	}{
		{
			name:    "empty_matched_nonempty_outer",
			outer:   Make(10, 10, 60, 55),
			matched: nil,
			want:    []Block{Make(10, 10, 60, 55)},
		},
		{
			name:    "empty_matched_empty_outer",
			outer:   Make(10, 20, 10, 20),
			matched: nil,
			want:    nil,
		},
		{
			name:    "full_cover",
			outer:   Make(10, 10, 60, 60),
			matched: []Block{Make(10, 10, 60, 60)},
			want:    nil,
		},
		{
			name:  "insertion_and_trailing_deletion",
			outer: Make(10, 10, 60, 55),
			matched: []Block{
				Make(10, 10, 30, 30),
				Make(30, 35, 50, 55),
			},
			want: []Block{
				Make(30, 30, 30, 35),
				Make(50, 55, 60, 55),
			},
		},
		{
			name:  "leading_middle_trailing",
			outer: Make(0, 0, 100, 110),
			matched: []Block{
				Make(5, 10, 25, 30),
				Make(40, 45, 70, 75),
				Make(70, 75, 90, 95),
			},
			want: []Block{
				Make(0, 0, 5, 10),
				Make(25, 30, 40, 45),
				Make(90, 95, 100, 110),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, extraCap := range []int{0, 1} {
				buf := make([]Block, len(tt.matched), len(tt.matched)+extraCap)
				copy(buf, tt.matched)
				got := tt.outer.Invert(buf)
				if !slices.Equal(got, tt.want) {
					t.Fatalf("extraCap=%d: Invert = %+v, want %+v", extraCap, got, tt.want)
				}
				if extraCap > 0 && (cap(got) != cap(buf) || unsafe.SliceData(got) != unsafe.SliceData(buf)) {
					t.Fatalf("extraCap=%d: Invert did not preserve backing array base/cap (cap %d != %d)", extraCap, cap(got), cap(buf))
				}
			}
		})
	}
}
