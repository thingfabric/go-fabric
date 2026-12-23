// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package datatype

import (
	"go/build"
	"testing"
)

// TestDatatypeImportsNothing holds the package doc's promise: no import at
// all, so package contract can name these types without a dependency.
func TestDatatypeImportsNothing(t *testing.T) {
	t.Parallel()
	p, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Imports) > 0 {
		t.Errorf("datatype imports %v, want nothing", p.Imports)
	}
}

// TestConversionDoesNotCheck pins the package doc's rule: a conversion takes
// any value of the width, the predicate is where the check lives.
func TestConversionDoesNotCheck(t *testing.T) {
	t.Parallel()
	e := EndpointNumber(0xffff)
	if e != 0xffff || e.IsValid() {
		t.Errorf("EndpointNumber(0xffff) = %#x, IsValid %v", uint16(e), e.IsValid())
	}
	f := FabricIndex(255)
	if f != 255 || f.IsValid() {
		t.Errorf("FabricIndex(255) = %d, IsValid %v", uint8(f), f.IsValid())
	}
}
