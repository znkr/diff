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

package impls

import (
	"bytes"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"znkr.io/diff/textdiff"
)

func TestSelectVariants(t *testing.T) {
	variantNames := func(vs []Variant) []string {
		names := make([]string, len(vs))
		for i, v := range vs {
			names[i] = v.Name
		}
		return names
	}

	allNames := variantNames(AllVariants())
	defaultWant := []string{"znkr", "znkr-indent", "znkr-minimal", "go-internal", "udiff"}
	if HasFFI {
		defaultWant = []string{
			"znkr", "znkr-indent", "znkr-minimal", "go-internal", "udiff",
			"imara-hist", "imara-hist-indent", "similar", "xdiff-hist", "xdiff-hist-indent",
		}
	}

	tests := []struct {
		name string
		tags []string
		want []string
	}{
		{
			name: "nil",
			tags: nil,
			want: allNames,
		},
		{
			name: "empty",
			tags: []string{},
			want: allNames,
		},
		{
			name: "all",
			tags: []string{"all"},
			want: allNames,
		},
		{
			name: "all_in_list",
			tags: []string{"udiff", "all"},
			want: allNames,
		},
		{
			name: "default",
			tags: []string{"default"},
			want: defaultWant,
		},
		{
			name: "znkr",
			tags: []string{"znkr"},
			want: []string{"znkr", "znkr-indent", "znkr-minimal"},
		},
		{
			name: "set_and_variant",
			tags: []string{"znkr", "udiff"},
			want: []string{"znkr", "znkr-indent", "znkr-minimal", "udiff"},
		},
		{
			name: "deduplication",
			tags: []string{"znkr", "znkr-indent", "udiff", "udiff"},
			want: []string{"znkr", "znkr-indent", "znkr-minimal", "udiff"},
		},
		{
			name: "single_variant",
			tags: []string{"udiff"},
			want: []string{"udiff"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SelectVariants(tc.tags)
			if err != nil {
				t.Fatalf("SelectVariants(%q) error = %v", tc.tags, err)
			}
			if names := variantNames(got); !slices.Equal(names, tc.want) {
				t.Fatalf("SelectVariants(%q) = %v, want %v", tc.tags, names, tc.want)
			}
		})
	}

	t.Run("unknown_name", func(t *testing.T) {
		_, err := SelectVariants([]string{"znkr", "nonexistent"})
		if err == nil {
			t.Fatal("expected error for unknown variant name")
		}
		if want := `unknown variant "nonexistent"`; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})
}

func TestMeasureFile(t *testing.T) {
	t.Run("skip_and_fail", func(t *testing.T) {
		variants := []Variant{
			{
				Name:    "skipped",
				MaxSize: 1,
				Run: func(_, _ string, samples []time.Duration) (int, int) {
					for i := range samples {
						samples[i] = 100 * time.Nanosecond
					}
					return len(samples), 5
				},
			},
			{
				Name: "failing",
				Run: func(_, _ string, _ []time.Duration) (int, int) {
					return -1, -1
				},
			},
			{
				Name: "ok",
				Run: func(_, _ string, samples []time.Duration) (int, int) {
					for i := range samples {
						samples[i] = 50 * time.Nanosecond
					}
					return len(samples), 3
				},
			},
		}
		got := MeasureFile(variants, rand.New(rand.NewPCG(1, 2)), "a\n", "b\n")

		if want := (Result{Skipped: true}); got[0] != want {
			t.Errorf("skipped: got %+v, want %+v", got[0], want)
		}
		if got[1].Err == nil || got[1].Skipped || got[1].Duration != 0 || got[1].Edits != 0 {
			t.Errorf("failing: got %+v, want non-nil Err with zero fields", got[1])
		}
		if want := (Result{Duration: 50 * time.Nanosecond, Edits: 3}); got[2] != want {
			t.Errorf("ok: got %+v, want %+v", got[2], want)
		}
	})

	t.Run("even_sample_median", func(t *testing.T) {
		// 1 warmup + 5 draws; 1 draw fails leaving 4 samples [10, 20, 40, 100].
		// Median of 4 samples is (20+40)/2 = 30.
		draws := []time.Duration{999, 100, -1, 10, 40, 20}
		call := 0
		variants := []Variant{
			{
				Name: "partial",
				Run: func(_, _ string, samples []time.Duration) (int, int) {
					n := runDraws(samples, func() time.Duration {
						d := draws[call]
						call++
						return d
					})
					return n, 2
				},
			},
		}
		got := MeasureFile(variants, nil, "a\n", "b\n")
		want := []Result{{Duration: 30, Edits: 2}}
		if !slices.Equal(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
}

func TestAllVariantsIndependent(t *testing.T) {
	v1 := AllVariants()
	v2 := AllVariants()
	oldStr, newStr := "a\nb\nc\n", "a\nX\nc\n"

	var wg sync.WaitGroup
	for _, variants := range [][]Variant{v1, v2} {
		wg.Add(1)
		go func(vs []Variant) {
			defer wg.Done()
			var samples [5]time.Duration
			for _, v := range vs {
				n, ed := v.Run(oldStr, newStr, samples[:])
				if n != len(samples) || ed <= 0 {
					t.Errorf("%s: got n=%d edits=%d, want n=%d edits>0", v.Name, n, ed, len(samples))
				}
			}
		}(variants)
	}
	wg.Wait()
}

func TestAdapters(t *testing.T) {
	adapters := []struct {
		name string
		diff func(x, y []byte) []byte
	}{
		{
			name: "diffmatchpatch",
			diff: func(x, y []byte) []byte {
				return appendDMP(nil, string(x), string(y))
			},
		},
		{
			name: "mb0",
			diff: func(x, y []byte) []byte {
				return appendMb0(nil, x, y)
			},
		},
	}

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
		{
			name: "no_trailing_newline_y",
			x:    "a\n",
			y:    "b",
		},
		{
			name: "no_trailing_newline_x",
			x:    "a",
			y:    "b\n",
		},
		{
			name: "no_trailing_newline_both",
			x:    "a\nb",
			y:    "a\nc",
		},
		{
			name: "no_trailing_newline_context",
			x:    "a\nb",
			y:    "x\nb",
		},
		{
			name: "add_trailing_newline",
			x:    "a\nb",
			y:    "a\nb\n",
		},
	}

	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					checkDiff(t, adapter.diff, []byte(tc.x), []byte(tc.y))
				})
			}
		})
	}
}

func checkDiff(t *testing.T, diffFn func(x, y []byte) []byte, x, y []byte) {
	t.Helper()

	out := diffFn(x, y)
	if bytes.Equal(x, y) {
		if len(out) != 0 {
			t.Fatalf("expected empty diff for equal inputs, got:\n%s", out)
		}
		return
	}

	p, err := textdiff.ParsePatch(out)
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

	got, err := textdiff.ApplyHunks(x, f.Hunks)
	if err != nil {
		t.Fatalf("textdiff.ApplyHunks failed: %v\ndiff:\n%s", err, out)
	}
	if !bytes.Equal(got, y) {
		t.Fatalf("applying diff did not produce y:\ngot:\n%q\nwant:\n%q\ndiff:\n%s", got, y, out)
	}
}
