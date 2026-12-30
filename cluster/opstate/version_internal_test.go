// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestAVersionWithoutTheClusterIsAnError: a server of a cluster its version
// does not define is an error of the constructor.
func TestAVersionWithoutTheClusterIsAnError(t *testing.T) {
	t.Parallel()
	v := baseVariant
	v.define = func(*schema.VersionProfile) *spec.Cluster { return nil }
	if _, err := newServer(v, Config{Version: versiontest.Profile()}); !errors.Is(err, specserver.ErrNoDefinition) {
		t.Errorf("newServer: %v, want %v", err, specserver.ErrNoDefinition)
	}
}
