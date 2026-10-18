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
	"znkr.io/diff/internal/benchdata"
)

// TestParseUnifiedRoundTrip checks that ParseUnified returns the hunks of the
// diff that Unified writes for the goldens.
func TestParseUnifiedRoundTrip(t *testing.T) {
	for _, tt := range parseTests(t) {
		for _, n := range []int{0, 3, 1 << 20} {
			t.Run(fmt.Sprintf("%s/context=%d", tt.name, n), func(t *testing.T) {
				t.Parallel()
				checkRoundTrip(t, tt.x, tt.y, n)
			})
		}
	}
}

// TestParseUnifiedEdgeCases checks that ParseUnified returns the hunks of the
// diff that Unified writes for inputs at the edges of the format.
func TestParseUnifiedEdgeCases(t *testing.T) {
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
	}
	for _, tt := range tests {
		for _, n := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/context=%d", tt.name, n), func(t *testing.T) {
				checkRoundTrip(t, tt.x, tt.y, n)
			})
		}
	}
}

// checkRoundTrip checks that ParseUnified returns one file with the labels
// and Hunks(x, y) for the diff that Unified writes with n lines of context.
func checkRoundTrip[T string | []byte](t *testing.T, x, y T, n int) {
	t.Helper()
	ctx := diff.Context(n)
	var want []File[T]
	if hunks := Hunks(x, y, ctx); len(hunks) > 0 {
		want = []File[T]{{X: "a/x", Y: "b/y", Hunks: hunks}}
	}
	got, err := ParseUnified(Unified(x, y, ctx, UnifiedHeader("a/x", "b/y")))
	if err != nil {
		t.Fatalf("ParseUnified(...) failed: %v", err)
	}
	// cmp.Diff takes seconds on the large testdata files, so it only runs to
	// report a difference.
	if !reflect.DeepEqual(want, got) {
		t.Errorf("ParseUnified(...) files are different (-want, +got):\n%s", cmp.Diff(want, got))
	}

	// Without UnifiedHeader, the diff is a headerless patch.
	for i := range want {
		want[i].X, want[i].Y = "", ""
	}
	got, err = ParseUnified(Unified(x, y, ctx), ParseHeaderless())
	if err != nil {
		t.Fatalf("ParseUnified(..., ParseHeaderless()) failed: %v", err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("ParseUnified(..., ParseHeaderless()) files are different (-want, +got):\n%s", cmp.Diff(want, got))
	}
}

// TestParseUnifiedFiles checks that ParseUnified returns the files of the
// concatenated diffs that Unified writes for the goldens.
func TestParseUnifiedFiles(t *testing.T) {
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
	got, err := ParseUnified(patch)
	if err != nil {
		t.Fatalf("ParseUnified(...) failed: %v", err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("ParseUnified(...) files are different (-want, +got):\n%s", cmp.Diff(want, got))
	}
}

// TestParseUnifiedHeader checks that a header written with UnifiedHeader
// parses back to the same labels.
func TestParseUnifiedHeader(t *testing.T) {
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
		files, err := ParseUnified(d)
		if err != nil {
			t.Errorf("ParseUnified(%q) failed: %v", d, err)
			continue
		}
		if len(files) != 1 || files[0].X != label || files[0].Y != "y/"+label {
			t.Errorf("ParseUnified(%q) = %+v, want one file with labels %q, %q", d, files, label, "y/"+label)
		}
	}
}

// TestParseUnifiedCorpus checks ParseUnified on the diffs in testdata/parse,
// written by git diff, GNU diff, BSD diff and by hand. Each diff is parsed in
// the mode of the mode section, "headerless" or "lenient", or in the default mode,
// and either fails with the expected error, or has the expected files and
// turns the x of each file into its y.
func TestParseUnifiedCorpus(t *testing.T) {
	archives, err := filepath.Glob("testdata/parse/*.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, archive := range archives {
		t.Run(strings.TrimSuffix(filepath.Base(archive), ".test"), func(t *testing.T) {
			ar, err := txtar.ParseFile(archive)
			if err != nil {
				t.Fatal(err)
			}
			sections := make(map[string]string)
			for _, f := range ar.Files {
				name, data := f.Name, string(f.Data)
				if n, ok := strings.CutSuffix(name, "-noeol"); ok {
					name, data = n, strings.TrimSuffix(data, "\n")
				}
				sections[name] = data
			}

			d := sections["diff"]
			var opts []ParseOption
			switch mode := strings.TrimSuffix(sections["mode"], "\n"); mode {
			case "":
			case "headerless":
				opts = append(opts, ParseHeaderless())
			case "lenient":
				opts = append(opts, ParseLenient())
			default:
				t.Fatalf("unknown mode %q", mode)
			}
			files, err := ParseUnified(d, opts...)
			filesb, errb := ParseUnified([]byte(d), opts...)
			if fmt.Sprint(errb) != fmt.Sprint(err) || !reflect.DeepEqual(filesb, bytesFiles(files)) {
				t.Errorf("ParseUnified([]byte(diff)) = %+v, %v, want the result of ParseUnified(diff) = %+v, %v", filesb, errb, files, err)
			}

			if len(opts) == 0 {
				checkLenient(t, d, files, err)
			}

			if want, ok := sections["error"]; ok {
				if want = strings.TrimSuffix(want, "\n"); fmt.Sprint(err) != want {
					t.Errorf("ParseUnified(diff) error = %v, want %q", err, want)
				}
				if files != nil {
					t.Errorf("ParseUnified(diff) = %+v with an error, want nil", files)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseUnified(diff) failed: %v", err)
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
				t.Errorf("ParseUnified(diff) files without hunks are different (-want, +got):\n%s", diff)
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
				got, err := applyHunks(sections["x"+suffix], f.Hunks)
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

// checkLenient checks that ParseUnified in the lenient mode returns files for
// a patch that ParseUnified returns files and no error for.
func checkLenient(t *testing.T, patch string, files []File[string], err error) {
	t.Helper()
	if err != nil {
		return
	}
	if got, err := ParseUnified(patch, ParseLenient()); err != nil || !reflect.DeepEqual(got, files) {
		t.Errorf("ParseUnified(diff, ParseLenient()) = %+v, %v, want %+v", got, err, files)
	}
}

// TestParseUnifiedLenient checks ParseUnified in the lenient mode on patches
// that the default mode rejects.
func TestParseUnifiedLenient(t *testing.T) {
	tests := []struct {
		name   string
		patch  string
		labels []string // Labels of the files, two per file.
		err    string
	}{
		{
			name:   "only-in",
			patch:  "diff -u -r a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\n+b\nOnly in b: g\ndiff -u -r a/h b/h\n--- a/h\n+++ b/h\n@@ -1 +1 @@\n-c\n+d\n",
			labels: []string{"a/f", "b/f", "a/h", "b/h"},
		},
		{
			name:   "trailing-text",
			patch:  "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n\nthanks\n",
			labels: []string{"a", "b"},
		},
		{
			name:   "text-after-git-header",
			patch:  "diff --git a/f b/f\nold mode 100644\nnew mode 100755\n\ncommit 2\n\ndiff --git a/g b/g\n--- a/g\n+++ b/g\n@@ -1 +1 @@\n-a\n+b\n",
			labels: []string{"", "", "a/g", "b/g"},
		},
		{
			name:   "two-mails",
			patch:  "From 1\n\n---\ndiff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\n+b\n-- \n2.54\n\nFrom 2\n\n---\ndiff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-b\n+c\n-- \n2.54\n",
			labels: []string{"a/f", "b/f", "a/f", "b/f"},
		},
		{
			name:   "missing-plus",
			patch:  "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n--- c\ntext\n",
			labels: []string{"a", "b"},
		},
		{
			name:   "overlap-in-y",
			patch:  "--- a\n+++ b\n@@ -1 +1,2 @@\n-a\n+b\n+c\n@@ -3 +2 @@\n-d\n+e\n",
			labels: []string{"a", "b"},
		},
		{
			name:  "overlap-in-x",
			patch: "--- a\n+++ b\n@@ -1,2 +1,2 @@\n-a\n+b\n c\n@@ -2 +3 @@\n-c\n+d\n",
			err:   "line 7: hunk overlaps the previous hunk",
		},
		{
			name:  "hunk-without-header",
			patch: "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ntext\n@@ -3 +3 @@\n-c\n+d\n",
			err:   "line 7: hunk without file header",
		},
		{
			name:  "hunk-after-diff-line",
			patch: "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ndiff -u x y\n@@ -3 +3 @@\n-c\n+d\n",
			err:   "line 7: hunk without file header",
		},
		{
			name:   "binary",
			patch:  "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ndiff -r a/x b/x\nBinary files a/x and b/x differ\n",
			labels: []string{"a", "b", "a/x", "b/x"},
		},
		{
			name:   "binary-after-hunk",
			patch:  "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\nBinary files a/x and b/x differ\n--- c\n+++ d\n@@ -1 +1 @@\n-c\n+d\n",
			labels: []string{"a", "b", "a/x", "b/x", "c", "d"},
		},
		{
			name:   "binary-first",
			patch:  "Binary files a/x and b/x differ\n--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n",
			labels: []string{"a/x", "b/x", "a", "b"},
		},
		{
			name:   "header-only-before-text",
			patch:  "--- a\n+++ b\ntrailing prose\n",
			labels: []string{"a", "b"},
		},
		{
			name:   "header-only-multi-file",
			patch:  "--- a\n+++ b\n--- c\n+++ d\n@@ -1 +1 @@\n-x\n+y\n",
			labels: []string{"a", "b", "c", "d"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, err := ParseUnified(tt.patch, ParseLenient())
			if tt.err != "" {
				if fmt.Sprint(err) != tt.err {
					t.Errorf("ParseUnified(...) error = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseUnified(...) failed: %v", err)
			}
			var labels []string
			for _, f := range files {
				labels = append(labels, f.X, f.Y)
			}
			if !slices.Equal(labels, tt.labels) {
				t.Errorf("ParseUnified(...) labels = %q, want %q", labels, tt.labels)
			}
		})
	}
}

// TestParseUnifiedCopies checks that the labels and extended header lines
// parsed from a []byte patch do not change when the patch does, and that the
// lines of the edits do.
func TestParseUnifiedCopies(t *testing.T) {
	patch := []byte("diff --git a/x b/x\nindex 1..2\n--- old\t2026-01-02\n+++ \"new\"\n@@ -1 +1 @@\n-a\n+b\n")
	files, err := ParseUnified(patch)
	if err != nil || len(files) != 1 {
		t.Fatalf("ParseUnified(...) = %+v, %v, want one file", files, err)
	}
	for i := range patch {
		patch[i] = 'X'
	}
	f := files[0]
	if want := []string{"diff --git a/x b/x", "index 1..2"}; f.X != "old" || f.Y != "new" || !slices.Equal(f.Extended, want) {
		t.Errorf("file = %q, %q, %q after changing the patch, want %q, %q, %q", f.X, f.Y, f.Extended, "old", "new", want)
	}
	if got := string(f.Hunks[0].Edits[0].Line); got != "XX" {
		t.Errorf("first line = %q after changing the patch, want %q", got, "XX")
	}
}

// TestParseUnifiedAllocation checks that a malformed patch does not allocate
// memory for more edits than it has lines.
func TestParseUnifiedAllocation(t *testing.T) {
	for _, patch := range []string{
		"@@ -1 +1 @@\n" + strings.Repeat("\n", 1<<20),
		"@@ -1,1000000000 +1,1000000000 @@\n-a\n",
		"@@ -1,1000000 +1,1000000 @@\nX\n" + strings.Repeat("\n", 1<<20),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := ParseUnified(patch, ParseHeaderless()); err == nil {
			t.Fatalf("ParseUnified(%.40q) succeeded, want an error", patch)
		}
		runtime.ReadMemStats(&after)
		// Cap at 512 KiB (well below the 40+ MiB an unguarded preallocation would take).
		if n := after.TotalAlloc - before.TotalAlloc; n > 1<<19 {
			t.Errorf("ParseUnified(%.40q) allocated %d bytes, want at most %d", patch, n, 1<<19)
		}
	}
}

func TestParseUnifiedSecurityAndErrors(t *testing.T) {
	t.Run("ParseError", func(t *testing.T) {
		files, err := ParseUnified("--- a\n+++ b\n@@ bad @@\n")
		if files != nil {
			t.Fatalf("files = %+v, want nil on error", files)
		}
		pe, ok := errors.AsType[*ParseError](err)
		if !ok || pe.Line != 3 || pe.Msg == "" {
			t.Fatalf("err = %v (%T), want *ParseError at line 3", err, err)
		}
	})

	t.Run("binary_files_and_skip_binary", func(t *testing.T) {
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
			"literal 3",
			"KcmZQzWC8#H2LJ>B",
			"",
			"--- a/b.txt",
			"+++ b/b.txt",
			"@@ -1 +1 @@",
			"-x",
			"+y",
			"",
		}, "\n")
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified failed: %v", err)
		}
		if len(files) != 5 {
			t.Fatalf("len(files) = %d, want 5: %+v", len(files), files)
		}
		if !files[0].Binary || files[0].X != "a/img.png" || files[0].Y != "b/img.png" || files[0].Hunks != nil {
			t.Errorf("files[0] = %+v, want binary img.png", files[0])
		}
		if files[1].Binary || files[1].X != "a/a.txt" || len(files[1].Hunks) != 1 {
			t.Errorf("files[1] = %+v, want text a.txt", files[1])
		}
		if !files[2].Binary || files[2].X != "a/raw.bin" || files[2].Y != "b/raw.bin" {
			t.Errorf("files[2] = %+v, want binary raw.bin", files[2])
		}
		if !files[3].Binary || files[3].X != "" || len(files[3].Extended) != 1 {
			t.Errorf("files[3] = %+v, want GIT binary patch p.bin", files[3])
		}
		if files[4].Binary || files[4].X != "a/b.txt" || len(files[4].Hunks) != 1 {
			t.Errorf("files[4] = %+v, want text b.txt", files[4])
		}

		skipped, err := ParseUnified(patch, ParseSkipBinary())
		if err != nil {
			t.Fatalf("ParseUnified(ParseSkipBinary) failed: %v", err)
		}
		if len(skipped) != 2 || skipped[0].X != "a/a.txt" || skipped[1].X != "a/b.txt" {
			t.Errorf("skipped = %+v, want [a/a.txt, a/b.txt]", skipped)
		}
	})

	t.Run("lenient_diff_followed_by_non_hunk_at_at", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\n-old\n+new\ndiff summary:\n@@ not a hunk\n"
		files, err := ParseUnified(patch, ParseLenient())
		if err != nil {
			t.Fatalf("ParseUnified(ParseLenient) failed: %v", err)
		}
		if len(files) != 1 || len(files[0].Hunks) != 1 {
			t.Fatalf("got %+v, want 1 file with 1 hunk", files)
		}
	})

	t.Run("binary_after_signature_and_trailing_text", func(t *testing.T) {
		if _, err := ParseUnified("Binary files a and b differ\njunk\n"); err == nil || err.Error() != "line 2: unexpected text after binary diff" {
			t.Errorf("trailing text after binary = %v, want unexpected text after binary diff", err)
		}
		if _, err := ParseUnified("--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y\n-- \n2.45\nBinary files c and d differ\n"); err == nil || err.Error() != "line 8: patch after signature" {
			t.Errorf("binary after signature = %v, want patch after signature", err)
		}
	})

	t.Run("trailing_backslash_without_space_in_lenient", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\n-old\n+new\n\\section{Summary}\n"
		files, err := ParseUnified(patch, ParseLenient())
		if err != nil {
			t.Fatalf("ParseUnified failed: %v", err)
		}
		if got := files[0].Hunks[0].Edits[1].Line; got != "new\n" {
			t.Errorf("last edit line = %q, want %q", got, "new\n")
		}
	})

	t.Run("multi_file_header_only", func(t *testing.T) {
		for _, patch := range []string{
			"--- a\n+++ b\n--- c\n+++ d\n@@ -1 +1 @@\n-x\n+y\n",
			"--- a\n+++ b\ndiff --git a/c b/c\n--- a/c\n+++ b/c\n@@ -1 +1 @@\n-x\n+y\n",
			"--- a\n+++ b\n-- \n2.45.0\n",
		} {
			files, err := ParseUnified(patch)
			if err != nil {
				t.Errorf("ParseUnified(%q) failed: %v", patch, err)
				continue
			}
			if len(files) == 0 || files[0].X != "a" || files[0].Y != "b" || len(files[0].Hunks) != 0 {
				t.Errorf("ParseUnified(%q) first file = %+v, want header-only a/b", patch, files)
			}
		}
	})

	t.Run("single_sided_eof_rejects_future_line", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\n-old\n\\ No newline at end of file\n+new\n@@ -999,0 +2 @@\n+more\n"
		if _, err := ParseUnified(patch); err == nil {
			t.Fatalf("ParseUnified accepted hunk past EOF in x")
		}
	})
}

func FuzzParseUnified(f *testing.F) {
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
		files, err := ParseUnified(patch)
		if err != nil {
			if files != nil {
				t.Fatalf("ParseUnified returned non-nil files on error: %+v, %v", files, err)
			}
			if _, ok := errors.AsType[*ParseError](err); !ok {
				t.Fatalf("ParseUnified error %v (%T) is not *ParseError", err, err)
			}
		}
		bfiles, berr := ParseUnified([]byte(patch))
		if (err == nil) != (berr == nil) || len(files) != len(bfiles) {
			t.Fatalf("[]byte parity mismatch: string=(%d, %v), bytes=(%d, %v)", len(files), err, len(bfiles), berr)
		}
		skipped, serr := ParseUnified(patch, ParseSkipBinary())
		if (err == nil) != (serr == nil) {
			t.Fatalf("ParseSkipBinary error mismatch: default=%v, skip=%v", err, serr)
		}
		for _, sf := range skipped {
			if sf.Binary {
				t.Fatalf("ParseSkipBinary returned binary file: %+v", sf)
			}
		}
		lenient, lerr := ParseUnified(patch, ParseLenient())
		if err == nil && (lerr != nil || !reflect.DeepEqual(files, lenient)) {
			t.Fatalf("ParseUnified(patch, ParseLenient()) = %+v, %v, want %+v", lenient, lerr, files)
		}
		headerless, herr := ParseUnified(patch, ParseHeaderless())
		if herr != nil && headerless != nil {
			t.Fatalf("ParseUnified(ParseHeaderless) returned non-nil files on error")
		}
		if len(headerless) > 1 || len(headerless) == 1 && (headerless[0].X != "" || headerless[0].Y != "" || headerless[0].Extended != nil) {
			t.Fatalf("ParseUnified(patch, ParseHeaderless()) = %+v, want at most one file without a header", headerless)
		}
		for _, f := range slices.Concat(lenient, headerless) {
			for _, h := range f.Hunks {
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
		}
	})
}

// BenchmarkParseUnified runs ParseUnified on the output of Unified for the
// inputs of package benchdata. The full variants use a context larger than
// the input, so every line is a body line. The mixed variant parses the diffs
// of all inputs of package textdiff and internal/benchmarks.
func BenchmarkParseUnified(b *testing.B) {
	for _, name := range benchdata.Names {
		for _, c := range []struct {
			mode string
			opts []Option
		}{
			{"default", nil},
			{"full", []Option{diff.Context(1 << 30)}},
		} {
			b.Run(name+"/"+c.mode, func(b *testing.B) {
				x, y := benchdata.Load(b, name)
				patch := Unified(x, y, c.opts...)
				b.SetBytes(int64(len(patch)))
				b.ReportAllocs()
				for b.Loop() {
					if _, err := ParseUnified(patch, ParseHeaderless()); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
	b.Run("mixed", func(b *testing.B) {
		var patches [][]byte
		var n int64
		for _, p := range benchdata.All(b, 1<<30) {
			patch := Unified(p.X, p.Y)
			patches = append(patches, patch)
			n += int64(len(patch))
		}
		b.SetBytes(n)
		b.ReportAllocs()
		for b.Loop() {
			for _, patch := range patches {
				if _, err := ParseUnified(patch, ParseHeaderless()); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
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

// applyHunks returns x with hunks applied at their exact positions.
func applyHunks(x string, hunks []Hunk[string]) (string, error) {
	xl := slices.Collect(strings.Lines(x))
	var b strings.Builder
	pos := 0
	for _, h := range hunks {
		b.WriteString(strings.Join(xl[pos:h.LineNoX], ""))
		for _, e := range h.Edits {
			if e.Op != diff.Insert && xl[e.LineNoX] != e.Line {
				return "", fmt.Errorf("line %d is %q, hunk has %q", e.LineNoX, xl[e.LineNoX], e.Line)
			}
			if e.Op != diff.Delete {
				b.WriteString(e.Line)
			}
		}
		pos = h.EndLineNoX
	}
	b.WriteString(strings.Join(xl[pos:], ""))
	return b.String(), nil
}

func TestParseUnifiedRegressions(t *testing.T) {
	t.Run("single_sided_eof_allows_other_side_hunk", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1,1 +0,0 @@\n-old\n\\ No newline at end of file\n@@ -1,0 +1,1 @@\n+new\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified failed: %v", err)
		}
		if len(files) != 1 || len(files[0].Hunks) != 2 {
			t.Fatalf("got %+v, want 1 file with 2 hunks", files)
		}
	})

	t.Run("maxint_end_no_overflow", func(t *testing.T) {
		patch := fmt.Sprintf("--- a\n+++ b\n@@ -%d,1 +1,1 @@\n-a\n-b\n+c\n", math.MaxInt)
		if _, err := ParseUnified(patch); err == nil {
			t.Fatal("expected error for hunk longer than header at MaxInt")
		}
	})

	t.Run("trailing_garbage_attached_to_at_at", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@garbage\n-a\n+b\n"
		if _, err := ParseUnified(patch); err == nil {
			t.Fatal("expected malformed hunk header error")
		}
	})

	t.Run("tab_after_at_at", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\tfunc foo()\n-a\n+b\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified with tab after @@ failed: %v", err)
		}
		if len(files) != 1 || len(files[0].Hunks) != 1 {
			t.Fatalf("got %+v, want 1 file with 1 hunk", files)
		}
	})

	t.Run("lenient_skips_prose_starting_with_at_at", func(t *testing.T) {
		patch := "@@ note: preamble\n--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ntrailing text\n@@ note: epilogue\n"
		files, err := ParseUnified(patch, ParseLenient())
		if err != nil {
			t.Fatalf("ParseUnified(ParseLenient) failed: %v", err)
		}
		if len(files) != 1 || len(files[0].Hunks) != 1 {
			t.Fatalf("got %+v, want 1 file with 1 hunk", files)
		}
	})

	t.Run("crlf_headers_and_empty_context", func(t *testing.T) {
		patch := "--- \"a b\"\r\n+++ \"c d\"\r\n@@ -1,2 +1,2 @@\r\n\r\n-a\r\n+b\r\n-- \r\n2.45.0\r\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified CRLF failed: %v", err)
		}
		if len(files) != 1 || files[0].X != "a b" || files[0].Y != "c d" {
			t.Fatalf("got labels (%q, %q), want (\"a b\", \"c d\")", files[0].X, files[0].Y)
		}
	})

	t.Run("crlf_git_binary_patch", func(t *testing.T) {
		patch := "diff --git a/x b/x\r\nGIT binary patch\r\nliteral 0\r\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified CRLF binary patch failed: %v", err)
		}
		if len(files) != 1 || !files[0].Binary || files[0].Hunks != nil {
			t.Fatalf("got %+v, want 1 binary file", files)
		}
	})

	t.Run("crlf_no_newline", func(t *testing.T) {
		patch := "--- a\r\n+++ b\r\n@@ -1 +1 @@\r\n-old\r\n\\ No newline at end of file\r\n+new\r\n\\ No newline at end of file\r\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified CRLF no-newline failed: %v", err)
		}
		edits := files[0].Hunks[0].Edits
		if len(edits) != 2 || edits[0].Line != "old" || edits[1].Line != "new" {
			t.Fatalf("got edits %+v, want [\"old\", \"new\"]", edits)
		}
	})

	t.Run("crlf_no_newline_empty_line", func(t *testing.T) {
		patch := "--- a\r\n+++ b\r\n@@ -1 +1 @@\r\n-\r\n\\ No newline at end of file\r\n+new\r\n"
		if _, err := ParseUnified(patch); err == nil {
			t.Fatal("expected error for CRLF no-newline marker after empty line")
		}
	})

	t.Run("lf_trailing_cr_no_newline_roundtrip", func(t *testing.T) {
		checkRoundTrip(t, "old\r", "new\r", 3)
	})

	t.Run("binary_files_with_and_in_name", func(t *testing.T) {
		tests := []struct {
			name  string
			patch string
			wantX string
			wantY string
		}{
			{
				name:  "git_same_name",
				patch: "diff --git a/bread and butter.png b/bread and butter.png\nindex 123..456 100644\nBinary files a/bread and butter.png and b/bread and butter.png differ\n",
				wantX: "a/bread and butter.png",
				wantY: "b/bread and butter.png",
			},
			{
				name:  "git_renamed",
				patch: "diff --git a/x and y.bin b/p and q.bin\nBinary files a/x and y.bin and b/p and q.bin differ\n",
				wantX: "a/x and y.bin",
				wantY: "b/p and q.bin",
			},
			{
				name:  "standalone_ab_prefix",
				patch: "Binary files a/bread and butter.png and b/bread and butter.png differ\n",
				wantX: "a/bread and butter.png",
				wantY: "b/bread and butter.png",
			},
			{
				name:  "new_file_dev_null",
				patch: "Binary files /dev/null and b/bread and butter.png differ\n",
				wantX: "/dev/null",
				wantY: "b/bread and butter.png",
			},
			{
				name:  "deleted_file_dev_null",
				patch: "Binary files a/bread and butter.png and /dev/null differ\n",
				wantX: "a/bread and butter.png",
				wantY: "/dev/null",
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				files, err := ParseUnified(tc.patch)
				if err != nil {
					t.Fatalf("ParseUnified failed: %v", err)
				}
				if len(files) != 1 || !files[0].Binary || files[0].X != tc.wantX || files[0].Y != tc.wantY {
					t.Fatalf("got %+v, want Binary=true X=%q Y=%q", files, tc.wantX, tc.wantY)
				}
			})
		}
	})

	t.Run("git_binary_diff_position", func(t *testing.T) {
		patch := "diff --git a/x b/x\nBinary files a/x and b/x differ\ndiff -u a/y b/y\n--- a/y\n+++ b/y\n@@ -1 +1 @@\n-1\n+2\n"
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified git binary + gnu diff failed: %v", err)
		}
		if len(files) != 2 || !files[0].Binary || files[1].Binary {
			t.Fatalf("got %+v, want [binary, text]", files)
		}

		bad := "diff --git a/x b/x\nBinary files a/x and b/x differ\ngarbage\n"
		_, err = ParseUnified(bad)
		if err == nil || !strings.Contains(err.Error(), "unexpected text after binary diff") {
			t.Fatalf("got err %v, want unexpected text after binary diff", err)
		}
	})

	t.Run("hunk_header_bare_cr_garbage", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1 +1 @@\rgarbage\n-a\n+b\n"
		if _, err := ParseUnified(patch); err == nil {
			t.Fatal("expected malformed hunk header error for bare CR followed by garbage")
		}
	})

	t.Run("single_sided_eof_rejects_other_side_gap", func(t *testing.T) {
		patch := "--- a\n+++ b\n@@ -1,1 +0,0 @@\n-old\n\\ No newline at end of file\n@@ -1,0 +10,1 @@\n+new\n"
		if _, err := ParseUnified(patch); err == nil {
			t.Fatal("expected hunk after end of file error for non-zero Y gap after X EOF")
		}
	})

	t.Run("nil_options_and_last_wins", func(t *testing.T) {
		headerless := "@@ -1 +1 @@\n-a\n+b\n"
		files, err := ParseUnified(headerless, nil, ParseLenient(), nil, ParseHeaderless(), nil)
		if err != nil || len(files) != 1 || len(files[0].Hunks) != 1 {
			t.Fatalf("ParseLenient then ParseHeaderless = %+v, %v; want 1 file, nil err", files, err)
		}
		lenient := "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\ntrailing\n"
		files, err = ParseUnified(lenient, ParseHeaderless(), nil, ParseLenient())
		if err != nil || len(files) != 1 || len(files[0].Hunks) != 1 {
			t.Fatalf("ParseHeaderless then ParseLenient = %+v, %v; want 1 file, nil err", files, err)
		}
	})

	t.Run("bytes_edit_line_clipped", func(t *testing.T) {
		patch := []byte("--- a\n+++ b\n@@ -1,2 +1,2 @@\n-foo\n+bar\n baz\n")
		orig := string(patch)
		files, err := ParseUnified(patch)
		if err != nil {
			t.Fatalf("ParseUnified failed: %v", err)
		}
		e0 := files[0].Hunks[0].Edits[0]
		if cap(e0.Line) != len(e0.Line) {
			t.Fatalf("cap(e0.Line) = %d, want %d", cap(e0.Line), len(e0.Line))
		}
		_ = append(e0.Line, 'X')
		if string(patch) != orig {
			t.Fatalf("appending to Edit.Line mutated patch: got %q, want %q", patch, orig)
		}
	})
}
