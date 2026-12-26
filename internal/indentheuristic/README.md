# `internal/indentheuristic`: Unified Structural Diff Slider Heuristic

> **TL;DR:** Replaces Git/Haggerty's whitespace-only indent heuristic with a
> single-pass $O(W)$ **self-healing structural stack** and a **928-byte
> fixed-point `int32` model** with **zero hardcoded language keywords**. Cuts
> human-rated slider errors by **52%–59%** across 29 repositories and unseen
> language families at **`0 B/op`, `0 allocs/op`** (`~1.60 µs/slider`).

---

## 1. What It Does (High Level)

When you add or delete a function, method, or block of code, minimum-length diff
algorithms (Myers, Wu, Histogram) frequently have multiple equally short answers.
Consider inserting a new Go function `b()` after `a()`:

```diff
# Ambiguous alignment #1 (splits across `a()`'s closing brace):
  func a() {
      x()
+ }
+
+ func b() {
+     y()
  }

# Ambiguous alignment #2 (clean block boundary — what humans expect):
  func a() {
      x()
  }
+
+ func b() {
+     y()
+ }
```

Both diffs have the **exact same edit distance** (5 inserted lines). Any edit
group that can slide upward or downward across identical lines like this is
called a **slider**.

[`indentheuristic.Apply`](indentheuristic.go) takes a valid diff (`rx`, `ry`),
merges and aligns adjacent groups without changing the edit distance, and shifts
every ambiguous slider to the boundary that best aligns with the surrounding
code structure.

---

## 2. Why We Built This

### Limits of Haggerty's Indentation Heuristic

Git's default `--indent-heuristic` (originally in `znkr/diff`) scores candidate
positions using only blank-line counts and relative indentation. While it was a
huge improvement over raw Myers, evaluating it on Michael Haggerty's 6,656
human-rated sliders across 29 open-source repositories reveals **135 errors**
(`54` on the 9 unseen Holdout repos). Most remaining failures happen because
whitespace alone cannot tell:

1. **Whether a cut tears open an enclosing block** (`{ ... }`, `def ... end`,
   `<div> ... </div>`, `if ... fi`, `/* ... */`).
2. **Whether a line at the same indentation closes the previous block or starts
   a new sibling block** (e.g. Ruby `end` vs. Python `print(...)`).
3. **Whether a hunk begins with a stray closing delimiter** (`}`, `end`,
   `</div>`) and ends with an unclosed opener (`func b() {`, `def bar`,
   `<div>`).

### Why Naive Brackets and Language-Specific Rules Both Fail

During exploration, we tested three natural alternatives and ruled each one out:

- **Raw `{ } ( ) [ ]` depth counting:** Drifts permanently on a single stray
  bracket inside a string literal or comment (`s := "{"`), and is completely
  blind to Python, Ruby, Shell, HTML/XML, YAML, SQL, and Makefiles (`80` LORO /
  `83` LOLFO errors).
- **Hardcoded language keyword & comment tables (`core20` / `42f`):** Performs
  well on seen languages, but adds brittle syntax tables, risks overfitting,
  and actually scored **worse** than our zero-keyword design on the 9 Locked
  Blind Holdout repos (`26–27` vs. `21–23` errors).
- **$O(W^2)$ pairwise neural nesting matcher:** Recovered AST spans well
  (`93.4%` accuracy), but scanning all line pairs took `~820 µs/slider`
  single-core (nearly **400× slower**) and truncated blocks longer than 64 lines.

Real code nesting is a **stack** (a pushdown tree), not an arbitrary pair graph.
Unifying explicit delimiters and indentation inside a single $O(W)$
self-healing stack solved accuracy, generality, and speed at once.

---

## 3. How It Works (Conceptual Architecture)

[`Apply`](indentheuristic.go) runs identically on deletions (`rx`) and
insertions (`ry`):

```text
For each edit group in the file:
  1. Slide up & down to merge adjacent groups; align with opposing edits if possible.
     └─► Non-ambiguous or aligned groups (~95%+ of groups) finish immediately (0 ns).

  2. Ambiguous slider with candidate ends [minCand .. maxCand]:
     ├─ Extract local context window [minCand - grpLen - 32 .. maxCand + 8).
     ├─ Run Unified O(W) Self-Healing Structural Stack:
     │    ├─ Pass 1: Explicit delimiters ({} () [] <X></X> /* */ """ <<END)
     │    └─ Pass 2: Indentation stack + Case-C Closer Classifier (264 B int32)
     ├─ Build 22 fixed-point int32 features per candidate shift.
     └─ Pick the shift minimizing SliderModel.Score (664 B int32 Residual MLP-6).
```

