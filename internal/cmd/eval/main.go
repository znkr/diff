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

// eval validates the diffing algorithm and the unified diff parser on the
// history of a git repository. For each changed file, it checks that the unix
// patch tool turns the old file into the new one with the diff of Unified,
// that ParseUnified returns the hunks of that diff, and that the hunks of
// git's diff, read by ParseUnified, turn the old file into the new one.
package main

import (
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"znkr.io/diff"
	"znkr.io/diff/internal/git"
	"znkr.io/diff/internal/unixtools"
	"znkr.io/diff/textdiff"
)

type config struct {
	repo     string
	sample   int
	seed     uint64
	parallel int
}

func main() {
	var cfg config
	flag.StringVar(&cfg.repo, "repo", "", "repository to use for evaluation")
	flag.IntVar(&cfg.sample, "sample", 0, "if >0, sample commits to the value of the flag")
	flag.Uint64Var(&cfg.seed, "seed", 42, "RNG seed for deterministic commit sampling")
	flag.IntVar(&cfg.parallel, "parallel", runtime.GOMAXPROCS(0), "number of files to validate in parallel")
	flag.Parse()

	if len(flag.CommandLine.Args()) > 0 {
		fmt.Fprintf(os.Stderr, "error: unexpected command line arguments: %v\n", flag.CommandLine.Args())
		os.Exit(1)
	}

	if err := runValidate(&cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func sampleCommits(commitIDs []string, sample int, seed uint64) []string {
	if len(commitIDs) > 1 {
		// Drop the oldest commit in case of shallow clones with a grafted boundary.
		commitIDs = commitIDs[:len(commitIDs)-1]
	}
	if sample > 0 && sample < len(commitIDs) {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		rng.Shuffle(len(commitIDs), func(i, j int) {
			commitIDs[i], commitIDs[j] = commitIDs[j], commitIDs[i]
		})
		commitIDs = commitIDs[:sample]
	}
	return commitIDs
}

var bars = []string{
	" ",
	"▏",
	"▎",
	"▍",
	"▌",
	"▋",
	"▊",
	"▉",
	"█",
}

type note struct {
	prefix string
	msg    string
}

func runValidate(cfg *config) error {
	start := time.Now()
	notes := make(chan note)
	done := make(chan struct{})
	var commitsDone atomic.Int64
	var processed atomic.Int64

	repo, err := git.Open(cfg.repo)
	if err != nil {
		return fmt.Errorf("opening git repository: %v", err)
	}

	commitIDs, err := repo.RevList()
	if err != nil {
		repo.Close()
		return fmt.Errorf("reading rev-list: %v", err)
	}
	commitIDs = sampleCommits(commitIDs, cfg.sample, cfg.seed)

	// Process commits.
	type change struct {
		commitID   string
		filename   string
		old, new   string
		gitPatches [][]textdiff.Hunk[string] // Hunks of git's diffs of the file, in the order they apply.
	}
	changes := make(chan change)
	var changesWG sync.WaitGroup
	chunkSize := max(1, len(commitIDs)/(4*runtime.GOMAXPROCS(0)))
	for chunk := range slices.Chunk(commitIDs, chunkSize) {
		changesWG.Add(1)
		go func() {
			defer changesWG.Done()
			for _, commitID := range chunk {
				files, err := repo.DiffTree(commitID)
				if err != nil {
					notes <- note{
						prefix: commitID,
						msg:    fmt.Sprintf("error processing commit: %v", err),
					}
					continue
				}
				for _, file := range files {
					if strings.HasSuffix(file.Name, ".zip") || strings.HasSuffix(file.Name, ".syso") {
						continue
					}
					repo.Read([]string{file.OldID, file.NewID}, func(res []string) {
						changes <- change{
							commitID:   commitID,
							filename:   file.Name,
							old:        res[0],
							new:        res[1],
							gitPatches: file.Patches,
						}
					})
				}
				commitsDone.Add(1)
			}
		}()
	}

	// Process diffs.
	var processWG sync.WaitGroup
	for range cfg.parallel {
		processWG.Add(1)
		go func() {
			defer processWG.Done()
			for change := range changes {
				if got, err := applyPatches(change.old, change.gitPatches); err != nil || got != change.new {
					notes <- note{
						prefix: change.commitID + ":" + change.filename,
						msg:    fmt.Sprintf("hunks of git's diff don't turn the old file into the new one: %v", err),
					}
				}
				variants := []struct {
					name string
					opts []diff.Option
				}{
					{"default", nil},
					{"minimal", []diff.Option{diff.Minimal()}},
					{"indent-heuristic", []diff.Option{textdiff.IndentHeuristic()}},
				}

				for _, v := range variants {
					unified := textdiff.Unified(change.old, change.new, v.opts...)
					patched, err := unixtools.Patch(change.old, unified)
					if err != nil {
						notes <- note{
							prefix: change.commitID + ":" + change.filename,
							msg:    fmt.Sprintf("failed to run patch: %v", err),
						}
					}
					if change.new != patched {
						notes <- note{
							prefix: change.commitID + ":" + change.filename,
							msg:    fmt.Sprintf("file is different after applying patch. got:\n%s\nwant:\n%s", patched, change.new),
						}
					}
					if err := checkParse(unified, textdiff.Hunks(change.old, change.new, v.opts...)); err != nil {
						notes <- note{
							prefix: change.commitID + ":" + change.filename,
							msg:    err.Error(),
						}
					}
				}
				processed.Add(1)
			}
		}()
	}

	// Render progress
	var ioWG sync.WaitGroup
	render := func() {
		const width = 60
		commits := commitsDone.Load()
		proc := processed.Load()
		progress := 1.0
		if len(commitIDs) > 0 {
			progress = float64(commits) / float64(len(commitIDs))
		}
		whole := int(progress * width)
		remainder := math.Mod(progress*width, 1)
		last := bars[max(0, min(len(bars)-1, int(remainder*float64(len(bars)))))]
		if width-whole < 1 {
			last = ""
		}
		bar := strings.Repeat(bars[len(bars)-1], whole) + last
		var commitsPerSec, procPerSec int
		if commits > 0 {
			commitsPerSec = int((time.Duration(commits) * time.Second) / time.Since(start))
		}
		if proc > 0 {
			procPerSec = int((time.Duration(proc) * time.Second) / time.Since(start))
		}
		fmt.Printf("\r[%-*s] % 3.1f%% (%d commits/s, %d evals/s) ", width, bar, 100*progress, commitsPerSec, procPerSec)
	}
	ioWG.Add(1)
	go func() {
		defer ioWG.Done()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case note := <-notes:
				fmt.Printf("\r%s: %s\n", note.prefix, note.msg)
				render()

			case <-ticker.C:
				render()

			case <-done:
				render()
				fmt.Printf("\n")
				return
			}
		}
	}()

	// Shutdown
	changesWG.Wait()
	repo.Close()
	close(changes)
	processWG.Wait()
	close(done)
	ioWG.Wait()
	return nil
}

