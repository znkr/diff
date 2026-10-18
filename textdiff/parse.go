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
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"znkr.io/diff"
	"znkr.io/diff/internal/mem"
)

// ParseError reports a syntax error in a unified diff at a one-based line
// number.
type ParseError struct {
	Line int    // One-based line number in the patch.
	Msg  string // Human-readable detail.
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
}

// Patch is a parsed unified diff patch.
type Patch[T string | []byte] struct {
	Files []File[T]
}

// File is the diff of one file in a unified diff.
type File[T string | []byte] struct {
	X, Y     string    // Labels from "--- "/"+++ ", "Binary files <x> and <y> differ", or "diff --git".
	Extended []string  // Git extended header lines (such as "old mode", "rename from", "index"), without newlines.
	Hunks    []Hunk[T] // Hunks of the file.
	Binary   bool      // Reports whether the file is a binary diff (Hunks is nil).
}

// ParseOption configures [ParsePatch].
type ParseOption func(*parseConfig)

// parseConfig is the configuration of ParsePatch.
type parseConfig struct {
	lenient    bool
	skipBinary bool
}

// ParseLenient skips text between files and after the last file, and accepts a
// hunk that overlaps the previous hunk in y, as patch and git apply do. Line
// numbers in y are then those of the hunk headers. Non-empty input containing
// no file header still returns a [*ParseError].
func ParseLenient() ParseOption {
	return func(c *parseConfig) { c.lenient = true }
}

// ParseSkipBinary omits binary files from [Patch.Files] returned by
// [ParsePatch]. By default, binary files are returned with [File.Binary] set to
// true and nil [File.Hunks].
func ParseSkipBinary() ParseOption {
	return func(c *parseConfig) { c.skipBinary = true }
}

// ParsePatch parses a unified diff, as produced by [Unified] with
// [UnifiedHeader], git diff, GNU diff -u or BSD diff -u. An empty patch returns
// an empty [Patch]. To parse [Unified] output without [UnifiedHeader], use
// [ParseHunks]. Patches colored with [TerminalColors] are not supported.
//
// A file starts with a "diff --git" line, a file header, or a "Binary files"
// line. Text before the first file is skipped, and so is the signature that git
// format-patch writes after the last file. A label in double quotes is unquoted
// with C-style escapes, and text after a tab in a label, such as a timestamp,
// is dropped. Any section heading text after the closing " @@" of a hunk header
// is discarded. A git diff without a content change, such as a mode change or a
// rename, or a file header followed by no hunks, is a file with no hunks. A
// binary diff ("Binary files ... differ" or "GIT binary patch") is returned
// with [File.Binary] set to true and nil hunks unless [ParseSkipBinary] is
// passed.
//
// The Line of each edit is a subslice of patch without the line prefix, so it
// changes when a []byte patch does. It ends in a newline, unless a "\ ..."
// marker (such as "\ No newline at end of file" or a localized equivalent)
// follows it. Labels and extended header lines are copies.
//
// ParsePatch returns a [*ParseError] if the patch does not end in a newline,
// is malformed, if non-empty input has no file header, if hunks of a file
// overlap, if the patch holds a hunk without a file header, text after a hunk
// that does not start a file or a signature, or more than one mail of git
// format-patch. [ParseLenient] and [ParseSkipBinary] change which input is
// accepted and returned.
func ParsePatch[T string | []byte](patch T, opts ...ParseOption) (Patch[T], error) {
	var cfg parseConfig
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(&cfg)
	}
	s := mem.Of(patch)
	if len(s) > 0 && s[len(s)-1] != '\n' {
		return Patch[T]{}, parseError(s.Count("\n")+1, "missing newline at end of patch")
	}
	p := &parser[T]{patch: patch, s: s, lenient: cfg.lenient}
	p.cur = lineAt(s, 0)

	ok, err := p.seekFile(firstFile)
	if err != nil {
		return Patch[T]{}, err
	}
	if !ok && len(s) > 0 {
		return Patch[T]{}, parseError(p.n, "no file header")
	}
	var out Patch[T]
	for ok {
		f, pos, err := p.file()
		if err != nil {
			return Patch[T]{}, err
		}
		if !cfg.skipBinary || !f.Binary {
			out.Files = append(out.Files, f)
		}
		if ok, err = p.seekFile(pos); err != nil {
			return Patch[T]{}, err
		}
	}
	return out, nil
}

