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
	"runtime"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/parallel"
	"znkr.io/diff/internal/rvecs"
)

const parallelBlockMinElems = 32768

// parallelSplit returns the split index in [1, len(bs)-1] that best balances
// element counts across bs[:split] and bs[split:], or 0 when bs has fewer than
// two blocks, fewer than minElems elements, or GOMAXPROCS <= 1.
func parallelSplit(bs []block.Block, minElems int) int {
	if len(bs) < 2 || runtime.GOMAXPROCS(0) <= 1 {
		return 0
	}
	total := 0
	for _, b := range bs {
		total += b.Size()
	}
	if total < minElems {
		return 0
	}
	half := total / 2
	sum := 0
	bestSplit := 1
	bestDiff := total + 1
	for i := range len(bs) - 1 {
		sum += bs[i].Size()
		d := sum - half
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			bestDiff = d
			bestSplit = i + 1
		}
	}
	return bestSplit
}

// blockSolver diffs a single trimmed active block into rx and ry.
// Implementations are small value types passed as type parameters to
// [solveBlocks] so the serial path does not allocate a closure.
type blockSolver interface {
	solveBlock(rx, ry rvecs.Vec, b block.Block)
}

// solveBlocks calls s.solveBlock for each block in bs and merges the results
// into rx and ry. When bs has at least two blocks totaling at least minElems
// elements, it splits bs across two goroutines. s.solveBlock must be safe for
// concurrent calls and must only set bits within [b.X0, b.X1) of rx and
// [b.Y0, b.Y1) of ry.
func solveBlocks[S blockSolver](rx, ry rvecs.Vec, s S, bs []block.Block, minElems int) {
	if split := parallelSplit(bs, minElems); split > 0 {
		solveBlocksParallel(rx, ry, s, bs, split)
		return
	}
	for _, b := range bs {
		s.solveBlock(rx, ry, b)
	}
}

// solveBlocksParallel runs the two-goroutine slow path of [solveBlocks].
//
// Outlined via go:noinline so [solveBlocks] stays inlineable and the heap
// allocations for wg and the goroutine closure occur only on the parallel path.
//
//go:noinline
func solveBlocksParallel[S blockSolver](rx, ry rvecs.Vec, s S, bs []block.Block, split int) {
	// Cap parallelism at two goroutines to limit dispatch and scratch-pool
	// overhead and leave headroom for concurrent callers and parallel Bit-LCS.
	// Copy bs[split:] so callers' stack-allocated block buffers do not escape.
	right := make([]block.Block, len(bs)-split)
	copy(right, bs[split:])
	rxR, ryR := rvecs.Make(rx.Len()-1, ry.Len()-1)
	defer rvecs.Release(&rxR, &ryR)
	parallel.Run(
		func() {
			for _, b := range bs[:split] {
				s.solveBlock(rx, ry, b)
			}
		},
		func() {
			for _, b := range right {
				s.solveBlock(rxR, ryR, b)
			}
		},
	)
	for _, b := range right {
		rx.OrRange(rxR, b.X0, b.X1)
		ry.OrRange(ryR, b.Y0, b.Y1)
	}
}
