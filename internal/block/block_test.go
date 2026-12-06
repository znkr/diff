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
	if got := Expand(x, y, b, 3, 4, 1); got != want {
		t.Fatalf("Expand = %+v, want %+v", got, want)
	}
	if got := ExpandFunc(x, y, b, 2, 3, 2, func(a, b int) bool { return a == b }); got != want {
		t.Fatalf("ExpandFunc = %+v, want %+v", got, want)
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
				got := Invert(tt.outer, buf)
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
