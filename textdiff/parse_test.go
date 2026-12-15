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
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/txtar"
	"znkr.io/diff"
)

// TestParsePatchRoundTrip checks that ParsePatch returns the hunks of the
// diff that Unified writes for the goldens.
func TestParsePatchRoundTrip(t *testing.T) {
	for _, tt := range parseTests(t) {
		for _, n := range []int{0, 3, 1 << 20} {
			t.Run(fmt.Sprintf("%s/context=%d", tt.name, n), func(t *testing.T) {
				t.Parallel()
				checkRoundTrip(t, tt.x, tt.y, n)
			})
		}
	}
}

// TestParsePatchEdgeCases checks that ParsePatch returns the hunks of the
// diff that Unified writes for inputs at the edges of the format.
func TestParsePatchEdgeCases(t *testing.T) {
	tests := []struct {
		name string
		x, y string
	}{
		{name: "empty"},
		{name: "identical", x: "a\n", y: "a\n"},
		{name: "x-empty", y: "a\n"},
		{name: "y-empty", x: "a\n"},
		{name: "missing-newline-x", x: "a", y: "a\n"},
		{name: "missing-newline-y", x: "a\n", y: "a"},
		{name: "missing-newline-both", x: "a\nb", y: "c\nb"},
		{name: "missing-newline-outside-hunk", x: "a\n1\n2\n3\n4\nb", y: "c\n1\n2\n3\n4\nb"},
		{name: "empty-lines", x: "\n\n\n", y: "\n\nx\n\n"},
		{name: "insert-middle", x: "a\nb\nc\nd\ne\nf\ng\nh\n", y: "a\nb\nc\nd\nx\ne\nf\ng\nh\n"},
		{name: "trailing-cr-no-newline", x: "old\r", y: "new\r"},
	}
	for _, tt := range tests {
		for _, n := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/context=%d", tt.name, n), func(t *testing.T) {
				checkRoundTrip(t, tt.x, tt.y, n)
			})
		}
	}
}

// checkRoundTrip checks that ParsePatch returns one file with the labels
// and Hunks(x, y) for the diff that Unified writes with n lines of context.
func checkRoundTrip[T string | []byte](t *testing.T, x, y T, n int) {
	t.Helper()
	ctx := diff.Context(n)
	hunks := Hunks(x, y, ctx)
	var want []File[T]
	if len(hunks) > 0 {
		want = []File[T]{{X: "a/x", Y: "b/y", Hunks: hunks}}
	}
	got, err := ParsePatch(Unified(x, y, ctx, UnifiedHeader("a/x", "b/y")))
	if err != nil {
		t.Fatalf("ParsePatch(...) failed: %v", err)
	}
	// cmp.Diff takes seconds on the large testdata files, so it only runs to
	// report a difference.
	if !reflect.DeepEqual(want, got.Files) {
		t.Errorf("ParsePatch(...) files are different (-want, +got):\n%s", cmp.Diff(want, got.Files))
	}

	gotHunks, err := ParseHunks(Unified(x, y, ctx))
	if err != nil {
		t.Fatalf("ParseHunks(...) failed: %v", err)
	}
	if !reflect.DeepEqual(hunks, gotHunks) {
		t.Errorf("ParseHunks(...) hunks are different (-want, +got):\n%s", cmp.Diff(hunks, gotHunks))
	}
}

// TestParsePatchFiles checks that ParsePatch returns the files of the
// concatenated diffs that Unified writes for the goldens.
func TestParsePatchFiles(t *testing.T) {
	var (
		patch []byte
		want  []File[[]byte]
	)
	for i, tt := range parseTests(t) {
		hunks := Hunks(tt.x, tt.y)
		if len(hunks) == 0 {
			continue
		}
		f := File[[]byte]{X: fmt.Sprintf("a/%d", i), Y: fmt.Sprintf("b/%d", i), Hunks: hunks}
		patch = append(patch, Unified(tt.x, tt.y, UnifiedHeader(f.X, f.Y))...)
		want = append(want, f)
	}
	got, err := ParsePatch(patch)
	if err != nil {
		t.Fatalf("ParsePatch(...) failed: %v", err)
	}
	if !reflect.DeepEqual(want, got.Files) {
		t.Errorf("ParsePatch(...) files are different (-want, +got):\n%s", cmp.Diff(want, got.Files))
	}
}

