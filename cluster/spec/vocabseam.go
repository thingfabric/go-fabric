// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import "thingfabric.dev/go-fabric/internal/vocabseam"

// init installs the helpers the server runtime, cluster/specserver,
// shares with the vocabulary (ADR 0033 decision 6, internal/vocabseam).
func init() {
	vocabseam.Held = held
	vocabseam.Stored = stored
	vocabseam.Arg = arg
	vocabseam.LHSOf = lhsOf
	vocabseam.RHSOf = rhsOf
	vocabseam.CheckElementIDs = checkElementIDs
	vocabseam.FeaturesOnly = func(ctx FeatureContext) FeatureContext { return featuresOnly{ctx} }
	vocabseam.Underlying = underlying
	vocabseam.NullValue = func(v any) (any, bool, bool) {
		n, ok := v.(nullable)
		if !ok {
			return nil, false, false
		}
		x, isNull := n.nullValue()
		return x, isNull, true
	}
	vocabseam.NullableType = nullableType
	vocabseam.BitWidth = bitWidth
	vocabseam.FabricIndexFieldID = fabricIndexFieldID
}
