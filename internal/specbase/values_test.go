// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specbase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/specbase"
)

// TestValuesAreTheirAttributeValues: Values is the Patch whose values are
// the map itself, nil included.
func TestValuesAreTheirAttributeValues(t *testing.T) {
	v := specbase.Values{1: true}
	if got := v.AttributeValues(); len(got) != 1 || got[1] != true {
		t.Fatalf("AttributeValues = %v, want map[1:true]", got)
	}
	if got := specbase.Values(nil).AttributeValues(); got != nil {
		t.Fatalf("nil Values = %v, want nil", got)
	}
}
