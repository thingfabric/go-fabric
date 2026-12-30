// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The refusals of [Server.MarkChanged] and [MarkChanged].
var (
	// ErrNotReportable: MarkChanged named no attribute, or an attribute
	// whose quality keeps it from reporting directly — changes omitted
	// ("C") or quieter ("Q").
	ErrNotReportable = errors.New("specserver: the change cannot be reported with MarkChanged")
	// ErrNoMarkChanged: the server is no [ChangeMarker] — it does not own
	// the data version a report advances.
	ErrNoMarkChanged = errors.New("specserver: only a server that owns its data version reports changes (no MarkChanged)")
)

// ChangeMarker is a server that reports a change of attributes it
// computes on read ([Server.MarkChanged]).
type ChangeMarker interface {
	MarkChanged(ctx context.Context, attrIDs ...datatype.AttributeID) error
}

// MarkChanged reports attributes the host computes on read — served from
// the [Source] rather than a stored value, so no Set ever sees them
// change: it advances the data version once and notifies the change
// listeners and the report listeners, as the host's
// ([contract.OriginHostSet]). The ids are reported ascending, each once, and
// without values ([contract.Change].Values): the server does not have them,
// and matter.js emits no `$Changed` here at all.
// Called while a controller write's veto or Sink runs, the change joins
// that write's commit, as a [Server.Set] there does: the write advances
// the version once for both and tells them once it left its window.
//
// It refuses, and changes nothing, when attrIDs is empty, when an id is
// not an attribute the server serves ([ErrNotServed]) — an attribute the
// definition does not define is not one either — and when an attribute's
// quality is changes omitted ("C"), whose changes the specification does
// not report, or quieter ("Q"), whose report goes through its throttle
// ([Server.MarkQuietChanged]) rather than directly ([ErrNotReportable]).
//
// Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:178-210 at
// 2fc8945be (markChanged: the empty list :179-181, an attribute not among
// the supported ones :188-190, the changesOmitted and quieter refusals
// :193-204, then datasource.advanceVersion :207 and broadcastChanges
// :209; Datasource.ts:251 advanceVersion). matter.js also refuses a call
// before the behavior is initialized (ServerBehaviorBacking.ts:183-185); a Server exists only
// constructed, so there is no such state.
//
// ctx is the host's: the call enters it as every host call that changes
// module state does (internal/hostcall.Enter) — its cancellation and
// deadline stripped, every module request value masked, so a context a
// listener or a handler received and handed back makes the call no
// controller's. The call is not abortable: a cancelled ctx changes
// nothing. Its listeners see the entered context.
func (s *Server) MarkChanged(ctx context.Context, attrIDs ...datatype.AttributeID) error {
	return s.markChanged(hostcall.Enter(ctx), nil, attrIDs...)
}

// markChanged is [Server.MarkChanged] inside tx, when it collects for this
// server (a [Tx]'s): the change is told, and the version advanced, when
// the host set commits ([Tx.MarkChanged]). ctx is the entered host call's.
func (s *Server) markChanged(ctx context.Context, tx *changetx.Tx, attrIDs ...datatype.AttributeID) error {
	if len(attrIDs) == 0 {
		return fmt.Errorf("%w: %s: no attribute named whose change is meant", ErrNotReportable, s.def.Name)
	}
	for _, id := range attrIDs {
		if !s.Serves(id) {
			return fmt.Errorf("%w: %s does not serve attribute 0x%04X and reports no change of it", ErrNotServed, s.def.Name, id)
		}
		a := s.def.Attribute(id)
		switch {
		case a.Quality.ChangesOmitted:
			return fmt.Errorf("%w: %s never reports a change of %s, its quality rules that out", ErrNotReportable, s.def.Name, a.Name)
		case a.Quality.Quieter:
			return fmt.Errorf("%w: %s cannot report %s directly; report it with MarkQuietChanged so its throttle applies", ErrNotReportable, s.def.Name, a.Name)
		}
	}
	ids := slices.Compact(slices.Sorted(slices.Values(attrIDs)))
	notify := func() { s.changes.NotifyValues(ctx, contract.OriginHostSet, nil, ids...) }
	// Inside an open commit — a controller write's veto or Sink — the
	// change joins that commit as a Set there does ([Server.storeWith]):
	// the write advances the version once for the union and tells it once
	// the window is released.
	s.mu.Lock()
	if open := s.commit; open != nil {
		open.changed = append(open.changed, ids...)
		open.notifies = append(open.notifies, notify)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if tx.Collects(&s.changes) {
		tx.Before(s, s.bump)
		tx.NotifyValues(ctx, contract.OriginHostSet, nil, ids...)
		return nil
	}
	s.bump()
	notify()
	return nil
}

// MarkChanged reports attrIDs through srv's [ChangeMarker]
// ([Server.MarkChanged]); [ErrNoMarkChanged] for a server that is none —
// a self-held server, or a peer's state, whose data version is not this
// server's to advance. It is the route of the generated typed server's
// MarkChanged.
//
// Mirrors matter.js
// packages/node/src/behavior/internal/BehaviorBacking.ts:463-467 at
// 2fc8945be: the base backing's markChanged refuses ("only a server
// behavior reports changes"), so a backing that does not own its version
// never advances it. ctx is the host's, entered here
// (internal/hostcall.Enter) before srv sees it, so a ChangeMarker that is
// no [*Server] receives it masked too.
func MarkChanged(ctx context.Context, srv contract.ClusterServer, attrIDs ...datatype.AttributeID) error {
	m, ok := srv.(ChangeMarker)
	if !ok {
		return fmt.Errorf("%w: %T", ErrNoMarkChanged, srv)
	}
	return m.MarkChanged(hostcall.Enter(ctx), attrIDs...)
}
