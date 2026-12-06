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

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/pool"
	"znkr.io/diff/internal/rvecs"
)

// Preprocessing reduces the active slices x[b.X0:b.X1] and y[b.Y0:b.Y1] into
// smaller integer slices before the diff solvers run. It combines three tasks:
//
//  1. Dense integer IDs: Assign an integer ID in [0, nreps) to each distinct
//     element of the indexed side. Downstream solvers compare ints instead of
//     T and index per-ID slices instead of maps.
//
//  2. One-sided elimination: Drop elements that appear on only one side. Those
//     elements are always deletions or insertions, so preprocessing marks them
//     directly in rx or ry and omits them from x0 and y0. On large diffs with
//     many unique elements, this shrinks the input before any solver runs.
//
//  3. Anchor detection: Count occurrences on each side as 0, 1, or many,
//     packed into one byte per ID in preprocessed.counts. The low bits count
//     the indexed side (0, countXOnce = 1, countXMany = 2) and the high bits
//     count the matched side (0, countYOnce = 4, countYMany = 8). Elements
//     from the matched side are counted only when they already exist in the
//     indexed side, so c > countYOnce holds if and only if an ID appears on
//     both sides, and c == countAnchor (1+4) holds if and only if it appears
//     once on each side.
//
// Because countAnchor is symmetric between x and y, preprocessing swaps the
// two sides when y[b.Y0:b.Y1] is non-empty and shorter than x[b.X0:b.X1],
// indexing the shorter side and unswapping x0/y0 and xidx/yidx at the end.
// This minimizes the lookup table size and the number of assigned IDs.
//
// Every path follows three steps:
//
//  1. Index the shorter side, assigning IDs and recording indexed-side counts.
//  2. Match the longer side against the table, using a lockstep hint (and
//     multi-line prefix skipping for split lines) to skip hashing across
//     consecutive matching runs. Unmatched elements are marked in ry.
//  3. Filter x0 in [preprocessed.filterX] to drop elements absent from the
//     longer side, mark them in rx, populate xidx, and count nanchors.
//
// IDs are assigned to all distinct elements of the indexed side rather than
// compacted after one-sided filtering. Hash-table lookups dominate runtime;
// omitting a renumbering pass avoids extra lookups and a second pass over x0
// and y0 at the cost of unused IDs in counts for elements unique to the
// indexed side.
//
// Compact-range []int inputs bypass hashing through a direct pooled []uint32
// slice ([preprocessIntsCompact]). All other paths use [idTable] with 32-bit
// slots up to maxCompactN elements and 64-bit slots above that, using seeded
// wyhash for []string and split lines and maphash for other types.

// Occurrence count flags packed into preprocessed.counts[id].
const (
	countXOnce  byte = 1
	countXMany  byte = 2
	countYOnce  byte = 4
	countYMany  byte = 8
	countAnchor byte = countXOnce + countYOnce
)

// shouldSwap reports whether indexing y instead of x produces a smaller table.
func shouldSwap(b block.Block) bool {
	return b.Y1-b.Y0 < b.X1-b.X0 && b.Y1 > b.Y0
}

func transposeBlock(b block.Block) block.Block {
	return block.Make(b.Y0, b.X0, b.Y1, b.X1)
}

func (p *preprocessed) unswap(swapped bool) {
	if swapped {
		p.x0, p.y0 = p.y0, p.x0
		p.xidx, p.yidx = p.yidx, p.xidx
	}
}

// preprocess assigns dense integer IDs to elements appearing in both
// x[b.X0:b.X1] and y[b.Y0:b.Y1], marks elements unique to one side directly in
// rx and ry, and counts occurrences to identify unique 1:1 anchors
// (countAnchor). Call [preprocessed.release] when the result is no longer
// needed.
func preprocess[T comparable](rx, ry rvecs.Vec, x, y []T, b block.Block) preprocessed {
	swapped := shouldSwap(b)
	if swapped {
		rx, ry = ry, rx
		x, y = y, x
		b = transposeBlock(b)
	}
	p := preprocessOrdered(rx, ry, x, y, b)
	p.unswap(swapped)
	return p
}

