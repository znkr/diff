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

//go:build go1.28 && amd64

package lines

import (
	"simd"
	"simd/archsimd"
)

// lineStarts scans s (whose length must be a multiple of splitUnit) for '\n'
// bytes, writes basePos+i into dst, and returns the number of entries written.
// len(dst) must be at least len(s).
func lineStarts(s string, basePos int, dst []int) int {
	b := unsafeBytes(s)
	n := len(b)
	i, k := 0, 0
	switch nl := simd.BroadcastUint8s('\n').ToArch().(type) {
	case archsimd.Uint8x16:
		for ; i+splitUnit <= n; i += splitUnit {
			w := b[i : i+splitUnit]
			_ = w[63]
			mask := uint64(archsimd.LoadUint8x16(w).Equal(nl).ToBits()) |
				uint64(archsimd.LoadUint8x16(w[16:]).Equal(nl).ToBits())<<16 |
				uint64(archsimd.LoadUint8x16(w[32:]).Equal(nl).ToBits())<<32 |
				uint64(archsimd.LoadUint8x16(w[48:]).Equal(nl).ToBits())<<48
			if mask != 0 {
				k = drainMask(dst, k, basePos+i, mask)
			}
		}
	case archsimd.Uint8x32:
		for ; i+splitUnit <= n; i += splitUnit {
			w := b[i : i+splitUnit]
			_ = w[63]
			mask := uint64(archsimd.LoadUint8x32(w).Equal(nl).ToBits()) |
				uint64(archsimd.LoadUint8x32(w[32:]).Equal(nl).ToBits())<<32
			if mask != 0 {
				k = drainMask(dst, k, basePos+i, mask)
			}
		}
	case archsimd.Uint8x64:
		for ; i+splitUnit <= n; i += splitUnit {
			w := b[i : i+splitUnit]
			_ = w[63]
			if mask := archsimd.LoadUint8x64(w).Equal(nl).ToBits(); mask != 0 {
				k = drainMask(dst, k, basePos+i, mask)
			}
		}
	default:
		return lineStartsPortable(s, basePos, dst)
	}
	return k
}

// maskBits returns a bitmask with bit j set iff lane j of m is set.
func maskBits(m simd.Mask8s) uint64 {
	switch am := m.ToArch().(type) {
	case archsimd.Mask8x16:
		return uint64(am.ToBits())
	case archsimd.Mask8x32:
		return uint64(am.ToBits())
	case archsimd.Mask8x64:
		return am.ToBits()
	default:
		return maskBitsPortable(m)
	}
}
