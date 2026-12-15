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

// fetchbenchdata downloads and SHA-256-verifies the representative benchmark
// corpus described by internal/benchmarks/corpus.json into the local user cache.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"znkr.io/diff/internal/benchdata"
)

func main() {
	var (
		manifestPath = flag.String("manifest", "", "path to corpus.json (default: repo internal/benchmarks/corpus.json)")
		cacheDir     = flag.String("cache-dir", "", "local cache directory (default: $ZNKR_DIFF_BENCHDATA or user cache dir)")
		reposDir     = flag.String("repos-dir", "", "optional directory of local bare <repo>.git clones to read offline")
		workers      = flag.Int("workers", 12, "number of concurrent download workers")
		force        = flag.Bool("force", false, "re-download even if already cached")
		quiet        = flag.Bool("quiet", false, "suppress progress output")
	)
	flag.Parse()

	mpath := *manifestPath
	if mpath == "" {
		wd, err := os.Getwd()
		if err != nil {
			fatal(err)
		}
		root, err := benchdata.RepoRoot(wd)
		if err != nil {
			fatal(err)
		}
		mpath = filepath.Join(root, "internal/benchmarks/corpus.json")
	}

	var logf func(string, ...any)
	if !*quiet {
		logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		}
	}

	t0 := time.Now()
	corpusPath, err := benchdata.Fetch(context.Background(), benchdata.FetchOptions{
		ManifestPath: mpath,
		CacheDir:     *cacheDir,
		ReposDir:     *reposDir,
		Workers:      *workers,
		Force:        *force,
		Logf:         logf,
	})
	if err != nil {
		fatal(err)
	}

	if !*quiet {
		fmt.Fprintf(os.Stderr, "ready in %v:\n  corpus: %s\n",
			time.Since(t0).Round(time.Millisecond), corpusPath)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "fetchbenchdata: %v\n", err)
	os.Exit(1)
}
