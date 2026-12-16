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
func splitAtAnchors(b block.Block, nanchors int, counts []byte, x, y []int) ([]block.Block, int) {
	for b.X1 > b.X0 && b.Y1 > b.Y0 && x[b.X1-1] == y[b.Y1-1] {
		b.X1--
		b.Y1--
	}
	if b.X0 == b.X1 && b.Y0 == b.Y1 {
		return blockPool.GetUncleared(1)[:0], 0
	}
	if nanchors == 0 || b.X0 == b.X1 || b.Y0 == b.Y1 {
		out := blockPool.GetUncleared(1)
		out[0] = b
		return out, 0
	}

	scratch := pool.Ints.GetUncleared(4*nanchors + len(counts))
	defer pool.Ints.Put(scratch)
	buf := scratch
	var px, py, tScratch, lScratch, idx []int
	px, buf = buf[:0:nanchors], buf[nanchors:]
	py, buf = buf[:0:nanchors], buf[nanchors:]
	tScratch, buf = buf[:0:nanchors], buf[nanchors:]
	lScratch, buf = buf[:nanchors], buf[nanchors:]
	// idx maps an anchor's ID to its index in y[b.Y0:b.Y1]. Because idx is
	// uncleared, candidate indices are verified with bounds + y[ay] == e.
	idx = buf[:len(counts)]

	smin, smax, tmin, tmax := b.X0, b.X1, b.Y0, b.Y1
	for j, e := range y[tmin:tmax] {
		if counts[e] == countAnchor {
			idx[e] = tmin + j
		}
	}
	for i, e := range x[smin:smax] {
		if counts[e] == countAnchor {
			if ay := idx[e]; ay >= tmin && ay < tmax && y[ay] == e {
				px = append(px, smin+i)
				py = append(py, ay)
			}
		}
	}
	if len(px) == 0 {
		out := blockPool.GetUncleared(1)
		out[0] = b
		return out, 0
	}

	matched, total := expandAnchors(x, y, b, px, py, py, tScratch, lScratch)
	return block.Invert(b, matched), total
}

// expandAnchors selects a longest non-crossing chain of anchors (px[i], py[i])
// via Szymanski LIS on lisVals, maximally expands each non-overlapping anchor
// within b, and returns the matched blocks (pooled in blockPool with capacity >=
// len(matched)+1 for in-place block.Invert) and their total element count.
func expandAnchors(x, y []int, b block.Block, px, py, lisVals, tScratch, lScratch []int) ([]block.Block, int) {
	var sel []int
	if len(lisVals) > 0 {
		sel = szymanskiLIS(lisVals, tScratch, lScratch[:len(lisVals)])
	}
	matched := blockPool.GetUncleared(len(sel) + 1)[:0]
	total := 0
	cx, cy := b.X0, b.Y0
	for _, i := range sel {
		ax, ay := px[i], py[i]
		if ax < cx || ay < cy {
			continue
		}
		m := block.Expand(x, y, b.After(cx, cy), ax, ay, 1)
		matched = append(matched, m)
		total += m.X1 - m.X0
		cx, cy = m.X1, m.Y1
		if cx >= b.X1 || cy >= b.Y1 {
			break
		}
	}
	return matched, total
}

// szymanskiLIS computes the longest strictly increasing subsequence of vals
// using scratch slices tScratch (cap >= len(vals)) and lScratch (len == len(vals)),
// returning the selected indices of vals in increasing order stored in tScratch[:k].
func szymanskiLIS(vals, tScratch, lScratch []int) []int {
	t := tScratch[:0]
	lastK := 0
	for i, v := range vals {
		if len(t) == 0 || v > t[len(t)-1] {
			lastK = len(t)
			t = append(t, v)
			lScratch[i] = len(t)
		} else {
			var k int
			if lastK+1 < len(t) && v > t[lastK] && v <= t[lastK+1] {
				k = lastK + 1
			} else {
				lo, hi := 0, len(t)
				for lo < hi {
					mid := int(uint(lo+hi) >> 1)
					if t[mid] < v {
						lo = mid + 1
					} else {
						hi = mid
					}
				}
				k = lo
			}
			t[k] = v
			lastK = k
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

// maxBlockDiag returns the maximum (X1-X0)+(Y1-Y0) across bs so the Myers
// workspace can be sized once across all anchor active.
func maxBlockDiag(bs []block.Block) int {
	m := 0
	for _, b := range bs {
		m = max(m, b.Size())
	}
	return m
}
