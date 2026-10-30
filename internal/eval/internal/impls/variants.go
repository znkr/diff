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

package impls

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"

	"znkr.io/diff"
	"znkr.io/diff/textdiff"
)

// Variant describes one benchmarkable diff implementation.
type Variant struct {
	Name      string
	BaseName  string
	IsDefault bool
	IsZnkr    bool
	MaxSize   int
	Run       func(old, new string, oldBytes, newBytes []byte) (ns int64, edits int)
}

// AllVariants returns all Go and (when built with -tags ffi) C/Rust variants.
func AllVariants(prefix string) []Variant {
	variants := []Variant{
		{
			Name:      prefix + "znkr",
			BaseName:  "znkr",
			IsDefault: true,
			IsZnkr:    true,
			Run:       BenchmarkZnkr(),
		},
		{
			Name:      prefix + "znkr-indent",
			BaseName:  "znkr-indent",
			IsDefault: true,
			IsZnkr:    true,
			Run:       BenchmarkZnkr(textdiff.IndentHeuristic()),
		},
	}
	for _, impl := range Impls {
		if strings.HasPrefix(impl.Name, "znkr") {
			continue
		}
		variants = append(variants, Variant{
			Name:      impl.Name,
			BaseName:  impl.Name,
			IsDefault: impl.Name == "go-internal" || impl.Name == "udiff",
			MaxSize:   impl.MaxSize,
			Run:       impl.BenchmarkFn,
		})
	}
	variants = append(variants, ffiVariants()...)
	variants = append(variants, Variant{
		Name:      prefix + "znkr-minimal",
		BaseName:  "znkr-minimal",
		IsDefault: true,
		IsZnkr:    true,
		Run:       BenchmarkZnkr(diff.Minimal()),
	})
	return variants
}

// SelectVariants returns the variants matching spec ("", "default", "all", or
// a comma-separated list) or only znkr variants when znkrOnly is true.
func SelectVariants(spec string, znkrOnly bool, prefix string) ([]Variant, error) {
	if znkrOnly && spec != "" {
		return nil, fmt.Errorf("-znkr-only and -variants cannot be combined")
	}
	all := AllVariants(prefix)
	if znkrOnly {
		var out []Variant
		for _, v := range all {
			if v.IsZnkr && v.IsDefault {
				out = append(out, v)
			}
		}
		return out, nil
	}
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "default" {
		var out []Variant
		for _, v := range all {
			if v.IsDefault {
				out = append(out, v)
			}
		}
		return out, nil
	}
	if spec == "all" {
		return all, nil
	}

	byName := make(map[string]Variant, len(all)*2)
	names := make([]string, 0, len(all))
	for _, v := range all {
		byName[v.BaseName] = v
		byName[v.Name] = v
		names = append(names, v.BaseName)
	}
	seen := make(map[string]bool)
	var out []Variant
	for tok := range strings.SplitSeq(spec, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		v, ok := byName[tok]
		if !ok {
			return nil, fmt.Errorf("unknown variant %q (available: %s)", tok, strings.Join(names, ", "))
		}
		if seen[v.BaseName] {
			continue
		}
		seen[v.BaseName] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no variants selected (available: %s)", strings.Join(names, ", "))
	}
	return out, nil
}

// MeasureFile runs each variant in shuffled order with 1 warmup call followed
// by a fixed number of timed calls (5 for <=64 KiB, 3 for >64 KiB) and stores
// the median duration in best[i] and edit count in eds[i].
func MeasureFile(variants []Variant, rng *rand.Rand, old, new string, oldBytes, newBytes []byte, best []int64, eds []int) {
	totalLen := len(old) + len(new)
	var orderBuf [32]int
	var order []int
	if len(variants) <= len(orderBuf) {
		order = orderBuf[:len(variants)]
	} else {
		order = make([]int, len(variants))
	}
	for i := range best {
		best[i] = -1
		order[i] = i
	}
	if rng != nil {
		rng.Shuffle(len(order), func(a, b int) {
			order[a], order[b] = order[b], order[a]
		})
	}

	draws := 5
	if totalLen > 64<<10 {
		draws = 3
	}
	var samples [5]int64
	for _, i := range order {
		v := variants[i]
		if v.MaxSize > 0 && totalLen > v.MaxSize {
			continue
		}
		_, _ = v.Run(old, new, oldBytes, newBytes)

		n := 0
		for range draws {
			ns, ed := v.Run(old, new, oldBytes, newBytes)
			if ns < 0 {
				continue
			}
			samples[n] = ns
			eds[i] = ed
			n++
		}
		if n > 0 {
			slices.Sort(samples[:n])
			best[i] = samples[n/2]
		} else {
			fmt.Fprintf(os.Stderr, "warning: variant %s failed on all %d draws (size=%d)\n", v.Name, draws, totalLen)
		}
	}
}
