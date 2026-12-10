// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package handshake

import (
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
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
)
