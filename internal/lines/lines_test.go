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

package lines

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/pool"
)

func splitOne[T string | []byte](s T) Lines {
	return splitLines(mem.Of(s), spanSize{}, spanSize{})
}

func TestSplitLines(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantLines []string
	}{
		{
			name:      "empty",
			input:     "",
			wantLines: []string{},
		},
		{
			name:      "newline-only",
			input:     "\n",
			wantLines: []string{"\n"},
		},
		{
			name:      "missing-newline",
			input:     "foo\nbar",
			wantLines: []string{"foo\n", "bar"},
		},
		{
			name:      "missing-newline-in-first-line",
			input:     "foo",
			wantLines: []string{"foo"},
		},
		{
			name:      "no-missing-newline",
			input:     "foo\nbar\nbaz\n",
			wantLines: []string{"foo\n", "bar\n", "baz\n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := splitOne(tt.input)
			defer l.Release()
			got := all(&l)
			if diff := cmp.Diff(tt.wantLines, got); diff != "" {
				t.Errorf("splitOne(%q) lines differ [-want, +got]:\n%s", tt.input, diff)
			}

			lb := splitOne([]byte(tt.input))
			defer lb.Release()
			if diff := cmp.Diff(tt.wantLines, all(&lb)); diff != "" {
				t.Errorf("splitOne([]byte(%q)) lines differ [-want, +got]:\n%s", tt.input, diff)
			}
		})
	}
}

func TestSplitLinesLong(t *testing.T) {
	// Lines of up to 40 bytes, so that the 8-byte scan in splitLines finds 0, 1, or
	// several newlines per word.
	rng := rand.New(rand.NewPCG(3, 4))
	for range 1000 {
		var b strings.Builder
		for range rng.IntN(20) {
			b.WriteString(strings.Repeat("x", rng.IntN(40)))
			if rng.IntN(10) > 0 {
				b.WriteByte('\n')
			}
		}
		s := b.String()
		l := splitOne(s)
		want := strings.SplitAfter(s, "\n")
		if len(want) > 0 && want[len(want)-1] == "" {
			want = want[:len(want)-1]
		}
		if diff := cmp.Diff(want, all(&l)); diff != "" {
			t.Fatalf("splitOne(%q) lines differ [-want, +got]:\n%s", s, diff)
		}
		l.Release()
	}
}

func TestSplitNewlineOffsets(t *testing.T) {
	// Exercise every byte offset 0..127 across single, consecutive, and
	// alternating newline patterns to cover 16B/32B/64B SIMD lanes, mask
	// extraction on amd64/arm64, and scalar tail boundaries.
	buf := make([]byte, 129)
	for i := range buf {
		buf[i] = 'a'
	}
	for n := 1; n <= 129; n++ {
		s := string(buf[:n])
		l := splitOne(s)
		if got := all(&l); len(got) != 1 || got[0] != s {
			t.Fatalf("splitOne(no-nl len=%d) = %q, want [%q]", n, got, s)
		}
		l.Release()
	}
	for pos := range 128 {
		buf[pos] = '\n'
		s := string(buf[:128])
		l := splitOne(s)
		want := strings.SplitAfter(s, "\n")
		if want[len(want)-1] == "" {
			want = want[:len(want)-1]
		}
		if diff := cmp.Diff(want, all(&l)); diff != "" {
			t.Fatalf("splitOne(single nl at %d) differs:\n%s", pos, diff)
		}
		l.Release()

		if pos+1 < 128 {
			buf[pos+1] = '\n'
			s2 := string(buf[:128])
			l2 := splitOne(s2)
			want2 := strings.SplitAfter(s2, "\n")
			if want2[len(want2)-1] == "" {
				want2 = want2[:len(want2)-1]
			}
			if diff := cmp.Diff(want2, all(&l2)); diff != "" {
				t.Fatalf("splitOne(pair nl at %d) differs:\n%s", pos, diff)
			}
			l2.Release()
			buf[pos+1] = 'a'
		}
		buf[pos] = 'a'
	}
}

func splitNoSkip[T string | []byte](x, y T) (xl, yl Lines, prefix, suffix int) {
	var buf [1]block.Block
	xl, yl, active := Split(x, y, buf[:0])
	if len(active) == 0 {
		return xl, yl, xl.Len(), 0
	}
	b := active[0]
	return xl, yl, b.X0, xl.Len() - b.X1
}

