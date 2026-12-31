// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// This file installs the module-internal seam that
// [thingfabric.dev/go-fabric/bridge/bridgetest] reads. It declares no
// exported identifier on purpose: the affordances an external test needs —
// serving a connection, driving one pump tick — are test support, and test support that lives on *Bridge is
// production API that every consumer sees and some consumer eventually
// depends on. See the bridgeseam package doc for why the indirection is what
// it is.

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

func init() {
	//nolint:errcheck,forcetypeassert // a subject of another type is a build defect: the resolver panics, by design
	bridgeseam.Of = func(b any) bridgeseam.Bridge { return seamBridge{b.(*Bridge)} }
	//nolint:errcheck,forcetypeassert // a subject of another type is a build defect: the resolver panics, by design
	bridgeseam.AdapterOf = func(a any) bridgeseam.Adapter { return seamAdapter{a.(*CaseAdapter)} }
}

// seamBridge is the bridgeseam view of a bridge.
type seamBridge struct{ br *Bridge }

func (s seamBridge) AckPumpTick(now time.Time) int {
	s.br.mu.RLock()
	tracker := s.br.ackTracker
	outbound := s.br.outboundReliable
	s.br.mu.RUnlock()
	return s.br.ackPumpTick(tracker, outbound, now)
}

func (s seamBridge) ServeConn(c transport.Conn) (deliver func([]byte), closeConn, wait func()) {
	r := s.br.newConnReceiver(c)
	return r.deliver, r.close, r.wait
}

func (s seamBridge) SubscriptionPersistence() (enabled bool, former int) {
	s.br.resumption.mu.Lock()
	defer s.br.resumption.mu.Unlock()
	return !s.br.resumption.disabled, len(s.br.resumption.former)
}

func (s seamBridge) SetPairingSink(sink pairsignal.Sink) {
	s.br.gate.setPairingSink(sink)
}

func (s seamBridge) ReopenOwnWindow(ctx context.Context) error {
	return s.br.CommissioningWindow().openOwnWindow(ctx, 0, nil, true)
}

func (s seamBridge) ReopenAfterLockout(closed uint64) error {
	return s.br.CommissioningWindow().reopenAfterLockout(closed)
}

func (s seamBridge) PaseLockoutEnd() time.Time { return s.br.gate.lockoutUntil() }

func (s seamBridge) CommissionableInstance() string {
	s.br.mu.RLock()
	defer s.br.mu.RUnlock()
	return s.br.commissioningInstanceName
}

// seamAdapter is the bridgeseam view of a CASE adapter.
type seamAdapter struct{ ca *CaseAdapter }

func (s seamAdapter) StakedSessionID() datatype.SessionID {
	s.ca.mu.RLock()
	defer s.ca.mu.RUnlock()
	return s.ca.staked
}

func (s seamAdapter) SessionParameters() *sessionparams.Parameters {
	return s.ca.responder.SessionParameters()
}