// ParseHunks returns the hunks of a headerless unified diff, as produced by
// [Unified] without [UnifiedHeader]. An empty patch returns nil hunks.
//
// The Line of each edit is a subslice of patch without the line prefix, so it
// changes when a []byte patch does. It ends in a newline, unless a "\ ..."
// marker (such as "\ No newline at end of file" or a localized equivalent)
// follows it.
//
// ParseHunks returns a [*ParseError] if the patch does not end in a newline,
// is malformed, if hunks overlap, or if the patch contains anything other than
// hunks.
func ParseHunks[T string | []byte](patch T) ([]Hunk[T], error) {
	s := mem.Of(patch)
	if len(s) == 0 {
		return nil, nil
	}
	if s[len(s)-1] != '\n' {
		return nil, parseError(s.Count("\n")+1, "missing newline at end of patch")
	}
	p := &parser[T]{patch: patch, s: s}
	p.cur = lineAt(s, 0)
	if !p.cur.HasPrefix("@@ ") {
		return nil, parseError(p.n+1, "missing hunk header")
	}
	var f File[T]
	if err := p.hunks(&f); err != nil {
		return nil, err
	}
	if p.cur != "" {
		return nil, parseError(p.n+1, "unexpected text after hunk")
	}
	return f.Hunks, nil
}

// parser reads a patch line by line.
type parser[T string | []byte] struct {
	patch   T                // The patch; the lines of edits are subslices of it.
	s       mem.UnsafeString // The patch as a string.
	lenient bool             // Reports whether the parser is lenient.

	cur mem.UnsafeString // The next line with its newline; empty at the end of the patch.
	off int              // Offset of cur in the patch.
	n   int              // Number of lines before cur.

	edits      []Edit[T] // Edits of the current hunk, with room for the edits of later hunks.
	seenEdits  int       // Total edits parsed so far, used to grow edits geometrically.
	endX, endY bool      // Report whether the last line of x or y of the current file has been read.
}

// trimEOL strips the trailing '\n' and any preceding '\r' from l.
func trimEOL(l mem.UnsafeString) mem.UnsafeString {
	if len(l) > 0 && l[len(l)-1] == '\n' {
		l = l[:len(l)-1]
	}
	if len(l) > 0 && l[len(l)-1] == '\r' {
		l = l[:len(l)-1]
	}
	return l
}

// lineAt returns the line of s that starts at offset off, with its newline,
// or "" if off is the end of s.
func lineAt(s mem.UnsafeString, off int) mem.UnsafeString {
	if off == len(s) {
		return ""
	}
	return s[off : off+s[off:].IndexByte('\n')+1]
}

// advance moves past the line cur and returns it.
func (p *parser[T]) advance() mem.UnsafeString {
	l := p.cur
	p.off += len(l)
	p.n++
	p.cur = lineAt(p.s, p.off)
	return l
}

// atFileHeader reports whether cur and the line after it are a file header.
func (p *parser[T]) atFileHeader() bool {
	return p.cur.HasPrefix("--- ") && lineAt(p.s, p.off+len(p.cur)).HasPrefix("+++ ")
}

// position is where seekFile starts to read, relative to the files before it.
type position int

const (
	firstFile       position = iota // Before the first file.
	afterHunk                       // After a hunk.
	afterFileHeader                 // After a file header with no hunks.
	afterGitHeader                  // After a git diff header without a content change.
	afterBinary                     // After a standalone "Binary files ... differ" line.
	afterText                       // After text between files that the lenient parser skipped.
)

// seekFile advances from pos to the next line that starts a file and reports
// whether there is one. Text before the first file is skipped. Text after a
// file is an error unless it is a signature of git format-patch or the parser
// is lenient.
func (p *parser[T]) seekFile(pos position) (bool, error) {
	for p.cur != "" {
		l := p.cur
		switch {
		case l.HasPrefix("diff --git "), p.atFileHeader(), isBinaryFiles(l):
			return true, nil
		case l.HasPrefix("@@ "):
			if _, err := p.hunkHeader(); err != nil {
				if p.lenient {
					break
				}
				return false, err
			}
			return false, parseError(p.n+1, "hunk without file header")
		case pos == firstFile:
		case pos == afterText:
		case trimEOL(l) == "-- ":
			p.advance()
			if err := p.signature(); err != nil {
				return false, err
			}
			pos = afterText
			continue
		case (pos == afterHunk || pos == afterFileHeader || pos == afterBinary) && l.HasPrefix("diff "):
			// diff -r writes a "diff " line before the file header.
			p.advance()
			switch l := p.cur; {
			case l.HasPrefix("diff --git "), p.atFileHeader(), isBinaryFiles(l):
				return true, nil
			case p.lenient:
				pos = afterText
				continue
			case l.HasPrefix("--- "):
				p.advance()
				return false, parseError(p.n+1, `missing "+++ " line after "--- " line`)
			}
			return false, parseError(p.n+1, `missing file header after "diff " line`)
		case p.lenient:
		case l.HasPrefix("--- "):
			p.advance()
			return false, parseError(p.n+1, `missing "+++ " line after "--- " line`)
		case pos == afterFileHeader:
			return false, parseError(p.n+1, "missing hunk header after file header")
		case pos == afterHunk:
			return false, parseError(p.n+1, "unexpected text after hunk")
		case pos == afterBinary:
			return false, parseError(p.n+1, "unexpected text after binary diff")
		default:
			return false, parseError(p.n+1, "unexpected text after git diff header")
		}
		p.advance()
		if pos != firstFile {
			pos = afterText
		}
	}
	return false, nil
}

