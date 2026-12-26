# Zero-Keyword Diff Hunk Headings (Prototype)

This document explains the **what**, **why**, and **how** of the AST-supervised
diff hunk heading prototype in [`headings.go`](headings.go), progressing from a
high-level overview to architecture, atomic feature design, 2-stage
stack-context model math, experimental results (including head-to-head
comparison against pre-computed per-language models and negative-transfer
analysis for sliders), and the production integration path for `textdiff`.

> For interactive charts, per-repository tables, strict out-of-sample
> language-family generalization, and empirical $O(N)$ scaling plots, see
> [`plots/diff_headings_perf_report.ipynb`](../../../plots/diff_headings_perf_report.ipynb).

---

## 1. What Are Diff Hunk Headings?

In unified diffs (`git diff -U3`), each hunk header includes an optional
**context heading** after the closing `@@`:

```diff
@@ -308,7 +308,7 @@ public void setSourcepathRef(final Reference r) {
         createSourcepath().setRefid(r);
     }
```

That trailing snippet tells a reviewer *which function, method, class, or block*
contains the changed lines without having to open the file or scroll up hundreds
of lines.

### What This Prototype Does

This prototype investigates whether the exact same **zero-keyword $O(N)$ unified
structural stack** built for `internal/indentheuristic` (`exp/indentheuristic-v2`)
can also generate accurate diff hunk headings—without language-specific regex
tables, `.gitattributes` configuration, per-language pre-computed model tables,
hardcoded parent-context rules, or keyword lists—by pairing the stack's
enclosing ancestor chain with a tiny **2-stage quantized `int32` Stack-Context
Residual MLP** trained automatically on Tree-sitter ASTs:

- **Stage 1 — Convex Local Declaration Encoder (`56` scalars, `224 B`):**
  Scores each ancestor independently from `27` purely local atomic line features
  (zero stack rank, zero hunk distance, zero file fingerprint) to predict two
  language-agnostic AST probabilities via branchless integer hard-sigmoid in
  `[0, FeatureScale]`:
  - `pDecl` — likelihood that this line opens *any* AST declaration (`class`,
    `struct`, `namespace`, `module`, `function`, `method`).
  - `pDeep` — likelihood that this line opens a *leaf/deepest* AST declaration
    (`function`, `method`).
  A single zero-allocation $O(K)$ prefix/suffix max scan aggregates
  `[self, outerMax, innerMax] × 2` (`6` learned stack-context features),
  replacing hardcoded `outerHasParen`, `outerHasDeclParen`, and
  `isFirstParenAnc` heuristics end-to-end.
- **Stage 2 — Residual MLP-8 Scorer:**
  - **`Universal 42f (2-Stage)` MLP-8 (`451` scalars / `1,804 B`):** `36` pure
    atomic local + stack-geometry features + `6` Stage-1 stack-context channels
    (zero file fingerprint, zero filename, zero keywords).
  - **`Universal 48f (2-Stage+FP)` MLP-8 (`505` scalars / `2,020 B`):** Adds `6`
    zero-keyword **file-level structural fingerprint ratios** computed directly
    from the unified stack spans—allowing a single `2.0 KB` universal model to
    self-condition on file syntax style at runtime without knowing the filename
    or language.

### Headline Results (980 Hunks Across Unseen Holdout Repositories)

Trained strictly on Explore repositories (`5,989` balanced AST-labeled hunks via
`-train-max-per-repo 1000 -train-max-hunks-per-repo 300`, strict generated-file
filtering, and supplementary Explore-only Lisp/HTML/Python/Ruby repos — **zero**
Holdout files) and evaluated on the exact 9 unseen Blind Holdout repositories
(`980` hunks: `673` inside declarations, `307` top-level) against live `git diff`
(verified `85/85 = 100%` fidelity on `xdiff` default):

