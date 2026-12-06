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
	"flag"
	"hash/maphash"
	"os"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/rvecs"
)

type intHasher struct{}

func (intHasher) Hash(h *maphash.Hash, v int) {
	var b [8]byte
	u := uint64(v)
	b[0], b[1], b[2], b[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	b[4], b[5], b[6], b[7] = byte(u>>32), byte(u>>40), byte(u>>48), byte(u>>56)
	h.Write(b[:])
}

func (intHasher) Equal(a, b int) bool { return a == b }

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

// FuzzSolverCascade decodes a compact bytecode program into multi-regime slice
// diffs exercising Myers, Bidirectional Myers-Wu, GOOD_DIAGONAL, TOO_EXPENSIVE,
// Bit-Parallel LCS (dense + strip + 2-core + sibling Myers workspace handoff),
// Patience anchoring, compact vs hash idTable, and slice interior block skipping.
func FuzzSolverCascade(f *testing.F) {
	// Seed 1: Bit-LCS left child + good diagonal + asymmetric Wu right sibling (Bug #2 pattern!).
	f.Add([]byte{1, 120, 32, 2, 30, 0, 3, 200, 15})
	// Seed 2: >35 skipped slice blocks + overlapping/disjoint parallel block splits.
	f.Add([]byte{4, 38, 70, 1, 80, 16})
	// Seed 3: High-cardinality Bit-LCS strip fallback + wide integer IDs + anchors.
	f.Add([]byte{5, 200, 250, 0, 90, 5, 3, 1, 200})
	// Seed 4: Small exact DP verification across tricky asymmetric/repetitive inputs.
	f.Add([]byte{1, 40, 3, 3, 30, 2})

	f.Fuzz(func(t *testing.T, prog []byte) {
		if len(prog) > 72 {
			prog = prog[:72]
		}
		var x, y []int
		state := uint32(0x9e3779b9)
		nextRand := func() uint32 {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			return state
		}

		wideOffset := 0
		for i := 0; i+2 < len(prog) && len(x) < 16000 && len(y) < 16000; i += 3 {
			op, a, b := prog[i]%6, int(prog[i+1]), int(prog[i+2])
			state ^= uint32(prog[i])<<16 | uint32(prog[i+1])<<8 | uint32(prog[i+2])
			switch op {
			case 0: // Shared identical block (1..300 elems, triggers slice block skipping >=64)
				n := 1 + a + (b & 63)
				for range n {
					v := wideOffset + int(nextRand()%256)
					x = append(x, v)
					y = append(y, v)
				}
			case 1: // Dense high-edit region (triggers Myers/Wu -> Bit-LCS crossover)
				n := 16 + a*6
				alpha := max(2, 2+(b%128))
				for k := range n {
					v := wideOffset + int(nextRand()%uint32(alpha))
					x = append(x, v)
					if int(nextRand()%4) == 0 || k%5 == 0 {
						y = append(y, wideOffset+int(nextRand()%uint32(alpha)))
					} else {
						y = append(y, v)
					}
				}
			case 2: // Good diagonal (1..50 matching elements)
				n := 1 + (a % 50)
				for range n {
					v := wideOffset + int(nextRand()%64)
					x = append(x, v)
					y = append(y, v)
				}
			case 3: // Asymmetric / single-element / random-drift span (triggers splitWu & markSingleIndexed)
				if a == 0 {
					x = append(x, wideOffset+b)
					for range 1 + (b % 80) {
						y = append(y, wideOffset+int(nextRand()%32))
					}
				} else if b == 0 {
					for range 1 + (a % 80) {
						x = append(x, wideOffset+int(nextRand()%32))
					}
					y = append(y, wideOffset+a)
				} else {
					n := 20 + a*8
					mod := max(3, b%20)
					for range n {
						v := wideOffset + int(nextRand()%64)
						r := int(nextRand()) % mod
						if r == 0 {
							x = append(x, v)
						} else if r == 1 {
							x = append(x, v)
							y = append(y, v, wideOffset+int(nextRand()%64))
						} else {
							x = append(x, v)
							y = append(y, v)
						}
					}
				}
			case 4: // Many repeated shared blocks (>33 active + >4096 parallel block threshold)
				cnt := 1 + (a % 42)
				blkLen := 65 + (b % 40)
				for k := range cnt {
					if len(x) > 14000 {
						break
					}
					x = append(x, -1000-k)
					y = append(y, -2000-k)
					for j := range blkLen {
						v := 10000 + k*256 + j
						x = append(x, v)
						y = append(y, v)
					}
				}
			case 5: // Wide integer values (>65536 span -> bypasses preprocessIntsCompact into idTable) + unique anchors
				wideOffset = (a + 1) * 100_000
				n := 1 + b*4
				for k := range n {
					u := wideOffset + 50_000 + k
					x = append(x, u)
					if k%7 != 0 {
						y = append(y, u)
					} else {
						y = append(y, u+999_999)
					}
				}
			}
		}

		modes := []config.Config{
			{Mode: config.ModeDefault},
			{Mode: config.ModeDefault, ForceAnchoringHeuristic: true},
			{Mode: config.ModeFast},
		}
		// Run ModeMinimal when small enough to keep fuzz throughput high.
		runMinimal := uint64(len(x))*uint64(len(y)) <= 4_000_000
		var minEdits int
		if runMinimal {
			rxM, ryM := Diff(x, y, config.Config{Mode: config.ModeMinimal})
			minEdits = verifyValidRvecs(t, "Diff/Minimal", x, y, rxM, ryM)
			rvecs.Release(rxM, ryM)

			if uint64(len(x))*uint64(len(y)) <= 40_000 {
				if want := dpEditDistance(x, y); minEdits != want {
					t.Fatalf("Diff/Minimal edits = %d, want exact DP %d (len %d,%d)", minEdits, want, len(x), len(y))
				}
			}
		}

		for _, cfg := range modes {
			rx, ry := Diff(x, y, cfg)
			got := verifyValidRvecs(t, "Diff", x, y, rx, ry)
			rvecs.Release(rx, ry)
			if runMinimal && got < minEdits {
				t.Fatalf("mode %v produced fewer edits (%d) than Minimal (%d)!", cfg, got, minEdits)
			}

			rxH, ryH := DiffHash(x, y, intHasher{}, cfg)
			gotH := verifyValidRvecs(t, "DiffHash", x, y, rxH, ryH)
			rvecs.Release(rxH, ryH)
			if runMinimal && gotH < minEdits {
				t.Fatalf("DiffHash %v produced fewer edits (%d) than Minimal (%d)!", cfg, gotH, minEdits)
			}
		}

		// Also exercise DiffFunc (solverFunc + myersFunc + findSliceActiveEq) when moderate size.
		if uint64(len(x))*uint64(len(y)) <= 16_000_000 {
			rxF, ryF := DiffFunc(x, y, func(a, b int) bool { return a == b }, config.Config{Mode: config.ModeDefault})
			gotF := verifyValidRvecs(t, "DiffFunc/Default", x, y, rxF, ryF)
			rvecs.Release(rxF, ryF)
			if runMinimal && gotF < minEdits {
				t.Fatalf("DiffFunc/Default produced fewer edits (%d) than Minimal (%d)!", gotF, minEdits)
			}
		}

		// Also exercise []string fast paths (equalContig64, matchStrings, commonStringPrefix/Suffix) on compact inputs.
		if len(x)+len(y) <= 3000 {
			xs := make([]string, len(x))
			ys := make([]string, len(y))
			for i, v := range x {
				xs[i] = strconv.Itoa(v)
			}
			for i, v := range y {
				ys[i] = strconv.Itoa(v)
			}
			rxS, ryS := Diff(xs, ys, config.Config{Mode: config.ModeDefault})
			verifyValidRvecs(t, "Diff[string]", xs, ys, rxS, ryS)
			rvecs.Release(rxS, ryS)
		}
	})
}

func implFuzzing() bool {
	if f := flag.Lookup("test.fuzz"); f != nil && f.Value.String() != "" {
		return true
	}
	if f := flag.Lookup("test.fuzzworker"); f != nil && f.Value.String() == "true" {
		return true
	}
	return false
}

func implPerfCheckEnabled() bool {
	return os.Getenv("DIFF_PERF_CHECK") == "1" || implFuzzing()
}

func confirmSolverSlower(cand, ref func(), ratio float64, minDelta time.Duration) (time.Duration, time.Duration, bool) {
	t0 := time.Now()
	cand()
	dc := time.Since(t0)
	if dc < minDelta {
		return dc, 0, false
	}
	t1 := time.Now()
	ref()
	dr := time.Since(t1)
	if float64(dc) <= ratio*float64(dr) || dc-dr < minDelta {
		return dc, dr, false
	}

	cand()
	ref()
	runtime.GC()
	const rounds = 9
	var cTimes, rTimes [rounds]time.Duration
	wins := 0
	for r := range rounds {
		if r&1 == 0 {
			s0 := time.Now()
			cand()
			cTimes[r] = time.Since(s0)
			s1 := time.Now()
			ref()
			rTimes[r] = time.Since(s1)
		} else {
			s1 := time.Now()
			ref()
			rTimes[r] = time.Since(s1)
			s0 := time.Now()
			cand()
			cTimes[r] = time.Since(s0)
		}
		if cTimes[r] > rTimes[r] {
			wins++
		}
	}
	slices.Sort(cTimes[:])
	slices.Sort(rTimes[:])
	cMed, rMed := cTimes[rounds/2], rTimes[rounds/2]
	return cMed, rMed, wins >= 7 && float64(cMed) > ratio*float64(rMed) && cMed-rMed >= minDelta
}

// FuzzSolverPerfRegressions uses a two-stage 9-round ABBA timing oracle to hunt
// for algorithmic performance inversions across modes (Fast slower than Default,
// Default slower than Minimal) and superlinear solver cliffs.
func FuzzSolverPerfRegressions(f *testing.F) {
	f.Add([]byte{0, 120, 40, 1, 200, 1, 0, 120, 40}, uint8(0))
	f.Add([]byte{3, 180, 12, 4, 80, 3}, uint8(1))
	f.Add([]byte{2, 150, 24, 5, 100, 20}, uint8(2))
	f.Add([]byte{6, 30, 50, 1, 150, 0}, uint8(3))
	f.Add([]byte("\x02\x05\x18AZ0"), uint8(2))
	f.Add([]byte("C00Aa1"), uint8(2))
	f.Add([]byte("C00YZ0"), uint8(2))

	f.Fuzz(func(t *testing.T, prog []byte, variant uint8) {
		if len(prog) > 72 {
			prog = prog[:72]
		}
		var x, y []int
		state := uint32(0x85ebca6b)
		nextRand := func() uint32 {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			return state
		}

		seq := 1000
		for i := 0; i+2 < len(prog) && len(x) < 20_000 && len(y) < 20_000; i += 3 {
			op, a, b := prog[i]%7, int(prog[i+1]), int(prog[i+2])
			state ^= uint32(prog[i])<<16 | uint32(prog[i+1])<<8 | uint32(prog[i+2])
			switch op {
			case 0: // Shared interior block (64..380 elems)
				n := 64 + a + (b & 63)
				for k := range n {
					v := seq + k
					x = append(x, v)
					y = append(y, v)
				}
				seq += n
			case 1: // 1xK or Kx1 single-element asymmetric block
				kLen := 4 + a*2
				if b&1 == 0 {
					x = append(x, seq)
					for k := range kLen {
						y = append(y, seq+10+k)
					}
				} else {
					for k := range kLen {
						x = append(x, seq+10+k)
					}
					y = append(y, seq)
				}
				seq += kLen + 20
			case 2: // Dense high-edit block (Myers/Wu -> Bit-LCS crossover)
				n := 32 + a*6
				alpha := 2 + (b % 96)
				for k := range n {
					v := int(nextRand() % uint32(alpha))
					x = append(x, v)
					if k%4 == 0 || int(nextRand()%5) == 0 {
						y = append(y, int(nextRand()%uint32(alpha)))
					} else {
						y = append(y, v)
					}
				}
			case 3: // Repetitive 0-anchor log with periodic matches
				n := 64 + a*10
				alpha := 4 + (b % 32)
				for k := range n {
					v := (k + int(nextRand()%2)) % alpha
					x = append(x, v)
					if k%31 == 0 {
						y = append(y, (v+1)%alpha)
					} else {
						y = append(y, v)
					}
				}
			case 4: // Small/medium unique-anchor block with few edits
				n := 20 + a*4
				for k := range n {
					v := seq + k
					x = append(x, v)
					if k == n/3 || k == (2*n)/3 {
						y = append(y, v+500_000)
					} else {
						y = append(y, v)
					}
				}
				seq += n + 10
			case 5: // Asymmetric drift (|N-M| >= 16 -> splitWu)
				n := 40 + a*8
				for k := range n {
					v := seq + int(nextRand()%128)
					x = append(x, v)
					if k%5 != 0 {
						y = append(y, v)
					}
				}
				seq += 200
			case 6: // Sub-threshold runs (<64 matching elems) separated by 1 mismatch
				cnt := 1 + (a % 30)
				runLen := 10 + (b % 52)
				for k := range cnt {
					if len(x) > 18_000 {
						break
					}
					x = append(x, -100-k)
					y = append(y, -500-k)
					for j := range runLen {
						v := seq + j
						x = append(x, v)
						y = append(y, v)
					}
					seq += runLen + 1
				}
			}
		}

		// Variant 0: []int, Variant 1: wide []int (>65536 span -> idTable), Variant 2+: []string
		useStrings := variant%3 == 2 && len(x)+len(y) <= 12_000
		if variant%3 == 1 && len(x) > 0 {
			x[0] += 200_000
		}

		if useStrings {
			xs := make([]string, len(x))
			ys := make([]string, len(y))
			for i, v := range x {
				xs[i] = "line_" + strconv.Itoa(v)
			}
			for i, v := range y {
				ys[i] = "line_" + strconv.Itoa(v)
			}
			rxD, ryD := Diff(xs, ys, config.Config{Mode: config.ModeDefault})
			verifyValidRvecs(t, "Default[string]", xs, ys, rxD, ryD)
			rvecs.Release(rxD, ryD)
			rxF, ryF := Diff(xs, ys, config.Config{Mode: config.ModeFast})
			verifyValidRvecs(t, "Fast[string]", xs, ys, rxF, ryF)
			rvecs.Release(rxF, ryF)

			if !implPerfCheckEnabled() {
				return
			}
			runDef := func() {
				rx, ry := Diff(xs, ys, config.Config{Mode: config.ModeDefault})
				rvecs.Release(rx, ry)
			}
			runFast := func() {
				rx, ry := Diff(xs, ys, config.Config{Mode: config.ModeFast})
				rvecs.Release(rx, ry)
			}
			if os.Getenv("DIFF_FUZZ_SKIP_FAST_REGR") != "1" {
				if cMed, rMed, bad := confirmSolverSlower(runFast, runDef, 1.50, 80*time.Microsecond); bad {
					t.Fatalf("Diff[string] ModeFast slower than ModeDefault: fast=%v vs default=%v (len %d,%d)", cMed, rMed, len(xs), len(ys))
				}
			}
			minDelta := 150 * time.Microsecond
			if implFuzzing() {
				minDelta = 400 * time.Microsecond
			}
			if len(xs)+len(ys) <= 8_000 {
				runMin := func() {
					rx, ry := Diff(xs, ys, config.Config{Mode: config.ModeMinimal})
					rvecs.Release(rx, ry)
				}
				t0 := time.Now()
				runMin()
				if time.Since(t0) < 5*time.Millisecond {
					if cMed, rMed, bad := confirmSolverSlower(runDef, runMin, 2.0, minDelta); bad {
						t.Fatalf("Diff[string] ModeDefault slower than ModeMinimal: default=%v vs minimal=%v (len %d,%d)", cMed, rMed, len(xs), len(ys))
					}
				}
			}
			return
		}

		rxD, ryD := Diff(x, y, config.Config{Mode: config.ModeDefault})
		verifyValidRvecs(t, "Default[int]", x, y, rxD, ryD)
		rvecs.Release(rxD, ryD)
		rxF, ryF := Diff(x, y, config.Config{Mode: config.ModeFast})
		verifyValidRvecs(t, "Fast[int]", x, y, rxF, ryF)
		rvecs.Release(rxF, ryF)

		if !implPerfCheckEnabled() {
			return
		}
		runDef := func() {
			rx, ry := Diff(x, y, config.Config{Mode: config.ModeDefault})
			rvecs.Release(rx, ry)
		}
		runFast := func() {
			rx, ry := Diff(x, y, config.Config{Mode: config.ModeFast})
			rvecs.Release(rx, ry)
		}
		if os.Getenv("DIFF_FUZZ_SKIP_FAST_REGR") != "1" {
			if cMed, rMed, bad := confirmSolverSlower(runFast, runDef, 1.50, 80*time.Microsecond); bad {
				t.Fatalf("Diff[int] ModeFast slower than ModeDefault: fast=%v vs default=%v (len %d,%d)", cMed, rMed, len(x), len(y))
			}
		}
		minDelta := 150 * time.Microsecond
		if implFuzzing() {
			minDelta = 400 * time.Microsecond
		}
		if len(x)+len(y) <= 8_000 {
			runMin := func() {
				rx, ry := Diff(x, y, config.Config{Mode: config.ModeMinimal})
				rvecs.Release(rx, ry)
			}
			t0 := time.Now()
			runMin()
			if time.Since(t0) < 5*time.Millisecond {
				if cMed, rMed, bad := confirmSolverSlower(runDef, runMin, 2.0, minDelta); bad {
					t.Fatalf("Diff[int] ModeDefault slower than ModeMinimal: default=%v vs minimal=%v (len %d,%d)", cMed, rMed, len(x), len(y))
				}
			}
		}
		if len(x)+len(y) <= 4_000 {
			eq := func(a, b int) bool { return a == b }
			var lastDef time.Duration
			runDefFn := func() {
				s0 := time.Now()
				rxFn, ryFn := DiffFunc(x, y, eq, config.Config{Mode: config.ModeDefault})
				rvecs.Release(rxFn, ryFn)
				lastDef = time.Since(s0)
			}
			runMinFn := func() {
				rxFn, ryFn := DiffFunc(x, y, eq, config.Config{Mode: config.ModeMinimal})
				rvecs.Release(rxFn, ryFn)
			}
			if cMed, rMed, bad := confirmSolverSlower(runDefFn, runMinFn, 2.0, 2*time.Millisecond); bad {
				t.Fatalf("DiffFunc[int] ModeDefault slower than ModeMinimal: default=%v vs minimal=%v (len %d,%d)", cMed, rMed, len(x), len(y))
			}
			// DiffFunc lacks hashing/Bit-LCS, so dense high-edit inputs up to 4000
			// elements legitimately run quadratic Myers/Wu (~11-38ms native), which
			// -d=libfuzzer instrumentation on both sweeps and eq slows ~3.5-4x.
			cliffLimit := 80 * time.Millisecond
			if implFuzzing() {
				cliffLimit = 300 * time.Millisecond
			}
			if lastDef > cliffLimit {
				// Confirm over 5 trials.
				var ts [5]time.Duration
				for r := range 5 {
					runtime.GC()
					s0 := time.Now()
					rx2, ry2 := DiffFunc(x, y, eq, config.Config{Mode: config.ModeDefault})
					rvecs.Release(rx2, ry2)
					ts[r] = time.Since(s0)
				}
				slices.Sort(ts[:])
				if ts[2] > cliffLimit {
					t.Fatalf("DiffFunc[int] Default cliff: median %v on (%d,%d) elems (limit %v)", ts[2], len(x), len(y), cliffLimit)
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
		case 3: // Scaled up to exercise W >= 8 anchor bound and multi-word carries.
			const reps = 8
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

		// Verify solveBitLCS end-to-end.
		s, blk := initTestSolverInt(x, y, numIDs)
		s.solveBitLCS(blk, min(blk.X1-blk.X0, blk.Y1-blk.Y0), true, true)
		gotEdits := verifyValidRvecs(t, "solveBitLCS", x, y, s.rx, s.ry)
		for k, v := range s.bitLCS.idMap {
			if v != 0 {
				t.Fatalf("solveBitLCS idMap[%d] = %d, want 0", k, v)
			}
		}
		rvecs.Release(s.rx, s.ry)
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
