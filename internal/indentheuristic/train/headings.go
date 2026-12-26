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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"znkr.io/diff/internal/indentheuristic"
	"znkr.io/diff/textdiff"
)

const (
	numLocalLineFeats   = 27 // [0..26] purely local line features (Stage 1 input)
	numBaseHeadingFeats = 27 // local-only features for Precomputed Per-Family baseline
	numUnivNoFPFeats    = 36 // [0..35] universal atomic + stack geometry (no file FP)
	numAtomicFeats      = 42 // [0..41] universal atomic + stack geometry + 6 file FP
	numStage1Ch         = 2  // ch0: pDecl (any AST decl), ch1: pDeep (deepest AST decl)
	numStage1CtxFeats   = 3 * numStage1Ch
	numHeadingFeats     = numAtomicFeats + numStage1CtxFeats // 48 Stage 2 features
	maxHeadingHidden    = 8
)

// astHeadingDecl represents a true multi-line declaration/section node in a
// file's Tree-sitter AST that serves as a human-readable hunk heading.
type astHeadingDecl struct {
	startRow  int // 0-indexed first line of the declaration signature
	headerEnd int // 0-indexed last line of multi-line signature (usually == startRow)
	endRow    int // 0-indexed last line of the declaration body
	nodeType  string
}

func isHeadingASTNode(typ string) bool {
	switch typ {
	case "function_declaration", "function_definition", "function_item",
		"function_expression", "arrow_function", "generator_function_declaration",
		"fun_decl", "function_clause", "defun",
		"method_declaration", "method_definition", "method", "singleton_method", "method_elem",
		"constructor_declaration", "destructor_declaration", "property_declaration",
		"class_declaration", "class_definition", "class_specifier", "class",
		"module", "mod_item", "namespace_definition", "namespace_declaration",
		"struct_declaration", "struct_definition", "struct_item", "struct_specifier",
		"enum_declaration", "enum_definition", "enum_item", "enum_specifier",
		"trait_item", "trait_declaration", "impl_item",
		"interface_declaration", "protocol_declaration", "record_declaration",
		"object_declaration", "type_declaration", "type_item",
		"subroutine_declaration_statement", "macro_definition",
		"test_declaration", "rule_set":
		return true
	}
	return false
}

// parseASTHeadingDecls parses src with Tree-sitter and returns all multi-line
// heading declarations sorted outer-to-inner.
func parseASTHeadingDecls(filename string, src []byte, lines []string) ([]astHeadingDecl, bool) {
	if len(src) == 0 || len(src) > 2<<20 {
		return nil, false
	}
	entry := grammars.DetectLanguage(filename)
	if entry == nil {
		return nil, false
	}
	switch entry.Name {
	case "markdown", "markdown_inline", "text", "gitcommit", "diff", "csv", "tsv", "json", "yaml":
		return nil, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tree, err := entry.ParseStrict(ctx, src)
	if tree != nil {
		defer tree.Release()
	}
	if err != nil || tree == nil || tree.ParseStoppedEarly() {
		return nil, false
	}
	root := tree.RootNode()
	if root == nil {
		return nil, false
	}
	if root.HasError() {
		if float64(countErrorBytes(root))/float64(max(1, len(src))) > 0.15 {
			return nil, false
		}
	}
	lang := entry.Language()
	nLines := len(lines)

	var decls []astHeadingDecl
	type key struct{ a, b int }
	seen := map[key]bool{}
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || n.IsError() || n.IsMissing() {
			return
		}
		typ := n.Type(lang)
		if n.IsNamed() && n != root && isHeadingASTNode(typ) {
			a := int(n.StartPoint().Row)
			b := int(n.EndPoint().Row)
			if n.EndPoint().Column == 0 && b > a {
				b--
			}
			if a >= 0 && b > a && b < nLines && !seen[key{a, b}] {
				seen[key{a, b}] = true
				// Find where the declaration's body begins so multi-line
				// signatures (e.g. C return type on line a, name on a+1, `{` on a+2)
				// accept any line of the signature fairly.
				hdrEnd := a
				for ci := range n.ChildCount() {
					ch := n.Child(ci)
					if ch == nil {
						continue
					}
					ct := ch.Type(lang)
					if strings.Contains(ct, "block") || strings.Contains(ct, "body") || ct == "compound_statement" || ct == "suite" {
						br := int(ch.StartPoint().Row)
						if br > a && br <= a+6 {
							hdrEnd = br
						}
						break
					}
				}
				decls = append(decls, astHeadingDecl{
					startRow:  a,
					headerEnd: hdrEnd,
					endRow:    b,
					nodeType:  typ,
				})
			}
		}
		for i := range n.ChildCount() {
			walk(n.Child(i))
		}
	}
	walk(root)
	return decls, true
}

// xdiffDefaultHeading reproduces Git's exact default xdiff funcname heuristic
// (xdl_default_funcname in xdiff/xemit.c): scan backward from hunkStart-1 down
// to 0 for the first line starting at column 0 with [a-zA-Z_$].
func xdiffDefaultHeading(lines []string, hunkStart int) (row int, text string) {
	for i := min(hunkStart-1, len(lines)-1); i >= 0; i-- {
		s := lines[i]
		if len(s) == 0 {
			continue
		}
		c := s[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$' {
			return i, strings.TrimSpace(s)
		}
	}
	return -1, ""
}

// gitXfuncnameDriver maps common file extensions to Git's built-in xfuncname
// drivers (matching `gitattributes(5)`).
func gitXfuncnameDriver(path string) string {
	ext := strings.ToLower(filepath.Ext(filepath.Base(path)))
	switch ext {
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".go":
		return "golang"
	case ".py", ".pyi":
		return "python"
	case ".java":
		return "java"
	case ".rs":
		return "rust"
	case ".rb", ".rake", ".gemspec":
		return "ruby"
	case ".php":
		return "php"
	case ".pl", ".pm", ".t":
		return "perl"
	case ".html", ".htm", ".xml", ".xhtml", ".svg":
		return "html"
	case ".cs":
		return "csharp"
	case ".sh", ".bash", ".zsh", ".ksh":
		return "bash"
	case ".css", ".scss", ".less":
		return "css"
	case ".ex", ".exs":
		return "elixir"
	case ".scm", ".ss", ".rkt", ".el", ".lisp":
		return "scheme"
	case ".m", ".mm":
		return "objc"
	case ".kt", ".kts":
		return "kotlin"
	case ".f90", ".f95":
		return "fortran"
	default:
		return ""
	}
}

// gitDiffHeadings runs real `git diff` on (oldData, newData) inside a temporary
// git worktree (with optional built-in `.gitattributes` xfuncname driver) and
// returns a map from 0-indexed hunk start line (h.X0) to the heading text
// emitted after `@@ -a,b +c,d @@ `.
func gitDiffHeadings(tmpRepo, filename string, oldData, newData []byte, useDriver bool) map[int]string {
	out := map[int]string{}
	base := "target" + filepath.Ext(filename)
	attrPath := filepath.Join(tmpRepo, ".gitattributes")
	if useDriver {
		if drv := gitXfuncnameDriver(filename); drv != "" {
			_ = os.WriteFile(attrPath, []byte("* diff="+drv+"\n"), 0o644)
		} else {
			_ = os.Remove(attrPath)
		}
	} else {
		_ = os.Remove(attrPath)
	}
	targetPath := filepath.Join(tmpRepo, base)
	// Clean any prior tracked file and commit oldData so `git diff` applies
	// `.gitattributes` cleanly (note: `git diff --no-index` ignores repo
	// `.gitattributes`, whereas diffing working tree vs index honors it!).
	_ = os.WriteFile(targetPath, oldData, 0o644)
	addCmd := exec.Command("git", "-C", tmpRepo, "add", "-f", base)
	if err := addCmd.Run(); err != nil {
		return out
	}
	_ = os.WriteFile(targetPath, newData, 0o644)
	diffCmd := exec.Command("git", "-C", tmpRepo, "diff", "--no-color", "-U3", "--", base)
	raw, err := diffCmd.Output()
	if err != nil {
		// git diff returns 0 normally; ignore errors.
		return out
	}
	// Remove file from index before next file.
	_ = exec.Command("git", "-C", tmpRepo, "rm", "-qf", "--cached", base).Run()
	_ = os.Remove(targetPath)

	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("@@ -")) {
			continue
		}
		rest := string(line[4:])
		idx := strings.Index(rest, " @@")
		if idx < 0 {
			continue
		}
		rngPart := rest[:idx]
		heading := ""
		if idx+4 <= len(rest) {
			heading = strings.TrimSpace(rest[idx+4:])
		}
		// Parse old start line from `-X0,len` or `-X0`.
		sp := strings.IndexByte(rngPart, ' ')
		if sp < 0 {
			continue
		}
		oldRng := rngPart[:sp]
		if comma := strings.IndexByte(oldRng, ','); comma >= 0 {
			oldRng = oldRng[:comma]
		}
		x0, err := strconv.Atoi(oldRng)
		if err != nil {
			continue
		}
		if x0 > 0 {
			x0-- // 1-indexed -> 0-indexed
		}
		out[x0] = heading
	}
	return out
}

// ancestorCand is a single enclosing block on the unified nesting stack at hunk
// start L, with its resolved heading row and 42 language-agnostic atomic
// features (both float64 for training and pre-quantized int32 for inference).
// Stage 1 appends 6 learned stack-context channels at scoring time.
type ancestorCand struct {
	headRow int
	openRow int
	endRow  int
	feat    [numAtomicFeats]float64
	qfeat   [numAtomicFeats]int32
}