func preprocessOrdered[T comparable](rx, ry rvecs.Vec, x, y []T, b block.Block) preprocessed {
	if xs, ok := any(x).([]int); ok {
		if p, ok := preprocessIntsCompact(rx, ry, xs, any(y).([]int), b); ok {
			return p
		}
	}
	if xs, ok := any(x).([]string); ok {
		return preprocessStrings(rx, ry, xs, any(y).([]string), b)
	}
	if b.X1-b.X0 <= maxCompactN {
		return preprocessComparable[T, uint32](rx, ry, x, y, b)
	}
	return preprocessComparable[T, uint64](rx, ry, x, y, b)
}

func preprocessComparable[T comparable, S slotUint](rx, ry rvecs.Vec, x, y []T, b block.Block) preprocessed {
	xr, yr := x[b.X0:b.X1], y[b.Y0:b.Y1]
	p := newPreprocessed(len(xr), len(yr))
	seed := maphash.MakeSeed()
	tab := newIDTable[S](len(xr))

	// Step 1: Assign an ID to every element in xr and count occurrences in x.
	for i, e := range xr {
		if rep := tab.insert(xr, i, maphash.Comparable(seed, e)); rep == i {
			p.addX(p.nreps)
		} else {
			p.addX(p.x0[rep])
		}
	}

	// Step 2: Match elements of yr against tab, using hint to skip hashing
	// consecutive matching runs. Elements absent from xr are always insertions.
	hint := -1
	for i, e := range yr {
		var id int
		if uint(hint) < uint(len(xr)) && xr[hint] == e {
			id = p.x0[hint]
			hint++
		} else {
			rep := tab.lookup(xr, e, maphash.Comparable(seed, e))
			if rep < 0 {
				ry.Set(b.Y0 + i)
				hint = -1
				continue
			}
			id = p.x0[rep]
			hint = rep + 1
		}
		p.addY(id, b.Y0+i)
	}

	// Step 3: Release the table before allocating xidx, then drop elements from
	// x0 that do not appear in yr.
	tab.release()
	p.filterX(rx, b.X0)
	return p
}

// preprocessIntsCompact is [preprocess] for []int inputs whose indexed values
// span a small range, using a direct lookup slice instead of a hash table. It
// reports whether the range fit in the direct table.
func preprocessIntsCompact(rx, ry rvecs.Vec, xs, ys []int, b block.Block) (preprocessed, bool) {
	xr, yr := xs[b.X0:b.X1], ys[b.Y0:b.Y1]
	n, m := len(xr), len(yr)

	lo, hi := xr[0], xr[0]
	for _, e := range xr[1:] {
		if e < lo {
			lo = e
		} else if e > hi {
			hi = e
		}
	}
	// Cap the direct table at 65,536 entries (at most 4x n, floored at 256);
	// compute in uint64 to avoid signed int overflow on 32-bit platforms.
	maxSpan := min(uint64(65536), max(uint64(256), uint64(n)*4))
	span := uint64(hi) - uint64(lo)
	if span >= maxSpan {
		return preprocessed{}, false
	}

	spanLen := int(span) + 1
	p := newPreprocessed(n, m)
	// direct stores 1-based IDs (id + 1); 0 marks an unseen value.
	direct := pool.Uint32s.Get(spanLen)
	defer pool.Uint32s.Put(direct)

	counts := p.counts
	x0 := p.x0[:n]
	y0 := p.y0[:m]
	yidx := p.yidx[:m]
	_ = x0[n-1]

	nreps := 0
	for j, e := range xr {
		idx := uint(e - lo)
		if v := direct[idx]; v == 0 {
			id := nreps
			nreps++
			direct[idx] = uint32(id + 1)
			counts[id] = countXOnce
			x0[j] = id
		} else {
			id := int(v - 1)
			counts[id] = countXMany
			x0[j] = id
		}
	}
	p.x0 = x0

	ny := 0
	uSpan := uint(spanLen)
	for i, e := range yr {
		// Unsigned subtraction maps values outside [lo, hi] to idx >= uSpan.
		idx := uint(e - lo)
		if idx >= uSpan {
			ry.Set(b.Y0 + i)
			continue
		}
		v := direct[idx]
		if v == 0 {
			ry.Set(b.Y0 + i)
			continue
		}
		id := int(v - 1)
		countY(counts, id)
		yidx[ny] = b.Y0 + i
		y0[ny] = id
		ny++
	}
	p.y0 = y0[:ny]
	p.yidx = yidx[:ny]
	p.nreps = nreps
	p.filterX(rx, b.X0)
	return p, true
}

