// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetIsOneCommit: one host SetAttributes that changes several of
// OperationalState, OperationalError, PhaseList, CurrentPhase and
// CountdownTime is one commit — the change listeners hear one Change.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		values map[datatype.AttributeID]any
	}{
		{"an error and its state", map[datatype.AttributeID]any{
			opdef.AttrOperationalError: opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume},
			opdef.AttrOperationalState: uint8(opstate.StateError),
		}},
		{"phases, a phase, a state and a countdown", map[datatype.AttributeID]any{
			opdef.AttrPhaseList:        []string{"wash", "rinse"},
			opdef.AttrCurrentPhase:     uint8(1),
			opdef.AttrOperationalState: uint8(opstate.StateStopped),
			opdef.AttrCountdownTime:    uint32(60),
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, err := opstate.NewOperationalState(opstate.Config{
				Version:    versiontest.Profile(),
				States:     []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StateError}},
				State:      opstate.StateRunning,
				Attributes: []datatype.AttributeID{opdef.AttrCountdownTime},
				Clock:      clocktest.New(time.Unix(0, 0)),
			})
			if err != nil {
				t.Fatal(err)
			}
			paritytest.SetIsOneCommit(t, "*opstate.Server", srv, c.values)
		})
	}
}
