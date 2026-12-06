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

//go:build go1.28 && !amd64 && !arm64

package lines

import "simd"

// equalMask64 compares w[:64] against target and returns a 64-bit mask with
// bit j set iff w[j] matches.
func equalMask64(w []byte, target simd.Uint8s) uint64 {
	return equalMask64Scalar(w, target)
}

// maskBits returns a bitmask with bit j set iff lane j of m is set.
func maskBits(m simd.Mask8s) uint64 {
	return maskBitsScalar(m)
}
