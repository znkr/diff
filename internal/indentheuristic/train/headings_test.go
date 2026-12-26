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

package main

import (
	"math"
	"testing"

	"znkr.io/diff/internal/indentheuristic"
)

func TestCountWordsAndBeforeParen(t *testing.T) {
	cases := []struct {
		line    string
		wantBP  int
		wantOp  bool
		wantBng bool
	}{
		{"func writeStruct(w *textWriter, sv reflect.Value) error {", 2, false, false},
		{"public static void main(String[] args) {", 4, false, false},
		{"def foo(self, x):", 2, false, false},
		{"if !strings.HasPrefix(cID, containerOut) {", 1, true, true},
		{"if props.Repeated && fv.Kind() == reflect.Slice {", 2, true, false},
		{"if strings.HasPrefix(cID, prefix) {", 2, true, false},
		{"if obj.is_valid(x):", 2, true, false},
		{"if ptr->empty() {", 2, true, false},
		{"if (x == 1) {", 1, false, false},
		{"println!(\"hello\")", 1, false, false},
		{"for iNdEx < l {", -1, false, false},
	}
	for _, tc := range cases {
		_, bp, _, hitOp := countWordsAndBeforeParen(tc.line)
		bng := hasPrefixBang(tc.line)
		if bp != tc.wantBP || hitOp != tc.wantOp || bng != tc.wantBng {
			t.Errorf("%q: got (beforeP=%d, hitOp=%v, prefixBang=%v), want (%d, %v, %v)",
				tc.line, bp, hitOp, bng, tc.wantBP, tc.wantOp, tc.wantBng)
		}
	}
}

