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
	"hash/maphash"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

func TestIDTableCollisions(t *testing.T) {
	// All lines get the same hash, which forces every lookup through probing
	// and line comparison across both compact 32-bit and wide 64-bit slots.
	checkIDTableCollisions[uint32](t)
	checkIDTableCollisions[uint64](t)
}

func checkIDTableCollisions[S slotUint](t *testing.T) {
	t.Helper()
	const h = 0xdeadbeef_00000007
	xs := []string{"a\n", "b\n", "c\n", "a\n", "d\n", "b\n"}
	tab := newIDTable[S](len(xs))
	defer tab.release()
	var got []int
	for i := range xs {
		got = append(got, tab.insert(xs, i, h))
	}
	if want := []int{0, 1, 2, 0, 4, 1}; !cmp.Equal(got, want) {
		t.Errorf("insert reps = %v, want %v", got, want)
	}

	for _, tt := range []struct {
		line string
		want int
	}{
		{"a\n", 0},
		{"d\n", 4},
		{"e\n", -1},
	} {
		if got := tab.lookup(xs, tt.line, h); got != tt.want {
			t.Errorf("lookup(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

func TestIDTable(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for _, n := range []int{0, 1, 2, 7, 64, 1000} {
		for _, alpha := range []int{1, 3, 100, 10000} {
			x := make([]int, n)
			for i := range x {
				x[i] = rng.IntN(alpha)
			}
			checkIDTable(t, x, []int{-1, 0, alpha / 2, alpha - 1, alpha})
		}
	}
}

func TestIDTableEquality(t *testing.T) {
	// The table uses == semantics: NaN is different from every value including
	// itself, 0 and -0 are equal, and interface values of different dynamic
	// types are different.
	type withPtr struct {
		p *int
		n int
	}
	rng := rand.New(rand.NewPCG(7, 8))
	nan := math.NaN()
	floats := []float64{0, math.Copysign(0, -1), 1, nan, math.Inf(1), 2.5}
	anys := []any{1, "1", 1.0, int64(1), nil, [2]int{1, 2}, struct{}{}, nan}
	ptrs := []*int{new(int), new(int), nil}
	for range 100 {
		n := rng.IntN(30)
		fx, ax, px := make([]float64, n), make([]any, n), make([]withPtr, n)
		for i := range n {
			fx[i] = floats[rng.IntN(len(floats))]
			ax[i] = anys[rng.IntN(len(anys))]
			px[i] = withPtr{ptrs[rng.IntN(len(ptrs))], rng.IntN(2)}
		}
		checkIDTable(t, fx, floats)
		checkIDTable(t, ax, anys)
		checkIDTable(t, px, []withPtr{{ptrs[0], 0}, {ptrs[1], 1}, {nil, 0}})
	}
}

func TestIDTableProbing(t *testing.T) {
	checkIDTableProbing[uint32](t)
	checkIDTableProbing[uint64](t)
}

func checkIDTableProbing[S slotUint](t *testing.T) {
	t.Helper()
	// Elements with distinct tags whose hashes all start probing at the last
	// slot, so every insert and lookup after the first probes past occupied
	// slots and wraps around to slot 0.
	x := []string{"a", "b", "c", "a", "d"}
	tab := newIDTable[S](len(x))
	defer tab.release()
	hash := func(e string) uint64 { return uint64(e[0])<<48 | uint64(len(tab.slots)-1) }
	var got []int
	for i, e := range x {
		got = append(got, tab.insert(x, i, hash(e)))
	}
	if want := []int{0, 1, 2, 0, 4}; !cmp.Equal(got, want) {
		t.Errorf("insert reps = %v, want %v", got, want)
	}
	for e, want := range map[string]int{"a": 0, "c": 2, "d": 4, "e": -1} {
		if got := tab.lookup(x, e, hash(e)); got != want {
			t.Errorf("lookup(%q) = %v, want %v", e, got, want)
		}
	}
}

func TestIDTableBatchEquivalence(t *testing.T) {
	xs := []string{"alpha\n", "beta\n", "gamma\n", "alpha\n", "delta\n", "omega\n"}
	ys := []string{"beta\n", "gamma\n", "alpha\n", "zeta\n", "delta\n", "alpha\n"}
	b := block.Make(0, 0, len(xs), len(ys))

	rxS32, ryS32 := rvecs.Make(len(xs), len(ys))
	rxS64, ryS64 := rvecs.Make(len(xs), len(ys))
	defer rvecs.Release(&rxS32, &ryS32)
	defer rvecs.Release(&rxS64, &ryS64)

	pS32 := preprocessStringsWith[uint32](rxS32, ryS32, xs, ys, b)
	pS64 := preprocessStringsWith[uint64](rxS64, ryS64, xs, ys, b)
	defer pS32.release()
	defer pS64.release()

	if !cmp.Equal(pS32.x0, pS64.x0) || !cmp.Equal(pS32.y0, pS64.y0) ||
		!cmp.Equal(pS32.xidx, pS64.xidx) || !cmp.Equal(pS32.yidx, pS64.yidx) ||
		!cmp.Equal(pS32.counts, pS64.counts) || pS32.nanchors != pS64.nanchors ||
		rxS32.OnesCount() != rxS64.OnesCount() || ryS32.OnesCount() != ryS64.OnesCount() {
		t.Fatalf("preprocessStringsWith uint32 vs uint64 mismatch:\n32=%+v\n64=%+v", pS32, pS64)
	}

	xl, yl, _ := lines.AppendSplit(
		nil,
		"alpha\nbeta\ngamma\nalpha\ndelta\nomega\n",
		"beta\ngamma\nalpha\nzeta\ndelta\nalpha\n",
		lines.SkipEdges,
	)
	defer xl.Release()
	defer yl.Release()

	rxL32, ryL32 := rvecs.Make(xl.Len(), yl.Len())
	rxL64, ryL64 := rvecs.Make(xl.Len(), yl.Len())
	defer rvecs.Release(&rxL32, &ryL32)
	defer rvecs.Release(&rxL64, &ryL64)

	xls, xlb := xl.Offsets(0, xl.Len())
	yls, ylb := yl.Offsets(0, yl.Len())
	pL32 := preprocessLinesWith[uint32](rxL32, ryL32, xls, yls, xlb, ylb, b)
	pL64 := preprocessLinesWith[uint64](rxL64, ryL64, xls, yls, xlb, ylb, b)
	defer pL32.release()
	defer pL64.release()

	if !cmp.Equal(pL32.x0, pL64.x0) || !cmp.Equal(pL32.y0, pL64.y0) ||
		!cmp.Equal(pL32.xidx, pL64.xidx) || !cmp.Equal(pL32.yidx, pL64.yidx) ||
		!cmp.Equal(pL32.counts, pL64.counts) || pL32.nanchors != pL64.nanchors ||
		rxL32.OnesCount() != rxL64.OnesCount() || ryL32.OnesCount() != ryL64.OnesCount() {
		t.Fatalf("preprocessLinesWith uint32 vs uint64 mismatch:\n32=%+v\n64=%+v", pL32, pL64)
	}

	rxC32, ryC32 := rvecs.Make(len(xs), len(ys))
	rxC64, ryC64 := rvecs.Make(len(xs), len(ys))
	defer rvecs.Release(&rxC32, &ryC32)
	defer rvecs.Release(&rxC64, &ryC64)

	pC32 := preprocessComparable[string, uint32](rxC32, ryC32, xs, ys, b)
	pC64 := preprocessComparable[string, uint64](rxC64, ryC64, xs, ys, b)
	defer pC32.release()
	defer pC64.release()

	if !cmp.Equal(pC32.x0, pC64.x0) || !cmp.Equal(pC32.y0, pC64.y0) ||
		!cmp.Equal(pC32.xidx, pC64.xidx) || !cmp.Equal(pC32.yidx, pC64.yidx) ||
		!cmp.Equal(pC32.counts, pC64.counts) || pC32.nanchors != pC64.nanchors ||
		rxC32.OnesCount() != rxC64.OnesCount() || ryC32.OnesCount() != ryC64.OnesCount() {
		t.Fatalf("preprocessComparable uint32 vs uint64 mismatch:\n32=%+v\n64=%+v", pC32, pC64)
	}

	rxH32, ryH32 := rvecs.Make(len(xs), len(ys))
	rxH64, ryH64 := rvecs.Make(len(xs), len(ys))
	defer rvecs.Release(&rxH32, &ryH32)
	defer rvecs.Release(&rxH64, &ryH64)

	var h maphash.ComparableHasher[string]
	pH32 := preprocessHashWith[string, uint32](rxH32, ryH32, xs, ys, b, h)
	pH64 := preprocessHashWith[string, uint64](rxH64, ryH64, xs, ys, b, h)
	defer pH32.release()
	defer pH64.release()

	if !cmp.Equal(pH32.x0, pH64.x0) || !cmp.Equal(pH32.y0, pH64.y0) ||
		!cmp.Equal(pH32.xidx, pH64.xidx) || !cmp.Equal(pH32.yidx, pH64.yidx) ||
		!cmp.Equal(pH32.counts, pH64.counts) || pH32.nanchors != pH64.nanchors ||
		rxH32.OnesCount() != rxH64.OnesCount() || ryH32.OnesCount() != ryH64.OnesCount() {
		t.Fatalf("preprocessHashWith uint32 vs uint64 mismatch:\n32=%+v\n64=%+v", pH32, pH64)
	}
}

func checkIDTable[T comparable](t *testing.T, x, extra []T) {
	t.Helper()
	checkIDTableWidth[T, uint32](t, x, extra)
	checkIDTableWidth[T, uint64](t, x, extra)
}

// checkIDTableWidth inserts every element of x into a new idTable[S] and
// compares the representative indices and lookup results with a map.
func checkIDTableWidth[T comparable, S slotUint](t *testing.T, x, extra []T) {
	t.Helper()
	seed := maphash.MakeSeed()
	tab := newIDTable[S](len(x))
	defer tab.release()
	reps := make(map[T]int)
	for i, e := range x {
		want, ok := reps[e]
		if !ok {
			want = i
			reps[e] = want
		}
		if got := tab.insert(x, i, maphash.Comparable(seed, e)); got != want {
			t.Fatalf("insert(%v) = %v, want %v", e, got, want)
		}
	}
	for _, e := range append(x[:len(x):len(x)], extra...) {
		want, ok := reps[e]
		if !ok {
			want = -1
		}
		if got := tab.lookup(x, e, maphash.Comparable(seed, e)); got != want {
			t.Fatalf("lookup(%v) = %v, want %v", e, got, want)
		}
	}
}
