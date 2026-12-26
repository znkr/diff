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

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"

	"znkr.io/diff/internal/indentheuristic"
)

const defaultSeed = uint64(0x9e3779b97f4a7c15)

// trainCloserModel trains the 11-feature Case-C closer MLP-4 on harvested AST
// samples using unweighted binary cross-entropy and returns its quantized
// fixed-point int32 representation.
func trainCloserModel(ds closerDataset) indentheuristic.CloserModel {
	const (
		d      = indentheuristic.NumCloserFeatures
		h      = indentheuristic.CloserHidden
		epochs = 200
		lr     = 0.025
		l2     = 2e-3
		beta1  = 0.9
		beta2  = 0.999
		eps    = 1e-8
	)
	var (
		b0   float64
		wLin [d]float64
		w1   [h * d]float64
		b1   [h]float64
		w2   [h]float64
	)
	st := defaultSeed
	nextF := func() float64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return float64(st%10000)/5000.0 - 1.0
	}
	sc := math.Sqrt(2.0 / float64(d))
	for i := range w1 {
		w1[i] = 0.25 * sc * nextF()
	}
	for i := range w2 {
		w2[i] = 0.05 * nextF()
	}

	n := len(ds.feats)
	w := 1.0 / max(1.0, float64(n))
	const (
		offW1  = 1 + d
		offB1  = offW1 + h*d
		offW2  = offB1 + h
		nParam = offW2 + h
	)
	var adamM, adamV, grad [nParam]float64
	var hActs [h]float64

	for ep := 1; ep <= epochs; ep++ {
		grad = [nParam]float64{}
		for i := range n {
			fv := &ds.feats[i]
			y := ds.labels[i]
			s := b0
			for f := range d {
				s += wLin[f] * fv[f]
			}
			for u := range h {
				z := b1[u]
				off := u * d
				for f := range d {
					z += w1[off+f] * fv[f]
				}
				if z > 0 {
					hActs[u] = z
					s += w2[u] * z
				} else {
					hActs[u] = 0
				}
			}
			var p float64
			if s >= 0 {
				p = 1.0 / (1.0 + math.Exp(-s))
			} else {
				es := math.Exp(s)
				p = es / (1.0 + es)
			}
			dsVal := (p - y) * w
			grad[0] += dsVal
			for f := range d {
				grad[1+f] += dsVal * fv[f]
			}
			for u := range h {
				if hActs[u] > 0 {
					grad[offW2+u] += dsVal * hActs[u]
					dz := dsVal * w2[u]
					grad[offB1+u] += dz
					off := u * d
					for f := range d {
						grad[offW1+off+f] += dz * fv[f]
					}
				}
			}
		}
		for f := range d {
			grad[1+f] += l2 * wLin[f]
		}
		for i := range w1 {
			grad[offW1+i] += l2 * w1[i]
		}
		for i := range w2 {
			grad[offW2+i] += l2 * w2[i]
		}
		bc1 := 1.0 - math.Pow(beta1, float64(ep))
		bc2 := 1.0 - math.Pow(beta2, float64(ep))
		step := func(idx int, ptr *float64) {
			g := grad[idx]
			adamM[idx] = beta1*adamM[idx] + (1-beta1)*g
			adamV[idx] = beta2*adamV[idx] + (1-beta2)*g*g
			*ptr -= lr * (adamM[idx] / bc1) / (math.Sqrt(adamV[idx]/bc2) + eps)
		}
		step(0, &b0)
		for f := range d {
			step(1+f, &wLin[f])
		}
		for i := range w1 {
			step(offW1+i, &w1[i])
		}
		for i := range b1 {
			step(offB1+i, &b1[i])
		}
		for i := range w2 {
			step(offW2+i, &w2[i])
		}
	}

	const (
		wScale = float64(indentheuristic.WeightScale)
		fScale = float64(indentheuristic.FeatureScale)
	)
	var q indentheuristic.CloserModel
	q.B0 = int64(math.Round(b0 * wScale * wScale * fScale))
	for f := range d {
		q.W[f][0] = int32(math.Round(wLin[f] * wScale))
		for u := range h {
			q.W[f][u+1] = int32(math.Round(w1[u*d+f] * wScale))
		}
	}
	for i := range b1 {
		q.B1[i] = int32(math.Round(b1[i] * wScale * fScale))
	}
	for i := range w2 {
		q.W2[i] = int32(math.Round(w2[i] * wScale))
	}
	return q
}

