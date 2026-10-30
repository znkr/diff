# Evaluation and Benchmarks

This directory is a separate Go module containing correctness validation, Go
comparison benchmarks, and the multi-language (Go, C xdiff, and Rust
imara-diff/similar) multi-repository benchmark harness.

## Go Comparison Benchmarks

Run the Go comparison benchmark (10k-weighted stratified corpus):

```bash
go test -count 10 -bench=BenchmarkCorpus .
```

The first benchmark run automatically downloads and SHA-256-verifies the
stratified 25-repository corpus into the local user cache
(`$ZNKR_DIFF_BENCHDATA` or `<UserCacheDir>/znkr.io-diff/benchdata`). You can
also pre-populate the cache explicitly (optionally offline from local bare
clones):

```bash
go run . corpus fetch
go run . corpus fetch -repos-dir /path/to/repos
```

## Multi-Language & Multi-Repository Harness

```bash
go run . setup      # build FFI libraries + build/eval (-tags ffi) and clone/prefetch repos
go run . validate   # verify unified diffs and parser across the 10k sampled diffs
go run . bench      # run repos, corpus, and micro benchmarks into results/
go run . report     # print Markdown summary tables and execute plots/perf_report.ipynb
```

Run `go run . help` or `go run . help <command>` for the full list of
subcommands and flags.

## Methodology Parity

- **Compiler optimizations:** Rust and C variants are compiled for the processor
  running the setup with optimal compiler flags (optimization level 3, LTO if
  thats beneficial).
- **Zero FFI timing overhead:** FFI benchmarked are timed in the native
  implementation so measurements only include native execution and not the FFI
  overhead.
- **Buffer reuse, native input types, and indent-heuristic parity:** All
  variants are called in a comparable way with per-file reused output buffer
  cleared as part of the measurement and all inputs in the native type of
  respective APIs (no extra copies). Every variant counts edits once after all
  timed draws finish. Indent-heuristic modes are measured alongside default
  modes.
- **Timing isolation, fixed-draw medians & modified-only sampling:** eval
  samples modified text files only (excluding newly added and completely deleted
  files), capping files per repo and per commit across 25 repositories. All
  inputs are fetched locally before benchmarks are run; the timing loop runs
  `runtime.GC()`, pins the OS thread via `runtime.LockOSThread()` for stable
  C/Rust thread-local buffers, shuffles variant order per file, and runs 1
  untimed warmup plus a fixed number of timed calls keyed solely off input byte
  size (5 for ≤64 KiB, 3 for >64 KiB), recording the median.

## Estimators and Confidence Intervals

`analyze.py` and `plots/perf_report.ipynb` report two headline speedup
estimators:

- **`p99.5`-trimmed `TotalRatio`:** Ratio of total runtime across all files
  after excluding the slowest 0.5% of diffs. Each file is ranked by its
  geometric-mean runtime across six canonical engines (`znkr`, `imara-hist`,
  `similar`, `xdiff-hist`, `go-internal`, `udiff`). Ranking across one primary
  variant per engine gives every engine equal weight in defining the tail and
  evaluates every variant on the same paired file set.
- **`File GM`:** Geometric mean of per-file runtime ratios across all 100% of
  diffs, representing typical per-file speedup.

Untrimmed raw `TotalRatio` and the trimmed 0.5% tail are reported explicitly
alongside the headline numbers. Paired A/B regression reports (including a
Tail-50 check) are produced by `python3 analyze.py diff --base <dir> --cand <dir>`.

Each headline ratio is accompanied by two 95% confidence intervals that answer
different uncertainty questions:

- **Commit-level 95% CI (Winsorized):** Estimates sampling uncertainty if
  different commits were sampled from the same 25 repositories. Because files
  modified in the same commit are correlated, residuals are summed per commit
  rather than per file, stratified by repository. For `p99.5`-trimmed
  `TotalRatio`, omitting the trimmed 0.5% from the variance would treat the
  cutoff as fixed and understate uncertainty; instead, the variance calculation
  clamps each trimmed outlier to the mean runtime of files at the `p99.5`
  boundary (the Huber/Stigler Winsorized influence-function term).
- **Repo-level 95% CI (BCa bootstrap with dynamic re-trimming):** Estimates
  generalization uncertainty if a different set of 25 repositories were chosen.
  This interval is wider because variation across repositories is larger than
  variation across commits within the same repositories. `analyze.py` resamples
  the 25 repositories with replacement 4,000 times and computes bias-corrected
  and accelerated (BCa) endpoints using leave-one-repo-out jackknife
  acceleration to account for skewed ratio distributions with 25 clusters. For
  trimmed `TotalRatio`, the `p99.5` cutoff is recomputed from scratch inside
  every bootstrap replicate and every jackknife draw so cutoff uncertainty is
  included in the interval.

## Representative Stratified Corpus (`corpus.json`)

Generated deterministically from the `eval_*.csv` results produced by
`go run . bench repos` (covering the 10,000 modified-file diffs from
`repos.json`) via `go run . corpus sample`:

- **`corpus.json`**: Compact manifest (no third-party source blobs committed in
  git) recording 261 real-world modified-file diffs spanning all 25 repositories
  partitioned across 18 byte-aligned structural strata (purely intrinsic
  features: `old_bytes`, `new_bytes`, trimmed `N+M`, minimal edit distance
  `D_min`, and Wu `P_min`), with commit/parent SHAs, SHA-256 digests, and
  Bresenham-spaced multiplicities. Downloaded on demand into the local cache.