func lineIndentSimple(s string) int {
	ind := 0
	for i := range len(s) {
		switch s[i] {
		case ' ':
			ind++
		case '\t':
			ind += 8 - ind%8
		case '\n', '\r', '\f', '\v':
		default:
			return ind
		}
		if ind >= 200 {
			return 200
		}
	}
	return -1
}

func isAlnumASCII(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isPurePunctLine(tr string) bool {
	if tr == "" {
		return true
	}
	for i := range len(tr) {
		if isAlnumASCII(tr[i]) {
			return false
		}
	}
	return true
}

// hasPrefixBang reports whether s contains a prefix logical-NOT `!` (preceded
// by start, whitespace, or `(` and not followed by `=`), excluding Rust macro
// and Ruby predicate suffixes like `println!(` or `def save!`.
func hasPrefixBang(s string) bool {
	for i := range len(s) {
		if s[i] == '!' {
			if i+1 < len(s) && s[i+1] == '=' {
				continue
			}
			if i == 0 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '(' {
				return true
			}
		}
	}
	return false
}

// countWordsAndBeforeParen counts total identifier-like words in tr, the number
// of words occurring strictly before the first `(` (stopping early if a
// boolean/comparison/member operator like `!`, `.`, `->`, `&&`, `||`, `==`,
// `!=`, `<`, `>` precedes `(`), the length of the first word, and whether such
// an operator appeared before `(`.
func countWordsAndBeforeParen(tr string) (totalWords, beforeParen, firstWordLen int, hitOpBeforeParen bool) {
	beforeParen = -1
	seenParen := false
	stoppedBeforeP := false
	inWord := false
	curLen := 0
	for i := range len(tr) {
		c := tr[i]
		if c == '(' && !seenParen {
			if inWord {
				totalWords++
				if firstWordLen == 0 {
					firstWordLen = curLen
				}
				inWord = false
				curLen = 0
			}
			if !stoppedBeforeP {
				beforeParen = totalWords
			}
			seenParen = true
			continue
		}
		if !seenParen && !stoppedBeforeP {
			isOp := false
			switch c {
			case '!', '|', '?', ';':
				if c != '!' || i == 0 || tr[i-1] == ' ' || tr[i-1] == '\t' || (i+1 < len(tr) && tr[i+1] == '=') {
					isOp = true
				}
			case '&':
				if i+1 < len(tr) && tr[i+1] == '&' {
					isOp = true
				}
			case '=':
				if (i+1 < len(tr) && tr[i+1] == '=') || (i > 0 && tr[i-1] == '!') {
					isOp = true
				}
			case '<', '>':
				if (i+1 < len(tr) && tr[i+1] == '=') || (i > 0 && tr[i-1] == ' ' && i+1 < len(tr) && tr[i+1] == ' ') {
					isOp = true
				}
			case '.':
				isOp = true
			case '-':
				if i+1 < len(tr) && tr[i+1] == '>' {
					isOp = true
				}
			}
			if isOp {
				if inWord {
					totalWords++
					if firstWordLen == 0 {
						firstWordLen = curLen
					}
					inWord = false
					curLen = 0
				}
				beforeParen = totalWords
				stoppedBeforeP = true
				hitOpBeforeParen = true
				continue
			}
		}
		if isAlnumASCII(c) {
			inWord = true
			curLen++
		} else if inWord {
			totalWords++
			if firstWordLen == 0 {
				firstWordLen = curLen
			}
			inWord = false
			curLen = 0
		}
	}
	if inWord {
		totalWords++
		if firstWordLen == 0 {
			firstWordLen = curLen
		}
	}
	if !seenParen {
		beforeParen = -1
		hitOpBeforeParen = false
	}
	return totalWords, beforeParen, firstWordLen, hitOpBeforeParen
}

// computeFileFingerprint computes 6 zero-keyword file-level structural ratios
// directly from the unified stack spans (zero filenames, zero keywords):
// [0] fracBrace, [1] fracParenCol0, [2] fracIndentOnly, [3] fracTag,
// [4] fracCaseC, [5] meanSpanIndent.
func computeFileFingerprint(lines []string, spans [][2]int, isExplicitClose []bool) [6]float64 {
	var fp [6]float64
	if len(spans) == 0 {
		return fp
	}
	var nBrace, nParenCol0, nIndentOnly, nTag, nCaseC int
	var sumInd float64
	nSp := 0
	for _, sp := range spans {
		a, b := sp[0], sp[1]
		if a < 0 || b <= a || b >= len(lines) {
			continue
		}
		nSp++
		trA := strings.TrimSpace(lines[a])
		trB := strings.TrimSpace(lines[b])
		indA := max(0, lineIndentSimple(lines[a]))
		indB := lineIndentSimple(lines[b])
		sumInd += min(float64(indA), 24.0) / 16.0
		isBrace := strings.ContainsRune(trA, '{') || strings.ContainsRune(trB, '}')
		isTag := strings.HasPrefix(trA, "<") && !strings.HasPrefix(trA, "<!--")
		closeHasDelim := strings.ContainsRune(trB, '}') ||
			strings.ContainsRune(trB, ')') ||
			strings.ContainsRune(trB, ']') ||
			strings.Contains(trB, "</")
		if isBrace {
			nBrace++
		}
		if indA == 0 && strings.HasPrefix(trA, "(") {
			nParenCol0++
		}
		if isTag {
			nTag++
		}
		if b < len(isExplicitClose) {
			if isExplicitClose[b] && !closeHasDelim &&
				indB == indA && len(trB) > 0 && !isCommentLine(trB) &&
				(isAlnumASCII(trB[0]) || trB[0] == '#') {
				nCaseC++
			} else if !isExplicitClose[b] {
				nIndentOnly++
			}
		}
	}
	if nSp == 0 {
		return fp
	}
	inv := 1.0 / float64(nSp)
	fp[0] = float64(nBrace) * inv
	fp[1] = float64(nParenCol0) * inv
	fp[2] = float64(nIndentOnly) * inv
	fp[3] = float64(nTag) * inv
	fp[4] = float64(nCaseC) * inv
	fp[5] = sumInd * inv
	return fp
}

func isCommentLine(tr string) bool {
	if tr == "" {
		return false
	}
	return strings.HasPrefix(tr, "//") ||
		strings.HasPrefix(tr, "/*") ||
		strings.HasPrefix(tr, "*/") ||
		strings.HasPrefix(tr, "<!--") ||
		strings.HasPrefix(tr, "--") ||
		strings.HasPrefix(tr, "# ") || tr == "#" ||
		strings.HasPrefix(tr, "* ") || tr == "*" ||
		strings.HasPrefix(tr, `"""`) ||
		strings.HasPrefix(tr, "'''") ||
		strings.HasPrefix(tr, "```")
}

// extractEnclosingAncestors runs our unified O(W) stack matcher's spans and
// builds the outer-to-inner list of candidate enclosing heading lines for hunk
// start L, resolving Allman `{` (skipping intermediate comment lines) and
// multi-line `(` signatures automatically.
//
// Each candidate receives 42 atomic, zero-keyword features split cleanly into:
//   - [0..26]  Purely local line features (Stage 1 encoder input & Stage 2)
//   - [27..35] Stack geometry & preceding-line context (Stage 2)
//   - [36..41] 6-feature file-level structural fingerprint (Stage 2 optional)
//
// All cross-ancestor stack context (replacing outerHasParen, outerHasDeclParen,
// and isFirstParenAnc) is learned end-to-end by Stage 1 in headingModel.
func extractEnclosingAncestors(lines []string, spans [][2]int, fp [6]float64, hunkStart int) []ancestorCand {
	n := len(lines)
	if hunkStart <= 0 || hunkStart > n || len(spans) == 0 {
		return nil
	}
	prevCode := make([]int, n)
	lastCode := -1
	for i := range n {
		prevCode[i] = lastCode
		if lineIndentSimple(lines[i]) >= 0 && !isCommentLine(strings.TrimSpace(lines[i])) {
			lastCode = i
		}
	}
	// Map line b -> earliest opener a of a short (<=14 line) span closing at b
	// whose opener has `(`.
	sigStart := make(map[int]int, 16)
	for _, sp := range spans {
		a, b := sp[0], sp[1]
		if b > a && b-a <= 14 && strings.ContainsRune(lines[a], '(') {
			if prev, ok := sigStart[b]; !ok || a < prev {
				sigStart[b] = a
			}
		}
	}

	resolveHeader := func(a int) int {
		h := a
		tr := strings.TrimSpace(lines[h])
		// Allman-style `{` on its own line: step back to nearest non-comment line.
		if isPurePunctLine(tr) && prevCode[h] >= 0 {
			h = prevCode[h]
		}
		// Multi-line signature closing `)` on line h: jump to its `(` opener.
		if s0, ok := sigStart[h]; ok && s0 < h {
			h = s0
		}
		return h
	}

	type rawAnc struct {
		hRow, a, b int
	}
	var raw []rawAnc
	for _, sp := range spans {
		a, b := sp[0], sp[1]
		if a >= hunkStart || b < hunkStart {
			continue
		}
		hRow := resolveHeader(a)
		if hRow < 0 || hRow >= hunkStart {
			continue
		}
		raw = append(raw, rawAnc{hRow: hRow, a: a, b: b})
	}
	if len(raw) == 0 {
		return nil
	}
	// Sort outer-to-inner: smaller hRow first, then larger span (b - hRow) first.
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].hRow != raw[j].hRow {
			return raw[i].hRow < raw[j].hRow
		}
		return (raw[i].b - raw[i].hRow) > (raw[j].b - raw[j].hRow)
	})
	// Deduplicate by hRow (keeping widest span for that header).
	var uniq []rawAnc
	for _, r := range raw {
		if len(uniq) > 0 && uniq[len(uniq)-1].hRow == r.hRow {
			continue
		}
		uniq = append(uniq, r)
	}

	k := len(uniq)
	out := make([]ancestorCand, k)
	outerMaxSpan := 0.0

	for j, r := range uniq {
		h := r.hRow
		tr := strings.TrimSpace(lines[h])
		ind := max(0, lineIndentSimple(lines[h]))
		var f [numAtomicFeats]float64

		// [0..26] Purely local per-line atomic features (Stage 1 & Stage 2).
		f[0] = min(float64(ind), 24.0) / 16.0
		if ind == 0 {
			f[1] = 1.0
		}
		spanLog := math.Log(1.0+float64(r.b-h)) / 6.0
		f[2] = spanLog

		totW, beforeP, firstWLen, hitOpPre := countWordsAndBeforeParen(tr)
		pi := strings.IndexByte(tr, '(')
		// For S-expressions starting with `(`, count header tokens before the
		// next `(` or `)` on the same scale as `beforeP`.
		symBeforeP := beforeP
		if pi == 0 {
			w, inW := 0, false
			for i := 1; i < len(tr); i++ {
				c := tr[i]
				if c == '(' || c == ')' {
					if inW {
						w++
					}
					break
				}
				if isAlnumASCII(c) || c == '-' || c == '?' || c == '!' || c == '*' {
					inW = true
				} else if inW {
					w++
					inW = false
				}
			}
			if inW {
				w++
			}
			symBeforeP = w
		}
		f[3] = min(float64(totW), 8.0) / 8.0
		f[4] = min(float64(firstWLen), 10.0) / 10.0
		if pi >= 0 {
			f[5] = 1.0
			f[6] = min(float64(max(symBeforeP, 0)), 4.0) / 4.0
			if symBeforeP == 1 {
				f[7] = 1.0
			} else if symBeforeP >= 2 {
				f[8] = 1.0
			}
		}
		// Atomic identifier-before-paren measurements (no hardcoded length cutoff).
		if pi > 0 {
			pre := strings.TrimSpace(tr[:pi])
			if strings.Contains(pre, "::") {
				f[9] = 1.0
			}
			end := len(pre)
			for end > 0 && !isAlnumASCII(pre[end-1]) {
				end--
			}
			start := end
			for start > 0 && isAlnumASCII(pre[start-1]) {
				start--
			}
			w := pre[start:end]
			f[10] = min(float64(len(w)), 12.0) / 12.0
			for i := range len(w) {
				if w[i] == '_' || (w[i] >= 'A' && w[i] <= 'Z') {
					f[11] = 1.0
					break
				}
			}
		}
		if hitOpPre {
			f[12] = 1.0
		}
		if strings.Contains(tr, "==") || strings.Contains(tr, "!=") ||
			strings.Contains(tr, "<=") || strings.Contains(tr, ">=") ||
			strings.Contains(tr, "&&") || strings.Contains(tr, "||") ||
			strings.Contains(tr, " < ") || strings.Contains(tr, " > ") ||
			hasPrefixBang(tr) {
			f[13] = 1.0
		}
		if strings.ContainsRune(tr, ';') {
			f[14] = 1.0
		}
		// Single `=` at paren depth 0 separates assignments/initializers
		// (`x = foo(`, `arr[] = {`) from default params (`def f(x=1):`).
		pDepth := 0
		for ci := range len(tr) {
			switch tr[ci] {
			case '(':
				pDepth++
			case ')':
				if pDepth > 0 {
					pDepth--
				}
			case '=':
				if pDepth == 0 {
					prev, next := byte(0), byte(0)
					if ci > 0 {
						prev = tr[ci-1]
					}
					if ci+1 < len(tr) {
						next = tr[ci+1]
					}
					if prev != '=' && prev != '!' && prev != '<' && prev != '>' && next != '=' && next != '>' {
						f[15] = 1.0
					}
				}
			}
		}
		if len(tr) > 0 {
			if tr[0] == '(' {
				f[16] = 1.0
			}
			if tr[0] == '}' || tr[0] == ')' {
				f[17] = 1.0
			}
			if tr[len(tr)-1] == '{' || tr[len(tr)-1] == ':' {
				f[18] = 1.0
			}
		}
		if isCommentLine(tr) || strings.Contains(tr, "<<") {
			f[19] = 1.0
		}
		if strings.HasPrefix(tr, "<") && !strings.HasPrefix(tr, "</") && !strings.HasPrefix(tr, "<!--") {
			f[20] = 1.0
		}
		if strings.HasPrefix(tr, "[") || strings.HasPrefix(tr, "{") ||
			strings.HasSuffix(tr, "[") || strings.Contains(tr, "({") || strings.Contains(tr, "([") {
			f[21] = 1.0
		}
		// Inside-paren atoms: nested `(`, literal/cond punct, and second `(`
		// after first `)` (e.g. Go method receiver `func (r *T) Foo(`).
		if pi >= 0 {
			depth := 0
			closeIdx := -1
			for i := pi + 1; i < len(tr); i++ {
				c := tr[i]
				if c == '(' {
					depth++
					f[22] = 1.0
				} else if c == ')' {
					if depth == 0 {
						closeIdx = i
						break
					}
					depth--
				} else if c == '!' || c == '"' || c == '\'' || c == '?' ||
					(c == '-' && i+1 < len(tr) && tr[i+1] == '>') ||
					((c >= '0' && c <= '9') && !(i > pi+1 && isAlnumASCII(tr[i-1]))) {
					f[23] = 1.0
				}
			}
			if closeIdx > pi && closeIdx+1 < len(tr) && strings.IndexByte(tr[closeIdx+1:], '(') >= 0 {
				f[24] = 1.0
			}
		}
		if h == 0 || lineIndentSimple(lines[h-1]) < 0 {
			f[25] = 1.0
		} else {
			ptr := strings.TrimSpace(lines[h-1])
			if len(ptr) > 0 && !isAlnumASCII(ptr[0]) {
				f[26] = 1.0
			}
		}

		// [27..35] Stack geometry & preceding-line context.
		f[27] = min(float64(j), 6.0) / 6.0
		if j == 0 {
			f[28] = 1.0
		}
		if j == 1 {
			f[29] = 1.0
		}
		if j == k-1 {
			f[30] = 1.0
		}
		f[31] = min(float64(k-1-j), 4.0) / 4.0
		f[32] = math.Log(1.0+float64(hunkStart-h)) / 6.0
		if outerMaxSpan > 0 {
			f[33] = spanLog / outerMaxSpan
		} else {
			f[33] = 1.0
		}
		if spanLog > outerMaxSpan {
			outerMaxSpan = spanLog
		}
		if r.a > h {
			f[34] = 1.0
		}
		if h > 0 && lineIndentSimple(lines[h-1]) == ind {
			ptr := strings.TrimSpace(lines[h-1])
			if len(ptr) > 0 && !isCommentLine(ptr) {
				lastC := ptr[len(ptr)-1]
				if lastC != ';' && lastC != '{' && lastC != '}' && lastC != ',' && lastC != ':' {
					f[35] = 1.0
				}
			}
		}

		// [36..41] File-level structural fingerprint self-conditioning.
		copy(f[36:42], fp[:])

		var qf [numAtomicFeats]int32
		for fi := range numAtomicFeats {
			qf[fi] = int32(math.Round(f[fi] * float64(indentheuristic.FeatureScale)))
		}
		out[j] = ancestorCand{headRow: h, openRow: r.a, endRow: r.b, feat: f, qfeat: qf}
	}
	return out
}

