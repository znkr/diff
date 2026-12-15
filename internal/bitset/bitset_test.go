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

package bitset

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func TestMake(t *testing.T) {
	for _, n := range []int{0, 1, 62, 63, 64, 65, 127, 128, 200} {
		v := Make(n)
		if v.Len() != n {
			t.Fatalf("Make(%d).Len() = %d, want %d", n, v.Len(), n)
		}
		if v.NextSet(0) != n {
			t.Fatalf("Make(%d) returned vector with set bit", n)
		}
		v.SetRange(0, n)
		if got := v.OnesCount(); got != n {
			t.Fatalf("OnesCount() = %d, want %d", got, n)
		}
		v.Release()
	}
}

func TestMakePair(t *testing.T) {
	for _, n := range []int{0, 1, 62, 63, 64, 65, 127, 128, 200} {
		for _, m := range []int{0, 1, 63, 64, 65, 130} {
			a, b := MakePair(n, m)
			if a.Len() != n || b.Len() != m {
				t.Fatalf("MakePair(%d, %d) lengths = %d, %d, want %d, %d", n, m, a.Len(), b.Len(), n, m)
			}
			if a.NextSet(0) != n || b.NextSet(0) != m {
				t.Fatalf("MakePair(%d, %d) returned vectors with set bits", n, m)
			}
			for i := range n {
				a.Set(i)
			}
			if got := b.NextSet(0); got != m {
				t.Fatalf("MakePair(%d, %d): setting a sets b[%d]", n, m, got)
			}
			for i := range m {
				b.Set(i)
			}
			if got := a.NextClear(0); got != n {
				t.Fatalf("MakePair(%d, %d): setting b clears a[%d]", n, m, got)
			}
			ReleasePair(&a, &b)
			if a.Len() != 0 || b.Len() != 0 {
				t.Fatalf("MakePair(%d, %d): ReleasePair did not zero lengths (%d, %d)", n, m, a.Len(), b.Len())
			}
			ReleasePair(&a, &b) // idempotent
		}
	}
}

func TestSetClear(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 100 {
		want := make([]bool, rng.IntN(300))
		v := fromBools(want)
		if v.Len() != len(want) {
			t.Fatalf("Len() = %d, want %d", v.Len(), len(want))
		}
		if len(want) == 0 {
			continue
		}
		for range 2 * len(want) {
			i := rng.IntN(len(want))
			if rng.IntN(2) == 0 {
				v.Set(i)
				want[i] = true
			} else {
				v.Clear(i)
				want[i] = false
			}
		}
		for i, b := range want {
			if got := v.Get(i); got != b {
				t.Fatalf("Get(%d) = %t, want %t (len %d)", i, got, b, len(want))
			}
		}
	}
}

func TestSetRange(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 128, 130, 200} {
		for i := 0; i <= n; i++ {
			for _, j := range []int{i, i + 1, i + 63, i + 64, i + 65, i + 130, n} {
				if j < i || j > n {
					continue
				}
				v := fromBools(make([]bool, n))
				v.SetRange(i, j)
				for k := range n {
					if want := i <= k && k < j; v.Get(k) != want {
						t.Fatalf("after SetRange(%d, %d) on length %d, Get(%d) = %t, want %t", i, j, n, k, !want, want)
					}
				}
				// Bits at and after n are never set.
				if n%64 != 0 && v.w[len(v.w)-1]>>(n%64) != 0 {
					t.Fatalf("SetRange(%d, %d) on length %d sets bits after the end", i, j, n)
				}
			}
		}
	}
}

func TestSetSorted(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	for range 200 {
		want := make([]bool, rng.IntN(300))
		p := rng.Float64()
		var idx []int
		for i := range want {
			if rng.Float64() < p {
				want[i] = true
				idx = append(idx, i)
			}
		}
		v := fromBools(make([]bool, len(want)))
		v.SetSorted(idx)
		for i, b := range want {
			if v.Get(i) != b {
				t.Fatalf("after SetSorted(%v), Get(%d) = %t, want %t", idx, i, !b, b)
			}
		}
	}
}

