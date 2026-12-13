# AGENTS.md

Guidelines and repository context for working on `znkr.io/diff`.

## Repository Layout

Public packages:

- `diff` (root package): slice diffing (`Edits`, `Hunks`, `*Func`, `*Hash`).
- `textdiff`: line-based text diffing (`Edits`, `Hunks`, `Unified`,
  `AppendUnified`, `WriteUnified`, `ParseUnified`).
- `textdiff/color`: ANSI coloring for unified diffs.

Internal packages:

- `internal/impl`: core diff pipeline, preprocessing, anchoring, Myers,
  Bidirectional Myers-Wu, and Bit-LCS. See `internal/impl/doc.go` for the
  6-stage pipeline and algorithmic details.
- `internal/block`: `Block` coordinate type, match expansion (`Expand`,
  `ExpandFunc`), and in-place gap inversion (`Invert`).
- `internal/blockmatch`: slice-level interior unchanged-block skipping
  (`Active`, `ActiveFunc`) and non-crossing chain selection (`SelectChain`).
- `internal/lines`: line boundary splitting, lazy span materialization, and
  byte-level interior block skipping.
- `internal/bitset`: compact 64-bit word-packed bitvectors (`bitset.Vec`)
  backed by pooled `uint64` slices.
- `internal/rvecs`: result vectors (`rvecs.Vec`, embedding `bitset.Vec`), edit
  counting, hunk construction, and run cursors.
- `internal/pool`: power-of-two pooled scratch slices (`Ints`, `Bytes`,
  `Uint32s`, `Uint64s`).
- `internal/indentheuristic`: diff hunk shifting heuristic for readability.
- `internal/config`: shared option representation.
- `internal/benchdata`, `internal/benchmarks`, `internal/cmd/eval`,
  `internal/cmd/gitdiff`, `internal/unixtools`: benchmark inputs, evaluation
  tools, and validation helpers.

## Toolchains, Build Tags, and CI

- `go.mod` targets Go 1.27 and has no non-test runtime dependencies.
- CI tests the two latest Go releases (`oldstable` and `stable`) on Linux
  `amd64` and `arm64`.
- SIMD implementations in `internal/lines` (`lines_simd.go`, `blocks_simd.go`,
  `lines_amd64.go`, `lines_arm64.go`) are gated by `//go:build go1.28`, with
  pure-Go fallbacks in `lines_nosimd.go` and `lines_otherarch.go`. Keep both
  configurations building and passing tests.

Standard verification commands:

```bash
go build ./...
go vet ./...
go test ./...
gofmt -s -l .
go generate ./...
```

Additional test commands:

- `go test ./textdiff ./internal/cmd/gitdiff -validate` validates unified diffs
  against `patch` and `git`.
- `go test ./textdiff -update` regenerates golden files under
  `textdiff/testdata/unified/`. Heuristic or threshold changes may shift
  default-mode goldens; `diff.Minimal()` output must remain mathematically
  minimal.

## Architecture Invariants

- **Pure search workspaces:** `myersInt`, `myersFunc[T]`, and `bitLCS` own
  only scratch buffers and split/LCS computations. They do not mark `rvecs.Vec`
  or invoke other solvers. `solverInt` and `solverFunc[T]` own result-vector
  marking and solver cascade dispatch.
- **Trimmed block precondition:** `impl.DiffLines`, `solveTrimmed`,
  `markTrivial`, `markTrivialIndexed`, `markSingle`, `markSingleIndexed`,
  `splitMyers`, and `splitWu` require blocks with common prefixes and suffixes
  already stripped.
- **Pool discipline:** Release every slice borrowed from `internal/pool` and
  every `rvecs.Vec` pair on all return paths. `bitLCS.idMap` must be zeroed
  over all touched entries before returning to the pool.
- **Minimal mode contract:** `diff.Minimal()` disables all lossy heuristics
  (interior block skipping, anchoring, `GOOD_DIAGONAL`, `TOO_EXPENSIVE`) and
  guarantees a minimum-length edit script. `diff.Fast()` is a deprecated alias
  for default mode.

