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

package diff_test

import (
	"fmt"
	"hash/maphash"
	"strings"

	"znkr.io/diff"
)

// Compare two strings line by line and output the difference as a
// pseudo-unified diff output (i.e. it's similar to what diff -u would produce).
// The format is not a correct unified diff though, in particular line endings
// (esp. at the end of the input) are handled differently.
//
// More generally, comparing text line by line is better solved with the
// textdiff subpackage.
func ExampleHunks_pseudoUnified() {
	x := `this paragraph
is not
changed and
barely long
enough to
create a
new hunk

this paragraph
is going to be
removed`

	y := `this is a new paragraph
that is inserted at the top

this paragraph
is not
changed and
barely long
enough to
create a
new hunk`

	xlines := strings.Split(x, "\n")
	ylines := strings.Split(y, "\n")
	hunks := diff.Hunks(xlines, ylines)
	for _, h := range hunks {
		fmt.Printf("@@ -%d,%d +%d,%d @@\n", h.PosX+1, h.EndX-h.PosX, h.PosY+1, h.EndY-h.PosY)
		for _, edit := range h.Edits {
			switch edit.Op {
			case diff.Match:
				fmt.Printf(" %s\n", edit.X)
			case diff.Delete:
				fmt.Printf("-%s\n", edit.X)
			case diff.Insert:
				fmt.Printf("+%s\n", edit.Y)
			default:
				panic("never reached")
			}
		}
	}
	// Output:
	// @@ -1,3 +1,6 @@
	// +this is a new paragraph
	// +that is inserted at the top
	// +
	//  this paragraph
	//  is not
	//  changed and
	// @@ -5,7 +8,3 @@
	//  enough to
	//  create a
	//  new hunk
	// -
	// -this paragraph
	// -is going to be
	// -removed
}

// Compare two strings rune by rune.
func ExampleEdits_runes() {
	x := []rune("Hello, World")
	y := []rune("Hello, 世界")
	edits := diff.Edits(x, y)
	for _, edit := range edits {
		switch edit.Op {
		case diff.Match:
			fmt.Printf("%s", string(edit.X))
		case diff.Delete:
			fmt.Printf("[-%s-]", string(edit.X))
		case diff.Insert:
			fmt.Printf("{+%s+}", string(edit.Y))
		default:
			panic("never reached")
		}
	}
	// Output:
	// Hello, [-W-][-o-][-r-][-l-][-d-]{+世+}{+界+}
}

// Compare two strings word by word.
func ExampleEdits_words() {
	x := strings.Fields("calm seas reflect the sky")
	y := strings.Fields("restless seas reflect the sky defiantly")
	edits := diff.Edits(x, y)
	for i, edit := range edits {
		if i > 0 {
			fmt.Print(" ")
		}
		switch edit.Op {
		case diff.Match:
			fmt.Printf("%s", edit.X)
		case diff.Delete:
			fmt.Printf("[-%s-]", edit.X)
		case diff.Insert:
			fmt.Printf("{+%s+}", edit.Y)
		default:
			panic("never reached")
		}
	}
	// Output:
	// [-calm-] {+restless+} seas reflect the sky {+defiantly+}
}

func ExampleContext() {
	x := strings.Fields("calm seas reflect the sky")
	y := strings.Fields("restless seas reflect the sky defiantly")
	hunks := diff.Hunks(x, y, diff.Context(1))
	for i, h := range hunks {
		if i > 0 {
			fmt.Print(" … ")
		}
		for i, edit := range h.Edits {
			if i > 0 {
				fmt.Print(" ")
			}
			switch edit.Op {
			case diff.Match:
				fmt.Printf("%s", edit.X)
			case diff.Delete:
				fmt.Printf("[-%s-]", edit.X)
			case diff.Insert:
				fmt.Printf("{+%s+}", edit.Y)
			default:
				panic("never reached")
			}
		}
	}
	// Output:
	// [-calm-] {+restless+} seas … sky {+defiantly+}
}

// caseInsensitive is a maphash.Hasher[string] whose equivalence relation
// ignores letter case.
type caseInsensitive struct{}

func (caseInsensitive) Hash(h *maphash.Hash, s string) { h.WriteString(strings.ToLower(s)) }

func (caseInsensitive) Equal(a, b string) bool { return strings.ToLower(a) == strings.ToLower(b) }

// Compare two slices of words, ignoring letter case.
func ExampleEditsHash() {
	x := []string{"Hello", "World", "and", "goodbye"}
	y := []string{"hello", "world", "or", "Goodbye"}
	for _, e := range diff.EditsHash(x, y, caseInsensitive{}) {
		switch e.Op {
		case diff.Match:
			fmt.Printf(" %s\n", e.X)
		case diff.Delete:
			fmt.Printf("-%s\n", e.X)
		case diff.Insert:
			fmt.Printf("+%s\n", e.Y)
		}
	}
	// Output:
	//  Hello
	//  World
	// -and
	// +or
	//  goodbye
}
