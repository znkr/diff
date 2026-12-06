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

package parallel

import (
	"sync/atomic"
	"testing"
)

func TestRun(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		var aDone, bDone atomic.Bool
		Run(func() { aDone.Store(true) }, func() { bDone.Store(true) })
		if !aDone.Load() || !bDone.Load() {
			t.Fatalf("expected both functions to run: a=%v b=%v", aDone.Load(), bDone.Load())
		}
	})

	t.Run("worker_panic_propagates", func(t *testing.T) {
		var aDone atomic.Bool
		defer func() {
			r := recover()
			if r != "worker boom" {
				t.Fatalf("got panic %v, want \"worker boom\"", r)
			}
			if !aDone.Load() {
				t.Fatal("expected a to finish before re-panic")
			}
		}()
		Run(func() { aDone.Store(true) }, func() { panic("worker boom") })
	})

	t.Run("main_panic_waits_for_worker", func(t *testing.T) {
		var bDone atomic.Bool
		defer func() {
			r := recover()
			if r != "main boom" {
				t.Fatalf("got panic %v, want \"main boom\"", r)
			}
			if !bDone.Load() {
				t.Fatal("expected worker b to finish before main panic unwinds")
			}
		}()
		Run(func() { panic("main boom") }, func() { bDone.Store(true) })
	})
}