// signature advances past the signature that git format-patch writes after
// its "-- " line. A line that starts another patch ends the signature and is
// an error unless the parser is lenient.
func (p *parser[T]) signature() error {
	for ; p.cur != ""; p.advance() {
		if startsPatch(p.cur) {
			if !p.lenient {
				return parseError(p.n+1, "patch after signature")
			}
			return nil
		}
	}
	return nil
}

// file reads the file that starts at cur: an optional "diff --git" line with
// its extended headers, a file header and hunks, or a binary diff. It returns
// the file and the position after it.
func (p *parser[T]) file() (File[T], position, error) {
	var (
		f      File[T]
		gh     gitHeader
		hasGit bool
	)
	if p.cur.HasPrefix("diff --git ") {
		gitLine := p.n + 1
		gitHeaderLine := trimEOL(p.advance())
		for isGitExtendedHeader(p.cur) {
			l := p.advance()
			f.Extended = append(f.Extended, trimEOL(l).Clone())
		}
		var err error
		gh, err = parseGitHeader(gitHeaderLine, f.Extended, gitLine)
		if err != nil {
			return File[T]{}, 0, err
		}
		hasGit = true
		switch {
		case isBinaryFiles(p.cur):
			f.X, f.Y, _ = parseBinaryFiles(p.advance(), gitHeaderLine)
			f.Binary = true
			return f, afterBinary, nil
		case trimEOL(p.cur) == "GIT binary patch":
			if err := p.skipGitBinaryPatch(); err != nil {
				return File[T]{}, 0, err
			}
			f.X, f.Y = gh.labels()
			f.Binary = true
			return f, afterBinary, nil
		case p.atHunkHeader():
			// git apply reads hunks after a git diff header without a file
			// header.
			f.X, f.Y = gh.labels()
			return f, afterHunk, p.hunks(&f)
		case !p.atFileHeader():
			// A git diff without a content change has no file header.
			f.X, f.Y = gh.labels()
			return f, afterGitHeader, nil
		}
	}
	if x, y, ok := parseBinaryFiles(p.cur, ""); ok {
		p.advance()
		f.X, f.Y, f.Binary = x, y, true
		return f, afterBinary, nil
	}
	headerLine := p.n + 1
	x, y := p.advance(), p.advance()
	f.X = parseLabel(trimEOL(x[len("--- "):]))
	f.Y = parseLabel(trimEOL(y[len("+++ "):]))
	if hasGit && !gitFileHeaderMatches(gh, f.X, f.Y) {
		return File[T]{}, 0, parseError(headerLine, "file header does not match git diff header")
	}
	if p.atHunkHeader() {
		return f, afterHunk, p.hunks(&f)
	}
	return f, afterFileHeader, nil
}

// atHunkHeader reports whether cur starts a hunk. In lenient mode, a line
// starting with "@@ " that is not a valid hunk header is treated as prose so
// seekFile can skip it.
func (p *parser[T]) atHunkHeader() bool {
	if !p.cur.HasPrefix("@@ ") {
		return false
	}
	if !p.lenient {
		return true
	}
	_, ok := parseHunkHeader[T](p.cur)
	return ok
}