func TestSplit(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	gen := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString([]string{"a", "b", "\n", "ab\n", "\n\n", "a\nb"}[rng.IntN(6)])
		}
		return b.String()
	}
	for range 5000 {
		pre, suf := gen(rng.IntN(6)), gen(rng.IntN(6))
		x := pre + gen(rng.IntN(4)) + suf
		y := pre + gen(rng.IntN(4)) + suf
		xl, yl, prefix, suffix := splitNoSkip(x, y)
		wx, wy := splitOne(x), splitOne(y)
		checkLines(t, &xl, &wx, rng)
		checkLines(t, &yl, &wy, rng)
		gotX, gotY := all(&wx), all(&wy)

		if prefix+suffix > min(len(gotX), len(gotY)) {
			t.Fatalf("Split(%q, %q): prefix %d and suffix %d overlap", x, y, prefix, suffix)
		}
		for i := range prefix {
			if gotX[i] != gotY[i] {
				t.Fatalf("Split(%q, %q): prefix line %d differs", x, y, i)
			}
		}
		for i := 1; i <= suffix; i++ {
			if gotX[len(gotX)-i] != gotY[len(gotY)-i] {
				t.Fatalf("Split(%q, %q): suffix line -%d differs", x, y, i)
			}
		}
		if x == y && prefix+suffix != len(gotX) {
			t.Fatalf("Split(%q, %q) = %d, %d, want all %d lines", x, y, prefix, suffix, len(gotX))
		}
		// The prefix and suffix are maximal: the first and last lines between
		// them differ.
		if prefix+suffix < min(len(gotX), len(gotY)) {
			if gotX[prefix] == gotY[prefix] {
				t.Fatalf("Split(%q, %q): prefix %d isn't maximal", x, y, prefix)
			}
			if gotX[len(gotX)-1-suffix] == gotY[len(gotY)-1-suffix] {
				t.Fatalf("Split(%q, %q): suffix %d isn't maximal", x, y, suffix)
			}
		}
		xb, yb, pb, sb := splitNoSkip([]byte(x), []byte(y))
		if pb != prefix || sb != suffix {
			t.Fatalf("Split([]byte(%q), []byte(%q)) = %d, %d, want %d, %d", x, y, pb, sb, prefix, suffix)
		}
		for _, l := range []*Lines{&xl, &yl, &wx, &wy} {
			l.Release()
		}
		xb.Release()
		yb.Release()
	}
}

// checkLines compares the lines and sizes of l with those of want, accessing
// them in random order so that l computes its boundaries in different orders.
func checkLines(t *testing.T, l, want *Lines, rng *rand.Rand) {
	t.Helper()
	if l.Len() != want.Len() {
		t.Fatalf("Len() = %d, want %d", l.Len(), want.Len())
	}
	for range 3 {
		i := rng.IntN(l.Len() + 1)
		j := i + rng.IntN(l.Len()-i+1)
		if got, w := l.Size(i, j), want.Size(i, j); got != w {
			t.Fatalf("Size(%d, %d) = %d, want %d", i, j, got, w)
		}
	}
	for range 3 {
		i := rng.IntN(l.Len() + 1)
		j := i + rng.IntN(l.Len()-i+1)
		src, offs := l.Offsets(i, j)
		if i == j {
			if offs != nil {
				t.Fatalf("Offsets(%d, %d) returned non-nil offs", i, j)
			}
			continue
		}
		if len(offs) != j-i+1 {
			t.Fatalf("Offsets(%d, %d) returned len(offs)=%d, want %d", i, j, len(offs), j-i+1)
		}
		for k := range j - i {
			if got, w := src[offs[k]:offs[k+1]], want.Line(i+k); got != w {
				t.Fatalf("Offsets(%d, %d) line %d = %q, want %q", i, j, i+k, got, w)
			}
		}
	}
	for _, i := range rng.Perm(l.Len()) {
		if got, w := l.Line(i), want.Line(i); got != w {
			t.Fatalf("Line(%d) = %q, want %q", i, got, w)
		}
	}
}

func TestSplitExamples(t *testing.T) {
	tests := []struct {
		x, y  string
		wantB []block.Block
	}{
		{"", "", nil},
		{"a\n", "a\n", nil},
		{"a", "a", nil},
		{"a", "ab", []block.Block{block.Make(0, 0, 1, 1)}},
		{"b", "ab", []block.Block{block.Make(0, 0, 1, 1)}},
		{"a\nb\nc\n", "a\nx\nc\n", []block.Block{block.Make(1, 1, 2, 2)}},
		{"a\nbc\n", "a\nc\n", []block.Block{block.Make(1, 1, 2, 2)}},
		{"a\nb", "a\nc\nb", []block.Block{block.Make(1, 1, 1, 2)}},
		{"a\na\n", "a\n", []block.Block{block.Make(1, 1, 2, 1)}},
	}
	for _, tt := range tests {
		xl, yl, active := Split(tt.x, tt.y, nil)
		if diff := cmp.Diff(tt.wantB, active); diff != "" {
			t.Errorf("Split(%q, %q) blocks differ [-want, +got]:\n%s", tt.x, tt.y, diff)
		}
		xl.Release()
		yl.Release()
	}
}

