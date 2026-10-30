// Copyright 2025 Florian Zenker (flo@znkr.io)
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package git provides a simplified git interface for reading a repository for
// evaluations.
package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type Repo struct {
	dir            string
	promisorRemote string
}

func Open(ctx context.Context, dir string) (*Repo, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}

	r := &Repo{dir: dir}
	if out, err := r.run(ctx, nil, nil, "config", "--get-regexp", `^remote\..*\.promisor$`); err == nil {
		r.promisorRemote = parsePromisorRemote(out)
	}
	return r, nil
}

func parsePromisorRemote(out string) string {
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.EqualFold(fields[1], "true") {
			continue
		}
		name, ok := strings.CutPrefix(fields[0], "remote.")
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, ".promisor")
		if ok && name != "" {
			return name
		}
	}
	return ""
}

// prefetchBlobs batch-fetches any blob OIDs not yet present locally from the
// promisor remote so git cat-file stays local without serial lazy fetches.
func (r *Repo) prefetchBlobs(ctx context.Context, uniqueOIDs []string) error {
	if r.promisorRemote == "" || len(uniqueOIDs) == 0 {
		return nil
	}

	var in bytes.Buffer
	for _, id := range uniqueOIDs {
		in.WriteString(id)
		in.WriteByte('\n')
	}

	// Check which blobs are missing locally without triggering lazy fetches.
	out, err := r.run(ctx, &in, []string{"GIT_NO_LAZY_FETCH=1"}, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return fmt.Errorf("checking local blobs: %w", err)
	}

	var missing []string
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == "missing" {
			missing = append(missing, fields[0])
		}
	}
	if len(missing) == 0 {
		return nil
	}

	const chunkSize = 512
	for i := 0; i < len(missing); i += chunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := missing[i:min(i+chunkSize, len(missing))]
		args := make([]string, 0, 8+len(chunk))
		args = append(args,
			"-c", "fetch.negotiationAlgorithm=noop",
			"fetch", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", "--quiet",
			r.promisorRemote,
		)
		args = append(args, chunk...)
		if _, err := r.run(ctx, nil, nil, args...); err != nil {
			return fmt.Errorf("prefetching %d blobs: %w", len(chunk), err)
		}
	}
	return nil
}

