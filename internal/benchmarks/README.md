# Benchmarks

This directory contains Go benchmarks comparing `znkr.io/diff` with other Go
diff implementations, plus the multi-language (Go, C `xdiff`, and Rust
`imara-diff`/`similar`) and multi-repository evaluation harness.

The `ffi/` subdirectory contains the C (`xdiff`) and Rust (`imara-diff`,
`similar`) static libraries linked into `cmd/repobench` via `-tags ffi`.

## Go Comparison Benchmarks

Run the Go comparison benchmark (10k-weighted stratified corpus):

```bash
go test -count 10 -bench=BenchmarkCorpus .
```

The first benchmark run automatically downloads and SHA-256-verifies the
stratified 10-repository corpus into the local user cache
(`$ZNKR_DIFF_BENCHDATA` or `<UserCacheDir>/znkr.io-diff/benchdata`). You can
also pre-populate the cache explicitly (optionally offline from local bare
clones):

```bash
go run ./internal/cmd/fetchbenchdata
go run ./internal/cmd/fetchbenchdata -repos-dir /path/to/repos
```

## Multi-Language & Multi-Repository Harness

```bash
# Build FFI libraries (-O3 -march=native / -C target-cpu=native) and repobench (-tags ffi)
./internal/benchmarks/run.sh build

# Clone shallow bare copies of the 10 repositories into $REPOS_DIR
# (default: <UserCacheDir>/znkr.io-diff/repos)
./internal/benchmarks/run.sh clone

# Run equal-weighted multi-repo eval (-sample 1000 -max-files 1000 -seed 42)
./internal/benchmarks/run.sh eval

# Compare all Go, Rust, and C implementations on the 10k-weighted stratified corpus
./internal/benchmarks/run.sh corpus
# Or run repobench directly with a custom variant list:
./internal/benchmarks/build/repobench -corpus -variants znkr,go-internal,udiff,imara-hist,imara-myers,similar,xdiff-hist,xdiff-myers

# Download/verify the stratified corpus into local cache
./internal/benchmarks/run.sh fetch

# Run Go comparison benchmark (BenchmarkCorpus)
./internal/benchmarks/run.sh synth

# Print factor tables, >5% edit-error flags, percentiles, and per-repo breakdowns
./internal/benchmarks/run.sh report

# Execute plots/perf_report.ipynb to regenerate the visual report and PNGs
./internal/benchmarks/run.sh notebook

# Regenerate internal/benchmarks/corpus.json from the 10-repo eval CSVs
./internal/benchmarks/run.sh sample
```

Override `GO_BIN` (e.g. `GO_BIN=/path/to/go1.28/bin/go`), `REPOS_DIR`, `RESULTS_DIR`, `SAMPLE_COMMITS`, `MAX_FILES`, `SEED`, or `VARIANTS` via environment variables.

`repobench` selects implementations via `-variants` (`default`, `all`, or a
comma-separated list):

- **Default:** `znkr`, `znkr-indent`, `go-internal`, `udiff`, `znkr-minimal`,
  plus `imara-hist`, `imara-hist-indent`, `xdiff-hist`, `xdiff-hist-indent`
  with `-tags ffi`.
- **Additional (`-variants all` or named):** `znkr-fast`, `diffmatchpatch`,
  `godebug`, and `mb0` (capped at 64 KiB inputs), plus `imara-myers`,
  `imara-minimal`, `similar`, `similar-patience`, `xdiff-myers`,
  `xdiff-minimal`, `xdiff-patience` with `-tags ffi`.

## Methodology Parity

- **CPU flags and cross-TU optimization:** C `xdiff` is compiled as a single
  unity translation unit with `-O3 -march=native` (full cross-file inlining
  without requiring linker LTO) and Rust `imara-diff` and `similar` with
  `RUSTFLAGS="-C target-cpu=native"` (`opt-level = 3`, `codegen-units = 1`,
  `lto = "fat"`).
- **Zero FFI timing overhead:** `ffi/xdiff/xdiff_eval.c` times pure C execution
  via `clock_gettime_nsec_np(CLOCK_UPTIME_RAW)` on macOS and
  `clock_gettime(CLOCK_MONOTONIC)` on Linux/POSIX, and `ffi/rust/src/lib.rs`
  times pure Rust execution via `Instant::now()`.
- **Buffer reuse, native input types, and indent-heuristic parity:** `znkr`
  uses `textdiff.AppendUnified` with a reused output buffer, `imara-diff`
  reuses `InternedInput` and its output buffer, `similar` and C `xdiff` reuse
  their output buffers, and Go competitors run on their native input types
  without extra string/`[]byte` copies. Indent-heuristic modes (`znkr-indent`,
  `imara-hist-indent`, `xdiff-hist-indent`) are measured alongside default
  modes.
- **Per-variant warmed bursts, shuffled order, and equal weighting:**
  `repobench` runs single-threaded, shuffling variant order per file from
  `-seed` and running one untimed warmup call followed by 2–5 back-to-back
  timed calls per variant (recording the shortest duration), capping files per
  repo (`-max-files 1000`) in deterministic commit and filename order.

## Representative Stratified Corpus (`corpus.json`)

Generated deterministically from the 10-repository evaluation suite
(`repos.json`, 10,000 diffs) via `./run.sh sample`:

- **`corpus.json`**: Compact manifest (no third-party source blobs committed in
  git) recording 261 repo-balanced real-world diffs partitioned across 17
  byte-aligned structural strata (purely intrinsic features: `old_bytes`,
  `new_bytes`, trimmed `N+M`, minimal edit distance `D_min`, and Wu `P_min`),
  with commit/parent SHAs and SHA-256 digests. Downloaded on demand into the
  local cache to power `internal/benchdata.All`, `internal/benchdata.Corpus`,
  `BenchmarkMixed`, `BenchmarkBuckets`, `BenchmarkGeneric`,
  `BenchmarkGenericHash`, `BenchmarkGenericFunc`, `BenchmarkSplitPair`, and
  `BenchmarkCorpus`.
