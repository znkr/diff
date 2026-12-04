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
	"encoding/binary"
	"simd"
	"unsafe"
)

// lineStartsPortable scans s (whose length must be a multiple of splitUnit) for
// '\n' bytes using portable SIMD, writes basePos+i into dst, and returns the
// number of entries written. len(dst) must be at least len(s).
func lineStartsPortable(s []byte, basePos int, dst []int) int {
	nl := simd.BroadcastUint8s('\n')
	n := len(s)
	i, k := 0, 0
	for ; i+splitUnit <= n; i += splitUnit {
		if mask := equalMask64Portable(s[i:i+splitUnit], nl); mask != 0 {
			k = drainMask(dst, k, basePos+i, mask)
		}
	}
	return k
}

// equalMask64Portable compares w[:64] against target using portable SIMD and
// returns a 64-bit mask with bit j set iff w[j] matches.
//
//go:noinline
func equalMask64Portable(w []byte, target simd.Uint8s) uint64 {
	const pack = 0x0102040810204080
	step := target.Len()
	var raw [64]uint8
	var out uint64
	for off := 0; off < 64; off += step {
		m := simd.LoadUint8s(w[off : off+step]).Equal(target)
		if !m.Any() {
			continue
		}
		u := m.ToInt8s().ToBits()
		nb := u.Len()
		u.Store(raw[:nb])
		nw := nb / 8
		var part uint64
		for j := range nw {
			word := binary.LittleEndian.Uint64(raw[j*8 : j*8+8])
			part |= ((word & 0x0101010101010101) * pack >> 56) << (uint(j) * 8)
		}
		out |= part << uint(off)
	}
	return out
}

// commonPrefix returns the byte length and newline count of the common prefix
// of a and b.
func commonPrefix(a, b string) spanSize {
	n := min(len(a), len(b))
	if n == 0 {
		return spanSize{}
	}
	nl := simd.BroadcastUint8s('\n')
	step := nl.Len()
	step2, step3, step4 := 2*step, 3*step, 4*step
	ab := unsafe.Slice(unsafe.StringData(a), n)
	bb := unsafe.Slice(unsafe.StringData(b), n)
	i, nlCount := 0, 0
	// Each uint8 accumulator subtracts two 0xFF/0x00 masks per iteration (+2
	// max per lane), so flush every 255/2 iterations to avoid uint8 overflow.
	batchBytes := (255 / 2) * step4
	for len(ab) >= step4 && len(bb) >= step4 {
		blen := min(len(ab), batchBytes)
		ba, bb2 := ab[:blen], bb[:blen]
		var acc0, acc1 simd.Uint8s
		for len(ba) >= step4 && len(bb2) >= step4 {
			va0, va1 := simd.LoadUint8s(ba), simd.LoadUint8s(ba[step:])
			va2, va3 := simd.LoadUint8s(ba[step2:]), simd.LoadUint8s(ba[step3:])
			eq0 := va0.Equal(simd.LoadUint8s(bb2))
			eq1 := va1.Equal(simd.LoadUint8s(bb2[step:]))
			eq2 := va2.Equal(simd.LoadUint8s(bb2[step2:]))
			eq3 := va3.Equal(simd.LoadUint8s(bb2[step3:]))
			if !eq0.And(eq1).And(eq2).And(eq3).All() {
				nlCount += sumUint8s(acc0) + sumUint8s(acc1)
				ab, bb = ab[blen-len(ba):], bb[blen-len(bb2):]
				goto tail
			}
			acc0 = acc0.Sub(va0.Equal(nl).ToInt8s().ToBits()).Sub(va2.Equal(nl).ToInt8s().ToBits())
			acc1 = acc1.Sub(va1.Equal(nl).ToInt8s().ToBits()).Sub(va3.Equal(nl).ToInt8s().ToBits())
			ba, bb2 = ba[step4:], bb2[step4:]
			i += step4
		}
		nlCount += sumUint8s(acc0) + sumUint8s(acc1)
		ab, bb = ab[blen-len(ba):], bb[blen-len(bb2):]
	}
tail:
	var tailAcc simd.Uint8s
	for len(ab) >= step && len(bb) >= step {
		va := simd.LoadUint8s(ab)
		eq := va.Equal(simd.LoadUint8s(bb))
		if !eq.All() {
			tz := eq.Not().TrailingZeros()
			nlCount += sumUint8s(tailAcc)
			for _, c := range ab[:tz] {
				if c == '\n' {
					nlCount++
				}
			}
			return spanSize{bytes: i + tz, lines: nlCount}
		}
		tailAcc = tailAcc.Sub(va.Equal(nl).ToInt8s().ToBits())
		ab, bb = ab[step:], bb[step:]
		i += step
	}
	nlCount += sumUint8s(tailAcc)
	rem := min(len(ab), len(bb))
	ab, bb = ab[:rem], bb[:rem]
	for j := range rem {
		c := ab[j]
		if c != bb[j] {
			return spanSize{bytes: i + j, lines: nlCount}
		}
		if c == '\n' {
			nlCount++
		}
	}
	return spanSize{bytes: i + rem, lines: nlCount}
}

