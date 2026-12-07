// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package measurement

import (
	"fmt"
	"sync"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// HeldBooleanStateConfig carries the construction parameters of a
// [HeldBooleanState].
type HeldBooleanStateConfig struct {
	// Features is the FeatureMap; ChangeEvent (CHGEVENT) emits StateChange.
	Features bsdef.Feature
}

// HeldBooleanState is the BooleanState server that holds StateValue
// itself — matter.js's BooleanStateServer: the host sets StateValue (the
// typed Set), and with the ChangeEvent feature every change emits
// StateChange carrying the new value
// (packages/node/src/behaviors/boolean-state/BooleanStateServer.ts:20-28,
// reactTo stateValue$Changed). The store's four typed interfaces are
// promoted; the server learns its endpoint at reassembly (SetEndpoint).
//
// The host's sets — [HeldBooleanState.Set], [HeldBooleanState.SetAttributes]
// and [HeldBooleanState.SetAttributesFrom] — are serialised with the event
// each emits, so StateChange carries the value its own set stored, also
// when two host goroutines set StateValue at once (R2-P6-conc-1462).
type HeldBooleanState struct {
	*specserver.Server
	emits bool
	// setMu serialises a set with the StateChange it emits.
	setMu sync.Mutex
}

// Compile-time assertions.
var (
	_ specserver.AttributeSetter   = (*HeldBooleanState)(nil)
	_ specserver.CommandRegistrar  = (*HeldBooleanState)(nil)
	_ specserver.EventEmitting     = (*HeldBooleanState)(nil)
	_ specserver.BeforeWriteSetter = (*HeldBooleanState)(nil)
	_ contract.EventReceiver       = (*HeldBooleanState)(nil)
)

// NewHeldBooleanState builds the server, StateValue false.
func NewHeldBooleanState(cfg HeldBooleanStateConfig) (*HeldBooleanState, error) {
	srv, err := specserver.New(bsdef.Definition, specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{})
	if err != nil {
		return nil, fmt.Errorf("measurement: BooleanState: %w", err)
	}
	return &HeldBooleanState{Server: srv, emits: srv.Emits(bsdef.EventStateChange)}, nil
}

// Set is [specserver.Server.Set], serialised with the StateChange it emits.
func (s *HeldBooleanState) Set(attrID datatype.AttributeID, value any) error {
	return s.SetAttributesFrom(contract.OriginHostSet, specbase.Values{attrID: value})
}

// SetAttributes implements [specserver.AttributeSetter]
// ([specserver.Server.SetAttributes]), serialised with the StateChange it emits.
func (s *HeldBooleanState) SetAttributes(patch specserver.Patch) error {
	return s.SetAttributesFrom(contract.OriginHostSet, patch)
}

// SetAttributesFrom is [specserver.Server.SetAttributesFrom]; with ChangeEvent a
// change of StateValue then emits StateChange with the value this set
// stored.
func (s *HeldBooleanState) SetAttributesFrom(origin contract.Origin, patch specserver.Patch) error {
	return s.SetAttributesKept(origin, patch, nil)
}

// SetAttributesKept is [specserver.Server.SetAttributesKept], serialised
// with the StateChange it emits as [HeldBooleanState.SetAttributesFrom] is:
// the promoted method would store without the event.
func (s *HeldBooleanState) SetAttributesKept(origin contract.Origin, patch specserver.Patch, keep func()) error {
	values := patch.AttributeValues()
	s.setMu.Lock()
	defer s.setMu.Unlock()
	before, _ := s.Value(bsdef.AttrStateValue)
	if err := s.Server.SetAttributesKept(origin, specbase.Values(values), keep); err != nil {
		return err
	}
	if !s.emits {
		return nil
	}
	after, _ := s.Value(bsdef.AttrStateValue)
	if after == before {
		return nil
	}
	on, _ := after.(bool)
	_ = s.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: on})
	return nil
}
