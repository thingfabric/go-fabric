// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
)

// ready puts a fresh ControlServer, which starts in SetupRequired, into
// Stopped as the host's first report does, so MoveTo is accepted
// (connectedhomeip ClosureControlCluster.cpp:604-610 at 043d5633 refuses
// it in SetupRequired).
func ready(s *closure.ControlServer) *closure.ControlServer {
	s.SetMainState(context.Background(), closuredef.MainStateStopped)
	return s
}