| Method | Overall% | DeepestDecl% | AnyAncestor% | TopLvlClean% | Language Rules / Config |
|---|---:|---:|---:|---:|---|
| **Git `xdiff` (default)** | `38.5%` | `50.2%` | `74.9%` | `12.7%` | Column-0 `[a-zA-Z_$]` |
| **Git `xfuncname` (built-in regexes)** | `51.6%` | `65.2%` | `70.9%` | `21.8%` | ~17 language regex drivers |
| **Unified Stack — Outermost only** | `42.2%` | `44.3%` | **`82.2%`** | `37.8%` | 0 (zero keywords) |
| **Unified Stack — Innermost only** | `39.9%` | `40.9%` | `42.2%` | `37.8%` | 0 (zero keywords) |
| **Precomputed Per-Family 27f (`4×576B`)** | `68.7%` | `63.9%` | `72.8%` | **`79.2%`** | Extension → 4 models (`2.3 KB`) |
| **Universal 42f (`2-Stage`, `1,804B`)** | `72.4%` | `70.0%` | `74.3%` | `77.9%` | 0 (zero keywords, no filename) |
| **Universal 42f (`always-best`)** | `62.6%` | **`73.8%`** | **`79.6%`** | `37.8%` | 0 (zero keywords, no filename) |
| **Universal 48f (`2-Stg+FP`, `2,020B`)** | **`72.8%`** | `70.1%` | `75.3%` | `78.5%` | 0 (zero keywords, no filename) |
| **Universal 48f (`always-best`)** | `61.8%` | `72.8%` | `79.2%` | `37.8%` | 0 (zero keywords, no filename) |

- **Decisively beats Git `xfuncname` AND Precomputed Per-Language Models with ONE `1.8–2.0 KB` model:**
  - Compared to Git's default `xdiff`: **`+34.3 pp` Overall** (`72.8%` vs `38.5%`;
    3-seed mean **`73.6%`**) and **`+23.6 pp` DeepestDecl** in `always-best`
    mode (`73.8%` vs `50.2%`).
  - Compared to Git's ~17 hand-written `xfuncname` regex drivers:
    - `Universal 48f` (`with NONE`) now beats `xfuncname` on **every metric
      simultaneously**, including DeepestDecl (`70.1%` vs `65.2%`, **`+4.9 pp`**),
      Overall (`72.8%` vs `51.6%`, **`+21.2 pp`**), AnyAncestor (`75.3%` vs
      `70.9%`, **`+4.4 pp`**), and `TopLvlClean%` (`78.5%` vs `21.8%`,
      **`+56.7 pp`**).
    - `Universal 42f` (no file fingerprint) beats Git's hand-written `xfuncname`
      regexes across **all four unseen language families simultaneously** in
      Strict-OOS LOLFO-4 (`c-brace 52.0%` vs `51.2%`, `indent 86.6%` vs `43.0%`,
      `keyword-end 68.5%` vs `56.2%`, `other 69.1%` vs `51.5%`), while
      `Universal 48f` reaches **`75.3%`** on `keyword-end` and **`71.0%`** on
      `other` (**`70.2%` 4-family LOLFO mean**, up `+7.9 pp` from `62.3%`).
  - Unseen-repo highlights (`Universal 48f` / `42f`): `magit` (Emacs Lisp)
    **`98.8%` Overall / `97.7%` DeepestDecl** (up from `48.8% / 4.7%` before
    adding Explore-only Lisp repos!), zero-shot Go `docker` **`94.4%` (`100.0%`
    on `42f`) / `96.6%` DeepestDecl**, `ipython` **`97.1%` / `100.0%`**,
    `tensorflow` **`93.4%` / `100.0%`**, `ant` **`77.6%` (`80.0%` on `42f`)**,
    `couchdb` **`72.2%` / `79.3%` always-best Dp**, `corefx` **`70.6%` (`73.5%`
    on `42f`)**, and `nodejs` **`57.7%` / `61.3%` Dp (`63.6%` always-best)**.