type sliderCands struct {
	rec        *sliderRecord
	shifts     []int
	feats      [][indentheuristic.NumSliderFeatures]float64
	acceptable []bool
}

func extractSliderDataset(recs []sliderRecord, closerFor func(*sliderRecord) *indentheuristic.CloserModel) []sliderCands {
	out := make([]sliderCands, len(recs))
	sem := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := &recs[i]
			minCand := r.minCandidateEnd()
			maxCand := r.GroupEnd
			feats := indentheuristic.ExtractCandidateFeatures(
				r.Lines, r.WindowStart, r.FileLen,
				minCand, maxCand, r.groupLen(),
				closerFor(r),
			)
			nCand := len(feats)
			shifts := make([]int, nCand)
			acc := make([]bool, nCand)
			for j := range nCand {
				sh := minCand + j
				shifts[j] = sh
				acc[j] = r.acceptsEnd(sh)
			}
			out[i] = sliderCands{
				rec:        r,
				shifts:     shifts,
				feats:      feats,
				acceptable: acc,
			}
		}(i)
	}
	wg.Wait()
	return out
}

func trainLinearInit(train []sliderCands, l2 float64, epochs int) [indentheuristic.NumSliderFeatures]float64 {
	const (
		d     = indentheuristic.NumSliderFeatures
		lr    = 0.05
		beta1 = 0.9
		beta2 = 0.999
		eps   = 1e-8
	)
	var w, adamM, adamV, grad [d]float64
	n := float64(max(1, len(train)))
	maxK := 1
	for i := range train {
		if len(train[i].shifts) > maxK {
			maxK = len(train[i].shifts)
		}
	}
	scores := make([]float64, maxK)
	expAll := make([]float64, maxK)

	for ep := 1; ep <= epochs; ep++ {
		grad = [d]float64{}
		for i := range train {
			cf := &train[i]
			k := len(cf.shifts)
			if k <= 1 {
				continue
			}
			maxL, maxPos := math.Inf(-1), math.Inf(-1)
			hasPos := false
			for j := range k {
				s := 0.0
				for f := range d {
					s += w[f] * cf.feats[j][f]
				}
				scores[j] = s
				if -s > maxL {
					maxL = -s
				}
				if cf.acceptable[j] {
					hasPos = true
					if -s > maxPos {
						maxPos = -s
					}
				}
			}
			if !hasPos {
				continue
			}
			sumAll, sumPos := 0.0, 0.0
			for j := range k {
				ea := math.Exp(-scores[j] - maxL)
				expAll[j] = ea
				sumAll += ea
				if cf.acceptable[j] {
					sumPos += math.Exp(-scores[j] - maxPos)
				}
			}
			invAll, invPos := 1.0/sumAll, 1.0/sumPos
			for j := range k {
				pj := expAll[j] * invAll
				qj := 0.0
				if cf.acceptable[j] {
					qj = math.Exp(-scores[j]-maxPos) * invPos
				}
				ds := (qj - pj) / n
				for f := range d {
					grad[f] += ds * cf.feats[j][f]
				}
			}
		}
		bc1 := 1.0 - math.Pow(beta1, float64(ep))
		bc2 := 1.0 - math.Pow(beta2, float64(ep))
		for f := range d {
			g := grad[f] + l2*w[f]
			adamM[f] = beta1*adamM[f] + (1-beta1)*g
			adamV[f] = beta2*adamV[f] + (1-beta2)*g*g
			w[f] -= lr * (adamM[f] / bc1) / (math.Sqrt(adamV[f]/bc2) + eps)
		}
	}
	return w
}

