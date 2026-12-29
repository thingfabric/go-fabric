// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"context"
	"fmt"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// HeldBooleanStateConfig carries the construction parameters of a
// [HeldBooleanState].
type HeldBooleanStateConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
// StateValue at once. No lock is held across the store: a change listener
// that sets StateValue again runs its own store.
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
	// events are the StateChange events of the stores, told in the stores'
	// order.
	events outbox.Queue
	// kept is the StateValue stored last. Only the store's keep step reads
	// and writes it, under the server's lock.
	kept bool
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
	if err := versiondef.Check(cfg.Version, "measurement.HeldBooleanStateConfig"); err != nil {
		return nil, err
	}
	h := &HeldBooleanState{}
	sc := specserver.Config{AroundStore: h.aroundStore}
	if cfg.Source != nil {
		// no request: the assembly-time read of the initial value.
		sc.Initial = map[datatype.AttributeID]any{bsdef.AttrStateValue: stateValueOf(context.Background(), cfg.Source)}
		h.feed = sourceFeed{src: cfg.Source, store: func(ctx context.Context) {
			_ = h.Set(ctx, bsdef.AttrStateValue, stateValueOf(ctx, cfg.Source))
		}}
	}
	srv, err := specserver.New(bsdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, sc)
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
// emits what is queued once its store returned, under the store's ctx.
func (s *HeldBooleanState) aroundStore(ctx context.Context, _ specserver.StoreCall, store func(keep func(stored specserver.Siblings)) error) error {
	if !s.emits {
		return store(nil)
	}
	err := store(func(stored specserver.Siblings) { s.keep(ctx, stored) })
	s.events.Deliver(contract.SubjectOf(ctx).IsPeer())
	return err
}

// keep queues StateChange when the stored StateValue differs from the one
// kept last. It runs under the server's lock, in the hold that stores the
// value, so the queue is in the order of the stores; the event is emitted
// under ctx, the store's.
func (s *HeldBooleanState) keep(ctx context.Context, stored specserver.Siblings) {
	v, _ := stored(bsdef.AttrStateValue)
	on, _ := v.(bool)
	if on == s.kept {
		return
	}
	s.kept = on
	s.events.Add(func() {
		_ = s.EmitEvent(ctx, bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: on})
	})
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