// skipGitBinaryPatch advances past a "GIT binary patch" line and its literal or
// delta hunks, each terminated by a blank line or EOF. If a new file header
// starts before the terminating blank line, strict mode returns a [*ParseError]
// and lenient mode stops before the next file so it is not dropped.
func (p *parser[T]) skipGitBinaryPatch() error {
	p.advance()
	for p.cur.HasPrefix("literal ") || p.cur.HasPrefix("delta ") {
		p.advance()
		for p.cur != "" && trimEOL(p.cur) != "" {
			if p.cur.HasPrefix("diff --git ") || p.atFileHeader() {
				if !p.lenient {
					return parseError(p.n+1, "unterminated git binary patch")
				}
				return nil
			}
			p.advance()
		}
		if p.cur != "" {
			p.advance()
		}
	}
	return nil
}

// binaryFilesBody returns the "<x> and <y>" body of a
// "Binary files <x> and <y> differ" line, and reports whether l matches.
func binaryFilesBody(l mem.UnsafeString) (string, bool) {
	if !l.HasPrefix("Binary files ") {
		return "", false
	}
	body, ok := strings.CutSuffix(string(trimEOL(l)[len("Binary files "):]), " differ")
	if !ok || !strings.Contains(body, " and ") {
		return "", false
	}
	return body, true
}

// isBinaryFiles reports whether l is a "Binary files <x> and <y> differ" line.
func isBinaryFiles(l mem.UnsafeString) bool {
	_, ok := binaryFilesBody(l)
	return ok
}

// parseBinaryFiles parses a "Binary files <x> and <y> differ" line into copies
// of its labels. When gitHeader is non-empty (a preceding "diff --git " line),
// it is used to disambiguate filenames containing " and ".
func parseBinaryFiles(l, gitHeader mem.UnsafeString) (x, y string, ok bool) {
	body, ok := binaryFilesBody(l)
	if !ok {
		return "", "", false
	}
	const sep = " and "
	first := strings.Index(body, sep)
	if strings.LastIndex(body, sep) == first {
		return strings.Clone(body[:first]), strings.Clone(body[first+len(sep):]), true
	}
	// Multiple " and " occurrences: disambiguate using the diff --git header,
	// /dev/null endpoints, or symmetric a/<p> and b/<p> (or identical) paths.
	if gitRest, hasGit := strings.CutPrefix(string(gitHeader), "diff --git "); hasGit && len(body)-len(sep)+1 == len(gitRest) {
		pfx := 0
		for pfx < len(gitRest) && body[pfx] == gitRest[pfx] {
			pfx++
		}
		sfx := 0
		for sfx < len(gitRest) && body[len(body)-1-sfx] == gitRest[len(gitRest)-1-sfx] {
			sfx++
		}
		lo := max(0, len(body)-len(sep)-sfx)
		hi := min(pfx, len(body)-len(sep))
		for off := lo; off <= hi; {
			i := strings.Index(body[off:hi+len(sep)], sep)
			if i < 0 {
				break
			}
			k := off + i
			if gitRest[k] == ' ' {
				return strings.Clone(body[:k]), strings.Clone(body[k+len(sep):]), true
			}
			off = k + 1
		}
	}
	if by, found := strings.CutPrefix(body, "/dev/null"+sep); found {
		return "/dev/null", strings.Clone(by), true
	}
	if bx, found := strings.CutSuffix(body, sep+"/dev/null"); found {
		return strings.Clone(bx), "/dev/null", true
	}
	if (len(body)-len(sep))%2 == 0 {
		mid := (len(body) - len(sep)) / 2
		if body[mid:mid+len(sep)] == sep {
			bx, by := body[:mid], body[mid+len(sep):]
			if bx == by || samePathAfterPrefix(bx, by) {
				return strings.Clone(bx), strings.Clone(by), true
			}
		}
	}
	return strings.Clone(body[:first]), strings.Clone(body[first+len(sep):]), true
}

// hunks reads the hunks of f that start at cur.
func (p *parser[T]) hunks(f *File[T]) error {
	p.endX, p.endY = false, false
	for p.atHunkHeader() {
		hk, err := p.hunk(f.Hunks)
		if err != nil {
			return err
		}
		f.Hunks = append(f.Hunks, hk)
	}
	return nil
}

// hunkHeader returns the hunk of the hunk header at cur, without edits.
func (p *parser[T]) hunkHeader() (Hunk[T], error) {
	hk, ok := parseHunkHeader[T](p.cur)
	switch {
	case !ok:
		return hk, parseError(p.n+1, "malformed hunk header")
	case hk.LineNoX == hk.EndLineNoX && hk.LineNoY == hk.EndLineNoY:
		return hk, parseError(p.n+1, "empty hunk")
	}
	return hk, nil
}