// trainSliderModel trains the 22-feature Residual MLP-6 with listwise softmax
// cross-entropy over human-acceptable shifts and returns its quantized int32
// representation.
func trainSliderModel(train []sliderCands) indentheuristic.SliderModel {
	const (
		d      = indentheuristic.NumSliderFeatures
		h      = indentheuristic.SliderHidden
		l2     = 1e-3
		epochs = 250
		lr     = 0.01
		beta1  = 0.9
		beta2  = 0.999
		eps    = 1e-8
	)
	wLin := trainLinearInit(train, l2, 200)
	var (
		w1 [h * d]float64
		b1 [h]float64
		w2 [h]float64
	)
	st := defaultSeed
	nextF := func() float64 {
		st ^= st << 13
		st ^= st >> 7
		st ^= st << 17
		return float64(st%10000)/5000.0 - 1.0
	}
	sc1 := math.Sqrt(2.0 / float64(d))
	for i := range w1 {
		w1[i] = 0.25 * sc1 * nextF()
	}
	for i := range w2 {
		w2[i] = 0.05 * nextF()
	}

	const (
		offW1  = d
		offB1  = offW1 + h*d
		offW2  = offB1 + h
		nParam = offW2 + h
	)
	var adamM, adamV, grad [nParam]float64
	n := float64(max(1, len(train)))
	maxK := 1
	for i := range train {
		if len(train[i].shifts) > maxK {
			maxK = len(train[i].shifts)
		}
	}
	scores := make([]float64, maxK)
	expAll := make([]float64, maxK)
	hActs := make([]float64, maxK*h)

	for ep := 1; ep <= epochs; ep++ {
		grad = [nParam]float64{}
		for i := range train {
			cf := &train[i]
			k := len(cf.shifts)
			if k <= 1 {
				continue
			}
			maxL, maxPos := math.Inf(-1), math.Inf(-1)
			hasPos := false
			for j := range k {
				fv := &cf.feats[j]
				s := 0.0
				for f := range d {
					s += wLin[f] * fv[f]
				}
				hBase := j * h
				for u := range h {
					z := b1[u]
					off := u * d
					for f := range d {
						z += w1[off+f] * fv[f]
					}
					if z > 0 {
						hActs[hBase+u] = z
						s += w2[u] * z
					} else {
						hActs[hBase+u] = 0
					}
				}
				scores[j] = s
				if -s > maxL {
					maxL = -s
				}
				if cf.acceptable[j] {
					hasPos = true
					if -s > maxPos {
						maxPos = -s
					}
				}
			}
			if !hasPos {
				continue
			}
			sumAll, sumPos := 0.0, 0.0
			for j := range k {
				ea := math.Exp(-scores[j] - maxL)
				expAll[j] = ea
				sumAll += ea
				if cf.acceptable[j] {
					sumPos += math.Exp(-scores[j] - maxPos)
				}
			}
			invAll, invPos := 1.0/sumAll, 1.0/sumPos
			for j := range k {
				pj := expAll[j] * invAll
				qj := 0.0
				if cf.acceptable[j] {
					qj = math.Exp(-scores[j]-maxPos) * invPos
				}
				ds := (qj - pj) / n
				if ds == 0 {
					continue
				}
				fv := &cf.feats[j]
				hBase := j * h
				for f := range d {
					grad[f] += ds * fv[f]
				}
				for u := range h {
					if act := hActs[hBase+u]; act > 0 {
						grad[offW2+u] += ds * act
						dz := ds * w2[u]
						grad[offB1+u] += dz
						off := u * d
						for f := range d {
							grad[offW1+off+f] += dz * fv[f]
						}
					}
				}
			}
		}
		for f := range d {
			grad[f] += l2 * wLin[f]
		}
		for i := range w1 {
			grad[offW1+i] += l2 * w1[i]
		}
		for i := range w2 {
			grad[offW2+i] += l2 * w2[i]
		}
		bc1 := 1.0 - math.Pow(beta1, float64(ep))
		bc2 := 1.0 - math.Pow(beta2, float64(ep))
		step := func(idx int, ptr *float64) {
			g := grad[idx]
			adamM[idx] = beta1*adamM[idx] + (1-beta1)*g
			adamV[idx] = beta2*adamV[idx] + (1-beta2)*g*g
			*ptr -= lr * (adamM[idx] / bc1) / (math.Sqrt(adamV[idx]/bc2) + eps)
		}
		for f := range d {
			step(f, &wLin[f])
		}
		for i := range w1 {
			step(offW1+i, &w1[i])
		}
		for i := range b1 {
			step(offB1+i, &b1[i])
		}
		for i := range w2 {
			step(offW2+i, &w2[i])
		}
	}

	const (
		wScale = float64(indentheuristic.WeightScale)
		fScale = float64(indentheuristic.FeatureScale)
	)
	var q indentheuristic.SliderModel
	for f := range d {
		q.WA[f][0] = int32(math.Round(wLin[f] * wScale))
		q.WA[f][1] = int32(math.Round(w1[0*d+f] * wScale))
		q.WA[f][2] = int32(math.Round(w1[1*d+f] * wScale))
		q.WA[f][3] = int32(math.Round(w1[2*d+f] * wScale))
		q.WB[f][0] = int32(math.Round(w1[3*d+f] * wScale))
		q.WB[f][1] = int32(math.Round(w1[4*d+f] * wScale))
		q.WB[f][2] = int32(math.Round(w1[5*d+f] * wScale))
	}
	for i := range b1 {
		q.B1[i] = int32(math.Round(b1[i] * wScale * fScale))
	}
	for i := range w2 {
		q.W2[i] = int32(math.Round(w2[i] * wScale))
	}
	return q
}

