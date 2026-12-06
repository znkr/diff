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

import "znkr.io/diff/internal/block"

func trimBounds[T comparable](x, y []T, b block.Block) block.Block {
	for b.X0 < b.X1 && b.Y0 < b.Y1 && x[b.X0] == y[b.Y0] {
		b.X0++
		b.Y0++
	}
	for b.X1 > b.X0 && b.Y1 > b.Y0 && x[b.X1-1] == y[b.Y1-1] {
		b.X1--
		b.Y1--
	}
	return b
}

func trimBoundsEq[T any](x, y []T, b block.Block, eq func(a, b T) bool) block.Block {
	for b.X0 < b.X1 && b.Y0 < b.Y1 && eq(x[b.X0], y[b.Y0]) {
		b.X0++
		b.Y0++
	}
	for b.X1 > b.X0 && b.Y1 > b.Y0 && eq(x[b.X1-1], y[b.Y1-1]) {
		b.X1--
		b.Y1--
	}
	return b
}
