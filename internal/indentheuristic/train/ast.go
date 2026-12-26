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
	"context"
	"time"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"znkr.io/diff/internal/indentheuristic"
)

// parseASTEnds parses src with Tree-sitter (auto-detecting the grammar from
// filename) and returns a map from 0-indexed opener row to all exact 0-indexed
// AST end rows for named multi-line syntax nodes.
func parseASTEnds(filename string, src []byte, nLines int) (map[int]map[int]bool, bool) {
	if len(src) == 0 || len(src) > 2<<20 {
		return nil, false
	}
	entry := grammars.DetectLanguage(filename)
	if entry == nil {
		return nil, false
	}
	switch entry.Name {
	case "markdown", "markdown_inline", "text", "gitcommit", "diff", "csv", "tsv":
		return nil, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tree, err := entry.ParseStrict(ctx, src)
	if tree != nil {
		defer tree.Release()
	}
	if err != nil || tree == nil || tree.ParseStoppedEarly() {
		return nil, false
	}
	root := tree.RootNode()
	if root == nil {
		return nil, false
	}
	if root.HasError() {
		if float64(countErrorBytes(root))/float64(max(1, len(src))) > 0.15 {
			return nil, false
		}
	}

	ends := make(map[int]map[int]bool, 64)
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil || n.IsError() || n.IsMissing() {
			return
		}
		if n.IsNamed() && n != root {
			a := int(n.StartPoint().Row)
			b := int(n.EndPoint().Row)
			if n.EndPoint().Column == 0 && b > a {
				b--
			}
			if a >= 0 && b > a && b < nLines {
				if ends[a] == nil {
					ends[a] = make(map[int]bool, 2)
				}
				ends[a][b] = true
			}
		}
		for i := range n.ChildCount() {
			walk(n.Child(i))
		}
	}
	walk(root)
	return ends, len(ends) > 0
}

func countErrorBytes(n *gotreesitter.Node) int {
	if n == nil {
		return 0
	}
	if n.IsError() {
		return int(n.EndByte() - n.StartByte())
	}
	if !n.HasError() {
		return 0
	}
	total := 0
	for i := range n.ChildCount() {
		total += countErrorBytes(n.Child(i))
	}
	return total
}

type closerDataset struct {
	feats  [][indentheuristic.NumCloserFeatures]float64
	labels []float64
}

func harvestCloserDataset(files []sourceFile) closerDataset {
	var ds closerDataset
	for _, f := range files {
		lines := splitLines(f.Data)
		if len(lines) < 4 {
			continue
		}
		ends, ok := parseASTEnds(f.Path, f.Data, len(lines))
		if !ok {
			continue
		}
		fs, ls := indentheuristic.HarvestCaseCSamples(lines, ends)
		ds.feats = append(ds.feats, fs...)
		ds.labels = append(ds.labels, ls...)
	}
	return ds
}
