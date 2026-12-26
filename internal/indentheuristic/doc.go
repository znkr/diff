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

// Package indentheuristic shifts ambiguous diff hunks ("sliders") to more
// human-readable boundaries using indentation geometry and a single-pass O(W)
// language-agnostic structural nesting matcher.
//
// # Problem & Degrees of Freedom
//
// Minimum-length line diffs are rarely unique. Whenever an inserted or deleted
// block begins and ends with identical lines (for example a blank line or
// closing brace), the edit group can slide up or down without changing the
// edit distance. The package exploits two equivalence-preserving moves:
//
//	a. Adjacent deletions and insertions commute (handled implicitly during
//	   diff construction).
//	b. Swapping a deletion (or insertion) of line X with an adjacent equal
//	   unchanged line Y == X shifts the group boundary by one line.
//
// # Pipeline Overview
//
// [Apply] runs independently over deletions (rx) and insertions (ry). Each
// edit group passes through a four-stage funnel so non-ambiguous groups pay
// zero heuristic overhead:
//
//	Edit group in rvecs.Vec
//	  │
//	  ├─► Stage 1: Merge adjacent groups & align with opposing edits
//	  │            (fast path: ~95%+ of groups exit here)
//	  │
//	  ├─► Stage 2: Local (32, 8) context window & single-pass O(W) nesting
//	  │            ├─ Pass 1: Self-healing delimiters ({} () [] <X></X> /* */ fences)
//	  │            └─ Pass 2: Indentation stack + 356 B int32 Case-C closer MLP-4
//	  │
//	  ├─► Stage 3: 22-feature fixed-point vector per candidate shift
//	  │            (13 whitespace + 1 punct + 4 straddle + 4 opener/closer)
//	  │
//	  └─► Stage 4: 664 B int32 Residual MLP-6 scoring (lower is better)
//
// # Language-Agnostic Nesting (Zero Hardcoded Keywords)
//
// Pass 1 matches explicit structural delimiters in a single LUT-accelerated
// byte scan ([runPass1Fused]), using indentation-guided stack pops so stray
// delimiters inside strings or comments self-heal rather than drifting depth.
// Pass 2 pushes any indentation-opened block not already closed by Pass 1.
// When indentation returns to the opener's level without starting a deeper
// body (Case C), [CloserModel] decides whether the line closes the block
// (e.g. `end`, `fi`, `done`, `#endif`) or begins the next sibling statement
// (e.g. Python) using only line shape, string symmetry (`if`<->`fi`,
// `do`<->`done`), and local dedent consistency.
//
// # Performance & Memory Discipline
//
//   - Zero floating-point arithmetic at runtime: both models run in fixed-point
//     int32/int64 arithmetic ([WeightScale] = 1000, [FeatureScale] = 200).
//   - Zero allocations per slider: [sliderScratch] is borrowed lazily once per
//     [Apply] call from a sync.Pool and cleared before release.
//   - Bounded O(1) work per slider: candidate sliding is capped at 100 lines,
//     per-line scanning at 512 bytes, and nesting windows at [maxNestingWindow].
//   - Zero train/inference skew: offline training in
//     `internal/indentheuristic/train` calls [HarvestCaseCSamples],
//     [ExtractCandidateFeatures], and [ChooseBestShift] directly.
//
// See README.md in this directory and `plots/indentheuristic_perf_report.ipynb`
// for the full design rationale, feature tables, and performance analysis.
package indentheuristic
