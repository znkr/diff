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

package pool

import "testing"

func TestSliceGetClears(t *testing.T) {
	var p Slice[int]
	for n := range 100 {
		v := p.Get(n)
		if len(v) != n {
			t.Fatalf("len(Get(%d)) = %d", n, len(v))
		}
		for i, e := range v {
			if e != 0 {
				t.Fatalf("Get(%d)[%d] = %d, want 0", n, i, e)
			}
			v[i] = i + 1
		}
		p.Put(v)
	}
}

func TestSliceGetUncleared(t *testing.T) {
	var p Slice[int]
	for n := range 100 {
		v := p.GetUncleared(n)
		if len(v) != n {
			t.Fatalf("len(GetUncleared(%d)) = %d", n, len(v))
		}
		p.Put(v)
	}
}

func TestTierReuse(t *testing.T) {
	var p Slice[int]
	_, maxC := bucketBounds[int]()
	for _, n := range []int{0, 1, 16, 17, 512, 1024, 1025, 32768, 32769, maxC} {
		v := p.GetUncleared(n)
		if len(v) != n || cap(v) < n {
			t.Fatalf("GetUncleared(%d): len=%d cap=%d", n, len(v), cap(v))
		}
		p.Put(v)
		v2 := p.Get(n)
		if len(v2) != n || cap(v2) < n {
			t.Fatalf("Get(%d): len=%d cap=%d", n, len(v2), cap(v2))
		}
		p.Put(v2)
	}
}

func TestOversizedNotPooled(t *testing.T) {
	var p Slice[int]
	_, maxC := bucketBounds[int]()
	over := maxC + 1

	v := p.Get(over)
	if len(v) != over {
		t.Fatalf("len(Get(%d)) = %d", over, len(v))
	}
	v[0] = 42
	v[over-1] = 99
	p.Put(v)

	v2 := p.GetUncleared(maxC)
	if cap(v2) > maxC {
		t.Fatalf("oversized slice was pooled: cap = %d, max = %d", cap(v2), maxC)
	}
	p.Put(v2)

	v3 := p.GetUncleared(over)
	if len(v3) != over {
		t.Fatalf("len(GetUncleared(%d)) = %d", over, len(v3))
	}
	p.Put(v3)
}

func TestPutIgnoresNonPowerOfTwo(t *testing.T) {
	var p Slice[int]
	// Neither below-min nor non-power-of-two capacities panic or get pooled.
	p.Put(nil)
	p.Put(make([]int, 8))
	p.Put(make([]int, 100))
	v := p.Get(64)
	p.Put(v[1:]) // cap = 63, ignored
}

func TestZeroAllocsOnHit(t *testing.T) {
	var p Slice[int]
	p.Put(p.Get(256))
	allocs := testing.AllocsPerRun(100, func() {
		b := p.Get(200)
		p.Put(b[:0])
	})
	if allocs != 0 {
		t.Fatalf("Get/Put hit allocated %v times, want 0", allocs)
	}
}

func TestGrow(t *testing.T) {
	var p Slice[int]
	minShift, maxC := bucketBounds[int]()
	minC := 1 << minShift

	// Growing nil with n == 0 returns nil; with n > 0 allocates min bucket.
	if got := p.Grow(nil, 0); got != nil {
		t.Fatalf("Grow(nil, 0) = %v, want nil", got)
	}
	b := p.Grow(nil, 10)
	if len(b) != 0 || cap(b) != minC {
		t.Fatalf("Grow(nil, 10): len=%d cap=%d, want 0, %d", len(b), cap(b), minC)
	}

	// Fill prefix and grow within existing capacity: no reallocation.
	b = b[:5]
	for i := range b {
		b[i] = i + 10
	}
	b2 := p.Grow(b, cap(b)-len(b))
	if &b2[0] != &b[0] || len(b2) != 5 {
		t.Fatalf("Grow within capacity reallocated or changed len: len=%d", len(b2))
	}

	// Grow past capacity: steps to the next bucket and preserves b[:len(b)].
	b3 := p.Grow(b2, cap(b2))
	if len(b3) != 5 || cap(b3) != 2*minC {
		t.Fatalf("Grow to next bucket: len=%d cap=%d, want 5, %d", len(b3), cap(b3), 2*minC)
	}
	for i, v := range b3 {
		if v != i+10 {
			t.Fatalf("b3[%d] = %d, want %d", i, v, i+10)
		}
	}

	// Grow past maxCap: doubles above maxCap and preserves elements.
	big := p.GetUncleared(maxC)[:3]
	big[0], big[1], big[2] = 7, 8, 9
	big = p.Grow(big, maxC)
	if len(big) != 3 || cap(big) != 2*maxC {
		t.Fatalf("Grow past maxCap: len=%d cap=%d, want 3, %d", len(big), cap(big), 2*maxC)
	}
	if big[0] != 7 || big[1] != 8 || big[2] != 9 {
		t.Fatalf("Grow past maxCap corrupted elements: %v", big)
	}
	p.Put(b3)
	p.Put(big)

	// Negative n panics.
	defer func() {
		if recover() == nil {
			t.Fatal("Grow(nil, -1) did not panic")
		}
	}()
	p.Grow(nil, -1)
}
