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
// SetAttributesFrom, SetAttributesKept, a [specserver.Tx]'s Set — and a
// change of StateValue queues its StateChange in the hold that stores it,
// so the events go out in the order of the stores and each carries the
// value its own store stored, also when two host goroutines set
// StateValue at once (R2-P6-conc-1462). No lock is held across the store:
// a change listener that sets StateValue again runs its own store
// (review PR 2, C-1).
type HeldBooleanState struct {
	*specserver.Server
	emits bool
	// mu guards the StateValue kept last, the StateChange events queued
	// and not yet emitted, and whether a store's caller is emitting them.
	// It is taken under the server's lock (keep) and never held across a
	// call of the server.
	mu       sync.Mutex
	kept     bool
	queue    []bool
	draining bool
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
	v, _ := srv.Value(bsdef.AttrStateValue)
	h.kept, _ = v.(bool)
	return h, nil
}

// aroundStore is the server's reaction to every store
// ([specserver.Config.AroundStore]): with ChangeEvent a change of
// StateValue queues StateChange in the store's hold (keep), and the call
// emits what is queued once its store returned (drain).
func (s *HeldBooleanState) aroundStore(_ context.Context, _ specserver.StoreCall, store func(keep func(stored specserver.Siblings)) error) error {
	if !s.emits {
		return store(nil)
	}
	err := store(s.keep)
	s.drain()
	return err
}

// keep queues StateChange when the stored StateValue differs from the one
// kept last. It runs under the server's lock, in the hold that stores the
// value, so the queue is in the order of the stores.
func (s *HeldBooleanState) keep(stored specserver.Siblings) {
	v, _ := stored(bsdef.AttrStateValue)
	on, _ := v.(bool)
	s.mu.Lock()
	defer s.mu.Unlock()
	if on == s.kept {
		return
	}
	s.kept = on
	s.queue = append(s.queue, on)
}

// drain emits the queued StateChange events in order. One caller emits at
// a time; a store made meanwhile — from a change listener, an event
// receiver or another goroutine — leaves its event to that caller, which
// emits until the queue is empty, so no event overtakes an earlier one.
func (s *HeldBooleanState) drain() {
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		return
	}
	s.draining = true
	emitting := false
	defer func() {
		// A panicking emitter: the next store's caller emits the rest.
		if emitting {
			s.mu.Lock()
			s.draining = false
			s.mu.Unlock()
		}
	}()
	for len(s.queue) > 0 {
		on := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		emitting = true
		_ = s.EmitEvent(bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: on})
		emitting = false
		s.mu.Lock()
	}
	// Ended in the hold that found the queue empty: a store queued after
	// it finds no caller emitting and emits itself.
	s.draining = false
	s.mu.Unlock()
}
