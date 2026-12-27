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

package diff_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"znkr.io/diff"
)

func TestApplyHunks(t *testing.T) {
	tests := []struct {
		name string
		x, y []int
		opts []diff.Option
	}{
		{
			name: "both_empty",
			x:    nil,
			y:    nil,
		},
		{
			name: "equal",
			x:    []int{1, 2, 3},
			y:    []int{1, 2, 3},
		},
		{
			name: "insert_all",
			x:    nil,
			y:    []int{1, 2, 3},
		},
		{
			name: "delete_all",
			x:    []int{1, 2, 3},
			y:    nil,
		},
		{
			name: "single_replace",
			x:    []int{1},
			y:    []int{2},
		},
		{
			name: "multiple_hunks",
			x:    []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
			y:    []int{99, 2, 3, 4, 5, 6, 7, 8, 88, 10, 11},
		},
		{
			name: "zero_context",
			x:    []int{1, 2, 3, 4, 5, 6},
			y:    []int{1, 20, 3, 4, 50, 6},
			opts: []diff.Option{diff.Context(0)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hunks := diff.Hunks(tc.x, tc.y, tc.opts...)
			got, err := diff.ApplyHunks(tc.x, hunks, nil)
			if err != nil {
				t.Fatalf("ApplyHunks failed: %v", err)
			}
			if !slices.Equal(got, tc.y) {
				t.Fatalf("ApplyHunks = %v, want %v", got, tc.y)
			}
		})
	}
}

func TestApplyHunksFunc(t *testing.T) {
	type item struct {
		id   int
		tags []string // non-comparable
	}
	eq := func(a, b item) bool { return a.id == b.id }

	x := []item{{id: 1, tags: []string{"a"}}, {id: 2}, {id: 3}}
	y := []item{{id: 1, tags: []string{"b"}}, {id: 4}, {id: 3}}
	hunks := diff.HunksFunc(x, y, eq)

	got, err := diff.ApplyHunksFunc(x, hunks, eq)
	if err != nil {
		t.Fatalf("ApplyHunksFunc failed: %v", err)
	}
	if !slices.EqualFunc(got, y, eq) {
		t.Fatalf("ApplyHunksFunc = %v, want %v", got, y)
	}
	// Match elements keep the element from x.
	if !slices.Equal(got[0].tags, []string{"a"}) {
		t.Fatalf("matched element tags = %v, want [a]", got[0].tags)
	}
}

func TestApplyHunksRoundtrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	genInts := func() []int {
		x := make([]int, rng.IntN(100))
		for i := range x {
			x[i] = rng.IntN(10)
		}
		return x
	}
	optSets := [][]diff.Option{
		nil,
		{diff.Minimal()},
		{diff.Fast()},
		{diff.Context(0)},
		{diff.Context(1)},
		{diff.Context(5)},
	}
	for range 500 {
		x, y := genInts(), genInts()
		for _, opts := range optSets {
			hunks := diff.Hunks(x, y, opts...)
			got, err := diff.ApplyHunks(x, hunks)
			if err != nil {
				t.Fatalf("ApplyHunks failed: %v", err)
			}
			if !slices.Equal(got, y) {
				t.Fatalf("ApplyHunks(%v, Hunks) = %v, want %v", x, got, y)
			}
		}
	}

	words := []string{"a", "A", "b", "B", "c", "C", "d"}
	genWords := func() []string {
		x := make([]string, rng.IntN(60))
		for i := range x {
			x[i] = words[rng.IntN(len(words))]
		}
		return x
	}
	eq := strings.EqualFold
	funcOptSets := [][]diff.Option{
		nil,
		{diff.Minimal()},
		{diff.Context(0)},
		{diff.Context(5)},
	}
	for range 500 {
		x, y := genWords(), genWords()
		for _, opts := range funcOptSets {
			hunks := diff.HunksFunc(x, y, eq, opts...)
			got, err := diff.ApplyHunksFunc(x, hunks, eq)
			if err != nil {
				t.Fatalf("ApplyHunksFunc failed: %v", err)
			}
			if !slices.EqualFunc(got, y, eq) {
				t.Fatalf("ApplyHunksFunc(%q, HunksFunc) = %q, want %q", x, got, y)
			}
		}
	}
}

func TestApplyHunksNoAlias(t *testing.T) {
	x := []int{1, 2, 3}
	got, err := diff.ApplyHunks(x, nil)
	if err != nil {
		t.Fatalf("ApplyHunks failed: %v", err)
	}
	got[0] = 99
	if x[0] != 1 {
		t.Fatalf("mutating result modified x: x = %v", x)
	}
}

func TestApplyHunksErrors(t *testing.T) {
	x := []int{1, 2, 3, 4}

	tests := []struct {
		name  string
		hunks []diff.Hunk[int]
	}{
		{
			name:  "negative_pos",
			hunks: []diff.Hunk[int]{{PosX: -1, EndX: 1}},
		},
		{
			name:  "inverted_range",
			hunks: []diff.Hunk[int]{{PosX: 2, EndX: 1}},
		},
		{
			name:  "end_out_of_bounds",
			hunks: []diff.Hunk[int]{{PosX: 2, EndX: 5}},
		},
		{
			name: "overlapping_hunks",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 2, Edits: []diff.Edit[int]{{Op: diff.Match, X: 1}, {Op: diff.Match, X: 2}}},
				{PosX: 1, EndX: 3, Edits: []diff.Edit[int]{{Op: diff.Match, X: 2}, {Op: diff.Match, X: 3}}},
			},
		},
		{
			name: "match_mismatch",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 1, Edits: []diff.Edit[int]{{Op: diff.Match, X: 99}}},
			},
		},
		{
			name: "delete_mismatch",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 1, Edits: []diff.Edit[int]{{Op: diff.Delete, X: 99}}},
			},
		},
		{
			name: "edits_exceed_range",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 1, Edits: []diff.Edit[int]{{Op: diff.Match, X: 1}, {Op: diff.Delete, X: 2}}},
			},
		},
		{
			name: "edits_short_of_range",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 2, Edits: []diff.Edit[int]{{Op: diff.Match, X: 1}}},
			},
		},
		{
			name: "unknown_op",
			hunks: []diff.Hunk[int]{
				{PosX: 0, EndX: 1, Edits: []diff.Edit[int]{{Op: diff.Op(99)}}},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := diff.ApplyHunks(x, tc.hunks); err == nil {
				t.Fatalf("expected error, got nil")
			}
		})
	}
}
