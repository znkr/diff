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

package textdiff_test

import (
	"bytes"
	"flag"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"znkr.io/diff"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/textdiff"
)

// applyUnifiedPureGo parses a standard uncolored unified diff patch and applies
// it to x, verifying exact hunk headers, context lines, deleted lines, and
// "\ No newline at end of file" markers at thousands of executions per second.
func applyUnifiedPureGo(t *testing.T, x, patch string, hasHeader bool) (string, int) {
	t.Helper()
	if patch == "" {
		return x, 0
	}
	xl, empty, _ := lines.AppendSplit(nil, x, "", lines.SkipEdges)
	defer xl.Release()
	defer empty.Release()

	rem := patch
	nextLine := func() (string, bool) {
		if rem == "" {
			return "", false
		}
		i := strings.IndexByte(rem, '\n')
		if i < 0 {
			s := rem
			rem = ""
			return s, true
		}
		s := rem[:i+1]
		rem = rem[i+1:]
		return s, true
	}

	if hasHeader {
		l1, ok1 := nextLine()
		l2, ok2 := nextLine()
		if !ok1 || !ok2 || !strings.HasPrefix(l1, "--- ") || !strings.HasPrefix(l2, "+++ ") {
			t.Fatalf("missing or malformed unified file header: %q / %q", l1, l2)
		}
	}

	const noNL = "\\ No newline at end of file\n"
	var out strings.Builder
	out.Grow(len(x))
	cx := 0
	edits := 0

	parseRange := func(spec string) (start, count int) {
		if before, after, ok := strings.Cut(spec, ","); ok {
			s, err1 := strconv.Atoi(before)
			c, err2 := strconv.Atoi(after)
			if err1 != nil || err2 != nil {
				t.Fatalf("bad hunk range %q", spec)
			}
			if c == 0 {
				return s, 0
			}
			return s - 1, c
		}
		s, err := strconv.Atoi(spec)
		if err != nil {
			t.Fatalf("bad hunk range %q", spec)
		}
		return s - 1, 1
	}

	for rem != "" {
		hdr, ok := nextLine()
		if !ok || !strings.HasPrefix(hdr, "@@ -") || !strings.HasSuffix(hdr, " @@\n") {
			t.Fatalf("malformed hunk header %q", hdr)
		}
		body := hdr[len("@@ -") : len(hdr)-len(" @@\n")]
		oldSpec, newSpec, ok := strings.Cut(body, " +")
		if !ok {
			t.Fatalf("malformed hunk range body %q", hdr)
		}
		xStart, xCount := parseRange(oldSpec)
		_, yCount := parseRange(newSpec)
		if xStart < cx || xStart+xCount > xl.Len() {
			t.Fatalf("hunk xStart=%d xCount=%d out of range (cx=%d xl.Len=%d)", xStart, xCount, cx, xl.Len())
		}
		for ; cx < xStart; cx++ {
			out.WriteString(string(xl.Line(cx)))
		}

		seenX, seenY := 0, 0
		for seenX < xCount || seenY < yCount {
			line, ok := nextLine()
			if !ok || len(line) == 0 {
				t.Fatalf("unexpected EOF inside hunk (seen %d/%d, %d/%d)", seenX, xCount, seenY, yCount)
			}
			prefix, content := line[0], line[1:]
			// Peek for "\ No newline at end of file\n" immediately following this line.
			hadNoNL := false
			if strings.HasPrefix(rem, noNL) {
				rem = rem[len(noNL):]
				hadNoNL = true
				if !strings.HasSuffix(content, "\n") {
					t.Fatalf("expected newline before noNL marker in %q", line)
				}
				content = content[:len(content)-1]
			}
			switch prefix {
			case ' ':
				if seenX >= xCount || seenY >= yCount {
					t.Fatalf("excess match line in hunk")
				}
				if string(xl.Line(cx)) != content {
					t.Fatalf("match line mismatch at %d: patch=%q vs x=%q", cx, content, xl.Line(cx))
				}
				out.WriteString(content)
				cx++
				seenX++
				seenY++
			case '-':
				if seenX >= xCount {
					t.Fatalf("excess delete line in hunk")
				}
				if string(xl.Line(cx)) != content {
					t.Fatalf("delete line mismatch at %d: patch=%q vs x=%q", cx, content, xl.Line(cx))
				}
				cx++
				seenX++
				edits++
			case '+':
				if seenY >= yCount {
					t.Fatalf("excess insert line in hunk")
				}
				out.WriteString(content)
				seenY++
				edits++
			default:
				t.Fatalf("unexpected hunk prefix %q in %q", prefix, line)
			}
			_ = hadNoNL
		}
		// If x had no newline at EOF and the last op was '-' followed by '+' with newline,
		// a trailing noNL on the previous op was already consumed above; check none left orphan.
		if strings.HasPrefix(rem, noNL) {
			t.Fatalf("dangling no-newline marker")
		}
	}

	for ; cx < xl.Len(); cx++ {
		out.WriteString(string(xl.Line(cx)))
	}
	return out.String(), edits
}

