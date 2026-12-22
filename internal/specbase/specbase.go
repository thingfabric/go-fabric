// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package specbase holds the helpers the cluster vocabulary (cluster/spec)
// and the server runtime (cluster/specserver) share that name no
// cluster/spec type: plain functions and a constant both packages import,
// so the runtime reads them without the vocabulary's seam
// (internal/vocabseam), which keeps only the helpers whose signature or
// body needs a cluster/spec type (ADR 0033 decision 6).
package specbase

import "reflect"

// FabricIndexFieldID is the field id of a fabric-scoped struct's
// FabricIndex field.
const FabricIndexFieldID = 0xFE

// Underlying turns a value of a named scalar type (a generated enum, a
// bitmap) into its underlying type, the form the checks read; a value of
// any other type is returned as given.
func Underlying(v any) any {
	if v == nil {
		return nil
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return r.Uint()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return r.Int()
	case reflect.Float32, reflect.Float64:
		return r.Float()
	case reflect.Bool:
		return r.Bool()
	case reflect.String:
		return r.String()
	default:
		return v
	}
}

// BitWidth is bits, 64 when out of 1..64, as cluster/spec's UintMax reads
// it.
func BitWidth(bits int) int {
	if bits <= 0 || bits > 64 {
		return 64
	}
	return bits
}
