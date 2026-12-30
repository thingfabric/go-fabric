// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestAVersionWithoutTheClusterIsAnError: a server of a cluster its version
// does not define is an error of the constructor, not a panic.
func TestAVersionWithoutTheClusterIsAnError(t *testing.T) {
	t.Parallel()
	none := derived(func(*schema.VersionProfile) *spec.Cluster { return nil }, specserver.Selection{})
	if _, err := none.At(versiontest.Profile()); !errors.Is(err, specserver.ErrNoDefinition) {
		t.Errorf("the elements: %v, want %v", err, specserver.ErrNoDefinition)
	}
	if _, err := newScalar(versiontest.Profile(), none, struct {
		contract.FloatMeasurementSource
	}{}, scale{}); !errors.Is(err, specserver.ErrNoDefinition) {
		t.Errorf("a scalar server: %v, want %v", err, specserver.ErrNoDefinition)
	}
	if _, err := boundServer(versiontest.Profile(), none); !errors.Is(err, specserver.ErrNoDefinition) {
		t.Errorf("a bound server: %v, want %v", err, specserver.ErrNoDefinition)
	}
}
