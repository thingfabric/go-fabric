// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestRequestorSignalNeedsAPeer holds every signal to a peer's node
// session, its fabric read through contract.Subject.FabricView: a
// subject built by hand with a fabric but no peer's auth mode has no
// session and fails, as the node itself and a group message do.
func TestRequestorSignalNeedsAPeer(t *testing.T) {
	t.Parallel()
	r, err := camera.NewRequestor(camera.RequestorConfig{Version: versiontest.Profile(), Port: &recorder{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []contract.Subject{
		{Fabric: 1, NodeID: 7},
		{AuthMode: datatype.AuthModeInternal, Fabric: 1, NodeID: 7},
		{AuthMode: datatype.AuthModeGroup, Fabric: 1, NodeID: 7},
	} {
		for _, c := range commandCases {
			if err := c.invoke(contract.WithSubject(context.Background(), s), r, 3); specserver.StatusOf(err) != contract.StatusFailure {
				t.Errorf("%s as %+v: %v, want FAILURE", c.name, s, err)
			}
		}
	}
}
