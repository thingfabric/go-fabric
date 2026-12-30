// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package energy

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ElectricalGridConditions (0x00A0). Its chip rules are in
// src/app/clusters/electrical-grid-conditions-server/
// electrical-grid-conditions-server.cpp, cited below by line.

// GridConditionsConfig carries the construction parameters.
type GridConditionsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features egc.Feature
}

// GridConditionsServer implements [contract.ClusterServer] for
// ElectricalGridConditions. LocalGenerationAvailable is writable with
// View privilege, as the generated definition states (RW VO); the
// CurrentConditions checks and the CurrentConditionsChanged event are
// chip's.
type GridConditionsServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	srv *specserver.Server

	// mu guards endpoint and orders CurrentConditions' stores and their
	// events. Nothing is told under it, so an observer or an event hook may
	// call the server back: the store goes through a [specserver.Tx]
	// committed after mu is released, and CurrentConditionsChanged is
	// raised into events, emitted after mu is released in the order raised.
	mu       sync.Mutex
	events   eventQueue
	endpoint datatype.EndpointNumber
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*GridConditionsServer)(nil)
	_ contract.ClusterDataVersion      = (*GridConditionsServer)(nil)
	_ contract.AttributeChangeNotifier = (*GridConditionsServer)(nil)
	_ contract.EventReceiver           = (*GridConditionsServer)(nil)
)

// NewElectricalGridConditions builds an ElectricalGridConditions server.
// LocalGenerationAvailable and CurrentConditions start null and
// ForecastConditions empty, as chip's instance starts
// (electrical-grid-conditions-server.h:90-92). CurrentConditionsChanged
// is emitted: chip generates it on every CurrentConditions change
// (electrical-grid-conditions-server.cpp:156-157).
func NewElectricalGridConditions(cfg GridConditionsConfig) (*GridConditionsServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.GridConditionsConfig"); err != nil {
		return nil, err
	}
	initial := map[datatype.AttributeID]any{
		egc.AttrLocalGenerationAvailable: nil,
		egc.AttrCurrentConditions:        nil,
	}
	if cfg.Features&egc.FeatureForecasting != 0 {
		initial[egc.AttrForecastConditions] = spec.List[egc.ElectricalGridConditionsStruct]{}
	}
	srv, err := specserver.New(egc.Definition(cfg.Version),
		specserver.Selection{Features: uint32(cfg.Features), Events: []datatype.EventID{egc.EventCurrentConditionsChanged}},
		specserver.Config{Initial: initial})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return &GridConditionsServer{Elements: srv.Elements, SelfHeld: specserver.NewSelfHeld(srv), srv: srv}, nil
}

// SetLocalGenerationAvailable records LocalGenerationAvailable; nil is
// null (electrical-grid-conditions-server.cpp:107-129).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *GridConditionsServer) SetLocalGenerationAvailable(ctx context.Context, available *bool) error {
	ctx = hostcall.Enter(ctx)
	return s.setLocalGenerationAvailable(ctx, nil, available)
}

// setLocalGenerationAvailable is
// [GridConditionsServer.SetLocalGenerationAvailable] as a part of the host
// set tx collects; nil outside one.
func (s *GridConditionsServer) setLocalGenerationAvailable(ctx context.Context, tx *specserver.Tx, available *bool) error {
	if available == nil {
		return s.set(ctx, tx, egc.AttrLocalGenerationAvailable, nil)
	}
	return s.set(ctx, tx, egc.AttrLocalGenerationAvailable, *available)
}

// validGridConditions holds a conditions entry to chip's checks: both
// carbon levels in the enum, PeriodStart not after a non-null PeriodEnd
// (electrical-grid-conditions-server.cpp:133-150).
func validGridConditions(c egc.ElectricalGridConditionsStruct) error {
	if c.GridCarbonLevel > egc.ThreeLevelHigh || c.LocalCarbonLevel > egc.ThreeLevelHigh {
		return spec.Errorf(contract.StatusConstraintError, "energy: ElectricalGridConditions: carbon level outside the enum")
	}
	if !c.PeriodEnd.Null && c.PeriodStart > c.PeriodEnd.Value {
		return spec.Errorf(contract.StatusConstraintError, "energy: ElectricalGridConditions: PeriodEnd before PeriodStart")
	}
	return nil
}