type headingHunk struct {
	repo        string
	path        string
	fam         string
	hunkStart   int
	lines       []string
	goldDeepest *astHeadingDecl // nil if top-level (no enclosing heading decl)
	goldAll     []astHeadingDecl
	ancestors   []ancestorCand
	xdiffRow    int
	xdiffText   string
	gitXfnText  string
}

func matchesDecl(row int, text string, lines []string, d *astHeadingDecl) bool {
	if d == nil {
		return row < 0 && strings.TrimSpace(text) == ""
	}
	if row >= 0 {
		if row >= d.startRow && row <= d.headerEnd {
			return true
		}
	}
	if text != "" {
		// Match trimmed text against any line in the declaration's signature
		// [startRow..headerEnd] (handles git diff returning text rather than row).
		t := strings.TrimSpace(text)
		for r := d.startRow; r <= d.headerEnd && r < len(lines); r++ {
			lt := strings.TrimSpace(lines[r])
			if lt != "" && (t == lt || strings.HasPrefix(lt, t) || strings.HasPrefix(t, lt)) {
				return true
			}
		}
	}
	return false
}

func matchesAnyDecl(row int, text string, lines []string, decls []astHeadingDecl) bool {
	if len(decls) == 0 {
		return row < 0 && strings.TrimSpace(text) == ""
	}
	for i := range decls {
		if matchesDecl(row, text, lines, &decls[i]) {
			return true
		}
	}
	return false
}

