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
	"hash/maphash"
	"slices"
	"strconv"
	"testing"

	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/fuzzprog"
	"znkr.io/diff/internal/rvecs"
)

// FuzzSolverCascade runs a fuzzprog bytecode program to generate slice pairs
// and verifies Diff, DiffHash, DiffFunc, and Diff[string].
func FuzzSolverCascade(f *testing.F) {
	// Dense high-edit region, short matching run, and long drift span.
	f.Add(fuzzprog.Build(
		fuzzprog.Dense(120, 32),
		fuzzprog.Shared(30, 64),
		fuzzprog.Drift(200, 15),
	))
	// Many identical blocks separated by single mismatches, then a dense
	// high-edit region.
	f.Add(fuzzprog.Build(
		fuzzprog.Blocks(38, 85),
		fuzzprog.Dense(80, 16),
	))
	// Wide-range unique integers with periodic mismatches, a shared block, and
	// a short drift span.
	f.Add(fuzzprog.Build(
		fuzzprog.Unique(200, 250),
		fuzzprog.Shared(90, 5),
		fuzzprog.Drift(1, 19),
	))
	// Small-alphabet dense high-edit region followed by a high-churn drift
	// span (small enough for exact DP verification).
	f.Add(fuzzprog.Build(
		fuzzprog.Dense(10, 3),
		fuzzprog.Drift(10, 3),
	))
	// Repetitive low-alphabet sequence, 1-vs-many span, and unique elements
	// with few edits.
	f.Add(fuzzprog.Build(
		fuzzprog.Repeat(80, 12),
		fuzzprog.Single(100, 1),
		fuzzprog.Unique(0, 40),
	))
	// Anchor-accepting input (> anchoringHeuristicMinInputLen) with dense
	// active regions separated by unique anchors.
	f.Add(fuzzprog.Build(
		fuzzprog.Dense(100, 16),
		fuzzprog.Shared(200, 0),
		fuzzprog.Dense(100, 16),
		fuzzprog.Shared(200, 0),
		fuzzprog.Dense(100, 16),
		fuzzprog.Shared(200, 0),
		fuzzprog.Dense(100, 16),
	))

	f.Fuzz(func(t *testing.T, prog []byte) {
		x, y := fuzzprog.RunInts(prog)

		// Run ModeMinimal when small enough to keep fuzz throughput high.
		runMinimal := uint64(len(x))*uint64(len(y)) <= 4_000_000
		var minEdits int
		if runMinimal {
			rxM, ryM := Diff(x, y, config.Diff{Mode: config.ModeMinimal})
			minEdits = verifyValidRvecs(t, "Diff/Minimal", x, y, rxM, ryM)
			rvecs.Release(&rxM, &ryM)

			if uint64(len(x))*uint64(len(y)) <= 40_000 {
				if want := dpEditDistance(x, y); minEdits != want {
					t.Fatalf("Diff/Minimal edits = %d, want exact DP %d (len %d,%d)", minEdits, want, len(x), len(y))
				}
			}
		}

		cfg := config.Diff{Mode: config.ModeDefault}
		{
			rx, ry := Diff(x, y, cfg)
			got := verifyValidRvecs(t, "Diff", x, y, rx, ry)
			rvecs.Release(&rx, &ry)
			if runMinimal && got < minEdits {
				t.Fatalf("mode %v produced fewer edits (%d) than Minimal (%d)!", cfg, got, minEdits)
			}

			rxH, ryH := DiffHash(x, y, intHasher{}, cfg)
			gotH := verifyValidRvecs(t, "DiffHash", x, y, rxH, ryH)
			rvecs.Release(&rxH, &ryH)
			if runMinimal && gotH < minEdits {
				t.Fatalf("DiffHash %v produced fewer edits (%d) than Minimal (%d)!", cfg, gotH, minEdits)
			}
			if runMinimal {
				rxHM, ryHM := DiffHash(x, y, collidingIntHasher{}, config.Diff{Mode: config.ModeMinimal})
				gotHM := verifyValidRvecs(t, "DiffHash/Minimal/Colliding", x, y, rxHM, ryHM)
				rvecs.Release(&rxHM, &ryHM)
				if gotHM != minEdits {
					t.Fatalf("DiffHash/Minimal/Colliding edits = %d, want %d", gotHM, minEdits)
				}
			}
		}

		// Also exercise DiffFunc (solverFunc + myersFunc +
		// blockmatch.AppendActiveFunc) on moderate inputs.
		if uint64(len(x))*uint64(len(y)) <= 16_000_000 {
			rxF, ryF := DiffFunc(x, y, func(a, b int) bool { return a == b }, config.Diff{Mode: config.ModeDefault})
			gotF := verifyValidRvecs(t, "DiffFunc/Default", x, y, rxF, ryF)
			rvecs.Release(&rxF, &ryF)
			if runMinimal && gotF < minEdits {
				t.Fatalf("DiffFunc/Default produced fewer edits (%d) than Minimal (%d)!", gotF, minEdits)
			}
			if runMinimal && uint64(len(x))*uint64(len(y)) <= 1_000_000 {
				rxFM, ryFM := DiffFunc(x, y, func(a, b int) bool { return a == b }, config.Diff{Mode: config.ModeMinimal})
				gotFM := verifyValidRvecs(t, "DiffFunc/Minimal", x, y, rxFM, ryFM)
				rvecs.Release(&rxFM, &ryFM)
				if gotFM != minEdits {
					t.Fatalf("DiffFunc/Minimal edits = %d, want %d", gotFM, minEdits)
				}
			}
		}

		// Also exercise []string fast paths (matchStrings) on compact inputs.
		if len(x)+len(y) <= 3000 {
			xs := make([]string, len(x))
			ys := make([]string, len(y))
			for i, v := range x {
				xs[i] = strconv.Itoa(v)
			}
			for i, v := range y {
				ys[i] = strconv.Itoa(v)
			}
			rxS, ryS := Diff(xs, ys, config.Diff{Mode: config.ModeDefault})
			gotS := verifyValidRvecs(t, "Diff[string]/Default", xs, ys, rxS, ryS)
			rvecs.Release(&rxS, &ryS)
			if runMinimal && gotS < minEdits {
				t.Fatalf("Diff[string]/Default produced fewer edits (%d) than Minimal (%d)!", gotS, minEdits)
			}
			if runMinimal {
				rxSM, rySM := Diff(xs, ys, config.Diff{Mode: config.ModeMinimal})
				gotSM := verifyValidRvecs(t, "Diff[string]/Minimal", xs, ys, rxSM, rySM)
				rvecs.Release(&rxSM, &rySM)
				if gotSM != minEdits {
					t.Fatalf("Diff[string]/Minimal edits = %d, want %d", gotSM, minEdits)
				}
			}
		}
	})
}