// Vectors where every bit is set or every bit is clear, with lengths around
// word boundaries.
func TestNextPrevFull(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 128, 129} {
		set := make([]bool, n)
		for i := range set {
			set[i] = true
		}
		none := fromBools(make([]bool, n))
		full := fromBools(set)
		for i := range n + 2 {
			want := min(i, n)
			if got := none.NextClear(i); got != want {
				t.Fatalf("NextClear(%d) on %d clear bits = %d, want %d", i, n, got, want)
			}
			if got := none.NextSet(i); got != n {
				t.Fatalf("NextSet(%d) on %d clear bits = %d, want %d", i, n, got, n)
			}
			if got := full.NextSet(i); got != want {
				t.Fatalf("NextSet(%d) on %d set bits = %d, want %d", i, n, got, want)
			}
			if got := full.NextClear(i); got != n {
				t.Fatalf("NextClear(%d) on %d set bits = %d, want %d", i, n, got, n)
			}
		}
		for i := -1; i < n; i++ {
			if got := none.PrevClear(i); got != i {
				t.Fatalf("PrevClear(%d) on %d clear bits = %d, want %d", i, n, got, i)
			}
			if got := none.PrevSet(i); got != -1 {
				t.Fatalf("PrevSet(%d) on %d clear bits = %d, want -1", i, n, got)
			}
			if got := full.PrevSet(i); got != i {
				t.Fatalf("PrevSet(%d) on %d set bits = %d, want %d", i, n, got, i)
			}
			if got := full.PrevClear(i); got != -1 {
				t.Fatalf("PrevClear(%d) on %d set bits = %d, want -1", i, n, got)
			}
		}
	}
}

func TestNextPrev(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		r := make([]bool, rng.IntN(300))
		p := rng.Float64()
		for i := range r {
			r[i] = rng.Float64() < p
		}
		v := fromBools(r)
		for i, b := range r {
			if v.Get(i) != b {
				t.Fatalf("Get(%d) = %t, want %t", i, !b, b)
			}
		}
		for i := range len(r) + 1 {
			wantSet, wantClear := len(r), len(r)
			if j := slices.Index(r[i:], true); j >= 0 {
				wantSet = i + j
			}
			if j := slices.Index(r[i:], false); j >= 0 {
				wantClear = i + j
			}
			if got := v.NextSet(i); got != wantSet {
				t.Fatalf("NextSet(%d) = %d, want %d (len %d)", i, got, wantSet, len(r))
			}
			if got := v.NextClear(i); got != wantClear {
				t.Fatalf("NextClear(%d) = %d, want %d (len %d)", i, got, wantClear, len(r))
			}
		}
		for i := -1; i < len(r); i++ {
			wantSet, wantClear := -1, -1
			for j := i; j >= 0 && (wantSet < 0 || wantClear < 0); j-- {
				if r[j] && wantSet < 0 {
					wantSet = j
				}
				if !r[j] && wantClear < 0 {
					wantClear = j
				}
			}
			if got := v.PrevSet(i); got != wantSet {
				t.Fatalf("PrevSet(%d) = %d, want %d (len %d)", i, got, wantSet, len(r))
			}
			if got := v.PrevClear(i); got != wantClear {
				t.Fatalf("PrevClear(%d) = %d, want %d (len %d)", i, got, wantClear, len(r))
			}
		}
	}
}

func TestAllSet(t *testing.T) {
	const n = 200
	for _, r := range [][2]int{
		{0, 0},
		{5, 5},
		{0, 1},
		{0, 64},
		{63, 65},
		{3, 197},
		{64, 192},
	} {
		v := Make(n)
		v.SetRange(r[0], r[1])
		if !v.AllSet(r[0], r[1]) {
			v.Release()
			t.Fatalf("AllSet(%d, %d) = false after SetRange, want true", r[0], r[1])
		}
		if r[0] < r[1] {
			if r[0] > 0 && v.AllSet(r[0]-1, r[1]) {
				v.Release()
				t.Fatalf("AllSet(%d, %d) = true with bit %d clear", r[0]-1, r[1], r[0]-1)
			}
			if r[1] < n && v.AllSet(r[0], r[1]+1) {
				v.Release()
				t.Fatalf("AllSet(%d, %d) = true with bit %d clear", r[0], r[1]+1, r[1])
			}
			for _, clearIdx := range []int{r[0], (r[0] + r[1]) / 2, r[1] - 1} {
				v.Clear(clearIdx)
				if v.AllSet(r[0], r[1]) {
					v.Release()
					t.Fatalf("AllSet(%d, %d) = true with bit %d clear", r[0], r[1], clearIdx)
				}
				v.Set(clearIdx)
			}
		}
		v.Release()
	}
}

func TestOrRange(t *testing.T) {
	const n = 200
	other := Make(n)
	defer other.Release()
	other.SetRange(0, n)

	for _, r := range [][2]int{
		{0, 0},
		{5, 5},
		{0, 1},
		{0, 64},
		{63, 65},
		{3, 197},
		{65, 190},
	} {
		v := Make(n)
		v.OrRange(other, r[0], r[1])
		for i := range n {
			want := i >= r[0] && i < r[1]
			if v.Get(i) != want {
				v.Release()
				t.Fatalf("OrRange(%d, %d): bit %d = %t, want %t", r[0], r[1], i, !want, want)
			}
		}
		v.Release()
	}
}

func fromBools(r []bool) Vec {
	v := Vec{w: make([]uint64, words(len(r))), n: len(r)}
	for i, b := range r {
		if b {
			v.Set(i)
		}
	}
	return v
}