// headingModel is a compact quantized int32 2-stage stack-context Residual MLP
// scoring each open stack ancestor plus a learned NONE bias for top-level /
// non-heading hunks.
//
// Stage 1 (when useStage1 is true) runs a 2-channel convex local declaration
// encoder (wE, bE) over the 27 purely local line features [0..26] with
// branchless integer hard-sigmoid activation in [0, FeatureScale], producing
// pDecl (any AST declaration) and pDeep (deepest AST declaration). An O(K)
// prefix/suffix max scan appends [self, outerMax, innerMax] x 2 into slots
// [42..47], replacing hardcoded outerHasParen/outerHasDeclParen/isFirstParenAnc.
//
// Stage 2 splits weights feature-major into wA ([wLin, w1[0..2]]),
// wB ([w1[3..6]]), and w7 (w1[7]), with unused features and hidden units
// zero-padded so scoreCand runs zero-spill loops over quantized int32 features
// with branchless ReLU and skips the w7 pass whenever L2 prunes w2[7] to zero.
type headingModel struct {
	nFeats    int
	hidden    int
	useStage1 bool
	noneScore int64
	wE        [numLocalLineFeats][numStage1Ch]int32
	bE        [numStage1Ch]int32
	wA        [numHeadingFeats][4]int32
	wB        [numHeadingFeats][4]int32
	w7        [numHeadingFeats]int32
	b1        [maxHeadingHidden]int32
	w2        [maxHeadingHidden]int32
}

//go:noinline
func (m *headingModel) encodeLocal(qf *[numAtomicFeats]int32) (e0, e1 int32) {
	const (
		fScale = indentheuristic.FeatureScale
		half   = fScale / 2
		div    = 4 * indentheuristic.WeightScale
	)
	_ = *qf
	z0, z1 := m.bE[0], m.bE[1]
	for f := range numLocalLineFeats {
		x := qf[f]
		w := &m.wE[f]
		z0 += w[0] * x
		z1 += w[1] * x
	}
	e0 = min(max(half+z0/div, 0), fScale)
	e1 = min(max(half+z1/div, 0), fScale)
	return e0, e1
}

//go:noinline
func (m *headingModel) scoreCand(qf *[numHeadingFeats]int32) int64 {
	const wScale = indentheuristic.WeightScale
	_ = *qf

	var sLin int32
	z0, z1, z2 := m.b1[0], m.b1[1], m.b1[2]
	for f := range numHeadingFeats {
		x := qf[f]
		w := &m.wA[f]
		sLin += w[0] * x
		z0 += w[1] * x
		z1 += w[2] * x
		z2 += w[3] * x
	}
	s := int64(sLin)*wScale +
		int64(m.w2[0])*int64(max(z0, 0)) +
		int64(m.w2[1])*int64(max(z1, 0)) +
		int64(m.w2[2])*int64(max(z2, 0))

	z3, z4, z5, z6 := m.b1[3], m.b1[4], m.b1[5], m.b1[6]
	for f := range numHeadingFeats {
		x := qf[f]
		w := &m.wB[f]
		z3 += w[0] * x
		z4 += w[1] * x
		z5 += w[2] * x
		z6 += w[3] * x
	}
	s += int64(m.w2[3])*int64(max(z3, 0)) +
		int64(m.w2[4])*int64(max(z4, 0)) +
		int64(m.w2[5])*int64(max(z5, 0)) +
		int64(m.w2[6])*int64(max(z6, 0))

	if m.w2[7] != 0 {
		z7 := m.b1[7]
		for f := range numHeadingFeats {
			z7 += m.w7[f] * qf[f]
		}
		s += int64(m.w2[7]) * int64(max(z7, 0))
	}
	return s
}

func (m *headingModel) chooseBest(ancs []ancestorCand, allowNone bool) int {
	k := len(ancs)
	if k == 0 {
		return -1
	}

	var (
		embBuf  [32][numStage1Ch]int32
		outBuf  [32][numStage1Ch]int32
		emb     [][numStage1Ch]int32
		outerMx [][numStage1Ch]int32
	)
	if m.useStage1 {
		if k <= len(embBuf) {
			emb = embBuf[:k]
			outerMx = outBuf[:k]
		} else {
			emb = make([][numStage1Ch]int32, k)
			outerMx = make([][numStage1Ch]int32, k)
		}
		var om0, om1 int32
		for j := range k {
			e0, e1 := m.encodeLocal(&ancs[j].qfeat)
			emb[j][0], emb[j][1] = e0, e1
			outerMx[j][0], outerMx[j][1] = om0, om1
			om0 = max(om0, e0)
			om1 = max(om1, e1)
		}
	}

	bestIdx := -1
	bestScore := m.noneScore
	var im0, im1 int32
	var zq [numHeadingFeats]int32
	for j := k - 1; j >= 0; j-- {
		copy(zq[:numAtomicFeats], ancs[j].qfeat[:])
		if m.useStage1 {
			e0, e1 := emb[j][0], emb[j][1]
			zq[numAtomicFeats+0] = e0
			zq[numAtomicFeats+1] = e1
			zq[numAtomicFeats+2] = outerMx[j][0]
			zq[numAtomicFeats+3] = outerMx[j][1]
			zq[numAtomicFeats+4] = im0
			zq[numAtomicFeats+5] = im1
			im0 = max(im0, e0)
			im1 = max(im1, e1)
		}
		sc := m.scoreCand(&zq)
		if !allowNone && bestIdx < 0 {
			bestScore = sc
			bestIdx = j
		} else if sc > bestScore || (sc == bestScore && bestIdx >= 0 && j < bestIdx) {
			bestScore = sc
			bestIdx = j
		}
	}
	if bestIdx < 0 {
		return -1
	}
	return ancs[bestIdx].headRow
}

func (m *headingModel) choose(ancs []ancestorCand) int {
	return m.chooseBest(ancs, true)
}

func (m *headingModel) chooseAlwaysBest(ancs []ancestorCand) int {
	return m.chooseBest(ancs, false)
}

func headingSigmoid(z float64) float64 {
	if z >= 0 {
		return 1.0 / (1.0 + math.Exp(-z))
	}
	ez := math.Exp(z)
	return ez / (1.0 + ez)
}

