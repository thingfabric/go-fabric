// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"fmt"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/internal/canonical"
)

// TestTypeDigests holds every generated device type of Matter 1.6, the
// definitions of its clusters included, to the digest recorded before the
// types were kept by version (ADR 0039): a version beside it moves none of
// them. A digest that differs is a device type that changed: the record is
// written anew only with a snapshot that changes what 1.6 states, never to
// make this test pass.
func TestTypeDigests(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	for _, ty := range committedTypes {
		got[fmt.Sprintf("0x%04X %s", ty.ID, ty.Name)] = canonical.Digest(ty)
	}
	record, err := os.ReadFile("testdata/types-1.6.tsv")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range canonical.Differences(string(record), got) {
		t.Error(d)
	}
}
