// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/contract"
)

// overlapHost answers Stop at once and holds Pause until release; each
// moves the state through the host setter with the command's context, as a
// device's handler does.
type overlapHost struct {
	srv     *opstate.Server
	entered chan struct{}
	release chan struct{}
}

func (h *overlapHost) HandleOperationalCommand(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
	switch cmd {
	case opstate.CommandPause:
		close(h.entered)
		<-h.release
		if err := h.srv.SetOperationalState(ctx, opstate.StatePaused); err != nil {
			return opstate.ErrorState{}, err
		}
		// The device's own report, from elsewhere while the command runs.
		return opstate.ErrorState{}, h.srv.SetOperationalState(context.Background(), opstate.StateRunning)
	default:
		return opstate.ErrorState{}, h.srv.SetOperationalState(ctx, opstate.StateStopped)
	}
}

// TestACommandThatEndsKeepsAnotherCommandsOrigin: the changes a
// command's handler makes are the command's, though another command
// ended while it ran, and a report made without the command's context
// is the host's, though the command still runs.
func TestACommandThatEndsKeepsAnotherCommandsOrigin(t *testing.T) {
	t.Parallel()
	h := &overlapHost{entered: make(chan struct{}), release: make(chan struct{})}
	srv, err := opstate.NewOperationalState(opstate.Config{
		Version: versiontest.Profile(),
		Handler: h, Commands: []datatype.CommandID{opdef.CmdPause, opdef.CmdResume, opdef.CmdStop},
		States: []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StatePaused}, {ID: opstate.StateError}},
		State:  opstate.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	var mu sync.Mutex
	var origins []contract.Origin
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		origins = append(origins, c.Origin)
		mu.Unlock()
	})
	paused := make(chan error, 1)
	go func() {
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdPause, nil)
		paused <- err
	}()
	<-h.entered
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStop, nil); err != nil {
		t.Fatal(err)
	}
	close(h.release)
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []contract.Origin{contract.OriginCommand, contract.OriginCommand, contract.OriginHostSet}; !slices.Equal(origins, want) {
		t.Errorf("origins %v, want Stop's, Pause's and the device's %v", origins, want)
	}
}
