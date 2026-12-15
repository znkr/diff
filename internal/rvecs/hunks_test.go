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

package rvecs

import (
	"math"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/bitset"
	"znkr.io/diff/internal/block"
)

func TestAppendHunks(t *testing.T) {
	tests := []struct {
		name      string
		rx, ry    []bool
		context   int
		wantHunks []Hunk
		wantEdits int
	}{
		{
			name:      "empty",
			rx:        nil,
			ry:        nil,
			context:   3,
			wantHunks: nil,
			wantEdits: 0,
		},
		{
			name:    "ABCABBA_to_CBABAC_context_3",
			rx:      []bool{true, false, true, false, false, true, false, false},
			ry:      []bool{true, false, false, false, false, true, false},
			context: 3,
			wantHunks: []Hunk{
				{block.Block{X0: 0, X1: 7, Y0: 0, Y1: 6}, 9},
			},
			wantEdits: 9,
		},
		{
			name:    "ABCABBA_to_CBABAC_context_1",
			rx:      []bool{true, false, true, false, false, true, false, false},
			ry:      []bool{true, false, false, false, false, true, false},
			context: 1,
			wantHunks: []Hunk{
				{block.Block{X0: 0, X1: 7, Y0: 0, Y1: 6}, 9}, // overlapping hunks are merged
			},
			wantEdits: 9,
		},
		{
			name:    "ABCABBA_to_CBABAC_context_0",
			rx:      []bool{true, false, true, false, false, true, false, false},
			ry:      []bool{true, false, false, false, false, true, false},
			context: 0,
			wantHunks: []Hunk{
				{block.Block{X0: 0, X1: 1, Y0: 0, Y1: 1}, 2},
				{block.Block{X0: 2, X1: 3, Y0: 2, Y1: 2}, 1},
				{block.Block{X0: 5, X1: 6, Y0: 4, Y1: 4}, 1},
				{block.Block{X0: 7, X1: 7, Y0: 5, Y1: 6}, 1},
			},
			wantEdits: 5,
		},
		{
			name:    "ABCABBA_to_CBABAC_context_maxint",
			rx:      []bool{true, false, true, false, false, true, false, false},
			ry:      []bool{true, false, false, false, false, true, false},
			context: math.MaxInt,
			wantHunks: []Hunk{
				{block.Block{X0: 0, X1: 7, Y0: 0, Y1: 6}, 9},
			},
			wantEdits: 9,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rx, ry := fromBools(tt.rx), fromBools(tt.ry)
			defer rx.Release()
			defer ry.Release()
			got := AppendHunks(nil, rx, ry, tt.context)
			if diff := cmp.Diff(tt.wantHunks, got); diff != "" {
				t.Errorf("AppendHunks(...) result are different [-want,+got]:\n%s", diff)
			}
		})
	}
}

func fromBools(r []bool) Vec {
	if len(r) == 0 {
		return Vec{}
	}
	v := Vec{bitset.Make(len(r))}
	for i, b := range r {
		if b {
			v.Set(i)
		}
	}
	return v
}
