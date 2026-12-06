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

// byteFreq ranks byte frequency in text (higher is more common). UTF-8 leading
// bytes (0xC2..0xF4) are scored high so [indexString] selects rarer continuation
// bytes (0x80..0xBF) or ASCII first.
var byteFreq = [256]uint8{
	' ': 255, 'e': 240, 't': 230, 'a': 225, 'i': 220, '\n': 220, '\r': 215,
	'n': 215, 'o': 210, '\t': 210, 's': 205, 'r': 200, 'l': 195, '0': 195,
	'c': 190,
	'd': 185, '1': 185, 'u': 180, '_': 180, '.': 180, 'p': 175, '2': 175,
	'm': 170, ',': 170, '(': 170, ')': 170, 'h': 165, '3': 165, '4': 160,
	';': 160, '-': 160, 'f': 155, '5': 155, 'g': 150, '6': 150, '{': 150,
	'}': 150, '/': 150, '=': 150, ':': 150, '"': 150, 'b': 145, '7': 145,
	'v': 140, '8': 140, '9': 140, '*': 140, 'y': 135, 'w': 130, '#': 130,
	'k': 125, 'A': 120, 'C': 120, 'E': 120, 'F': 120, 'I': 120, 'S': 120,
	'T': 120, '[': 120, ']': 120, 'D': 115, 'B': 110, 'L': 110, 'M': 110,
	'N': 110, 'O': 110, 'P': 110, 'R': 110, 'U': 110, '<': 110, '>': 110,
	'\'': 110, '&': 100, '|': 100, '+': 100, 'G': 95, 'H': 95, 'x': 90,
	'!': 90, '\\': 90, 'V': 85, 'W': 85, 'Y': 80, '?': 80, '%': 80, '`': 80,
	'K': 75, 'X': 75, 'j': 70, '^': 70, '$': 70, '@': 70, 'J': 65, 'q': 60,
	'z': 60, '~': 60, 'Q': 55, 'Z': 55,
	// UTF-8 continuation bytes (0x80..0xBF): moderately rare per distinct byte.
	0x80: 40, 0x81: 40, 0x82: 40, 0x83: 40, 0x84: 40, 0x85: 40, 0x86: 40, 0x87: 40,
	0x88: 40, 0x89: 40, 0x8a: 40, 0x8b: 40, 0x8c: 40, 0x8d: 40, 0x8e: 40, 0x8f: 40,
	0x90: 40, 0x91: 40, 0x92: 40, 0x93: 40, 0x94: 40, 0x95: 40, 0x96: 40, 0x97: 40,
	0x98: 40, 0x99: 40, 0x9a: 40, 0x9b: 40, 0x9c: 40, 0x9d: 40, 0x9e: 40, 0x9f: 40,
	0xa0: 40, 0xa1: 40, 0xa2: 40, 0xa3: 40, 0xa4: 40, 0xa5: 40, 0xa6: 40, 0xa7: 40,
	0xa8: 40, 0xa9: 40, 0xaa: 40, 0xab: 40, 0xac: 40, 0xad: 40, 0xae: 40, 0xaf: 40,
	0xb0: 40, 0xb1: 40, 0xb2: 40, 0xb3: 40, 0xb4: 40, 0xb5: 40, 0xb6: 40, 0xb7: 40,
	0xb8: 40, 0xb9: 40, 0xba: 40, 0xbb: 40, 0xbc: 40, 0xbd: 40, 0xbe: 40, 0xbf: 40,
	// UTF-8 leading bytes (0xC2..0xF4): very common in non-ASCII text.
	0xc2: 180, 0xc3: 180, 0xc4: 180, 0xc5: 180, 0xc6: 180, 0xc7: 180, 0xc8: 180, 0xc9: 180,
	0xca: 180, 0xcb: 180, 0xcc: 180, 0xcd: 180, 0xce: 180, 0xcf: 180, 0xd0: 180, 0xd1: 180,
	0xd2: 180, 0xd3: 180, 0xd4: 180, 0xd5: 180, 0xd6: 180, 0xd7: 180, 0xd8: 180, 0xd9: 180,
	0xda: 180, 0xdb: 180, 0xdc: 180, 0xdd: 180, 0xde: 180, 0xdf: 180, 0xe0: 180, 0xe1: 180,
	0xe2: 180, 0xe3: 180, 0xe4: 180, 0xe5: 180, 0xe6: 180, 0xe7: 180, 0xe8: 180, 0xe9: 180,
	0xea: 180, 0xeb: 180, 0xec: 180, 0xed: 180, 0xee: 180, 0xef: 180, 0xf0: 140, 0xf1: 140,
	0xf2: 140, 0xf3: 140, 0xf4: 140,
}

// indexString returns the index of the first instance of needle in s, or -1 if
// needle is not present in s. For long needles it scans for the rarest byte
// via strings.IndexByte to avoid stopping on common leading bytes.
func indexString(s, needle string) int {
	n, m := len(s), len(needle)
	if m == 0 {
		return 0
	}
	if n < m {
		return -1
	}
	if m <= 4 || n <= 64 {
		return strings.Index(s, needle)
	}

	bestPos := 0
	bestScore := byteFreq[needle[0]]
	for i := 1; i < m; i++ {
		if sc := byteFreq[needle[i]]; sc < bestScore {
			bestScore = sc
			bestPos = i
			if sc == 0 {
				break
			}
		}
	}
	c0 := needle[bestPos]
	pos1 := 0
	if bestPos == 0 {
		pos1 = m - 1
	}
	c1 := needle[pos1]

	sub := s[bestPos : n-m+1+bestPos]
	i := 0
	fails := 0
	for i < len(sub) {
		o := strings.IndexByte(sub[i:], c0)
		if o < 0 {
			return -1
		}
		i += o
		if s[i+pos1] == c1 && s[i:i+m] == needle {
			return i
		}
		i++
		fails++
		if fails > (i+16)>>3 {
			r := strings.Index(s[i:], needle)
			if r >= 0 {
				return i + r
			}
			return -1
		}
	}
	return -1
}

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