// hunk reads the hunk that starts at cur and follows prev, with the "\" line
// after its last line.
func (p *parser[T]) hunk(prev []Hunk[T]) (Hunk[T], error) {
	hk, err := p.hunkHeader()
	if err != nil {
		return hk, err
	}
	var gap, overlap bool
	if len(prev) > 0 {
		last := prev[len(prev)-1]
		gap = hk.LineNoX > last.EndLineNoX || (!p.lenient && hk.LineNoY > last.EndLineNoY)
		overlap = hk.LineNoX < last.EndLineNoX || (!p.lenient && hk.LineNoY < last.EndLineNoY)
	}
	if (p.endX || p.endY) && gap || (p.endX && hk.EndLineNoX > hk.LineNoX) || (p.endY && hk.EndLineNoY > hk.LineNoY) {
		return hk, parseError(p.n+1, "hunk after end of file")
	}
	if overlap {
		return hk, parseError(p.n+1, "hunk overlaps the previous hunk")
	}
	p.advance()

	// A hunk has one edit per line. Cap upfront preallocation before body lines
	// are validated so a crafted header cannot trigger memory amplification, and
	// avoid 32-bit signed overflow when summing counts.
	const maxInitPrealloc = 4096
	rest := len(p.s) - p.off
	need := min(hk.EndLineNoX-hk.LineNoX, rest)
	need += min(hk.EndLineNoY-hk.LineNoY, rest-need)
	need = min(need, maxInitPrealloc)
	if cap(p.edits) < need {
		// Room for as many edits as read so far grows the buffer geometrically,
		// so a patch with many hunks needs few allocations.
		p.edits = slices.Grow(p.edits, max(need, min(p.seenEdits, rest)))
	}

	// The body is read with local copies of the parser state, which the
	// compiler keeps in registers.
	x, y := hk.LineNoX, hk.LineNoY
	edits, off, n := p.edits, p.off, p.n
	endX, endY := p.endX, p.endY
	var last *Edit[T] // The edit of the previous line, if it is a body line.
	for {
		l := lineAt(p.s, off)
		if x == hk.EndLineNoX && y == hk.EndLineNoY && !l.HasPrefix("\\ ") {
			break
		}
		if l == "" {
			return hk, parseError(n+1, "hunk is shorter than its header")
		}
		if l.HasPrefix("\\ ") {
			// A "\" line removes the newline of the previous body line. Only
			// strip "\r\n" when the marker line itself is CRLF-terminated so LF
			// diffs of files ending in a literal '\r' round-trip unchanged.
			strip := 1
			if len(l) >= 2 && l[len(l)-2] == '\r' && last != nil && len(last.Line) >= 2 && last.Line[len(last.Line)-2] == '\r' {
				strip = 2
			}
			switch {
			case last == nil:
				return hk, parseError(n+1, `"\" line does not follow a body line`)
			case len(last.Line) == strip:
				// A last line without a newline is not empty.
				return hk, parseError(n+1, `"\" line follows an empty line`)
			}
			last.Line = last.Line[:len(last.Line)-strip]
			endX = endX || last.Op != diff.Insert
			endY = endY || last.Op != diff.Delete
			last = nil
			off += len(l)
			n++
			continue
		}
		e := Edit[T]{Op: diff.Match, LineNoX: x, LineNoY: y, Line: p.patch[off+1 : off+len(l)]}
		switch l[0] {
		case ' ', '\n', '\r':
			// An empty line ("\n" or "\r\n") is an empty context line, as git apply accepts.
			if l[0] == '\r' && l != "\r\n" {
				return hk, parseError(n+1, fmt.Sprintf("unknown line prefix %q", l[0]))
			}
			if x >= hk.EndLineNoX || y >= hk.EndLineNoY {
				return hk, parseError(n+1, "hunk is longer than its header")
			}
			if l[0] != ' ' {
				e.Line = p.patch[off : off+len(l)]
			}
			x++
			y++
		case '-':
			if x >= hk.EndLineNoX {
				return hk, parseError(n+1, "hunk is longer than its header")
			}
			e.Op, e.LineNoY = diff.Delete, -1
			x++
		case '+':
			if y >= hk.EndLineNoY {
				return hk, parseError(n+1, "hunk is longer than its header")
			}
			e.Op, e.LineNoX = diff.Insert, -1
			y++
		default:
			if l.HasPrefix("@@ ") {
				return hk, parseError(n+1, "hunk is shorter than its header")
			}
			return hk, parseError(n+1, fmt.Sprintf("unknown line prefix %q", l[0]))
		}
		if (endX && e.Op != diff.Insert) || (endY && e.Op != diff.Delete) {
			return hk, parseError(n+1, "line after end of file")
		}
		off += len(l)
		n++
		edits = append(edits, e)
		last = &edits[len(edits)-1]
	}
	p.off, p.n, p.endX, p.endY = off, n, endX, endY
	p.seenEdits += len(edits)
	p.cur = lineAt(p.s, off)
	if bs, ok := any(edits).([]Edit[[]byte]); ok {
		for i := range bs {
			bs[i].Line = slices.Clip(bs[i].Line)
		}
	}
	hk.Edits = slices.Clip(edits)
	p.edits = edits[len(edits):]
	return hk, nil
}

