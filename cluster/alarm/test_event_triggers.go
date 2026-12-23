// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package alarm

// The SmokeCoAlarm test event triggers, connectedhomeip's values
// (src/app/clusters/smoke-co-alarm-server/SmokeCOTestEventTriggerHandler.h:41-68 at 043d5633; handler SmokeCOTestEventTriggerHandler.h:75-79).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerSmokeCOForceSmokeWarning           uint64 = 0x005C_0000_0000_0090
	TriggerSmokeCOForceCOWarning              uint64 = 0x005C_0000_0000_0091
	TriggerSmokeCOForceSmokeInterconnect      uint64 = 0x005C_0000_0000_0092
	TriggerSmokeCOForceMalfunction            uint64 = 0x005C_0000_0000_0093
	TriggerSmokeCOForceCOInterconnect         uint64 = 0x005C_0000_0000_0094
	TriggerSmokeCOForceLowBatteryWarning      uint64 = 0x005C_0000_0000_0095
	TriggerSmokeCOForceSmokeContaminationHigh uint64 = 0x005C_0000_0000_0096
	TriggerSmokeCOForceSmokeContaminationLow  uint64 = 0x005C_0000_0000_0097
	TriggerSmokeCOForceSmokeSensitivityHigh   uint64 = 0x005C_0000_0000_0098
	TriggerSmokeCOForceSmokeSensitivityLow    uint64 = 0x005C_0000_0000_0099
	TriggerSmokeCOForceEndOfLife              uint64 = 0x005C_0000_0000_009A
	TriggerSmokeCOForceSilence                uint64 = 0x005C_0000_0000_009B
	TriggerSmokeCOForceSmokeCritical          uint64 = 0x005C_0000_0000_009C
	TriggerSmokeCOForceCOCritical             uint64 = 0x005C_0000_0000_009D
	TriggerSmokeCOForceLowBatteryCritical     uint64 = 0x005C_0000_0000_009E
	TriggerSmokeCOForceUnmountedState         uint64 = 0x005C_0000_0000_009F
	TriggerSmokeCOClearSmoke                  uint64 = 0x005C_0000_0000_00A0
	TriggerSmokeCOClearCO                     uint64 = 0x005C_0000_0000_00A1
	TriggerSmokeCOClearSmokeInterconnect      uint64 = 0x005C_0000_0000_00A2
	TriggerSmokeCOClearMalfunction            uint64 = 0x005C_0000_0000_00A3
	TriggerSmokeCOClearCOInterconnect         uint64 = 0x005C_0000_0000_00A4
	TriggerSmokeCOClearBatteryLevelLow        uint64 = 0x005C_0000_0000_00A5
	TriggerSmokeCOClearContamination          uint64 = 0x005C_0000_0000_00A6
	TriggerSmokeCOClearSensitivity            uint64 = 0x005C_0000_0000_00A8
	TriggerSmokeCOClearEndOfLife              uint64 = 0x005C_0000_0000_00AA
	TriggerSmokeCOClearSilence                uint64 = 0x005C_0000_0000_00AB
	TriggerSmokeCOClearUnmountedState         uint64 = 0x005C_0000_0000_00AC
)