// checkParse returns an error if ParseUnified doesn't return hunks for
// unified, the diff that Unified writes for hunks.
func checkParse(unified string, hunks []textdiff.Hunk[string]) error {
	files, err := textdiff.ParseUnified(unified, textdiff.ParseHeaderless())
	if err != nil {
		return fmt.Errorf("parsing unified diff: %v", err)
	}
	var got []textdiff.Hunk[string]
	if len(files) == 1 {
		got = files[0].Hunks
	}
	if len(got) != len(hunks) || len(got) > 0 && !reflect.DeepEqual(got, hunks) {
		return fmt.Errorf("parsed hunks differ from Hunks")
	}
	return nil
}

// applyPatches returns x with each patch applied in order.
func applyPatches(x string, patches [][]textdiff.Hunk[string]) (string, error) {
	for _, hunks := range patches {
		var err error
		if x, err = applyHunks(x, hunks); err != nil {
			return "", err
		}
	}
	return x, nil
}

// applyHunks returns x with hunks applied at their exact positions.
func applyHunks(x string, hunks []textdiff.Hunk[string]) (string, error) {
	xl := slices.Collect(strings.Lines(x))
	var b strings.Builder
	pos := 0
	for _, h := range hunks {
		if h.EndLineNoX > len(xl) {
			return "", fmt.Errorf("hunk ends at line %d after the end of the file", h.EndLineNoX)
		}
		b.WriteString(strings.Join(xl[pos:h.LineNoX], ""))
		for _, e := range h.Edits {
			if e.Op != diff.Insert && xl[e.LineNoX] != e.Line {
				return "", fmt.Errorf("line %d is %q, hunk has %q", e.LineNoX, xl[e.LineNoX], e.Line)
			}
			if e.Op != diff.Delete {
				b.WriteString(e.Line)
			}
		}
		pos = h.EndLineNoX
	}
	b.WriteString(strings.Join(xl[pos:], ""))
	return b.String(), nil
}
