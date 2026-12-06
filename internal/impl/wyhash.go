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
	"math/bits"
)

type wySecret [4]uint64

// defaultWySecret holds the default secret constants from wyhash final4.
var defaultWySecret = wySecret{
	0xa0761d6478bd642f,
	0xe7037ed1a0b428db,
	0x8ebc6af09c88c6e3,
	0x589965cc75374cc3,
}

// processWySecret holds per-process randomized secrets derived once at startup.
var processWySecret = makeWySecret(maphash.Comparable(maphash.MakeSeed(), 0))

// makeWySecret derives four odd 64-bit secrets whose bytes each have four set
// bits and whose pairwise XORs have 32 set bits, following wyhash's make_secret.
func makeWySecret(seed uint64) wySecret {
	c := [70]byte{
		15, 23, 27, 29, 30, 39, 43, 45, 46, 51, 53, 54, 57, 58, 60, 71, 75, 77,
		78, 83, 85, 86, 89, 90, 92, 99, 101, 102, 105, 106, 108, 113, 114, 116,
		120, 135, 139, 141, 142, 147, 149, 150, 153, 154, 156, 163, 165, 166,
		169, 170, 172, 177, 178, 180, 184, 195, 197, 198, 201, 202, 204, 209,
		210, 212, 216, 225, 226, 228, 232, 240,
	}
	var s wySecret
	for i := range s {
		for {
			var v uint64
			for shift := uint(0); shift < 64; shift += 8 {
				seed += defaultWySecret[0]
				r := wymix(seed, seed^defaultWySecret[1])
				v |= uint64(c[r%uint64(len(c))]) << shift
			}
			if v&1 == 0 {
				continue
			}
			ok := true
			for j := range i {
				if bits.OnesCount64(s[j]^v) != 32 {
					ok = false
					break
				}
			}
			if ok {
				s[i] = v
				break
			}
		}
	}
	return s
}

func wymix(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

func readU64(s string) uint64 {
	_ = s[7]
	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
		uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}

func readU32(s string) uint64 {
	_ = s[3]
	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24
}

// wyHasher computes 64-bit wyhash (final4) hashes with a pre-mixed seed and
// secret table.
type wyHasher struct {
	seed   uint64
	s0, s1 uint64
	secret *wySecret
}

// newWyHasher returns a wyHasher for the given seed and secret table.
func newWyHasher(seed uint64, secret *wySecret) wyHasher {
	s0, s1 := secret[0], secret[1]
	return wyHasher{
		seed:   seed ^ wymix(seed^s0, s1),
		s0:     s0,
		s1:     s1,
		secret: secret,
	}
}

// newRandomWyHasher returns a wyHasher with a fresh random seed and the
// per-process secret table.
func newRandomWyHasher() wyHasher {
	return newWyHasher(maphash.Comparable(maphash.MakeSeed(), 0), &processWySecret)
}

// hash returns the 64-bit wyhash (final4) hash of s.
func (h wyHasher) hash(s string) uint64 {
	n := len(s)
	seed := h.seed
	s0, s1 := h.s0, h.s1
	var a, b uint64
	if n <= 16 {
		switch {
		case n >= 8:
			if n < 16 {
				a = bits.RotateLeft64(readU64(s), 32)
				b = readU64(s[n-8:])
			} else {
				_ = s[15]
				a = readU32(s)<<32 | readU32(s[8:])
				b = readU32(s[12:])<<32 | readU32(s[4:])
			}
		case n >= 4:
			r0 := readU32(s)
			r1 := readU32(s[n-4:])
			a = r0<<32 | r0
			b = r1<<32 | r1
		case n > 0:
			a = uint64(s[0])<<16 | uint64(s[min(n-1, 1)])<<8 | uint64(s[n-1])
		}
	} else {
		return h.hashLong(s)
	}
	hi, lo := bits.Mul64(a^s1, b^seed)
	return wymix(lo^s0^uint64(n), hi^s1)
}

func (h wyHasher) hashLong(s string) uint64 {
	n := len(s)
	seed := h.seed
	sec := h.secret
	s0, s1 := sec[0], sec[1]
	end := s[n-16:]
	if len(s) > 48 {
		s2, s3 := sec[2], sec[3]
		see1, see2 := seed, seed
		for len(s) > 48 {
			c := s[:48]
			seed = wymix(readU64(c)^s1, readU64(c[8:])^seed)
			see1 = wymix(readU64(c[16:])^s2, readU64(c[24:])^see1)
			see2 = wymix(readU64(c[32:])^s3, readU64(c[40:])^see2)
			s = s[48:]
		}
		seed ^= see1 ^ see2
	}
	for len(s) > 16 {
		c := s[:16]
		seed = wymix(readU64(c)^s1, readU64(c[8:])^seed)
		s = s[16:]
	}
	a := readU64(end)
	b := readU64(end[8:])
	hi, lo := bits.Mul64(a^s1, b^seed)
	return wymix(lo^s0^uint64(n), hi^s1)
}
