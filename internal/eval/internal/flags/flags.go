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

// Package flags defines CLI flags and config helpers shared across eval commands.
package flags

import (
	"context"

	"znkr.io/diff/internal/eval/internal/command"
	"znkr.io/diff/internal/eval/internal/repos"
)

var (
	ReposDir          = command.StringFlag("repos-dir", "", "directory of local bare <repo>.git clones")
	ResultsDir        = command.StringFlag("results-dir", "", "directory for benchmark outputs")
	Manifest          = command.StringFlag("manifest", "", "path to corpus.json")
	Repo              = command.StringFlag("repo", "", "single repository path")
	Sample            = command.IntFlag("sample", 1000, "commits sampled per repository")
	MaxFiles          = command.IntFlag("max-files", 400, "max files per repository")
	MaxFilesPerCommit = command.IntFlag("max-files-per-commit", 2, "max files per commit")
	Seed              = command.Uint64Flag("seed", 42, "RNG seed")
	Go                = command.StringFlag("go", "go", "Go toolchain binary")
	CC                = command.StringFlag("cc", "", "C compiler binary (default: $CC or cc)")
)

// SampleConfigFrom builds a repos.SampleConfig from the shared sampling flags in ctx.
func SampleConfigFrom(ctx context.Context) repos.SampleConfig {
	return repos.SampleConfig{
		Repo:              command.GetFlag(ctx, Repo),
		Sample:            command.GetFlag(ctx, Sample),
		MaxFiles:          command.GetFlag(ctx, MaxFiles),
		MaxFilesPerCommit: command.GetFlag(ctx, MaxFilesPerCommit),
		Seed:              command.GetFlag(ctx, Seed),
	}
}

// ResolveCC returns the C compiler from -cc, $CC, or "cc".
func ResolveCC(ctx context.Context, e *command.Env) string {
	if cc := command.GetFlag(ctx, CC); cc != "" {
		return cc
	}
	if cc := e.Get("CC"); cc != "" {
		return cc
	}
	return "cc"
}

// ResolvePath returns the string flag value in ctx, or def if empty.
func ResolvePath(ctx context.Context, f *command.FlagDef[string], def string) string {
	if v := command.GetFlag(ctx, f); v != "" {
		return v
	}
	return def
}
