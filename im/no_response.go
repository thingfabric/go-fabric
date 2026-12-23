// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

// NoResponse is the response a command handler returns for a command it
// answers with nothing: [HandleInvokeRequest] leaves the command out of
// the InvokeResponse, and an InvokeRequest of concrete commands none of
// which is answered is answered with no message at all (the bridge sends
// none). A wildcard-endpoint command leaves each target that returned it
// out, and its request is always answered — with an empty InvokeResponse
// when every target returned it (decision 182).
//
// A NetworkCommissioning server returns it for a ConnectNetwork whose
// fail-safe expired while the driver ran: connectedhomeip releases the
// pending command handle on the expiry
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:1006-1007
// at 043d5633), and the result that arrives afterwards returns before it
// adds a ConnectNetworkResponse (NetworkCommissioningCluster.cpp:850-862). Review II, R2-P6-fsm-1001,
// F-db021da0-10.
type NoResponse struct{}

// isNoResponse reports whether a handler's response is [NoResponse].
func isNoResponse(v any) bool {
	switch v.(type) {
	case NoResponse, *NoResponse:
		return true
	}
	return false
}
