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

// Package impl implements the core diff pipeline shared by [znkr.io/diff] and
// [znkr.io/diff/textdiff].
//
// # End-to-End Pipeline Overview
//
// Comparing two inputs x and y proceeds as a six-stage funnel so unchanged
// regions are eliminated as early as possible and only changed regions reach
// the dynamic-programming solvers:
//
//	Raw inputs (x, y)
//	  │
//	  ├─► Stage 1: Prefix/suffix trimming & coarse interior block skipping
//	  │
//	  ├─► Stage 2: Active-block scheduling & trivial / 1-element shortcuts
//	  │
//	  ├─► Stage 3: Dense integer-ID preprocessing & 1-sided elimination
//	  │
//	  ├─► Stage 4: Fine-grained Patience anchoring on large active blocks
//	  │
//	  ├─► Stage 5: Adaptive three-solver cascade on each active block
//	  │            (Myers O(ND) <-> Bidirectional Wu O((Delta+P)P) -> Bit-LCS O(NM/64))
//	  │
//	  └─► Stage 6: Result bitvectors, optional indent heuristic & formatting
//
// Stage 1 (Coarse Filtering): The biggest performance improvements always come
// from doing less work by reducing the problem size. The simplest way to do
// that is to strip common prefixes and suffixes. That works well for changes
// isolated in a central region, but it can leave large identical regions in
// non-isolated changes. This is quite a common occurrence, e.g. when a new
// import or include is needed for an otherwise tiny change. In Default mode,
// this problem is solved by identifying large unchanged interior blocks using a
// simple search algorithm.
//
// Stage 2 (Block Scheduling & O(N) Shortcuts): The unmatched gaps between
// unchanged blocks become active sub-blocks. When multiple active blocks have
// enough combined work, they are split across two workers and merged into the
// result . Empty sides, 1x1 blocks, and 1xK / Kx1 blocks resolve directly in
// O(1) or O(K) without building a hash table.
//
// Stage 3 (Dense Integer-ID Preprocessing): For comparable and hashable inputs,
// elements appearing on both sides are mapped to dense integer IDs while
// elements unique to one side are marked changed immediately and excluded from
// the reduced sequences.
//
// Inputs compared only through a custom equality predicate skip Stages 3 and 4
// and run Stage 5 directly on the original slices.
//
// Stage 4 (Fine-Grained Patience Anchoring): In Default mode on large
// preprocessed blocks containing 1:1 unique elements, the pipeline first checks
// for a pure subsequence, then finds the longest non-crossing chain of unique
// anchors in O(A log A), expands each anchor maximally, and inverts the chain
// into smaller active sub-blocks. A geometric gate rejects anchor splits whose
// diagonal excursion exceeds the edits saved. Stage 1 handles large unchanged
// regions (including duplicated blocks without unique anchors), while Stage 4
// subdivides dense remaining edits down to single-element islands.
//
// Stage 5 (Adaptive Solver Cascade): Each remaining active block is solved by
// dynamically selecting among three exact linear-space algorithms (plus
// TOO_EXPENSIVE in Default mode, and GOOD_DIAGONAL only for custom-equality
// diffs where Bit-LCS is unavailable; integer diffs omit GOOD_DIAGONAL so
// Myers/Wu and Bit-LCS handoff thresholds remain independent):
//   - Symmetric Myers: used when the two sides have nearly equal length.
//   - Potential-Guided Bidirectional Myers-Wu: used when lengths are skewed,
//     eliminating Myers' O(Delta^2) work to run in O((Delta + P) * P) time.
//   - Upper-Banded Bit-Parallel LCS: when online front-progress and work
//     checks detect high edit density P on integer diffs, the subproblem is
//     handed to a 64-wide bit-parallel LCS solver in O(NM/64) time,
//     routing low-P child subproblems back to Myers/Wu.
//
// Stage 6 (Result Bitvectors & Output Materialization): Every stage records
// deletions and insertions as 1-bits in a pair of bitvectors. In textdiff, if
// the indent heuristic is enabled, ambiguous edit groups are shifted across
// matching neighbor lines to align hunk boundaries with blank lines and
// indentation without changing edit count. Finally, the bitvectors are scanned
// to emit Edit slices, Hunk slices, or Unified diff text, lazily materializing
// only the needed context line offsets.
//
// # Myers' Algorithm
//
// The implementation in this package uses the linear space variant described in
// section 4.2. In addition, the TOO_EXPENSIVE heuristic by Paul Eggert is used
// to limit the amount of time spent for large files with many differences.
//
// Without heuristics, the runtime of Myers' algorithm is O(ND) where N is the
// sum of the lengths of both inputs and D is the number of differences. The
// TOO_EXPENSIVE heuristic reduces worst-case time complexity to O(N^1.5 log N)
// at the cost of potentially non-minimal diffs.
//
// The algorithm is a graph search on the graph modelling all possible edits
// that transform x to y. For simplicity, let's say that T is the []byte
// representation of string and the inputs are x = "ABCABBA" and y = "CBABAC".
// Then we can represent all possible edits from x to y with the graph:
//
//	(0,0)  A   B   C   A   B   B   A
//	     ┌───┬───┬───┬───┬───┬───┬───┐ 0
//	   C │   │   │ ╲ │   │   │   │   │
//	     ├───┼───┼───┼───┼───┼───┼───┤ 1
//	   B │   │ ╲ │   │   │ ╲ │ ╲ │   │
//	     ├───┼───┼───┼───┼───┼───┼───┤ 2
//	   A │ ╲ │   │   │ ╲ │   │   │ ╲ │
//	     ├───┼───┼───┼───┼───┼───┼───┤ 3
//	   B │   │ ╲ │   │   │ ╲ │ ╲ │   │
//	     ├───┼───┼───┼───┼───┼───┼───┤ 4
//	   A │ ╲ │   │   │ ╲ │   │   │ ╲ │
//	     ├───┼───┼───┼───┼───┼───┼───┤ 5
//	   C │   │   │ ╲ │   │   │   │   │
//	     └───┴───┴───┴───┴───┴───┴───┘ 6
//	     0   1   2   3   4   5   6   7 (7,6)
//
// Every vertex (s, t) represents transforming the prefix x[:s] into y[:t]. The
// top left (0, 0) is the empty prefix and the bottom right (7, 6) is the full
// transformation from x to y.
//
// Every edge represents an edit. A step to the right represents a deletion of
// an element (e.g. moving from (0,0) to (1,0) deletes the first "A") and a step
// down represents an insertion (e.g. moving from (0,0) to (0,1) inserts a "C").
// When both elements are identical, we also have diagonal edges representing a
// match.
//
// The idea behind Myers' algorithm is to find an optimal diff (fewest
// insertions and deletions) by finding a minimum-cost path from the top left
// (i.e. x) to the bottom right (i.e. y) where horizontal and vertical edges
// have a cost of 1 and diagonal edges have a cost of 0.
//
// Myers found a greedy algorithm with O((N+M)D) time complexity and O(D)
// working memory (N = len(x), M = len(y)). I am going to try to outline the
// relevant parts of the paper here without proofs, because they are important
// to understand the code below.
//
// First some nomenclature: s and t are the horizontal and vertical coordinates,
// and k = s - t is the diagonal index. The k = 0 diagonal starts at (0, 0).
//
// Let a D-path be a path that has exactly D non-diagonal edges. A 0-path
// consists of only diagonal edges. By induction, it follows that a D-path must
// consists of a (D-1)-path plus a non-diagonal edge plus a possible empty
// sequence of diagonal edges (the paper calls a possible empty sequence of
// diagonal edges a snake, but I found this confusing and will not use that
// terminology here).
//
// Lemma 1: A D-path must end on diagonal k in {-D, -D+2, ..., D-2, D}.
//
// Corollary 1: A D-path ends on odd diagonals when D is odd and on even
// diagonals when D is even.
//
// A D-path is furthest reaching in diagonal k if and only if it is one of the
// D-paths ending on diagonal k whose end point has the greatest possible row
// (column) number of all such paths.
//
// Lemma 2: A furthest reaching 0-path ends at (s, s), where s = min{ i >= 0 | i
// == N or i == M or x[i] != y[i] }. A furthest reaching D-path on diagonal k
// can without loss of generality be decomposed into a furthest reaching
// (D-1)-path on diagonal k-1, followed by a horizontal edge, followed by the
// longest possible sequence of diagonal edges or it may be decomposed into a
// furthest reaching (D-1)-path on diagonal k+1, followed by a vertical edge,
// followed by the longest possible sequence of diagonal edges.
//
// The lemma provides us with a greedy algorithm to compute an optimal path.
// Unfortunately, a naive implementation of this algorithm has quadratic memory
// requirements. Fortunately, the algorithm can be refined to use linear memory
// requirements.
//
// Lemma 3: There is a D-path from (0,0) to (N,M) if and only if there is a
// ⌈D/2⌉-path from (0,0) to some point (s,t) and a ⌊D/2⌋-path from some point
// (s',t') to (N,M) such that:
//
//   - (feasibility)  s'+t' >= ⌈D/2⌉ and s+t <= N+M-⌊D/2⌋, and
//   - (overlap)      s-t = s'-t' and s >= s'
//
// Moreover, both D/2-paths are contained within D-paths from (0,0) to (N,M).
//
// References:
//
// Myers, E.W. An O(ND) difference algorithm and its variations. Algorithmica 1,
// 251-266 (1986). https://doi.org/10.1007/BF01840446
//
// The algorithm was independently discovered by Esko Ukkonen:
//
// Ukkonen, E. Algorithms for approximate string matching. Information and
// Control, Volume 64, Issues 1-3, 100-118 (1985).
// https://doi.org/10.1016/S0019-9958(85)80046-2
//
// # Bidirectional Myers-Wu Algorithm
//
// When the two inputs differ in length, Myers' symmetric search expands
// diagonals in both directions even though every path from (0,0) to (N,M) must
// make at least Delta = |N - M| edits in the longer side. Writing D = Delta +
// 2P, where P = min(N, M) - LCS is the number of edits in the shorter side,
// symmetric Myers evaluates O((Delta + 2P)^2) frontier cells and takes O((N +
// M) * (Delta + 2P)) worst-case time, which is quadratic in Delta even when P =
// 0. Wu, Manber, Myers, and Miller (1990) reduce this to O((Delta + P + 1) * (P
// + 1)) frontier cells and O((N + M) * (P + 1)) worst-case time (linear when P
// = 0).
//
// To preserve linear O(N + M) working space, this package runs Wu's search
// bidirectionally using a piecewise-linear diagonal potential. Assume N >= M
// (the M > N case swaps x and y) and let Delta = N - M. In the edit graph from
// (0,0) to (N,M), diagonal k = 0 runs from (0,0) to (M,M) and diagonal k =
// Delta runs from (Delta,0) to (N,M). The band 0 <= k <= Delta is the
// parallelogram between those two diagonals, partitioning the diagonals k = s -
// t into three zones:
//
//	(0,0)           (Delta,0)     (N,0)
//	┌───────────────────┬─────────────┐
//	│╲                   ╲ k > Delta  │
//	│  ╲                   ╲          │
//	│    ╲       band        ╲        │
//	│      ╲  0 <= k <= Delta  ╲      │
//	│        ╲                   ╲    │
//	│  k < 0   ╲                   ╲  │
//	│            ╲                   ╲│
//	└─────────────┴───────────────────┘
//	(0,M)       (M,M)             (N,M)
//
// Every path from (0,0) to (N,M) enters the band at (0,0) and exits at (N,M),
// crossing all Delta diagonals with horizontal steps (deletions from x). Inside
// the band, horizontal steps advance toward k = Delta at cost 0 and vertical
// steps move away at cost 2; outside the band (k < 0 and k > Delta), every edit
// costs 1 as in Myers' algorithm.
//
// Define the doubled potential 2*Phi(k):
//
//	2*Phi(k) = k           for k < 0
//	2*Phi(k) = 0           for 0 <= k <= Delta
//	2*Phi(k) = k - Delta   for k > Delta
//
// For a forward path from (0,0) to diagonal k with i_f vertical steps
// (insertions) and a backward path from diagonal k to (N,M) with i_b vertical
// steps, define their doubled reduced costs:
//
//	c_f = 2*i_f + 2*Phi(k)
//	c_b = 2*i_b - 2*Phi(k)
//
// Both c_f and c_b are non-negative integers: reaching diagonal k < 0 from
// (0,0) takes at least -k vertical steps, and reaching diagonal k > Delta
// backward from (N,M) takes at least k - Delta vertical steps.
//
// Inside the band [0, Delta], 2*Phi(k) = 0, so a horizontal step increases c_f
// (or c_b) by 0 and a vertical step increases it by 2. Sweeping k from 0 to
// Delta in increasing order propagates all forward horizontal steps across the
// band at fixed even c_f; sweeping k from Delta down to 0 does the same for the
// backward search.
//
// Outside [0, Delta], every horizontal or vertical step increases c_f (and c_b)
// by 1 and flips the parity of k. Odd passes (c = 2q - 1) therefore touch only
// odd-offset outer diagonals, while even passes (c = 2q) touch even-offset
// outer diagonals and the entire band.
//
// When a forward path and a backward path meet on any diagonal k, the potential
// cancels:
//
//	c_f + c_b = (2*i_f + 2*Phi(k)) + (2*i_b - 2*Phi(k)) = 2*(i_f + i_b) = 2*P
//
// The base pass (c_f = 0, c_b = 0) initializes the band. If the forward pass
// reaches (N,M), then P = 0 (y is a subsequence of x) and the edits are marked
// directly in O(N) time. Each subsequent iteration q >= 1 runs four passes in
// lockstep:
//
//  1. Odd forward (c_f = 2q - 1): outer diagonals only; no overlap check
//     because the backward frontier holds even-parity outer diagonals (2q - 2).
//  2. Odd backward (c_b = 2q - 1): outer diagonals; checks overlap against
//     c_f = 2q - 1, detecting P = 2q - 1.
//  3. Even forward (c_f = 2q): outer diagonals and band; checks overlap against
//     c_b = 2q - 2 inside the band, detecting P = 2q - 1 (any path visiting an
//     even-offset outer diagonal at (c_f, c_b) = (2q, 2q - 2) entered it via a
//     +1 step from an odd-offset outer neighbor at (2q - 1, 2q - 1), which was
//     caught in pass 2).
//  4. Even backward (c_b = 2q): outer diagonals and band; checks overlap
//     against c_f = 2q, detecting P = 2q.
//
// Because passes advance in non-decreasing order of c_f + c_b, the first
// overlap found lies on a minimal-edit path (D = Delta + 2P).
//
// Reference:
//
// Wu, S., Manber, U., Myers, G., Miller, W. An O(NP) sequence comparison
// algorithm. Information Processing Letters 35(6), 317-323 (1990).
// https://doi.org/10.1016/0020-0190(90)90035-V
//
// # Bit-Parallel LCS Algorithm
//
// When two integer-ID sequences have a large edit distance (D close to N + M),
// both Myers' O((N + M) * D) search and Wu's O((N + M) * (P + 1)) search
// degrade toward quadratic O(N * M) scalar work. For comparable inputs mapped
// to dense integer IDs, this package falls back to an exact, linear-space
// bit-parallel Longest Common Subsequence (LCS) algorithm that computes 64
// dynamic-programming cells per machine word in O(N * M / 64) time using
// Hirschberg's divide-and-conquer scheme.
//
// Assume N <= M (the N > M case swaps x and y). Instead of storing the full
// table L[j][i] = LCS(x[:i], y[:j]), the algorithm stores only the differences
// along x in an inverted bit-vector S of length N, packed into W = ceil(N / 64)
// 64-bit words:
//
//	bit i of S is 1  iff  L[j][i+1] == L[j][i]      (flat step)
//	bit i of S is 0  iff  L[j][i+1] == L[j][i] + 1  (LCS increases by 1)
//
// Initially (j = 0), L[0][i] = 0 for all i, so every bit of S is 1. For each
// symbol e in x, precompute its match bitmask Pe[e] where bit i is 1 iff x[i]
// == e. Advancing S by one element y[j] = e applies the Crochemore/Hyyrö
// recurrence:
//
//	u = S & Pe[e]
//	S' = (S + u) | (S ^ u)
//
// Each 1-bit in u marks a position i where x[i] == e and L[j][i+1] == L[j][i],
// so matching x[i] with y[j] raises L[j+1][i+1] by 1. Adding u to S clears that
// bit from 1 to 0 and carries through any run of consecutive 1-bits until the
// next 0-bit (where L already stepped up), setting that 0-bit to 1 and stopping
// the carry. ORing with (S ^ u) restores every 1-bit in S that did not match.
// Multi-word addition propagates carries across 64-bit word boundaries.
//
// Running the recurrence from j = 0 to M keeps only one row S in O(N) space,
// which yields the length LCS(x, y) (the number of 0-bits in S) but not the
// alignment itself. To recover the edits in linear space, Hirschberg's
// divide-and-conquer algorithm (1975) finds a Hirschberg split (i*, m) on an
// optimal alignment.
//
// Fix the midpoint m = M / 2 of y. Every LCS of (x, y) crosses row m at some
// column i in [0, N], splitting into a prefix LCS on (x[:i], y[:m]) and a
// suffix LCS on (x[i:], y[m:]):
//
//	LCS(x, y) = max_{0 <= i <= N} ( LCS(x[:i], y[:m]) + LCS(x[i:], y[m:]) )
//
// Running the bit-parallel recurrence forward on (x, y[:m]) produces S_fwd,
// where the count of 0-bits in S_fwd[:i] equals LCS(x[:i], y[:m]). Running the
// recurrence backward on reversed (x, y[m:]) produces S_bwd, where the count of
// 0-bits in S_bwd[:N-i] equals LCS(x[i:], y[m:]). Scanning i in [0, N] finds a
// split column i* maximizing that sum (breaking ties closest to N / 2 for
// balanced recursion). The Hirschberg split (i*, m) divides the problem into
// two independent subproblems (x[:i*], y[:m]) and (x[i*:], y[m:]) with known
// exact LCS lengths, which recurse until a terminal case (empty side, LCS = 0,
// or one side is a subsequence of the other) marks the edits directly. Because
// each level halves M while the child widths sum to N, total work across all
// levels forms a geometric series bounded by 2 * (N * M / 64), preserving O(N *
// M / 64) time in linear O(N + M) space.
//
// Two bounds prune the bit-vector scan without losing exactness. First, if B >=
// N - LCS(x, y) is an upper bound on the number of unmatched elements in x,
// then at step j of the forward scan no optimal alignment can match x[i] with
// y[j] for i > j + B: at most j elements of x[:i] can match y[:j], leaving at
// least i - j > B elements of x unmatched. Words past bit j + B stay all 1-bits
// and are skipped. At the root, the longest increasing subsequence of unique
// common symbols provides a sound lower bound on LCS(x, y); on recursive calls,
// the parent passes exact B = min(N, M) - LCS.
//
// Second, once a contiguous prefix of bits 0..k-1 of S is all 0 (L[j][i] = i
// for all i <= k), no earlier 1-bit exists to carry into those words and S &
// Pe[e] is 0 there. Leading all-zero words therefore stay 0 for all remaining
// steps and are skipped.
//
// Symbols that occur once in x need no W-word row in Pe: a single word update
// plus carry propagation suffices. Multi-occurrence symbols restrict updates to
// their active span of non-zero words in Pe, and consecutive symbols with
// overlapping spans are processed together in one pass over S. On large inputs,
// the forward and backward scans (and top-level recursive halves) run
// concurrently across two cores. When the dense Pe table would exceed a fixed
// memory cap on huge high-cardinality inputs, the recurrence runs in 64-element
// strips of x instead, keeping working space linear in the input size while
// preserving upper-band pruning and two-core parallelism.
//
// References:
//
// Hirschberg, D.S. A linear space algorithm for computing maximal common
// subsequences. Communications of the ACM 18(6), 341-343 (1975).
// https://doi.org/10.1145/360825.360861
//
// Myers, G. A fast bit-vector algorithm for approximate string matching based
// on dynamic programming. Journal of the ACM 46(3), 395-415 (1999).
// https://doi.org/10.1145/316542.316550
//
// Crochemore, M., Iliopoulos, C.S., Pinzon, Y.J., Reid, J.F. A fast and
// practical bit-vector algorithm for the Longest Common Subsequence problem.
// Information Processing Letters 80(6), 279-285 (2001).
// https://doi.org/10.1016/S0020-0190(01)00182-X
//
// Hyyrö, H. Bit-parallel LCS-length computation revisited. Proc. 15th
// Australasian Workshop on Combinatorial Algorithms (AWOCA 2004), 16-27.
//
// ## Heuristics in Default Mode
//
// BLOCK_SKIPPING: In non-minimal modes, large inputs with scattered local edits
// are pre-scanned for large identical interior blocks (both byte-level in
// internal/lines and slice-level in internal/blockmatch) and split into smaller
// active regions before hashing or running Myers. See "Interior Unchanged-Block
// Skipping" below.
//
// ANCHORING: Within active blocks exceeding totalDiag > 5,000, the diff is
// anchored around elements that are provably 1:1 correspondences (countAnchor)
// via Szymanski LIS ([splitAtAnchors]), subdividing the block into smaller
// active blocks before running Myers/Wu/Bit-LCS.
//
// GOOD_DIAGONAL: Used by [myersFunc] (which has no anchoring or Bit-LCS). Once
// cumulative frontier work reaches goodDiagCostLimit^2, long matching runs near
// the frontier are eagerly accepted as split points instead of continuing to
// search for a globally minimal split.
//
// TOO_EXPENSIVE: A heuristic by Paul Eggert that bounds worst-case runtime on
// huge, completely rewritten regions. Once d exceeds costLimit (scaled as
// sqrt(N+M)), the search aborts and splits at the furthest-reaching frontier
// point maximizing s + t.
//
// # Interior Unchanged-Block Skipping
//
// Common prefix and suffix trimming removes matching regions at the start and
// end of the inputs, but large files often have scattered local edits with
// large unchanged blocks between them. In Default mode, both text and slice
// inputs share a four-tier window scanner to find unchanged interior blocks.
//
// The scanner probes x at adaptive strides, searches progressively wider
// windows in y around the expected offset (plus the end-aligned offset when
// input lengths differ), and expands each match within the suffix after the
// previous accepted block. A diagonal corridor gate rejects short off-corridor
// matches, and bounding each probe by the previous block's end guarantees that
// accepted blocks are ordered and non-crossing.
//
// Kept interior blocks are skipped without line splitting (represented as lazy
// gaps), hashing, or DP. Only the remaining active blocks are diffed, split
// across two workers when the active work is large.
//
// # Anchoring Heuristic (Patience Anchors)
//
// Coarse block skipping eliminates large unchanged regions (including
// duplicated sections with zero unique anchors), while fine-grained Patience
// anchoring subdivides large remaining active blocks down to single-element
// islands using 1:1 unique elements identified during preprocessing:
//
//  1. Fast-path pure subsequences in linear time.
//  2. Gather matching unique anchors in two linear passes.
//  3. Find the longest non-crossing chain of anchors via Szymanski's O(A log A)
//     binary-search LIS and maximally extend each selected anchor.
//  4. Invert the matched chain into active gaps, reject splits whose diagonal
//     skew exceeds the edits saved, and solve the remaining active blocks.
package impl