func checkTextdiffAll(t *testing.T, x, y string, flags uint8) {
	t.Helper()
	ctx := int(flags & 7)
	var baseOpts []textdiff.Option
	baseOpts = append(baseOpts, diff.Context(ctx))
	switch (flags >> 3) % 3 {
	case 1:
		baseOpts = append(baseOpts, diff.Minimal())
	case 2:
		baseOpts = append(baseOpts, diff.Fast())
	}
	hasHdr := flags&32 != 0

	// 1. Compare plain vs IndentHeuristic edit counts: IndentHeuristic must NEVER
	// change total edit count D!
	hsPlain := textdiff.Hunks(x, y, baseOpts...)
	hsIndent := textdiff.Hunks(x, y, append(baseOpts[:len(baseOpts):len(baseOpts)], textdiff.IndentHeuristic())...)

	countHunkChanges := func(hs []textdiff.Hunk[string]) int {
		d := 0
		for _, h := range hs {
			for _, e := range h.Edits {
				if e.Op != diff.Match {
					d++
				}
			}
		}
		return d
	}
	dPlain := countHunkChanges(hsPlain)
	dIndent := countHunkChanges(hsIndent)
	if dPlain != dIndent {
		t.Fatalf("IndentHeuristic changed edit count: plain=%d vs indent=%d", dPlain, dIndent)
	}

	// 2. Verify Edits reconstructs x and y exactly.
	var editOpts []textdiff.Option
	switch (flags >> 3) % 3 {
	case 1:
		editOpts = append(editOpts, diff.Minimal())
	case 2:
		editOpts = append(editOpts, diff.Fast())
	}
	if flags&64 != 0 {
		editOpts = append(editOpts, textdiff.IndentHeuristic())
	}
	es := textdiff.Edits(x, y, editOpts...)
	if x == "" && y == "" {
		if len(es) != 0 {
			t.Fatalf("non-empty Edits on empty inputs")
		}
	} else {
		var rx, ry strings.Builder
		dE := 0
		for _, e := range es {
			switch e.Op {
			case diff.Match:
				rx.WriteString(e.Line)
				ry.WriteString(e.Line)
			case diff.Delete:
				rx.WriteString(e.Line)
				dE++
			case diff.Insert:
				ry.WriteString(e.Line)
				dE++
			}
		}
		if rx.String() != x || ry.String() != y {
			t.Fatalf("Edits reconstruction mismatch")
		}
		if dE != dPlain {
			t.Fatalf("Edits changes (%d) != Hunks changes (%d)", dE, dPlain)
		}
	}

	// 3. Verify Unified == AppendUnified == WriteUnified AND patch round-trip == y!
	uOpts := baseOpts[:len(baseOpts):len(baseOpts)]
	if flags&64 != 0 {
		uOpts = append(uOpts, textdiff.IndentHeuristic())
	}
	if hasHdr {
		uOpts = append(uOpts, textdiff.UnifiedHeader("a/fuzz \t\"x\"", "b/fuzz\x01y"))
	}
	u := textdiff.Unified(x, y, uOpts...)
	if x == y {
		if u != "" {
			t.Fatalf("expected empty Unified for identical inputs, got %q", u)
		}
		return
	}

	prefix := []byte("PREFIX:")
	app := textdiff.AppendUnified(append([]byte(nil), prefix...), x, y, uOpts...)
	if !bytes.HasPrefix(app, prefix) || string(app[len(prefix):]) != u {
		t.Fatalf("AppendUnified != Unified")
	}

	var wb bytes.Buffer
	if err := textdiff.WriteUnified(&wb, []byte(x), []byte(y), uOpts...); err != nil {
		t.Fatalf("WriteUnified failed: %v", err)
	}
	if wb.String() != u {
		t.Fatalf("WriteUnified (%d bytes) != Unified (%d bytes)", wb.Len(), len(u))
	}

	patched, patchEdits := applyUnifiedPureGo(t, x, u, hasHdr)
	if patched != y {
		t.Fatalf("applying Unified patch to x did not produce y!\ngot (%d): %q\nwant (%d): %q\npatch:\n%s", len(patched), patched, len(y), y, u)
	}
	if patchEdits != dPlain {
		t.Fatalf("Unified patch edits (%d) != Hunks edits (%d)", patchEdits, dPlain)
	}

	// Also smoke-test TerminalColors Equivalence (AppendUnified == WriteUnified).
	if flags&128 != 0 {
		cOpts := append(uOpts[:len(uOpts):len(uOpts)], textdiff.TerminalColors())
		uc := textdiff.Unified(x, y, cOpts...)
		var wbc bytes.Buffer
		if err := textdiff.WriteUnified(&wbc, x, y, cOpts...); err != nil {
			t.Fatalf("colored WriteUnified error: %v", err)
		}
		if wbc.String() != uc {
			t.Fatalf("colored WriteUnified != Unified")
		}
	}
}

