# Evaluation and Benchmarks

This directory is a separate Go module (`go run . <command>`) containing
correctness validation, Go comparison benchmarks, and the multi-language (Go, C
`xdiff`, and Rust `imara-diff`/`similar`) multi-repository benchmark harness.

The `internal/impls/ffi/` subdirectory contains the C (`xdiff`) and Rust (`imara-diff`,
`similar`) static libraries linked into `eval` via `-tags ffi`.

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

From `internal/eval`:

```bash
# Build FFI libraries (-O3 -march=native / -C target-cpu=native), eval (-tags ffi),
# and clone/prefetch the 25 bare repos + corpus cache (default: setup all)
go run . setup
go run . setup build
go run . setup clone

# Validate correctness (patch + ParseUnified) across the 10,000 sampled diffs
# (or pass -repo <path> to validate a single repository)
go run . validate

# Run all benchmark suites (repos, corpus, micro; default: bench all; writes meta.json)
go run . bench
go run . bench repos
go run . bench corpus
go run . bench micro

# Print Markdown summary tables and execute plots/perf_report.ipynb (default: report all)
go run . report
go run . report table
go run . report notebook

# Fetch, sample, or extract the benchmark corpus
go run . corpus fetch
go run . corpus sample
go run . corpus extract -repo <path> -extract-manifest <csv>
```

Run `go run . help` or `go run . help <command>` to list subcommands and flags.

`bench` selects implementations via `-variants` (`default`, `all`, or a
comma-separated list):

- **Default:** `znkr`, `znkr-indent`, `go-internal`, `udiff`, `znkr-minimal`,
  plus `imara-hist`, `imara-hist-indent`, `xdiff-hist`, `xdiff-hist-indent`
  with `-tags ffi`.
- **Additional (`-variants all` or named):** `diffmatchpatch`, `godebug`, and
  `mb0` (capped at 64 KiB inputs), plus `imara-myers`, `imara-minimal`,
  `similar`, `similar-patience`, `xdiff-myers`, `xdiff-minimal`,
  `xdiff-patience` with `-tags ffi`.

## Methodology Parity

- **CPU flags and cross-TU optimization:** C `xdiff` is compiled as a single
  unity translation unit with `-O3 -march=native` (full cross-file inlining
  without requiring linker LTO) and Rust `imara-diff` and `similar` with
  `RUSTFLAGS="-C target-cpu=native"` (`opt-level = 3`, `codegen-units = 1`,
  `lto = "fat"`).
- **Zero FFI timing overhead:** `internal/impls/ffi/xdiff/xdiff_eval.c` times pure C execution
  via `clock_gettime_nsec_np(CLOCK_UPTIME_RAW)` on macOS and
  `clock_gettime(CLOCK_MONOTONIC)` on Linux/POSIX, and `internal/impls/ffi/rust/src/lib.rs`
  times pure Rust execution via `Instant::now()`.
- **Buffer reuse, native input types, and indent-heuristic parity:** `znkr`
  uses `textdiff.AppendUnified` with a reused output buffer, `imara-diff`
  reuses `InternedInput` and its output buffer, `similar` and C `xdiff` reuse
  their output buffers, and other Go implementations run on their native input types
  without extra string/`[]byte` copies. Indent-heuristic modes (`znkr-indent`,
  `imara-hist-indent`, `xdiff-hist-indent`) are measured alongside default
  modes.
- **Timing isolation, fixed-draw medians & modified-only sampling:**
  `eval` samples modified text files only (excluding newly added and
  completely deleted files), capping files per repo (`-max-files 400`) and per
  commit (`-max-files-per-commit 2`) across 25 blobless shallow repositories.
  All sampled blobs are prefetched and materialized and `git` is closed before
  timing begins; the timing loop runs `runtime.GC()`, pins the OS thread via
  `runtime.LockOSThread()` for stable C/Rust thread-local buffers, shuffles
  variant order per file, and runs 1 untimed warmup plus a fixed number of timed
  calls keyed solely off input byte size (`5` for `<=64 KiB`, `3` for
  `>64 KiB`), recording the median.
- **Outlier-resistant estimators & 95% CIs:** `analyze.py` and
  `plots/perf_report.ipynb` report two low-variance headline estimators:
  **`p99.5`-trimmed `TotalRatio`** (batch-throughput speedup excluding the top
  0.5% extreme diffs ranked symmetrically across 5 canonical engines — `znkr`,
  `imara-hist`, `xdiff-hist`, `go-internal`, `udiff` — with Winsorized
  commit-level and repo-level 95% CIs) and **`File GM`**
  (typical per-file speedup across all 100% of diffs). Untrimmed raw factors and
  the trimmed 0.5% outlier tail are audited explicitly, and
  `python3 internal/eval/analyze.py diff --base <dir> --cand <dir>`
  computes paired A/B regression reports (including an explicit Tail-50 check).

## Representative Stratified Corpus (`corpus.json`)

Generated deterministically from the multi-repository modified-file evaluation
suite (`repos.json`, 10,000 diffs) via `go run . corpus sample`:

- **`corpus.json`**: Compact manifest (no third-party source blobs committed in
  git) recording 261 real-world modified-file diffs spanning all 25 repositories
  partitioned across 18 byte-aligned structural strata (purely intrinsic
  features: `old_bytes`, `new_bytes`, trimmed `N+M`, minimal edit distance
  `D_min`, and Wu `P_min`), with commit/parent SHAs, SHA-256 digests, and
  Bresenham-spaced multiplicities. Downloaded on demand into the local cache to
  power `internal/benchdata.All`, `internal/benchdata.Corpus`, `BenchmarkMixed`,
  `BenchmarkBuckets`, `BenchmarkGeneric`, `BenchmarkGenericHash`,
  `BenchmarkGenericFunc`, `BenchmarkSplitPair`, and `BenchmarkCorpus`.
