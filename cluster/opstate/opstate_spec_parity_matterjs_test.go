// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package opstate_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	rvcdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServerMatchesTheGeneratedDefinition holds both derivations, bare
// and with every optional element, against matter.js
// operational-state.element.ts and rvc-operational-state.element.ts
// (spectest.CheckServer).
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	all := []opstate.StateEntry{
		{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StatePaused}, {ID: opstate.StateError},
	}
	rvcAll := append([]opstate.StateEntry{{ID: opstate.StateSeekingCharger}}, all...)
	for _, cfg := range []opstate.Config{
		{States: all[3:], State: opstate.StateError},
		{
			Handler: &device{}, Commands: []datatype.CommandID{opdef.CmdPause, opdef.CmdResume, opdef.CmdStop, opdef.CmdStart},
			States: all, State: opstate.StateStopped, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime}, Events: []datatype.EventID{opdef.EventOperationCompletion},
		},
	} {
		srv, err := opstate.NewOperationalState(cfg)
		if err != nil {
			t.Fatal(err)
		}
		spectest.CheckServer(t, srv, opdef.Definition, 0)
	}
	for _, cfg := range []opstate.Config{
		{States: all[3:], State: opstate.StateError},
		{
			Handler: &device{}, Commands: []datatype.CommandID{opdef.CmdPause, opdef.CmdResume, rvcdef.CmdGoHome},
			States: rvcAll, State: opstate.StateStopped, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime}, Events: []datatype.EventID{opdef.EventOperationCompletion},
		},
	} {
		srv, err := opstate.NewRvcOperationalState(cfg)
		if err != nil {
			t.Fatal(err)
		}
		spectest.CheckServer(t, srv, rvcdef.Definition, 0)
	}
}

// TestLimitsMatchTheDefinition pins the exported limits against the
// element's constraints.
func TestLimitsMatchTheDefinition(t *testing.T) {
	t.Parallel()
	phases := opdef.Definition.Attribute(opdef.AttrPhaseList).Constraint
	countdown := opdef.Definition.Attribute(opdef.AttrCountdownTime).Constraint
	label := opdef.ErrorStateStructDef.Fields[1].Constraint
	for _, c := range []struct {
		name string
		b    *spec.Bound
		want int64
	}{
		{"PhaseList entries", phases.Max, opstate.PhaseListMaxEntries},
		{"PhaseList entry bytes", phases.Entry.Max, opstate.PhaseMaxBytes},
		{"CountdownTime", countdown.Max, int64(opstate.CountdownTimeMax)},
		{"ErrorStateLabel", label.Max, opstate.LabelMaxBytes},
	} {
		if c.b == nil || c.b.Int != c.want {
			t.Errorf("%s: definition %+v, exported %d", c.name, c.b, c.want)
		}
	}
}