// parseError returns a [*ParseError] at line n (one-based).
func parseError(n int, msg string) error {
	return &ParseError{Line: n, Msg: msg}
}

// startsPatch reports whether l starts another patch after a signature: the
// next mail of git format-patch --stdout, or a diff.
func startsPatch(l mem.UnsafeString) bool {
	return l.HasPrefix("From ") || l.HasPrefix("diff ") || l.HasPrefix("--- ") || isBinaryFiles(l)
}

// isGitExtendedHeader reports whether l is a line that git diff writes between
// the "diff --git" line and the file header.
func isGitExtendedHeader(l mem.UnsafeString) bool {
	for _, p := range [...]string{
		"old mode ", "new mode ", "deleted file mode ", "new file mode ",
		"copy from ", "copy to ", "rename old ", "rename new ", "rename from ",
		"rename to ", "similarity index ", "dissimilarity index ", "index ",
	} {
		if l.HasPrefix(p) {
			return true
		}
	}
	return false
}

// gitHeader holds the parsed metadata of a "diff --git <x> <y>" line and its
// extended headers. When the two paths are unquoted, distinct, contain spaces,
// and lack rename/copy headers (such as git diff --no-index on paths with
// spaces), known is false and checkGitFileHeader validates against rest.
type gitHeader struct {
	x, y      string
	rest      string
	known     bool
	isNew     bool
	isDeleted bool
}

// labels returns copies of the file labels derived from the git diff header
// when no "--- "/"+++ " file header is present.
func (gh gitHeader) labels() (x, y string) {
	if !gh.known {
		return "", ""
	}
	if gh.isNew {
		return "/dev/null", strings.Clone(gh.y)
	}
	if gh.isDeleted {
		return strings.Clone(gh.x), "/dev/null"
	}
	return strings.Clone(gh.x), strings.Clone(gh.y)
}

