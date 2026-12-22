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

	"thingfabric.dev/go-fabric/secure/sigma"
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

func (s seamBridge) OnWindowTransition(fn func(state any)) (stop func()) {
	w := s.br.CommissioningWindow()
	if w == nil || fn == nil {
		return func() {}
	}
	return w.onTransitionState(func(st WindowState) { fn(st) })
}

func (s seamBridge) OpenOwnWindow(ctx context.Context, timeout time.Duration, opened func(generation uint64)) error {
	return s.br.CommissioningWindow().openOwnWindow(ctx, timeout, false, opened)
}

func (s seamBridge) ReopenOwnWindow(ctx context.Context) error {
	return s.br.CommissioningWindow().openOwnWindow(ctx, 0, true, nil)
}

func (s seamBridge) SetVerifierInstaller(install func(generation uint64, verifier []byte, iterations uint32, salt []byte) (restore func(), err error)) {
	s.br.CommissioningWindow().setVerifierInstall(install)
}

func (s seamBridge) CommissionableInstance() string {
	s.br.mu.RLock()
	defer s.br.mu.RUnlock()
	return s.br.commissioningInstanceName
}

// seamAdapter is the bridgeseam view of a CASE adapter.
type seamAdapter struct{ ca *CaseAdapter }

func (s seamAdapter) Responder() *sigma.Responder {
	if s.ca == nil {
		return nil
	}
	return s.ca.snapshotResponder()
}
