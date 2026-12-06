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

// Package fuzzprog generates structured diff inputs from compact 3-byte
// bytecode programs for coverage-guided fuzz tests.
//
// A program is a sequence of 3-byte instructions (op, a, b) that build two
// parallel sequences x and y. Seed inputs are constructed with [Build] and the
// instruction constructors ([Shared], [Single], [Dense], [Repeat], [Unique],
// [Drift], [Blocks]). Programs execute into integer slices via [RunInts] or
// into line-based text via [RunText].
package fuzzprog

import (
	"strconv"
	"strings"
)

// Inst is a single 3-byte instruction in a fuzz program.
type Inst struct {
	op, a, b byte
}

// Build encodes instructions into bytecode for [RunInts] and [RunText].
//
//	prog := fuzzprog.Build(
//		fuzzprog.Shared(2, 0),
//		fuzzprog.Single(1, 2),
//		fuzzprog.Shared(1, 0),
//	)
//	// x = [1000 1001 1002 1026 1027]
//	// y = [1000 1001 1002 1013 1014 1015 1026 1027]
func Build(insts ...Inst) []byte {
	prog := make([]byte, 0, len(insts)*3)
	for _, inst := range insts {
		prog = append(prog, inst.op, inst.a, inst.b)
	}
	return prog
}

// Shared returns an instruction that appends a block of matching elements to
// both x and y. The operands n and style scale the block length, and style
// selects unique vs repeated elements.
//
//	Shared(3, 0)   // unique elements
//	// x = [1000 1001 1002 1003]
//	// y = [1000 1001 1002 1003]
//
//	Shared(3, 64)  // repeated elements from 0..63
//	// x = [45 1 7 49]
//	// y = [45 1 7 49]
//
//	Shared(3, 192) // repeated elements from 0..4
//	// x = [4 0 0 3]
//	// y = [4 0 0 3]
func Shared(n, style uint8) Inst { return Inst{opShared, n, style} }

// Single returns an instruction that appends a one-sided or 1-vs-many
// asymmetric span. The operand n scales the span length, and mode selects the
// side, 1-vs-many vs pure insert/delete, and unique vs small-alphabet elements.
//
//	Single(2, 0) // 1 element in x vs 5 unique elements in y
//	// x = [1000]
//	// y = [1010 1011 1012 1013 1014]
//
//	Single(2, 3) // 5 unique elements deleted from x
//	// x = [1010 1011 1012 1013 1014]
//	// y = []
//
//	Single(2, 6) // 5 small-alphabet (0..4) elements inserted in y
//	// x = []
//	// y = [3 1 2 1 0]
func Single(n, mode uint8) Inst { return Inst{opSingle, n, mode} }

// Dense returns an instruction that appends a high-edit region with frequent
// substitutions in y. The operand n scales the length and alpha selects the
// alphabet size.
//
//	Dense(0, 0) // binary alphabet (0..1), len 16
//	// x = [0 1 0 0 1 0 1 0 ...]
//	// y = [1 1 0 1 1 1 1 0 ...]
//
//	Dense(0, 3) // 5-symbol alphabet (0..4), len 16
//	// x = [4 2 0 0 3 2 0 0 ...]
//	// y = [0 2 4 0 3 2 3 0 ...]
//
//	Dense(1, 3) // 5-symbol alphabet (0..4), len 22
//	// x = [0 4 1 1 4 1 1 2 ...]
//	// y = [2 0 1 1 4 0 1 2 ...]
func Dense(n, alpha uint8) Inst { return Inst{opDense, n, alpha} }

// Repeat returns an instruction that appends a repetitive low-alphabet sequence
// with sparse periodic mismatches. The operand n scales the length and alpha
// selects the alphabet size.
//
//	Repeat(0, 0) // 4-symbol cycle (0..3), len 64
//	// x = [0 2 3 3 1 1 2 0 ...]
//	// y = [1 2 3 3 1 1 2 0 ...]
//
//	Repeat(0, 4) // 8-symbol cycle (0..7), len 64
//	// x = [0 2 3 3 5 6 7 7 ...]
//	// y = [1 2 3 3 5 6 7 7 ...]
func Repeat(n, alpha uint8) Inst { return Inst{opRepeat, n, alpha} }

