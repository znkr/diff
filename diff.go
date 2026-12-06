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

package diff

import (
	"hash/maphash"

	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/impl"
	"znkr.io/diff/internal/rvecs"
)

// Op describes an edit operation.
//
//go:generate go tool golang.org/x/tools/cmd/stringer -type=Op
type Op int

const (
	Match  Op = iota // Two elements match
	Delete           // A deletion of an element from x
	Insert           // An insertion of an element from y
)

// Edit describes a single edit of a diff.
//
//   - For Match, both X and Y contain the matching element. PosX and PosY
//     contain their respective positions in the input.
//   - For Delete, X contains the deleted element and Y is unset (zero value).
//     PosX contains its position in the input and PosY is -1.
//   - For Insert, Y contains the inserted element and X is unset (zero value).
//     PosY contains its position in the input and PosX is -1.
type Edit[T any] struct {
	Op         Op
	PosX, PosY int
	X, Y       T
}

// Hunk describes a sequence of consecutive edits.
type Hunk[T any] struct {
	PosX, EndX int       // Start and end position in x.
	PosY, EndY int       // Start and end position in y.
	Edits      []Edit[T] // Edits to transform x[PosX:EndX] to y[PosY:EndY]
}

// Hunks compares the contents of x and y and returns the changes necessary to
// convert from one to the other.
//
// The output is a sequence of hunks. A hunk represents a contiguous block of
// changes (insertions and deletions) along with some surrounding context. The
// amount of context can be configured using [Context].
//
// If x and y are identical, the output has length zero.
//
// The following options are supported: [Context], [Minimal]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func Hunks[T comparable](x, y []T, opts ...Option) []Hunk[T] {
	cfg := config.FromDiffOptions(opts, config.Context|config.Minimal|config.Fast)
	rx, ry := impl.Diff(x, y, cfg)
	defer rvecs.Release(&rx, &ry)
	return hunks(x, y, rx, ry, cfg.Context)
}

// HunksFunc compares the contents of x and y using the provided equality
// comparison and returns the changes necessary to convert from one to the
// other.
//
// The output is a sequence of hunks that each describe a number of consecutive
// edits. Hunks include a number of matching elements before the first and after
// the last change. The number of elements can be configured using [Context].
//
// If x and y are identical, the output has length zero.
//
// The equality function eq must be non-nil and symmetric (eq(a, b) == eq(b, a)).
//
// The following options are supported: [Context], [Minimal]
//
// Note that this function has generally worse performance than [Hunks] for
// diffs with many changes. Use [HunksHash] if the elements can be hashed.
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func HunksFunc[T any](x, y []T, eq func(a, b T) bool, opts ...Option) []Hunk[T] {
	cfg := config.FromDiffOptions(opts, config.Context|config.Minimal)
	rx, ry := impl.DiffFunc(x, y, eq, cfg)
	defer rvecs.Release(&rx, &ry)
	return hunks(x, y, rx, ry, cfg.Context)
}

// HunksHash compares the contents of x and y using h to compare and hash
// elements and returns the changes necessary to convert from one to the other.
//
// The output is a sequence of hunks that each describe a number of consecutive
// edits. Hunks include a number of matching elements before the first and after
// the last change. The number of elements can be configured using [Context].
//
// If x and y are identical, the output has length zero.
//
// The hasher h must be non-nil.
//
// The following options are supported: [Context], [Minimal]
//
// HunksHash uses the algorithm of [Hunks], but it hashes and compares elements
// through h, which makes it about 40% slower than [Hunks]. Use [Hunks] for a
// comparable T whose elements are equal if they are ==. Use HunksHash instead
// of [HunksFunc] if the elements can be hashed.
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func HunksHash[T any](x, y []T, h maphash.Hasher[T], opts ...Option) []Hunk[T] {
	cfg := config.FromDiffOptions(opts, config.Context|config.Minimal|config.Fast)
	rx, ry := impl.DiffHash(x, y, h, cfg)
	defer rvecs.Release(&rx, &ry)
	return hunks(x, y, rx, ry, cfg.Context)
}