// TestParsePatchHeader checks that a header written with UnifiedHeader
// parses back to the same labels.
func TestParsePatchHeader(t *testing.T) {
	labels := []string{
		"",
		"x.txt",
		"a/x y.txt",
		"x y\t.txt",
		"x\t.txt",
		`"a/x\ny"`,
		`"b".txt`,
		"a/x\ny\t\"q\"\\",
		"b/\x00\x1b\x7f\r\a\b\v\fé",
		"\xff\xfe",
	}
	for c := range 256 {
		labels = append(labels, string([]byte{byte(c)}), " "+string([]byte{byte(c)}))
	}
	for _, label := range labels {
		d := Unified("a\n", "b\n", UnifiedHeader(label, "y/"+label))
		p, err := ParsePatch(d)
		if err != nil {
			t.Errorf("ParsePatch(%q) failed: %v", d, err)
			continue
		}
		if len(p.Files) != 1 || p.Files[0].X != label || p.Files[0].Y != "y/"+label {
			t.Errorf("ParsePatch(%q) = %+v, want one file with labels %q, %q", d, p.Files, label, "y/"+label)
		}
	}
}

type parseCorpusCase struct {
	name     string
	diff     string
	hunks    bool
	opts     []ParseOption
	sections map[string]string
}

func parseCorpusCases(tb testing.TB) []parseCorpusCase {
	tb.Helper()
	archives, err := filepath.Glob("testdata/parse/*.test")
	if err != nil {
		tb.Fatal(err)
	}
	cases := make([]parseCorpusCase, 0, len(archives))
	for _, archive := range archives {
		ar, err := txtar.ParseFile(archive)
		if err != nil {
			tb.Fatal(err)
		}
		sections := make(map[string]string, len(ar.Files))
		for _, f := range ar.Files {
			name, data := f.Name, string(f.Data)
			if n, ok := strings.CutSuffix(name, "-noeol"); ok {
				name, data = n, strings.TrimSuffix(data, "\n")
			}
			sections[name] = data
		}
		var (
			hunks bool
			opts  []ParseOption
		)
		switch mode := strings.TrimSuffix(sections["mode"], "\n"); mode {
		case "":
		case "hunks":
			hunks = true
		case "lenient":
			opts = append(opts, ParseLenient())
		default:
			tb.Fatalf("%s: unknown mode %q", archive, mode)
		}
		cases = append(cases, parseCorpusCase{
			name:     strings.TrimSuffix(filepath.Base(archive), ".test"),
			diff:     sections["diff"],
			hunks:    hunks,
			opts:     opts,
			sections: sections,
		})
	}
	return cases
}