func TestHeadingModelScoreBitExact(t *testing.T) {
	refScore := func(m *headingModel, fv *[numHeadingFeats]float64) int64 {
		const wScale = indentheuristic.WeightScale
		var qf [numHeadingFeats]int32
		var s int64
		for f := range m.nFeats {
			iv := int32(math.Round(fv[f] * float64(indentheuristic.FeatureScale)))
			qf[f] = iv
			s += int64(m.wA[f][0]) * int64(iv) * wScale
		}
		for u := range m.hidden {
			z := int64(m.b1[u])
			for f := range m.nFeats {
				var w int32
				switch {
				case u < 3:
					w = m.wA[f][u+1]
				case u < 7:
					w = m.wB[f][u-3]
				default:
					w = m.w7[f]
				}
				z += int64(w) * int64(qf[f])
			}
			if z > 0 {
				s += int64(m.w2[u]) * z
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
	for _, cfg := range [][2]int{{numHeadingFeats, maxHeadingHidden}, {numBaseHeadingFeats, 4}} {
		m := headingModel{nFeats: cfg[0], hidden: cfg[1]}
		for f := range m.nFeats {
			m.wA[f][0] = int32(next()%2001) - 1000
			for u := range m.hidden {
				w := int32(next()%2001) - 1000
				switch {
				case u < 3:
					m.wA[f][u+1] = w
				case u < 7:
					m.wB[f][u-3] = w
				default:
					m.w7[f] = w
				}
			}
		}
		for u := range m.hidden {
			m.b1[u] = int32(next()%400001) - 200000
			m.w2[u] = int32(next()%4001) - 2000
		}
		for i := range 512 {
			var fv [numHeadingFeats]float64
			var qf [numHeadingFeats]int32
			for f := range numHeadingFeats {
				if next()%100 < 25 {
					fv[f] = float64(next()%10) / 4.0
					qf[f] = int32(math.Round(fv[f] * float64(indentheuristic.FeatureScale)))
				}
			}
			if got, want := m.scoreCand(&qf), refScore(&m, &fv); got != want {
				t.Fatalf("cfg=%v iter=%d: got %d, want %d", cfg, i, got, want)
			}
		}
	}
}

func TestHeadingModelStage1AndChooseZeroAlloc(t *testing.T) {
	st := uint64(0x123456789abcdef1)
	next := func() uint64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return st
	}
	m := headingModel{
		nFeats:    numAtomicFeats,
		hidden:    maxHeadingHidden,
		useStage1: true,
		noneScore: int64(next()%400000000) - 200000000,
	}
	for f := range numLocalLineFeats {
		m.wE[f][0] = int32(next()%2001) - 1000
		m.wE[f][1] = int32(next()%2001) - 1000
	}
	m.bE[0] = int32(next()%400001) - 200000
	m.bE[1] = int32(next()%400001) - 200000
	for f := range numHeadingFeats {
		m.wA[f][0] = int32(next()%2001) - 1000
		m.wA[f][1] = int32(next()%2001) - 1000
		m.wA[f][2] = int32(next()%2001) - 1000
		m.wA[f][3] = int32(next()%2001) - 1000
		m.wB[f][0] = int32(next()%2001) - 1000
		m.wB[f][1] = int32(next()%2001) - 1000
		m.wB[f][2] = int32(next()%2001) - 1000
		m.wB[f][3] = int32(next()%2001) - 1000
		m.w7[f] = int32(next()%2001) - 1000
	}
	for u := range maxHeadingHidden {
		m.b1[u] = int32(next()%400001) - 200000
		m.w2[u] = int32(next()%4001) - 2000
	}

	// Reference Stage 1 + Stage 2 stack chooser.
	refChoose := func(ancs []ancestorCand, allowNone bool) int {
		k := len(ancs)
		if k == 0 {
			return -1
		}
		emb := make([][2]int32, k)
		for j := range k {
			for ch := range 2 {
				z := int64(m.bE[ch])
				for f := range numLocalLineFeats {
					z += int64(m.wE[f][ch]) * int64(ancs[j].qfeat[f])
				}
				v := int64(indentheuristic.FeatureScale)/2 + z/int64(4*indentheuristic.WeightScale)
				v = min(max(v, 0), int64(indentheuristic.FeatureScale))
				emb[j][ch] = int32(v)
			}
		}
		bestIdx := -1
		bestScore := m.noneScore
		for j := range k {
			var zq [numHeadingFeats]int32
			copy(zq[:numAtomicFeats], ancs[j].qfeat[:])
			zq[numAtomicFeats+0] = emb[j][0]
			zq[numAtomicFeats+1] = emb[j][1]
			var om0, om1, im0, im1 int32
			for p := range j {
				om0 = max(om0, emb[p][0])
				om1 = max(om1, emb[p][1])
			}
			for p := j + 1; p < k; p++ {
				im0 = max(im0, emb[p][0])
				im1 = max(im1, emb[p][1])
			}
			zq[numAtomicFeats+2] = om0
			zq[numAtomicFeats+3] = om1
			zq[numAtomicFeats+4] = im0
			zq[numAtomicFeats+5] = im1
			sc := m.scoreCand(&zq)
			if !allowNone && bestIdx < 0 {
				bestScore = sc
				bestIdx = j
			} else if sc > bestScore {
				bestScore = sc
				bestIdx = j
			}
		}
		if bestIdx < 0 {
			return -1
		}
		return ancs[bestIdx].headRow
	}

	var sampleAncs []ancestorCand
	for iter := range 256 {
		k := int(next()%6) + 1
		ancs := make([]ancestorCand, k)
		for j := range k {
			ancs[j].headRow = j*10 + 1
			for f := range numAtomicFeats {
				if next()%100 < 30 {
					ancs[j].qfeat[f] = int32(next()%5) * 50
				}
			}
		}
		if iter == 0 {
			sampleAncs = ancs
		}
		for _, allowNone := range []bool{true, false} {
			got := m.chooseBest(ancs, allowNone)
			want := refChoose(ancs, allowNone)
			if got != want {
				t.Fatalf("iter=%d allowNone=%v: got %d, want %d", iter, allowNone, got, want)
			}
		}
	}

	if allocs := testing.AllocsPerRun(100, func() {
		headingBenchSink += int64(m.choose(sampleAncs))
	}); allocs != 0 {
		t.Fatalf("choose allocated %.1f times, want 0", allocs)
	}
}

var headingBenchSink int64

func BenchmarkHeadingScore(b *testing.B) {
	st := uint64(0x5555555555555555)
	next := func() uint64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return st
	}
	m := headingModel{nFeats: numAtomicFeats, hidden: maxHeadingHidden, useStage1: true}
	for f := range numLocalLineFeats {
		m.wE[f][0] = int32(next()%2001) - 1000
		m.wE[f][1] = int32(next()%2001) - 1000
	}
	m.bE[0] = int32(next()%400001) - 200000
	m.bE[1] = int32(next()%400001) - 200000
	for f := range numHeadingFeats {
		m.wA[f][0] = int32(next()%2001) - 1000
		m.wA[f][1] = int32(next()%2001) - 1000
		m.wA[f][2] = int32(next()%2001) - 1000
		m.wA[f][3] = int32(next()%2001) - 1000
		m.wB[f][0] = int32(next()%2001) - 1000
		m.wB[f][1] = int32(next()%2001) - 1000
		m.wB[f][2] = int32(next()%2001) - 1000
		m.wB[f][3] = int32(next()%2001) - 1000
		m.w7[f] = int32(next()%2001) - 1000
	}
	for u := range maxHeadingHidden {
		m.b1[u] = int32(next()%400001) - 200000
		m.w2[u] = int32(next()%4001) - 2000
	}
	qInputs := make([][numHeadingFeats]int32, 4096)
	aInputs := make([][numAtomicFeats]int32, 4096)
	stacks := make([][]ancestorCand, 1024)
	for i := range qInputs {
		for f := range numHeadingFeats {
			if next()%100 < 25 {
				v := int32(next()%8) * 50
				qInputs[i][f] = v
				if f < numAtomicFeats {
					aInputs[i][f] = v
				}
			}
		}
	}
	for i := range stacks {
		st3 := make([]ancestorCand, 3)
		for j := range 3 {
			st3[j].headRow = j*10 + 1
			st3[j].qfeat = aInputs[(i*3+j)&4095]
		}
		stacks[i] = st3
	}

	b.Run("Stage1_EncodeLocal_27f", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			e0, e1 := m.encodeLocal(&aInputs[i&4095])
			sum += int64(e0) + int64(e1)
		}
		headingBenchSink = sum
	})
	b.Run("Stage2_ScoreCand_48f", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += m.scoreCand(&qInputs[i&4095])
		}
		headingBenchSink = sum
	})
	b.Run("Full2Stage_Choose_K3", func(b *testing.B) {
		var sum int64
		for i := 0; b.Loop(); i++ {
			sum += int64(m.choose(stacks[i&1023]))
		}
		headingBenchSink = sum
	})
}

