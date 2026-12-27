// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package parity_test

import (
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

// TestSchemaJSON verifies that SchemaJSON (the embedded matter.js schema
// snapshot) returns bytes that open a JSON object, and a copy each time.
func TestSchemaJSON(t *testing.T) {
	t.Parallel()
	got := parity.SchemaJSON()
	if len(got) == 0 {
		t.Fatal("SchemaJSON(): returned empty slice")
	}
	// Verify it starts with '{' (JSON object).
	if got[0] != '{' {
		t.Errorf("SchemaJSON(): first byte=0x%02X, want '{' (0x7B)", got[0])
	}
	// Verify defensive copy: mutating the returned slice must not affect
	// a subsequent call.
	got[0] = 0xFF
	got2 := parity.SchemaJSON()
	if got2[0] != '{' {
		t.Error("SchemaJSON(): not a defensive copy — mutation affected second call")
	}
}

// TestCustomJSON: CustomJSON returns the snapshot of the definitions outside
// the Matter model, a copy each time.
func TestCustomJSON(t *testing.T) {
	t.Parallel()
	got := parity.CustomJSON()
	if !json.Valid(got) || got[0] != '{' {
		t.Fatalf("CustomJSON() is no JSON object: %.40q", got)
	}
	got[0] = 0xFF
	if parity.CustomJSON()[0] != '{' {
		t.Error("CustomJSON() is not a copy")
	}
}