// TestParsePatchCorpus checks ParsePatch on the diffs in testdata/parse,
// written by git diff, GNU diff, BSD diff and by hand. Each diff is parsed in
// the mode of the mode section, "hunks" or "lenient", or in the default mode,
// and either fails with the expected error, or has the expected files and
// turns the x of each file into its y.
func TestParsePatchCorpus(t *testing.T) {
	for _, tc := range parseCorpusCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			d, sections := tc.diff, tc.sections
			var (
				files  []File[string]
				filesb []File[[]byte]
				err    error
				errb   error
			)
			if tc.hunks {
				var hunks []Hunk[string]
				var hunksb []Hunk[[]byte]
				hunks, err = ParseHunks(d)
				hunksb, errb = ParseHunks([]byte(d))
				if len(hunks) > 0 {
					files = []File[string]{{Hunks: hunks}}
				}
				if len(hunksb) > 0 {
					filesb = []File[[]byte]{{Hunks: hunksb}}
				}
			} else {
				var p Patch[string]
				var pb Patch[[]byte]
				p, err = ParsePatch(d, tc.opts...)
				pb, errb = ParsePatch([]byte(d), tc.opts...)
				files, filesb = p.Files, pb.Files
				if len(tc.opts) == 0 {
					checkLenient(t, d, files, err)
				}
			}
			if fmt.Sprint(errb) != fmt.Sprint(err) || !reflect.DeepEqual(filesb, bytesFiles(files)) {
				t.Errorf("[]byte parse = %+v, %v, want string parse = %+v, %v", filesb, errb, files, err)
			}

			if want, ok := sections["error"]; ok {
				if want = strings.TrimSuffix(want, "\n"); fmt.Sprint(err) != want {
					t.Errorf("ParsePatch(diff) error = %v, want %q", err, want)
				}
				if _, ok := errors.AsType[*ParseError](err); !ok {
					t.Errorf("ParsePatch(diff) error %v (%T) is not *ParseError", err, err)
				}
				if files != nil {
					t.Errorf("ParsePatch(diff) = %+v with an error, want nil", files)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePatch(diff) failed: %v", err)
			}
			want, err := parseHeadersSection(sections["headers"])
			if err != nil {
				t.Fatalf("malformed headers section: %v", err)
			}
			var got []File[string]
			for _, f := range files {
				got = append(got, File[string]{X: f.X, Y: f.Y, Extended: f.Extended, Binary: f.Binary})
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("ParsePatch(diff) files without hunks are different (-want, +got):\n%s", diff)
			}
			for i, f := range files {
				if f.Binary {
					if f.Hunks != nil {
						t.Errorf("binary file %d has non-nil hunks: %+v", i+1, f.Hunks)
					}
					continue
				}
				suffix := ""
				if i > 0 {
					suffix = fmt.Sprint(i + 1)
				}
				got, err := ApplyHunks(sections["x"+suffix], f.Hunks)
				if err != nil {
					t.Fatalf("applying hunks of file %d failed: %v", i+1, err)
				}
				if diff := cmp.Diff(sections["y"+suffix], got); diff != "" {
					t.Errorf("applying hunks of file %d to x%s yields a different result [-y%s,+got]:\n%s", i+1, suffix, suffix, diff)
				}
			}
		})
	}
}

// parseHeadersSection returns the files of a headers section without hunks.
// Files are separated by blank lines. Each line of a file is "X: ", "Y: " or
// "Extended: " followed by a Go string.
func parseHeadersSection(s string) ([]File[string], error) {
	var files []File[string]
	for block := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n\n") {
		if block == "" {
			continue
		}
		var f File[string]
		var hasX, hasY bool
		for l := range strings.Lines(block) {
			key, q, ok := strings.Cut(strings.TrimSuffix(l, "\n"), ": ")
			if !ok {
				return nil, fmt.Errorf("%q: missing key", l)
			}
			v, err := strconv.Unquote(q)
			if err != nil {
				return nil, fmt.Errorf("%q: %v", l, err)
			}
			switch key {
			case "X":
				f.X, hasX = v, true
			case "Y":
				f.Y, hasY = v, true
			case "Extended":
				f.Extended = append(f.Extended, v)
			case "Binary":
				f.Binary = v == "true"
			default:
				return nil, fmt.Errorf("%q: unknown key", l)
			}
		}
		if !hasX || !hasY {
			return nil, fmt.Errorf("%q: missing X or Y", block)
		}
		files = append(files, f)
	}
	return files, nil
}

// checkLenient checks that ParsePatch in the lenient mode returns files for
// a patch that ParsePatch returns files and no error for.
func checkLenient(t *testing.T, patch string, files []File[string], err error) {
	t.Helper()
	if err != nil {
		return
	}
	if got, err := ParsePatch(patch, ParseLenient()); err != nil || !reflect.DeepEqual(got.Files, files) {
		t.Errorf("ParsePatch(diff, ParseLenient()) = %+v, %v, want %+v", got.Files, err, files)
	}
}

// TestParsePatchCopies checks that the labels and extended header lines
// parsed from a []byte patch do not change when the patch does, that the lines
// of the edits do, and that each edit's Line capacity is clipped so appending
// to it does not mutate the patch.
func TestParsePatchCopies(t *testing.T) {
	patch := []byte("diff --git a/x b/x\nindex 1..2\n--- a/x\t2026-01-02\n+++ \"b/x\"\n@@ -1 +1 @@\n-a\n+b\n")
	orig := string(patch)
	p, err := ParsePatch(patch)
	if err != nil || len(p.Files) != 1 {
		t.Fatalf("ParsePatch(...) = %+v, %v, want one file", p.Files, err)
	}
	e0 := p.Files[0].Hunks[0].Edits[0]
	if cap(e0.Line) != len(e0.Line) {
		t.Fatalf("cap(e0.Line) = %d, want %d", cap(e0.Line), len(e0.Line))
	}
	_ = append(e0.Line, 'X')
	if string(patch) != orig {
		t.Fatalf("appending to Edit.Line mutated patch: got %q, want %q", patch, orig)
	}
	for i := range patch {
		patch[i] = 'X'
	}
	f := p.Files[0]
	if want := []string{"index 1..2"}; f.X != "a/x" || f.Y != "b/x" || !slices.Equal(f.Extended, want) {
		t.Errorf("file = %q, %q, %q after changing the patch, want %q, %q, %q", f.X, f.Y, f.Extended, "a/x", "b/x", want)
	}
	if got := string(e0.Line); got != "XX" {
		t.Errorf("first line = %q after changing the patch, want %q", got, "XX")
	}
}