func evalSliderErrors(recs []sliderRecord, closerFor func(*sliderRecord) *indentheuristic.CloserModel, slider *indentheuristic.SliderModel) int {
	errs := 0
	for i := range recs {
		r := &recs[i]
		chosen := indentheuristic.ChooseBestShift(
			r.Lines, r.WindowStart, r.FileLen,
			r.minCandidateEnd(), r.GroupEnd, r.groupLen(),
			closerFor(r), slider,
		)
		if !r.acceptsEnd(chosen) {
			errs++
		}
	}
	return errs
}

type repoEvalRow struct {
	Repo        string `json:"repo"`
	Holdout     bool   `json:"holdout"`
	Sliders     int    `json:"sliders"`
	HaggertyErr int    `json:"haggerty_err"`
	LoroErr     int    `json:"loro_err"`
	HoldoutErr  int    `json:"holdout_err"` // -1 for explore repos
}

type famEvalRow struct {
	Family      string `json:"family"`
	Sliders     int    `json:"sliders"`
	HaggertyErr int    `json:"haggerty_err"`
	LolfoErr    int    `json:"lolfo_err"`
}

type evalReport struct {
	TotalSliders    int           `json:"total_sliders"`
	HoldoutSliders  int           `json:"holdout_sliders"`
	HaggertyTotal   int           `json:"haggerty_total"`
	HaggertyHoldout int           `json:"haggerty_holdout"`
	BlindHoldoutErr int           `json:"blind_holdout_err"`
	LoroErr         int           `json:"loro_err"`
	LolfoErr        int           `json:"lolfo_err"`
	Repos           []repoEvalRow `json:"repos"`
	Families        []famEvalRow  `json:"families"`
}