func preprocessStrings(rx, ry rvecs.Vec, xs, ys []string, b block.Block) preprocessed {
	if b.X1-b.X0 <= maxCompactN {
		return preprocessStringsWith[uint32](rx, ry, xs, ys, b)
	}
	return preprocessStringsWith[uint64](rx, ry, xs, ys, b)
}

func preprocessStringsWith[S slotUint](rx, ry rvecs.Vec, xs, ys []string, b block.Block) preprocessed {
	xr, yr := xs[b.X0:b.X1], ys[b.Y0:b.Y1]
	h := newRandomWyHasher()
	tab := newIDTable[S](len(xr))

	p := newPreprocessed(len(xr), len(yr))
	tab.indexStrings(xr, h, &p)
	tab.matchStrings(xr, yr, b.Y0, h, &p, ry)
	tab.release()
	p.filterX(rx, b.X0)
	return p
}

// preprocessLines is [preprocess] for the lines of x and y.
func preprocessLines(rx, ry rvecs.Vec, x, y *lines.Lines, b block.Block) preprocessed {
	swapped := shouldSwap(b)
	if swapped {
		rx, ry = ry, rx
		x, y = y, x
		b = transposeBlock(b)
	}
	p := preprocessLinesOrdered(rx, ry, x, y, b)
	p.unswap(swapped)
	return p
}

func preprocessLinesOrdered(rx, ry rvecs.Vec, x, y *lines.Lines, b block.Block) preprocessed {
	if b.X1-b.X0 <= maxCompactN {
		return preprocessLinesWith[uint32](rx, ry, x, y, b)
	}
	return preprocessLinesWith[uint64](rx, ry, x, y, b)
}

func preprocessLinesWith[S slotUint](rx, ry rvecs.Vec, x, y *lines.Lines, b block.Block) preprocessed {
	xs, xb := x.Raw()
	ys, yb := y.Raw()
	xbr, ybr := xb[b.X0:b.X1+1], yb[b.Y0:b.Y1+1]
	h := newRandomWyHasher()
	tab := newIDTable[S](len(xbr) - 1)

	p := newPreprocessed(len(xbr)-1, len(ybr)-1)
	tab.indexLines(xs, xbr, h, &p)
	tab.matchLines(xs, ys, xbr, ybr, b.Y0, h, &p, ry)
	tab.release()
	p.filterX(rx, b.X0)
	return p
}

// preprocessHash is [preprocess] for elements that h compares and hashes.
func preprocessHash[T any](rx, ry rvecs.Vec, x, y []T, b block.Block, h maphash.Hasher[T]) preprocessed {
	swapped := shouldSwap(b)
	if swapped {
		rx, ry = ry, rx
		x, y = y, x
		b = transposeBlock(b)
	}
	p := preprocessHashOrdered(rx, ry, x, y, b, h)
	p.unswap(swapped)
	return p
}

func preprocessHashOrdered[T any](rx, ry rvecs.Vec, x, y []T, b block.Block, h maphash.Hasher[T]) preprocessed {
	if b.X1-b.X0 <= maxCompactN {
		return preprocessHashWith[T, uint32](rx, ry, x, y, b, h)
	}
	return preprocessHashWith[T, uint64](rx, ry, x, y, b, h)
}