// TestParsePatchAllocation checks that a malformed patch does not allocate
// memory for more edits than it has lines.
func TestParsePatchAllocation(t *testing.T) {
	for _, patch := range []string{
		"@@ -1 +1 @@\n" + strings.Repeat("\n", 1<<20),
		"@@ -1,1000000000 +1,1000000000 @@\n-a\n",
		"@@ -1,1000000 +1,1000000 @@\nX\n" + strings.Repeat("\n", 1<<20),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := ParseHunks(patch); err == nil {
			t.Fatalf("ParseHunks(%.40q) succeeded, want an error", patch)
		}
		runtime.ReadMemStats(&after)
		// Cap at 512 KiB (well below the 40+ MiB an unguarded preallocation would take).
		if n := after.TotalAlloc - before.TotalAlloc; n > 1<<19 {
			t.Errorf("ParseHunks(%.40q) allocated %d bytes, want at most %d", patch, n, 1<<19)
		}
	}
}

func TestParsePatchOptions(t *testing.T) {
	t.Run("nil_option", func(t *testing.T) {
		lenient := "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ntrailing\n"
		p, err := ParsePatch(lenient, nil, ParseLenient(), nil)
		if err != nil || len(p.Files) != 1 || len(p.Files[0].Hunks) != 1 {
			t.Fatalf("ParsePatch with nil and ParseLenient = %+v, %v; want 1 file, nil err", p.Files, err)
		}
	})

	t.Run("skip_binary", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/img.png b/img.png",
			"index 1111111..2222222 100644",
			"Binary files a/img.png and b/img.png differ",
			"diff --git a/a.txt b/a.txt",
			"--- a/a.txt",
			"+++ b/a.txt",
			"@@ -1 +1 @@",
			"-old",
			"+new",
			"Binary files a/raw.bin and b/raw.bin differ",
			"diff --git a/p.bin b/p.bin",
			"GIT binary patch",
			"literal 3",
			"KcmZQzWCj2L2ml2D",
			"",
			"--- a/b.txt",
			"+++ b/b.txt",
			"@@ -1 +1 @@",
			"-x",
			"+y",
			"",
		}, "\n")
		all, err := ParsePatch(patch)
		if err != nil || len(all.Files) != 5 {
			t.Fatalf("ParsePatch = %d files, %v; want 5, nil", len(all.Files), err)
		}
		skipped, err := ParsePatch(patch, ParseSkipBinary())
		if err != nil {
			t.Fatalf("ParsePatch(ParseSkipBinary) failed: %v", err)
		}
		if len(skipped.Files) != 2 || skipped.Files[0].X != "a/a.txt" || skipped.Files[1].X != "a/b.txt" {
			t.Errorf("skipped = %+v, want [a/a.txt, a/b.txt]", skipped.Files)
		}
	})
}

