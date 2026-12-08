// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package exchange

import (
	"thingfabric.dev/go-fabric/internal/exchangeseam"
)

// The one-way seam for a test outside this package that stands in for
// traffic it did not send, and for the CASE handshake's establishing
// session; see the exchangeseam package doc for why they are not methods
// on Session or Manager.
func init() {
	exchangeseam.NotifyActivity = (*Session).notifyActivity
	exchangeseam.NewEstablishingSecureSession = newEstablishingSecureSession
	exchangeseam.ActivateSecureSession = (*Session).activate
	exchangeseam.CompleteSecureSessionEstablishment = (*Session).completeEstablishmentWith
}

// newEstablishingSecureSession registers the secure session cfg describes
// in m, establishing (exchangeseam.NewEstablishingSecureSession).
func newEstablishingSecureSession(m *Manager, cfg SecureSessionConfig) (*Session, error) {
	return m.newSecureSession(cfg, true)
}
