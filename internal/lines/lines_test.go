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
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"znkr.io/diff/internal/benchdata"
	"znkr.io/diff/internal/block"
	"znkr.io/diff/internal/mem"
	"znkr.io/diff/internal/pool"
)

func splitOne[T string | []byte](s T) Lines {
	return splitEager(mem.Of(s))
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

// Lines of up to 40 bytes, so that the 8-byte scan in splitLines finds 0, 1, or
// several newlines per word.
func TestSplitLinesLong(t *testing.T) {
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

// Exercise every byte offset 0..127 across single, consecutive, and
// alternating newline patterns to cover 16B/32B/64B SIMD lanes, mask
// extraction on amd64/arm64, and scalar tail boundaries.
func TestSplitNewlineOffsets(t *testing.T) {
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
	xl, yl, active := AppendSplit(buf[:0], x, y, SkipEdges)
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
		xl, yl, active := AppendSplit(nil, tt.x, tt.y, SkipEdges)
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
						b := make([]int, k0, k0+extra)
						for i := range k0 {
							b[i] = -(i + 1)
						}
						b[k0-1] = lo
						b = appendSplitSpan(b, mem.UnsafeString(s[lo:hi]), lo, isEOF)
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
						if !slices.Equal(b[k0:], want) {
							t.Fatalf("len=%d isEOF=%v k0=%d extra=%d: got %v, want %v",
								n, isEOF, k0, extra, b[k0:], want)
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

// BenchmarkSplit runs Split on the stratified evaluation corpus.
func BenchmarkSplit(b *testing.B) {
	for _, c := range []struct {
		name string
		opts benchdata.Options
	}{
		{"all", benchdata.Options{}},
		{"small", benchdata.Options{MaxSize: 64 << 10}},
	} {
		b.Run(c.name, func(b *testing.B) {
			var buf [1]block.Block
			benchdata.Run(b, c.opts, func(x, y []byte) {
				xl, yl, _ := AppendSplit(buf[:0], x, y, SkipEdges)
				xl.Release()
				yl.Release()
			})
		})
	}
}

func TestIndexString(t *testing.T) {
	rng := rand.New(rand.NewPCG(77, 88))
	// Repetitive and random haystacks to stress the 3-byte spaced SIMD filter.
	for _, hay := range []string{
		strings.Repeat("func foo(x int) { return x + 1 }\n", 200) + "UNIQUE_TARGET_NEEDLE_HERE\n" + strings.Repeat("}\n", 100),
		strings.Repeat("a", 500) + "b" + strings.Repeat("a", 500),
	} {
		for _, needle := range []string{
			"",
			"a",
			"ab",
			"UNIQUE_TARGET_NEEDLE_HERE\n",
			"MISSING_NEEDLE_1234567890",
			hay[len(hay)-1:],
			hay[:min(64, len(hay))],
			hay[len(hay)/2 : min(len(hay), len(hay)/2+73)],
		} {
			got := indexString(hay, needle)
			want := strings.Index(hay, needle)
			if got != want {
				t.Fatalf("indexString(len=%d, needle=%q) = %d, want %d", len(hay), needle, got, want)
			}
		}
	}
	for range 200 {
		n := 64 + rng.IntN(512)
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte('a' + rng.IntN(4))
		}
		hay := string(buf)
		start := rng.IntN(n)
		nlen := 1 + rng.IntN(min(80, n-start))
		needle := hay[start : start+nlen]
		if got, want := indexString(hay, needle), strings.Index(hay, needle); got != want {
			t.Fatalf("random indexString = %d, want %d", got, want)
		}
	}

	// Multiple 3-byte filter false positives in the same SIMD chunk (offsets 0,
	// 1, 15, 31, 63) before the actual match at offset 120.
	needle := "A" + strings.Repeat("x", 23) + "B" + strings.Repeat("x", 22) + "C"
	buf := make([]byte, 256)
	for i := range buf {
		buf[i] = 'x'
	}
	for _, off := range []int{0, 1, 15, 31, 63} {
		buf[off] = 'A'
		buf[off+24] = 'B'
		buf[off+47] = 'C'
		buf[off+10] = 'z' // breaks full needle match while preserving filter bytes
	}
	copy(buf[120:], needle)
	hay := string(buf)
	if got, want := indexString(hay, needle), 120; got != want {
		t.Fatalf("multi-false-hit indexString = %d, want %d", got, want)
	}
}

func TestSplitBlocks(t *testing.T) {
	rng := rand.New(rand.NewPCG(99, 101))
	// Build two large files (>64 KiB) with 3 edits separated by large unchanged
	// interior blocks so Split creates lazy interior gaps.
	makeBlock := func(tag string, lines int) string {
		var b strings.Builder
		for i := range lines {
			b.WriteString(tag)
			b.WriteString("_line_")
			b.WriteByte(byte('0' + (i/100)%10))
			b.WriteByte(byte('0' + (i/10)%10))
			b.WriteByte(byte('0' + i%10))
			b.WriteString("_payload_padding_0123456789\n")
		}
		return b.String()
	}
	b0 := makeBlock("blk0", 500)
	b1 := makeBlock("blk1", 700)
	b2 := makeBlock("blk2", 600)
	b3 := makeBlock("blk3", 500)

	x := b0 + "old_edit_1\n" + b1 + "old_edit_2a\nold_edit_2b\n" + b2 + "old_edit_3\n" + b3
	y := b0 + "new_edit_1a\nnew_edit_1b\n" + b1 + "new_edit_2\n" + b2 + "new_edit_3\n" + b3

	var blkBuf [16]block.Block
	xl, yl, active := AppendSplit(blkBuf[:0], x, y, SkipInterior)
	defer xl.Release()
	defer yl.Release()

	if len(active) < 3 {
		t.Fatalf("expected >= 3 split diff blocks around interior blocks, got %d: %+v", len(active), active)
	}
	wx, wy := splitOne(x), splitOne(y)
	defer wx.Release()
	defer wy.Release()

	// Verify every block boundary is non-overlapping, in-bounds, and every line
	// outside the active blocks is identical between x and y.
	px, py := 0, 0
	for _, b := range active {
		if b.X0 < px || b.Y0 < py || b.X1 < b.X0 || b.Y1 < b.Y0 || b.X1 > xl.Len() || b.Y1 > yl.Len() {
			t.Fatalf("invalid block %+v (prev %d,%d lens %d,%d)", b, px, py, xl.Len(), yl.Len())
		}
		if b.X0-px != b.Y0-py {
			t.Fatalf("unmatched unchanged gap before %+v: dx=%d dy=%d", b, b.X0-px, b.Y0-py)
		}
		for k := range b.X0 - px {
			if wx.Line(px+k) != wy.Line(py+k) {
				t.Fatalf("skipped unchanged line (%d,%d) differs", px+k, py+k)
			}
		}
		px, py = b.X1, b.Y1
	}
	if xl.Len()-px != yl.Len()-py {
		t.Fatalf("unmatched trailing gap: dx=%d dy=%d", xl.Len()-px, yl.Len()-py)
	}
	for k := range xl.Len() - px {
		if wx.Line(px+k) != wy.Line(py+k) {
			t.Fatalf("skipped trailing line (%d,%d) differs", px+k, py+k)
		}
	}

	// Stress random-order Line() and Size() lookups across lazy interior gaps.
	checkLines(t, &xl, &wx, rng)
	checkLines(t, &yl, &wy, rng)

	// Also exercise >32 skipped interior blocks (heap fallback past [33]Block gapBuf).
	var xb, yb strings.Builder
	for i := range 45 {
		blk := makeBlock("many", 150)
		xb.WriteString("old_hdr_")
		xb.WriteByte(byte('A' + i%26))
		xb.WriteByte('\n')
		xb.WriteString(blk)
		yb.WriteString("new_hdr_")
		yb.WriteByte(byte('A' + i%26))
		yb.WriteByte('\n')
		yb.WriteString(blk)
	}
	xm, ym := xb.String(), yb.String()
	xlm, ylm, activeMany := AppendSplit(nil, xm, ym, SkipInterior)
	defer xlm.Release()
	defer ylm.Release()
	if len(activeMany) <= 33 {
		t.Fatalf("expected >33 active gaps to exercise gapBuf fallback, got %d", len(activeMany))
	}
	wxm, wym := splitOne(xm), splitOne(ym)
	defer wxm.Release()
	defer wym.Release()
	checkLines(t, &xlm, &wxm, rng)
	checkLines(t, &ylm, &wym, rng)
}

// A >64 KiB single line with no newlines must fail alignment and return
// rawY1 past the shared run so searchWindow skips the entire run in one
// step instead of re-expanding every byteNeedleLen bytes.
func TestExpandBlockLongSingleLine(t *testing.T) {
	shared := strings.Repeat("abcdefghij0123456789", 4000) // 80 KB, no '\n'
	xs := "prefix_old\n" + shared + "_tail_x\n"
	ys := "prefix_new\n" + shared + "_tail_y\n"

	p := byteProbe{xs: xs, ys: ys, b: block.Make(0, 0, len(xs), len(ys)), x: 100}
	hit, rawY1, ok := p.expandMin(100, byteMinBlock)
	if ok {
		t.Fatalf("expand unexpectedly succeeded on newline-free run: %+v", hit)
	}
	wantRawY1 := len("prefix_new\n") + len(shared) + len("_tail_")
	if rawY1 != wantRawY1 {
		t.Fatalf("expand rawY1 = %d, want %d", rawY1, wantRawY1)
	}

	// Ensure Split with interior block skipping handles long newline-free lines
	// cleanly and matches full line splitting.
	xl, yl, _ := AppendSplit(nil, xs, ys, SkipInterior)
	defer xl.Release()
	defer yl.Release()
	wx, wy := splitOne(xs), splitOne(ys)
	defer wx.Release()
	defer wy.Release()
	if !slices.Equal(all(&xl), all(&wx)) {
		t.Fatalf("Split x lines mismatch on long single line")
	}
	if !slices.Equal(all(&yl), all(&wy)) {
		t.Fatalf("Split y lines mismatch on long single line")
	}

	// A >64 KiB input with no '\n' at all must trigger the single-line bailout
	// in findInteriorBlocks.
	xsNoNL := "x" + shared + "a"
	ysNoNL := "y" + shared + "b"
	if blks, skip := findInteriorBlocks(nil, xsNoNL, ysNoNL, block.Make(0, 0, len(xsNoNL), len(ysNoNL))); len(blks) != 0 || skip != 0 {
		t.Fatalf("findInteriorBlocks on single-line input = (%+v, %d), want (nil, 0)", blks, skip)
	}
}

// Repeated ~5 KB boilerplate separated by ~8 KB of distinct lines, where the
// first copy is replaced in ys (so the true diagonal is ~0 while the medium
// window finds the second copy ~13 KB away and must reject it as off-corridor).
func TestFindInteriorBlocksRejectsOffCorridorBoilerplate(t *testing.T) {
	var head strings.Builder
	for i := range 100 {
		head.WriteString("leading_shared_anchor_line_")
		head.WriteString(strconv.Itoa(i))
		head.WriteString("_padding_0123456789abcdef\n")
	}

	var bp, replaced strings.Builder
	for i := range 90 {
		bp.WriteString("boilerplate_repeated_section_line_payload_")
		bp.WriteByte(byte('0' + (i/10)%10))
		bp.WriteByte(byte('0' + i%10))
		bp.WriteString("_0123456789\n")

		replaced.WriteString("replaced_first_copy_distinct_line_payload_")
		replaced.WriteByte(byte('0' + (i/10)%10))
		replaced.WriteByte(byte('0' + i%10))
		replaced.WriteString("_9876543210\n")
	}
	boilerplate := bp.String()

	var mid strings.Builder
	for i := range 160 {
		mid.WriteString("unique_middle_content_row_")
		mid.WriteByte(byte('0' + (i/100)%10))
		mid.WriteByte(byte('0' + (i/10)%10))
		mid.WriteByte(byte('0' + i%10))
		mid.WriteString("_abcdef0123456789\n")
	}
	middle := mid.String()

	xs := "hdr_old\n" + head.String() + boilerplate + middle + boilerplate + "tail_old\n"
	ys := "hdr_new\n" + head.String() + replaced.String() + middle + boilerplate + "tail_new\n"

	blks, _ := findInteriorBlocks(nil, xs, ys, block.Make(0, 0, len(xs), len(ys)))
	for _, mb := range blks {
		shift := mb.Y0 - mb.X0
		if shift > 4096 || shift < -4096 {
			t.Fatalf("accepted off-corridor boilerplate match %+v (shift=%d, len=%d)", mb, shift, mb.X1-mb.X0)
		}
	}
}

// Periodic identical blocks must be aligned around the expected shift
// rather than matching out of phase at the left edge of the search window.
func TestSplitBlocksPeriodic(t *testing.T) {
	var xb, yb strings.Builder
	xb.WriteString("changed_hdr_x()\n")
	for i := range 100 {
		yb.WriteString("inserted_hdr_line_")
		yb.WriteString(strconv.Itoa(i))
		yb.WriteString("()\n")
	}
	for i := range 550 {
		line := "\tshared_func_line_" + strconv.Itoa(i) + "_padding_0123456789abcdef()\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	// Equal-byte divergent gap keeps the byte shift unchanged across the gap.
	for i := range 200 {
		xb.WriteString("\tdx_" + strconv.Itoa(100+i) + "()\n")
		yb.WriteString("\tdy_" + strconv.Itoa(100+i) + "()\n")
	}
	periodic := strings.Repeat("\tstmt_0()\n\tstmt_1()\n\tstmt_2()\n\tstmt_3()\n", 200)
	xb.WriteString(periodic)
	yb.WriteString(periodic)
	xb.WriteString("tail_x\n")
	yb.WriteString("tail_y\n")
	for i := range 50 {
		line := "suffix_" + strconv.Itoa(i) + "\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}

	var buf [8]block.Block
	xl, yl, active := AppendSplit(buf[:0], xb.String(), yb.String(), SkipInterior)
	defer xl.Release()
	defer yl.Release()

	want := []block.Block{
		block.Make(0, 0, 1, 100),
		block.Make(551, 650, 751, 850),
		block.Make(1551, 1650, 1552, 1651),
	}
	if diff := cmp.Diff(want, active); diff != "" {
		t.Fatalf("periodic Split active blocks differ [-want, +got]:\n%s", diff)
	}
}

func TestIndexStringRareByte(t *testing.T) {
	tests := []struct {
		name   string
		s      string
		needle string
	}{
		{"empty_needle", "abcdef", ""},
		{"needle_longer", "abc", "abcdef"},
		{"short_haystack", "hello world foo bar", "world"},
		{"rare_at_start", strings.Repeat("abcdefgh ", 40) + "Z_tail_match_0123456789_abcdefgh", "Z_tail_match_0123456789_abcdefgh"},
		{"rare_in_middle", strings.Repeat("abcdefgh ", 40) + "abcdefgh_Q_0123456789_abcdefghij", "abcdefgh_Q_0123456789_abcdefghij"},
		{"rare_at_end", strings.Repeat("abcdefgh ", 40) + "abcdefgh_0123456789_abcdefghij_Z", "abcdefgh_0123456789_abcdefghij_Z"},
		{"non_ascii_utf8", strings.Repeat("ascii line text\n", 40) + "prefix_λ_suffix_0123456789abcdef", "prefix_λ_suffix_0123456789abcdef"},
		{"cyrillic_utf8_hit", strings.Repeat("msgstr \"привет мир проверка строки\"\n", 40) + "msgstr \"уникальная целевая строка для поиска\"", "msgstr \"уникальная целевая строка для поиска\""},
		{"cyrillic_utf8_miss", strings.Repeat("msgstr \"привет мир проверка строки\"\n", 40), "msgstr \"уникальная целевая строка для поиска\""},
		{"adversarial_repetitive_hit", strings.Repeat("z", 512) + "a", strings.Repeat("z", 47) + "a"},
		{"adversarial_repetitive_miss", strings.Repeat("z", 512), strings.Repeat("z", 47) + "a"},
		{"adversarial_simd_3byte_hit", strings.Repeat("z", 1024) + "zX" + strings.Repeat("z", 46), "zX" + strings.Repeat("z", 46)},
		{"adversarial_simd_3byte_miss", strings.Repeat("z", 1024), "zX" + strings.Repeat("z", 46)},
		{"miss_in_long_text", strings.Repeat("the quick brown fox jumps over the lazy dog\n", 30), "not_present_in_haystack_at_all_0123456789abcdef"},
		{"crlf_hit", strings.Repeat("common ascii line text here\r\n", 40) + "target line with\r\nrare Q byte 0123456789abcdef\r\n", "target line with\r\nrare Q byte 0123456789abcdef\r\n"},
		{"crlf_miss", strings.Repeat("common ascii line text here\r\n", 40), "missing line with\r\nrare Q byte 0123456789abcdef\r\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := indexString(tc.s, tc.needle)
			want := strings.Index(tc.s, tc.needle)
			if got != want {
				t.Fatalf("indexString = %d, want %d", got, want)
			}
		})
	}
}

// A ~3KB insertion near the start followed by small (<4KB) unchanged chunks
// that cause initial probes to miss, then a large (>4KB) unchanged block at
// shift ~+3KB (inside (tinyWin, medWin]). findInteriorBlocks must still
// find the large block instead of skipping (tinyWin, medWin] in wide search.
func TestFindInteriorBlocksMidShiftBand(t *testing.T) {
	var xb, yb strings.Builder
	xb.WriteString("header_old\n")
	yb.WriteString("header_new\n")
	for i := range 60 {
		yb.WriteString("inserted_prefix_line_")
		yb.WriteString(strconv.Itoa(i))
		yb.WriteString("_padding_0123456789abcdef0123456789\n")
	}
	// ~10KB of edits every ~2KB so initial probes miss (<byteMinBlock).
	for g := range 5 {
		xb.WriteString("gap_old_" + strconv.Itoa(g) + "\n")
		yb.WriteString("gap_new_" + strconv.Itoa(g) + "\n")
		for i := range 35 {
			line := "small_chunk_" + strconv.Itoa(g) + "_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
			xb.WriteString(line)
			yb.WriteString(line)
		}
	}
	// Large ~16KB unchanged interior block at shift ~+3KB.
	for i := range 300 {
		line := "large_unchanged_block_line_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	xb.WriteString("tail_old\n")
	yb.WriteString("tail_new\n")

	xs, ys := xb.String(), yb.String()
	_, skipBytes := findInteriorBlocks(nil, xs, ys, block.Make(0, 0, len(xs), len(ys)))
	if skipBytes < 12000 {
		t.Fatalf("findInteriorBlocks skipped only %d bytes, want >= 12000", skipBytes)
	}
}

// Two large unchanged blocks separated by a deletion in y that ends with
// the same boundary line as the end of block 1. Clamping expansion to the
// previous block's end must keep block 2 non-overlapping instead of
// overlapping block 1's y1.
func TestFindInteriorBlocksOverlapTrim(t *testing.T) {
	var xb, yb strings.Builder
	xb.WriteString("hdr_old\n")
	yb.WriteString("hdr_new\n")
	for i := range 250 {
		line := "block1_line_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	xb.WriteString("shared_boundary_line()\n")
	yb.WriteString("shared_boundary_line()\n")
	// Delete several lines in y, ending with another copy of the boundary line.
	for i := range 10 {
		xb.WriteString("deleted_gap_line_" + strconv.Itoa(i) + "\n")
	}
	xb.WriteString("shared_boundary_line()\n")
	for i := range 250 {
		line := "block2_line_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	xb.WriteString("tail_old\n")
	yb.WriteString("tail_new\n")

	xs, ys := xb.String(), yb.String()
	blks, skipBytes := findInteriorBlocks(nil, xs, ys, block.Make(0, 0, len(xs), len(ys)))
	if len(blks) < 2 || skipBytes < 14000 {
		t.Fatalf("findInteriorBlocks found %d blocks (%d bytes), want >=2 blocks and >=14000 bytes: %+v", len(blks), skipBytes, blks)
	}
	for i := 1; i < len(blks); i++ {
		if blks[i].X0 < blks[i-1].X1 || blks[i].Y0 < blks[i-1].Y1 {
			t.Fatalf("overlapping blocks %+v and %+v", blks[i-1], blks[i])
		}
	}
}

// A ~12KB trimmed diff (between 8KB and 16KB) with edits at both ends and a
// single ~11KB unchanged interior block must skip the interior.
func TestFindInteriorBlocksMediumInput(t *testing.T) {
	var xb, yb strings.Builder
	xb.WriteString("hdr_old\n")
	yb.WriteString("hdr_new\n")
	for i := range 220 {
		line := "medium_unchanged_line_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	xb.WriteString("tail_old\n")
	yb.WriteString("tail_new\n")

	xs, ys := xb.String(), yb.String()
	if len(xs) < 8192 || len(xs) >= 16384 {
		t.Fatalf("test input size %d not in [8192, 16384)", len(xs))
	}
	blks, skipBytes := findInteriorBlocks(nil, xs, ys, block.Make(0, 0, len(xs), len(ys)))
	if len(blks) != 1 || skipBytes < 10000 {
		t.Fatalf("findInteriorBlocks found %d blocks (%d bytes), want 1 block >= 10000 bytes: %+v", len(blks), skipBytes, blks)
	}
}

// Two large unchanged blocks separated by several ~1KB sub-threshold
// unchanged chunks with small edits between them. Clamping eff.Y0 to lastY1
// and skipping medium/wide rings on unique >=512B local matches must still
// find both large blocks.
func TestFindInteriorBlocksSmallLocalMatches(t *testing.T) {
	var xb, yb strings.Builder
	xb.WriteString("hdr_old\n")
	yb.WriteString("hdr_new\n")
	for i := range 200 {
		line := "first_large_block_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	for g := range 6 {
		xb.WriteString("edit_old_" + strconv.Itoa(g) + "\n")
		yb.WriteString("edit_new_" + strconv.Itoa(g) + "\n")
		for i := range 20 {
			line := "sub_thresh_" + strconv.Itoa(g) + "_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
			xb.WriteString(line)
			yb.WriteString(line)
		}
	}
	for i := range 200 {
		line := "second_large_block_" + strconv.Itoa(i) + "_padding_0123456789abcdef\n"
		xb.WriteString(line)
		yb.WriteString(line)
	}
	xb.WriteString("tail_old\n")
	yb.WriteString("tail_new\n")

	xs, ys := xb.String(), yb.String()
	blks, skipBytes := findInteriorBlocks(nil, xs, ys, block.Make(0, 0, len(xs), len(ys)))
	if len(blks) < 2 || skipBytes < 18000 {
		t.Fatalf("findInteriorBlocks found %d blocks (%d bytes), want >=2 blocks >= 18000 bytes: %+v", len(blks), skipBytes, blks)
	}
}

// Exactly byteMinSkip (2048) skipped interior bytes with zero prefix/suffix
// must still populate active blocks rather than taking the eager path.
func TestSplitExactMinSkip(t *testing.T) {
	var mid strings.Builder
	for i := range byteMinSkip / 64 {
		// 64 bytes per line * (byteMinSkip/64) lines = byteMinSkip bytes.
		mid.WriteString("unchanged_interior_block_line_")
		mid.WriteByte(byte('0' + (i/10)%10))
		mid.WriteByte(byte('0' + i%10))
		mid.WriteString("_padding_0123456789abcdefghijkl\n")
	}
	if mid.Len() != byteMinSkip {
		t.Fatalf("mid len = %d, want %d", mid.Len(), byteMinSkip)
	}
	var headX, headY, tailX, tailY strings.Builder
	for i := range 50 {
		headX.WriteString("head_old_" + strconv.Itoa(i) + "_padding_0123456789\n")
		headY.WriteString("head_new_" + strconv.Itoa(i) + "_padding_0123456789\n")
		tailX.WriteString("tail_old_" + strconv.Itoa(i) + "_padding_0123456789\n")
		tailY.WriteString("tail_new_" + strconv.Itoa(i) + "_padding_0123456789\n")
	}
	xs := headX.String() + mid.String() + tailX.String()
	ys := headY.String() + mid.String() + tailY.String()

	xl, yl, active := AppendSplit(nil, xs, ys, SkipInterior)
	defer xl.Release()
	defer yl.Release()

	if len(active) != 2 {
		t.Fatalf("Split active = %+v, want 2 active blocks around %d-byte interior", active, byteMinSkip)
	}
	wx, wy := splitOne(xs), splitOne(ys)
	defer wx.Release()
	defer wy.Release()
	if !slices.Equal(all(&xl), all(&wx)) {
		t.Fatalf("Split x lines mismatch")
	}
	if !slices.Equal(all(&yl), all(&wy)) {
		t.Fatalf("Split y lines mismatch")
	}
}

func TestActiveOffsets(t *testing.T) {
	prefix := strings.Repeat("common_prefix_line\n", 10)
	suffix := strings.Repeat("common_suffix_line\n", 10)
	xs := prefix + "old_a\nold_b\n" + suffix
	ys := prefix + "new_a\nnew_b\n" + suffix

	xl, yl, active := AppendSplit(nil, xs, ys, SkipEdges)
	defer xl.Release()
	defer yl.Release()

	if len(active) != 1 {
		t.Fatalf("got %d active blocks, want 1", len(active))
	}
	b := active[0]
	src, offs := xl.ActiveOffsets(b.X0, b.X1)
	if len(offs) != b.X1-b.X0+1 || src[offs[0]:offs[1]] != "old_a\n" {
		t.Fatalf("unexpected active offsets: len=%d first=%q", len(offs), src[offs[0]:offs[1]])
	}

	didPanic := false
	func() {
		defer func() {
			if recover() != nil {
				didPanic = true
			}
		}()
		xl.ActiveOffsets(0, b.X0)
	}()
	if !didPanic {
		t.Fatal("ActiveOffsets on unmaterialized prefix did not panic")
	}
}

// TestCommonPrefixSuffixLongNewlines exercises >33 KiB runs of '\n' so SIMD
// uint8 newline accumulators must flush across multiple batches without
// overflowing.
func TestCommonPrefixSuffixLongNewlines(t *testing.T) {
	const n = 40 * 1024
	nls := strings.Repeat("\n", n)

	if p := commonPrefix(nls+"x\n", nls+"y\n"); p.bytes != n || p.lines != n {
		t.Fatalf("commonPrefix = %+v, want {bytes:%d lines:%d}", p, n, n)
	}
	if s := commonSuffix("x"+nls, "y"+nls); s.bytes != n || s.lines != n {
		t.Fatalf("commonSuffix = %+v, want {bytes:%d lines:%d}", s, n, n)
	}

	xs := nls + "old\n" + nls
	ys := nls + "new\n" + nls
	xl, yl, active := AppendSplit(nil, xs, ys, SkipEdges)
	defer xl.Release()
	defer yl.Release()
	if xl.Len() != 2*n+1 || yl.Len() != 2*n+1 {
		t.Fatalf("Split lens = (%d, %d), want (%d, %d)", xl.Len(), yl.Len(), 2*n+1, 2*n+1)
	}
	if len(active) != 1 || active[0] != block.Make(n, n, n+1, n+1) {
		t.Fatalf("Split active = %+v, want single block at [%d,%d)", active, n, n+1)
	}
}

// TestSplitParallelEager exercises splitEagerPair's parallel path (>=2 MiB
// active bytes with no skipped blocks) under -race.
func TestSplitParallelEager(t *testing.T) {
	const nLines = 45000
	xs := strings.Repeat("old_parallel_eager_line_01\n", nLines)
	ys := strings.Repeat("new_parallel_eager_line_02\n", nLines)

	xl, yl, active := AppendSplit(nil, xs, ys, SkipInterior)
	defer xl.Release()
	defer yl.Release()

	if xl.Len() != nLines || yl.Len() != nLines {
		t.Fatalf("Split lens = (%d, %d), want (%d, %d)", xl.Len(), yl.Len(), nLines, nLines)
	}
	if len(active) != 1 || active[0] != block.Make(0, 0, nLines, nLines) {
		t.Fatalf("Split active = %+v, want single full block", active)
	}
}

// TestSplitParallelLazyWithInterior exercises lazySplitter.splitPair's parallel
// path (>=2 MiB active bytes) when matched interior blocks are present.
func TestSplitParallelLazyWithInterior(t *testing.T) {
	const sideLines = 25000
	headX := strings.Repeat("head_old_parallel_line_01\n", sideLines)
	headY := strings.Repeat("head_new_parallel_line_02\n", sideLines)
	tailX := strings.Repeat("tail_old_parallel_line_03\n", sideLines)
	tailY := strings.Repeat("tail_new_parallel_line_04\n", sideLines)

	var mid strings.Builder
	for i := range 200 {
		mid.WriteString("unchanged_interior_parallel_anchor_")
		mid.WriteString(strconv.Itoa(i))
		mid.WriteString("_0123456789abcdef\n")
	}
	middle := mid.String()

	xs := headX + middle + tailX
	ys := headY + middle + tailY

	xl, yl, active := AppendSplit(nil, xs, ys, SkipInterior)
	defer xl.Release()
	defer yl.Release()

	wantLines := 2*sideLines + 200
	if xl.Len() != wantLines || yl.Len() != wantLines {
		t.Fatalf("Split lens = (%d, %d), want (%d, %d)", xl.Len(), yl.Len(), wantLines, wantLines)
	}
	if len(active) < 2 {
		t.Fatalf("Split active = %+v, want >= 2 active blocks around interior match", active)
	}
}

// TestSplitLazyDenseGrow exercises pool.Ints.Grow in lazySplitter.split before
// both an interior matched block and a common suffix when dense "\n"-only
// active spans exceed the initial 1-line-per-16-bytes estimate.
func TestSplitLazyDenseGrow(t *testing.T) {
	t.Run("before_suffix", func(t *testing.T) {
		suffix := strings.Repeat("common_suffix_line_0123456789abcdef\n", 100)
		xs := "x\n" + strings.Repeat("\n", 4080) + suffix
		ys := "y\n" + strings.Repeat("z\n", 4080) + suffix

		xl, yl, active := AppendSplit(nil, xs, ys, SkipEdges)
		defer xl.Release()
		defer yl.Release()

		want := 1 + 4080 + 100
		if xl.Len() != want || yl.Len() != want {
			t.Fatalf("Split lens = (%d, %d), want (%d, %d)", xl.Len(), yl.Len(), want, want)
		}
		if len(active) != 1 || active[0] != block.Make(0, 0, 4081, 4081) {
			t.Fatalf("Split active = %+v, want [0,4081)", active)
		}
	})

	t.Run("before_interior", func(t *testing.T) {
		var mid strings.Builder
		for i := range 150 {
			mid.WriteString("interior_grow_block_line_")
			mid.WriteString(strconv.Itoa(i))
			mid.WriteString("_0123456789abcdef\n")
		}
		xs := "x\n" + strings.Repeat("\n", 3999) + mid.String() + "tail_x\n"
		ys := "y\n" + strings.Repeat("z\n", 3999) + mid.String() + "tail_y\n"

		xl, yl, active := AppendSplit(nil, xs, ys, SkipInterior)
		defer xl.Release()
		defer yl.Release()

		want := 1 + 3999 + 150 + 1
		if xl.Len() != want || yl.Len() != want {
			t.Fatalf("Split lens = (%d, %d), want (%d, %d)", xl.Len(), yl.Len(), want, want)
		}
		if len(active) < 2 {
			t.Fatalf("Split active = %+v, want >= 2 blocks around interior match", active)
		}
	})
}
