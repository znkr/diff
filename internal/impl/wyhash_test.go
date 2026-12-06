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
	"fmt"
	"hash/maphash"
	"math/bits"
	"strings"
	"testing"

	"znkr.io/diff/internal/benchdata"
)

// Official wyhash final4 test vectors (default secrets).
func TestWyHashVectors(t *testing.T) {
	vectors := []struct {
		seed  uint64
		input string
		want  uint64
	}{
		{0, "", 0x0409638ee2bde459},
		{1, "a", 0xa8412d091b5fe0a9},
		{2, "abc", 0x32dd92e4b2915153},
		{3, "message digest", 0x8619124089a3a16b},
		{4, "abcdefghijklmnopqrstuvwxyz", 0x7a43afb61d7f5f40},
		{5, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", 0xff42329b90e50d58},
		{6, "12345678901234567890123456789012345678901234567890123456789012345678901234567890", 0xc39cab13b115aad3},
	}
	for _, v := range vectors {
		h := newWyHasher(v.seed, &defaultWySecret)
		if got := h.hash(v.input); got != v.want {
			t.Errorf("wyHasher(%d).hash(%q) = %#016x, want %#016x", v.seed, v.input, got, v.want)
		}
	}
}

func TestMakeWySecret(t *testing.T) {
	s := makeWySecret(0x123456789abcdef0)
	for i, v := range s {
		if v&1 == 0 {
			t.Errorf("secret[%d] = %#016x is even", i, v)
		}
		for shift := uint(0); shift < 64; shift += 8 {
			if pc := bits.OnesCount8(uint8(v >> shift)); pc != 4 {
				t.Errorf("secret[%d] byte %d popcount = %d, want 4", i, shift/8, pc)
			}
		}
		for j := range i {
			if pc := bits.OnesCount64(s[j] ^ v); pc != 32 {
				t.Errorf("popcount(secret[%d]^secret[%d]) = %d, want 32", j, i, pc)
			}
		}
	}
	if s2 := makeWySecret(0x123456789abcdef1); s2 == s {
		t.Errorf("distinct seeds produced identical secrets: %x", s)
	}
}

func TestWyHashAvalanche(t *testing.T) {
	secret := makeWySecret(0x123456789abcdef0)
	h := newWyHasher(0x123456789abcdef0, &secret)
	// Flipping bit 0 of s[0] on 256 distinct 3-byte inputs should flip every
	// output bit ~50% of the time (catches missing finalizer).
	const trials = 256
	var flips [64]int
	for i := range trials {
		// Use even b0 so each {b0, b0^1} pair is tested once rather than twice.
		b0 := byte((i & 0x7f) << 1)
		b1 := byte('b' + (i >> 7))
		h1 := h.hash(string([]byte{b0, b1, 'c'}))
		h2 := h.hash(string([]byte{b0 ^ 1, b1, 'c'}))
		diff := h1 ^ h2
		for bit := range 64 {
			if (diff>>bit)&1 != 0 {
				flips[bit]++
			}
		}
	}
	for bit, count := range flips {
		if count < 80 || count > 176 {
			t.Errorf("output bit %d biased: flipped %d/%d times (expected ~%d)", bit, count, trials, trials/2)
		}
	}
}

func TestWyHash(t *testing.T) {
	const seed = 0x123456789abcdef0
	h := newWyHasher(seed, &processWySecret)
	hNext := newWyHasher(seed+1, &processWySecret)
	lengths := []int{0, 1, 2, 3, 4, 5, 7, 8, 9, 15, 16, 17, 24, 31, 32, 33, 48, 49, 64, 100, 256}
	for _, n := range lengths {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte('a' + i%26)
		}
		s := string(buf)
		v := h.hash(s)
		if got := h.hash(s); got != v {
			t.Fatalf("hash(len=%d) not deterministic: %x != %x", n, got, v)
		}
		if got := hNext.hash(s); got == v {
			t.Errorf("seed+1 and seed produced same hash for len=%d (%x)", n, v)
		}
		// Flipping any byte must change the hash.
		for i := range buf {
			buf[i] ^= 1
			v2 := h.hash(string(buf))
			buf[i] ^= 1
			if v2 == v {
				t.Errorf("hash(len=%d) unchanged when flipping byte %d", n, i)
			}
		}
	}
}

func TestWyHashLengthDistinction(t *testing.T) {
	h := newWyHasher(0xfeedfacecafebeef, &processWySecret)
	for _, ch := range []byte{0, 'a'} {
		seen := make(map[uint64]int)
		for n := 0; n <= 64; n++ {
			s := strings.Repeat(string(ch), n)
			v := h.hash(s)
			if prev, dup := seen[v]; dup {
				t.Errorf("ch=%#x: len=%d and len=%d share hash %x", ch, prev, n, v)
			}
			seen[v] = n
		}
	}
}

func TestWyHashDistribution(t *testing.T) {
	secret := makeWySecret(0x9e3779b97f4a7c15)
	h := newWyHasher(0x9e3779b97f4a7c15, &secret)
	const n = 4096
	full := make(map[uint64]struct{}, n)
	var lowBuckets [256]int
	var tagBuckets [256]int
	for i := range n {
		v := h.hash(fmt.Sprintf("\tline_%04d := value + %d\n", i, i))
		full[v] = struct{}{}
		lowBuckets[v&0xff]++
		tagBuckets[(v>>56)&0xff]++
	}
	if len(full) != n {
		t.Errorf("unique hashes = %d, want %d", len(full), n)
	}
	// Expected count per bucket is 16; verify neither low index bits nor high
	// tag bits collapse into a few buckets.
	for i := range lowBuckets {
		if lowBuckets[i] > 48 {
			t.Errorf("low bucket %d overloaded: %d entries (expected ~16)", i, lowBuckets[i])
		}
		if tagBuckets[i] > 48 {
			t.Errorf("tag bucket %d overloaded: %d entries (expected ~16)", i, tagBuckets[i])
		}
	}
}

func BenchmarkHashString(b *testing.B) {
	lengths := []int{0, 1, 4, 8, 16, 24, 48, 96, 256}
	seed := maphash.MakeSeed()
	hasher := newRandomWyHasher()

	for _, n := range lengths {
		s := strings.Repeat("abcdefgh", (n+7)/8)[:n]
		b.Run(fmt.Sprintf("len=%d/wyhash", n), func(b *testing.B) {
			b.SetBytes(int64(n))
			for b.Loop() {
				_ = hasher.hash(s)
			}
		})
		b.Run(fmt.Sprintf("len=%d/maphash", n), func(b *testing.B) {
			b.SetBytes(int64(n))
			for b.Loop() {
				_ = maphash.String(seed, s)
			}
		})
	}

	entries := benchdata.Corpus(b)
	var ls []string
	var totalBytes int64
	for _, e := range entries {
		totalBytes += int64(len(e.X))
		ls = append(ls, strings.SplitAfter(string(e.X), "\n")...)
	}
	b.Run("corpus/wyhash", func(b *testing.B) {
		b.SetBytes(totalBytes)
		for b.Loop() {
			for _, line := range ls {
				_ = hasher.hash(line)
			}
		}
	})
	b.Run("corpus/maphash", func(b *testing.B) {
		b.SetBytes(totalBytes)
		for b.Loop() {
			for _, line := range ls {
				_ = maphash.String(seed, line)
			}
		}
	})
}