### Pass 1: Self-Healing Explicit Delimiters ([`runPass1Fused`](nesting.go))

A single linear scan over the context window matches four universal,
language-agnostic delimiter families:

1. **Indentation-guided ASCII brackets (`{ }`, `( )`, `[ ]`):** Each opener
   records `(line, indent)`. A closer prefers a same-line match, otherwise the
   nearest stack entry within 8 frames with matching or shallower indentation,
   discarding any orphaned stray openers above it. A stray `{` inside a string
   literal self-heals on the very next closing `}`.
2. **Strict slash-mirror markup tags (`<X ...>` ↔ `</X>`):** Matches arbitrary
   tag names without hardcoding HTML/XML tags. Requires a non-identifier prefix
   and a closing `>` on the same line without `/>` or `</`, eliminating C++,
   Java, and TypeScript generic false positives (`vector<T>`, `a < b`).
3. **Asymmetric 2-byte punctuation mirrors:** `/* */`, `(* *)`, `{- -}`,
   `<% %>`, `{% %}`, and `<!-- -->`.
4. **Self-healing quote/backtick fences & ALL-CAPS heredocs:** `"""`, `'''`,
   ```` ``` ````, and `<<'END'` ↔ `END`. Unclosed symmetric fences automatically
   discard when indentation dips shallower than the opener.

Every matched multi-line span `[a, b]` increments `delimStraddle` on interior
boundaries `[a+1 .. b]`, records `delimOpened[a] = true`, and tracks the
outermost opener closed at `b` (`minDelimClosed[b]`).

### Pass 2: Indentation Stack & Case-C Closer Classifier ([`runNestingScratch`](nesting.go))

Any line `a` followed by a strictly deeper non-blank line—and not already
matched in Pass 1—is pushed onto an indentation stack. When a later line `b`
returns to `indent[b] <= indent[a]`, there are only three cases:

- **Case A (Strict dedent, `indent[b] < indent[a]`):** Block `a` had no closing
  line (e.g. Python, YAML, `switch/case`). Emit `[a, prevNonBlank(b)]`.
- **Case B (New deeper body at `b`, or `b` closed an outer Pass-1 block):**
  Block `a` ended before `b`. Emit `[a, prevNonBlank(b)]`.
- **Case C (`indent[b] == indent[a]` and `nextIndent[b] <= indent[b]`):**
  This is the single universal ambiguity across languages: does line `b`
  **close** block `a` (Ruby `end`, Shell `fi`/`done`/`esac`, `#endif`,
  `END;`) or start the **next sibling statement** (Python `print(x)`)?

At Case C, a **264-byte AST-trained `int32` MLP-4** ([`CloserModel`](model.go))
scores 11 pruned, purely structural features of `(a, b)` with **zero hardcoded
keywords**—including single-word shape, absence of operators/calls, whether `a`
ended with `:` or an identifier, word-pair mirrors (exact reversal `if` ↔ `fi` /
`case` ↔ `esac` or prefix/suffix containment `do` ↔ `done` / `if` ↔ `endif`),
shared leading punctuation (`#ifdef` ↔ `#endif`), following blank/dedent line,
and exact local dedent-only consistency of `b`'s text across the window.

When Pass 1 and Pass 2 finish, we have:
- `delimStraddle[p]` and `indentStraddle[p]`: how many explicit-delimiter and
  indentation-inferred blocks would be torn open by cutting at boundary `p`.
- `isOpener[i]` and `isExplicitClose[i]`: language-agnostic opener/closer flags
  for every line in the window.

---

## 4. Deep Technical Details

### Feature Tables

#### Case-C Closer Classifier (`CloserModel`, 11 features, MLP-4, 264 bytes)

| Idx | Feature | Description |
|---:|---|---|
| 0 | `short_punc` | Line `b` is $\le 4$ bytes and contains zero alphanumeric chars |
| 1 | `single_word` | Line `b` is a single short identifier ($\le 12$ chars, optional `;`, `,`, `.`) |
| 2 | `trim_len` | `min(len(trim(b)), 32) / 32` |
| 3 | `has_op_call` | Line `b` contains `=`, `(`, `[`, `.`, `->`, `"`, or `'` |
| 4–5 | `a_last_colon`, `a_last_alnum` | Opener `a` ends with `:` or an alphanumeric identifier byte |
| 6 | `word_pair_match` | First word of `b` reverses `a` (`if`↔`fi`, `case`↔`esac`) or affixes `a` (`do`↔`done`) |
| 7 | `same_lead_sym` | `a` and `b` share the same non-bracket leading symbol (`#ifdef`↔`#endif`) |
| 8 | `post_blank_eof` | Line `b+1` is blank or EOF |
| 9 | `post_dedent` | Next non-blank line after `b` is strictly shallower than `b` |
| 10 | `local_dedent` | Fraction of window occurrences of `trim(b)` at dedents (when count $\ge 2$) |

