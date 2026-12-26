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

package indentheuristic

const (
	// NumCloserFeatures is the input dimension of [CloserModel].
	NumCloserFeatures = 11
	// CloserHidden is the hidden-layer width of [CloserModel].
	CloserHidden = 4

	// NumSliderFeatures is the input dimension of [SliderModel].
	NumSliderFeatures = 22
	// SliderHidden is the hidden-layer width of [SliderModel].
	SliderHidden = 6

	// WeightScale and FeatureScale define the fixed-point quantization grid
	// used by [CloserModel] and [SliderModel].
	WeightScale  = 1000
	FeatureScale = 200
)

// CloserModel is a quantized int32 1-hidden-layer residual MLP (264 bytes)
// that decides whether a line at the same indentation as a block opener closes
// that block or begins the next sibling statement.
//
// Weights are stored feature-major in W: row f holds [WLin[f], W1[0,f], ...,
// W1[3,f]], enabling a single linear pass over qf with register-resident int32
// accumulators and branchless ReLU.
type CloserModel struct {
	B0 int64
	W  [NumCloserFeatures][CloserHidden + 1]int32
	B1 [CloserHidden]int32
	W2 [CloserHidden]int32
}

// Score evaluates the fixed-point logit for quantized features qf (scaled by
// [FeatureScale]). A positive score indicates an explicit closing line.
func (m *CloserModel) Score(qf *[NumCloserFeatures]int32) int64 {
	// Hoist the nil check once before the loop. Hidden pre-activations stay
	// well within int32 range (|z| < 4e7 << math.MaxInt32) for all quantized
	// inputs, so int32 accumulators are exact and avoid sign-extensions in the
	// inner loop; final scaling and W2 dot product widen to int64.
	_ = *qf
	var sLin int32
	z0, z1, z2, z3 := m.B1[0], m.B1[1], m.B1[2], m.B1[3]
	for f := range NumCloserFeatures {
		x := qf[f]
		w := &m.W[f]
		sLin += w[0] * x
		z0 += w[1] * x
		z1 += w[2] * x
		z2 += w[3] * x
		z3 += w[4] * x
	}
	return m.B0 + int64(sLin)*WeightScale +
		int64(m.W2[0])*int64(max(z0, 0)) +
		int64(m.W2[1])*int64(max(z1, 0)) +
		int64(m.W2[2])*int64(max(z2, 0)) +
		int64(m.W2[3])*int64(max(z3, 0))
}

// SliderModel is a quantized int32 1-hidden-layer residual MLP (664 bytes)
// that scores candidate slider positions (lower is better).
//
// Weights are split feature-major into WA ([WLin[f], W1[0..2,f]]) and WB
// ([W1[3..5,f]]) so Score executes two zero-spill, zero-stack-frame loops on
// both amd64 (15 GPRs) and arm64 (31 GPRs) with branchless ReLU.
type SliderModel struct {
	WA [NumSliderFeatures][4]int32
	WB [NumSliderFeatures][3]int32
	B1 [SliderHidden]int32
	W2 [SliderHidden]int32
}

// Score evaluates the fixed-point penalty for quantized candidate features qf
// (scaled by [FeatureScale]). Lower scores represent more readable split points.
func (m *SliderModel) Score(qf *[NumSliderFeatures]int32) int64 {
	// Hoist nil check once. Splitting into a 4-accumulator pass (sLin, z0..z2)
	// followed by a 3-accumulator pass (z3..z5) and collapsing the first half
	// into s between passes keeps all live values in registers with zero spills
	// and a zero-byte stack frame on both amd64 and arm64.
	_ = *qf
	var sLin int32
	z0, z1, z2 := m.B1[0], m.B1[1], m.B1[2]
	for f := range NumSliderFeatures {
		x := qf[f]
		w := &m.WA[f]
		sLin += w[0] * x
		z0 += w[1] * x
		z1 += w[2] * x
		z2 += w[3] * x
	}
	s := int64(sLin)*WeightScale +
		int64(m.W2[0])*int64(max(z0, 0)) +
		int64(m.W2[1])*int64(max(z1, 0)) +
		int64(m.W2[2])*int64(max(z2, 0))

	z3, z4, z5 := m.B1[3], m.B1[4], m.B1[5]
	for f := range NumSliderFeatures {
		x := qf[f]
		w := &m.WB[f]
		z3 += w[0] * x
		z4 += w[1] * x
		z5 += w[2] * x
	}
	return s +
		int64(m.W2[3])*int64(max(z3, 0)) +
		int64(m.W2[4])*int64(max(z4, 0)) +
		int64(m.W2[5])*int64(max(z5, 0))
}
