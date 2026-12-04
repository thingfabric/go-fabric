// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package vocabseam carries the one-way seam through which the server
// runtime, cluster/specserver, reaches the unexported helpers of the model
// vocabulary, cluster/spec, that it shares with it (ADR 0033 decision 6):
// the held type of a relaxed constraint, the stored form of a value, the
// operands of a conformance node, the element-id check of a definition,
// the features-only view of a context and the probe of a Nullable.
//
// Direction of the edge: package cluster/spec installs every helper from
// its init; cluster/specserver reads them once, at its own package
// initialisation, which Go orders after cluster/spec's init. Exporting the
// helpers from cluster/spec would put a production affordance in front of
// every consumer of the vocabulary; the seam is module-internal, so it
// cannot become a consumer-visible surface.
//
// This package must not import cluster/spec (cluster/spec imports it), so
// a helper whose signature names a vocabulary type is held as any and
// carries its function type in its comment; cluster/specserver asserts
// that type at initialisation, so a mismatch fails the first test that
// links the runtime, not a request.
package vocabseam

import "reflect"

// The helpers whose signatures name a cluster/spec type. Each is set by
// cluster/spec's init; nil until that package is linked.
var (
	// Held is func(spec.Type, spec.Constraint, string) (spec.Type,
	// spec.Constraint): the type and constraint a value is held at.
	Held any
	// Stored is func(spec.Type, any) any: v in its stored form for t.
	Stored any
	// Arg is func(spec.Conformance) spec.Conformance: the operand of a
	// unary conformance node.
	Arg any
	// LHSOf is func(spec.Conformance) spec.Conformance: the left side of a
	// binary conformance node.
	LHSOf any
	// RHSOf is func(spec.Conformance) spec.Conformance: the right side of a
	// binary conformance node.
	RHSOf any
	// CheckElementIDs is func(*spec.Cluster) error: the definition's
	// element ids are unique and in range.
	CheckElementIDs any
	// FeaturesOnly is func(spec.FeatureContext) spec.FeatureContext: ctx
	// with its revision hidden, so a revision condition reads as unknown.
	FeaturesOnly any
)

// The helpers whose signatures name no cluster/spec type. Each is set by
// cluster/spec's init; nil (zero) until that package is linked.
var (
	// Underlying is v with a named scalar type turned into its underlying
	// type.
	Underlying func(v any) any
	// NullValue reports whether v is a spec.Nullable and, if so, its value
	// and whether it is null.
	NullValue func(v any) (value any, isNull, ok bool)
	// NullableType is the interface every spec.Nullable implements.
	NullableType reflect.Type
	// BitWidth is bits, 64 when out of 1..64, as spec.UintMax reads it.
	BitWidth func(bits int) int
	// FabricIndexFieldID is the field id of a fabric-scoped struct's
	// FabricIndex field.
	FabricIndexFieldID uint32
)
