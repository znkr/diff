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

//go:build ffi

package main

/*
#cgo LDFLAGS: ${SRCDIR}/../../build/libxdiff_eval.a ${SRCDIR}/../../build/librust_eval.a -lm -lpthread -ldl
#include <stdint.h>
#include <stddef.h>

#define XDF_NEED_MINIMAL (1 << 0)
#define XDF_PATIENCE_DIFF (1 << 14)
#define XDF_HISTOGRAM_DIFF (1 << 15)
#define XDF_INDENT_HEURISTIC (1 << 23)

#define IMARA_ALG_HISTOGRAM 0
#define IMARA_ALG_MYERS 1
#define IMARA_ALG_MYERS_MINIMAL 2

#define SIMILAR_ALG_MYERS 0
#define SIMILAR_ALG_PATIENCE 1

int64_t xdiff_eval_unified(const char *old_ptr, size_t old_len,
                           const char *new_ptr, size_t new_len,
                           unsigned long flags,
                           int64_t *out_edits);

int64_t imara_eval_unified(const uint8_t *old_ptr, size_t old_len,
                           const uint8_t *new_ptr, size_t new_len,
                           int32_t algorithm,
                           int32_t postprocess,
                           int64_t *out_edits);

int64_t similar_eval_unified(const uint8_t *old_ptr, size_t old_len,
                             const uint8_t *new_ptr, size_t new_len,
                             int32_t algorithm,
                             int64_t *out_edits);
*/
import "C"

import "unsafe"

func cStrPtr(s string) *C.char {
	if len(s) == 0 {
		return nil
	}
	return (*C.char)(unsafe.Pointer(unsafe.StringData(s)))
}

func cU8Ptr(s string) *C.uint8_t {
	if len(s) == 0 {
		return nil
	}
	return (*C.uint8_t)(unsafe.Pointer(unsafe.StringData(s)))
}

func imaraVariant(name string, alg, postprocess C.int32_t, isDefault bool) benchVariant {
	return benchVariant{
		name:      name,
		baseName:  name,
		isDefault: isDefault,
		run: func(old, new string, _, _ []byte) (int64, int) {
			var ed C.int64_t
			ns := C.imara_eval_unified(cU8Ptr(old), C.size_t(len(old)), cU8Ptr(new), C.size_t(len(new)), alg, postprocess, &ed)
			return int64(ns), int(ed)
		},
	}
}

func similarVariant(name string, alg C.int32_t) benchVariant {
	return benchVariant{
		name:     name,
		baseName: name,
		run: func(old, new string, _, _ []byte) (int64, int) {
			var ed C.int64_t
			ns := C.similar_eval_unified(cU8Ptr(old), C.size_t(len(old)), cU8Ptr(new), C.size_t(len(new)), alg, &ed)
			return int64(ns), int(ed)
		},
	}
}

func xdiffVariant(name string, flags C.ulong, isDefault bool) benchVariant {
	return benchVariant{
		name:      name,
		baseName:  name,
		isDefault: isDefault,
		run: func(old, new string, _, _ []byte) (int64, int) {
			var ed C.int64_t
			ns := C.xdiff_eval_unified(cStrPtr(old), C.size_t(len(old)), cStrPtr(new), C.size_t(len(new)), flags, &ed)
			return int64(ns), int(ed)
		},
	}
}

func ffiVariants() []benchVariant {
	return []benchVariant{
		imaraVariant("imara-hist", C.IMARA_ALG_HISTOGRAM, 0, true),
		imaraVariant("imara-hist-indent", C.IMARA_ALG_HISTOGRAM, 1, true),
		imaraVariant("imara-myers", C.IMARA_ALG_MYERS, 0, false),
		imaraVariant("imara-minimal", C.IMARA_ALG_MYERS_MINIMAL, 0, false),
		similarVariant("similar", C.SIMILAR_ALG_MYERS),
		similarVariant("similar-patience", C.SIMILAR_ALG_PATIENCE),
		xdiffVariant("xdiff-hist", C.XDF_HISTOGRAM_DIFF, true),
		xdiffVariant("xdiff-hist-indent", C.XDF_HISTOGRAM_DIFF|C.XDF_INDENT_HEURISTIC, true),
		xdiffVariant("xdiff-myers", 0, false),
		xdiffVariant("xdiff-minimal", C.XDF_NEED_MINIMAL, false),
		xdiffVariant("xdiff-patience", C.XDF_PATIENCE_DIFF, false),
	}
}
