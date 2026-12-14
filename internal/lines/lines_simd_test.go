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

//go:build go1.28

package lines

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"simd"
	"testing"
)

func TestSIMDWidthInvariant(t *testing.T) {
	step := simd.BroadcastUint8s('\n').Len()
	if step < 8 || step > splitUnit || splitUnit%step != 0 {
		t.Fatalf("simd.Uint8s.Len() = %d, want divisor of %d in [8, %d]", step, splitUnit, splitUnit)
	}
}

func TestEqualMask64Portable(t *testing.T) {
	nl := simd.BroadcastUint8s('\n')
	check := func(w []byte) {
		t.Helper()
		var want uint64
		for i, c := range w[:64] {
			if c == '\n' {
				want |= uint64(1) << uint(i)
			}
		}
		var dst, dstP [64]int
		n := lineStarts(string(w[:64]), 0, dst[:])
		nP := lineStartsPortable(string(w[:64]), 0, dstP[:])
		if n != nP {
			t.Fatalf("lineStarts count = %d, portable = %d", n, nP)
		}
		for i := range n {
			if dst[i] != dstP[i] {
				t.Fatalf("lineStarts[%d] = %d, portable = %d", i, dst[i], dstP[i])
			}
		}
		if got := equalMask64Portable(w, nl); got != want {
			t.Fatalf("equalMask64Portable = %#016x, want %#016x", got, want)
		}
	}

	var buf [64]byte
	check(buf[:])
	for i := range buf {
		buf[i] = '\n'
	}
	check(buf[:])

	for pos := range 64 {
		clear(buf[:])
		buf[pos] = '\n'
		check(buf[:])
	}

	rng := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		for i := range buf {
			if rng.IntN(4) == 0 {
				buf[i] = '\n'
			} else {
				buf[i] = 'a'
			}
		}
		check(buf[:])
	}
}

func TestMaskBitsParity(t *testing.T) {
	nl := simd.BroadcastUint8s('\n')
	step := nl.Len()

	type testCase struct {
		name string
		buf  []byte
	}
	tests := []testCase{
		{name: "none", buf: make([]byte, step)},
		{name: "all", buf: bytes.Repeat([]byte{'\n'}, step)},
	}
	for pos := range step {
		buf := make([]byte, step)
		buf[pos] = '\n'
		tests = append(tests, testCase{name: fmt.Sprintf("single/%d", pos), buf: buf})
	}
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range 100 {
		buf := make([]byte, step)
		for j := range buf {
			if rng.IntN(2) == 0 {
				buf[j] = '\n'
			} else {
				buf[j] = 'a'
			}
		}
		tests = append(tests, testCase{name: fmt.Sprintf("rand/%d", i), buf: buf})
	}

	for _, tc := range tests {
		var want uint64
		for i, c := range tc.buf {
			if c == '\n' {
				want |= uint64(1) << uint(i)
			}
		}
		m := simd.LoadUint8s(tc.buf).Equal(nl)
		got := maskBits(m)
		gotP := maskBitsPortable(m)
		if got != want || gotP != want {
			t.Errorf("%s: maskBits=%#016x portable=%#016x want=%#016x", tc.name, got, gotP, want)
		}
	}
}
