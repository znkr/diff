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

package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	return dir
}

func writeAndCommit(t *testing.T, dir, relPath, content, msg string) string {
	t.Helper()
	full := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", relPath)
	runGit(t, dir, "commit", "-m", msg)
	return runGit(t, dir, "rev-parse", "HEAD")
}

func TestParsePromisorRemote(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want string
	}{
		{"empty", "", ""},
		{"origin_true", "remote.origin.promisor true\n", "origin"},
		{"origin_false", "remote.origin.promisor false\n", ""},
		{"custom_remote", "remote.upstream.promisor true\n", "upstream"},
		{"dotted_remote", "remote.my.upstream.promisor TRUE\n", "my.upstream"},
		{"multiple_second_true", "remote.a.promisor false\nremote.b.promisor true\n", "b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePromisorRemote(tc.out); got != tc.want {
				t.Errorf("parsePromisorRemote(%q) = %q, want %q", tc.out, got, tc.want)
			}
		})
	}
}

func TestOpenDetectsCustomPromisorRemote(t *testing.T) {
	dir := initTestRepo(t)
	writeAndCommit(t, dir, "a.txt", "hello\n", "init")
	runGit(t, dir, "config", "remote.upstream.promisor", "true")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	if repo.promisorRemote != "upstream" {
		t.Fatalf("promisorRemote = %q, want %q", repo.promisorRemote, "upstream")
	}
}

func TestRevList(t *testing.T) {
	dir := initTestRepo(t)
	rootCommit := writeAndCommit(t, dir, "a.txt", "v1\n", "root")
	c2 := writeAndCommit(t, dir, "a.txt", "v2\n", "modify a")

	// Create a branch and merge commit; RevList must exclude both rootCommit and mergeCommit.
	runGit(t, dir, "checkout", "-b", "side", rootCommit)
	sideCommit := writeAndCommit(t, dir, "b.txt", "side\n", "add b")
	runGit(t, dir, "checkout", "main")
	runGit(t, dir, "merge", "--no-ff", "side", "-m", "merge side")
	mergeCommit := runGit(t, dir, "rev-parse", "HEAD")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	revs, err := repo.RevList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(revs, rootCommit) {
		t.Errorf("RevList included root commit %s: %v", rootCommit, revs)
	}
	if slices.Contains(revs, mergeCommit) {
		t.Errorf("RevList included merge commit %s: %v", mergeCommit, revs)
	}
	if !slices.Contains(revs, c2) || !slices.Contains(revs, sideCommit) {
		t.Errorf("RevList = %v, want %s and %s", revs, c2, sideCommit)
	}
}