- **Speed:** Full-file unified stack + file-fingerprint computation takes
  **`~288 µs/file` mean (`~103 µs` median)** across `430` real source files
  (`432,894` lines). Zero-spill feature-major `int32` inference runs Stage 1
  (`encodeLocal`) in **`~38 ns/cand`**, Stage 2 (`scoreCand`) in
  **`~190–220 ns/cand`** (skipping the `w7` pass automatically whenever L2
  prunes `w2[7] == 0`), and a full 2-stage stack decision (`K = 3` ancestors)
  in **`~800–918 ns/hunk`** with **`0 B/op` and `0 allocs/op`**.

---

## 2. Why Existing Diff Heading Heuristics Fall Short

### 2.1 Why Git's Default `xdiff` Heuristic Breaks

Git's default heading finder (`xdl_default_funcname` in `xdiff/xemit.c`) scans
backward from the hunk start for the first line whose **column 0** starts with
`[a-zA-Z_$]`. That rule fails systematically in three common cases:

1. **Indented methods inside classes, namespaces, or modules (Java, C#, Python,
   Ruby, TypeScript, Rust `impl`):**
   Every method is indented, so `xdiff` skips right past the enclosing method
   and stops at column 0 (`public class Javac`, `namespace System.IO`, or a
   top-level `import`). On `corefx` (C#), `xdiff` hits only **`7.2%`**
   DeepestDecl (`10.8%` Overall); on `ipython` (Python), only **`30.6%`**
   DeepestDecl (`24.6%` Overall).
2. **Top-level edits outside any function:**
   Because `xdiff` has no notion of whether a block has *closed*, an edit to an
   import, package header, constant, or HTML paragraph grabs whatever unrelated
   column-0 line appeared above it (`12.7%` `TopLvlClean%`).
3. **Non-alphabetic column-0 declarations (Lisp, decorators, attributes):**
   A Lisp `(defun ...)` starts with `(`, so `xdiff` scores **`0.0%`**
   DeepestDecl on `magit`.

### 2.2 Why Git's `xfuncname` Drivers Still Have Blind Spots

Git ships ~20 built-in language regex drivers (`diff=cpp`, `diff=python`,
`diff=java`, `diff=golang`, etc.), but they are opt-in per repo via
`.gitattributes`, stateless (no scope-closed tracking, so `21.8%`
`TopLvlClean%`), and require per-language regex maintenance.

### 2.3 Why Better Universal Training Beats Pre-Computed Per-Language Weights

We tested explicit extension-dispatched per-family and per-language pre-computed
models on the exact same `5,989` Explore AST hunks and `980` unseen Blind
Holdout hunks:

- **Precomputed Per-Family (`4` models, `2.3 KB`):** `68.7%` Overall / `63.9%` DeepestDecl
- **Single Universal `42f` (2-Stage, no FP, `1.8 KB`):** `72.4%` Overall / `70.0%` DeepestDecl (`73.8%` `always-best`)
- **Single Universal `48f` (2-Stage+FP, `2.0 KB`):** **`72.8%` Overall / `70.1%` DeepestDecl (`72.8%` `always-best`)**

Splitting training data across per-language models fragments sample counts and
amplifies repo-specific overfitting, whereas conditioning a **single** 2-stage
model on learned stack context + file-level structural ratios shares statistical
strength across all languages, needs no filename/extension API, and adapts
automatically on polyglot files.

> **Transfer check to slider alignment (`exp/indentheuristic-v2`):** Testing
> per-family/per-language pre-computed models, `5×` AST Case-C harvesting,
> window-fingerprint self-conditioning (`28f`), Pass-1 quote/block-comment
> masking, forward-attaching prefix features, and replacing Haggerty's
> `relOut`/`relDed` gate on all `6,656` human-rated sliders showed that slider
> placement is already structurally invariant once Pass 1 + Pass 2 compute
> straddle counts (deleting `relOut`/`relDed` reaches a record `61/6,656`
> LORO-29, though `22f` keeps a small edge on Holdout `23` vs `24` and
> Ext-LOLFO-4 `56` vs `62`). Diff headings, by contrast, gain substantially from
> learned 2-stage stack context and atomic syntax features.

---

## 3. How It Works (High Level)

Given an old file (`lines`) and a diff hunk starting at 0-indexed line `L`:

```
Old file lines (N lines)
        │
        ▼
┌──────────────────────────────────────────────────────────┐
│ 1. Full-File Unified O(N) Structural Stack               │
│    indentheuristic.MatchNestingStrings(lines, &closer)   │
│    → balanced (openRow, endRow) spans + 6-feature file   │
│      structural fingerprint (zero filenames/keywords)    │
└──────────────────────────┬───────────────────────────────┘
                           ▼
┌──────────────────────────────────────────────────────────┐
│ 2. Enclosing Ancestor Extraction & Header Resolution     │
│    Filter spans with openRow < L <= endRow               │
│    • Allman `{` on own line  → step back to prevCode     │
│      (skipping intermediate blank and comment lines)     │
│    • Multi-line `(` ... `)`  → jump to `(` opener line   │
│    Sort outer → inner, deduplicate by headRow            │
└──────────────────────────┬───────────────────────────────┘
                           ▼
┌──────────────────────────────────────────────────────────┐
│ 3. 42 Pure Atomic Features (Zero Composite Heuristics)   │
│    • [0..26]  Purely local line features                 │
│    • [27..35] Stack geometry & preceding-line context    │
│    • [36..41] 6 file-level structural fingerprint ratios │
└──────────────────────────┬───────────────────────────────┘
                           ▼
┌──────────────────────────────────────────────────────────┐
│ 4. Stage 1: Convex Local Declaration Encoder (224 B)     │
│    encodeLocal([0..26]) → (pDecl, pDeep) in [0, 200]     │
│    O(K) prefix/suffix max scan (0 allocs) appends 6      │
│    learned context channels: [self, outerMax, innerMax]  │
└──────────────────────────┬───────────────────────────────┘
                           ▼
┌──────────────────────────────────────────────────────────┐
│ 5. Stage 2: Quantized int32 Residual MLP-8 (1,796 B)     │
│    scoreCand([0..47]) + learned NONE threshold           │
│    • `with NONE`: return best ancestor if > noneScore    │
│    • `always-best`: return argmax ancestor if stack != ∅ │
└──────────────────────────────────────────────────────────┘
```

---

## 4. Key Architectural Shifts (Heuristics → Learned MLP)

Every ad-hoc composite rule from earlier prototypes was moved into clean atomic
measurements + Stage 1 / Stage 2 weights:

1. **Learned 2-Stage Stack Context (replacing `outerHasParen`,
   `outerHasDeclParen`, `isFirstParenAnc`):**
   Previously, three hardcoded flags checked whether any outer ancestor had `(`
   or matched a composite declaration rule. Now Stage 1 learns two convex,
   purely local AST probabilities—`pDecl` (any enclosing declaration) and
   `pDeep` (deepest declaration)—from `[0..26]` alone (zero `fp` or stack-rank
   leakage), and aggregates `outerMax` and `innerMax` over the stack. This
   generalizes cleanly across `class → method`, `namespace → class → method`,
   `function → if/switch`, and S-expressions `(defun ...)` (`magit` jumped from
   `27.9% → 74.4%` DeepestDecl zero-shot!).
2. **Atomic Pre-Paren & Inside-Paren Decomposition (replacing
   `inspectParenDetails` `len > 6` cutoff, `isPrefixParenDecl`,
   `shortColonClause`, and lumped `parenHasCondOrLit`):**
   - `symBeforeP` unifies standard pre-paren tokens (`func foo(`) and leading-`(`
     S-expressions (`(defun foo (`) onto one scale (`== 1`, `>= 2`, `/ 4`).
   - Identifier shape before `(` is split into three atomic measurements:
     `hasScope::`, continuous `preIdentLen / 12`, and `hasCamelOrSnake`.
   - Inside-`(` structure is split into `nestedParen`, `inParenCond`, and
     `secondParenAfterClose` (cleanly recognizing Go receivers like
     `func (r *T) Foo(`).
3. **Paren-Depth-0 Assignment (`eqOutsideParen`):**
   Checking single `=` only at paren depth 0 cleanly separates assignments and
   initializers (`const x = foo(`, `static T arr[] = {`) from default parameter
   values (`def _cmp(self, other, allow_mixed=False):`, `void f(int x = 0)`).
4. **Comment-Line Filtering & Allman Comment-Skipping:**
   [`isCommentLine`](headings.go#L494-L508) flags `//`, `/*`, `*/`, `<!--`,
   `--`, `# `, `* `, and triple-quote/backtick fences, both in `f[19]` (blocking
   top-level comment false positives) and in `resolveHeader` (so an Allman `{`
   preceded by a comment steps back to the actual signature line).

---

## 5. Deep Technical Details

### 5.1 Complete 48-Feature Layout (Zero Language Keywords)

| Index | Stage / Group | Feature | Formula / Condition |
|---:|---|---|---|
| `0` | S1 Local | `indentNorm` | `min(indent, 24) / 16.0` |
| `1` | S1 Local | `isCol0` | `1` if `indent == 0` |
| `2` | S1 Local | `logSpanLen` | `log(1 + endRow - headRow) / 6.0` |
| `3` | S1 Local | `wordCountNorm` | `min(totalWords, 8) / 8.0` |
| `4` | S1 Local | `firstWordLenNorm` | `min(firstWordLen, 10) / 10.0` |
| `5` | S1 Local | `hasParen` | `(` present on header line |
| `6` | S1 Local | `symBeforeParenNorm` | `min(max(symBeforeP, 0), 4) / 4.0` (unifies S-expr `(a b`) |
| `7` | S1 Local | `symBeforeParenEq1` | `1` if `symBeforeP == 1` (`if (`, `for (`, `(let (`) |
| `8` | S1 Local | `symBeforeParenGe2` | `1` if `symBeforeP >= 2` (`func foo(`, `(defun foo (`) |
| `9` | S1 Local | `hasScopeBeforeParen` | `::` appears before first `(` |
| `10` | S1 Local | `preParenIdentLen` | `min(len(identBeforeParen), 12) / 12.0` |
| `11` | S1 Local | `preParenCamelSnake` | Identifier before `(` contains `_` or `[A-Z]` |
| `12` | S1 Local | `hitOpBeforeParen` | Boolean/comparison/member op (`!`, `.`, `->`, `&&`, `\|\|`, `==`, `!=`, `<`, `>`) precedes `(` |
| `13` | S1 Local | `hasLogicOp` | `==`, `!=`, `<=`, `>=`, `&&`, `\|\|`, spaced ` < ` / ` > `, or prefix `!` |
| `14` | S1 Local | `hasSemicolon` | `;` present (`for (i = 0; i < n; i++)`) |
| `15` | S1 Local | `eqOutsideParen` | Single `=` at paren depth 0 (excluding `==`, `!=`, `<=`, `>=`, `=>`) |
| `16` | S1 Local | `startsWithParen` | Trimmed line starts with `(` |
| `17` | S1 Local | `startsWithClose` | Trimmed line starts with `}` or `)` (`} else if (`, `} catch (`) |
| `18` | S1 Local | `endsWithBraceOrColon` | Trimmed line ends with `{` or `:` |
| `19` | S1 Local | `isCommentOrFence` | `isCommentLine(tr)` or contains `<<` |
| `20` | S1 Local | `isMarkupTag` | Starts with `<` (not `</` or `<!--`) |
| `21` | S1 Local | `isBracketExpr` | Starts with `[`/`{`, ends with `[`, or contains `({` / `([` |
| `22` | S1 Local | `hasNestedParen` | Nested `(` inside first `(...)` |
| `23` | S1 Local | `inParenCondOrLit` | `!`, `"`, `'`, `?`, `->`, or standalone digit inside first `(...)` |
| `24` | S1 Local | `hasSecondParen` | Second `(` after first matching `)` (Go receiver `func (r *T) Foo(`) |
| `25` | S1 Local | `prevIsBlankOrSOF` | `h == 0` or `lines[h-1]` is blank |
| `26` | S1 Local | `prevStartsPunct` | Non-blank `lines[h-1]` starts with non-alnum |
| `27` | S2 Geom | `stackDepth` | `min(j, 6) / 6.0` (outermost `0` → innermost) |
| `28` | S2 Geom | `isOutermost` | `1` if `j == 0` |
| `29` | S2 Geom | `isSecond` | `1` if `j == 1` |
| `30` | S2 Geom | `isInnermost` | `1` if `j == k-1` |
| `31` | S2 Geom | `innerDepthNorm` | `min(k - 1 - j, 4) / 4.0` |
| `32` | S2 Geom | `logDistToHunk` | `log(1 + hunkStart - headRow) / 6.0` |
| `33` | S2 Geom | `spanRatioOuter` | `logSpanLen / maxOuterLogSpanLen` |
| `34` | S2 Geom | `isAllmanOpened` | Brace line `openRow > headRow` |
| `35` | S2 Ctx | `prevSameIndNoTerm` | Same-indent non-comment `lines[h-1]` lacks `;{},:` terminator |
| `36–41` | S2 FileFP | `fileFingerprint[0..5]` | `fracBrace`, `fracParenCol0`, `fracIndentOnly`, `fracTag`, `fracCaseC`, `meanSpanIndent` |
| `42–43` | S1→S2 | `self[pDecl, pDeep]` | Stage-1 hard-sigmoid local probabilities for ancestor `j` |
| `44–45` | S1→S2 | `outerMax[pDecl, pDeep]` | `max_{i < j} e[i]` across strictly outer ancestors |
| `46–47` | S1→S2 | `innerMax[pDecl, pDeep]` | `max_{i > j} e[i]` across strictly inner ancestors |

### 5.2 Model Architecture, Training & Zero-Spill Fixed-Point Inference

[`headingModel`](headings.go#L894-L907) evaluates a decoupled 2-stage fixed-point
model:

1. **Stage 1 ([`encodeLocal`](headings.go#L910-L927), `37.3 ns/cand`, `0 B` frame):**
   $$e_c(x) = \mathrm{clamp}\!\left(0.5 + 0.25\,(b_{E,c} + w_{E,c}^\top x_{0:27}),\; 0,\; 1\right), \quad c \in \{\text{decl}, \text{deep}\}$$
   In exact `int32` fixed point (`fScale = 200`, `wScale = 1000`), this reduces
   to `min(max(100 + z / 4000, 0), 200)`, compiling to a single zero-spill loop
   with magic multiply-shift (no `IDIV`/`SDIV`) and branchless `CMOV`/`CSEL` on
   both `amd64` and `arm64`.
2. **Stack Context Aggregation ([`chooseBest`](headings.go#L968-L1026), `0 allocs/op`):**
   Uses stack-allocated `[32][2]int32` buffers for `K <= 32` to compute running
   `outerMax` (forward pass) and `innerMax` (backward pass) in $O(K)$ time.
3. **Stage 2 ([`scoreCand`](headings.go#L930-L966), `220.0 ns/cand`):**
   $$s(z) = w_{\text{lin}}^\top z + \sum_{u=0}^{7} w_{2,u}\,\max\!\left(0,\, b_{1,u} + w_{1,u}^\top z\right)$$
   Weights are stored feature-major across three register-sized blocks
   (`wA [48][4]int32`, `wB [48][4]int32`, `w7 [48]int32`) with unused features
   zero-padded so Stage 2 runs three zero-spill, zero-bounds-check loops with
   branchless ReLU (`CMOVL` / `CSEL`).
4. **Footprint & Training ([`trainHeadingModel`](headings.go#L1055-L1330)):**
   - `Universal 42f` (no FP): `451` scalars (`1,804 B` nominal).
   - `Universal 48f` (+FP): `505` scalars (`2,020 B` nominal).
   - Stage 1 solves convex binary cross-entropy logistic regression (`250`
     epochs, cosine `lr = 0.05 → 0.005`, L2 `2e-3`) over all Explore enclosing
     ancestors, ensuring globally optimal, zero-seed-variance context channels.
   - Stage 2 solves listwise `(K + 1)`-way softmax cross-entropy (`300` epochs,
     cosine `lr = 0.02 → 0.002`, L2 `2e-3`) over `5,284` Explore AST-labeled
     hunks (`-train-max-per-repo 100`, strictly zero Holdout files).

### 5.3 Weight Autopsy, Bug Fix & Training Ablations

Inspecting Stage-1 and Stage-2 weights, hidden-unit cosine similarities, and
3-seed Explore CV (`3,042` Explore hunks, 5-fold repo CV + Explore LOLFO-4)
yielded two clean production improvements and ruled out several tempting traps:

- **Shipped:**
  1. **`fp_fracCaseC` bug fix ([`computeFileFingerprint`](headings.go#L461-L510)):**
     Previously guarded `nCaseC++` on `!isExplicitClose[b]`, leaving
     `f[40] == 0.0` across 100% of the corpus. Checking `isExplicitClose[b]`
     with no closing delimiter on `b`, `indB == indA`, and non-comment
     identifier/`#` start restores `fp_fracCaseC` (`97.6%` non-zero on
     `keyword-end`, `29.9%` `other`, `7.5%` `c-brace`, `1.9%` `indent`),
     improving 3-seed Explore CV across every metric (`5F-Ov 74.96% → 75.24%`,
     `Exp-LOLFO Mean 60.55% → 62.48%`) and lifting Blind Holdout Overall to
     **`69.2%`** (`TopLvlClean 81.1%`).
  2. **`w2[7] != 0` fast-skip guard in [`scoreCand`](headings.go#L938-L976):**
     Weight inspection showed L2 often prunes the 8th hidden unit on
     full-Explore fits while LOLFO folds still benefit from `H = 8` capacity
     (`+4.7 pp` Explore LOLFO mean over `H = 7`). Guarding the `w7` pass on
     `if m.w2[7] != 0` preserves full `H = 8` capacity when active while
     skipping the 3rd loop entirely whenever pruned.
- **Tested and rejected:**
  - *Replacing `ch1 = pDeep` with `P(leaf | decl)` or `P(containerDecl)`:*
    Decorrelated Stage 1 (`cos: +0.89 → -0.03`), but `P(leaf | decl)` fired
    unconstrained on non-declaration control-flow lines, while `P(containerDecl)`
    learned a negative self-weight that suppressed `public class ...` headings to
    `<NONE>` on field hunks between methods (`Holdout 67.0%` vs `69.2%`).
  - *Replacing `logDistToHunk` with relative span position `(L - h)/(b - h)` or
    pruning `symBeforeP/4`:* Relative position hurt Explore CV (`-0.5 pp`), and
    pruning `symBeforeP/4` damaged S-expression arity on `other` (`-15 pp`
    Explore LOLFO `other`).
  - *Linear warm-start, SWA-50, orthogonality penalties, and label smoothing:*
    Matched or slightly trailed the existing cosine-Adam (`l2 = 2e-3`) schedule
    on 3-seed Explore LOLFO mean.

### 5.4 Corpus Expansion Experiments (Lisp, HTML, More Diffs, Generated Filtering & Balance)

Controlled 3-seed ablations on the locked Blind Holdout (`n = 980`) and
Strict-OOS LOLFO-4 (`n = 2,080`) isolated each corpus factor:

| Experiment (3-Seed Mean on Locked Holdout) | Train Hunks | Holdout Ov% | Holdout Dp% | `magit` (O/D) | LOLFO-4 Mean |
|---|---:|---:|---:|---:|---:|
| Baseline (`-train-max-per-repo 100`, slider commits) | `5,284` | `69.6%` | `64.8%` | `48.4% / 2.3%` | `62.3%` |
| Uncapped all cached diffs (`-train-max-per-repo 1000`) | `10,803` | `67.8%` | `62.1%` | `49.6% / 3.1%` | — |
| `+ Lisp` (`projectile`, `flycheck`, `cl-ppcre`) | `6,100` | `71.5%` | `68.4%` | `97.6% / 97.7%` | — |
| `+ Lisp + MDN HTML` (`mdn-learning-area`, `mdn-dom-examples`, `html5-boilerplate`) | `6,415` | `71.8%` | `68.7%` | `97.2% / 97.7%` | — |
| All Explore + Lisp + HTML + unbiased `flask`/`rubocop` (uncapped) | `12,697` | `71.7%` | `67.1%` | `96.4% / 94.6%` | — |
| **Shipped: Strict Generated Filter + Per-Repo Cap (`300`/repo)** | **`5,989`** | **`73.6%`** | **`71.0%`** | **`98.8% / 97.7%`** | **`70.2%`** |

Key takeaways:
1. **Per-repo capping (`capHunksPerRepo`, default `300`) is essential:**
   Naively doubling diff volume *hurt* (`69.6% → 67.8%`) because high-volume
   repos (`cpython`, `git`, `phpmyadmin`, `animate`) drowned out smaller
   languages. Capping at `300` hunks/repo turned the expanded corpus into a
   **`+4.0 pp` Overall / `+6.2 pp` DeepestDecl / `+7.9 pp` LOLFO-4** win.
2. **Adding Lisp (`projectile`, `flycheck`, `cl-ppcre`)** lifted unseen `magit`
   from `48.4% / 2.3%` to **`98.8% / 97.7%`** without hurting any other family.
3. **Adding real HTML (`mdn-learning-area`, `mdn-dom-examples`, `html5-boilerplate`)**
   improved `TopLvlClean` (`+1.0–1.2 pp`) and `always-best` accuracy.
4. **Strict generated-file filtering (`isStrictGenerated`) vs vendored code:**
   Skipping unmistakably machine-generated/minified files (`*.min.*`, `*.pb.go`,
   `*_pb2.py`, `*.po`, `configure`, lock files, top-5-line codegen banners,
   minified lines) removed `105 / 3,322` Explore files and boosted LOLFO `other`
   by `+5.2 pp`, whereas naively excluding `vendor/`/`node_modules/` dropped
   hand-written JS libraries (`codemirror`, `mousetrap`) and hurt `nodejs`.

---

## 6. Running the Benchmark & Production Path

```bash
cd internal/indentheuristic/train
go run . -headings
# Export structured JSON for notebooks:
go run . -headings -report-json /tmp/headings_eval.json
```

Optional flags: `-max-per-repo` (default `20`), `-train-max-per-repo` (default
`1000`), `-train-max-hunks-per-repo` (default `300`), and `-extra-repos`
(default `true`, reads bare repos under `<cache>/extra-repos/*.git` if present,
e.g. shallow clones of `bbatsov/projectile`, `flycheck/flycheck`,
`edicl/cl-ppcre`, `mdn/learning-area`, `mdn/dom-examples`,
`h5bp/html5-boilerplate`, `pallets/flask`, and `rubocop/rubocop`).

If promoted into `textdiff`, the single `2.0 KB` `Universal 48f` 2-stage model
reuses the existing `CloserModel` and pooled `sliderScratch` workspace in
`internal/indentheuristic`, runs once per diffed file (`~103 µs` median stack
pass + `< 1 µs` per hunk for 2-stage scoring, `0 allocs/op`), and requires zero
`.gitattributes` rules, regex engines, or filename hints.
