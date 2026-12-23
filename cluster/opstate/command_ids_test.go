// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/datatype"
)

// TestCommandsRefuseAnIDTheClusterFamilyDoesNotDefine: Config.Commands
// takes the command ids of the cluster family; any other id is
// ErrCommandNotAllowed.
func TestCommandsRefuseAnIDTheClusterFamilyDoesNotDefine(t *testing.T) {
	t.Parallel()
	_, err := opstate.NewOperationalState(opstate.Config{
		Handler: &device{}, Commands: []datatype.CommandID{0x7F}, States: washerStates,
	})
	if !errors.Is(err, opstate.ErrCommandNotAllowed) {
		t.Fatalf("err = %v, want ErrCommandNotAllowed", err)
	}
	srv, err := opstate.NewOperationalState(opstate.Config{States: washerStates})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(context.Background()); err != nil {
		t.Errorf("MatterStart: %v", err)
	}
}