func TestSplitSpanTightBuffer(t *testing.T) {
	lengths := []int{0, 1, 7, 8, 9, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 128, 129, 256, 513}
	initExtras := []int{0, 1, 15, 31, 32, 64}
	const prefixPad = "xxxx\n"
	const suffixPad = "yyyy\n"
	lo := len(prefixPad)

	for _, n := range lengths {
		patterns := []string{
			strings.Repeat("\n", n),
		}
		if n > 0 {
			patterns = append(patterns,
				strings.Repeat("\n", n-1)+"a",
				strings.Repeat("a\nbb\n\nccc", n/9+1)[:n],
			)
		}
		for _, span := range patterns {
			s := prefixPad + span + suffixPad
			hi := lo + len(span)
			for _, isEOF := range []bool{false, true} {
				var want []int
				for i := range len(span) {
					if span[i] == '\n' {
						want = append(want, lo+i+1)
					}
				}
				if isEOF && len(span) > 0 && span[len(span)-1] != '\n' {
					want = append(want, hi)
				}
				for _, k0 := range []int{1, 4} {
					for _, extra := range initExtras {
						b := make([]int, k0+extra)
						for i := range k0 {
							b[i] = -(i + 1)
						}
						b[k0-1] = lo
						b, k := splitSpan(b, k0, mem.UnsafeString(s), lo, hi, isEOF)
						for i := range k0 - 1 {
							if b[i] != -(i + 1) {
								t.Fatalf("len=%d isEOF=%v k0=%d extra=%d: b[%d] = %d, want %d",
									n, isEOF, k0, extra, i, b[i], -(i + 1))
							}
						}
						if b[k0-1] != lo {
							t.Fatalf("len=%d isEOF=%v k0=%d extra=%d: b[k0-1] = %d, want %d",
								n, isEOF, k0, extra, b[k0-1], lo)
						}
						if !slices.Equal(b[k0:k], want) {
							t.Fatalf("len=%d isEOF=%v k0=%d extra=%d: got %v, want %v",
								n, isEOF, k0, extra, b[k0:k], want)
						}
						pool.Ints.Put(b)
					}
				}
			}
		}
	}
}

func TestCommonPrefixLines(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "a\n", 0},
		{"a\n", "", 0},
		{"a\nb\n", "a\nc\n", 1},
		{"a\nb\n", "a\nb\n", 2},
		{"a\nfoo", "a\nfoo", 2},
		{"a\nfoo", "a\nfoo\n", 1},
		{"a\nfoo\n", "a\nfoo", 1},
		{"a\nfoo", "a\nfoobar", 1},
		{"a\nfoobar", "a\nfoo", 1},
		{"a\nfoo\n", "a\nfoo\nbar\n", 2},
		{"foo", "foo", 1},
		{"foo", "bar", 0},
		{"foo", "foo\n", 0},
	}
	for _, tt := range tests {
		if got := CommonPrefixLines(mem.UnsafeString(tt.a), mem.UnsafeString(tt.b)); got != tt.want {
			t.Errorf("CommonPrefixLines(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

// all returns all lines of l.
func all(l *Lines) []string {
	out := make([]string, l.Len())
	for i := range out {
		out[i] = l.Line(i).Clone()
	}
	return out
}

// BenchmarkSplit runs Split on the stratified 10-repository evaluation corpus.
func BenchmarkSplit(b *testing.B) {
	allEntries := benchdata.Corpus(b)
	for _, c := range []struct {
		name    string
		maxSize int
	}{
		{"all", 1 << 30},
		{"small", 64 << 10},
	} {
		b.Run(c.name, func(b *testing.B) {
			var entries []benchdata.CorpusEntry
			var bytes int64
			totalDiffs := 0
			for i := range allEntries {
				e := allEntries[i]
				if len(e.X)+len(e.Y) <= c.maxSize {
					entries = append(entries, e)
					bytes += int64(e.Reps) * int64(len(e.X)+len(e.Y))
					totalDiffs += e.Reps
				}
			}
			rand.New(rand.NewPCG(1, 2)).Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
			b.SetBytes(bytes)
			b.ReportAllocs()
			var buf [1]block.Block
			for b.Loop() {
				for i := range entries {
					e := &entries[i]
					for range e.Reps {
						xl, yl, _ := Split(e.X, e.Y, buf[:0])
						xl.Release()
						yl.Release()
					}
				}
			}
			b.ReportMetric(float64(totalDiffs), "diffs/op")
		})
	}
}