// FuzzBitLCS directly fuzzes bitLCS.split, bitLCS.splitStrip, and
// solverInt.solveBitLCS across word boundaries, singleton/repeated symbol
// mixes, parallel vs sequential execution, and W >= 8 anchor-bound tightening.
func FuzzBitLCS(f *testing.F) {
	// Seed 1: W == 1 small alphabet.
	f.Add([]byte("abacabadabacaba"), []byte("acabadabacabad"), uint8(0))
	// Seed 2: Exact 64/65 word boundary.
	f.Add(slices.Repeat([]byte("abcd"), 16), slices.Repeat([]byte("bcda"), 16), uint8(1))
	// Seed 3: Pure singletons / unique elements.
	f.Add([]byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"), []byte("ZYXWVUTSRQPONMLKJIHGFEDCBAzyxwvutsrqponmlkjihgfedcba9876543210"), uint8(2))
	// Seed 4: W >= 8 scaled input with anchor bound and 2-row fusion.
	f.Add([]byte("abcdefgh0123456789abcdefgh0123456789abcdefgh0123456789abcdefgh0123456789"), []byte("0123456789abcdefgh0123456789abcdefgh0123456789abcdefgh0123456789abcdefgh"), uint8(3))

	f.Fuzz(func(t *testing.T, xb, yb []byte, mode uint8) {
		if len(xb) == 0 || len(yb) == 0 {
			return
		}
		if len(xb) > 128 {
			xb = xb[:128]
		}
		if len(yb) > 128 {
			yb = yb[:128]
		}

		var x, y []int
		numIDs := 256
		switch mode & 3 {
		case 0: // Low alphabet (2..9) for dense 2-row fusion.
			alpha := 2 + int((mode>>2)&7)
			numIDs = alpha
			x = make([]int, len(xb))
			for i, c := range xb {
				x[i] = int(c) % alpha
			}
			y = make([]int, len(yb))
			for i, c := range yb {
				y[i] = int(c) % alpha
			}
		case 1: // Full byte alphabet.
			x = make([]int, len(xb))
			for i, c := range xb {
				x[i] = int(c)
			}
			y = make([]int, len(yb))
			for i, c := range yb {
				y[i] = int(c)
			}
		case 2: // Singleton-heavy mix (K small or 0).
			numIDs = 256 + len(xb) + len(yb)
			x = make([]int, len(xb))
			for i, c := range xb {
				if c&1 == 0 {
					x[i] = 256 + i
				} else {
					x[i] = int(c)
				}
			}
			y = make([]int, len(yb))
			for i, c := range yb {
				if c&1 == 0 && i < len(xb) {
					y[i] = 256 + (len(xb) - 1 - i)
				} else {
					y[i] = int(c)
				}
			}
		case 3: // Scaled up to exercise W >= 8 anchor bound, multi-word carries, and parallel split.
			const reps = 18
			numIDs = 256 + reps*len(xb)
			x = make([]int, 0, reps*len(xb))
			y = make([]int, 0, reps*len(yb))
			for r := range reps {
				for i, c := range xb {
					if i%9 == 0 {
						x = append(x, 256+r*len(xb)+i)
					} else {
						x = append(x, int(c^(byte(r)*31))%32)
					}
				}
				for i, c := range yb {
					if i%9 == 0 && i < len(xb) {
						y = append(y, 256+r*len(xb)+i)
					} else {
						y = append(y, int(c^(byte(r)*17))%32)
					}
				}
			}
		}

		// Verify dense split (seq and par) against strip split.
		sx, sy := x, y
		if len(sx) > len(sy) {
			sx, sy = sy, sx
		}
		var bSeq, bPar, bStrip bitLCS
		sSeq, fSeq, bwSeq := bSeq.split(numIDs, sx, sy, len(sx), false)
		sPar, fPar, bwPar := bPar.split(numIDs, sx, sy, len(sx), true)
		W := (len(sx) + 63) >> 6
		sStr, fStr, bwStr := bStrip.splitStrip(numIDs, sx, sy, W, W, W, false)
		for k, v := range bSeq.idMap {
			if v != 0 {
				t.Fatalf("bSeq.idMap[%d] = %d, want 0", k, v)
			}
		}
		for k, v := range bPar.idMap {
			if v != 0 {
				t.Fatalf("bPar.idMap[%d] = %d, want 0", k, v)
			}
		}
		bSeq.release()
		bPar.release()
		bStrip.release()

		lcs := fStr + bwStr
		if fSeq+bwSeq != lcs || fPar+bwPar != lcs {
			t.Fatalf("LCS mismatch: seq=%d par=%d strip=%d", fSeq+bwSeq, fPar+bwPar, lcs)
		}
		if lcs > 0 && lcs < len(sx) && (sSeq != sPar || fSeq != fPar || bwSeq != bwPar || sSeq != sStr || fSeq != fStr || bwSeq != bwStr) {
			t.Fatalf("split mismatch: seq=(%d,%d,%d) par=(%d,%d,%d) strip=(%d,%d,%d)",
				sSeq, fSeq, bwSeq, sPar, fPar, bwPar, sStr, fStr, bwStr)
		}

		// Also verify tight exact pBound (< len(sx)) and parallel banded splitStrip.
		tightP := len(sx) - lcs
		var bTight, bStripPar bitLCS
		sTight, fTight, bwTight := bTight.split(numIDs, sx, sy, tightP, true)
		yHalf := len(sy) / 2
		yRem := len(sy) - yHalf
		Wf := min(W, ((max(0, yHalf-1)+tightP)>>6)+1)
		Wb := min(W, ((max(0, yRem-1)+tightP)>>6)+1)
		sSP, fSP, bwSP := bStripPar.splitStrip(numIDs, sx, sy, W, Wf, Wb, true)
		bTight.release()
		bStripPar.release()
		if fTight+bwTight != lcs || fSP+bwSP != lcs {
			t.Fatalf("tight/banded LCS mismatch: tight=%d stripPar=%d want=%d", fTight+bwTight, fSP+bwSP, lcs)
		}
		if lcs > 0 && lcs < len(sx) && (sTight != sSeq || fTight != fSeq || bwTight != bwSeq || sSP != sSeq || fSP != fSeq || bwSP != bwSeq) {
			t.Fatalf("tight/banded split mismatch: tight=(%d,%d,%d) stripPar=(%d,%d,%d) seq=(%d,%d,%d)",
				sTight, fTight, bwTight, sSP, fSP, bwSP, sSeq, fSeq, bwSeq)
		}

		// Verify solveBitLCS end-to-end.
		s, blk := initTestSolverInt(x, y, numIDs)
		s.solveBitLCS(blk, min(blk.X1-blk.X0, blk.Y1-blk.Y0), true, true)
		gotEdits := verifyValidRvecs(t, "solveBitLCS", x, y, s.rx, s.ry)
		for k, v := range s.bitLCS.idMap {
			if v != 0 {
				t.Fatalf("solveBitLCS idMap[%d] = %d, want 0", k, v)
			}
		}
		rvecs.Release(&s.rx, &s.ry)
		s.release()

		wantEdits := len(x) + len(y) - 2*lcs
		if gotEdits != wantEdits {
			t.Fatalf("solveBitLCS edits = %d, want %d (len %d,%d)", gotEdits, wantEdits, len(x), len(y))
		}
		if uint64(len(x))*uint64(len(y)) <= 40_000 {
			if dp := dpEditDistance(x, y); gotEdits != dp {
				t.Fatalf("solveBitLCS edits = %d != dpEditDistance %d (len %d,%d)", gotEdits, dp, len(x), len(y))
			}
		}
	})
}

func verifyValidRvecs[T comparable](t *testing.T, label string, x, y []T, rx, ry rvecs.Vec) int {
	t.Helper()
	if rx.Len() != len(x)+1 || ry.Len() != len(y)+1 {
		t.Fatalf("%s: Vec len = (%d,%d), want (%d,%d)", label, rx.Len(), ry.Len(), len(x)+1, len(y)+1)
	}
	if rx.Get(len(x)) || ry.Get(len(y)) {
		t.Fatalf("%s: sentinel bit set at end of Vec", label)
	}
	del := rx.OnesCount()
	ins := ry.OnesCount()
	if len(x)-del != len(y)-ins {
		t.Fatalf("%s: matched count mismatch: len(x)-del=%d != len(y)-ins=%d", label, len(x)-del, len(y)-ins)
	}
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		i = rx.NextClear(i)
		j = ry.NextClear(j)
		if (i < len(x)) != (j < len(y)) {
			t.Fatalf("%s: match alignment desync at (%d/%d, %d/%d)", label, i, len(x), j, len(y))
		}
		if i < len(x) && x[i] != y[j] {
			t.Fatalf("%s: unmatched elements marked unchanged at (%d,%d): %v != %v", label, i, j, x[i], y[j])
		}
		i++
		j++
	}
	return del + ins
}

type intHasher struct{}

func (intHasher) Hash(h *maphash.Hash, v int) {
	var b [8]byte
	u := uint64(v)
	b[0], b[1], b[2], b[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	b[4], b[5], b[6], b[7] = byte(u>>32), byte(u>>40), byte(u>>48), byte(u>>56)
	h.Write(b[:])
}

func (intHasher) Equal(a, b int) bool { return a == b }

// collidingIntHasher maps all values into 4 hash buckets to stress idTable
// collision chains in DiffHash.
type collidingIntHasher struct{}

func (collidingIntHasher) Hash(h *maphash.Hash, v int) {
	h.WriteByte(byte(v & 3))
}

func (collidingIntHasher) Equal(a, b int) bool { return a == b }