#### Slider Scorer (`SliderModel`, 22 features, Residual MLP-6, 664 bytes)

| Idx | Feature | Description |
|---:|---|---|
| 0–1 | `eff_indent_rel_min`, `gt_min` | Sum of effective indents at `(top, bot)` above slider minimum (clamped 32, `/8`) and `> 0` flag |
| 2 | `eff_indent_diff` | `min(|eff(top) - eff(bot)|, 32) / 8` (boundary symmetry) |
| 3–4 | `top_sof`, `bot_eof` | Split lies cleanly at start-of-file or end-of-file |
| 5–7 | `total_blanks`, `both_blank`, `post_blanks` | Blank-line counts around `(top, bot)` (clamped 10) and both-sides-blank flag |
| 8–9 | `top_is_blank`, `bot_prev_blank` | Hunk starts on a blank line / ends on a blank line |
| 10–11 | `rel_outdent`, `rel_dedent` | No-blank outdent (`post > ind < pre`) and dedent (`post <= ind < pre`) counts |
| 12 | `is_bottom_shift` | Tie-breaker preferring lowest shift when equal |
| 13 | `punct_close` | First non-blank hunk line is pure closing punctuation (`}`, `)`, `]`, `,`, `;`) |
| 14–15 | `d_delim`, `gt_delim` | Pass-1 explicit delimiter straddle above slider minimum (clamped 8) and `> 0` flag |
| 16–17 | `d_indent`, `gt_indent` | Pass-2 indent/Case-C straddle above slider minimum (clamped 8) and `> 0` flag |
| 18–21 | `start_close`, `end_close`, `start_open`, `end_open` | Matcher-derived opener/closer flags on first & last non-blank hunk lines |

### Fixed-Point `int32`/`int64` Quantization

Both models use identical fixed-point scaling (`WeightScale = 1000`,
`FeatureScale = 200`) with zero `float64` operations at runtime:

$$s(q) = \underbrace{b_0}_{\text{CloserModel}} + \sum_{f=0}^{D-1} w^{\text{lin}}_f \cdot q_f \cdot 1000 + \sum_{u=0}^{H-1} w^{(2)}_u \cdot \max\!\Bigl(0,\; b^{(1)}_u + \sum_{f=0}^{D-1} w^{(1)}_{u,f} \cdot q_f\Bigr)$$

Because every fractional slider feature has denominator `8` (`200 / 8 = 25`),
feature quantization is exact integer multiplication (`min(delta, 32) * 25`).
Total embedded weight size in [`model_gen.go`](model_gen.go) is **928 bytes**
(`264 B` + `664 B`, down from `1,024 B` after pruning 5 redundant/dead Case-C
features).

### Performance Architecture

- **Zero-spill branchless MLP evaluation + inline-constant codegen (`4.5–5.5×` faster scoring):**
  For custom/validation weights, [`CloserModel.Score`](model.go) packs weights
  feature-major into `W [11][5]int32` (`32 ns/op`) and [`SliderModel.Score`](model.go)
  splits weights into `WA [22][4]int32` and `WB [22][3]int32` (`75 ns/op`). For
  the production default weights, [`model_gen.go`](model_gen.go) additionally
  code-generates single-pass feature-major evaluators with inline integer
  constants ([`scoreDefaultCloser`](model_gen.go): **`16.8 ns/op`**;
  [`scoreDefaultSlider`](model_gen.go): **`64.5 ns/op`**), eliminating all
  weight memory loads and loop control with a zero-byte stack frame, zero
  spills, and branchless ReLU (`CMOVL` / `CSEL`) on both `amd64` and `arm64`,
  cutting end-to-end `BenchmarkApplySlider` from `2.14 µs` to **`1.60 µs`**
  (`-25%`, `0 allocs/op`).
- **Zero heap allocations (`0 B/op`, `0 allocs/op`):** [`sliderScratch`](nesting.go)
  is pooled via `sync.Pool`, borrowed lazily only when an edit group actually
  hits an ambiguous slider, reused across all sliders in the file, and cleared
  before release so `mem.UnsafeString` references never retain input buffers.
