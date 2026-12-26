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

func TestMatchNesting(t *testing.T) {
	hasSpan := func(spans [][2]int, a, b int) bool {
		for _, s := range spans {
			if s[0] == a && s[1] == b {
				return true
			}
		}
		return false
	}

	// 1. Go with stray `{` in string literal (self-healing bracket stack).
	goSrc := []string{
		"func foo() {\n",
		"    s := \"{\"\n",
		"    bar()\n",
		"}\n",
	}
	resGo := MatchNestingStrings(goSrc, &defaultCloserModel, true)
	if !hasSpan(resGo.Spans, 0, 3) {
		t.Errorf("Go self-healing failed: spans=%v", resGo.Spans)
	}

	// 2. Python nested indent blocks followed by sibling statement.
	pySrc := []string{
		"def foo():\n",
		"    if cond:\n",
		"        work()\n",
		"print('after')\n",
	}
	resPy := MatchNestingStrings(pySrc, &defaultCloserModel, true)
	if !hasSpan(resPy.Spans, 0, 2) || !hasSpan(resPy.Spans, 1, 2) {
		t.Errorf("Python indent spans wrong: got %v, want [0,2] and [1,2]", resPy.Spans)
	}

	// 3. Shell `if ... fi` and Ruby `def ... end` (zero hardcoded keywords).
	shSrc := []string{
		"if [ -f x ]; then\n",
		"  echo hi\n",
		"fi\n",
		"\n",
		"if [ -f y ]; then\n",
		"  echo bye\n",
		"fi\n",
	}
	resSh := MatchNestingStrings(shSrc, &defaultCloserModel, true)
	if !hasSpan(resSh.Spans, 0, 2) || !hasSpan(resSh.Spans, 4, 6) {
		t.Errorf("Shell spans wrong: got %v, want [0,2] and [4,6]", resSh.Spans)
	}
	rbSrc := []string{
		"def foo(x)\n",
		"  bar(x)\n",
		"end\n",
		"\n",
		"def baz(y)\n",
		"  qux(y)\n",
		"end\n",
	}
	resRb := MatchNestingStrings(rbSrc, &defaultCloserModel, true)
	if !hasSpan(resRb.Spans, 0, 2) || !hasSpan(resRb.Spans, 4, 6) {
		t.Errorf("Ruby spans wrong: got %v, want [0,2] and [4,6]", resRb.Spans)
	}

	// 4. HTML self-healing across `<br>`, C block comment, heredoc, and
	// ignoring C++ generic `vector<int>` as a markup tag.
	mixSrc := []string{
		"<div>\n",
		"  <br>\n",
		"  <p>hi</p>\n",
		"</div>\n",
		"/* start\n",
		" * mid\n",
		" */\n",
		"msg = <<'END'\n",
		"hello\n",
		"END\n",
		"std::vector<int> xs;\n",
		"return xs;\n",
	}
	resMix := MatchNestingStrings(mixSrc, &defaultCloserModel, true)
	if !hasSpan(resMix.Spans, 0, 3) || !hasSpan(resMix.Spans, 4, 6) || !hasSpan(resMix.Spans, 7, 9) {
		t.Errorf("HTML/comment/heredoc spans wrong: got %v", resMix.Spans)
	}
	if resMix.IsOpener[10] {
		t.Errorf("C++ generic vector<int> should not be marked as markup opener")
	}
}

func TestApplyMultiLanguage(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name: "ruby_method_add",
			input: "" +
				" def foo\n" +
				"   a()\n" +
				"+end\n" +
				"+\n" +
				"+def bar\n" +
				"+  b()\n" +
				" end\n",
			want: "" +
				" def foo\n" +
				"   a()\n" +
				" end\n" +
				"+\n" +
				"+def bar\n" +
				"+  b()\n" +
				"+end\n",
		},
		{
			name: "html_div_add",
			input: "" +
				" <section>\n" +
				"   <div>\n" +
				"     a\n" +
				"+  </div>\n" +
				"+  <div>\n" +
				"+    b\n" +
				"   </div>\n" +
				" </section>\n",
			want: "" +
				" <section>\n" +
				"   <div>\n" +
				"     a\n" +
				"   </div>\n" +
				"+  <div>\n" +
				"+    b\n" +
				"+  </div>\n" +
				" </section>\n",
		},
		{
			name: "go_struct_closing_brace",
			input: "" +
				" func a() {\n" +
				" \tx()\n" +
				"+}\n" +
				"+\n" +
				"+func b() {\n" +
				"+\ty()\n" +
				" }\n",
			want: "" +
				" func a() {\n" +
				" \tx()\n" +
				" }\n" +
				"+\n" +
				"+func b() {\n" +
				"+\ty()\n" +
				"+}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x, y, rx, ry := parse(t, []byte(tc.input))
			defer rvecs.Release(&rx, &ry)
			xl, yl, _ := lines.AppendSplit(nil, strings.Join(x, ""), strings.Join(y, ""), lines.SkipEdges)
			defer xl.Release()
			defer yl.Release()
			Apply(&xl, &yl, rx, ry)
			got := string(render(x, y, rx, ry))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Apply(%s) mismatch (-want +got):\n%s", tc.name, diff)
			}
		})
	}
}