// parseGitHeader parses a "diff --git " header line and its extended headers,
// returning the extracted file labels and creation/deletion flags. It returns a
// [*ParseError] at line if the header is malformed or internally inconsistent.
//
// This is incredibly complicated, because the git header doesn't handle spaces
// in filenames and there are cases where we only have the header and nothing
// else to hint at the filename.
func parseGitHeader(header mem.UnsafeString, ext []string, line int) (gitHeader, error) {
	rest := string(header[len("diff --git "):])
	gh := gitHeader{rest: rest}

	var from, to string
	for _, h := range ext {
		switch {
		case strings.HasPrefix(h, "new file mode "):
			gh.isNew = true
		case strings.HasPrefix(h, "deleted file mode "):
			gh.isDeleted = true
		case strings.HasPrefix(h, "rename from "):
			from = parseGitPath(h[len("rename from "):])
		case strings.HasPrefix(h, "rename old "):
			from = parseGitPath(h[len("rename old "):])
		case strings.HasPrefix(h, "copy from "):
			from = parseGitPath(h[len("copy from "):])
		case strings.HasPrefix(h, "rename to "):
			to = parseGitPath(h[len("rename to "):])
		case strings.HasPrefix(h, "rename new "):
			to = parseGitPath(h[len("rename new "):])
		case strings.HasPrefix(h, "copy to "):
			to = parseGitPath(h[len("copy to "):])
		}
	}
	if gh.isNew && gh.isDeleted {
		return gitHeader{}, parseError(line, "inconsistent git diff header")
	}

	// Split "<x> <y>". Git C-quotes paths with special characters but leaves
	// spaces unquoted, so unquoted paths are disambiguated by extended headers,
	// symmetry, or having a single space.
	switch {
	case strings.HasPrefix(rest, `"`):
		// First path is C-quoted; second path may be C-quoted or unquoted.
		gx, rem, ok := unquoteLabel(mem.UnsafeString(rest))
		if !ok || !rem.HasPrefix(" ") || len(rem) < 2 {
			return gitHeader{}, parseError(line, "malformed git diff header")
		}
		rem = rem[1:]
		var gy string
		if rem.HasPrefix(`"`) {
			var tail mem.UnsafeString
			gy, tail, ok = unquoteLabel(rem)
			if !ok || tail != "" {
				return gitHeader{}, parseError(line, "malformed git diff header")
			}
		} else {
			gy = string(rem)
		}
		gh.x, gh.y, gh.known = gx, gy, true

	case strings.HasSuffix(rest, `"`):
		// First path is unquoted (and therefore contains no '"'), second is
		// C-quoted, so the first ` "` marks the boundary.
		i := strings.Index(rest, ` "`)
		if i <= 0 {
			return gitHeader{}, parseError(line, "malformed git diff header")
		}
		gy, tail, ok := unquoteLabel(mem.UnsafeString(rest[i+1:]))
		if !ok || tail != "" {
			return gitHeader{}, parseError(line, "malformed git diff header")
		}
		gh.x, gh.y, gh.known = rest[:i], gy, true

	default:
		// Both paths are unquoted.
		if !strings.Contains(rest, " ") {
			return gitHeader{}, parseError(line, "malformed git diff header")
		}
		if from != "" && to != "" {
			// Rename or copy: match "<pfxX><from> <pfxY><to>".
			if !strings.HasSuffix(rest, to) {
				return gitHeader{}, parseError(line, "inconsistent git diff header")
			}
			rem := rest[:len(rest)-len(to)]
			sp := strings.LastIndexByte(rem, ' ')
			if sp <= 0 || !strings.HasSuffix(rem[:sp], from) {
				return gitHeader{}, parseError(line, "inconsistent git diff header")
			}
			gh.x, gh.y, gh.known = rem[:sp], rest[sp+1:], true
		} else if len(rest)%2 == 1 {
			// Same path on both sides ("a/<p> b/<p>" or "<p> <p>"), possibly
			// containing spaces.
			mid := len(rest) / 2
			if rest[mid] == ' ' {
				a, b := rest[:mid], rest[mid+1:]
				if a == b || samePathAfterPrefix(a, b) {
					gh.x, gh.y, gh.known = a, b, true
				}
			}
		}
		if !gh.known {
			// Distinct paths without spaces (e.g. git diff --no-index a/x b/y).
			// Distinct unquoted paths with spaces leave known=false.
			if i := strings.IndexByte(rest, ' '); i > 0 && i < len(rest)-1 && strings.IndexByte(rest[i+1:], ' ') < 0 {
				gh.x, gh.y, gh.known = rest[:i], rest[i+1:], true
			}
		}
	}

	if gh.known && from != "" && to != "" {
		if !strings.HasSuffix(gh.x, from) || !strings.HasSuffix(gh.y, to) {
			return gitHeader{}, parseError(line, "inconsistent git diff header")
		}
	}
	return gh, nil
}

// parseGitPath unquotes a C-quoted path in a git extended header line, or
// returns s as written.
func parseGitPath(s string) string {
	if strings.HasPrefix(s, `"`) {
		if p, tail, ok := unquoteLabel(mem.UnsafeString(s)); ok && tail == "" {
			return p
		}
	}
	return s
}

// samePathAfterPrefix reports whether a and b share the same path after a
// single-component prefix of equal length (such as "a/" and "b/").
func samePathAfterPrefix(a, b string) bool {
	i := strings.IndexByte(a, '/')
	return i > 0 && i == strings.IndexByte(b, '/') && a[i:] == b[i:]
}

// gitFileHeaderMatches reports whether "--- x" and "+++ y" match the preceding
// "diff --git" header and its extended headers.
func gitFileHeaderMatches(gh gitHeader, x, y string) bool {
	switch {
	case x == "/dev/null" && y == "/dev/null":
		return gh.known && gh.x == "/dev/null" && gh.y == "/dev/null"
	case x == "/dev/null":
		if gh.isDeleted {
			return false
		}
		if gh.known {
			return gh.y == y
		}
		return strings.HasSuffix(gh.rest, " "+y)
	case y == "/dev/null":
		if gh.isNew {
			return false
		}
		if gh.known {
			return gh.x == x
		}
		return strings.HasPrefix(gh.rest, x+" ")
	default:
		if gh.isNew || gh.isDeleted {
			return false
		}
		if gh.known {
			return gh.x == x && gh.y == y
		}
		return len(x)+1+len(y) == len(gh.rest) && strings.HasPrefix(gh.rest, x) && gh.rest[len(x)] == ' ' && gh.rest[len(x)+1:] == y
	}
}

