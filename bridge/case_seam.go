// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// This file installs the two hooks of internal/bridgeseam that node reads:
// the completion of a session node installs establishing
// ([CaseAdapter.completeEstablishment]) and the commissioning window read
// under one lock ([CommissioningWindow.state]). It declares no exported identifier
// on purpose — see the bridgeseam package doc.

import "thingfabric.dev/go-fabric/internal/bridgeseam"

func init() {
	bridgeseam.SetCaseEstablishmentCompletion = func(adapter any, fn func(sessionID uint16, completed bool) bool) bool {
		a, ok := adapter.(*CaseAdapter)
		if !ok || a == nil {
			return false
		}
		a.setOnCompletion(fn)
		return true
	}
	bridgeseam.WindowStateOf = func(window any) (bridgeseam.WindowState, bool) {
		w, ok := window.(*CommissioningWindow)
		if !ok || w == nil {
			return bridgeseam.WindowState{}, false
		}
		return w.state(), true
	}
}