func hunks[T any](x, y []T, rx, ry rvecs.Vec, context int) []Hunk[T] {
	var buf [16]rvecs.Hunk
	hs := rvecs.AppendHunks(buf[:0], rx, ry, context)
	if len(hs) == 0 {
		return nil
	}
	nedits := 0
	for _, hunk := range hs {
		nedits += hunk.Edits
	}

	eout := make([]Edit[T], nedits)
	hout := make([]Hunk[T], len(hs))
	ei := 0
	for hi, hunk := range hs {
		eStart := ei
		ei = fillEdits(eout, ei, rx, ry, x, y, hunk.Block)
		hout[hi] = Hunk[T]{
			PosX:  hunk.X0,
			EndX:  hunk.X1,
			PosY:  hunk.Y0,
			EndY:  hunk.Y1,
			Edits: eout[eStart:ei:ei],
		}
	}
	return hout
}

// Edits compares the contents of x and y and returns the changes necessary to
// convert from one to the other.
//
// Edits returns one edit for every element in the input slices. If x and y are
// identical, the output will consist of a match edit for every input element.
//
// The following option is supported: [Minimal]
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func Edits[T comparable](x, y []T, opts ...Option) []Edit[T] {
	cfg := config.FromDiffOptions(opts, config.Minimal|config.Fast)
	rx, ry := impl.Diff(x, y, cfg)
	defer rvecs.Release(&rx, &ry)
	return edits(x, y, rx, ry)
}

// EditsFunc compares the contents of x and y using the provided equality
// comparison and returns the changes necessary to convert from one to the
// other.
//
// EditsFunc returns edits for every element in the input. If both x and y are
// identical, the output will consist of a match edit for every input element.
//
// The equality function eq must be non-nil and symmetric (eq(a, b) == eq(b, a)).
//
// The following option is supported: [Minimal]
//
// Note that this function has generally worse performance than [Edits] for
// diffs with many changes. Use [EditsHash] if the elements can be hashed.
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func EditsFunc[T any](x, y []T, eq func(a, b T) bool, opts ...Option) []Edit[T] {
	cfg := config.FromDiffOptions(opts, config.Minimal)
	rx, ry := impl.DiffFunc(x, y, eq, cfg)
	defer rvecs.Release(&rx, &ry)
	return edits(x, y, rx, ry)
}

// EditsHash compares the contents of x and y using h to compare and hash
// elements and returns the changes necessary to convert from one to the other.
//
// EditsHash returns edits for every element in the input. If both x and y are
// identical, the output will consist of a match edit for every input element.
//
// The hasher h must be non-nil.
//
// The following option is supported: [Minimal]
//
// EditsHash uses the algorithm of [Edits], but it hashes and compares elements
// through h, which makes it about 40% slower than [Edits]. Use [Edits] for a
// comparable T whose elements are equal if they are ==. Use EditsHash instead
// of [EditsFunc] if the elements can be hashed.
//
// Important: The output is not guaranteed to be stable and may change with
// minor version upgrades. DO NOT rely on the output being stable.
func EditsHash[T any](x, y []T, h maphash.Hasher[T], opts ...Option) []Edit[T] {
	cfg := config.FromDiffOptions(opts, config.Minimal|config.Fast)
	rx, ry := impl.DiffHash(x, y, h, cfg)
	defer rvecs.Release(&rx, &ry)
	return edits(x, y, rx, ry)
}

func edits[T any](x, y []T, rx, ry rvecs.Vec) []Edit[T] {
	nedits := rvecs.EditsLen(rx, ry)
	if nedits == 0 {
		return nil
	}
	eout := make([]Edit[T], nedits)
	fillEdits(eout, 0, rx, ry, x, y, block.Make(0, 0, len(x), len(y)))
	return eout
}

func fillEdits[T any](eout []Edit[T], ei int, rx, ry rvecs.Vec, x, y []T, b block.Block) int {
	for c := rvecs.NewCursor(b); c.Step(rx, ry); {
		for s := c.S0; s < c.S1; s++ {
			eout[ei] = Edit[T]{Op: Delete, X: x[s], PosX: s, PosY: -1}
			ei++
		}
		for t := c.T0; t < c.T1; t++ {
			eout[ei] = Edit[T]{Op: Insert, Y: y[t], PosX: -1, PosY: t}
			ei++
		}
		for k := range c.MK {
			s, t := c.MS+k, c.MT+k
			eout[ei] = Edit[T]{Op: Match, X: x[s], Y: y[t], PosX: s, PosY: t}
			ei++
		}
	}
	return ei
}
