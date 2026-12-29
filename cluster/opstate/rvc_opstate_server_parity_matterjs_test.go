// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/rvc-operational-state/RvcOperationalStateServerTest.ts
// at 2fc8945be. matter.js adds a RoboticVacuumCleanerDevice whose
// RvcOperationalState lists only Error and is in Error (createNode,
// RvcOperationalStateServerTest.ts:17-51); the server implements none of
// the base commands, so pause() throws NotImplementedError. The Go server
// implements the commands its Config names: one built with none answers
// Pause with the IM status of a command the device does not implement,
// UNSUPPORTED_COMMAND, and leaves it out of the AcceptedCommandList.
// "knows methods are methods" is a
// TypeScript type assertion with no runtime (the register names it).
package opstate_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/im"
)

// TestRvcOperationalStateServerParityMatterJS ports the describe
// "RvcOperationalState" (RvcOperationalStateServerTest.ts:53-73).
func TestRvcOperationalStateServerParityMatterJS(t *testing.T) {
	t.Parallel()

	// RvcOperationalStateServerTest.ts:54-61.
	t.Run("supports base commands", func(t *testing.T) {
		t.Parallel()
		srv, err := opstate.NewRvcOperationalState(opstate.Config{
			Version: versiontest.Profile(),
			States:  []opstate.StateEntry{{ID: opstate.StateError}}, State: opstate.StateError,
		})
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(srv.MatterDescribe().AcceptedCommands, opdef.CmdPause) {
			t.Errorf("AcceptedCommandList %v holds Pause the device does not implement", srv.MatterDescribe().AcceptedCommands)
		}
		_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdPause, nil)
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
			t.Fatalf("Pause: %v, want UNSUPPORTED_COMMAND", err)
		}
	})
}