func headingHardSig(z float64) float64 {
	v := 0.5 + 0.25*z
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func trainHeadingModel(train []headingHunk, nFeats, hidden int, useStage1 bool, l2 float64, epochs int, cosine bool) headingModel {
	if nFeats <= 0 || nFeats > numAtomicFeats {
		nFeats = numAtomicFeats
	}
	if hidden <= 0 || hidden > maxHeadingHidden {
		hidden = maxHeadingHidden
	}
	const (
		lrBase = 0.02
		beta1  = 0.9
		beta2  = 0.999
		eps    = 1e-8
	)
	d := nFeats
	h := hidden
	var (
		wE    [numStage1Ch * numLocalLineFeats]float64
		bE    [numStage1Ch]float64
		noneS float64
		wLin  [numHeadingFeats]float64
		w1    [maxHeadingHidden * numHeadingFeats]float64
		b1    [maxHeadingHidden]float64
		w2    [maxHeadingHidden]float64
	)

	// Stage 1: train convex 2-channel local declaration encoder (pDecl, pDeep)
	// over the 27 purely local line features using AST enclosing declarations.
	if useStage1 {
		const (
			s1Epochs = 250
			s1LR     = 0.05
			nEParam  = numStage1Ch*numLocalLineFeats + numStage1Ch
		)
		type auxLabel struct{ anyD, deepD bool }
		auxLabs := make([][]auxLabel, len(train))
		nNodes := 0
		for i := range train {
			hk := &train[i]
			k := min(len(hk.ancestors), 31)
			if k == 0 {
				continue
			}
			labs := make([]auxLabel, k)
			for j := range k {
				hr := hk.ancestors[j].headRow
				labs[j].anyD = len(hk.goldAll) > 0 && matchesAnyDecl(hr, "", hk.lines, hk.goldAll)
				labs[j].deepD = hk.goldDeepest != nil && matchesDecl(hr, "", hk.lines, hk.goldDeepest)
			}
			auxLabs[i] = labs
			nNodes += k
		}
		invNodes := 1.0 / max(1.0, float64(nNodes))
		var amE, avE, gE [nEParam]float64
		for ep := 1; ep <= s1Epochs; ep++ {
			gE = [nEParam]float64{}
			for i := range train {
				labs := auxLabs[i]
				if len(labs) == 0 {
					continue
				}
				ancs := train[i].ancestors
				for j, lb := range labs {
					fv := &ancs[j].feat
					for ch := range numStage1Ch {
						z := bE[ch]
						off := ch * numLocalLineFeats
						for f := range numLocalLineFeats {
							z += wE[off+f] * fv[f]
						}
						p := headingSigmoid(z)
						y := 0.0
						if (ch == 0 && lb.anyD) || (ch == 1 && lb.deepD) {
							y = 1.0
						}
						g := (p - y) * invNodes
						gE[numStage1Ch*numLocalLineFeats+ch] += g
						for f := range numLocalLineFeats {
							gE[off+f] += g * fv[f]
						}
					}
				}
			}
			for i := range wE {
				gE[i] += l2 * wE[i]
			}
			lr := s1LR * (0.1 + 0.9*0.5*(1.0+math.Cos(math.Pi*float64(ep-1)/float64(s1Epochs))))
			bc1 := 1.0 - math.Pow(beta1, float64(ep))
			bc2 := 1.0 - math.Pow(beta2, float64(ep))
			for i := range wE {
				g := gE[i]
				amE[i] = beta1*amE[i] + (1-beta1)*g
				avE[i] = beta2*avE[i] + (1-beta2)*g*g
				wE[i] -= lr * (amE[i] / bc1) / (math.Sqrt(avE[i]/bc2) + eps)
			}
			for ch := range numStage1Ch {
				idx := numStage1Ch*numLocalLineFeats + ch
				g := gE[idx]
				amE[idx] = beta1*amE[idx] + (1-beta1)*g
				avE[idx] = beta2*avE[idx] + (1-beta2)*g*g
				bE[ch] -= lr * (amE[idx] / bc1) / (math.Sqrt(avE[idx]/bc2) + eps)
			}
		}
	}

	// Build active feature index list for Stage 2 ([0..d-1], plus [42..47] when
	// Stage 1 is enabled) and precompute per-hunk Stage 2 input vectors.
	var activeIdx [numHeadingFeats]int
	nAct := 0
	for f := range d {
		activeIdx[nAct] = f
		nAct++
	}
	if useStage1 {
		for f := numAtomicFeats; f < numHeadingFeats; f++ {
			activeIdx[nAct] = f
			nAct++
		}
	}

	targets := make([]int, len(train))
	trainZ := make([][][numHeadingFeats]float64, len(train))
	nActive := 0
	for i := range train {
		hk := &train[i]
		k := min(len(hk.ancestors), 31)
		if k == 0 {
			targets[i] = -2
			continue
		}
		tgt := -1
		if hk.goldDeepest == nil {
			tgt = k
		} else {
			for j := range k {
				if matchesDecl(hk.ancestors[j].headRow, "", hk.lines, hk.goldDeepest) {
					tgt = j
					break
				}
			}
		}
		if tgt < 0 {
			targets[i] = -2
			continue
		}
		targets[i] = tgt
		nActive++

		zs := make([][numHeadingFeats]float64, k)
		var emb [32][numStage1Ch]float64
		if useStage1 {
			for j := range k {
				fv := &hk.ancestors[j].feat
				for ch := range numStage1Ch {
					z := bE[ch]
					off := ch * numLocalLineFeats
					for f := range numLocalLineFeats {
						z += wE[off+f] * fv[f]
					}
					emb[j][ch] = headingHardSig(z)
				}
			}
		}
		for j := range k {
			copy(zs[j][:d], hk.ancestors[j].feat[:d])
			if useStage1 {
				for ch := range numStage1Ch {
					zs[j][numAtomicFeats+ch] = emb[j][ch]
					om := 0.0
					for p := range j {
						if emb[p][ch] > om {
							om = emb[p][ch]
						}
					}
					im := 0.0
					for p := j + 1; p < k; p++ {
						if emb[p][ch] > im {
							im = emb[p][ch]
						}
					}
					zs[j][numAtomicFeats+numStage1Ch+ch] = om
					zs[j][numAtomicFeats+2*numStage1Ch+ch] = im
				}
			}
		}
		trainZ[i] = zs
	}
	invN := 1.0 / max(1.0, float64(nActive))

	st := defaultSeed
	nextF := func() float64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return float64(st%10000)/5000.0 - 1.0
	}
	sc := math.Sqrt(2.0 / float64(nAct))
	for u := range h {
		for ai := range nAct {
			f := activeIdx[ai]
			w1[u*numHeadingFeats+f] = 0.25 * sc * nextF()
		}
	}
	for i := range h {
		w2[i] = 0.05 * nextF()
	}

	const (
		offW1  = 1 + numHeadingFeats
		offB1  = offW1 + maxHeadingHidden*numHeadingFeats
		offW2  = offB1 + maxHeadingHidden
		nParam = offW2 + maxHeadingHidden
	)
	var adamM, adamV, grad [nParam]float64

	var scores [32]float64
	var hActs [32 * maxHeadingHidden]float64

	for ep := 1; ep <= epochs; ep++ {
		grad = [nParam]float64{}
		for i := range train {
			tgt := targets[i]
			if tgt == -2 {
				continue
			}
			zs := trainZ[i]
			k := len(zs)
			maxS := noneS
			scores[k] = noneS
			for j := range k {
				fv := &zs[j]
				s := 0.0
				for ai := range nAct {
					f := activeIdx[ai]
					s += wLin[f] * fv[f]
				}
				hBase := j * h
				for u := range h {
					z := b1[u]
					off := u * numHeadingFeats
					for ai := range nAct {
						f := activeIdx[ai]
						z += w1[off+f] * fv[f]
					}
					if z > 0 {
						hActs[hBase+u] = z
						s += w2[u] * z
					} else {
						hActs[hBase+u] = 0
					}
				}
				scores[j] = s
				if s > maxS {
					maxS = s
				}
			}
			sumExp := 0.0
			for j := range k + 1 {
				sumExp += math.Exp(scores[j] - maxS)
			}
			invSum := 1.0 / sumExp
			for j := range k + 1 {
				p := math.Exp(scores[j]-maxS) * invSum
				y := 0.0
				if j == tgt {
					y = 1.0
				}
				ds := (p - y) * invN
				if j == k {
					grad[0] += ds
					continue
				}
				fv := &zs[j]
				hBase := j * h
				for ai := range nAct {
					f := activeIdx[ai]
					grad[1+f] += ds * fv[f]
				}
				for u := range h {
					if act := hActs[hBase+u]; act > 0 {
						grad[offW2+u] += ds * act
						dz := ds * w2[u]
						grad[offB1+u] += dz
						off := u * numHeadingFeats
						for ai := range nAct {
							f := activeIdx[ai]
							grad[offW1+off+f] += dz * fv[f]
						}
					}
				}
			}
		}
		for ai := range nAct {
			f := activeIdx[ai]
			grad[1+f] += l2 * wLin[f]
		}
		for u := range h {
			off := u * numHeadingFeats
			for ai := range nAct {
				f := activeIdx[ai]
				grad[offW1+off+f] += l2 * w1[off+f]
			}
		}
		for i := range h {
			grad[offW2+i] += l2 * w2[i]
		}
		lr := lrBase
		if cosine {
			lr = lrBase * (0.1 + 0.9*0.5*(1.0+math.Cos(math.Pi*float64(ep-1)/float64(epochs))))
		}
		bc1 := 1.0 - math.Pow(beta1, float64(ep))
		bc2 := 1.0 - math.Pow(beta2, float64(ep))
		step := func(idx int, ptr *float64) {
			g := grad[idx]
			adamM[idx] = beta1*adamM[idx] + (1-beta1)*g
			adamV[idx] = beta2*adamV[idx] + (1-beta2)*g*g
			*ptr -= lr * (adamM[idx] / bc1) / (math.Sqrt(adamV[idx]/bc2) + eps)
		}
		step(0, &noneS)
		for ai := range nAct {
			f := activeIdx[ai]
			step(1+f, &wLin[f])
		}
		for u := range h {
			off := u * numHeadingFeats
			for ai := range nAct {
				f := activeIdx[ai]
				step(offW1+off+f, &w1[off+f])
			}
		}
		for i := range h {
			step(offB1+i, &b1[i])
		}
		for i := range h {
			step(offW2+i, &w2[i])
		}
	}

	const (
		wScale = 1000.0
		fScale = 200.0
	)
	q := headingModel{nFeats: d, hidden: h, useStage1: useStage1}
	q.noneScore = int64(math.Round(noneS * wScale * wScale * fScale))
	if useStage1 {
		for ch := range numStage1Ch {
			q.bE[ch] = int32(math.Round(bE[ch] * wScale * fScale))
			off := ch * numLocalLineFeats
			for f := range numLocalLineFeats {
				q.wE[f][ch] = int32(math.Round(wE[off+f] * wScale))
			}
		}
	}
	for ai := range nAct {
		f := activeIdx[ai]
		q.wA[f][0] = int32(math.Round(wLin[f] * wScale))
		for u := range h {
			qw := int32(math.Round(w1[u*numHeadingFeats+f] * wScale))
			switch {
			case u < 3:
				q.wA[f][u+1] = qw
			case u < 7:
				q.wB[f][u-3] = qw
			default:
				q.w7[f] = qw
			}
		}
	}
	for i := range h {
		q.b1[i] = int32(math.Round(b1[i] * wScale * fScale))
		q.w2[i] = int32(math.Round(w2[i] * wScale))
	}
	return q
}

type headingMethodReport struct {
	Name        string  `json:"name"`
	OverallPct  float64 `json:"overall_pct"`
	DeepestPct  float64 `json:"deepest_decl_pct"`
	AnyAncPct   float64 `json:"any_ancestor_pct"`
	TopCleanPct float64 `json:"top_lvl_clean_pct"`
}

type headingSliceReport struct {
	Key                string  `json:"key"`
	Hunks              int     `json:"hunks"`
	DeclHunks          int     `json:"decl_hunks"`
	TopHunks           int     `json:"top_hunks"`
	XdiffOverall       float64 `json:"xdiff_overall"`
	XfnOverall         float64 `json:"xfn_overall"`
	PrecompFamOverall  float64 `json:"precomp_fam_overall"`
	MLP23NoneOverall   float64 `json:"mlp23_none_overall"`
	MLP23AlwaysOverall float64 `json:"mlp23_always_overall"`
	MLPNoneOverall     float64 `json:"mlp_none_overall"`
	MLPAlwaysOverall   float64 `json:"mlp_always_overall"`
	XdiffDeepest       float64 `json:"xdiff_deepest"`
	XfnDeepest         float64 `json:"xfn_deepest"`
	PrecompFamDeepest  float64 `json:"precomp_fam_deepest"`
	MLP23NoneDeepest   float64 `json:"mlp23_none_deepest"`
	MLP23AlwaysDeepest float64 `json:"mlp23_always_deepest"`
	MLPNoneDeepest     float64 `json:"mlp_none_deepest"`
	MLPAlwaysDeepest   float64 `json:"mlp_always_deepest"`
}

type headingFileTiming struct {
	Repo   string  `json:"repo"`
	Path   string  `json:"path"`
	Fam    string  `json:"fam"`
	Lines  int     `json:"lines"`
	Hunks  int     `json:"hunks"`
	NestUS float64 `json:"nest_us"`
}