func BenchmarkApplySlider(b *testing.B) {
	input := []byte("" +
		" func a() {\n" +
		" \tif ok {\n" +
		" \t\tx()\n" +
		" \t}\n" +
		"+}\n" +
		"+\n" +
		"+func b() {\n" +
		"+\tif ok {\n" +
		"+\t\ty()\n" +
		"+\t}\n" +
		" }\n")
	var x, y []string
	var dx, dy []int
	for line := range bytes.Lines(input) {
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
		}
	}
	xl, yl, _ := lines.AppendSplit(nil, strings.Join(x, ""), strings.Join(y, ""), lines.SkipEdges)
	defer xl.Release()
	defer yl.Release()
	rx, ry := rvecs.Make(len(x), len(y))
	defer rvecs.Release(&rx, &ry)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for i := range len(x) {
			rx.Clear(i)
		}
		for i := range len(y) {
			ry.Clear(i)
		}
		for _, i := range dx {
			rx.Set(i)
		}
		for _, i := range dy {
			ry.Set(i)
		}
		Apply(&xl, &yl, rx, ry)
	}
}

func TestModelScoreBitExact(t *testing.T) {
	// Verify CloserModel.Score matches naive int64 reference arithmetic across
	// sparse, dense, negative, and boundary inputs.
	refCloser := func(m *CloserModel, qf *[NumCloserFeatures]int32) int64 {
		s := m.B0
		for f := range NumCloserFeatures {
			s += int64(m.W[f][0]) * int64(qf[f]) * WeightScale
		}
		for u := range CloserHidden {
			z := int64(m.B1[u])
			for f := range NumCloserFeatures {
				z += int64(m.W[f][u+1]) * int64(qf[f])
			}
			if z > 0 {
				s += int64(m.W2[u]) * z
			}
		}
		return s
	}
	refSlider := func(m *SliderModel, qf *[NumSliderFeatures]int32) int64 {
		var s int64
		for f := range NumSliderFeatures {
			s += int64(m.WA[f][0]) * int64(qf[f]) * WeightScale
		}
		for u := range 3 {
			z := int64(m.B1[u])
			for f := range NumSliderFeatures {
				z += int64(m.WA[f][u+1]) * int64(qf[f])
			}
			if z > 0 {
				s += int64(m.W2[u]) * z
			}
		}
		for u := range 3 {
			z := int64(m.B1[3+u])
			for f := range NumSliderFeatures {
				z += int64(m.WB[f][u]) * int64(qf[f])
			}
			if z > 0 {
				s += int64(m.W2[3+u]) * z
			}
		}
		return s
	}

	st := uint64(0x9e3779b97f4a7c15)
	next := func() uint64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return st
	}
	for i := range 2048 {
		var cq [NumCloserFeatures]int32
		for f := range NumCloserFeatures {
			if i == 0 {
				cq[f] = 0
			} else if i == 1 {
				cq[f] = 10 * FeatureScale
			} else if next()%100 < 35 {
				cq[f] = int32(next()%11-2) * FeatureScale
			}
		}
		wantC := refCloser(&defaultCloserModel, &cq)
		if got := defaultCloserModel.Score(&cq); got != wantC {
			t.Fatalf("CloserModel.Score[%d]: got %d, want %d", i, got, wantC)
		}
		if got := scoreDefaultCloser(&cq); got != wantC {
			t.Fatalf("scoreDefaultCloser[%d]: got %d, want %d", i, got, wantC)
		}

		var sq [NumSliderFeatures]int32
		for f := range NumSliderFeatures {
			if i == 0 {
				sq[f] = 0
			} else if i == 1 {
				sq[f] = 10 * FeatureScale
			} else if next()%100 < 35 {
				sq[f] = int32(next()%11-2) * FeatureScale
			}
		}
		wantS := refSlider(&defaultSliderModel, &sq)
		if got := defaultSliderModel.Score(&sq); got != wantS {
			t.Fatalf("SliderModel.Score[%d]: got %d, want %d", i, got, wantS)
		}
		if got := scoreDefaultSlider(&sq); got != wantS {
			t.Fatalf("scoreDefaultSlider[%d]: got %d, want %d", i, got, wantS)
		}
	}
}

var benchScoreSink int64

func BenchmarkCloserScore(b *testing.B) {
	inputs := make([][NumCloserFeatures]int32, 4096)
	st := uint64(0xfedcba9876543211)
	for i := range inputs {
		for f := range NumCloserFeatures {
			st ^= st << 13
			st ^= st >> 7
			st ^= st << 17
			if st%100 < 30 {
				inputs[i][f] = int32(1+(st%3)) * FeatureScale
			}
		}
	}
	b.Run("Table", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += defaultCloserModel.Score(&inputs[i&4095])
		}
		benchScoreSink = sum
	})
	b.Run("InlineConst", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += scoreDefaultCloser(&inputs[i&4095])
		}
		benchScoreSink = sum
	})
}

func BenchmarkSliderScore(b *testing.B) {
	inputs := make([][NumSliderFeatures]int32, 4096)
	st := uint64(0x123456789abcdef1)
	for i := range inputs {
		for f := range NumSliderFeatures {
			st ^= st << 13
			st ^= st >> 7
			st ^= st << 17
			if st%100 < 30 {
				inputs[i][f] = int32(1+(st%4)) * FeatureScale
			}
		}
	}
	b.Run("Table", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += defaultSliderModel.Score(&inputs[i&4095])
		}
		benchScoreSink = sum
	})
	b.Run("InlineConst", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += scoreDefaultSlider(&inputs[i&4095])
		}
		benchScoreSink = sum
	})
}