func FuzzTextdiffRaw(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nx\nc\n", uint8(0x63))
	f.Add("no_nl_x", "no_nl_y", uint8(0x41))
	f.Add("a\n\nb\n}\n", "a\n\nc\n}\n\nb\n}\n", uint8(0x42))
	f.Add("", "single", uint8(0x20))

	f.Fuzz(func(t *testing.T, x, y string, flags uint8) {
		checkTextdiffAll(t, x, y, flags)
	})
}

// FuzzTextdiffMultiBlockAndStreaming synthesizes >16 KiB multi-block and >32 KiB
// diff outputs to stress lines.Split, IndentHeuristic sliding into skipped
// interior blocks/prefixes/suffixes, and WriteUnified >32 KiB chunk streaming.
func FuzzTextdiffMultiBlockAndStreaming(f *testing.F) {
	// Seed 1: Indent-slidable edits right at boundaries of skipped interior blocks.
	f.Add([]byte{0, 150, 1, 15, 0, 150, 2, 20, 0, 150}, uint8(0x63))
	// Seed 2: >32 KiB unified diff output (> flushSize streaming WriteUnified!).
	f.Add([]byte{3, 220, 45, 0, 130, 3, 220, 50}, uint8(0xe2))
	// Seed 3: >35 interior blocks with trailing missing newline.
	f.Add([]byte{4, 38, 90, 5, 1, 1}, uint8(0x49))

	f.Fuzz(func(t *testing.T, prog []byte, flags uint8) {
		if len(prog) > 64 {
			prog = prog[:64]
		}
		var xb, yb strings.Builder
		var numBuf [16]byte
		seq := 0
		slidable := []string{"\n", "\tif ok {\n", "\t\tdoWork()\n", "\t}\n", "}\n"}

		for i := 0; i+2 < len(prog) && xb.Len() < 350_000 && yb.Len() < 350_000; i += 3 {
			op, a, b := prog[i]%6, int(prog[i+1]), int(prog[i+2])
			switch op {
			case 0: // Shared interior block (>= 4 KiB when a >= 100) bordered by slidable braces
				xb.WriteString("}\n\n")
				yb.WriteString("}\n\n")
				for k := range 1 + a {
					xb.WriteString("\tshared_stmt_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					xb.WriteString("_padding_0123456789abcdef()\n")
					yb.WriteString("\tshared_stmt_")
					yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					yb.WriteString("_padding_0123456789abcdef()\n")
				}
				seq += 1 + a
			case 1: // Slidable indented edit group right adjacent to a block boundary!
				n := 1 + (a % 25)
				for k := range n {
					s := slidable[(b+k)%len(slidable)]
					xb.WriteString(s)
					yb.WriteString(s)
				}
				for k := range 1 + (b % 15) {
					yb.WriteString(slidable[(a+k)%len(slidable)])
				}
			case 2: // Deletion of slidable group
				for k := range 1 + (a % 20) {
					xb.WriteString(slidable[(b+k)%len(slidable)])
				}
			case 3: // Large diff hunk (>32 KiB unified output to trigger streaming WriteUnified!)
				n := 300 + a*4
				for k := range n {
					xb.WriteString("old_stream_line_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					xb.WriteString("_0123456789abcdef\n")
					yb.WriteString("new_stream_line_")
					yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					yb.WriteString("_fedcba9876543210\n")
				}
				seq += n
			case 4: // >33 skipped interior blocks
				cnt := 1 + (a % 40)
				for k := range cnt {
					if xb.Len() > 300_000 {
						break
					}
					xb.WriteString("del_hdr\n")
					yb.WriteString("ins_hdr\n")
					for j := range 110 {
						xb.WriteString("blk_line_")
						xb.Write(strconv.AppendInt(numBuf[:0], int64(k*200+j), 10))
						xb.WriteString("_012345678901234567890123456789\n")
						yb.WriteString("blk_line_")
						yb.Write(strconv.AppendInt(numBuf[:0], int64(k*200+j), 10))
						yb.WriteString("_012345678901234567890123456789\n")
					}
				}
			case 5: // Optional missing trailing newline on x and/or y
				if a&1 != 0 {
					xb.WriteString("tail_without_newline_x")
				}
				if b&1 != 0 {
					yb.WriteString("tail_without_newline_y")
				}
			}
		}
		checkTextdiffAll(t, xb.String(), yb.String(), flags)
	})
}

func textdiffPerfCheckEnabled() bool {
	if os.Getenv("DIFF_PERF_CHECK") == "1" {
		return true
	}
	if f := flag.Lookup("test.fuzz"); f != nil && f.Value.String() != "" {
		return true
	}
	if f := flag.Lookup("test.fuzzworker"); f != nil && f.Value.String() == "true" {
		return true
	}
	return false
}

func confirmTextdiffSlower(cand, ref func(), ratio float64, minDelta time.Duration) (time.Duration, time.Duration, bool) {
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

// FuzzTextdiffPerfRegressions hunts for end-to-end performance regressions in
// textdiff.Hunks and textdiff.Unified across Fast, Default, Minimal, and IndentHeuristic.
func FuzzTextdiffPerfRegressions(f *testing.F) {
	f.Add([]byte{0, 150, 40, 1, 120, 0, 0, 150, 40}, uint8(2))
	f.Add([]byte{2, 200, 16, 3, 80, 4}, uint8(3))
	f.Add([]byte{4, 100, 30, 5, 90, 10}, uint8(1))
	f.Add([]byte("A0000020120000"), uint8(0x90))

	f.Fuzz(func(t *testing.T, prog []byte, flags uint8) {
		if len(prog) > 66 {
			prog = prog[:66]
		}
		var xb, yb strings.Builder
		var numBuf [16]byte
		seq := 0

		for i := 0; i+2 < len(prog) && xb.Len() < 350_000 && yb.Len() < 350_000; i += 3 {
			op, a, b := prog[i]%6, int(prog[i+1]), int(prog[i+2])
			switch op {
			case 0: // Shared interior block (2 KiB .. 16 KiB)
				lines := 40 + a
				for k := range lines {
					xb.WriteString("\tshared_func_line_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					xb.WriteString("_padding_0123456789abcdef()\n")
					yb.WriteString("\tshared_func_line_")
					yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					yb.WriteString("_padding_0123456789abcdef()\n")
				}
				seq += lines
			case 1: // 1xK or Kx1 edit gap (like 'few')
				kLen := 5 + a*2
				if b&1 == 0 {
					xb.WriteString("\tsingle_changed_line_x()\n")
					for k := range kLen {
						yb.WriteString("\tinserted_line_")
						yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
						yb.WriteString("()\n")
					}
				} else {
					for k := range kLen {
						xb.WriteString("\tdeleted_line_")
						xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
						xb.WriteString("()\n")
					}
					yb.WriteString("\tsingle_changed_line_y()\n")
				}
				seq += kLen + 1
			case 2: // Repetitive 0-anchor log with periodic matches
				n := 80 + a*10
				mod := 4 + (b % 24)
				for k := range n {
					s := "log_entry_level_info_bucket_" + strconv.Itoa(k%mod) + "\n"
					xb.WriteString(s)
					if k%29 == 0 {
						yb.WriteString("log_entry_level_warn_bucket_" + strconv.Itoa((k+1)%mod) + "\n")
					} else {
						yb.WriteString(s)
					}
				}
			case 3: // Small/medium unique-anchor gap with 2 edits
				n := 20 + a*3
				for k := range n {
					xb.WriteString("uniq_")
					xb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
					xb.WriteByte('\n')
					if k == n/3 || k == (2*n)/3 {
						yb.WriteString("edited_")
						yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
						yb.WriteByte('\n')
					} else {
						yb.WriteString("uniq_")
						yb.Write(strconv.AppendInt(numBuf[:0], int64(seq+k), 10))
						yb.WriteByte('\n')
					}
				}
				seq += n
			case 4: // Dense high-edit code block
				n := 40 + a*4
				mod := 4 + (b % 48)
				for k := range n {
					xb.WriteString("\tstmt_" + strconv.Itoa((k*7+b)%mod) + "()\n")
					yb.WriteString("\tstmt_" + strconv.Itoa((k*11+a)%mod) + "()\n")
				}
			case 5: // Indented slidable blank/brace lines
				toks := []string{"\n", "\tif cond {\n", "\t\tstep()\n", "\t}\n", "}\n"}
				for k := range 10 + (a % 80) {
					xb.WriteString(toks[(k+b)%len(toks)])
					if k%5 != 0 {
						yb.WriteString(toks[(k+b)%len(toks)])
					}
				}
			}
		}

		x, y := xb.String(), yb.String()
		var defOpts, fastOpts, minOpts []textdiff.Option
		if flags&2 != 0 {
			defOpts = append(defOpts, textdiff.IndentHeuristic())
			fastOpts = append(fastOpts, textdiff.IndentHeuristic())
			minOpts = append(minOpts, textdiff.IndentHeuristic())
		}
		fastOpts = append(fastOpts, diff.Fast())
		minOpts = append(minOpts, diff.Minimal())

		useHunks := flags&1 == 0
		if !textdiffPerfCheckEnabled() {
			if useHunks {
				_ = textdiff.Hunks(x, y, defOpts...)
				_ = textdiff.Hunks(x, y, fastOpts...)
			} else {
				_ = textdiff.Unified(x, y, defOpts...)
				_ = textdiff.Unified(x, y, fastOpts...)
			}
			return
		}

		var runDef, runFast, runMin func()
		if useHunks {
			runDef = func() { _ = textdiff.Hunks(x, y, defOpts...) }
			runFast = func() { _ = textdiff.Hunks(x, y, fastOpts...) }
			runMin = func() { _ = textdiff.Hunks(x, y, minOpts...) }
		} else {
			runDef = func() { _ = textdiff.Unified(x, y, defOpts...) }
			runFast = func() { _ = textdiff.Unified(x, y, fastOpts...) }
			runMin = func() { _ = textdiff.Unified(x, y, minOpts...) }
		}

		if os.Getenv("DIFF_FUZZ_SKIP_FAST_REGR") != "1" {
			if cMed, rMed, bad := confirmTextdiffSlower(runFast, runDef, 1.50, 80*time.Microsecond); bad {
				apiName := "Unified"
				if useHunks {
					apiName = "Hunks"
				}
				t.Fatalf("textdiff.%s Fast slower than Default: fast=%v vs default=%v (bytes %d,%d)", apiName, cMed, rMed, len(x), len(y))
			}
		}

		if len(x)+len(y) <= 80_000 {
			t0 := time.Now()
			runMin()
			if time.Since(t0) < 5*time.Millisecond {
				if cMed, rMed, bad := confirmTextdiffSlower(runDef, runMin, 2.5, 400*time.Microsecond); bad {
					t.Fatalf("textdiff Default slower than Minimal: default=%v vs minimal=%v (bytes %d,%d)", cMed, rMed, len(x), len(y))
				}
			}
		}
	})
}
