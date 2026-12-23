// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package core

// The WiFiNetworkDiagnostics test event triggers, connectedhomeip's values
// (src/app/clusters/wifi-network-diagnostics-server/WiFiDiagnosticsTestEventTriggerHandler.h:47-55 at 043d5633; handler WiFiDiagnosticsTestEventTriggerHandler.h:67-75).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerWiFiDisconnection      uint64 = 0x0036_0000_0000_0000
	TriggerWiFiAssociationFailure uint64 = 0x0036_0000_0000_0001
	TriggerWiFiConnectionStatus   uint64 = 0x0036_0000_0000_0002
)

// The IcdManagement test event triggers, connectedhomeip's values
// (src/app/icd/server/ICDManager.cpp:34-42 at 043d5633; handler ICDManager.cpp:990-1027).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerICDAddActiveModeReq                uint64 = 0x0046_0000_0000_0001
	TriggerICDRemoveActiveModeReq             uint64 = 0x0046_0000_0000_0002
	TriggerICDInvalidateHalfCounterValues     uint64 = 0x0046_0000_0000_0003
	TriggerICDInvalidateAllCounterValues      uint64 = 0x0046_0000_0000_0004
	TriggerICDForceMaximumCheckInBackOffState uint64 = 0x0046_0000_0000_0005
	TriggerICDDSLSForceSitMode                uint64 = 0x0046_0000_0000_0006
	TriggerICDDSLSWithdrawSitMode             uint64 = 0x0046_0000_0000_0007
)