func TestParsePatchCRLF(t *testing.T) {
	t.Run("headers_and_empty_context", func(t *testing.T) {
		patch := "--- \"a b\"\r\n+++ \"c d\"\r\n@@ -1,2 +1,2 @@\r\n\r\n-a\r\n+b\r\n-- \r\n2.45.0\r\n"
		p, err := ParsePatch(patch)
		if err != nil {
			t.Fatalf("ParsePatch failed: %v", err)
		}
		if len(p.Files) != 1 || p.Files[0].X != "a b" || p.Files[0].Y != "c d" {
			t.Fatalf("got labels (%q, %q), want (\"a b\", \"c d\")", p.Files[0].X, p.Files[0].Y)
		}
	})

	t.Run("git_binary_patch", func(t *testing.T) {
		patch := "diff --git a/x b/x\r\nGIT binary patch\r\nliteral 0\r\n"
		p, err := ParsePatch(patch)
		if err != nil {
			t.Fatalf("ParsePatch failed: %v", err)
		}
		if len(p.Files) != 1 || !p.Files[0].Binary || p.Files[0].Hunks != nil {
			t.Fatalf("got %+v, want 1 binary file", p.Files)
		}
	})

	t.Run("no_newline", func(t *testing.T) {
		patch := "--- a\r\n+++ b\r\n@@ -1 +1 @@\r\n-old\r\n\\ No newline at end of file\r\n+new\r\n\\ No newline at end of file\r\n"
		p, err := ParsePatch(patch)
		if err != nil {
			t.Fatalf("ParsePatch failed: %v", err)
		}
		edits := p.Files[0].Hunks[0].Edits
		if len(edits) != 2 || edits[0].Line != "old" || edits[1].Line != "new" {
			t.Fatalf("got edits %+v, want [\"old\", \"new\"]", edits)
		}
	})

	t.Run("no_newline_empty_line", func(t *testing.T) {
		patch := "--- a\r\n+++ b\r\n@@ -1 +1 @@\r\n-\r\n\\ No newline at end of file\r\n+new\r\n"
		if _, err := ParsePatch(patch); err == nil {
			t.Fatal("expected error for CRLF no-newline marker after empty line")
		}
	})

	t.Run("bare_cr_garbage_after_at_at", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\rgarbage\n-a\n+b\n"
		if _, err := ParsePatch(patch); err == nil {
			t.Fatal("expected malformed hunk header error for bare CR followed by garbage")
		}
	})
}

func TestParsePatchLimits(t *testing.T) {
	t.Run("maxint_end_no_overflow", func(t *testing.T) {
		patch := fmt.Sprintf("--- a\n+++ b\n@@ -%d,1 +1,1 @@\n-a\n-b\n+c\n", math.MaxInt)
		if _, err := ParsePatch(patch); err == nil {
			t.Fatal("expected error for hunk longer than header at MaxInt")
		}
	})

	t.Run("binary_repeated_and_linear", func(t *testing.T) {
		rep := strings.Repeat(" and ", 1000)
		p, err := ParsePatch("diff --git a/" + rep + " b/" + rep + "\nBinary files a/" + rep + " and b/" + rep + " differ\n")
		if err != nil || len(p.Files) != 1 || p.Files[0].X != "a/"+rep || p.Files[0].Y != "b/"+rep {
			t.Fatalf("match: got %+v, %v", p.Files, err)
		}
		rep10k := strings.Repeat(" and ", 10000)
		p, err = ParsePatch("diff --git " + rep10k + " " + rep10k + "X\nBinary files " + rep10k + " and " + rep10k + "Y differ\n")
		if err != nil || len(p.Files) != 1 || p.Files[0].X != "" {
			t.Fatalf("mismatch: got %+v, %v", p.Files, err)
		}
	})
}

