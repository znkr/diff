# znkr.io/diff

[![Go Reference](https://pkg.go.dev/badge/znkr.io/diff.svg)](https://pkg.go.dev/znkr.io/diff)

A high-performance difference algorithm module for Go.

Difference algorithms compare two inputs and find the edits that transform one to the other. This is
very useful to understand changes, for example when comparing a test result with the expected result
or to understand which changes have been made to a file.

This module provides diffing for arbitrary Go slices and text.

I wrote a bit about the background and the design decisions that went into this module on
[flo.znkr.io/diff](https://flo.znkr.io/diff).

## Installation

To use this module in your Go project, run:

```bash
go get znkr.io/diff
```

## API Documentation

Full documentation available at [pkg.go.dev/znkr.io/diff](https://pkg.go.dev/znkr.io/diff).

## Examples

### Comparing Slices

Diffing two slices produces either the full list of edits

```go
x := strings.Fields("calm seas reflect the sky")
y := strings.Fields("restless seas reflect the sky defiantly")
edits := diff.Edits(x, y)
for i, edit := range edits {
    if i > 0 {
        fmt.Print(" ")
    }
    switch edit.Op {
    case diff.Match:
        fmt.Printf("%s", edit.X)
    case diff.Delete:
        fmt.Printf("[-%s-]", edit.X)
    case diff.Insert:
        fmt.Printf("{+%s+}", edit.Y)
    default:
        panic("never reached")
    }
}
// Output:
// [-calm-] {+restless+} seas reflect the sky {+defiantly+}
```

or a list of hunks representing consecutive edits

```go
x := strings.Fields("calm seas reflect the sky")
y := strings.Fields("restless seas reflect the sky defiantly")
hunks := diff.Hunks(x, y, diff.Context(1))
for i, h := range hunks {
    if i > 0 {
        fmt.Print(" … ")
    }
    for i, edit := range h.Edits {
        if i > 0 {
            fmt.Print(" ")
        }
        switch edit.Op {
        case diff.Match:
            fmt.Printf("%s", edit.X)
        case diff.Delete:
            fmt.Printf("[-%s-]", edit.X)
        case diff.Insert:
            fmt.Printf("{+%s+}", edit.Y)
        default:
            panic("never reached")
        }
    }
}
// Output:
// [-calm-] {+restless+} seas … sky {+defiantly+}
```

For both functions, a `...Func` variant exists that works with arbitrary slices by taking an
equality function, and a `...Hash` variant that takes a `maphash.Hasher`. Use the `...Hash` variant
instead of the `...Func` variant if the elements can be hashed. It's about 40% slower than `Hunks`
and `Edits`, so use those for comparable types.

### Comparing Text

Because of its importance, comparing text line by line has special support and produces output
in the unified diff format:

```go
x := `this paragraph
is not
changed and
barely long
enough to
create a
new hunk

this paragraph
is going to be
removed
`

y := `this is a new paragraph
that is inserted at the top

this paragraph
is not
changed and
barely long
enough to
create a
new hunk
`
fmt.Print(textdiff.Unified(x, y))
// Output:
// @@ -1,3 +1,6 @@
// +this is a new paragraph
// +that is inserted at the top
// +
//  this paragraph
//  is not
//  changed and
// @@ -5,7 +8,3 @@
//  enough to
//  create a
//  new hunk
// -
// -this paragraph
// -is going to be
// -removed
```

`textdiff` also provides `AppendUnified` and `WriteUnified` for buffer reuse and
streaming, `ParsePatch` and `ParseHunks` for parsing unified diffs, and the
[`textdiff/color`](https://pkg.go.dev/znkr.io/diff/textdiff/color) package for
ANSI-colored output.

## Stability

**API: Stable** - The API is stable and follows the Go module compatibility
[guidelines](https://go.dev/doc/modules/version-policy).

The exact diff output is not guaranteed to be stable: performance and quality improvements will
likely change the output of a diff. Committing to a stable diff result would be too limiting.


## Diff Readability

Diffs produced by this module are intended to be readable by humans.

Readable diffs have been the subject of a lot of discussions and have even resulted in some new
diffing algorithms like the patience or histogram algorithms in git. However, the best work about
diff readability by far is [diff-slider-tools](https://github.com/mhagger/diff-slider-tools) by
[Michael Haggerty](https://github.com/mhagger). He implemented a heuristic that's applied in a
post-processing step to improve the readability. This module implements this heuristic in the
[textdiff](https://pkg.go.dev/znkr.io/diff/textdiff) package.

For example:

```go
x := `// ...
["foo", "bar", "baz"].map do |i|
  i.upcase
end
`

y := `// ...
["foo", "bar", "baz"].map do |i|
  i
end

["foo", "bar", "baz"].map do |i|
  i.upcase
end
`

fmt.Println("With textdiff.IndentHeuristic:")
fmt.Print(textdiff.Unified(x, y, textdiff.IndentHeuristic()))
fmt.Println()
fmt.Println("Without textdiff.IndentHeuristic:")
fmt.Print(textdiff.Unified(x, y))
// Output:
// With textdiff.IndentHeuristic:
// @@ -1,4 +1,8 @@
//  // ...
// +["foo", "bar", "baz"].map do |i|
// +  i
// +end
// +
//  ["foo", "bar", "baz"].map do |i|
//    i.upcase
//  end
//
// Without textdiff.IndentHeuristic:
// @@ -1,4 +1,8 @@
//  // ...
//  ["foo", "bar", "baz"].map do |i|
// +  i
// +end
// +
// +["foo", "bar", "baz"].map do |i|
//    i.upcase
//  end
```

## Performance

By default, the diff algorithm is a multi-stage pipeline that reduces the
problem into smaller sub-problems that can be solved exactly. This can lead to
non-minimal diffs but it is rare (99.96% of real-world diffs are minimal) and
the number of excess edits is very small in practice. The `diff.Minimal` option
exists to guarantee minimal diffs at the cost of more CPU time.

| Excess edits (10,000 real-world diffs) | Measured |
|:---|---:|
| Diffs with 0% excess edits (minimal) | 99.96% |
| Diffs with <5% excess edits | 99.98% |
| Diffs with <10% excess edits | 99.99% |
| Maximum excess edits on a single diff | 15.71% |

On an M1 Mac, the default settings almost always result in runtimes &lt; 100 μs,
but truly large diffs (e.g. caused by changing generators for generated files)
can result in runtimes of about 3 ms.

| Variant | p50 | p99 | p99.5 | p99.9 | p99.99 | max |
|:---|---:|---:|---:|---:|---:|---:|
| **znkr** | 2.0µs | 51.6µs | 86.3µs | 215.2µs | 1.05ms | 2.30ms |
| **znkr-indent** | 2.3µs | 56.8µs | 90.7µs | 256.8µs | 1.17ms | 2.49ms |
| **znkr-minimal** | 2.2µs | 203.8µs | 370.6µs | 1.41ms | 2.20ms | 2.37ms |

### Comparison with other Implementations

Below is the performance summary across the multi-repository evaluation suite
(10,000 modified files sampled equally from 25 open-source repositories on an
Apple M1 Pro, Go 1.28rc1) comparing `znkr.io/diff` against `imara-diff` (Rust),
Git `xdiff` (C), and other Go diff libraries, produced by
[eval](internal/eval/README.md) and the notebook in
[plots](plots/perf_report.ipynb):

![performance report](plots/perf_report.png)

Across all Go, Rust (`imara-diff`, `similar`), and C (`xdiff`) implementations
on the 10k-weighted stratified corpus by input size (`old_bytes + new_bytes`):

![all algorithms by input size](plots/perf_all_algorithms.png)

See [plots/perf_report.ipynb](plots/perf_report.ipynb) for the full report,
including confidence intervals, per-repository breakdowns, and scaling curves.

## Correctness

The diff implementation is validated against the 10,000 real-world diffs sampled
across 25 open-source repositories in the benchmark suite (as well as every
commit in the [Go repository](https://go.googlesource.com/go)) using the
standard unix `patch` tool to verify that each unified diff turns the old file
into the new one.

The validation tool checks both the diff algorithm and the unified diff parser
against the same 10,000 sampled diffs across all 25 repositories (or a single
repository via `-repo <path>`):

```bash
cd internal/eval
go run . setup clone
go run . validate
```

In addition, fuzz tests across `diff`, `textdiff`, `internal/impl`, and
`internal/lines` check API equivalence (`Edits`, `Hunks`, `*Func`, `*Hash`),
solver cascade consistency and `diff.Minimal` optimality, line splitting, and
unified diff round-tripping (`textdiff.Unified`, `textdiff.ParsePatch`, and `textdiff.ParseHunks`).

## License

This module is distributed under the [Apache License, Version
2.0](https://www.apache.org/licenses/LICENSE-2.0), see [LICENSE](LICENSE) for more information.