// commonSuffix returns the byte length and newline count of the common suffix
// of a and b.
func commonSuffix(a, b string) spanSize {
	n := min(len(a), len(b))
	if n == 0 {
		return spanSize{}
	}
	nl := simd.BroadcastUint8s('\n')
	step := nl.Len()
	step2, step3, step4 := 2*step, 3*step, 4*step
	ab := unsafe.Slice(unsafe.StringData(a[len(a)-n:]), n)
	bb := unsafe.Slice(unsafe.StringData(b[len(b)-n:]), n)
	i, nlCount := 0, 0
	batchBytes := (255 / 2) * step4
	for len(ab) >= step4 && len(bb) >= step4 {
		blen := min(len(ab), batchBytes)
		ba, bb2 := ab[len(ab)-blen:], bb[len(bb)-blen:]
		var acc0, acc1 simd.Uint8s
		for len(ba) >= step4 && len(bb2) >= step4 {
			wa, wb := ba[len(ba)-step4:], bb2[len(bb2)-step4:]
			va0, va1 := simd.LoadUint8s(wa[step3:]), simd.LoadUint8s(wa[step2:])
			va2, va3 := simd.LoadUint8s(wa[step:]), simd.LoadUint8s(wa)
			eq0 := va0.Equal(simd.LoadUint8s(wb[step3:]))
			eq1 := va1.Equal(simd.LoadUint8s(wb[step2:]))
			eq2 := va2.Equal(simd.LoadUint8s(wb[step:]))
			eq3 := va3.Equal(simd.LoadUint8s(wb))
			if !eq0.And(eq1).And(eq2).And(eq3).All() {
				nlCount += sumUint8s(acc0) + sumUint8s(acc1)
				ab, bb = ab[:len(ab)-(blen-len(ba))], bb[:len(bb)-(blen-len(bb2))]
				goto tail
			}
			acc0 = acc0.Sub(va0.Equal(nl).ToInt8s().ToBits()).Sub(va2.Equal(nl).ToInt8s().ToBits())
			acc1 = acc1.Sub(va1.Equal(nl).ToInt8s().ToBits()).Sub(va3.Equal(nl).ToInt8s().ToBits())
			ba, bb2 = ba[:len(ba)-step4], bb2[:len(bb2)-step4]
			i += step4
		}
		nlCount += sumUint8s(acc0) + sumUint8s(acc1)
		ab, bb = ab[:len(ab)-(blen-len(ba))], bb[:len(bb)-(blen-len(bb2))]
	}
tail:
	var tailAcc simd.Uint8s
	for len(ab) >= step && len(bb) >= step {
		va := simd.LoadUint8s(ab[len(ab)-step:])
		if !va.Equal(simd.LoadUint8s(bb[len(bb)-step:])).All() {
			break
		}
		tailAcc = tailAcc.Sub(va.Equal(nl).ToInt8s().ToBits())
		ab, bb = ab[:len(ab)-step], bb[:len(bb)-step]
		i += step
	}
	nlCount += sumUint8s(tailAcc)
	for len(ab) > 0 && len(bb) > 0 {
		c := ab[len(ab)-1]
		if c != bb[len(bb)-1] {
			break
		}
		if c == '\n' {
			nlCount++
		}
		ab, bb = ab[:len(ab)-1], bb[:len(bb)-1]
		i++
	}
	return spanSize{bytes: i, lines: nlCount}
}

func sumUint8s(acc simd.Uint8s) int {
	return int(acc.ExtendToUint16().Add(acc.HiToLo().ExtendToUint16()).ReduceSum())
}
