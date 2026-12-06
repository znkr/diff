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
	"reflect"
	"strconv"
	"strings"
	"testing"

	"znkr.io/diff"
	"znkr.io/diff/internal/fuzzprog"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/textdiff"
)

func FuzzTextdiffRaw(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nx\nc\n", uint8(0x63))
	f.Add("no_nl_x", "no_nl_y", uint8(0x41))
	f.Add("a\n\nb\n}\n", "a\n\nc\n}\n\nb\n}\n", uint8(0x42))
	f.Add("", "single", uint8(0x20))

	f.Fuzz(func(t *testing.T, x, y string, flags uint8) {
		checkTextdiffAll(t, x, y, flags)
	})
}

// FuzzTextdiffMultiBlockAndStreaming runs a fuzzprog bytecode program and
// verifies Hunks, Edits, Unified, AppendUnified, and WriteUnified.
func FuzzTextdiffMultiBlockAndStreaming(f *testing.F) {
	// Shared blocks bordered by indented insertions and deletions.
	f.Add(fuzzprog.Build(
		fuzzprog.Shared(120, 0),
		fuzzprog.Drift(15, 3),
		fuzzprog.Shared(120, 0),
		fuzzprog.Single(10, 7),
		fuzzprog.Shared(120, 0),
	), uint8(0x63), uint8(0))
	// Two large divergent hunks separated by a shared block.
	f.Add(fuzzprog.Build(
		fuzzprog.Dense(220, 60),
		fuzzprog.Shared(130, 0),
		fuzzprog.Dense(220, 60),
	), uint8(0xe2), uint8(0))
	// Many shared blocks separated by single-line edits, with missing trailing
	// newlines on both sides.
	f.Add(fuzzprog.Build(
		fuzzprog.Blocks(38, 70),
	), uint8(0x49), uint8(3))

	f.Fuzz(func(t *testing.T, prog []byte, flags, tail uint8) {
		x, y := fuzzprog.RunText(prog, fuzzprog.TextConfig{
			MaxBytes:   350_000,
			NoNewlineX: tail&1 != 0,
			NoNewlineY: tail&2 != 0,
		})
		checkTextdiffAll(t, x, y, flags)
	})
}

func checkTextdiffAll(t *testing.T, x, y string, flags uint8) {
	t.Helper()
	ctx := int(flags & 7)
	var baseOpts []textdiff.Option
	baseOpts = append(baseOpts, diff.Context(ctx))
	if flags&8 != 0 {
		baseOpts = append(baseOpts, diff.Minimal())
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
	if flags&8 != 0 {
		editOpts = append(editOpts, diff.Minimal())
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

	// 4. Verify ParsePatch / ParseHunks round-trips Unified output back to the same Hunks.
	wantHunks := hsPlain
	if flags&64 != 0 {
		wantHunks = hsIndent
	}
	if hasHdr {
		parsed, err := textdiff.ParsePatch(u)
		if err != nil {
			t.Fatalf("ParsePatch failed: %v\npatch:\n%s", err, u)
		}
		if len(parsed.Files) != 1 || !reflect.DeepEqual(parsed.Files[0].Hunks, wantHunks) {
			t.Fatalf("ParsePatch round-trip mismatch:\ngot:  %+v\nwant: %+v\npatch:\n%s", parsed.Files, wantHunks, u)
		}
		if parsed.Files[0].X != "a/fuzz \t\"x\"" || parsed.Files[0].Y != "b/fuzz\x01y" {
			t.Fatalf("ParsePatch header mismatch: got (%q, %q)", parsed.Files[0].X, parsed.Files[0].Y)
		}
	} else {
		parsed, err := textdiff.ParseHunks(u)
		if err != nil {
			t.Fatalf("ParseHunks failed: %v\npatch:\n%s", err, u)
		}
		if !reflect.DeepEqual(parsed, wantHunks) {
			t.Fatalf("ParseHunks round-trip mismatch:\ngot:  %+v\nwant: %+v\npatch:\n%s", parsed, wantHunks, u)
		}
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
