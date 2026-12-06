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
	"math/bits"

	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/pool"
	"znkr.io/diff/internal/rvecs"
)

// idTable is an open-addressing hash table with linear probing and power-of-two
// capacity (load factor at most 1/2). It maps each distinct element to the
// 0-based index of its first occurrence in x (its representative index, rep).
// The table does not store elements or dense IDs: callers pass the backing
// slice or line buffer for equality checks and read the dense ID from p.x0[rep]
// on a hit.
//
// Each slot is 0 when empty, or packs a high-bit hash tag and 1-based rep+1 in
// the low bits. Two slot widths are instantiated via [slotUint]:
//
//   - uint32 (n <= maxCompactN): bits [31..22] hold a 10-bit hash tag from
//     h>>48, and bits [21..0] hold rep+1. Halving the slot size keeps medium
//     tables in L1/L2 cache while rejecting ~99.9% of collisions without
//     reading x.
//   - uint64 (n > maxCompactN): bits [63..48] hold the upper 16 bits of h,
//     and bits [47..0] hold rep+1. 48 bits hold any index preprocessing can
//     allocate memory for (preprocessing allocates more than 8 bytes per
//     element, and a Go heap has at most 2^48 bytes).
//
// The generic methods insert/lookup and insertHash/lookupHash handle arbitrary
// comparable and [maphash.Hasher] slices. The batch methods indexStrings,
// matchStrings, indexLines, and matchLines fuse wyhash, probing, [preprocessed]
// updates, and lockstep run skipping into tight loops for []string and split
// lines.

// slotUint is the unsigned integer type backing [idTable] slots.
type slotUint interface {
	uint32 | uint64
}

// maxCompactN is the maximum number of indexed elements for uint32 slots.
// Each slot stores rep+1 in the low 22 bits, leaving 10 bits for the hash tag.
const maxCompactN = 1<<22 - 2

// idMaskOf returns the bitmask selecting the rep+1 field of a slot.
func idMaskOf[S slotUint]() S {
	// The width check is a compile-time constant for each instantiation of S.
	if uint64(^S(0)) == 1<<32-1 {
		return ^S(0) >> 10
	}
	return ^S(0) >> 16
}

// makeTag extracts the high-bit hash tag for a slot from h.
func makeTag[S slotUint](h uint64) S {
	// Use bits from h>>48 so the tag is independent of the low bucket-index bits.
	if uint64(^S(0)) == 1<<32-1 {
		return S(h>>48) << 22
	}
	return S(h) &^ (^S(0) >> 16)
}

// slotPool returns the [pool.Slice] backing slots of type S.
func slotPool[S slotUint]() *pool.Slice[S] {
	if uint64(^S(0)) == 1<<32-1 {
		return any(&pool.Uint32s).(*pool.Slice[S])
	}
	return any(&pool.Uint64s).(*pool.Slice[S])
}

// idTable maps elements to the 0-based index of their first occurrence in x.
// Call [idTable.release] when the table is no longer needed.
type idTable[S slotUint] struct {
	slots []S    // power-of-two linear-probing table; 0 means empty
	mask  uint64 // len(slots) - 1
}

// newIDTable returns an empty table with room for n elements. Call
// [idTable.release] when the table is no longer needed.
func newIDTable[S slotUint](n int) idTable[S] {
	// Keep the load factor at or below 1/2.
	size := 1 << bits.Len(uint(2*n))
	return idTable[S]{
		slots: slotPool[S]().Get(size),
		mask:  uint64(size - 1),
	}
}

// release returns the slot buffer of tab to the pool. tab must not be used
// after release.
func (tab *idTable[S]) release() {
	slotPool[S]().Put(tab.slots)
}

// insert returns the 0-based index of the first element in x equal to x[i],
// adding i to tab if no equal element is present. h is the hash of x[i].
func (tab *idTable[S]) insert[T comparable](x []T, i int, h uint64) int {
	idMask := idMaskOf[S]()
	tag := makeTag[S](h)
	slots := tab.slots
	// Deriving mask from len(slots) eliminates bounds checks on slots[j].
	mask := uint(len(slots) - 1)
	e := x[i]
	for j := uint(h) & mask; ; j = (j + 1) & mask {
		slot := slots[j]
		if slot == 0 {
			slots[j] = tag | S(i+1)
			return i
		}
		if slot&^idMask == tag {
			// The tags match; compare elements to rule out a hash collision.
			rep := int(slot&idMask) - 1
			if x[rep] == e {
				return rep
			}
		}
	}
}

// lookup returns the 0-based index of the first element in x equal to e, or -1
// if e is not in tab. h is the hash of e.
func (tab *idTable[S]) lookup[T comparable](x []T, e T, h uint64) int {
	idMask := idMaskOf[S]()
	tag := makeTag[S](h)
	slots := tab.slots
	mask := uint(len(slots) - 1)
	for j := uint(h) & mask; ; j = (j + 1) & mask {
		slot := slots[j]
		if slot == 0 {
			return -1
		}
		if slot&^idMask == tag {
			rep := int(slot&idMask) - 1
			if x[rep] == e {
				return rep
			}
		}
	}
}