// Unique returns an instruction that appends sequential unique elements with
// mismatches. A nonzero offset shifts this and subsequent instructions to a
// wide value range, and n scales the length.
//
//	Unique(0, 1) // default offset, sparse mismatches
//	// x = [1000 1001 1002 1003 1004]
//	// y = [1000 501001 1002 501003 1004]
//
//	Unique(1, 2) // wide offset (100000+), periodic mismatches
//	// x = [101000 101001 ... 101007 101008]
//	// y = [601000 101001 ... 601007 101008]
func Unique(offset, n uint8) Inst { return Inst{opUnique, offset, n} }

// Drift returns an instruction that appends a region with insertions and
// deletions. The operand n scales the length, and mode selects delete-only
// drift vs balanced random edits, alphabet size, and edit rate.
//
//	Drift(0, 0) // delete-only drift, len (20, 16)
//	// x = [1091 1015 1024 1076 1040 1091 ...]
//	// y = [1015 1024 1076 1040 1120 1113 ...]
//
//	Drift(0, 1) // balanced inserts/deletes over 0..63, len (20, 20)
//	// x = [58 29 57 34 54 35 ...]
//	// y = [58 57 34 11 35 44 ...]
//
//	Drift(0, 3) // balanced inserts/deletes over 0..4, len (20, 23)
//	// x = [0 3 1 0 0 1 ...]
//	// y = [3 1 0 0 1 4 ...]
func Drift(n, mode uint8) Inst { return Inst{opDrift, n, mode} }

// Blocks returns an instruction that appends repeated matching blocks separated
// by single mismatches. The operand count sets the number of blocks and size
// sets the block length.
//
//	Blocks(1, 0) // 2 blocks of 10 matching elements
//	// x = [-1000 1000..1009 -1001 1011..1020]
//	// y = [-2000 1000..1009 -2001 1011..1020]
//
//	Blocks(0, 5) // 1 block of 15 matching elements
//	// x = [-1000 1000..1014]
//	// y = [-2000 1000..1014]
func Blocks(count, size uint8) Inst { return Inst{opBlocks, count, size} }

// RunInts executes prog and returns the generated integer slices x and y.
// Programs and outputs are bounded in size, and trailing incomplete bytes are
// ignored.
func RunInts(prog []byte) (x, y []int) {
	if len(prog) > 72 {
		prog = prog[:72]
	}
	// Stack-allocated xorshift avoids per-call RNG allocation and mixes
	// instruction bytes directly into the state.
	state := uint32(0x9e3779b9)
	nextRand := func() uint32 {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		return state
	}

	offset := 0
	seq := 1000
	for i := 0; i+2 < len(prog) && len(x) < 16_000 && len(y) < 16_000; i += 3 {
		op, a, b := prog[i]%numOps, int(prog[i+1]), int(prog[i+2])
		state ^= uint32(prog[i])<<16 | uint32(prog[i+1])<<8 | uint32(prog[i+2])
		switch op {
		case opShared:
			n := 1 + a + (b & 63)
			switch {
			case b&64 == 0:
				for k := range n {
					v := offset + seq + k
					x = append(x, v)
					y = append(y, v)
				}
				seq += n
			case b&128 == 0:
				for range n {
					v := offset + int(nextRand()%64)
					x = append(x, v)
					y = append(y, v)
				}
			default:
				for range n {
					v := offset + int(nextRand()%5)
					x = append(x, v)
					y = append(y, v)
				}
			}
		case opSingle:
			kLen := 1 + a*2
			oneOnOther := b&2 == 0
			smallAlpha := b&4 != 0
			nextVal := func(k int) int {
				if smallAlpha {
					return offset + int(nextRand()%5)
				}
				return offset + seq + 10 + k
			}
			if b&1 == 0 {
				if oneOnOther {
					x = append(x, offset+seq)
				}
				for k := range kLen {
					y = append(y, nextVal(k))
				}
			} else {
				for k := range kLen {
					x = append(x, nextVal(k))
				}
				if oneOnOther {
					y = append(y, offset+seq)
				}
			}
			seq += kLen + 20
		case opDense:
			n := 16 + a*6
			alpha := 2 + (b % 128)
			for k := range n {
				v := offset + int(nextRand()%uint32(alpha))
				x = append(x, v)
				if int(nextRand()%4) == 0 || k%5 == 0 {
					y = append(y, offset+int(nextRand()%uint32(alpha)))
				} else {
					y = append(y, v)
				}
			}
		case opRepeat:
			n := 64 + a*10
			alpha := 4 + (b % 32)
			for k := range n {
				v := (k + int(nextRand()%2)) % alpha
				x = append(x, offset+v)
				if k%31 == 0 {
					y = append(y, offset+(v+1)%alpha)
				} else {
					y = append(y, offset+v)
				}
			}
		case opUnique:
			if a > 0 {
				offset = a * 100_000
			}
			n := 1 + b*4
			for k := range n {
				u := offset + seq + k
				x = append(x, u)
				mismatch := k == n/3 || k == (2*n)/3
				if a > 0 {
					mismatch = k%7 == 0
				}
				if mismatch {
					y = append(y, u+500_000)
				} else {
					y = append(y, u)
				}
			}
			seq += n + 10
		case opDrift:
			n := 20 + a*8
			if b&1 == 0 {
				for k := range n {
					v := offset + seq + int(nextRand()%128)
					x = append(x, v)
					if k%5 != 0 {
						y = append(y, v)
					}
				}
				seq += 200
			} else {
				alpha := uint32(64)
				if b&2 != 0 {
					alpha = 5
				}
				mod := max(3, b%20)
				for range n {
					v := offset + int(nextRand()%alpha)
					r := int(nextRand() % uint32(mod))
					if r == 0 {
						x = append(x, v)
					} else if r == 1 {
						x = append(x, v)
						y = append(y, v, offset+int(nextRand()%alpha))
					} else {
						x = append(x, v)
						y = append(y, v)
					}
				}
			}
		case opBlocks:
			cnt := 1 + (a % 42)
			blkLen := 10 + (b % 95)
			for k := range cnt {
				if len(x) >= 16_000 {
					break
				}
				x = append(x, -1000-k)
				y = append(y, -2000-k)
				for j := range blkLen {
					v := offset + seq + j
					x = append(x, v)
					y = append(y, v)
				}
				seq += blkLen + 1
			}
		}
	}
	return x, y
}

