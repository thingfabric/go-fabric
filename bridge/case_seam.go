// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// This file installs the three hooks of internal/bridgeseam that node reads:
// the completion of a session node installs establishing
// ([CaseAdapter.completeEstablishment]), the commissioning window read
// under one lock ([CommissioningWindow.state]) and the longest a CASE
// handshake is held by its own events ([Bridge.caseHandshakeLifetime]). It declares no exported identifier
// on purpose — see the bridgeseam package doc.

import (
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
)

func init() {
	bridgeseam.SetCaseEstablishmentCompletion = func(adapter any, fn func(sessionID datatype.SessionID, completed bool) bool) bool {
		a, ok := adapter.(*CaseAdapter)
		if !ok || a == nil {
			return false
		}
		a.setOnCompletion(fn)
		return true
	}
	bridgeseam.CaseHandshakeLifetime = func(bridge any) (time.Duration, bool) {
		b, ok := bridge.(*Bridge)
		if !ok || b == nil {
			return 0, false
		}
		return b.caseHandshakeLifetime(), true
	}
	bridgeseam.WindowStateOf = func(window any) (bridgeseam.WindowState, bool) {
		w, ok := window.(*CommissioningWindow)
		if !ok || w == nil {
			return bridgeseam.WindowState{}, false
		}
		return w.state(), true
	}
}
