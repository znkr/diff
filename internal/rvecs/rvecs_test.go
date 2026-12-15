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
	"slices"
	"testing"

	"znkr.io/diff/internal/block"
)

func TestMake(t *testing.T) {
	for _, n := range []int{0, 1, 62, 63, 64, 65, 127, 128, 200} {
		for _, m := range []int{0, 1, 63, 64, 65, 130} {
			rx, ry := Make(n, m)
			if rx.Len() != n+1 || ry.Len() != m+1 {
				t.Fatalf("Make(%d, %d) lengths = %d, %d, want %d, %d", n, m, rx.Len(), ry.Len(), n+1, m+1)
			}
			if rx.NextSet(0) != rx.Len() || ry.NextSet(0) != ry.Len() {
				t.Fatalf("Make(%d, %d) returned vectors with set elements", n, m)
			}
			Release(&rx, &ry)
		}
	}
}

// testEdits returns result vectors for x = [D, M, M, D, M] and
// y = [M, I, M, I, I, M].
func testEdits() (rx, ry Vec) {
	rx, ry = Make(5, 6)
	rx.Set(0)
	rx.Set(3)
	ry.Set(1)
	ry.Set(3)
	ry.Set(4)
	return rx, ry
}

func TestEditsLen(t *testing.T) {
	rx, ry := testEdits()
	defer Release(&rx, &ry)
	if got, want := EditsLen(rx, ry), 2+3+3; got != want {
		t.Errorf("EditsLen = %d, want %d", got, want)
	}
}

func TestCursor(t *testing.T) {
	rx, ry := testEdits()
	defer Release(&rx, &ry)
	type step struct{ S0, S1, T0, T1, MS, MT, MK int }
	want := []step{
		{S0: 0, S1: 1, T0: 0, T1: 0, MS: 1, MT: 0, MK: 1},
		{S0: 2, S1: 2, T0: 1, T1: 2, MS: 2, MT: 2, MK: 1},
		{S0: 3, S1: 4, T0: 3, T1: 5, MS: 4, MT: 5, MK: 1},
	}
	var got []step
	for c := NewCursor(block.Make(0, 0, 5, 6)); c.Step(rx, ry); {
		got = append(got, step{c.S0, c.S1, c.T0, c.T1, c.MS, c.MT, c.MK})
	}
	if !slices.Equal(got, want) {
		t.Errorf("steps = %+v, want %+v", got, want)
	}
}