// insertHash is [idTable.insert] for elements that h compares.
func (tab *idTable[S]) insertHash[T any](x []T, i int, hv uint64, h maphash.Hasher[T]) int {
	idMask := idMaskOf[S]()
	tag := makeTag[S](hv)
	slots := tab.slots
	mask := uint(len(slots) - 1)
	e := x[i]
	for j := uint(hv) & mask; ; j = (j + 1) & mask {
		slot := slots[j]
		if slot == 0 {
			slots[j] = tag | S(i+1)
			return i
		}
		if slot&^idMask == tag {
			rep := int(slot&idMask) - 1
			if h.Equal(x[rep], e) {
				return rep
			}
		}
	}
}

// lookupHash is [idTable.lookup] for elements that h compares.
func (tab *idTable[S]) lookupHash[T any](x []T, e T, hv uint64, h maphash.Hasher[T]) int {
	idMask := idMaskOf[S]()
	tag := makeTag[S](hv)
	slots := tab.slots
	mask := uint(len(slots) - 1)
	for j := uint(hv) & mask; ; j = (j + 1) & mask {
		slot := slots[j]
		if slot == 0 {
			return -1
		}
		if slot&^idMask == tag {
			rep := int(slot&idMask) - 1
			if h.Equal(x[rep], e) {
				return rep
			}
		}
	}
}

// indexStrings inserts every element of xs into tab, assigns dense IDs in
// first-occurrence order, and populates p.x0, p.counts, and p.nreps.
func (tab *idTable[S]) indexStrings(xs []string, hasher wyHasher, p *preprocessed) {
	if len(xs) == 0 {
		return
	}
	slots := tab.slots
	mask := uint(len(slots) - 1)
	idMask := idMaskOf[S]()
	counts := p.counts
	x0 := p.x0[:len(xs)]
	_ = x0[len(xs)-1]
	nreps := 0

	for i, e := range xs {
		h := hasher.hash(e)
		tag := makeTag[S](h)
		for k := uint(h) & mask; ; k = (k + 1) & mask {
			slot := slots[k]
			if slot == 0 {
				id := nreps
				nreps++
				slots[k] = tag | S(i+1)
				counts[id] = countXOnce
				x0[i] = id
				break
			}
			if slot&^idMask == tag {
				rep := int(slot&idMask) - 1
				if xs[rep] == e {
					// The representative's dense ID was stored at x0[rep] on
					// first insertion.
					id := x0[rep]
					counts[id] = countXMany
					x0[i] = id
					break
				}
			}
		}
	}
	p.x0 = x0
	p.nreps = nreps
}

// matchStrings matches every element of ys against tab, appending matched IDs
// and original indices (yBase+i) to p.y0 and p.yidx, updating p.counts, and
// marking unmatched elements in ry.
func (tab *idTable[S]) matchStrings(xs, ys []string, yBase int, hasher wyHasher, p *preprocessed, ry rvecs.Vec) {
	slots := tab.slots
	mask := uint(len(slots) - 1)
	idMask := idMaskOf[S]()
	x0 := p.x0
	counts := p.counts
	y0 := p.y0[:len(ys)]
	yidx := p.yidx[:len(ys)]
	ny, hint := 0, -1

	for i, e := range ys {
		// Fast path: check whether ys[i] continues a lockstep run in xs
		// without hashing or probing tab.
		if uint(hint) < uint(len(xs)) && xs[hint] == e {
			ny = recordY(counts, y0, yidx, ny, x0[hint], yBase+i)
			hint++
			continue
		}
		h := hasher.hash(e)
		tag := makeTag[S](h)
		id := -1
		for k := uint(h) & mask; ; k = (k + 1) & mask {
			slot := slots[k]
			if slot == 0 {
				break
			}
			if slot&^idMask == tag {
				rep := int(slot&idMask) - 1
				if xs[rep] == e {
					id = x0[rep]
					hint = rep + 1
					break
				}
			}
		}
		if id < 0 {
			// Absent from xs; mark as an insertion.
			ry.Set(yBase + i)
			hint = -1
			continue
		}
		ny = recordY(counts, y0, yidx, ny, id, yBase+i)
	}
	p.y0 = y0[:ny]
	p.yidx = yidx[:ny]
}

// indexLines is [idTable.indexStrings] for the lines of xs bounded by xb
// (line i is xs[xb[i]:xb[i+1]]).
func (tab *idTable[S]) indexLines(xs mem.UnsafeString, xb []int, hasher wyHasher, p *preprocessed) {
	n := len(xb) - 1
	slots := tab.slots
	if n <= 0 || len(slots) == 0 {
		return
	}
	mask := uint(len(slots) - 1)
	idMask := idMaskOf[S]()
	counts := p.counts[:n]
	x0 := p.x0[:n]
	_ = counts[n-1]
	_ = x0[n-1]
	nreps := 0

	start := xb[0]
	for i, end := range xb[1:] {
		e := xs[start:end]
		start = end
		h := hasher.hash(string(e))
		tag := makeTag[S](h)
		for k := uint(h) & mask; ; k = (k + 1) & mask {
			slot := slots[k]
			if slot == 0 {
				id := nreps
				nreps++
				slots[k] = tag | S(i+1)
				if uint(id) < uint(len(counts)) {
					counts[id] = countXOnce
				}
				x0[i] = id
				break
			}
			if slot&^idMask == tag {
				rep := int(slot&idMask) - 1
				if uint(rep) < uint(len(x0)) && lineEqual(xs, xb, rep, e) {
					id := x0[rep]
					if uint(id) < uint(len(counts)) {
						counts[id] = countXMany
					}
					x0[i] = id
					break
				}
			}
		}
	}
	p.x0 = x0
	p.nreps = nreps
}

