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

//go:build go1.28 && arm64

package lines

import (
	"simd"
	"simd/archsimd"
)

var bitWeights = [16]uint8{1, 2, 4, 8, 16, 32, 64, 128, 1, 2, 4, 8, 16, 32, 64, 128}

// lineStarts scans s (whose length must be a multiple of splitUnit) for '\n'
// bytes, writes basePos+i into dst, and returns the number of entries written.
// len(dst) must be at least len(s).
func lineStarts(s string, basePos int, dst []int) int {
	nl, ok := simd.BroadcastUint8s('\n').ToArch().(archsimd.Uint8x16)
	if !ok {
		return lineStartsPortable(s, basePos, dst)
	}
	wb := archsimd.LoadUint8x16Array(&bitWeights)
	b := unsafeBytes(s)
	n := len(b)
	i, k := 0, 0
	for ; i+splitUnit <= n; i += splitUnit {
		w := b[i : i+splitUnit]
		_ = w[63]
		b0 := archsimd.LoadUint8x16(w).Equal(nl).ToInt8x16().ToBits().And(wb)
		b1 := archsimd.LoadUint8x16(w[16:]).Equal(nl).ToInt8x16().ToBits().And(wb)
		b2 := archsimd.LoadUint8x16(w[32:]).Equal(nl).ToInt8x16().ToBits().And(wb)
		b3 := archsimd.LoadUint8x16(w[48:]).Equal(nl).ToInt8x16().ToBits().And(wb)
		p01 := b0.ConcatAddPairs(b1)
		p23 := b2.ConcatAddPairs(b3)
		q := p01.ConcatAddPairs(p23)
		if mask := q.ConcatAddPairs(q).ReshapeToUint64s().Elem(0); mask != 0 {
			k = drainMask(dst, k, basePos+i, mask)
		}
	}
	return k
}

// maskBits returns a bitmask with bit j set iff lane j of m is set.
func maskBits(m simd.Mask8s) uint64 {
	am, ok := m.ToArch().(archsimd.Mask8x16)
	if !ok {
		return maskBitsPortable(m)
	}
	wb := archsimd.LoadUint8x16Array(&bitWeights)
	b := am.ToInt8x16().ToBits().And(wb)
	p := b.ConcatAddPairs(b)
	q := p.ConcatAddPairs(p)
	return uint64(q.ConcatAddPairs(q).ReshapeToUint16s().Elem(0))
}
