# `internal/indentheuristic/train`

Offline training and validation tool for the quantized `int32` models embedded
in [`internal/indentheuristic/model_gen.go`](../model_gen.go).

This directory is a separate Go module so that the root `znkr.io/diff` module
keeps zero non-test runtime dependencies while training shares the exact
nesting matcher and fixed-point feature extractor from
`znkr.io/diff/internal/indentheuristic`.

## Models Trained (928 Bytes Total, Zero Language Keywords)

1. **`defaultCloserModel` (`CloserModel`, MLP-4, 264 bytes):**
   Trained on Tree-sitter AST non-delimiter spans across cached multi-language
   repositories to decide Case C (whether a line at the same indentation as a
   block opener closes that block or begins the next sibling statement) over 11
   pruned structural features. Stored feature-major (`W [11][5]int32`, `~32 ns`)
   with a code-generated inline-constant evaluator (`scoreDefaultCloser`,
   `~17 ns/op`).
2. **`defaultSliderModel` (`SliderModel`, Residual MLP-6, 664 bytes):**
   Trained with listwise softmax cross-entropy on Michael Haggerty's 6,656
   human-rated diff sliders (`mhagger-sliders.jsonl.gz`) over 22 purely
   language-agnostic features (13 whitespace geometry + 1 punctuation closer +
   4 unified nesting straddle + 4 matcher-derived opener/closer flags). Stored
   feature-major across two zero-spill blocks (`WA [22][4]int32`,
   `WB [22][3]int32`, `~75 ns`) with a code-generated inline-constant evaluator
   (`scoreDefaultSlider`, `~64 ns/op`).

## Usage

Ensure the dataset cache (`mhagger-sliders.jsonl.gz` and bare git repos under
`repos/`) is present at `~/.cache/znkr.io-diff/readability` (or pass `-cache`),
then run:

```bash
cd internal/indentheuristic/train
go run . -eval -out ../model_gen.go
```

Flags:

- `-cache`: path to the dataset cache directory (default:
  `$ZNKR_DIFF_READABILITY_CACHE` or `~/.cache/znkr.io-diff/readability`).
- `-eval`: run out-of-sample validation (9-repo Blind Holdout, 29-repo LORO,
  and strict-OOS 4-family Ext-LOLFO) using the exact quantized `int32`
  production scorer before writing weights.
- `-max-per-repo`: max full source files per repository sampled for AST
  Case-C harvesting (default: `20`; machine-generated/minified files are
  skipped automatically).
- `-extra-repos`: include supplementary Explore-only Lisp and HTML files from
  `<cache>/extra-repos/*.git` when present (default: `true`; skipped cleanly if
  absent).
- `-out`: target Go file to write (default: `../model_gen.go`).
- `-report-json`: optional path to write structured evaluation metrics
  (per-repo, per-family, Holdout, LORO-29, and Ext-LOLFO-4) for reporting
  notebooks.
