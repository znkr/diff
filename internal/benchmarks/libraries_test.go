package benchmarks

import (
	"bytes"
	"path/filepath"
	"testing"

	"golang.org/x/tools/txtar"
	"znkr.io/diff/textdiff"
)

func TestImpls(t *testing.T) {
	tests := []struct {
		name string
		x, y string
	}{
		{
			name: "both_empty",
			x:    "",
			y:    "",
		},
		{
			name: "equal",
			x:    "a\nb\nc\n",
			y:    "a\nb\nc\n",
		},
		{
			name: "insert_all",
			x:    "",
			y:    "a\nb\nc\n",
		},
		{
			name: "delete_all",
			x:    "a\nb\nc\n",
			y:    "",
		},
		{
			name: "single_line_replace",
			x:    "a\n",
			y:    "b\n",
		},
		{
			name: "change_in_middle",
			x:    "1\n2\n3\n4\n5\n6\n7\n8\n9\n",
			y:    "1\n2\n3\n4\nX\n6\n7\n8\n9\n",
		},
		{
			name: "merged_hunks",
			x:    "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n",
			y:    "A\n2\n3\n4\n5\n6\n7\nB\n9\n10\n",
		},
		{
			name: "separate_hunks",
			x:    "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n",
			y:    "A\n2\n3\n4\n5\n6\n7\n8\nB\n10\n11\n",
		},
		{
			name: "insert_and_delete",
			x:    "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n",
			y:    "a\nb\nX\nY\nc\nd\ne\nf\ng\nh\nj\n",
		},
	}

	for _, impl := range Impls {
		t.Run(impl.Name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					checkDiff(t, impl, []byte(tc.x), []byte(tc.y))
				})
			}
		})
	}
}

func TestImplsTestdata(t *testing.T) {
	files, err := filepath.Glob("../../textdiff/testdata/unified/*.test")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no testdata files found")
	}
	for _, filename := range files {
		ar, err := txtar.ParseFile(filename)
		if err != nil {
			t.Fatalf("failed to parse %s: %v", filename, err)
		}
		var x, y []byte
		for _, f := range ar.Files {
			switch f.Name {
			case "x":
				x = f.Data
			case "y":
				y = f.Data
			}
		}
		if len(x)+len(y) > 64<<10 {
			continue
		}
		name := filepath.Base(filename)
		t.Run(name, func(t *testing.T) {
			for _, impl := range Impls {
				if impl.MaxSize > 0 && len(x)+len(y) > impl.MaxSize {
					continue
				}
				t.Run(impl.Name, func(t *testing.T) {
					checkDiff(t, impl, x, y)
				})
			}
		})
	}
}

func checkDiff(t *testing.T, impl Impl, x, y []byte) {
	t.Helper()

	out := impl.Diff(x, y)
	if bytes.Equal(x, y) {
		if len(out) != 0 {
			t.Fatalf("expected empty diff for equal inputs, got:\n%s", out)
		}
		return
	}

	var opts []textdiff.ParseOption
	if impl.Name == "udiff" {
		// udiff can write hunks that overlap in y.
		opts = append(opts, textdiff.ParseLenient())
	}
	p, err := textdiff.ParsePatch(out, opts...)
	if err != nil {
		t.Fatalf("ParsePatch failed: %v\ndiff:\n%s", err, out)
	}
	if len(p.Files) != 1 {
		t.Fatalf("got %d files in patch, want 1", len(p.Files))
	}
	f := p.Files[0]
	if f.X != "x" || f.Y != "y" {
		t.Fatalf("got file headers (%q, %q), want (%q, %q)", f.X, f.Y, "x", "y")
	}
	if len(f.Hunks) == 0 {
		t.Fatalf("got 0 hunks for differing inputs")
	}

	in, want := x, y
	if impl.Name == "godebug" {
		// godebug.Diff splits on '\n', adding a trailing empty line to both inputs.
		in = append(bytes.Clone(x), '\n')
		want = append(bytes.Clone(y), '\n')
	}

	got, err := textdiff.ApplyHunks(in, f.Hunks)
	if err != nil {
		t.Fatalf("textdiff.ApplyHunks failed: %v\ndiff:\n%s", err, out)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("applying diff did not produce y:\ngot:\n%q\nwant:\n%q\ndiff:\n%s", got, want, out)
	}
}
