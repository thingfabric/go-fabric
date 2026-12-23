// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
)

// TestHandleNilHandsTheCommandBack: a handler registered with Handle
// answers the command in place of the server's own logic, and Handle(nil)
// hands the command back to it.
func TestHandleNilHandsTheCommandBack(t *testing.T) {
	t.Parallel()
	srv, _, h := newEmittingServer(t, closuredef.FeaturePositioning)
	srv.SetMainState(context.Background(), closuredef.MainStateMoving) // so the server's own Stop reaches the mover
	var ran []string
	if err := srv.Handle(closuredef.CmdStop, func(context.Context, any) (any, error) { ran = append(ran, "Handle"); return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil); err != nil || len(ran) != 1 || ran[0] != "Handle" {
		t.Errorf("Stop with a host handler: %v, ran %v; want Handle's", err, ran)
	}
	if err := srv.Handle(closuredef.CmdStop, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil); err != nil || len(ran) != 1 || h.stopped != 1 {
		t.Errorf("Stop after Handle(nil): %v, ran %v, mover stops %d; want the server's own Stop", err, ran, h.stopped)
	}
}