func TestParseDiffTree(t *testing.T) {
	const (
		c1      = "1111111111111111111111111111111111111111"
		c2      = "2222222222222222222222222222222222222222"
		c3      = "3333333333333333333333333333333333333333"
		blobA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		blobB   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		blobC   = "cccccccccccccccccccccccccccccccccccccccc"
		sha256A = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		sha256B = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	tests := []struct {
		name    string
		out     string
		want    map[string][]FileDiff
		wantErr bool
	}{
		{
			name: "empty",
			out:  "",
			want: nil,
		},
		{
			name: "multiple_commits_renames_copies_submodules_special_paths",
			out: c1 + "\x00" +
				":100644 100644 " + blobA + " " + blobB + " M\x00dir with spaces/file\nname.txt\x00" +
				":100644 100644 " + blobA + " " + blobB + " R100\x00old.txt\x00new.txt\x00" +
				":100644 100644 " + blobA + " " + blobB + " C090\x00src.txt\x00dst.txt\x00" +
				c2 + "\x00" +
				":160000 160000 " + blobA + " " + blobB + " M\x00submod\x00" +
				c3 + "\x00" +
				":100644 100644 " + blobB + " " + blobC + " M\x00:leading-colon.txt\x00",
			want: map[string][]FileDiff{
				c1: {
					{Name: "dir with spaces/file\nname.txt", OldID: blobA, NewID: blobB},
					{Name: "new.txt", OldID: blobA, NewID: blobB},
					{Name: "dst.txt", OldID: blobA, NewID: blobB},
				},
				c3: {
					{Name: ":leading-colon.txt", OldID: blobB, NewID: blobC},
				},
			},
		},
		{
			name: "sha256",
			out:  c1 + "\x00:100644 100644 " + sha256A + " " + sha256B + " M\x00a.go\x00",
			want: map[string][]FileDiff{
				c1: {{Name: "a.go", OldID: sha256A, NewID: sha256B}},
			},
		},
		{
			name: "added_and_deleted_normalize_zero_oids",
			out: c1 + "\x00" +
				":000000 100644 " + strings.Repeat("0", 40) + " " + blobA + " A\x00added.txt\x00" +
				":100644 000000 " + sha256A + " " + strings.Repeat("0", 64) + " D\x00deleted.txt\x00",
			want: map[string][]FileDiff{
				c1: {
					{Name: "added.txt", OldID: "", NewID: blobA},
					{Name: "deleted.txt", OldID: sha256A, NewID: ""},
				},
			},
		},
		{
			name:    "record_before_commit_header",
			out:     ":100644 100644 " + blobA + " " + blobB + " M\x00a.txt\x00",
			wantErr: true,
		},
		{
			name:    "truncated_record_no_path",
			out:     c1 + "\x00:100644 100644 " + blobA + " " + blobB + " M\x00",
			wantErr: true,
		},
		{
			name:    "truncated_rename",
			out:     c1 + "\x00:100644 100644 " + blobA + " " + blobB + " R100\x00old.txt\x00",
			wantErr: true,
		},
		{
			name:    "truncated_copy",
			out:     c1 + "\x00:100644 100644 " + blobA + " " + blobB + " C100\x00src.txt\x00",
			wantErr: true,
		},
		{
			name:    "too_few_fields",
			out:     c1 + "\x00:100644 100644 " + blobA + "\x00a.txt\x00",
			wantErr: true,
		},
		{
			name:    "missing_colon_after_valid_record",
			out:     c1 + "\x00:100644 100644 " + blobA + " " + blobB + " M\x00a.txt\x00100644 100644 " + blobA + " " + blobB + " M\x00b.txt\x00",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDiffTree(tc.out)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDiffTree succeeded (%v), want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDiffTree error: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("parseDiffTree len = %d (%+v), want %d (%+v)", len(got), got, len(tc.want), tc.want)
			}
			for k, wantDiffs := range tc.want {
				if !slices.Equal(got[k], wantDiffs) {
					t.Errorf("parseDiffTree[%s] = %+v, want %+v", k, got[k], wantDiffs)
				}
			}
		})
	}
}

