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

package textdiff

import (
	"bytes"
	"fmt"
	"math"

	"znkr.io/diff"
	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/mem"
)

// ApplyOption configures [ApplyHunks]. No options are defined yet; the type is
// provided for forward compatibility so options can be added without changing
// the signature of [ApplyHunks].
type ApplyOption = config.ApplyOption

// ApplyHunks applies hunks to x at their exact line positions and returns the
// resulting text.
//
// Hunks must be ordered by LineNoX and must not overlap. Each hunk's Match and
// Delete edits must match the corresponding lines of x. ApplyHunks returns an
// error if any hunk is out of bounds, overlaps a previous hunk, does not match
// x, or has edits inconsistent with its range.
//
// When T is []byte, the returned slice does not alias x.
func ApplyHunks[T string | []byte](x T, hunks []Hunk[T], opts ...ApplyOption) (T, error) {
	_ = config.FromApplyOptions(opts)
	if len(hunks) == 0 {
		if b, ok := any(x).([]byte); ok {
			return T(bytes.Clone(b)), nil
		}
		return x, nil
	}

	var zero T
	xs := mem.Of(x)
	xl := lines.SplitOne(x)
	defer xl.Release()

	pos := 0
	outLen := len(xs)
	for i, h := range hunks {
		if h.LineNoX < pos || h.LineNoX > h.EndLineNoX || h.EndLineNoX > xl.Len() {
			return zero, fmt.Errorf("hunk %d: range [%d, %d) invalid for %d lines at line %d", i+1, h.LineNoX+1, h.EndLineNoX+1, xl.Len(), pos+1)
		}
		px := h.LineNoX
		for _, e := range h.Edits {
			switch e.Op {
			case diff.Match, diff.Delete:
				if px >= h.EndLineNoX {
					return zero, fmt.Errorf("hunk %d: edits exceed range [%d, %d)", i+1, h.LineNoX+1, h.EndLineNoX+1)
				}
				if xl.Line(px) != mem.Of(e.Line) {
					return zero, fmt.Errorf("hunk %d: line %d is %q, hunk has %q", i+1, px+1, xl.Line(px), e.Line)
				}
				if e.Op == diff.Delete {
					outLen -= len(e.Line)
				}
				px++
			case diff.Insert:
				if len(e.Line) > math.MaxInt-outLen {
					return zero, fmt.Errorf("hunk %d: output length overflows int", i+1)
				}
				outLen += len(e.Line)
			default:
				return zero, fmt.Errorf("hunk %d: unknown edit op %d", i+1, e.Op)
			}
		}
		if px != h.EndLineNoX {
			return zero, fmt.Errorf("hunk %d: edits cover %d lines, expected %d", i+1, px-h.LineNoX, h.EndLineNoX-h.LineNoX)
		}
		pos = h.EndLineNoX
	}

	out := make([]byte, 0, outLen)
	pos = 0
	for _, h := range hunks {
		if pos < h.LineNoX {
			_, off := xl.Offsets(pos, h.LineNoX)
			out = append(out, xs[off[0]:off[len(off)-1]]...)
		}
		for _, e := range h.Edits {
			if e.Op != diff.Delete {
				out = append(out, e.Line...)
			}
		}
		pos = h.EndLineNoX
	}
	if pos < xl.Len() {
		_, off := xl.Offsets(pos, xl.Len())
		out = append(out, xs[off[0]:]...)
	}
	return mem.Own[T](out), nil
}
