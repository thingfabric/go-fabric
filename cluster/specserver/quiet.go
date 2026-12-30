// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// quietAttr is the report throttle of one quieter ("Q") attribute a
// [Server] serves.
type quietAttr struct {
	// q carries the context of the change it reports next: the deferred
	// report a timer sends goes out under it ([cluster.Quieter.Changed]),
	// as the change's listeners were told under it.
	q *cluster.Quieter
	// origin is the origin of the change the throttle reports next, null
	// whether the last value it saw was null, and computed whether that
	// change is a Source-computed one ([Server.MarkQuietChanged]), whose
	// version advance waits for the emit; all under Server.mu.
	origin   contract.Origin
	null     bool
	computed bool
}

// initQuiet gives every served quieter attribute its throttle, over clk
// and the definition's [spec.Attribute.QuietInterval].
func (s *Server) initQuiet(clk clock.Clock) {
	for _, id := range s.attrs {
		a := s.def.Attribute(id)
		if !a.Quality.Quieter {
			continue
		}
		if s.quiet == nil {
			s.quiet = map[datatype.AttributeID]*quietAttr{}
		}
		qa := &quietAttr{}
		qa.q = &cluster.Quieter{Clock: clk, Interval: a.QuietInterval, Report: func(ctx context.Context) { s.quietReport(ctx, id, qa) }}
		s.quiet[id] = qa
	}
}

// quietReport is a throttle's emit: the report listeners — the wire's —
// learn of the change, and for a Source-computed change
// ([Server.MarkQuietChanged]) the data version advances now; a stored
// change advanced it when it was stored ([Server.storeWith]). Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:233-265 at
// 2fc8945be: a quieter property's change is not broadcast at the commit
// (:167-172, :245) but on the quiet event's emit (:261-264), where
// advanceVersionFor (:262) advances the version for a dynamic property
// only (behavior/state/managed/Datasource.ts:845-854, :871-879); a stored
// property's change advanced it at the commit, whatever its quality
// (Datasource.ts:1662-1673).
func (s *Server) quietReport(ctx context.Context, attrID datatype.AttributeID, qa *quietAttr) {
	s.mu.Lock()
	origin, computed := qa.origin, qa.computed
	qa.computed = false
	s.mu.Unlock()
	if computed {
		s.tracker().Bump()
	}
	s.changes.ReportFrom(ctx, origin, attrID)
}

// MarkQuietChanged reports a change of a quieter ("Q") attribute the host
// computes on read — served from the [Source], so no Set sees it change —
// as [Server.MarkChanged] reports any other: the change listeners learn of
// it at once, the report listeners and the data version when the
// attribute's throttle emits ([spec.Attribute.QuietInterval]), as the host's
// ([contract.OriginHostSet]) — matter.js advances a dynamic (computed)
// property's version on the quiet emit (ServerBehaviorBacking.ts:261-264,
// Datasource.ts:845-854 at 2fc8945be). An attribute the server does not
// serve is refused ([ErrNotServed]), one without the Q quality too
// ([ErrNotReportable]: [Server.MarkChanged] reports it).
//
// ctx is the host's, entered as [Server.Set] enters it: the Source is read
// under it, and the change's listeners and its deferred report see it. The
// change states no value ([contract.Change].Values), as with
// [Server.MarkChanged].
func (s *Server) MarkQuietChanged(ctx context.Context, attrID datatype.AttributeID) error {
	return s.markQuietChanged(hostcall.Enter(ctx), nil, attrID)
}

// markQuietChanged is [Server.MarkQuietChanged] inside tx, when it
// collects for this server (a [Tx]'s): the change listeners learn of the
// change when the host set commits, and the throttle runs after them
// ([Tx.MarkQuietChanged]). The read of the value is a local one under ctx:
// no accessing fabric may filter what it sees.
func (s *Server) markQuietChanged(ctx context.Context, tx *changetx.Tx, attrID datatype.AttributeID) error {
	if !s.Serves(attrID) {
		return fmt.Errorf("%w: %s does not serve attribute 0x%04X and reports no change of it", ErrNotServed, s.def.Name, attrID)
	}
	qa := s.quiet[attrID]
	if qa == nil {
		return fmt.Errorf("%w: %s attribute 0x%04X is not quieter; report it with MarkChanged", ErrNotReportable, s.def.Name, attrID)
	}
	v, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), attrID)
	s.mu.Lock()
	wasNull := qa.null
	qa.null, qa.origin, qa.computed = v == nil, contract.OriginHostSet, true
	notify := func() {
		s.changes.ChangedValues(ctx, contract.OriginHostSet, nil, attrID)
		qa.q.Changed(ctx, wasNull, v == nil)
	}
	// Inside an open commit the change listeners learn of it once the
	// write left its window, as of a Set there ([Server.MarkChanged]); its
	// version still advances when the throttle emits.
	if open := s.commit; open != nil {
		open.notifies = append(open.notifies, notify)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if tx.Collects(&s.changes) {
		tx.ChangedValues(ctx, contract.OriginHostSet, nil, attrID)
		tx.After(func() { qa.q.Changed(ctx, wasNull, v == nil) })
		return nil
	}
	notify()
	return nil
}

// MatterClose implements [contract.Lifecycle]: every quieter
// attribute's deferred report is disarmed and dropped, unreported. The
// server stays usable; the next change reports as before.
func (s *Server) MatterClose(ctx context.Context) error {
	for _, qa := range s.quiet {
		qa.q.Stop()
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: Server arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Server) MatterStart(context.Context) error { return nil }
