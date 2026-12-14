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

package lines

import (
	"math/bits"
	"unsafe"

	"znkr.io/diff/internal/mem"
)

// isLineStartAt reports whether a line starts at s[i].
func isLineStartAt(s mem.UnsafeString, i int) bool { return i == 0 || s[i-1] == '\n' }

// unsafeBytes returns s as a []byte without copying. The caller must not modify
// the returned slice.
func unsafeBytes(s string) []byte {
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// drainMask writes pos+i into dst[k:] for each set bit index i in mask, in
// ascending order, and returns the updated index k. mask must be non-zero.
func drainMask(dst []int, k, pos int, mask uint64) int {
	for {
		dst[k] = pos + bits.TrailingZeros64(mask)
		k++
		if mask &= mask - 1; mask == 0 {
			return k
		}
	}
}
