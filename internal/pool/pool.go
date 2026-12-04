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

// Package pool provides pools for scratch slices.
package pool

import (
	"math"
	"math/bits"
	"sync"
	"unsafe"
)

const (
	minBucketShift = 12 // 4 KiB
	maxBucketShift = 24 // 16 MiB; larger slices are allocated fresh and not pooled
	minBucketBytes = 1 << minBucketShift
	numBuckets     = maxBucketShift - minBucketShift + 1
)

func bucketBounds[T any]() (minShift, maxCap int) {
	var zero T
	sz := int(unsafe.Sizeof(zero))
	if sz == 0 || sz > minBucketBytes {
		return 0, 0
	}
	minShift = bits.Len(uint(minBucketBytes/sz)) - 1
	maxCap = 1 << (minShift + numBuckets - 1)
	return minShift, maxCap
}

// Slice is a pool of slices with element type T. T must not contain pointers
// (pooled backing arrays are not cleared on Put). The zero value is ready to
// use.
type Slice[T any] struct {
	// Power-of-two byte size classes from 4 KiB to 16 MiB. Each bucket stores
	// *T (pointer to element 0) so Put avoids slice-header allocations.
	buckets [numBuckets]sync.Pool
}

// Get returns a slice of length n with all elements set to the zero value of T.
func (s *Slice[T]) Get(n int) []T {
	if n <= 0 {
		return nil
	}
	minShift, maxCap := bucketBounds[T]()
	if n > maxCap {
		return make([]T, n)
	}
	shift := max(minShift, bits.Len(uint(n-1)))
	c := 1 << shift
	if p, _ := s.buckets[shift-minShift].Get().(*T); p != nil {
		b := unsafe.Slice(p, c)[:n]
		clear(b)
		return b
	}
	return make([]T, n, c)
}

// GetUncleared returns a slice of length n. Its elements have unspecified
// values.
func (s *Slice[T]) GetUncleared(n int) []T {
	if n <= 0 {
		return nil
	}
	minShift, maxCap := bucketBounds[T]()
	if n > maxCap {
		return make([]T, n)
	}
	shift := max(minShift, bits.Len(uint(n-1)))
	c := 1 << shift
	if p, _ := s.buckets[shift-minShift].Get().(*T); p != nil {
		return unsafe.Slice(p, c)[:n]
	}
	return make([]T, n, c)
}

// Grow increases b's capacity, if necessary, to guarantee space for another n
// elements, returning a slice of length len(b) with b's elements preserved.
// Elements beyond len(b) have unspecified values. If b is reallocated, Grow
// returns the old b to the pool (subject to [Slice.Put]'s requirements). Grow
// panics if n is negative.
func (s *Slice[T]) Grow(b []T, n int) []T {
	if n < 0 {
		panic("pool.Slice.Grow: negative count")
	}
	if n <= cap(b)-len(b) {
		return b
	}
	if n > math.MaxInt-len(b) {
		panic("pool.Slice.Grow: slice length overflow")
	}
	// Request at least 2*cap(b) so pooled slices step to at least the next
	// bucket and unpooled slices above maxCap still double.
	newCap := len(b) + n
	if cap(b) <= math.MaxInt/2 {
		newCap = max(newCap, 2*cap(b))
	}
	nb := s.GetUncleared(newCap)
	copy(nb, b)
	s.Put(b)
	return nb[:len(b)]
}

// Put returns b to the pool. b must start at index 0 of a slice returned by
// Get or GetUncleared with its original capacity intact (2-index reslicing
// such as b[:k] is valid; advancing the start index or 3-index capacity
// truncation is not). The caller must not use b or its backing array after Put.
func (s *Slice[T]) Put(b []T) {
	c := cap(b)
	minShift, maxCap := bucketBounds[T]()
	if c < 1<<minShift || c > maxCap || c&(c-1) != 0 {
		return
	}
	idx := bits.TrailingZeros(uint(c)) - minShift
	s.buckets[idx].Put(unsafe.SliceData(b))
}

var (
	Ints    Slice[int]    // Pool for []int.
	Uint32s Slice[uint32] // Pool for []uint32.
	Uint64s Slice[uint64] // Pool for []uint64.
	Bytes   Slice[byte]   // Pool for []byte.
)