// TextConfig configures text rendering in [RunText].
type TextConfig struct {
	// MaxBytes bounds the approximate byte length of each returned string.
	// If zero or negative, a default bound is used.
	MaxBytes int

	// NoNewlineX omits the trailing newline from x when x is non-empty.
	NoNewlineX bool

	// NoNewlineY omits the trailing newline from y when y is non-empty.
	NoNewlineY bool
}

// RunText executes prog and renders the generated sequences as line-based
// strings x and y. Equal integers render to identical lines and distinct
// integers render to distinct lines.
func RunText(prog []byte, cfg TextConfig) (x, y string) {
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 400_000
	}
	xi, yi := RunInts(prog)
	x = renderLines(xi, maxBytes, cfg.NoNewlineX)
	y = renderLines(yi, maxBytes, cfg.NoNewlineY)
	return x, y
}

const (
	opShared byte = iota
	opSingle
	opDense
	opRepeat
	opUnique
	opDrift
	opBlocks
	numOps
)

var slidableLines = [5]string{
	"\n",
	"\tif ok {\n",
	"\t\tdoWork()\n",
	"\t}\n",
	"}\n",
}

const padBytes = "a0b1c2d3e4f5g6h7i8j9k0l1m2n3o4p5q6r7s8t9u0v1w2x3y4z5a6b7c8d9e0f1g2h3i4j5k6l7m8n9o0p1q2r3s4t5u6v7w8x9y0z1a2b3c4d5e6f7g8h9i0j1k2l3m4n5o6p7q8r9"

func renderLines(elems []int, maxBytes int, noNewline bool) string {
	var b strings.Builder
	var numBuf [24]byte
	for _, v := range elems {
		if b.Len() >= maxBytes {
			break
		}
		if v >= 0 && v < len(slidableLines) {
			b.WriteString(slidableLines[v])
			continue
		}
		padLen := int((uint64(v) * 17) % uint64(len(padBytes)))
		b.WriteByte('L')
		b.Write(strconv.AppendInt(numBuf[:0], int64(v), 10))
		b.WriteByte('_')
		b.WriteString(padBytes[:padLen])
		b.WriteByte('\n')
	}
	s := b.String()
	if noNewline && strings.HasSuffix(s, "\n") {
		s = s[:len(s)-1]
	}
	return s
}