## Performance and Codegen Rules

- **Zero-spill Myers and Wu sweeps:** The inner-loop helpers
  (`myersSweepForward`, `myersSweepBackward`, `wuInitBandForward`,
  `wuInitBandBackward`, `wuSweepBandForward`, `wuSweepBandBackward`,
  `wuSweepOuterForward`, `wuSweepOuterBackward`) are free `//go:noinline`
  functions taking pre-sliced inputs (`x`, `y`, `wf`, `wb`). They compile with
  zero locals, zero bounds checks, and zero inner-loop spills on both `amd64`
  and `arm64`.
- **Check both architectures:** Inspect `go tool objdump` on both `GOARCH=amd64`
  and `GOARCH=arm64` after editing hot loops. `arm64` has 31 general-purpose
  registers and can mask register pressure that spills on `amd64` (15 GPRs).
- **Keep `//go:noinline` on sweep helpers:** Inlining sweep helpers into
  `splitMyers` or `splitWu` merges their live ranges with the outer loop and
  causes stack spills. Do not remove `//go:noinline` without checking assembly
  and benchmarks on both architectures.
- **Single-pass Wu overlap checks:** Keep `wuSweepBand*` and
  `wuSweepOuterBackward` single-pass (returning the matching offset `w` and
  reconstructing the split in cold helpers `wuBandSplit*` /
  `wuOuterSplitBackward`) to preserve early exit on wide bands.
- **Hashing:** `internal/impl/wyhash.go` implements wyhash v4.2 with per-table
  random seed and `wySecret`. Keep the short-string fast path inlineable for
  `idTable.matchLines`.

## Benchmarking and Fuzzing

Compile benchmark binaries (`go test -c`) and run interleaved rounds rotating
variant execution order before comparing with `benchstat`.

Canonical benchmark suites (auto-fetch `internal/benchmarks/testdata/corpus.json`
into the local user cache on first run, or pre-populate with
`go run ./internal/cmd/fetchbenchdata`):

- `go test -run='^$' -bench='^Benchmark(Prof|Mixed|Buckets)$' -benchmem ./textdiff`
- `go test -run='^$' -bench='^BenchmarkGeneric' -benchmem .`
- `(cd internal/benchmarks && go test -run='^$' -bench='^Benchmark(Diffs|Corpus)$' .)`

Fuzz targets cover solver equivalence, minimal-mode optimality, line splitting,
and unified diff round-tripping:

- Root package: `fuzz_test.go`
- `internal/impl`: `fuzz_test.go` (`FuzzSolverCascade`, etc.)
- `internal/lines`: `fuzz_test.go`
- `textdiff`: `fuzz_test.go`

## Naming and Style Conventions

- **Myers and Wu helpers:** Follow `<algo><Action><Direction>` (for example,
  `myersSweepForward`, `myersFindOverlapBackward`, `wuInitBandForward`,
  `wuSweepBandBackward`, `wuBandSplitForward`, `wuOuterSplitBackward`).
- **Solver helpers (`internal/impl/solver.go`):**
  - `solve*`: solver entry points and recursive divide-and-conquer (`solve`,
    `solveTrimmed`, `solveBitLCS`, `solveBlocks`).
  - `mark*`: direct terminal bit-marking without graph search (`markTrivial` /
    `markTrivialIndexed`, `markSingle` / `markSingleIndexed`, `markSubseq` /
    `markSubseqIndexed`, `markKnownLCS`).
  - Use the `Indexed` suffix for helpers that map edits through `xidx`/`yidx`.
  - Order parameters for `mark*` helpers as: target `rvecs.Vec` first, then
    input and index slices, then `block.Block`, then `eq`.
- **Terminology:** Avoid the Myers term "snake" in code, comments, and docs;
  describe matching diagonal runs directly.
- **Comments:** Wrap comments at 80 columns. Keep doc comments focused on
  observable behavior; place algorithm explanations and invariants inside
  function bodies or in `internal/impl/doc.go`.
