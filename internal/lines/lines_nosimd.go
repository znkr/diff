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

//go:build !go1.28

package lines

import (
	"encoding/binary"
	"strings"
)

// lineStarts scans s (whose length must be a multiple of splitUnit) for '\n'
// bytes, writes basePos+i into dst, and returns the number of entries written.
// len(dst) must be at least len(s).
func lineStarts(s string, basePos int, dst []int) int {
	const pack = 0x0102040810204080
	b := unsafeBytes(s)
	n := len(b)
	i, k := 0, 0
	for ; i+splitUnit <= n; i += splitUnit {
		w := b[i : i+splitUnit]
		_ = w[63]
		m0 := newlineMask(w[0:8])
		m1 := newlineMask(w[8:16])
		m2 := newlineMask(w[16:24])
		m3 := newlineMask(w[24:32])
		m4 := newlineMask(w[32:40])
		m5 := newlineMask(w[40:48])
		m6 := newlineMask(w[48:56])
		m7 := newlineMask(w[56:64])
		if m0|m1|m2|m3|m4|m5|m6|m7 == 0 {
			continue
		}
		mask := ((m0 >> 7) * pack >> 56) |
			((m1 >> 7) * pack >> 56 << 8) |
			((m2 >> 7) * pack >> 56 << 16) |
			((m3 >> 7) * pack >> 56 << 24) |
			((m4 >> 7) * pack >> 56 << 32) |
			((m5 >> 7) * pack >> 56 << 40) |
			((m6 >> 7) * pack >> 56 << 48) |
			((m7 >> 7) * pack >> 56 << 56)
		k = drainMask(dst, k, basePos+i, mask)
	}
	return k
}

// newlineMask reads the 8 bytes of w as a little-endian word and returns a
// mask with the high bit set in each byte that is a newline.
func newlineMask(w []byte) uint64 {
	const lo7 = 0x7f7f7f7f7f7f7f7f
	const newlines = 0x0a0a0a0a0a0a0a0a
	v := binary.LittleEndian.Uint64(w) ^ newlines
	// After the xor, newline bytes are zero. For each byte, (v&lo7 + lo7) sets
	// the high bit if any of the low 7 bits is set, without carrying into the
	// next byte; or-ing v adds the byte's own high bit, and or-ing lo7 sets the
	// low bits. The complement has the high bit set exactly in the bytes that
	// are newlines, and no other bits.
	return ^((v&lo7 + lo7) | v | lo7)
}

// commonPrefixBytes returns the byte length of the common prefix of a and b.
func commonPrefixBytes(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	// Compare blocks first, which uses the runtime's vectorized comparison.
	const block = 256
	for i+block <= n && a[i:i+block] == b[i:i+block] {
		i += block
	}
	for i+8 <= n && a[i:i+8] == b[i:i+8] {
		i += 8
	}
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// commonPrefix returns the byte length of the common prefix of a and b and
// the number of '\n' bytes in it (in lines).
func commonPrefix(a, b string) spanSize {
	p := commonPrefixBytes(a, b)
	return spanSize{bytes: p, lines: strings.Count(a[:p], "\n")}
}

// commonSuffix returns the byte length of the common suffix of a and b and
// the number of '\n' bytes in it (in lines).
func commonSuffix(a, b string) spanSize {
	n := min(len(a), len(b))
	q := 0
	const block = 256
	for q+block <= n && a[len(a)-q-block:len(a)-q] == b[len(b)-q-block:len(b)-q] {
		q += block
	}
	for q+8 <= n && a[len(a)-q-8:len(a)-q] == b[len(b)-q-8:len(b)-q] {
		q += 8
	}
	for q < n && a[len(a)-q-1] == b[len(b)-q-1] {
		q++
	}
	return spanSize{bytes: q, lines: strings.Count(a[len(a)-q:], "\n")}
}