func FuzzParsePatch(f *testing.F) {
	f.Add("")
	f.Add("--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n a\n-b\n+c\n")
	f.Add("@@ -0,0 +1 @@\n+a\n\\ No newline at end of file\n")
	f.Add("@@ -1,3 +1,2 @@ text\n a\n\n-b\n@@ -9 +8,0 @@\n-c\n")
	f.Add("--- \"a\\tb\\303\"\tdate\n+++ b\n")
	f.Add("--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\nOnly in b: g\ndiff -u a/h b/h\n--- a/h\n+++ b/h\n@@ -1 +1 @@\n-c\n+d\n")
	f.Add("diff --git a/f b/f\nold mode 100644\nnew mode 100755\n\n-- \nFrom 2\n--- c\n")
	f.Add("Binary files a/x and b/x differ\n")
	f.Add("diff --git a/f b/f\nGIT binary patch\nliteral 0\n\n--- a/g\n+++ b/g\n@@ -1 +1 @@\n-a\n+b\n")
	f.Fuzz(func(t *testing.T, patch string) {
		p, err := ParsePatch(patch)
		if err != nil {
			if p.Files != nil {
				t.Fatalf("ParsePatch returned non-nil files on error: %+v, %v", p.Files, err)
			}
			if _, ok := errors.AsType[*ParseError](err); !ok {
				t.Fatalf("ParsePatch error %v (%T) is not *ParseError", err, err)
			}
		}
		bp, berr := ParsePatch([]byte(patch))
		if (err == nil) != (berr == nil) || len(p.Files) != len(bp.Files) {
			t.Fatalf("[]byte parity mismatch: string=(%d, %v), bytes=(%d, %v)", len(p.Files), err, len(bp.Files), berr)
		}
		skipped, serr := ParsePatch(patch, ParseSkipBinary())
		if (err == nil) != (serr == nil) {
			t.Fatalf("ParseSkipBinary error mismatch: default=%v, skip=%v", err, serr)
		}
		for _, sf := range skipped.Files {
			if sf.Binary {
				t.Fatalf("ParseSkipBinary returned binary file: %+v", sf)
			}
		}
		lenient, lerr := ParsePatch(patch, ParseLenient())
		if err == nil && (lerr != nil || !reflect.DeepEqual(p, lenient)) {
			t.Fatalf("ParsePatch(patch, ParseLenient()) = %+v, %v, want %+v", lenient, lerr, p)
		}
		hunks, herr := ParseHunks(patch)
		if herr != nil && hunks != nil {
			t.Fatalf("ParseHunks returned non-nil hunks on error")
		}
		allHunks := append([]Hunk[string](nil), hunks...)
		for _, f := range lenient.Files {
			allHunks = append(allHunks, f.Hunks...)
		}
		for _, h := range allHunks {
			x, y := h.LineNoX, h.LineNoY
			for _, e := range h.Edits {
				if e.Op != diff.Insert {
					if e.LineNoX != x {
						t.Fatalf("edit %+v has LineNoX %d, want %d", e, e.LineNoX, x)
					}
					x++
				} else if e.LineNoX != -1 {
					t.Fatalf("insert edit %+v has LineNoX %d, want -1", e, e.LineNoX)
				}
				if e.Op != diff.Delete {
					if e.LineNoY != y {
						t.Fatalf("edit %+v has LineNoY %d, want %d", e, e.LineNoY, y)
					}
					y++
				} else if e.LineNoY != -1 {
					t.Fatalf("delete edit %+v has LineNoY %d, want -1", e, e.LineNoY)
				}
			}
			if x != h.EndLineNoX || y != h.EndLineNoY {
				t.Fatalf("hunk %+v ends at %d, %d", h, x, y)
			}
		}
	})
}

// BenchmarkParsePatch runs ParsePatch and ParseHunks on the valid diffs in testdata/parse.
func BenchmarkParsePatch(b *testing.B) {
	type input struct {
		patch []byte
		hunks bool
		opts  []ParseOption
	}
	var inputs []input
	var n int64
	for _, tc := range parseCorpusCases(b) {
		if _, ok := tc.sections["error"]; ok {
			continue
		}
		patch := []byte(tc.diff)
		inputs = append(inputs, input{patch: patch, hunks: tc.hunks, opts: tc.opts})
		n += int64(len(patch))
	}
	b.SetBytes(n)
	b.ReportAllocs()
	for b.Loop() {
		for _, in := range inputs {
			var err error
			if in.hunks {
				_, err = ParseHunks(in.patch)
			} else {
				_, err = ParsePatch(in.patch, in.opts...)
			}
			if err != nil {
				b.Fatal(err)
			}
		}
	}
}

// bytesFiles returns files with []byte lines.
func bytesFiles(files []File[string]) []File[[]byte] {
	var out []File[[]byte]
	for _, f := range files {
		fb := File[[]byte]{X: f.X, Y: f.Y, Extended: f.Extended, Binary: f.Binary}
		for _, h := range f.Hunks {
			hb := Hunk[[]byte]{LineNoX: h.LineNoX, EndLineNoX: h.EndLineNoX, LineNoY: h.LineNoY, EndLineNoY: h.EndLineNoY}
			for _, e := range h.Edits {
				hb.Edits = append(hb.Edits, Edit[[]byte]{e.Op, e.LineNoX, e.LineNoY, []byte(e.Line)})
			}
			fb.Hunks = append(fb.Hunks, hb)
		}
		out = append(out, fb)
	}
	return out
}
