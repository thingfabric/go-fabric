// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
)

// recordingOps records which method of a declared CommandHandler ran; it
// has every derivation's commands. ErrorStateStruct E is the derivation's.
type recordingOps[E any] struct{ calls *[]string }

func (r recordingOps[E]) record(name string) (E, error) {
	*r.calls = append(*r.calls, name)
	var e E
	return e, nil
}

func (r recordingOps[E]) Pause(context.Context) (E, error)  { return r.record("Pause") }
func (r recordingOps[E]) Stop(context.Context) (E, error)   { return r.record("Stop") }
func (r recordingOps[E]) Start(context.Context) (E, error)  { return r.record("Start") }
func (r recordingOps[E]) Resume(context.Context) (E, error) { return r.record("Resume") }
func (r recordingOps[E]) GoHome(context.Context) (E, error) { return r.record("GoHome") }

// TestOperationalCommandsReachTheirMethod (#47): each command of a
// derivation reaches the CommandHandler method named as it, and a command
// the derivation does not define reaches none.
func TestOperationalCommandsReachTheirMethod(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		handler func(calls *[]string) opstate.CommandHandler
		defined map[opstate.Command]string
	}{
		{"OperationalState", func(calls *[]string) opstate.CommandHandler {
			return opstateHandler(opdef.Declare{CommandHandler: recordingOps[opdef.ErrorStateStruct]{calls}})
		}, map[opstate.Command]string{opstate.CommandPause: "Pause", opstate.CommandStop: "Stop", opstate.CommandStart: "Start", opstate.CommandResume: "Resume"}},
		{"RvcOperationalState", func(calls *[]string) opstate.CommandHandler {
			return rvcOpstateHandler(rvcopdef.Declare{CommandHandler: recordingOps[rvcopdef.ErrorStateStruct]{calls}})
		}, map[opstate.Command]string{opstate.CommandPause: "Pause", opstate.CommandResume: "Resume", opstate.CommandGoHome: "GoHome"}},
		{"OvenCavityOperationalState", func(calls *[]string) opstate.CommandHandler {
			return ovenOpstateHandler(ovendef.Declare{CommandHandler: recordingOps[opdef.ErrorStateStruct]{calls}})
		}, map[opstate.Command]string{opstate.CommandStop: "Stop", opstate.CommandStart: "Start"}},
	}
	all := []opstate.Command{opstate.CommandPause, opstate.CommandStop, opstate.CommandStart, opstate.CommandResume, opstate.CommandGoHome}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, cmd := range all {
				var calls []string
				_, err := tc.handler(&calls).HandleOperationalCommand(context.Background(), cmd)
				want, defined := tc.defined[cmd]
				switch {
				case defined && (err != nil || !slices.Equal(calls, []string{want})):
					t.Errorf("command %d: calls %v, err %v; want %s", cmd, calls, err, want)
				case !defined && (err == nil || len(calls) != 0):
					t.Errorf("command %d the cluster does not define: calls %v, err %v", cmd, calls, err)
				}
			}
		})
	}
	if opstateHandler(opdef.Declare{}) != nil || rvcOpstateHandler(rvcopdef.Declare{}) != nil || ovenOpstateHandler(ovendef.Declare{}) != nil {
		t.Error("a declaration without a CommandHandler gave a handler")
	}
}