type headingExampleReport struct {
	Kind      string `json:"kind"`
	Repo      string `json:"repo"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Fam       string `json:"fam"`
	Gold      string `json:"gold"`
	Xdiff     string `json:"xdiff"`
	Xfuncname string `json:"xfuncname"`
	MLPNone   string `json:"mlp_none"`
	MLPAlways string `json:"mlp_always"`
}

type headingReport struct {
	FilesParsed      int                    `json:"files_parsed"`
	TotalHunks       int                    `json:"total_hunks"`
	ExploreHunks     int                    `json:"explore_hunks"`
	TrainHunks       int                    `json:"train_hunks"`
	HoldoutHunks     int                    `json:"holdout_hunks"`
	HoldoutDeclHunks int                    `json:"holdout_decl_hunks"`
	HoldoutTopHunks  int                    `json:"holdout_top_hunks"`
	XdiffMatchGit    int                    `json:"xdiff_match_git"`
	XdiffChecked     int                    `json:"xdiff_checked"`
	NestTotalUS      float64                `json:"nest_total_us"`
	NestUSPerFile    float64                `json:"nest_us_per_file"`
	Model23Params    int                    `json:"model23_params"`
	Model23Bytes     int                    `json:"model23_bytes"`
	ModelParams      int                    `json:"model_params"`
	ModelBytes       int                    `json:"model_bytes"`
	HoldoutMethods   []headingMethodReport  `json:"holdout_methods"`
	LOLFOFamilies    []headingSliceReport   `json:"lolfo_families"`
	HoldoutRepos     []headingSliceReport   `json:"holdout_repos"`
	FileTimings      []headingFileTiming    `json:"file_timings"`
	Examples         []headingExampleReport `json:"examples"`
}

// capHunksPerRepo deterministically subsamples hunks within each repository so
// high-volume repos cannot drown out smaller languages during training.
func capHunksPerRepo(hunks []headingHunk, maxPerRepo int) []headingHunk {
	if maxPerRepo <= 0 {
		return hunks
	}
	byRepo := map[string][]headingHunk{}
	var order []string
	for _, hk := range hunks {
		if _, ok := byRepo[hk.repo]; !ok {
			order = append(order, hk.repo)
		}
		byRepo[hk.repo] = append(byRepo[hk.repo], hk)
	}
	out := make([]headingHunk, 0, len(hunks))
	for _, r := range order {
		s := byRepo[r]
		if len(s) <= maxPerRepo {
			out = append(out, s...)
		} else {
			for k := range maxPerRepo {
				out = append(out, s[k*len(s)/maxPerRepo])
			}
		}
	}
	return out
}

// runHeadingBenchmark prototypes diff heading generation using the unified
// O(W) nesting stack + tiny AST-trained Heading Classifier and compares it
// head-to-head against Git default xdiff, Git built-in xfuncname regexes, and
// precomputed per-family models.
func runHeadingBenchmark(w io.Writer, recs []sliderRecord, cacheDir string, maxPerRepo, trainMaxPerRepo, maxHunksPerRepo int, useExtraRepos bool, reportJSONPath string) {
	if trainMaxPerRepo < maxPerRepo {
		trainMaxPerRepo = maxPerRepo
	}
	evalPairs := loadCachedMultiRepoPairs(recs, cacheDir, maxPerRepo)
	closerPairs := loadCachedMultiRepoPairs(recs, cacheDir, min(trainMaxPerRepo, 100))
	trainPairs := loadCachedMultiRepoPairs(recs, cacheDir, trainMaxPerRepo)
	if useExtraRepos {
		trainPairs = append(trainPairs, loadExtraRepoPairs(cacheDir, 200)...)
	}

	// Train Case-C closer strictly on Explore repos (zero holdout leakage!).
	var expFiles []sourceFile
	for _, p := range closerPairs {
		if !holdoutRepos[p.Repo] && !isStrictGenerated(p.Path, p.Old) {
			expFiles = append(expFiles, sourceFile{Repo: p.Repo, Path: p.Path, Data: p.Old})
		}
	}
	expCloser := trainCloserModel(harvestCloserDataset(expFiles))

	// Harvest extended Explore AST training hunks (zero holdout files!).
	extractPairsToHunks := func(pairs []filePair, skipHoldout, skipGen bool) []headingHunk {
		var out []headingHunk
		for _, p := range pairs {
			if skipHoldout && holdoutRepos[p.Repo] {
				continue
			}
			if skipGen && isStrictGenerated(p.Path, p.Old) {
				continue
			}
			lines := splitLines(p.Old)
			if len(lines) < 6 {
				continue
			}
			decls, ok := parseASTHeadingDecls(p.Path, p.Old, lines)
			if !ok {
				continue
			}
			hunks := textdiff.Hunks(string(p.Old), string(p.New))
			if len(hunks) == 0 {
				continue
			}
			nest := indentheuristic.MatchNestingStrings(lines, &expCloser, true)
			fp := computeFileFingerprint(lines, nest.Spans, nest.IsExplicitClose)
			fam := fileLangFamily(p.Path)
			for _, h := range hunks {
				L := h.LineNoX
				if L <= 0 || L >= len(lines) {
					continue
				}
				var enc []astHeadingDecl
				for _, d := range decls {
					if d.startRow < L && d.endRow >= L {
						enc = append(enc, d)
					}
				}
				var deepest *astHeadingDecl
				if len(enc) > 0 {
					best := enc[0]
					for _, d := range enc[1:] {
						if d.startRow > best.startRow || (d.startRow == best.startRow && d.endRow < best.endRow) {
							best = d
						}
					}
					deepest = &best
				}
				ancs := extractEnclosingAncestors(lines, nest.Spans, fp, L)
				out = append(out, headingHunk{
					repo:        p.Repo,
					path:        p.Path,
					fam:         fam,
					hunkStart:   L,
					lines:       lines,
					goldDeepest: deepest,
					goldAll:     enc,
					ancestors:   ancs,
				})
			}
		}
		return out
	}

	expTrainHunks := capHunksPerRepo(extractPairsToHunks(trainPairs, true, true), maxHunksPerRepo)

	// Initialize a temporary git repo for running real `git diff` with built-in
	// `.gitattributes` xfuncname drivers on evalPairs.
	tmpRepo, err := os.MkdirTemp("", "znkr-heading-eval-*")
	if err != nil {
		fmt.Fprintf(w, "create temp git repo: %v\n", err)
		return
	}
	defer os.RemoveAll(tmpRepo)
	_ = exec.Command("git", "init", "-q", tmpRepo).Run()

	var allHunks []headingHunk
	var expEvalHunks, holdHunks []headingHunk
	var fileTimings []headingFileTiming
	xdiffMatchGit, xdiffChecked := 0, 0
	var nestWall time.Duration
	nFilesParsed := 0

	for _, p := range evalPairs {
		lines := splitLines(p.Old)
		if len(lines) < 6 {
			continue
		}
		decls, ok := parseASTHeadingDecls(p.Path, p.Old, lines)
		if !ok {
			continue
		}
		hunks := textdiff.Hunks(string(p.Old), string(p.New))
		if len(hunks) == 0 {
			continue
		}
		nFilesParsed++

		t0 := time.Now()
		nest := indentheuristic.MatchNestingStrings(lines, &expCloser, true)
		fp := computeFileFingerprint(lines, nest.Spans, nest.IsExplicitClose)
		dt := time.Since(t0)
		nestWall += dt

		fam := fileLangFamily(p.Path)
		fileTimings = append(fileTimings, headingFileTiming{
			Repo:   p.Repo,
			Path:   p.Path,
			Fam:    fam,
			Lines:  len(lines),
			Hunks:  len(hunks),
			NestUS: float64(dt.Nanoseconds()) / 1000.0,
		})

		gitXfn := gitDiffHeadings(tmpRepo, p.Path, p.Old, p.New, true)
		// Cross-check our xdiffDefaultHeading against real git diff (no driver)
		// on the first ~40 files to confirm 100% fidelity.
		var gitDef map[int]string
		if xdiffChecked < 80 {
			gitDef = gitDiffHeadings(tmpRepo, p.Path, p.Old, p.New, false)
		}

		for _, h := range hunks {
			L := h.LineNoX
			if L <= 0 || L >= len(lines) {
				continue
			}
			var enc []astHeadingDecl
			for _, d := range decls {
				if d.startRow < L && d.endRow >= L {
					enc = append(enc, d)
				}
			}
			var deepest *astHeadingDecl
			if len(enc) > 0 {
				best := enc[0]
				for _, d := range enc[1:] {
					if d.startRow > best.startRow || (d.startRow == best.startRow && d.endRow < best.endRow) {
						best = d
					}
				}
				deepest = &best
			}

			xdRow, xdText := xdiffDefaultHeading(lines, L)
			if gitDef != nil {
				if gt, ok := gitDef[L]; ok {
					xdiffChecked++
					if strings.HasPrefix(xdText, gt) || strings.HasPrefix(gt, xdText) {
						xdiffMatchGit++
					}
				}
			}

			xfnText, hasXfn := gitXfn[L]
			if !hasXfn {
				for d := 1; d <= 2; d++ {
					if t, ok := gitXfn[L-d]; ok {
						xfnText, hasXfn = t, true
						break
					}
					if t, ok := gitXfn[L+d]; ok {
						xfnText, hasXfn = t, true
						break
					}
				}
				if !hasXfn {
					xfnText = xdText
				}
			}

			ancs := extractEnclosingAncestors(lines, nest.Spans, fp, L)
			hk := headingHunk{
				repo:        p.Repo,
				path:        p.Path,
				fam:         fam,
				hunkStart:   L,
				lines:       lines,
				goldDeepest: deepest,
				goldAll:     enc,
				ancestors:   ancs,
				xdiffRow:    xdRow,
				xdiffText:   xdText,
				gitXfnText:  xfnText,
			}
			allHunks = append(allHunks, hk)
			if holdoutRepos[p.Repo] {
				holdHunks = append(holdHunks, hk)
			} else {
				expEvalHunks = append(expEvalHunks, hk)
			}
		}
	}

	fmt.Fprintf(w, "=== Diff Heading Prototype Benchmark vs Git xdiff, xfuncname & Precomputed Per-Family ===\n")
	fmt.Fprintf(w, "  Eval set: %d real modified AST files -> %d hunks (Explore=%d, 9 UNSEEN Holdout=%d)\n",
		nFilesParsed, len(allHunks), len(expEvalHunks), len(holdHunks))
	fmt.Fprintf(w, "  Explore training pool (maxPerRepo=%d, ZERO Holdout): %d AST-labeled hunks\n",
		trainMaxPerRepo, len(expTrainHunks))
	fmt.Fprintf(w, "  Verified xdiff default fidelity vs live `git diff`: %d/%d (%.1f%%)\n",
		xdiffMatchGit, xdiffChecked, 100*float64(xdiffMatchGit)/float64(max(1, xdiffChecked)))
	fmt.Fprintf(w, "  Unified stack + file-FP full-file speed: %v across %d files (%.1f us/file)\n\n",
		nestWall.Round(time.Millisecond), nFilesParsed, float64(nestWall.Microseconds())/float64(max(1, nFilesParsed)))

	// Train quantized int32 models strictly on Explore!
	hmBase := trainHeadingModel(expTrainHunks, numBaseHeadingFeats, 4, false, 2e-3, 250, false)
	hmLocal := trainHeadingModel(expTrainHunks, numUnivNoFPFeats, maxHeadingHidden, true, 2e-3, 300, true)
	hmFull := trainHeadingModel(expTrainHunks, numAtomicFeats, maxHeadingHidden, true, 2e-3, 300, true)

	// Train explicit Precomputed Per-Family 27f models (4 separate 1-stage models).
	precompFam := map[string]headingModel{}
	for _, fam := range []string{"c-brace", "indent", "keyword-end", "other"} {
		var sub []headingHunk
		for _, hk := range expTrainHunks {
			if hk.fam == fam {
				sub = append(sub, hk)
			}
		}
		if len(sub) >= 20 {
			precompFam[fam] = trainHeadingModel(sub, numBaseHeadingFeats, 4, false, 2e-3, 250, false)
		} else {
			precompFam[fam] = hmBase
		}
	}

	paramsFor := func(d, h int, useS1 bool) int {
		s1 := 0
		dEff := d
		if useS1 {
			s1 = numStage1Ch*numLocalLineFeats + numStage1Ch
			dEff += numStage1CtxFeats
		}
		return s1 + 1 + dEff + h*dEff + h + h
	}
	nParamsBase := paramsFor(numBaseHeadingFeats, 4, false)
	nParamsLocal := paramsFor(numUnivNoFPFeats, maxHeadingHidden, true)
	nBytesLocal := nParamsLocal * 4
	nParamsFull := paramsFor(numAtomicFeats, maxHeadingHidden, true)
	nBytesFull := nParamsFull * 4

	type methodEval struct {
		name string
		pred func(hk *headingHunk) (row int, text string)
	}
	methods := []methodEval{
		{
			name: "Git xdiff (default funcname)",
			pred: func(hk *headingHunk) (int, string) { return hk.xdiffRow, hk.xdiffText },
		},
		{
			name: "Git xfuncname (built-in regexes)",
			pred: func(hk *headingHunk) (int, string) { return -1, hk.gitXfnText },
		},
		{
			name: "Unified Stack — Outermost only",
			pred: func(hk *headingHunk) (int, string) {
				if len(hk.ancestors) == 0 {
					return -1, ""
				}
				r := hk.ancestors[0].headRow
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: "Unified Stack — Innermost only",
			pred: func(hk *headingHunk) (int, string) {
				if len(hk.ancestors) == 0 {
					return -1, ""
				}
				r := hk.ancestors[len(hk.ancestors)-1].headRow
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: fmt.Sprintf("Precomputed Per-Family 27f (4x%dB)", nParamsBase*4),
			pred: func(hk *headingHunk) (int, string) {
				pm := precompFam[hk.fam]
				r := pm.choose(hk.ancestors)
				if r < 0 {
					return -1, ""
				}
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: fmt.Sprintf("Universal 42f (2-Stage) MLP-8 (%dB)", nBytesLocal),
			pred: func(hk *headingHunk) (int, string) {
				r := hmLocal.choose(hk.ancestors)
				if r < 0 {
					return -1, ""
				}
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: "Universal 42f (2-Stage, always-best)",
			pred: func(hk *headingHunk) (int, string) {
				r := hmLocal.chooseAlwaysBest(hk.ancestors)
				if r < 0 {
					return -1, ""
				}
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: fmt.Sprintf("Universal 48f (2-Stg+FP) MLP-8 (%dB)", nBytesFull),
			pred: func(hk *headingHunk) (int, string) {
				r := hmFull.choose(hk.ancestors)
				if r < 0 {
					return -1, ""
				}
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
		{
			name: "Universal 48f (2-Stg+FP, always-best)",
			pred: func(hk *headingHunk) (int, string) {
				r := hmFull.chooseAlwaysBest(hk.ancestors)
				if r < 0 {
					return -1, ""
				}
				return r, strings.TrimSpace(hk.lines[r])
			},
		},
	}

	var holdoutDecl, holdoutTop int
	for i := range holdHunks {
		if holdHunks[i].goldDeepest == nil {
			holdoutTop++
		} else {
			holdoutDecl++
		}
	}

	var holdMethodReports []headingMethodReport
	printTable := func(title string, set []headingHunk, ms []methodEval) {
		fmt.Fprintf(w, "=== %s (n=%d hunks) ===\n", title, len(set))
		fmt.Fprintf(w, "%-38s | %10s | %12s | %12s | %12s\n",
			"method", "Overall%", "DeepestDecl%", "AnyAncestor%", "TopLvlClean%")
		fmt.Fprintf(w, "%s\n", strings.Repeat("-", 96))
		for _, m := range ms {
			var ovHit, declTot, declDeepHit, declAnyHit, topTot, topClean int
			for i := range set {
				hk := &set[i]
				row, txt := m.pred(hk)
				if hk.goldDeepest == nil {
					topTot++
					if row < 0 && strings.TrimSpace(txt) == "" {
						topClean++
						ovHit++
					}
				} else {
					declTot++
					if matchesDecl(row, txt, hk.lines, hk.goldDeepest) {
						declDeepHit++
						ovHit++
					}
					if matchesAnyDecl(row, txt, hk.lines, hk.goldAll) {
						declAnyHit++
					}
				}
			}
			ovPct := 100 * float64(ovHit) / float64(max(1, len(set)))
			dpPct := 100 * float64(declDeepHit) / float64(max(1, declTot))
			anPct := 100 * float64(declAnyHit) / float64(max(1, declTot))
			tcPct := 100 * float64(topClean) / float64(max(1, topTot))
			fmt.Fprintf(w, "%-38s | %9.1f%% | %11.1f%% | %11.1f%% | %11.1f%%\n",
				m.name, ovPct, dpPct, anPct, tcPct)
			holdMethodReports = append(holdMethodReports, headingMethodReport{
				Name:        m.name,
				OverallPct:  ovPct,
				DeepestPct:  dpPct,
				AnyAncPct:   anPct,
				TopCleanPct: tcPct,
			})
		}
		fmt.Fprintln(w)
	}

	printTable("9 UNSEEN Blind Holdout Repos (Zero Holdout Training)", holdHunks, methods)

	evalSlice := func(key string, set []headingHunk, m23, m29 *headingModel, pfMap map[string]headingModel) headingSliceReport {
		var declTot, topTot int
		var xdOv, xfnOv, pfOv, m23NOv, m23AOv, noneOv, alwOv int
		var xdDp, xfnDp, pfDp, m23NDp, m23ADp, noneDp, alwDp int
		for i := range set {
			hk := &set[i]
			r23N := m23.choose(hk.ancestors)
			t23N := ""
			if r23N >= 0 {
				t23N = strings.TrimSpace(hk.lines[r23N])
			}
			r23A := m23.chooseAlwaysBest(hk.ancestors)
			t23A := ""
			if r23A >= 0 {
				t23A = strings.TrimSpace(hk.lines[r23A])
			}
			rNone := m29.choose(hk.ancestors)
			tNone := ""
			if rNone >= 0 {
				tNone = strings.TrimSpace(hk.lines[rNone])
			}
			rAlw := m29.chooseAlwaysBest(hk.ancestors)
			tAlw := ""
			if rAlw >= 0 {
				tAlw = strings.TrimSpace(hk.lines[rAlw])
			}
			pfOK := false
			if pfMap != nil {
				pm := pfMap[hk.fam]
				rPF := pm.choose(hk.ancestors)
				tPF := ""
				if rPF >= 0 {
					tPF = strings.TrimSpace(hk.lines[rPF])
				}
				pfOK = matchesDecl(rPF, tPF, hk.lines, hk.goldDeepest)
			}
			xdOK := matchesDecl(hk.xdiffRow, hk.xdiffText, hk.lines, hk.goldDeepest)
			xfnOK := matchesDecl(-1, hk.gitXfnText, hk.lines, hk.goldDeepest)
			m23NOK := matchesDecl(r23N, t23N, hk.lines, hk.goldDeepest)
			m23AOK := matchesDecl(r23A, t23A, hk.lines, hk.goldDeepest)
			noneOK := matchesDecl(rNone, tNone, hk.lines, hk.goldDeepest)
			alwOK := matchesDecl(rAlw, tAlw, hk.lines, hk.goldDeepest)
			if xdOK {
				xdOv++
			}
			if xfnOK {
				xfnOv++
			}
			if pfOK {
				pfOv++
			}
			if m23NOK {
				m23NOv++
			}
			if m23AOK {
				m23AOv++
			}
			if noneOK {
				noneOv++
			}
			if alwOK {
				alwOv++
			}
			if hk.goldDeepest == nil {
				topTot++
			} else {
				declTot++
				if xdOK {
					xdDp++
				}
				if xfnOK {
					xfnDp++
				}
				if pfOK {
					pfDp++
				}
				if m23NOK {
					m23NDp++
				}
				if m23AOK {
					m23ADp++
				}
				if noneOK {
					noneDp++
				}
				if alwOK {
					alwDp++
				}
			}
		}
		n := float64(max(1, len(set)))
		nd := float64(max(1, declTot))
		return headingSliceReport{
			Key:                key,
			Hunks:              len(set),
			DeclHunks:          declTot,
			TopHunks:           topTot,
			XdiffOverall:       100 * float64(xdOv) / n,
			XfnOverall:         100 * float64(xfnOv) / n,
			PrecompFamOverall:  100 * float64(pfOv) / n,
			MLP23NoneOverall:   100 * float64(m23NOv) / n,
			MLP23AlwaysOverall: 100 * float64(m23AOv) / n,
			MLPNoneOverall:     100 * float64(noneOv) / n,
			MLPAlwaysOverall:   100 * float64(alwOv) / n,
			XdiffDeepest:       100 * float64(xdDp) / nd,
			XfnDeepest:         100 * float64(xfnDp) / nd,
			PrecompFamDeepest:  100 * float64(pfDp) / nd,
			MLP23NoneDeepest:   100 * float64(m23NDp) / nd,
			MLP23AlwaysDeepest: 100 * float64(m23ADp) / nd,
			MLPNoneDeepest:     100 * float64(noneDp) / nd,
			MLPAlwaysDeepest:   100 * float64(alwDp) / nd,
		}
	}

	// Per-language-family strict-OOS LOLFO-4 breakdown!
	// Train on the full extended trainPairs pool excluding target family, evaluate
	// on allHunks for target family (zero files from target family in MLP!).
	allTrainHunks := append(append([]headingHunk(nil), expTrainHunks...), holdHunks...)
	var lolfoReports []headingSliceReport
	fmt.Fprintf(w, "=== Strict-OOS Leave-One-Language-Family-Out (ZERO files from target family in Heading MLP) ===\n")
	fmt.Fprintf(w, "%-14s %5s | %10s | %10s | %13s | %13s\n",
		"lang family", "hunks", "xdiff Def%", "git xfunc%", "Univ 42f%", "Univ 48f%")
	fmt.Fprintf(w, "%s\n", strings.Repeat("-", 82))
	for _, fam := range []string{"c-brace", "indent", "keyword-end", "other"} {
		var tr, te []headingHunk
		for _, hk := range allTrainHunks {
			if hk.fam != fam {
				tr = append(tr, hk)
			}
		}
		for _, hk := range allHunks {
			if hk.fam == fam {
				te = append(te, hk)
			}
		}
		if len(te) == 0 {
			continue
		}
		fmLocal := trainHeadingModel(tr, numUnivNoFPFeats, maxHeadingHidden, true, 2e-3, 300, true)
		fmFull := trainHeadingModel(tr, numAtomicFeats, maxHeadingHidden, true, 2e-3, 300, true)
		sr := evalSlice(fam, te, &fmLocal, &fmFull, nil)
		lolfoReports = append(lolfoReports, sr)
		fmt.Fprintf(w, "%-14s %5d | %9.1f%% | %9.1f%% | %12.1f%% | %12.1f%%\n",
			fam, sr.Hunks, sr.XdiffOverall, sr.XfnOverall, sr.MLP23NoneOverall, sr.MLPNoneOverall)
	}
	fmt.Fprintln(w)

	// Per-repo Blind Holdout breakdown.
	repoMap := map[string][]headingHunk{}
	var repoNames []string
	for _, hk := range holdHunks {
		if _, ok := repoMap[hk.repo]; !ok {
			repoNames = append(repoNames, hk.repo)
		}
		repoMap[hk.repo] = append(repoMap[hk.repo], hk)
	}
	sort.Strings(repoNames)
	var holdRepoReports []headingSliceReport
	for _, rn := range repoNames {
		holdRepoReports = append(holdRepoReports, evalSlice(rn, repoMap[rn], &hmLocal, &hmFull, precompFam))
	}

	// Print 8 real Holdout examples where our Learned Heading Matcher beats
	// xdiff (and also 3 examples where it misses, for full honesty!).
	var examples []headingExampleReport
	fmt.Fprintf(w, "=== Real Blind-Holdout Heading Comparisons (xdiff vs git xfuncname vs Universal 48f 2-Stage MLP-8) ===\n")
	shownWin, shownLoss := 0, 0
	for i := range holdHunks {
		hk := &holdHunks[i]
		r := hmFull.choose(hk.ancestors)
		lmText := ""
		if r >= 0 {
			lmText = strings.TrimSpace(hk.lines[r])
		}
		rAlw := hmFull.chooseAlwaysBest(hk.ancestors)
		alwText := ""
		if rAlw >= 0 {
			alwText = strings.TrimSpace(hk.lines[rAlw])
		}
		lmOK := matchesDecl(r, lmText, hk.lines, hk.goldDeepest)
		xdOK := matchesDecl(hk.xdiffRow, hk.xdiffText, hk.lines, hk.goldDeepest)
		goldText := "<NONE (top-level)>"
		if hk.goldDeepest != nil {
			goldText = strings.TrimSpace(hk.lines[hk.goldDeepest.startRow])
		}
		trunc := func(s string) string {
			if s == "" {
				return "<NONE>"
			}
			if len(s) > 72 {
				return s[:69] + "..."
			}
			return s
		}
		if lmOK && !xdOK && shownWin < 8 {
			shownWin++
			fmt.Fprintf(w, "  [WIN #%d] %s:%d (%s)\n", shownWin, hk.repo+"/"+hk.path, hk.hunkStart+1, hk.fam)
			fmt.Fprintf(w, "    AST gold:      %s\n", trunc(goldText))
			fmt.Fprintf(w, "    xdiff default: %s\n", trunc(hk.xdiffText))
			fmt.Fprintf(w, "    git xfuncname: %s\n", trunc(hk.gitXfnText))
			fmt.Fprintf(w, "    Univ 48f MLP8: %s\n", trunc(lmText))
			examples = append(examples, headingExampleReport{
				Kind:      "WIN",
				Repo:      hk.repo,
				Path:      hk.path,
				Line:      hk.hunkStart + 1,
				Fam:       hk.fam,
				Gold:      goldText,
				Xdiff:     hk.xdiffText,
				Xfuncname: hk.gitXfnText,
				MLPNone:   lmText,
				MLPAlways: alwText,
			})
		} else if !lmOK && xdOK && shownLoss < 3 {
			shownLoss++
			fmt.Fprintf(w, "  [MISS #%d] %s:%d (%s)\n", shownLoss, hk.repo+"/"+hk.path, hk.hunkStart+1, hk.fam)
			fmt.Fprintf(w, "    AST gold:      %s\n", trunc(goldText))
			fmt.Fprintf(w, "    xdiff default: %s\n", trunc(hk.xdiffText))
			fmt.Fprintf(w, "    git xfuncname: %s\n", trunc(hk.gitXfnText))
			fmt.Fprintf(w, "    Univ 48f MLP8: %s\n", trunc(lmText))
			examples = append(examples, headingExampleReport{
				Kind:      "MISS",
				Repo:      hk.repo,
				Path:      hk.path,
				Line:      hk.hunkStart + 1,
				Fam:       hk.fam,
				Gold:      goldText,
				Xdiff:     hk.xdiffText,
				Xfuncname: hk.gitXfnText,
				MLPNone:   lmText,
				MLPAlways: alwText,
			})
		}
	}

	if reportJSONPath != "" {
		rep := headingReport{
			FilesParsed:      nFilesParsed,
			TotalHunks:       len(allHunks),
			ExploreHunks:     len(expEvalHunks),
			TrainHunks:       len(expTrainHunks),
			HoldoutHunks:     len(holdHunks),
			HoldoutDeclHunks: holdoutDecl,
			HoldoutTopHunks:  holdoutTop,
			XdiffMatchGit:    xdiffMatchGit,
			XdiffChecked:     xdiffChecked,
			NestTotalUS:      float64(nestWall.Nanoseconds()) / 1000.0,
			NestUSPerFile:    float64(nestWall.Microseconds()) / float64(max(1, nFilesParsed)),
			Model23Params:    nParamsLocal,
			Model23Bytes:     nBytesLocal,
			ModelParams:      nParamsFull,
			ModelBytes:       nBytesFull,
			HoldoutMethods:   holdMethodReports,
			LOLFOFamilies:    lolfoReports,
			HoldoutRepos:     holdRepoReports,
			FileTimings:      fileTimings,
			Examples:         examples,
		}
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintf(w, "marshal heading report json: %v\n", err)
			return
		}
		if err := os.WriteFile(reportJSONPath, raw, 0o644); err != nil {
			fmt.Fprintf(w, "write heading report json %s: %v\n", reportJSONPath, err)
			return
		}
		fmt.Fprintf(w, "\nWrote heading JSON report to %s\n", reportJSONPath)
	}
}
