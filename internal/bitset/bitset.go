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

// Package bitset provides compact 64-bit word-packed bitvectors backed by
// pooled uint64 slices.
package bitset

import (
	"math/bits"

	"znkr.io/diff/internal/pool"
)

// Vec is a bitvector of length n. The zero value has length 0.
type Vec struct {
	w []uint64
	n int
}

// Make returns a zeroed bitvector of length n. Call [Vec.Release] when it is no
// longer needed.
func Make(n int) Vec {
	return Vec{w: pool.Uint64s.Get(words(n)), n: n}
}

// MakePair returns two zeroed bitvectors of lengths n and m backed by a single
// pooled slice. Call [ReleasePair] when they are no longer needed.
func MakePair(n, m int) (a, b Vec) {
	na, nb := words(n), words(m)
	w := pool.Uint64s.Get(na + nb)
	return Vec{w: w[:na], n: n}, Vec{w: w[na:], n: m}
}

// Release returns the backing slice of v created by [Make] to the pool. The
// caller must not use v after Release.
func (v *Vec) Release() {
	if v.w != nil {
		pool.Uint64s.Put(v.w)
		*v = Vec{}
	}
}

// ReleasePair returns a pair of bitvectors created by [MakePair] to the pool
// and zeroes both values. The caller must not use a or b after ReleasePair.
func ReleasePair(a, b *Vec) {
	// MakePair allocates a and b as one slice with b directly after a.
	if a.w != nil {
		pool.Uint64s.Put(a.w)
		*a = Vec{}
	}
	*b = Vec{}
}

func words(n int) int { return int((uint(n) + 63) / 64) }

// Len returns the number of bits in v.
func (v Vec) Len() int { return v.n }

// Get reports whether bit i is set.
func (v Vec) Get(i int) bool { return v.w[uint(i)/64]&(1<<(uint(i)%64)) != 0 }

// Set sets bit i.
func (v Vec) Set(i int) { v.w[uint(i)/64] |= 1 << (uint(i) % 64) }

// Clear clears bit i.
func (v Vec) Clear(i int) { v.w[uint(i)/64] &^= 1 << (uint(i) % 64) }

// SetRange sets bits [i, j).
func (v Vec) SetRange(i, j int) {
	if i >= j {
		return
	}
	lo, hi := uint(i)/64, uint(j-1)/64
	loMask := ^uint64(0) << (uint(i) % 64)
	hiMask := ^uint64(0) >> (63 - uint(j-1)%64)
	if lo == hi {
		v.w[lo] |= loMask & hiMask
		return
	}
	v.w[lo] |= loMask
	for k := lo + 1; k < hi; k++ {
		v.w[k] = ^uint64(0)
	}
	v.w[hi] |= hiMask
}

// AllSet reports whether all bits in [i, j) are set.
func (v Vec) AllSet(i, j int) bool {
	if i >= j {
		return true
	}
	lo, hi := uint(i)/64, uint(j-1)/64
	loMask := ^uint64(0) << (uint(i) % 64)
	hiMask := ^uint64(0) >> (63 - uint(j-1)%64)
	if lo == hi {
		mask := loMask & hiMask
		return v.w[lo]&mask == mask
	}
	if v.w[lo]&loMask != loMask {
		return false
	}
	for k := lo + 1; k < hi; k++ {
		if v.w[k] != ^uint64(0) {
			return false
		}
	}
	return v.w[hi]&hiMask == hiMask
}

// SetSorted sets the bits at the indices in idx. idx must be strictly
// increasing.
func (v Vec) SetSorted(idx []int) {
	if len(idx) == 0 {
		return
	}
	if first, last := idx[0], idx[len(idx)-1]; last-first == len(idx)-1 {
		// A strictly increasing idx with this span holds every index in [first,
		// last].
		v.SetRange(first, last+1)
		return
	}
	for _, i := range idx {
		v.Set(i)
	}
}

// OrRange merges set bits from other in [lo, hi) into v.
func (v Vec) OrRange(other Vec, lo, hi int) {
	if lo >= hi {
		return
	}
	wLo, wHi := uint(lo)/64, uint(hi-1)/64
	loMask := ^uint64(0) << (uint(lo) % 64)
	hiMask := ^uint64(0) >> (63 - uint(hi-1)%64)
	if wLo == wHi {
		v.w[wLo] |= other.w[wLo] & loMask & hiMask
		return
	}
	v.w[wLo] |= other.w[wLo] & loMask
	for w := wLo + 1; w < wHi; w++ {
		v.w[w] |= other.w[w]
	}
	v.w[wHi] |= other.w[wHi] & hiMask
}

// NextSet returns the smallest j >= i with bit j set, or Len() if there is
// none.
func (v Vec) NextSet(i int) int {
	if i >= v.n {
		return v.n
	}
	// Bits at and after n are never set.
	k := uint(i) / 64
	if w := v.w[k] >> (uint(i) % 64); w != 0 {
		return i + bits.TrailingZeros64(w)
	}
	for k++; k < uint(len(v.w)); k++ {
		if w := v.w[k]; w != 0 {
			return int(k)*64 + bits.TrailingZeros64(w)
		}
	}
	return v.n
}

// NextClear returns the smallest j >= i with bit j clear, or Len() if there is
// none.
func (v Vec) NextClear(i int) int {
	if i >= v.n {
		return v.n
	}
	// Bits at and after n are always clear, so the first clear bit found is
	// guaranteed <= v.n without clamping.
	k := uint(i) / 64
	if w := ^v.w[k] >> (uint(i) % 64); w != 0 {
		return i + bits.TrailingZeros64(w)
	}
	for k++; k < uint(len(v.w)); k++ {
		if w := ^v.w[k]; w != 0 {
			return int(k)*64 + bits.TrailingZeros64(w)
		}
	}
	return v.n
}

// PrevSet returns the largest j <= i with bit j set, or -1 if there is none. i
// must be less than Len().
func (v Vec) PrevSet(i int) int {
	if i >= 0 {
		k := uint(i) / 64
		ws := v.w[:k+1]
		if w := ws[k] << (63 - uint(i)%64); w != 0 {
			return i - bits.LeadingZeros64(w)
		}
		for k > 0 {
			k--
			if w := ws[k]; w != 0 {
				return int(k+1)*64 - 1 - bits.LeadingZeros64(w)
			}
		}
	}
	return -1
}

// PrevClear returns the largest j <= i with bit j clear, or -1 if there is
// none. i must be less than Len().
func (v Vec) PrevClear(i int) int {
	if i >= 0 {
		k := uint(i) / 64
		ws := v.w[:k+1]
		if w := ^ws[k] << (63 - uint(i)%64); w != 0 {
			return i - bits.LeadingZeros64(w)
		}
		for k > 0 {
			k--
			if w := ^ws[k]; w != 0 {
				return int(k+1)*64 - 1 - bits.LeadingZeros64(w)
			}
		}
	}
	return -1
}

// OnesCount returns the number of set bits in v.
func (v Vec) OnesCount() int {
	n := 0
	for _, w := range v.w {
		n += bits.OnesCount64(w)
	}
	return n
}
