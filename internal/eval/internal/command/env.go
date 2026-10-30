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

package command

import (
	"io"
	"os"
)

// Env is the ambient environment of one eval invocation. Tests construct one
// directly with buffers; main builds it with NewEnv.
type Env struct {
	Stdout io.Writer
	Stderr io.Writer

	// Getenv returns the value of an environment variable, or "" if it is unset.
	Getenv func(key string) string
}

// Get returns the value of the environment variable key, or "" if e or
// e.Getenv is nil.
func (e *Env) Get(key string) string {
	if e == nil || e.Getenv == nil {
		return ""
	}
	return e.Getenv(key)
}

// NewEnv returns the Env for a real invocation.
func NewEnv() *Env {
	return &Env{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Getenv: os.Getenv,
	}
}
