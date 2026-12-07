// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridgetest_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
)

// TestAttachRequiredPortsUnenforcedACL pins the helper's two refusals: a
// nil bridge (ErrNoBridge) and a started one, whose required ports are
// fixed (bridge.ErrRequiredPortFixed) — the helper returns the attach
// errors rather than ports it did not attach.
func TestAttachRequiredPortsUnenforcedACL(t *testing.T) {
	t.Parallel()
	if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(nil); !errors.Is(err, bridgetest.ErrNoBridge) {
		t.Errorf("nil bridge: err = %v, want ErrNoBridge", err)
	}
	b := newBridge(t)
	ports, err := bridgetest.AttachRequiredPortsUnenforcedACL(b)
	if !errors.Is(err, bridge.ErrRequiredPortFixed) {
		t.Errorf("started bridge: err = %v, want ErrRequiredPortFixed", err)
	}
	if ports != (bridgetest.RequiredPorts{}) {
		t.Errorf("started bridge: ports = %+v, want none", ports)
	}
}