- **24-byte `lineMeta` & fused LUT pass:** Each line stores only `(trim, indent)`.
  [`nextDelimByte`](nesting.go) skips non-delimiter runs 4 bytes at a time via a
  256-byte `delimLUT` with bounds-check elimination, while rare `<tag>` /
  `<<HEREDOC` parsing is outlined into `//go:noinline` [`parseAngleDelim`](nesting.go)
  to keep inner-loop register pressure low on both `amd64` and `arm64`.
- **Lazy Case-C + `sliderLo` early skip:** Word/operator/colon parsing runs only
  on lines that actually reach Case C, and blocks closing strictly before
  `sliderLo` (`minCand - grpLen - scanStart`) skip Case-C classification
  entirely (100% bit-exact).
- **`(32, 8)` context window:** Limits lazy `lines.Lines` backward splitting
  (`fillBackward`) and scanned lines to 32 lines before and 8 lines after the
  slider, cutting overhead by 78% over the initial prototype (`BenchmarkMixed/all`:
  `447 ms → 275 ms` vs. `224 ms` on `next`) while improving Strict-OOS
  Ext-LOLFO-4 from `57` to `56` errors.

### Why Not Per-Language Pre-Computed Weights or Window Self-Conditioning?

We explicitly benchmarked whether pre-computed per-language / per-family slider
weight tables, `5×` larger AST Case-C harvesting (`maxPerRepo = 100`, `14,355`
samples), family-balanced loss, or zero-keyword window-fingerprint
self-conditioning (`28` features—which proved highly effective for diff hunk
headings on branch `exp/diff-headings`) transfer to slider placement (`lr=0.01`,
`250` epochs, exact apples-to-apples against production's `22f` universal model):

| Variant | Blind Holdout (`2,481`) | Strict-OOS LOLFO-4 (`6,656`) | Verdict |
|---|---:|---:|---|
| **Production Universal `22f` MLP-6 (`closer20`)** | **`24` (`23` int32)** | **`61` (`56` int32)** | **Best overall** |
| Precomputed Per-Family `22f` (`4` models) | `25` | N/A | Worse (fragments data) |
| Precomputed Per-Language `22f` (`9` models) | `28` | N/A | Overfits per-repo style |
| Universal `22f` + `Closer100` (`5×` AST) | `25` | `66` | Over-samples `c-brace` |
| Universal `22f` + `Closer100` + Balanced Loss | `22` | `73` | Hurts unseen families (`+12`) |
| Universal `28f` (+6 window fingerprint ratios) | `26–27` | `68–73` | Negative transfer |

Once Pass 1 and Pass 2 extract `delimStraddle`, `indentStraddle`, `isOpener`,
and `isExplicitClose`, the slider-placement objective (*avoid tearing open
blocks; align splits with blank lines and clean boundaries*) is already
structurally invariant across languages. Extra style features or per-language
model splits only fragment sample counts and add overfitting noise.

### Shifting Remaining Hardcoded Slider Heuristics into the MLP

We also tested shifting remaining hardcoded boundary heuristics out of
[`indentheuristic.go`](indentheuristic.go) into the MLP with atomic features
(validated using the exact quantized `int32` production harness across Blind
Holdout `2,481`, LORO-29 `6,656`, and Strict-OOS Ext-LOLFO-4 `6,656`):

| Variant | Blind Holdout (`2,481`) | LORO-29 (`6,656`) | Strict-OOS LOLFO-4 (`6,656`) | Verdict |
|---|---:|---:|---:|---|
| **Production `22f` MLP-6 (`l2=1e-3`, const lr)** | **`23` (`0.93%`)** | `63–65` (`0.95–0.98%`) | **`56` (`0.84%`, `indent=0`)** | **Kept (smallest & best OOS)** |
| `22f` MLP-6 (`l2=2e-3`, cosine lr) | `23` (`0.93%`) | **`61` (`0.92%`)** | `60` (`0.90%`, `indent=1`) | Hurts unseen families (`+4`) |
| `24f` **No `relOut`/`relDed`** (4 signed indent steps, MLP-8) | `24` (`0.97%`) | `63` (`0.95%`) | `58` (`0.87%`, `indent=0`, `key=5`) | Learns Haggerty gate from scratch (`+1`/`+2` vs `22f`) |
| `22f` No `relOut`/`relDed` (2 symmetric steps, MLP-6) | `24` (`0.97%`) | `68` (`1.02%`) | `63` (`0.95%`) | Under-represents `blank × step` |
| `24f`/`26f` + neighbor `isOpener`/`isExplicitClose` | `24` (`0.97%`) | `68–70` | `66–67` | Amplifies unseen-family Case-C noise (`other 19 → 27`) |
| `30f`/`32f` + separate top/bot straddles or `;`/`}`/`#`/`@` | worse (Explore) | — | overfit `c-brace` (`+13–16`) | Rejected on Explore-only ablation |

**Takeaway:** An 8-hidden-unit MLP (`24f`) *can* learn Haggerty's `relOut`/`relDed`
interaction directly from 4 continuous signed indent deltas—matching LORO-29
(`63`) and coming within 1–2 sliders out of 6,656 on Blind Holdout (`24` vs
`23`) and Ext-LOLFO-4 (`58` vs `56`). However, keeping the `22f` MLP-6 slider
scorer alongside the pruned `11f` closer model achieves the best Blind Holdout
(`22`, `0.89%`) with a smaller `928 B` total footprint.

### Weight Autopsy, Feature Pruning & Training Exploration

Inspecting trained weights, hidden-unit cosine similarities, feature
correlations, marginal sensitivities, and leave-one-feature-out ablations across
both models revealed:

- **`CloserModel` (`16f → 11f`, shipped):** Five Case-C features were dead or
  collinear (`same_first_word` had `0` linear weight; `a_last_other` formed a
  constant sum with `a_last_colon` + `a_last_alnum`; `has_colon` and
  `all_dedent` were redundant; `word_reversal` and `word_affix` were both `<0.5%`
  density). Pruning/merging to 11 features cut Explore standalone AST LORO errors
  by **42%** (`687 → 398`, `83.87% → 90.65%`), reduced LOLFO errors by `195`
  (`1,400 → 1,205`), improved Blind Holdout slider errors from **`23` (`0.93%`)
  to `22` (`0.89%`)** (LORO-29 `65`, Ext-LOLFO-4 `58`), shrank `CloserModel`
  from `360 B` to `264 B`, and sped up `scoreDefaultCloser` `2.16×` (`36.3 ns →
  16.8 ns/op`) as L2 automatically pruned two redundant hidden units to zero.
- **What did *not* generalize (rejected):**
  - *Feature centering/standardization (`x - μ`)* on binary indicators shifted
    L2 shrinkage away from zero and degraded unseen-family LOLFO on both models.
  - *Hidden-unit orthogonality penalties, repo reweighting, cosine LR + SWA, and
    SliderModel pruning (`22f → 17f`)* improved LORO-29 (`63 → 59`) in some
    settings, but regressed Blind Holdout (`22–23 → 25–27`) and Strict-OOS
    Ext-LOLFO-4 (`56–58 → 62–64`), confirming that unweighted Adam with linear
    warm-start and `l2=1e-3` on all 22 slider features is already well-calibrated.
- **Corpus expansion (`isStrictGenerated` + supplementary Lisp/HTML repos):**
  - Filtering unmistakably machine-generated/minified files (`isStrictGenerated`)
    and supplementing AST Case-C harvesting with Explore-only Lisp and HTML
    repos (`<cache>/extra-repos`, optional via `-extra-repos`) cut LORO-29
    errors from **`65` (`0.98%`) to `61` (`0.92%`)** (`Blind Holdout 23 / 0.93%`,
    `Ext-LOLFO-4 58 [c:29 ind:0 kw:8 oth:21]`, `-55%` vs Haggerty `135`).
  - Uncapped `3×` AST harvesting (`maxPerRepo = 60`, `9,473` samples) regressed
    all three splits (`24 / 66 / 63`) because large C/JS repos overwhelmed
    smaller language families.

### Offline Training & Reproducibility

Training lives in the isolated submodule [`train/`](train/README.md) so the root
`znkr.io/diff` module keeps zero external runtime dependencies. Because `train`
imports `znkr.io/diff/internal/indentheuristic` directly and calls
[`HarvestCaseCSamples`](nesting.go), [`ExtractCandidateFeatures`](indentheuristic.go),
and [`ChooseBestShift`](indentheuristic.go), training and production inference
are **bit-for-bit identical** (zero train/inference skew).

```bash
cd internal/indentheuristic/train
go run . -eval -out ../model_gen.go
```

See [`plots/indentheuristic_perf_report.ipynb`](../../plots/indentheuristic_perf_report.ipynb)
for full accuracy, per-language, per-repository, and runtime-scaling charts.
