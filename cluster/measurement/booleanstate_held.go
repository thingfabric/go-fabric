// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	// Source, optional, is the reading StateValue follows: the host's
	// classified data point ([contract.MeasurementContact],
	// [contract.MeasurementLeak]) in place of the host's own Set. See
	// [HeldBooleanState] for when it is read.
	Source contract.BoolMeasurementSource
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
//
// With a [HeldBooleanStateConfig].Source the server is the one the
// measurement classes Contact and Leak materialise: StateValue starts at
// the source's reading, and while the bridge serves the server (from
// MatterStart to MatterClose) every notification of a source that is a
// [contract.ChangeNotifier] stores the source's reading as the host's
// Set does — the reading, false while the source observes none. The
// event follows the attribute, as without a source: a reading equal to
// StateValue emits nothing. The description marks the server as one the
// endpoint keeps ([contract.ClusterDescription].KeepInstance), so the
// value held survives every materialisation.
type HeldBooleanState struct {
	*specserver.Server
	emits bool
	feed  sourceFeed
	// mu guards the StateValue kept last, the StateChange events queued
	// and not yet emitted, and whether a store's caller is emitting them.
	// It is taken under the server's lock (keep) and never held across a
	// call of the server.
	mu       sync.Mutex
	kept     bool
	queue    []stateChange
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

// stateChange is one StateChange queued: the value stored and the
// context of the store that stored it, which the event is emitted under.
type stateChange struct {
	ctx context.Context
	on  bool
}

// NewHeldBooleanState builds the server, StateValue false.
func NewHeldBooleanState(cfg HeldBooleanStateConfig) (*HeldBooleanState, error) {
	h := &HeldBooleanState{}
	sc := specserver.Config{AroundStore: h.aroundStore}
	if cfg.Source != nil {
		// no request: the assembly-time read of the initial value.
		sc.Initial = map[datatype.AttributeID]any{bsdef.AttrStateValue: stateValueOf(context.Background(), cfg.Source)}
		h.feed = sourceFeed{src: cfg.Source, store: func(ctx context.Context) {
			_ = h.Set(ctx, bsdef.AttrStateValue, stateValueOf(ctx, cfg.Source))
		}}
	}
	srv, err := specserver.New(bsdef.Definition, specserver.Selection{Features: uint32(cfg.Features)}, sc)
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
// emits what is queued once its store returned (drain), under the
// store's ctx.
func (s *HeldBooleanState) aroundStore(ctx context.Context, _ specserver.StoreCall, store func(keep func(stored specserver.Siblings)) error) error {
	if !s.emits {
		return store(nil)
	}
	err := store(func(stored specserver.Siblings) { s.keep(ctx, stored) })
	s.drain()
	return err
}

// keep queues StateChange when the stored StateValue differs from the one
// kept last. It runs under the server's lock, in the hold that stores the
// value, so the queue is in the order of the stores; the event is emitted
// under ctx, the store's.
func (s *HeldBooleanState) keep(ctx context.Context, stored specserver.Siblings) {
	v, _ := stored(bsdef.AttrStateValue)
	on, _ := v.(bool)
	s.mu.Lock()
	defer s.mu.Unlock()
	if on == s.kept {
		return
	}
	s.kept = on
	s.queue = append(s.queue, stateChange{ctx: ctx, on: on})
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
		next := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		emitting = true
		_ = s.EmitEvent(next.ctx, bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: next.on}) //nolint:contextcheck // the queued store's own context
		emitting = false
		s.mu.Lock()
	}
	// Ended in the hold that found the queue empty: a store queued after
	// it finds no caller emitting and emits itself.
	s.draining = false
	s.mu.Unlock()
}

// stateValueOf is the StateValue of src's reading: false while it observes
// none, as the attribute is not nullable. src is read under ctx.
func stateValueOf(ctx context.Context, src contract.BoolMeasurementSource) bool {
	v, observed := src.MatterBoolValue(ctx)
	return v && observed
}

// MatterStart implements [contract.Lifecycle]: with a source, it stores
// the source's reading and follows the source's notifications until
// MatterClose. Idempotent: the bridge starts the servers it serves at
// every reassembly. The source is read, and its readings stored, under
// ctx (a notification's under the notification's).
func (s *HeldBooleanState) MatterStart(ctx context.Context) error {
	s.feed.start(ctx)
	return s.Server.MatterStart(ctx)
}

// MatterClose implements [contract.Lifecycle]: it stops following the
// source and disarms the server's deferred reports.
func (s *HeldBooleanState) MatterClose(ctx context.Context) error {
	s.feed.stop()
	return s.Server.MatterClose(ctx)
}

// MatterDescribe implements [contract.ClusterServer]: with a source the
// description marks the server as one the endpoint keeps
// ([contract.ClusterDescription].KeepInstance) — StateValue is state of
// its own, and the event follows its changes.
func (s *HeldBooleanState) MatterDescribe() contract.ClusterDescription {
	d := s.Server.MatterDescribe()
	d.KeepInstance = s.feed.src != nil
	return d
}
