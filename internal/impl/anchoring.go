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
func splitAtAnchors(x, y []int, b block.Block, nanchors int, counts []byte) []block.Block {
	for b.X1 > b.X0 && b.Y1 > b.Y0 && x[b.X1-1] == y[b.Y1-1] {
		b.X1--
		b.Y1--
	}
	if b.X0 == b.X1 && b.Y0 == b.Y1 {
		return blockPool.GetUncleared(1)[:0]
	}
	if nanchors == 0 || b.X0 == b.X1 || b.Y0 == b.Y1 {
		out := blockPool.GetUncleared(1)
		out[0] = b
		return out
	}

	scratch := pool.Ints.GetUncleared(2*nanchors + len(counts))
	defer pool.Ints.Put(scratch)
	buf := scratch
	var px, py, idx []int
	px, buf = buf[:0:nanchors], buf[nanchors:]
	py, buf = buf[:0:nanchors], buf[nanchors:]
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

	matched := blockPool.GetUncleared(len(px) + 1)[:0]
	for m := range b.Chain(x, y, px, py) {
		matched = append(matched, m)
	}
	return b.Invert(matched)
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
