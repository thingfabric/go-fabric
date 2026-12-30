// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// panickingParticipant is a host's fail-safe participant that panics.
type panickingParticipant struct{ orderParticipant }

func (*panickingParticipant) OnFailSafeExpired(context.Context, datatype.FabricIndex) {
	panic("participant")
}

func (*panickingParticipant) OnCommissioningComplete(context.Context, datatype.FabricIndex) {
	panic("participant")
}

// TestAPanicOfOneParticipantLeavesTheOthersTheirTurn: a participant that
// panics at the fail-safe's end, by its commit or its expiry, does not keep
// the ones after it from committing or reverting.
func TestAPanicOfOneParticipantLeavesTheOthersTheirTurn(t *testing.T) {
	t.Parallel()
	n, _, _ := failSafeOrderNode(t)
	var noted []string
	note := func(s string) { noted = append(noted, s) }
	n.failSafe.mu.Lock()
	n.failSafe.root = nil
	n.failSafe.participants = []FailSafeParticipant{&panickingParticipant{orderParticipant{"panics", note}}, &orderParticipant{"second", note}}
	n.failSafe.mu.Unlock()
	n.failSafe.completed(t.Context(), 1)
	n.failSafe.expired(t.Context(), 1)
	if want := []string{"second committed", "second reverted"}; !slices.Equal(noted, want) {
		t.Errorf("after a panic: %v, want %v", noted, want)
	}
}

// fabricState is a server's removal contract; one that panics does so in
// both methods.
type fabricState struct {
	contract.ClusterServer
	panics bool
	held   []datatype.FabricIndex
}

func (s *fabricState) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	if s.panics {
		panic("server")
	}
	s.held = slices.DeleteFunc(s.held, func(f datatype.FabricIndex) bool { return f == fabricIndex })
	return nil
}

func (s *fabricState) MatterHeldFabrics() []datatype.FabricIndex {
	if s.panics {
		panic("server")
	}
	return slices.Clone(s.held)
}

// TestAPanicOfOneServerLeavesTheOthersStateToGo: a removed fabric's state
// goes from every server but the one that panics, at the removal and when
// the topology is reconciled.
func TestAPanicOfOneServerLeavesTheOthersStateToGo(t *testing.T) {
	t.Parallel()
	const gone datatype.FabricIndex = 9 // no row of the store
	n, _, _ := failSafeOrderNode(t)
	for name, drop := range map[string]func(context.Context, *endpoint.Topology){
		"removal": func(ctx context.Context, _ *endpoint.Topology) { n.dropFabricState(ctx, gone) },
		"reconcile": func(ctx context.Context, _ *endpoint.Topology) {
			n.reconcileFabricState(ctx, nil)
		},
	} {
		first, second := &fabricState{panics: true}, &fabricState{held: []datatype.FabricIndex{gone}}
		n.aggServers = []contract.ClusterServer{first, second}
		drop(t.Context(), nil)
		if len(second.held) != 0 {
			t.Errorf("%s: the server after the panicking one still holds %v", name, second.held)
		}
	}
}
