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

// Package parallel provides a two-goroutine parallel execution helper with
// panic propagation.
package parallel

import "sync"

// Run runs a on the current goroutine and b on a new goroutine, waiting for b
// to finish before returning (even if a panics). If b panics and a does not,
// Run re-panics with b's recovered value.
//
//go:noinline
func Run(a, b func()) {
	var wg sync.WaitGroup
	defer wg.Wait()
	var workerPanic any
	var hasPanic bool
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				workerPanic = r
				hasPanic = true
			}
		}()
		b()
	})
	a()
	wg.Wait()
	if hasPanic {
		panic(workerPanic)
	}
}
