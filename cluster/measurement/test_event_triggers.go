// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

// The ElectricalEnergyMeasurement (Energy Reporting) test event triggers, connectedhomeip's values
// (src/app/clusters/electrical-energy-measurement-server/EnergyReportingTestEventTriggerHandler.h:47-51 at 043d5633; handler EnergyReportingTestEventTriggerHandler.h:60-68).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerEnergyReportingFakeReadingsStop           uint64 = 0x0091_0000_0000_0000
	TriggerEnergyReportingFakeReadingsLoadStart1kW2s uint64 = 0x0091_0000_0000_0001
	TriggerEnergyReportingFakeReadingsGenStart3kW5s  uint64 = 0x0091_0000_0000_0002
)
