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

package diff_test

import (
	"hash/maphash"
	"slices"
	"testing"

	"znkr.io/diff"
)

func FuzzDiffAPIs(f *testing.F) {
	f.Add([]byte("ABCABBA"), []byte("CBABAC"), uint8(3))
	f.Add([]byte(""), []byte("xyz"), uint8(0))
	f.Add(slices.Repeat([]byte("abcd"), 90), slices.Repeat([]byte("abce"), 90), uint8(2))

	f.Fuzz(func(t *testing.T, x, y []byte, cfgByte uint8) {
		ctx := int(cfgByte % 7)
		eq := func(a, b byte) bool { return a == b }

		dMinE := verifyEdits(t, x, y, 0, 0, diff.Edits(x, y, diff.Minimal()))
		dMinH := verifyHunks(t, x, y, diff.Hunks(x, y, diff.Minimal(), diff.Context(ctx)), ctx)
		if dMinE != dMinH {
			t.Fatalf("Minimal Edits (%d) != Minimal Hunks (%d)", dMinE, dMinH)
		}

		dE := verifyEdits(t, x, y, 0, 0, diff.Edits(x, y))
		dH := verifyHunks(t, x, y, diff.Hunks(x, y, diff.Context(ctx)), ctx)
		if dE != dH {
			t.Fatalf("Edits (%d) != Hunks (%d)", dE, dH)
		}
		if dE < dMinE {
			t.Fatalf("heuristic edits (%d) < Minimal (%d)", dE, dMinE)
		}

		dEH := verifyEdits(t, x, y, 0, 0, diff.EditsHash(x, y, byteHasher{}))
		dHH := verifyHunks(t, x, y, diff.HunksHash(x, y, byteHasher{}, diff.Context(ctx)), ctx)
		if dEH != dHH || dEH < dMinE {
			t.Fatalf("Hash mismatch: dEH=%d dHH=%d min=%d", dEH, dHH, dMinE)
		}
		if dEHM := verifyEdits(t, x, y, 0, 0, diff.EditsHash(x, y, byteHasher{}, diff.Minimal())); dEHM != dMinE {
			t.Fatalf("EditsHash/Minimal (%d) != Minimal (%d)", dEHM, dMinE)
		}

		dEF := verifyEdits(t, x, y, 0, 0, diff.EditsFunc(x, y, eq))
		dHF := verifyHunks(t, x, y, diff.HunksFunc(x, y, eq, diff.Context(ctx)), ctx)
		if dEF != dHF || dEF < dMinE {
			t.Fatalf("Func mismatch: dEF=%d dHF=%d min=%d", dEF, dHF, dMinE)
		}
		if dEFM := verifyEdits(t, x, y, 0, 0, diff.EditsFunc(x, y, eq, diff.Minimal())); dEFM != dMinE {
			t.Fatalf("EditsFunc/Minimal (%d) != Minimal (%d)", dEFM, dMinE)
		}
	})
}

func verifyEdits[T comparable](t *testing.T, x, y []T, baseX, baseY int, es []diff.Edit[T]) int {
	t.Helper()
	if len(x) == 0 && len(y) == 0 {
		if len(es) != 0 {
			t.Fatalf("expected empty edits for empty inputs, got %d", len(es))
		}
		return 0
	}
	var rx, ry []T
	var zero T
	px, py, d := 0, 0, 0
	for _, e := range es {
		switch e.Op {
		case diff.Match:
			if px >= len(x) || py >= len(y) || e.PosX != baseX+px || e.PosY != baseY+py || e.X != x[px] || e.Y != y[py] || e.X != e.Y {
				t.Fatalf("bad Match edit %+v at (%d,%d)", e, baseX+px, baseY+py)
			}
			rx = append(rx, e.X)
			ry = append(ry, e.Y)
			px++
			py++
		case diff.Delete:
			if px >= len(x) || e.PosX != baseX+px || e.PosY != -1 || e.X != x[px] || e.Y != zero {
				t.Fatalf("bad Delete edit %+v at (%d,%d)", e, baseX+px, baseY+py)
			}
			rx = append(rx, e.X)
			px++
			d++
		case diff.Insert:
			if py >= len(y) || e.PosX != -1 || e.PosY != baseY+py || e.Y != y[py] || e.X != zero {
				t.Fatalf("bad Insert edit %+v at (%d,%d)", e, baseX+px, baseY+py)
			}
			ry = append(ry, e.Y)
			py++
			d++
		default:
			t.Fatalf("unknown op %v", e.Op)
		}
	}
	if !slices.Equal(rx, x) || !slices.Equal(ry, y) {
		t.Fatalf("edits failed to reconstruct x/y")
	}
	return d
}

func verifyHunks[T comparable](t *testing.T, x, y []T, hs []diff.Hunk[T], ctx int) int {
	t.Helper()
	var out []T
	cx, cy, d := 0, 0, 0
	for hi, h := range hs {
		if h.PosX < cx || h.PosY < cy || h.EndX < h.PosX || h.EndY < h.PosY || h.EndX > len(x) || h.EndY > len(y) {
			t.Fatalf("hunk %d out of bounds: %+v (prev %d,%d)", hi, h, cx, cy)
		}
		if h.PosX-cx != h.PosY-cy {
			t.Fatalf("hunk %d gap mismatch: dx=%d dy=%d", hi, h.PosX-cx, h.PosY-cy)
		}
		if !slices.Equal(x[cx:h.PosX], y[cy:h.PosY]) {
			t.Fatalf("hunk %d skipped gap not equal", hi)
		}
		out = append(out, x[cx:h.PosX]...)
		hd := verifyEdits(t, x[h.PosX:h.EndX], y[h.PosY:h.EndY], h.PosX, h.PosY, h.Edits)
		if hd == 0 {
			t.Fatalf("hunk %d has 0 changes", hi)
		}
		leadMatch, trailMatch := 0, 0
		seenChange := false
		for _, e := range h.Edits {
			switch e.Op {
			case diff.Match:
				out = append(out, e.Y)
				if !seenChange {
					leadMatch++
				}
				trailMatch++
			case diff.Delete:
				seenChange = true
				trailMatch = 0
				d++
			case diff.Insert:
				out = append(out, e.Y)
				seenChange = true
				trailMatch = 0
				d++
			}
		}
		if leadMatch > ctx || trailMatch > ctx {
			t.Fatalf("hunk %d exceeded context %d: lead=%d trail=%d", hi, ctx, leadMatch, trailMatch)
		}
		cx, cy = h.EndX, h.EndY
	}
	if len(x)-cx != len(y)-cy || !slices.Equal(x[cx:], y[cy:]) {
		t.Fatalf("trailing unchanged suffix mismatch")
	}
	out = append(out, x[cx:]...)
	if !slices.Equal(out, y) {
		t.Fatalf("hunks failed to patch x into y")
	}
	return d
}

type byteHasher struct{}

func (byteHasher) Hash(h *maphash.Hash, b byte) { h.WriteByte(b) }
func (byteHasher) Equal(a, b byte) bool         { return a == b }
