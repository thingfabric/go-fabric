// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cover

import (
	"context"
	"fmt"
	"maps"
	"slices"

	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces ([specserver.AttributeSetter],
// [specserver.CommandRegistrar], [specserver.EventEmitting], [specserver.BeforeWriteSetter]).
var (
	_ specserver.AttributeSetter   = (*WindowCoveringServer)(nil)
	_ specserver.CommandRegistrar  = (*WindowCoveringServer)(nil)
	_ specserver.EventEmitting     = (*WindowCoveringServer)(nil)
	_ specserver.BeforeWriteSetter = (*WindowCoveringServer)(nil)
	_ contract.EventReceiver       = (*WindowCoveringServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing, each value checked against its attribute's type and
// constraint, stored without the [Mover] and reported as
// [WindowCoveringServer.SetCurrentPosition],
// [WindowCoveringServer.SetTargetPosition] and
// [WindowCoveringServer.SetOperationalStatus] report — no write veto. The
// held attributes are the served axes' CurrentPosition…Percent100ths and
// TargetPosition…Percent100ths (null is an unknown position or target,
// which reads null until a value is set — matter.js's state takes null,
// the attributes are "X", window-covering-cluster.element.ts:59-64,
// :71-76 at effbe2151), OperationalStatus and Mode (stored as given;
// ConfigStatus follows it). A position set while a simulated
// travel runs does not stop it: the next step counts on from it, and the
// last one stores the target. A matter.js transition goes on after a state
// write too, unless the write holds its target value
// (packages/node/src/behavior/Transitions.ts:946-955 at effbe2151); its step
// writes the value it computed itself (:657-749, :755-777).
//
// ConfigStatus and the deprecated CurrentPosition…Percentage are derived,
// and Type, EndProductType and SafetyStatus are the configuration's: a
// value other than the one they read is refused with [specserver.ErrNotHeld].
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WindowCoveringServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	checked := make(map[datatype.AttributeID]any, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case wcdef.AttrConfigStatus, wcdef.AttrCurrentPositionLiftPercentage, wcdef.AttrCurrentPositionTiltPercentage:
			return fmt.Errorf("%w: windowcovering: attribute 0x%04X is derived", specserver.ErrNotHeld, id)
		case wcdef.AttrType, wcdef.AttrEndProductType, wcdef.AttrSafetyStatus:
			if cur, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), id); v != cur {
				return fmt.Errorf("%w: windowcovering: attribute 0x%04X is the configuration's (%v)", specserver.ErrNotHeld, id, cur)
			}
			continue
		}
		checked[id] = v
	}
	if len(checked) == 0 {
		return nil
	}
	var report []datatype.AttributeID
	s.mu.Lock()
	for _, a := range []*axis{s.lift, s.tilt} {
		if a == nil {
			continue
		}
		if v, ok := checked[a.attrCurrent]; ok && storePosition(&a.current, &a.currentNull, v) {
			report = append(report, a.attrCurrent, a.attrPercentage)
		}
		if v, ok := checked[a.attrTarget]; ok && storePosition(&a.target, &a.targetNull, v) {
			report = append(report, a.attrTarget)
		}
	}
	if v, ok := checked[wcdef.AttrOperationalStatus].(uint8); ok && v != s.operationalStatus {
		s.operationalStatus = v
		report = append(report, wcdef.AttrOperationalStatus)
	}
	if v, ok := checked[wcdef.AttrMode].(uint8); ok && v != s.wcMode {
		before := s.configStatusLocked()
		s.wcMode = v
		report = append(report, wcdef.AttrMode)
		if s.configStatusLocked() != before {
			report = append(report, wcdef.AttrConfigStatus)
		}
	}
	s.mu.Unlock()
	if len(report) > 0 {
		slices.Sort(report)
		s.changes.NotifyFrom(ctx, contract.OriginHostSet, report...)
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar]; fn runs outside the server's
// command queue.
func (s *WindowCoveringServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. WindowCovering defines no event, so
// every event is refused with [specserver.ErrNotEmitted]. ctx is the
// host's, entered.
func (s *WindowCoveringServer) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(hostcall.Enter(ctx), s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *WindowCoveringServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.events.SetEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write of Mode after the definition's and the server's
// checks and before it is stored, with the value written as a uint8.
func (s *WindowCoveringServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
