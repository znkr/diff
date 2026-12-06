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

package indentheuristic

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/txtar"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

func TestApply(t *testing.T) {
	tests, err := filepath.Glob("testdata/*.test")
	if err != nil {
		t.Fatalf("Failed to read testdata: %v", err)
	}
	for _, test := range tests {
		name := strings.TrimPrefix(test, "testdata/")
		t.Run(name, func(t *testing.T) {
			ar, err := txtar.ParseFile(test)
			if err != nil {
				t.Fatalf("failed to parse test case: %v", err)
			}

			var input, want []byte
			for _, f := range ar.Files {
				switch f.Name {
				case "input":
					input = f.Data
				case "want":
					want = f.Data
				default:
					t.Fatalf("unknown file in archive: %v", f)
				}
			}

			x, y, rx, ry := parse(t, input)
			xl, yl, _ := lines.AppendSplit(nil, strings.Join(x, ""), strings.Join(y, ""), lines.SkipEdges)
			defer xl.Release()
			defer yl.Release()
			Apply(&xl, &yl, rx, ry)
			got := render(x, y, rx, ry)

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("indent heuristic produced different result.\ngot:\n%s\nwant:\n%s\ndiff\n%s", got, want, diff)
			}
		})
	}
}

func parse(t *testing.T, diff []byte) (x, y []string, rx, ry rvecs.Vec) {
	var dx, dy []int
	for line := range bytes.Lines(diff) {
		switch line[0] {
		case ' ':
			x = append(x, string(line[1:]))
			y = append(y, string(line[1:]))
		case '-':
			dx = append(dx, len(x))
			x = append(x, string(line[1:]))
		case '+':
			dy = append(dy, len(y))
			y = append(y, string(line[1:]))
		default:
			t.Fatalf("failed to parse diff: unknown prefix %q", line[0])
		}
	}
	rx, ry = rvecs.Make(len(x), len(y))
	for _, i := range dx {
		rx.Set(i)
	}
	for _, i := range dy {
		ry.Set(i)
	}
	return
}

func render(x, y []string, rx, ry rvecs.Vec) []byte {
	var b []byte
	for s, t := 0, 0; s < len(x) || t < len(y); {
		for s < len(x) && rx.Get(s) {
			b = append(b, '-')
			b = append(b, x[s]...)
			s++
		}
		for t < len(y) && ry.Get(t) {
			b = append(b, '+')
			b = append(b, y[t]...)
			t++
		}
		for s < len(x) && t < len(y) && !rx.Get(s) && !ry.Get(t) {
			b = append(b, ' ')
			b = append(b, x[s]...)
			s++
			t++
		}
	}
	return b
}
