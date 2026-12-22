// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"net"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// SetSignals gives the manager the controller's ota recorder: the
// reasons its log lines name (no candidate, a peer that does not match
// its Basic Information, no consent, an announcement unanswered, a stall
// reset, an apply that came back below its target, …) and each product
// check, as structured signals beside them
// (notes/reads/2026-12-14-fact-ota-camera-report.md §D.4). nil records
// nothing. The sink is called under the manager's lock for the decisions
// taken under it: it only appends and never calls the manager.
func (m *Manager) SetSignals(sink pairsignal.Sink) {
	if sink == nil {
		m.signals.Store(nil)
		return
	}
	m.signals.Store(&sink)
}

// signal hands a decision about p's update to the ota recorder.
func (m *Manager) signal(p exchange.PeerAddress, cause string, version, target uint32) {
	if sink := m.signals.Load(); sink != nil {
		(*sink)(pairsignal.Event{
			At: m.clock.Now(), Kind: pairsignal.OTAReason, Cause: cause, FabricIndex: uint8(p.FabricIndex), PeerNodeID: uint64(p.NodeID),
			Version: version, TargetVersion: target,
		})
	}
}

// signalLookup hands one product check to the ota recorder: the update it
// found, none, published versions none of which applies, a timeout, or
// another failure with the ledger's code where it named one.
func (m *Manager) signalLookup(vid datatype.VendorID, pid uint16, current, found uint32, took time.Duration, err error) {
	sink := m.signals.Load()
	if sink == nil {
		return
	}
	e := pairsignal.Event{At: m.clock.Now(), Kind: pairsignal.OTALookup, VendorID: uint16(vid), ProductID: pid, Version: current, Duration: took, Bound: dcl.DefaultTimeout}
	var re *dcl.ResponseError
	var ne net.Error
	switch {
	case err == nil:
		e.Cause, e.TargetVersion = "update", found
	case errors.Is(err, dcl.ErrNoApplicableVersion):
		e.Cause = "not-applicable"
	case errors.Is(err, dcl.ErrNotFound):
		e.Cause = "none"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		e.Cause, e.DebugText = "timeout", err.Error()
	default:
		e.Cause, e.DebugText = "error", err.Error()
		if errors.As(err, &re) {
			e.Code = uint16(re.Code) //nolint:gosec // an HTTP status
		}
	}
	(*sink)(e)
}
