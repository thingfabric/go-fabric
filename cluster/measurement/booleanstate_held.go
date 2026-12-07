// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package measurement

import (
	"context"
	"fmt"
	"sync"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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
// With ChangeEvent every store runs through the server's reaction
// ([specserver.Config.AroundStore]) — Set, SetAttributes,
// SetAttributesFrom, SetAttributesKept, a [specserver.Tx]'s Set — and is
// serialised with the event it emits, so StateChange carries the value
// its own store stored, also when two host goroutines set StateValue at
// once (R2-P6-conc-1462).
type HeldBooleanState struct {
	*specserver.Server
	emits bool
	// setMu serialises a store with the StateChange it emits.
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
	h := &HeldBooleanState{}
	srv, err := specserver.New(bsdef.Definition, specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{AroundStore: h.aroundStore})
	if err != nil {
		return nil, fmt.Errorf("measurement: BooleanState: %w", err)
	}
	h.Server, h.emits = srv, srv.Emits(bsdef.EventStateChange)
	return h, nil
}

// aroundStore is the server's reaction to every store
// ([specserver.Config.AroundStore]): with ChangeEvent a change of
// StateValue emits StateChange with the value this store stored,
// serialised with the store under setMu.
func (s *HeldBooleanState) aroundStore(_ context.Context, _ contract.Origin, _ map[datatype.AttributeID]any, store func() error) error {
	if !s.emits {
		return store()
	}
	s.setMu.Lock()
	defer s.setMu.Unlock()
	before, _ := s.Value(bsdef.AttrStateValue)
	if err := store(); err != nil {
		return err
	}
	after, _ := s.Value(bsdef.AttrStateValue)
	if after == before {
		return nil
	}
	on, _ := after.(bool)
	_ = s.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: on})
	return nil
}