func preprocessHashWith[T any, S slotUint](rx, ry rvecs.Vec, x, y []T, b block.Block, h maphash.Hasher[T]) preprocessed {
	xr, yr := x[b.X0:b.X1], y[b.Y0:b.Y1]
	p := newPreprocessed(len(xr), len(yr))
	// The zero Hash has a random seed, and Reset keeps it.
	var mh maphash.Hash
	tab := newIDTable[S](len(xr))
	defer tab.release()

	for i, e := range xr {
		mh.Reset()
		h.Hash(&mh, e)
		if rep := tab.insertHash(xr, i, mh.Sum64(), h); rep == i {
			p.addX(p.nreps)
		} else {
			p.addX(p.x0[rep])
		}
	}
	hint := -1
	for i, e := range yr {
		var id int
		if uint(hint) < uint(len(xr)) && h.Equal(xr[hint], e) {
			id = p.x0[hint]
			hint++
		} else {
			mh.Reset()
			h.Hash(&mh, e)
			rep := tab.lookupHash(xr, e, mh.Sum64(), h)
			if rep < 0 {
				ry.Set(b.Y0 + i)
				hint = -1
				continue
			}
			id = p.x0[rep]
			hint = rep + 1
		}
		p.addY(id, b.Y0+i)
	}
	p.filterX(rx, b.X0)
	return p
}

// preprocessed is the result of [preprocess], [preprocessLines], and
// [preprocessHash].
type preprocessed struct {
	x0       []int  // x[b.X0:b.X1] as IDs, excluding elements appearing only in x
	y0       []int  // y[b.Y0:b.Y1] as IDs, excluding elements appearing only in y
	xidx     []int  // x0[s] corresponds to x[xidx[s]]
	yidx     []int  // y0[t] corresponds to y[yidx[t]]
	counts   []byte // packed occurrence counts per ID (countXOnce..countAnchor)
	nreps    int    // number of distinct IDs assigned to the indexed side
	nanchors int    // number of elements appearing once in x and once in y
}

// newPreprocessed returns a preprocessed with empty x0 of capacity n, empty y0
// and yidx of capacity m, and counts of length n. xidx is allocated later in
// [preprocessed.filterX]. Call [preprocessed.release] when the result is no
// longer needed.
func newPreprocessed(n, m int) preprocessed {
	return preprocessed{
		x0:     pool.Ints.GetUncleared(n)[:0],
		y0:     pool.Ints.GetUncleared(m)[:0],
		yidx:   pool.Ints.GetUncleared(m)[:0],
		counts: pool.Bytes.GetUncleared(n),
	}
}

// release returns the slices of p to [pool.Ints] and [pool.Bytes]. p must not
// be used after release.
func (p *preprocessed) release() {
	pool.Ints.Put(p.x0)
	pool.Ints.Put(p.xidx)
	pool.Ints.Put(p.y0)
	pool.Ints.Put(p.yidx)
	pool.Bytes.Put(p.counts)
}

// addX appends the ID of the next element of x to x0 and updates its count.
func (p *preprocessed) addX(id int) {
	if id == p.nreps {
		p.counts[id] = countXOnce
		p.nreps = id + 1
	} else {
		p.counts[id] = countXMany
	}
	p.x0 = append(p.x0, id)
}

// addY appends the ID of y[j], which also appears in x, to y0 and j to yidx,
// and updates its count.
func (p *preprocessed) addY(id, j int) {
	countY(p.counts, id)
	p.yidx = append(p.yidx, j)
	p.y0 = append(p.y0, id)
}

// filterX removes elements from x0 that do not appear in y, marks them as
// deletions in rx, records the original x index of each remaining element in
// xidx, truncates counts to nreps, and sets nanchors.
func (p *preprocessed) filterX(rx rvecs.Vec, smin int) {
	counts := p.counts[:p.nreps]
	p.counts = counts
	x0 := p.x0
	if len(x0) == 0 {
		return
	}
	xidx := pool.Ints.GetUncleared(len(x0))
	_ = xidx[len(x0)-1]
	i := 0
	nanchors := 0
	for j, e := range x0 {
		if c := counts[e]; c > countYOnce {
			xidx[i] = j + smin
			x0[i] = e
			if c == countAnchor {
				nanchors++
			}
			i++
		} else {
			rx.Set(j + smin)
		}
	}
	p.x0 = x0[:i]
	p.xidx = xidx[:i]
	p.nanchors = nanchors
}