func (r *Repo) RevList(ctx context.Context) ([]string, error) {
	out, err := r.run(ctx, nil, nil, "rev-list", "--min-parents=1", "--max-parents=1", "HEAD")
	if err != nil {
		return nil, err
	}
	out = strings.TrimSuffix(out, "\n")
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// RevParse resolves git revisions or <rev>:<path> expressions to object IDs,
// preserving order.
func (r *Repo) RevParse(ctx context.Context, specs []string) ([]string, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	const chunkSize = 512
	out := make([]string, 0, len(specs))
	for i := 0; i < len(specs); i += chunkSize {
		chunk := specs[i:min(i+chunkSize, len(specs))]
		args := make([]string, 0, 1+len(chunk))
		args = append(args, "rev-parse")
		args = append(args, chunk...)
		raw, err := r.run(ctx, nil, nil, args...)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
		if len(lines) != len(chunk) {
			return nil, fmt.Errorf("git rev-parse returned %d lines for %d specs", len(lines), len(chunk))
		}
		for _, line := range lines {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out, nil
}

// FileDiff describes one file changed by a commit. OldID is empty for added
// files and NewID is empty for deleted files.
type FileDiff struct {
	Name  string
	OldID string
	NewID string
}

// DiffTree returns the files changed by each commit in commits, keyed by full
// commit OID, without submodules and without generating or parsing git
// patches. Commits with no changes are omitted from the returned map.
func (r *Repo) DiffTree(ctx context.Context, commits []string) (map[string][]FileDiff, error) {
	if len(commits) == 0 {
		return nil, nil
	}

	seen := make(map[string]struct{}, len(commits))
	var in bytes.Buffer
	for _, c := range commits {
		if c == "" {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		in.WriteString(c)
		in.WriteByte('\n')
	}
	if in.Len() == 0 {
		return nil, nil
	}

	out, err := r.run(ctx, &in, nil, "-c", "diff.renames=false", "diff-tree", "--stdin", "-r", "--raw", "-z")
	if err != nil {
		return nil, err
	}
	return parseDiffTree(out)
}

func parseDiffTree(out string) (map[string][]FileDiff, error) {
	if out == "" {
		return nil, nil
	}
	fields := strings.Split(out, "\x00")
	if len(fields) > 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields) == 0 {
		return nil, nil
	}

	ret := make(map[string][]FileDiff)
	var curCommit string
	sawRecord := false

	for i := 0; i < len(fields); {
		tok := fields[i]
		if len(tok) == 0 {
			i++
			continue
		}
		if tok[0] != ':' {
			if curCommit != "" && !sawRecord {
				return nil, fmt.Errorf("diff-tree file not starting with ':': %q", tok)
			}
			if strings.ContainsAny(tok, " \t\n\r") {
				return nil, fmt.Errorf("diff-tree file not starting with ':': %q", tok)
			}
			curCommit = tok
			sawRecord = false
			i++
			continue
		}
		if curCommit == "" {
			return nil, fmt.Errorf("diff-tree record before commit header: %q", tok)
		}
		if i+1 >= len(fields) {
			return nil, fmt.Errorf("truncated diff-tree record: %q", tok)
		}
		parts := strings.Fields(tok[1:])
		if len(parts) < 5 {
			return nil, fmt.Errorf("diff-tree metadata has %d fields, expected >=5: %q", len(parts), tok)
		}
		name := fields[i+1]
		if parts[4][0] == 'R' || parts[4][0] == 'C' {
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("truncated diff-tree %s record for %q", parts[4], name)
			}
			name = fields[i+2]
			i += 3
		} else {
			i += 2
		}
		sawRecord = true
		if parts[0] == "160000" || parts[1] == "160000" {
			continue
		}
		ret[curCommit] = append(ret[curCommit], FileDiff{
			Name:  name,
			OldID: normalizeOID(parts[2]),
			NewID: normalizeOID(parts[3]),
		})
	}
	return ret, nil
}

func normalizeOID(id string) string {
	if strings.TrimLeft(id, "0") == "" {
		return ""
	}
	return id
}

// Read returns the contents of each blob in blobIDs in order. Empty OIDs
// produce an empty string at the corresponding index. On partial clones, Read
// prefetches missing blobs from the promisor remote before reading.
func (r *Repo) Read(ctx context.Context, blobIDs []string) ([]string, error) {
	if len(blobIDs) == 0 {
		return nil, nil
	}

	unique := make([]string, 0, len(blobIDs))
	idxByID := make(map[string]int, len(blobIDs))
	var in bytes.Buffer
	for _, id := range blobIDs {
		if id == "" {
			continue
		}
		if _, ok := idxByID[id]; ok {
			continue
		}
		idxByID[id] = len(unique)
		unique = append(unique, id)
		in.WriteString(id)
		in.WriteByte('\n')
	}
	out := make([]string, len(blobIDs))
	if len(unique) == 0 {
		return out, nil
	}

	if r.promisorRemote != "" {
		if err := r.prefetchBlobs(ctx, unique); err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	raw, err := r.run(ctx, &in, nil, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	uniqueBlobs, err := parseBatchBlobs(raw, unique)
	if err != nil {
		return nil, err
	}
	for i, id := range blobIDs {
		if idx, ok := idxByID[id]; ok {
			out[i] = uniqueBlobs[idx]
		}
	}
	return out, nil
}

func parseBatchBlobs(raw string, wantIDs []string) ([]string, error) {
	out := make([]string, len(wantIDs))
	pos := 0
	for i, wantID := range wantIDs {
		nl := strings.IndexByte(raw[pos:], '\n')
		if nl < 0 {
			return nil, fmt.Errorf("reading git cat-file header for %s: unexpected EOF", wantID)
		}
		line := raw[pos : pos+nl]
		pos += nl + 1

		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("missing git blob %s", fields[0])
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("found %d fields from git cat-file, expected 3: %q", len(fields), line)
		}
		if fields[0] != wantID {
			return nil, fmt.Errorf("git cat-file blob ID mismatch: got %s, want %s", fields[0], wantID)
		}
		if fields[1] != "blob" {
			return nil, fmt.Errorf("git cat-file object %s has type %q, expected blob", fields[0], fields[1])
		}
		n, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parsing git cat-file size: %w", err)
		}
		if n < 0 || int64(len(raw)-pos) < n+1 {
			return nil, fmt.Errorf("truncated git cat-file blob %s (size %d)", wantID, n)
		}
		end := pos + int(n)
		if raw[end] != '\n' {
			return nil, fmt.Errorf("missing trailing newline after git cat-file blob %s", wantID)
		}
		out[i] = raw[pos:end]
		pos = end + 1
	}
	return out, nil
}

func (r *Repo) run(ctx context.Context, stdin io.Reader, extraEnv []string, args ...string) (string, error) {
	fullArgs := make([]string, 0, 2+len(args))
	fullArgs = append(fullArgs, "-C", r.dir)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	env = append(env, extraEnv...)
	cmd.Env = env
	cmd.Stdin = stdin
	var wout, werr strings.Builder
	cmd.Stdout = &wout
	cmd.Stderr = &werr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("running git command %v: %w\n%s", cmd, err, werr.String())
	}
	return wout.String(), nil
}
