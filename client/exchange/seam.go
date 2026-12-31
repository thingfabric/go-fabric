// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/secure/channel"
)

// The one-way seam for a test outside this package that stands in for
// traffic it did not send, for the CASE handshake's establishing session,
// for a transport's release of its manager before the wait and for the
// manager's tracer port; see the
// exchangeseam package doc for why they are not methods on Session or
// Manager.
func init() {
	exchangeseam.SecureChannel = func(s *Session) *channel.Session { return s.secure }
	exchangeseam.NotifyActivity = (*Session).notifyActivity
	exchangeseam.NewEstablishingSecureSession = newEstablishingSecureSession
	exchangeseam.ActivateSecureSession = (*Session).activate
	exchangeseam.CompleteSecureSessionEstablishment = (*Session).completeEstablishmentWith
	exchangeseam.ReleaseManager = (*Manager).closeAll
	exchangeseam.ObserveMessages = (*Manager).observeMessages
	exchangeseam.ManagerTracer = managerTracer
	exchangeseam.ManagerClock = func(m *Manager) clock.Clock { return m.clock }
	exchangeseam.ExchangeTracer = exchangeTracer
}

// managerTracer is m's tracer port, the zero port for a nil m
// (exchangeseam.ManagerTracer).
func managerTracer(m *Manager) tracing.Port {
	if m == nil {
		return tracing.Port{}
	}
	return m.trace
}

// exchangeTracer is the tracer port of x's manager
// (exchangeseam.ExchangeTracer).
func exchangeTracer(x *Exchange) tracing.Port {
	if x == nil {
		return tracing.Port{}
	}
	return x.m.trace
}

// newEstablishingSecureSession registers the secure session cfg describes
// in m, establishing (exchangeseam.NewEstablishingSecureSession).
func newEstablishingSecureSession(m *Manager, cfg SecureSessionConfig) (*Session, error) {
	return m.newSecureSession(cfg, true)
}