// matchLines is [idTable.matchStrings] for the lines of xs/xb and ys/yb
// (line i is xs[xb[i]:xb[i+1]] or ys[yb[i]:yb[i+1]]).
func (tab *idTable[S]) matchLines(xs, ys mem.UnsafeString, xb, yb []int, yBase int, hasher wyHasher, p *preprocessed, ry rvecs.Vec) {
	n, m := len(xb)-1, len(yb)-1
	slots := tab.slots
	if m <= 0 || len(slots) == 0 {
		p.y0 = p.y0[:0]
		p.yidx = p.yidx[:0]
		return
	}
	mask := uint(len(slots) - 1)
	idMask := idMaskOf[S]()
	x0 := p.x0
	counts := p.counts
	y0 := p.y0[:m]
	yidx := p.yidx[:m]
	_ = y0[m-1]
	_ = yidx[m-1]
	ny, hint := 0, -1

	for i := 0; i < m; {
		e := ys[yb[i]:yb[i+1]]
		// Fast path: when ys[i] continues a lockstep run in xs and the next
		// line lengths also match, scan the unchanged run in bulk.
		if uint(hint) < uint(n) && uint(hint) < uint(len(x0)) && lineEqual(xs, xb, hint, e) {
			ny = recordY(counts, y0, yidx, ny, x0[hint], yBase+i)
			i++
			hint++
			if i < m && hint < n && xb[hint+1]-xb[hint] == yb[i+1]-yb[i] {
				ny, i = skipMatchedLines(xs, ys, xb, yb, p, hint, i, ny, yBase)
			}
			// Either the next line's length differed or skipMatchedLines stopped
			// at the first mismatch, so the next line cannot match in lockstep.
			hint = -1
			continue
		}
		h := hasher.hash(string(e))
		tag := makeTag[S](h)
		id := -1
		for k := uint(h) & mask; ; k = (k + 1) & mask {
			slot := slots[k]
			if slot == 0 {
				break
			}
			if slot&^idMask == tag {
				rep := int(slot&idMask) - 1
				if uint(rep) < uint(len(x0)) && lineEqual(xs, xb, rep, e) {
					id = x0[rep]
					hint = rep + 1
					break
				}
			}
		}
		if id < 0 {
			ry.Set(yBase + i)
			hint = -1
			i++
			continue
		}
		ny = recordY(counts, y0, yidx, ny, id, yBase+i)
		i++
	}
	p.y0 = y0[:ny]
	p.yidx = yidx[:ny]
}

// lineEqual reports whether line i of xs (bounded by xb) equals e.
func lineEqual(xs mem.UnsafeString, xb []int, i int, e mem.UnsafeString) bool {
	hi := xb[i+1]
	lo := xb[i]
	return hi-lo == len(e) && xs[lo:hi] == e
}

// countY advances the matched-side count of id in counts from 0 to countYOnce
// and from countYOnce to countYMany, saturating at countYMany.
func countY(counts []byte, id int) {
	if c := counts[id]; c < countYMany {
		counts[id] = c + countYOnce
	}
}

// recordY records a matched y element with dense ID id at original index yPos
// into counts, y0[ny], and yidx[ny], returning ny+1.
func recordY(counts []byte, y0, yidx []int, ny, id, yPos int) int {
	countY(counts, id)
	yidx[ny] = yPos
	y0[ny] = id
	return ny + 1
}

// skipMatchedLines scans consecutive identical lines starting at hx in xs/xb
// and hy in ys/yb, records them into p.counts, p.y0, and p.yidx starting at
// ny, and returns the updated (ny, hy).
func skipMatchedLines(xs, ys mem.UnsafeString, xb, yb []int, p *preprocessed, hx, hy, ny, yBase int) (int, int) {
	k := lines.CommonPrefixLines(xs[xb[hx]:xb[len(xb)-1]], ys[yb[hy]:yb[len(yb)-1]])
	if k == 0 {
		return ny, hy
	}
	counts := p.counts
	x0r := p.x0[hx : hx+k]
	y0r := p.y0[ny : ny+k]
	yidxr := p.yidx[ny : ny+k]
	_ = y0r[k-1]
	_ = yidxr[k-1]
	yPos := yBase + hy
	for j, id := range x0r {
		countY(counts, id)
		yidxr[j] = yPos + j
		y0r[j] = id
	}
	return ny + k, hy + k
}