// parseHunkHeader returns the hunk with the ranges of the hunk header l, and
// reports whether l is a valid hunk header. l has the format
// "@@ -a[,b] +c[,d] @@", optionally followed by text.
func parseHunkHeader[T string | []byte](l mem.UnsafeString) (Hunk[T], bool) {
	var h Hunk[T]
	if !l.HasPrefix("@@ -") {
		return h, false
	}
	var ok bool
	if h.LineNoX, h.EndLineNoX, l, ok = parseRange(l[len("@@ -"):]); !ok {
		return h, false
	}
	if !l.HasPrefix(" +") {
		return h, false
	}
	if h.LineNoY, h.EndLineNoY, l, ok = parseRange(l[len(" +"):]); !ok {
		return h, false
	}
	if !l.HasPrefix(" @@") {
		return h, false
	}
	rest := l[len(" @@"):]
	return h, rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest == "\r\n"
}

// parseRange parses the range "a[,b]" at the start of s. It returns the range
// as zero-based line numbers [lo, hi), the rest of s, and reports whether s
// starts with a valid range.
func parseRange(s mem.UnsafeString) (lo, hi int, rest mem.UnsafeString, ok bool) {
	start, s, ok := parseNumber(s)
	if !ok {
		return 0, 0, "", false
	}
	count := 1
	if s.HasPrefix(",") {
		if count, s, ok = parseNumber(s[len(","):]); !ok {
			return 0, 0, "", false
		}
	}
	// Line numbers are one-based, except that an empty range names the line
	// before it.
	lo = start
	if count > 0 {
		if start == 0 {
			return 0, 0, "", false
		}
		lo--
	}
	if count > math.MaxInt-lo {
		return 0, 0, "", false
	}
	return lo, lo + count, s, true
}

// parseNumber parses the decimal number at the start of s. It returns the
// number, the rest of s, and reports whether s starts with a number that fits
// in an int.
func parseNumber(s mem.UnsafeString) (int, mem.UnsafeString, bool) {
	i := 0
	for i < len(s) && '0' <= s[i] && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, "", false
	}
	// strconv.Atoi does not keep its argument.
	n, err := strconv.Atoi(string(s[:i]))
	return n, s[i:], err == nil
}

// parseLabel returns the label written as l in a file header. A label in
// double quotes is unquoted. Text after the label and a tab is dropped.
func parseLabel(l mem.UnsafeString) string {
	if l.HasPrefix(`"`) {
		if label, rest, ok := unquoteLabel(l); ok && (rest == "" || rest[0] == '\t') {
			return label
		}
		// BSD diff writes labels unquoted, so a label that starts with a
		// quote but is not quoted is kept as written, as git apply does.
	}
	if i := l.IndexByte('\t'); i >= 0 {
		l = l[:i]
	}
	return l.Clone()
}

// unquoteLabel returns the label that [appendQuoted] writes as the start of s,
// and the rest of s after the closing quote. It reports whether s starts with
// a valid quoted label.
//
// Unlike [strconv.Unquote], it rejects the \x and \u escapes, as git does, and
// keeps bytes that are not UTF-8.
func unquoteLabel(s mem.UnsafeString) (label string, rest mem.UnsafeString, ok bool) {
	// Bound initial capacity to the segment before any tab separator so trailing
	// timestamps do not inflate or pin the returned label's backing buffer.
	grow := len(s)
	if i := s.IndexByte('\t'); i >= 0 {
		grow = i
	}
	var b strings.Builder
	b.Grow(grow)
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			return b.String(), s[i+1:], true
		case '\\':
			i++
			if i == len(s) {
				return "", "", false
			}
			c = s[i]
			switch j := strings.IndexByte(escapes, c); {
			case c == '"' || c == '\\':
			case j >= 0:
				c = '\a' + byte(j)
			case '0' <= c && c <= '3' && i+2 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]):
				c = (c-'0')<<6 | (s[i+1]-'0')<<3 | (s[i+2] - '0')
				i += 2
			default:
				return "", "", false
			}
		}
		b.WriteByte(c)
	}
	return "", "", false
}

// isOctal reports whether c is an octal digit.
func isOctal(c byte) bool {
	return '0' <= c && c <= '7'
}
