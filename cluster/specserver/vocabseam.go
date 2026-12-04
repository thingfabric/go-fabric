// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/vocabseam"
)

// The vocabulary's helpers the runtime shares (ADR 0033 decision 6),
// read from the seam cluster/spec's init filled; the package imports
// cluster/spec, so that init has run. A helper of the wrong type panics
// here, at initialisation.
//
//nolint:errcheck,forcetypeassert // a helper of the wrong type is a build defect: it panics at initialisation, by design
var (
	held            = vocabseam.Held.(func(spec.Type, spec.Constraint, string) (spec.Type, spec.Constraint))
	stored          = vocabseam.Stored.(func(spec.Type, any) any)
	arg             = vocabseam.Arg.(func(spec.Conformance) spec.Conformance)
	lhsOf           = vocabseam.LHSOf.(func(spec.Conformance) spec.Conformance)
	rhsOf           = vocabseam.RHSOf.(func(spec.Conformance) spec.Conformance)
	checkElementIDs = vocabseam.CheckElementIDs.(func(*spec.Cluster) error)
	featuresOnly    = vocabseam.FeaturesOnly.(func(spec.FeatureContext) spec.FeatureContext)
	underlying      = vocabseam.Underlying
	nullValue       = vocabseam.NullValue
	nullableType    = vocabseam.NullableType
	bitWidth        = vocabseam.BitWidth

	fabricIndexFieldID = vocabseam.FabricIndexFieldID
)
