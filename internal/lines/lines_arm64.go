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

// equalMask64 compares w[:64] against target and returns a 64-bit mask with
// bit j set iff w[j] matches.
func equalMask64(w []byte, target simd.Uint8s) uint64 {
	nl, ok := target.ToArch().(archsimd.Uint8x16)
	if !ok {
		return equalMask64Scalar(w, target)
	}
	_ = w[63]
	wb := archsimd.LoadUint8x16Array(&bitWeights)
	b0 := archsimd.LoadUint8x16(w).Equal(nl).ToInt8x16().ToBits().And(wb)
	b1 := archsimd.LoadUint8x16(w[16:]).Equal(nl).ToInt8x16().ToBits().And(wb)
	b2 := archsimd.LoadUint8x16(w[32:]).Equal(nl).ToInt8x16().ToBits().And(wb)
	b3 := archsimd.LoadUint8x16(w[48:]).Equal(nl).ToInt8x16().ToBits().And(wb)
	// Four NEON pairwise adds (VADDP) reduce 64 weighted match bytes to 8 mask bytes.
	p01 := b0.ConcatAddPairs(b1)
	p23 := b2.ConcatAddPairs(b3)
	q := p01.ConcatAddPairs(p23)
	return q.ConcatAddPairs(q).ReshapeToUint64s().Elem(0)
}

// maskBits returns a bitmask with bit j set iff lane j of m is set.
func maskBits(m simd.Mask8s) uint64 {
	am, ok := m.ToArch().(archsimd.Mask8x16)
	if !ok {
		return maskBitsScalar(m)
	}
	wb := archsimd.LoadUint8x16Array(&bitWeights)
	b := am.ToInt8x16().ToBits().And(wb)
	p := b.ConcatAddPairs(b)
	q := p.ConcatAddPairs(p)
	return uint64(q.ConcatAddPairs(q).ReshapeToUint16s().Elem(0))
}