func TestDiffTree(t *testing.T) {
	dir := initTestRepo(t)

	rootCommit := writeAndCommit(t, dir, "a.txt", "v1\n", "root")
	modCommit := writeAndCommit(t, dir, "a.txt", "v2\n", "modify a")

	// Empty commit (no tree changes).
	runGit(t, dir, "commit", "--allow-empty", "-m", "empty commit")
	emptyCommit := runGit(t, dir, "rev-parse", "HEAD")

	// Path with spaces.
	spaceCommit := writeAndCommit(t, dir, "dir with spaces/my file.txt", "hello\n", "add spaced path")

	// Rename commit (with -c diff.renames=false, emitted as delete + add).
	runGit(t, dir, "mv", "a.txt", "renamed a.txt")
	runGit(t, dir, "commit", "-m", "rename a")
	renameCommit := runGit(t, dir, "rev-parse", "HEAD")

	// Submodule-only commit (gitlink mode 160000 must be filtered out).
	runGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+rootCommit+",submod")
	runGit(t, dir, "commit", "-m", "add submodule")
	submodCommit := runGit(t, dir, "rev-parse", "HEAD")

	// Merge commit (two parents, omitted by diff-tree without -m).
	runGit(t, dir, "checkout", "-b", "side", rootCommit)
	sideCommit := writeAndCommit(t, dir, "side.txt", "side\n", "side commit")
	runGit(t, dir, "checkout", "main")
	runGit(t, dir, "merge", "--no-ff", "side", "-m", "merge side")
	mergeCommit := runGit(t, dir, "rev-parse", "HEAD")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	// Empty input returns nil without error.
	if got, err := repo.DiffTree(context.Background(), nil); err != nil || len(got) != 0 {
		t.Fatalf("DiffTree(nil) = (%v, %v), want empty, nil", got, err)
	}

	commits := []string{
		rootCommit,
		modCommit,
		modCommit, // duplicate should not duplicate diffs
		emptyCommit,
		spaceCommit,
		renameCommit,
		submodCommit,
		sideCommit,
		mergeCommit,
	}
	got, err := repo.DiffTree(context.Background(), commits)
	if err != nil {
		t.Fatalf("DiffTree: %v", err)
	}

	for _, omitted := range []string{rootCommit, emptyCommit, submodCommit, mergeCommit} {
		if diffs, ok := got[omitted]; ok {
			t.Errorf("DiffTree[%s] = %+v, want omitted", omitted, diffs)
		}
	}

	if diffs := got[modCommit]; len(diffs) != 1 || diffs[0].Name != "a.txt" {
		t.Errorf("modCommit diffs = %+v, want single diff for a.txt", diffs)
	}
	if diffs := got[spaceCommit]; len(diffs) != 1 || diffs[0].Name != "dir with spaces/my file.txt" {
		t.Errorf("spaceCommit diffs = %+v, want single diff for 'dir with spaces/my file.txt'", diffs)
	}
	if diffs := got[sideCommit]; len(diffs) != 1 || diffs[0].Name != "side.txt" {
		t.Errorf("sideCommit diffs = %+v, want single diff for side.txt", diffs)
	}

	// With diff.renames=false, renameCommit must appear as delete of a.txt and add of renamed a.txt.
	renameNames := make([]string, 0, len(got[renameCommit]))
	for _, d := range got[renameCommit] {
		renameNames = append(renameNames, d.Name)
	}
	slices.Sort(renameNames)
	if !slices.Equal(renameNames, []string{"a.txt", "renamed a.txt"}) {
		t.Errorf("renameCommit names = %v, want [a.txt, renamed a.txt]", renameNames)
	}
}

func TestReadMissingBlob(t *testing.T) {
	dir := initTestRepo(t)
	large := strings.Repeat("0123456789abcdef\n", 8192) // ~136 KiB, exceeds typical pipe buffer
	writeAndCommit(t, dir, "big.txt", large, "add big")
	bigOID := runGit(t, dir, "rev-parse", "HEAD:big.txt")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	const missingOID = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	oids := make([]string, 0, 33)
	oids = append(oids, missingOID)
	for range 32 {
		oids = append(oids, bigOID)
	}
	if _, err := repo.Read(context.Background(), oids); err == nil {
		t.Fatal("Read() = nil, want missing blob error")
	} else if !strings.Contains(err.Error(), "missing git blob") {
		t.Fatalf("Read() error = %v, want missing git blob", err)
	}
}

func TestReadSkipsEmptyOID(t *testing.T) {
	dir := initTestRepo(t)
	writeAndCommit(t, dir, "a.txt", "hello\n", "init")
	oid := runGit(t, dir, "rev-parse", "HEAD:a.txt")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := repo.Read(context.Background(), []string{"", oid, oid})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := []string{"", "hello\n", "hello\n"}
	if !slices.Equal(got, want) {
		t.Fatalf("Read = %q, want %q", got, want)
	}
}

func TestRevParse(t *testing.T) {
	dir := initTestRepo(t)
	c1 := writeAndCommit(t, dir, "a.txt", "v1\n", "init")
	c2 := writeAndCommit(t, dir, "a.txt", "v2\n", "edit")

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := repo.RevParse(context.Background(), []string{c2 + "^", c1 + ":a.txt", c2 + ":a.txt"})
	if err != nil {
		t.Fatalf("RevParse: %v", err)
	}
	want := []string{
		c1,
		runGit(t, dir, "rev-parse", c1+":a.txt"),
		runGit(t, dir, "rev-parse", c2+":a.txt"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RevParse = %v, want %v", got, want)
	}

	if got, err := repo.RevParse(context.Background(), nil); err != nil || got != nil {
		t.Fatalf("RevParse(nil) = (%v, %v), want (nil, nil)", got, err)
	}
}