func TestComputeFileFingerprintCaseC(t *testing.T) {
	// Ruby-style keyword-end spans set isExplicitClose[b]=true without braces.
	rbLines := []string{
		"class Foo",
		"  def bar(x)",
		"    x + 1",
		"  end",
		"end",
	}
	rbSpans := [][2]int{{0, 4}, {1, 3}}
	rbClose := []bool{false, false, false, true, true}
	fpRb := computeFileFingerprint(rbLines, rbSpans, rbClose)
	if fpRb[4] != 1.0 {
		t.Fatalf("ruby fp_fracCaseC = %.2f, want 1.00 (fp=%v)", fpRb[4], fpRb)
	}
	if fpRb[2] != 0.0 {
		t.Fatalf("ruby fp_fracIndentOnly = %.2f, want 0.00 (fp=%v)", fpRb[2], fpRb)
	}

	// Brace and block-comment spans must not be miscounted as Case-C closers.
	cLines := []string{
		"/*",
		" * doc",
		" */",
		"void f(void) {",
		"  return;",
		"}",
	}
	cSpans := [][2]int{{0, 2}, {3, 5}}
	cClose := []bool{false, false, true, false, false, true}
	fpC := computeFileFingerprint(cLines, cSpans, cClose)
	if fpC[4] != 0.0 {
		t.Fatalf("c fp_fracCaseC = %.2f, want 0.00 (fp=%v)", fpC[4], fpC)
	}
	if fpC[0] != 0.5 {
		t.Fatalf("c fp_fracBrace = %.2f, want 0.50 (fp=%v)", fpC[0], fpC)
	}
}

func TestIsStrictGenerated(t *testing.T) {
	if !isStrictGenerated("api/types.pb.go", []byte("package api\n")) {
		t.Fatal("expected .pb.go to be flagged as generated")
	}
	if !isStrictGenerated("Python/Python-ast.c", []byte("/* File automatically generated by Parser/asdl_c.py. */\nint x;\n")) {
		t.Fatal("expected top-5-line codegen banner to be flagged as generated")
	}
	if isStrictGenerated("vendor/mousetrap.js", []byte("// Hand-written keyboard library\nfunction bind(k) {\n  return k;\n}\n")) {
		t.Fatal("hand-written vendored file must not be flagged by isStrictGenerated")
	}
	// Mentioning "generated by" deep inside a test file must not trigger.
	deep := "package test\n\nimport \"testing\"\n\nfunc TestFoo(t *testing.T) {\n\ta := 1\n\tb := 2\n\t_ = a + b\n\t// comment mentioning generated by in body\n}\n"
	if isStrictGenerated("foo_test.go", []byte(deep)) {
		t.Fatal("deep body mention must not trigger top-5-line banner check")
	}
}

func TestCapHunksPerRepo(t *testing.T) {
	var in []headingHunk
	for i := range 10 {
		in = append(in, headingHunk{repo: "big", hunkStart: i})
	}
	for i := range 3 {
		in = append(in, headingHunk{repo: "small", hunkStart: i})
	}
	got := capHunksPerRepo(in, 4)
	if len(got) != 7 {
		t.Fatalf("len(capHunksPerRepo) = %d, want 7", len(got))
	}
	bigN, smallN := 0, 0
	for _, h := range got {
		if h.repo == "big" {
			bigN++
		} else if h.repo == "small" {
			smallN++
		}
	}
	if bigN != 4 || smallN != 3 {
		t.Fatalf("counts = (big=%d, small=%d), want (4, 3)", bigN, smallN)
	}
}
