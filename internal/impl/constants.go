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

package impl

import "math"

// minCostLimit is a lower bound for the TOO_EXPENSIVE heuristic. That is the
// heuristic is only applied when the cost exceeds this number (large files with
// a lot of differences).
const minCostLimit = 4096

// Constants for GOOD_DIAGONAL heuristic (myersFunc only). myersInt omits
// GOOD_DIAGONAL because Bit-LCS already handles high-edit blocks and keeping
// both heuristics complicates calibration between Myers/Wu and Bit-LCS.
const (
	// Minimal length of a diagonal for it to be considered.
	goodDiagMinLen = 20

	// The Heuristic is only applied if the cost exceeds this number.
	goodDiagCostLimit = 256

	// Magic number for diagonal selection.
	goodDiagMagic = 4
)

// Constants for ANCHORING heuristic.
const (
	// Minimum length for enabling the anchoring heuristic.
	anchoringHeuristicMinInputLen = 5_000
)

// Constants for exact linear-space Bidirectional Myers-Wu O((|N-M|+P)*P).
const (
	// wuNegInf and wuPosInf are sentinels safe from underflow/overflow when
	// adding ±1 or subtracting diagonal offsets.
	wuNegInf = math.MinInt / 4
	wuPosInf = math.MaxInt / 4
)

// Constants for exact linear-space Bit-Parallel LCS fallback (myersInt only).
const (
	// bitLCSMinSide is the minimum length of the shorter side before
	// dispatching from Myers/Wu to bit-parallel LCS.
	bitLCSMinSide = 64

	// bitLCSChildMinSide and bitLCSChildMinP are the lower bounds for keeping a
	// Hirschberg child in bit-parallel LCS (where idMap is already allocated
	// and exact p is known, so 1-word Bit-LCS beats quadratic Myers/Wu).
	bitLCSChildMinSide = 32
	bitLCSChildMinP    = 16

	// bitLCSMinCost is the minimum Myers d before checking the unconditional
	// bit-parallel LCS crossover.
	bitLCSMinCost = 128

	// bitLCSMinP is the minimum Bidi Wu iteration q (P >= 2q) for the
	// unconditional online fallback check; bitLCSProjMinQ / bitLCSProjMinD
	// are the minimum projected costs for early front-progress handoff.
	bitLCSMinP     = 32
	bitLCSProjMinQ = 64
	bitLCSProjMinD = 256

	// bitLCSMyersFactor, bitLCSWorkFactor, bitLCSProjFactor,
	// bitLCSProjMyersFactor, bitLCSDefaultAreaFactor, and bitLCSChildFactor
	// calibrate the O(D^2) / O(P*(Delta+P)) vs O(NM/64) crossovers (empirically
	// Wu costs ~10 ns * q*(Delta+q), Myers ~4.5 ns * d^2, and upper-banded
	// Bit-LCS ~0.014 ns * N*M, giving break-evens ~714*q*(Delta+q) == N*M and
	// ~320*d^2 == N*M):
	//   - bitLCSProjFactor (1024) / bitLCSProjMyersFactor (512): early handoff
	//     when front coverage projects total Wu/Myers cost >= Bit-LCS cost.
	//   - bitLCSWorkFactor (4096) / bitLCSMyersFactor (2048): unconditional
	//     online safety nets when spent work reaches ~18% of Bit-LCS cost.
	//   - bitLCSDefaultAreaFactor (256): in Default mode, TOO_EXPENSIVE caps
	//     Myers/Wu work at O(costLimit^2), so Bit-LCS is enabled only when
	//     N*M <= costLimit^2 * bitLCSDefaultAreaFactor (Bit-LCS cheaper than
	//     hitting TOO_EXPENSIVE).
	//   - bitLCSChildFactor (2048): offline exact-P routing in Hirschberg
	//     children where exact pBound makes upper-banded Bit-LCS ~2x faster.
	bitLCSMyersFactor       = 2048
	bitLCSWorkFactor        = 4096
	bitLCSProjFactor        = 1024
	bitLCSProjMyersFactor   = 512
	bitLCSDefaultAreaFactor = 256
	bitLCSChildFactor       = 2048

	// bitLCSMaxWords caps the Pe table size at 2M uint64s (16 MiB).
	bitLCSMaxWords = 2 << 20
)