// SetCurrentConditions records CurrentConditions — nil is null — and
// emits CurrentConditionsChanged carrying them
// (electrical-grid-conditions-server.cpp:131-177). Conditions chip's
// checks refuse leave the attribute as it was.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *GridConditionsServer) SetCurrentConditions(ctx context.Context, c *egc.ElectricalGridConditionsStruct) error {
	ctx = hostcall.Enter(ctx)
	return s.setCurrentConditions(ctx, nil, c)
}

// setCurrentConditions is [GridConditionsServer.SetCurrentConditions] as a
// part of the host set tx collects; nil outside one.
func (s *GridConditionsServer) setCurrentConditions(ctx context.Context, tx *specserver.Tx, c *egc.ElectricalGridConditionsStruct) (err error) {
	event := egc.CurrentConditionsChangedEvent{CurrentConditions: spec.NullOf[egc.ElectricalGridConditionsStruct]()}
	var stored any
	if c != nil {
		if err := validGridConditions(*c); err != nil {
			return err
		}
		stored = *c
		event.CurrentConditions = spec.ValueOf(*c)
	}
	// Nothing is told under mu (reentry): the stores go through tx, and
	// the event is raised into events ([eventQueue]). The call's own tx is
	// committed after mu is released and the event emitted after it, an
	// emit error the call's; a caller's tx — the host set SetAttributes
	// collects — is committed by that caller, which emits after it.
	if tx == nil {
		tx = s.srv.Begin(ctx)
		defer func() {
			tx.Commit()
			err = errors.Join(err, s.events.emit(ctx, s.srv))
		}()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.set(ctx, tx, egc.AttrCurrentConditions, stored); err != nil {
		return err
	}
	return s.events.raise(ctx, s.srv, egc.EventCurrentConditionsChanged, event)
}

// SetForecastConditions records ForecastConditions, FORE only
// (electrical-grid-conditions-server.cpp:179-188; the read refuses the
// attribute without the feature, :68-73). chip stores the list as given;
// the generated server holds it to the definition's constraints — the
// carbon levels' enum and at most 56 entries — but not to
// SetCurrentConditions' period rule: an entry whose PeriodEnd is not after
// its PeriodStart, and entries out of order, are stored (kept as chip's).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *GridConditionsServer) SetForecastConditions(ctx context.Context, forecast []egc.ElectricalGridConditionsStruct) error {
	ctx = hostcall.Enter(ctx)
	return s.setForecastConditions(ctx, nil, forecast)
}

// setForecastConditions is [GridConditionsServer.SetForecastConditions] as
// a part of the host set tx collects; nil outside one.
func (s *GridConditionsServer) setForecastConditions(ctx context.Context, tx *specserver.Tx, forecast []egc.ElectricalGridConditionsStruct) error {
	if !s.HasFeature(egc.FeatureForecasting) {
		return errors.New("energy: ElectricalGridConditions: ForecastConditions needs the Forecasting feature")
	}
	return s.set(ctx, tx, egc.AttrForecastConditions, append([]egc.ElectricalGridConditionsStruct{}, forecast...))
}

// --- plumbing -------------------------------------------------------------

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (s *GridConditionsServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *GridConditionsServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *GridConditionsServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *GridConditionsServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *GridConditionsServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *GridConditionsServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite stores a LocalGenerationAvailable write the definition
// accepts.
//
// It names the attributes the generated server's write changed.
func (s *GridConditionsServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke answers every command: the cluster has none.
func (s *GridConditionsServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields) // a host's handler first ([specserver.SelfHeld.Handle])
}

// set stores v for attrID as the host's, as a part of the host set tx
// collects; nil outside one.
func (s *GridConditionsServer) set(ctx context.Context, tx *specserver.Tx, attrID datatype.AttributeID, v any) error {
	return setIn(ctx, s.srv, tx, contract.OriginHostSet, wireValues(map[datatype.AttributeID]any{attrID: v}))
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] GridConditionsServer wraps, whose lifecycle a type assertion on GridConditionsServer
// would not otherwise find.
func (s *GridConditionsServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] GridConditionsServer wraps, so its quieter attributes' timers end
// with the server.
func (s *GridConditionsServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