func haggertyChooseEnd(r *sliderRecord) int {
	const (
		maxInd    = 200
		maxBlanks = 20
	)
	getInd := func(line string) int {
		ind := 0
		for i := range len(line) {
			switch line[i] {
			case ' ':
				ind++
			case '\t':
				ind += 8 - ind%8
			case '\n', '\r':
			default:
				return ind
			}
			if ind >= maxInd {
				return maxInd
			}
		}
		return -1
	}
	type splitSc struct {
		eff, pen int
	}
	addSplit := func(s *splitSc, split int) {
		eof := r.WindowStart+split >= r.FileLen || split >= len(r.Lines)
		ind := -1
		if !eof {
			ind = getInd(r.Lines[split])
		}
		preInd, preBlk := -1, 0
		for i := split - 1; i >= 0; i-- {
			preInd = getInd(r.Lines[i])
			if preInd != -1 {
				break
			}
			preBlk++
			if preBlk == maxBlanks {
				preInd = 0
				break
			}
		}
		if preInd == -1 && r.WindowStart > 0 && preBlk < maxBlanks {
			preInd = 0
		}
		postInd, postBlk := -1, 0
		if ind == -1 || (preInd != -1 && ind < preInd) {
			for i := split + 1; i < len(r.Lines); i++ {
				postInd = getInd(r.Lines[i])
				if postInd != -1 {
					break
				}
				postBlk++
				if postBlk == maxBlanks {
					postInd = 0
					break
				}
			}
		}
		if preInd == -1 && preBlk == 0 {
			s.pen += 1
		}
		if eof {
			s.pen += 21
		}
		pb := 0
		if ind == -1 {
			pb = 1 + postBlk
		}
		tb := preBlk + pb
		s.pen += -30*tb + 6*pb
		eff := ind
		if eff == -1 {
			eff = postInd
		}
		s.eff += eff
		if eff != -1 && preInd != -1 {
			if eff > preInd {
				if tb != 0 {
					s.pen += 10
				} else {
					s.pen += -4
				}
			} else if eff < preInd {
				if postInd != -1 && postInd > eff {
					if tb != 0 {
						s.pen += 17
					} else {
						s.pen += 24
					}
				} else {
					if tb != 0 {
						s.pen += 17
					} else {
						s.pen += 23
					}
				}
			}
		}
	}
	grpLen := r.groupLen()
	minCand := r.minCandidateEnd()
	bestShift := -1
	var best splitSc
	for sh := minCand; sh <= r.GroupEnd; sh++ {
		var sc splitSc
		addSplit(&sc, sh)
		addSplit(&sc, sh-grpLen)
		if bestShift == -1 || sc.pen+60*cmp.Compare(sc.eff, best.eff) <= best.pen {
			bestShift = sh
			best = sc
		}
	}
	return bestShift
}

