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

package textdiff_test

import (
	"errors"
	"fmt"
	"os"

	"znkr.io/diff/textdiff"
)

func ExampleUnified() {
	x := `this paragraph
is not
changed and
barely long
enough to
create a
new hunk

this paragraph
is going to be
removed
`

	y := `this is a new paragraph
that is inserted at the top

this paragraph
is not
changed and
barely long
enough to
create a
new hunk
`
	fmt.Print(textdiff.Unified(x, y))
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

func ExampleIndentHeuristic() {
	x := `// ...
["foo", "bar", "baz"].map do |i|
  i.upcase
end
`

	y := `// ...
["foo", "bar", "baz"].map do |i|
  i
end

["foo", "bar", "baz"].map do |i|
  i.upcase
end
`

	fmt.Println("With textdiff.IndentHeuristic:")
	fmt.Print(textdiff.Unified(x, y, textdiff.IndentHeuristic()))
	fmt.Println()
	fmt.Println("Without textdiff.IndentHeuristic:")
	fmt.Print(textdiff.Unified(x, y))
	// Output:
	// With textdiff.IndentHeuristic:
	// @@ -1,4 +1,8 @@
	//  // ...
	// +["foo", "bar", "baz"].map do |i|
	// +  i
	// +end
	// +
	//  ["foo", "bar", "baz"].map do |i|
	//    i.upcase
	//  end
	//
	// Without textdiff.IndentHeuristic:
	// @@ -1,4 +1,8 @@
	//  // ...
	//  ["foo", "bar", "baz"].map do |i|
	// +  i
	// +end
	// +
	// +["foo", "bar", "baz"].map do |i|
	//    i.upcase
	//  end
}

func ExampleWriteUnified() {
	x := "one\ntwo\nthree\n"
	y := "one\n2\nthree\n"
	if err := textdiff.WriteUnified(os.Stdout, x, y); err != nil {
		panic(err)
	}
	// Output:
	// @@ -1,3 +1,3 @@
	//  one
	// -two
	// +2
	//  three
}

func ExampleUnifiedHeader() {
	x := "one\ntwo\nthree\n"
	y := "one\n2\nthree\n"
	fmt.Print(textdiff.Unified(x, y, textdiff.UnifiedHeader("a/numbers.txt", "b/numbers.txt")))
	// Output:
	// --- a/numbers.txt
	// +++ b/numbers.txt
	// @@ -1,3 +1,3 @@
	//  one
	// -two
	// +2
	//  three
}

func ExampleParsePatch() {
	patch := `diff --git a/numbers.txt b/numbers.txt
index 5626abf..4d07d1e 100644
--- a/numbers.txt
+++ b/numbers.txt
@@ -1,3 +1,3 @@
 one
-two
+2
 three
`
	p, err := textdiff.ParsePatch(patch)
	if err != nil {
		panic(err)
	}
	for _, f := range p.Files {
		fmt.Printf("%s -> %s (%d hunk)\n", f.X, f.Y, len(f.Hunks))
		for _, e := range f.Hunks[0].Edits {
			fmt.Printf("%s %q\n", e.Op, e.Line)
		}
	}
	// Output:
	// a/numbers.txt -> b/numbers.txt (1 hunk)
	// Match "one\n"
	// Delete "two\n"
	// Insert "2\n"
	// Match "three\n"
}

func ExampleParsePatch_errors() {
	_, err := textdiff.ParsePatch("--- a/x\n+++ b/x\n@@ invalid @@\n")
	if pe, ok := errors.AsType[*textdiff.ParseError](err); ok {
		fmt.Printf("syntax error on line %d: %s\n", pe.Line, pe.Msg)
	}
	// Output:
	// syntax error on line 3: malformed hunk header
}

func ExampleParseHunks() {
	diff := textdiff.Unified("one\ntwo\nthree\n", "one\n2\nthree\n")
	hunks, err := textdiff.ParseHunks(diff)
	if err != nil {
		panic(err)
	}
	for _, e := range hunks[0].Edits {
		fmt.Printf("%s %q\n", e.Op, e.Line)
	}
	// Output:
	// Match "one\n"
	// Delete "two\n"
	// Insert "2\n"
	// Match "three\n"
}
