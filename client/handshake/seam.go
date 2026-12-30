// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// The establishing CASE session's hooks of client/exchange
// (internal/exchangeseam, form V), asserted once here: this package imports
// client/exchange, so its init has run.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var (
	newEstablishingSecureSession       = exchangeseam.NewEstablishingSecureSession.(func(*exchange.Manager, exchange.SecureSessionConfig) (*exchange.Session, error))
	activateSecureSession              = exchangeseam.ActivateSecureSession.(func(*exchange.Session))
	completeSecureSessionEstablishment = exchangeseam.CompleteSecureSessionEstablishment.(func(*exchange.Session, func()) bool)
	// managerTracer is the manager's tracer port.
	managerTracer = exchangeseam.ManagerTracer.(func(*exchange.Manager) tracing.Port)
	// managerClock is the manager's clock.
	managerClock = exchangeseam.ManagerClock.(func(*exchange.Manager) clock.Clock)
)

// endHandshake ends a client handshake's span: the established session's
// id on success, a failure for every handshake that established none.
func endHandshake(sp tracing.Span, s *exchange.Session, err error) {
	if s != nil && sp.Recording() {
		sp.SetAttributes(slog.Int(contract.TraceSessionID, int(s.ID())))
	}
	sp.Fail(err)
	sp.End()
}
