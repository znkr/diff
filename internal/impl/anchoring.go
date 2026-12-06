// Copyright 2025 Florian Zenker (flo@znkr.io)
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// The anchoring code in this file is derived from Go's
// src/internal/diff/diff.go, which has the following copyright and license:
//
// Copyright 2022 The Go Authors. All rights reserved.
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
//    * Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//    * Redistributions in binary form must reproduce the above
// copyright notice, this list of conditions and the following disclaimer
// in the documentation and/or other materials provided with the
// distribution.
//    * Neither the name of Google LLC nor the names of its
// contributors may be used to endorse or promote products derived from
// this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
// OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
// SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
// LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
// DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
// THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
// (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
// OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

package impl

import (
	"slices"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/pool"
)

var blockPool pool.Slice[block.Block]

// splitAtAnchors finds the longest common subsequence of unique anchors in
// x[b.X0:b.X1] and y[b.Y0:b.Y1] (elements e with counts[e] == countAnchor
// occurring once in x and once in y), extends each non-overlapping anchor
// backward and forward into a maximal matching block, and returns the remaining
// active blocks between them.
//
// The longest common subsequence algorithm is as described in Thomas G.
// Szymanski, “A Special Case of the Maximal Common Subsequence Problem,”
// Princeton TR #170 (January 1975), available at
// https://research.swtch.com/tgs170.pdf.
func splitAtAnchors(x, y []int, b block.Block, nanchors int, counts []byte) []block.Block {
	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	if nanchors == 0 {
		for smax > smin && tmax > tmin && x[smax-1] == y[tmax-1] {
			smax--
			tmax--
		}
		out := blockPool.GetUncleared(1)[:0]
		if smin < smax || tmin < tmax {
			out = append(out, block.Make(smin, tmin, smax, tmax))
		}
		return out
	}

	scratch := pool.Ints.GetUncleared(5*nanchors + len(counts))
	defer pool.Ints.Put(scratch)
	buf := scratch
	var xi, yi, inv, T, L, idx []int
	xi, buf = buf[:0:nanchors], buf[nanchors:]
	yi, buf = buf[:0:nanchors], buf[nanchors:]
	inv, buf = buf[:0:nanchors], buf[nanchors:]
	T, buf = buf[:0:nanchors], buf[nanchors:]
	L, buf = buf[:nanchors], buf[nanchors:]
	// idx maps an anchor's ID to its index in yi. IDs are dense, so a slice
	// works.
	idx = buf[:len(counts)]

	// Gather the indices of anchors in x and y:
	//	xi[i] = increasing indexes of anchors in x with a match in y.
	//	yi[i] = increasing indexes of anchors in y.
	//	inv[i] = index j such that x[xi[i]] = y[yi[j]].
	// The match of an anchor in x[smin:smax] can be outside y[tmin:tmax], so
	// idx holds -1 for those anchors unless y[tmin:tmax] has their match.
	for i, e := range x[smin:smax] {
		if counts[e] == countAnchor {
			idx[e] = -1
			xi = append(xi, smin+i)
		}
	}
	for i, e := range y[tmin:tmax] {
		if counts[e] == countAnchor {
			idx[e] = len(yi)
			yi = append(yi, tmin+i)
		}
	}
	n := 0
	for _, s := range xi {
		if j := idx[x[s]]; j >= 0 {
			xi[n] = s
			inv = append(inv, j)
			n++
		}
	}
	xi = xi[:n]

	// Apply Algorithm A from Szymanski's paper: A = inv and B = [0, len(yi)).
	// Extend each selected anchor into a maximal matching block and collect the
	// active blocks in between.
	sel := szymanskiLIS(inv, T, L[:n])
	out := blockPool.GetUncleared(len(sel) + 1)[:0]
	cx, cy := smin, tmin
	for _, i := range sel {
		ax, ay := xi[i], yi[inv[i]]
		if ax < cx || ay < cy {
			continue
		}
		m := extendAnchor(x, y, cx, cy, ax, ay, smax, tmax)
		if cx < m.X0 || cy < m.Y0 {
			out = append(out, block.Make(cx, cy, m.X0, m.Y0))
		}
		cx, cy = m.X1, m.Y1
		if cx >= smax && cy >= tmax {
			return out
		}
	}
	for smax > cx && tmax > cy && x[smax-1] == y[tmax-1] {
		smax--
		tmax--
	}
	if cx < smax || cy < tmax {
		out = append(out, block.Make(cx, cy, smax, tmax))
	}
	return out
}

// szymanskiLIS computes the longest strictly increasing subsequence of vals
// using scratch slices tScratch (cap >= len(vals)) and lScratch (len == len(vals)),
// returning the selected indices of vals in increasing order stored in tScratch[:k].
func szymanskiLIS(vals, tScratch, lScratch []int) []int {
	t := tScratch[:0]
	for i, v := range vals {
		if len(t) == 0 || v > t[len(t)-1] {
			t = append(t, v)
			lScratch[i] = len(t)
		} else {
			k, _ := slices.BinarySearch(t, v)
			t[k] = v
			lScratch[i] = k + 1
		}
	}
	k := len(t)
	// Taking the last i with lScratch[i] == rem for each rem gives a strictly
	// increasing value sequence: an earlier i' with lScratch[i'] == rem-1 and
	// vals[i'] >= vals[i] would have extended to length >= rem at i.
	rem := k
	for i := len(vals) - 1; i >= 0 && rem > 0; i-- {
		if lScratch[i] == rem {
			rem--
			t[rem] = i
		}
	}
	return t
}

// extendAnchor expands the anchor match (ax, ay) backward (stopping at minX,
// minY) and forward (stopping at maxX, maxY) across matching elements of x and
// y, returning the resulting matched block.
func extendAnchor(x, y []int, minX, minY, ax, ay, maxX, maxY int) block.Block {
	x0, y0 := ax, ay
	for x0 > minX && y0 > minY && x[x0-1] == y[y0-1] {
		x0--
		y0--
	}
	x1, y1 := ax+1, ay+1
	for x1 < maxX && y1 < maxY && x[x1] == y[y1] {
		x1++
		y1++
	}
	return block.Make(x0, y0, x1, y1)
}

// maxBlockDiag returns the maximum (X1-X0)+(Y1-Y0) across bs so the Myers
// workspace can be sized once across all anchor active.
func maxBlockDiag(bs []block.Block) int {
	m := 0
	for _, b := range bs {
		m = max(m, b.Size())
	}
	return m
}
