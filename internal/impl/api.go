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

import (
	"fmt"
	"hash/maphash"

	"znkr.io/diff/internal/config"
	"znkr.io/diff/internal/lines"
	"znkr.io/diff/internal/rvecs"
)

// Diff compares the contents of x and y and returns the changes necessary to
// convert from one to the other.
func Diff[T comparable](x, y []T, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))

	smin, smax, tmin, tmax := trimBounds(x, y, 0, len(x), 0, len(y))
	if markTrivial(rx, ry, smin, smax, tmin, tmax) {
		return
	}

	// Preprocess x and y to reduce the problem size and to work with integer
	// IDs instead of Ts. This is only possible for comparable types, because
	// assigning IDs hashes and compares Ts.
	p := preprocess(rx, ry, smin, smax, tmin, tmax, x, y)
	diffInt(rx, ry, &p, cfg)
	p.release()
	return rx, ry
}

// DiffLines compares the lines of x and y and returns the changes necessary to
// convert from one to the other. prefix and suffix are the number of lines in
// the longest common prefix and suffix of x and y, as returned by
// [lines.SplitPair]; DiffLines doesn't compare them.
func DiffLines(x, y *lines.Lines, prefix, suffix int, cfg config.Config) (rx, ry rvecs.Vec) {
	n, m := x.Len(), y.Len()
	rx, ry = rvecs.Make(n, m)

	smin, smax, tmin, tmax := prefix, n-suffix, prefix, m-suffix
	if markTrivial(rx, ry, smin, smax, tmin, tmax) {
		return
	}

	p := preprocessLines(rx, ry, smin, smax, tmin, tmax, x, y)
	diffInt(rx, ry, &p, cfg)
	p.release()
	return rx, ry
}

// DiffFunc compares the contents of x and y and returns the changes necessary
// to convert from one to the other.
//
// Note that this function has generally worse performance than [Diff] for diffs
// with many changes.
func DiffFunc[T any](x, y []T, eq func(a, b T) bool, cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))
	var s solverFunc[T]
	s.init(x, y, rx, ry)
	s.solve(0, len(x), 0, len(y), cfg.Mode == config.ModeMinimal, eq)
	s.release()
	return rx, ry
}

// DiffHash compares the contents of x and y with h and returns the changes
// necessary to convert from one to the other.
func DiffHash[T any](x, y []T, h maphash.Hasher[T], cfg config.Config) (rx, ry rvecs.Vec) {
	rx, ry = rvecs.Make(len(x), len(y))

	smin, smax, tmin, tmax := trimBoundsEq(x, y, 0, len(x), 0, len(y), h.Equal)
	if markTrivial(rx, ry, smin, smax, tmin, tmax) {
		return
	}

	p := preprocessHash(rx, ry, smin, smax, tmin, tmax, x, y, h)
	diffInt(rx, ry, &p, cfg)
	p.release()
	return rx, ry
}

// diffInt computes the diff of the preprocessed inputs in p in the mode given by
// cfg and records the result in rx and ry.
func diffInt(rx, ry rvecs.Vec, p *preprocessed, cfg config.Config) {
	smin, smax, tmin, tmax := trimBounds(p.x0, p.y0, 0, len(p.x0), 0, len(p.y0))
	if markTrivialIndexed(rx, ry, p.xidx, p.yidx, smin, smax, tmin, tmax) {
		return
	}
	switch cfg.Mode {
	case config.ModeMinimal:
		diffMinimal(rx, ry, smin, smax, tmin, tmax, p.x0, p.y0, p.xidx, p.yidx)

	case config.ModeDefault:
		diffDefault(rx, ry, smin, smax, tmin, tmax, p.x0, p.y0, p.xidx, p.yidx, p.counts, p.nanchors, cfg.ForceAnchoringHeuristic)

	case config.ModeFast:
		diffFast(rx, ry, smin, smax, tmin, tmax, p.x0, p.y0, p.xidx, p.yidx, p.counts, p.nanchors)

	default:
		panic(fmt.Sprintf("unknown mode: %v", cfg.Mode))
	}
}

func diffMinimal(rx, ry rvecs.Vec, smin0, smax0, tmin0, tmax0 int, x0, y0 []int, xidx, yidx []int) {
	var s solverInt
	s.init(x0, y0, xidx, yidx, rx, ry, (smax0-smin0)+(tmax0-tmin0))
	s.solveTrimmed(smin0, smax0, tmin0, tmax0, true)
	s.release()
}

func diffDefault(rx, ry rvecs.Vec, smin0, smax0, tmin0, tmax0 int, x0, y0 []int, xidx, yidx []int, counts []int, nanchors int, forceAnchoring bool) {
	totalDiag := (smax0 - smin0) + (tmax0 - tmin0)
	var s solverInt
	s.init(x0, y0, xidx, yidx, rx, ry, totalDiag)
	defer s.release()

	// Heuristic (ANCHORING): If the input is too large and we have found
	// anchors, use the anchoring heuristic. This provides a significant
	// performance boost and provides more optimal results than the other
	// heuristics.
	anchoring := nanchors > 0 && totalDiag > anchoringHeuristicMinInputLen
	if anchoring || forceAnchoring {
		segments := segments(smin0, smax0, tmin0, tmax0, nanchors, counts, x0, y0)
		done := segments[0]
		for _, anchor := range segments[1:] {
			if anchor.s < done.s {
				// Already handled scanning forward from earlier match.
				continue
			}

			start := anchor
			for start.s > done.s && start.t > done.t && x0[start.s-1] == y0[start.t-1] {
				start.s--
				start.t--
			}
			end := anchor
			for end.s < smax0 && end.t < tmax0 && x0[end.s] == y0[end.t] {
				end.s++
				end.t++
			}

			s.solve(done.s, start.s, done.t, start.t, false)

			if end.s >= smax0 && end.t >= tmax0 {
				break
			}

			done = end
		}
	} else {
		s.solveTrimmed(smin0, smax0, tmin0, tmax0, false)
	}
}

func diffFast(rx, ry rvecs.Vec, smin0, smax0, tmin0, tmax0 int, x0, y0 []int, xidx, yidx []int, counts []int, nanchors int) {
	// Fast mode uses patience diff.
	segments := segments(smin0, smax0, tmin0, tmax0, nanchors, counts, x0, y0)
	done := segments[0]
	for _, anchor := range segments[1:] {
		if anchor.s < done.s {
			// Already handled scanning forward from earlier match.
			continue
		}

		start := anchor
		for start.s > done.s && start.t > done.t && x0[start.s-1] == y0[start.t-1] {
			start.s--
			start.t--
		}
		end := anchor
		for end.s < smax0 && end.t < tmax0 && x0[end.s] == y0[end.t] {
			end.s++
			end.t++
		}

		rx.SetSorted(xidx[done.s:start.s])
		ry.SetSorted(yidx[done.t:start.t])

		if end.s >= smax0 && end.t >= tmax0 {
			break
		}

		done = end
	}
}