func runValidation(w io.Writer, recs []sliderRecord, files []sourceFile, reportPath string) {
	// Haggerty baseline errors per repo and per family.
	haggRepo := map[string]int{}
	haggFam := map[string]int{}
	cntRepo := map[string]int{}
	cntFam := map[string]int{}
	haggTot, haggHold := 0, 0
	for i := range recs {
		r := &recs[i]
		cntRepo[r.Repo]++
		fam := fileLangFamily(r.Path)
		cntFam[fam]++
		if !r.acceptsEnd(haggertyChooseEnd(r)) {
			haggTot++
			haggRepo[r.Repo]++
			haggFam[fam]++
			if holdoutRepos[r.Repo] {
				haggHold++
			}
		}
	}

	// 1. Blind Holdout: train BOTH models strictly on the 20 Exploration repos,
	// evaluate bit-exact int32 ChooseBestShift on the 9 Locked Holdout repos.
	var expFiles []sourceFile
	for _, f := range files {
		if !holdoutRepos[f.Repo] {
			expFiles = append(expFiles, f)
		}
	}
	expCloser := trainCloserModel(harvestCloserDataset(expFiles))
	allExpCands := extractSliderDataset(recs, func(*sliderRecord) *indentheuristic.CloserModel { return &expCloser })
	var expCands []sliderCands
	var holdRecs []sliderRecord
	for i := range allExpCands {
		if holdoutRepos[recs[i].Repo] {
			holdRecs = append(holdRecs, recs[i])
		} else {
			expCands = append(expCands, allExpCands[i])
		}
	}
	holdSlider := trainSliderModel(expCands)
	holdErrByRepo := map[string]int{}
	holdErr := 0
	for i := range holdRecs {
		r := &holdRecs[i]
		chosen := indentheuristic.ChooseBestShift(
			r.Lines, r.WindowStart, r.FileLen,
			r.minCandidateEnd(), r.GroupEnd, r.groupLen(),
			&expCloser, &holdSlider,
		)
		if !r.acceptsEnd(chosen) {
			holdErr++
			holdErrByRepo[r.Repo]++
		}
	}
	fmt.Fprintf(w, "  Blind Holdout (9 unseen repos, %d sliders): %d errors (%.2f%%, Haggerty=%d)\n",
		len(holdRecs), holdErr, 100*float64(holdErr)/float64(max(1, len(holdRecs))), haggHold)

	// 2. LORO-29 (leave-one-repo-out across all 29 repos).
	byRepo := map[string][]int{}
	for i := range recs {
		byRepo[recs[i].Repo] = append(byRepo[recs[i].Repo], i)
	}
	loroErr := 0
	loroByRepo := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	for repo, idxs := range byRepo {
		wg.Add(1)
		go func(repo string, idxs []int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			isTest := make([]bool, len(recs))
			for _, idx := range idxs {
				isTest[idx] = true
			}
			var tr []sliderCands
			var te []sliderRecord
			for i := range recs {
				if isTest[i] {
					te = append(te, recs[i])
				} else {
					tr = append(tr, allExpCands[i])
				}
			}
			sm := trainSliderModel(tr)
			e := evalSliderErrors(te, func(*sliderRecord) *indentheuristic.CloserModel { return &expCloser }, &sm)
			mu.Lock()
			loroErr += e
			loroByRepo[repo] = e
			mu.Unlock()
		}(repo, idxs)
	}
	wg.Wait()
	fmt.Fprintf(w, "  LORO-29 (%d sliders): %d errors (%.2f%%, Haggerty=%d)\n",
		len(recs), loroErr, 100*float64(loroErr)/float64(max(1, len(recs))), haggTot)

	// 3. Strict-OOS Ext-LOLFO-4: BOTH CloserModel and SliderModel are trained
	// with ZERO files from the held-out language family.
	fams := []string{"c-brace", "indent", "keyword-end", "other"}
	famClosers := map[string]*indentheuristic.CloserModel{}
	for _, fam := range fams {
		var trF []sourceFile
		for _, f := range files {
			if fileLangFamily(f.Path) != fam {
				trF = append(trF, f)
			}
		}
		cm := trainCloserModel(harvestCloserDataset(trF))
		famClosers[fam] = &cm
	}
	famCands := extractSliderDataset(recs, func(r *sliderRecord) *indentheuristic.CloserModel {
		return famClosers[fileLangFamily(r.Path)]
	})
	byFamErr := map[string]int{}
	totFamErr := 0
	for _, fam := range fams {
		var tr []sliderCands
		var te []sliderRecord
		for i := range recs {
			if fileLangFamily(recs[i].Path) == fam {
				te = append(te, recs[i])
			} else {
				tr = append(tr, famCands[i])
			}
		}
		sm := trainSliderModel(tr)
		e := evalSliderErrors(te, func(r *sliderRecord) *indentheuristic.CloserModel { return famClosers[fileLangFamily(r.Path)] }, &sm)
		byFamErr[fam] = e
		totFamErr += e
	}
	fmt.Fprintf(w, "  Strict-OOS Ext-LOLFO-4 (%d sliders): %d errors [c:%d ind:%d kw:%d oth:%d]\n",
		len(recs), totFamErr, byFamErr["c-brace"], byFamErr["indent"], byFamErr["keyword-end"], byFamErr["other"])

	if reportPath != "" {
		repoNames := make([]string, 0, len(byRepo))
		for r := range byRepo {
			repoNames = append(repoNames, r)
		}
		sort.Strings(repoNames)
		rep := evalReport{
			TotalSliders:    len(recs),
			HoldoutSliders:  len(holdRecs),
			HaggertyTotal:   haggTot,
			HaggertyHoldout: haggHold,
			BlindHoldoutErr: holdErr,
			LoroErr:         loroErr,
			LolfoErr:        totFamErr,
		}
		for _, rn := range repoNames {
			he := -1
			if holdoutRepos[rn] {
				he = holdErrByRepo[rn]
			}
			rep.Repos = append(rep.Repos, repoEvalRow{
				Repo:        rn,
				Holdout:     holdoutRepos[rn],
				Sliders:     cntRepo[rn],
				HaggertyErr: haggRepo[rn],
				LoroErr:     loroByRepo[rn],
				HoldoutErr:  he,
			})
		}
		for _, fam := range fams {
			rep.Families = append(rep.Families, famEvalRow{
				Family:      fam,
				Sliders:     cntFam[fam],
				HaggertyErr: haggFam[fam],
				LolfoErr:    byFamErr[fam],
			})
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err == nil {
			_ = os.WriteFile(reportPath, b, 0o644)
			fmt.Fprintf(w, "  Wrote evaluation JSON to %s\n", reportPath)
		}
	}
}
