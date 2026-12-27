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
	"testing"

	"znkr.io/diff"
)

func TestApplyHunks(t *testing.T) {
	tests := []struct {
		name string
		x, y string
		opts []Option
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
			name: "multiple_hunks",
			x:    "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n",
			y:    "A\n2\n3\n4\n5\n6\n7\n8\nB\n10\n11\n",
		},
		{
			name: "zero_context",
			x:    "1\n2\n3\n4\n5\n6\n",
			y:    "1\nX\n3\n4\nY\n6\n",
			opts: []Option{diff.Context(0)},
		},
		{
			name: "add_trailing_newline",
			x:    "a\nb",
			y:    "a\nb\n",
		},
		{
			name: "remove_trailing_newline",
			x:    "a\nb\n",
			y:    "a\nb",
		},
		{
			name: "no_trailing_newline",
			x:    "a\nb\nc",
			y:    "a\nB\nc",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name+"/string", func(t *testing.T) {
			hunks := Hunks(tc.x, tc.y, tc.opts...)
			got, err := ApplyHunks(tc.x, hunks, nil)
			if err != nil {
				t.Fatalf("ApplyHunks failed: %v", err)
			}
			if got != tc.y {
				t.Fatalf("ApplyHunks = %q, want %q", got, tc.y)
			}
		})
		t.Run(tc.name+"/bytes", func(t *testing.T) {
			xb, yb := []byte(tc.x), []byte(tc.y)
			hunks := Hunks(xb, yb, tc.opts...)
			got, err := ApplyHunks(xb, hunks, nil)
			if err != nil {
				t.Fatalf("ApplyHunks failed: %v", err)
			}
			if !bytes.Equal(got, yb) {
				t.Fatalf("ApplyHunks = %q, want %q", got, yb)
			}
		})
	}
}

func TestApplyHunksRoundtrip(t *testing.T) {
	for _, tt := range parseTests(t) {
		t.Run(tt.name, func(t *testing.T) {
			for _, st := range tt.subtests {
				t.Run(st.name+"/bytes", func(t *testing.T) {
					hunks := Hunks(tt.x, tt.y, st.opts...)
					got, err := ApplyHunks(tt.x, hunks)
					if err != nil {
						t.Fatalf("ApplyHunks failed: %v", err)
					}
					if !bytes.Equal(got, tt.y) {
						t.Fatalf("ApplyHunks did not reproduce y (got %d bytes, want %d bytes)", len(got), len(tt.y))
					}
				})
				t.Run(st.name+"/string", func(t *testing.T) {
					xs, ys := string(tt.x), string(tt.y)
					hunks := Hunks(xs, ys, st.opts...)
					got, err := ApplyHunks(xs, hunks)
					if err != nil {
						t.Fatalf("ApplyHunks failed: %v", err)
					}
					if got != ys {
						t.Fatalf("ApplyHunks did not reproduce y (got %d bytes, want %d bytes)", len(got), len(ys))
					}
				})
			}
		})
	}
}

func TestApplyHunksBytesNoAlias(t *testing.T) {
	x := []byte("a\nb\n")
	got, err := ApplyHunks(x, nil)
	if err != nil {
		t.Fatalf("ApplyHunks failed: %v", err)
	}
	got[0] = 'z'
	if x[0] != 'a' {
		t.Fatalf("mutating result modified x: x = %q", x)
	}
}

func TestApplyHunksErrors(t *testing.T) {
	x := "a\nb\nc\n"

	tests := []struct {
		name  string
		hunks []Hunk[string]
	}{
		{
			name:  "negative_line",
			hunks: []Hunk[string]{{LineNoX: -1, EndLineNoX: 1}},
		},
		{
			name:  "inverted_range",
			hunks: []Hunk[string]{{LineNoX: 2, EndLineNoX: 1}},
		},
		{
			name:  "end_out_of_bounds",
			hunks: []Hunk[string]{{LineNoX: 1, EndLineNoX: 4}},
		},
		{
			name: "overlapping_hunks",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 2, Edits: []Edit[string]{{Op: diff.Match, Line: "a\n"}, {Op: diff.Match, Line: "b\n"}}},
				{LineNoX: 1, EndLineNoX: 3, Edits: []Edit[string]{{Op: diff.Match, Line: "b\n"}, {Op: diff.Match, Line: "c\n"}}},
			},
		},
		{
			name: "match_mismatch",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 1, Edits: []Edit[string]{{Op: diff.Match, Line: "z\n"}}},
			},
		},
		{
			name: "delete_mismatch",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 1, Edits: []Edit[string]{{Op: diff.Delete, Line: "z\n"}}},
			},
		},
		{
			name: "edits_exceed_range",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 1, Edits: []Edit[string]{{Op: diff.Match, Line: "a\n"}, {Op: diff.Delete, Line: "b\n"}}},
			},
		},
		{
			name: "edits_short_of_range",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 2, Edits: []Edit[string]{{Op: diff.Match, Line: "a\n"}}},
			},
		},
		{
			name: "unknown_op",
			hunks: []Hunk[string]{
				{LineNoX: 0, EndLineNoX: 1, Edits: []Edit[string]{{Op: diff.Op(99)}}},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ApplyHunks(x, tc.hunks); err == nil {
				t.Fatalf("expected error, got nil")
			}
		})
	}
}
