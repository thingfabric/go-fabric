// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package energy

// The WaterHeaterManagement test event triggers, connectedhomeip's values
// (WaterHeaterManagementTestEventTriggerHandler.h:47-68 at 043d5633; handler
// :74-84). A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerWaterHeaterBasicInstallation      uint64 = 0x0094_0000_0000_0000
	TriggerWaterHeaterBasicInstallationClear uint64 = 0x0094_0000_0000_0001
	TriggerWaterHeaterWaterTemperature20C    uint64 = 0x0094_0000_0000_0002
	TriggerWaterHeaterWaterTemperature61C    uint64 = 0x0094_0000_0000_0003
	TriggerWaterHeaterWaterTemperature66C    uint64 = 0x0094_0000_0000_0004
	TriggerWaterHeaterManualMode             uint64 = 0x0094_0000_0000_0005
	TriggerWaterHeaterOffMode                uint64 = 0x0094_0000_0000_0006
	TriggerWaterHeaterDrawOffHotWater        uint64 = 0x0094_0000_0000_0007
)

// The MeterIdentification test event triggers, connectedhomeip's values
// (src/app/clusters/meter-identification-server/MeterIdentificationTestEventTriggerHandler.h:47-49 at 043d5633; handler MeterIdentificationTestEventTriggerHandler.h:61-69).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerMeterIdentificationAttributesValueUpdate      uint64 = 0x0B06_0000_0000_0000
	TriggerMeterIdentificationAttributesValueUpdateClear uint64 = 0x0B06_0000_0000_0001
)

// The EnergyEvse test event triggers, connectedhomeip's values
// (src/app/clusters/energy-evse-server/EnergyEvseTestEventTriggerHandler.h:49-81 at 043d5633; handler EnergyEvseTestEventTriggerHandler.h:93-101).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerEvseBasicFunctionality      uint64 = 0x0099_0000_0000_0000
	TriggerEvseBasicFunctionalityClear uint64 = 0x0099_0000_0000_0001
	TriggerEvseEVPluggedIn             uint64 = 0x0099_0000_0000_0002
	TriggerEvseEVPluggedInClear        uint64 = 0x0099_0000_0000_0003
	TriggerEvseEVChargeDemand          uint64 = 0x0099_0000_0000_0004
	TriggerEvseEVChargeDemandClear     uint64 = 0x0099_0000_0000_0005
	TriggerEvseEVTimeOfUseMode         uint64 = 0x0099_0000_0000_0006
	TriggerEvseGroundFault             uint64 = 0x0099_0000_0000_0010
	TriggerEvseOverTemperatureFault    uint64 = 0x0099_0000_0000_0011
	TriggerEvseFaultClear              uint64 = 0x0099_0000_0000_0012
	TriggerEvseDiagnosticsComplete     uint64 = 0x0099_0000_0000_0020
	TriggerEvseEVTimeOfUseModeClear    uint64 = 0x0099_0000_0000_0021
	TriggerEvseSetSoCLow               uint64 = 0x0099_0000_0000_0030
	TriggerEvseSetSoCHigh              uint64 = 0x0099_0000_0000_0031
	TriggerEvseSetSoCClear             uint64 = 0x0099_0000_0000_0032
	TriggerEvseSetVehicleID            uint64 = 0x0099_0000_0000_0040
	TriggerEvseTriggerRFID             uint64 = 0x0099_0000_0000_0050
)

// The DeviceEnergyManagement test event triggers, connectedhomeip's values
// (DeviceEnergyManagementTestEventTriggerHandler.h:46-82 at 043d5633; handler
// :88-98). A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerDemPowerAdjustment                uint64 = 0x0098_0000_0000_0000
	TriggerDemPowerAdjustmentClear           uint64 = 0x0098_0000_0000_0001
	TriggerDemUserOptOutLocalOptimization    uint64 = 0x0098_0000_0000_0002
	TriggerDemUserOptOutGridOptimization     uint64 = 0x0098_0000_0000_0003
	TriggerDemUserOptOutClearAll             uint64 = 0x0098_0000_0000_0004
	TriggerDemStartTimeAdjustment            uint64 = 0x0098_0000_0000_0005
	TriggerDemStartTimeAdjustmentClear       uint64 = 0x0098_0000_0000_0006
	TriggerDemPausable                       uint64 = 0x0098_0000_0000_0007
	TriggerDemPausableNextSlot               uint64 = 0x0098_0000_0000_0008
	TriggerDemPausableClear                  uint64 = 0x0098_0000_0000_0009
	TriggerDemForecastAdjustment             uint64 = 0x0098_0000_0000_000A
	TriggerDemForecastAdjustmentNextSlot     uint64 = 0x0098_0000_0000_000B
	TriggerDemForecastAdjustmentClear        uint64 = 0x0098_0000_0000_000C
	TriggerDemConstraintBasedAdjustment      uint64 = 0x0098_0000_0000_000D
	TriggerDemConstraintBasedAdjustmentClear uint64 = 0x0098_0000_0000_000E
	TriggerDemForecast                       uint64 = 0x0098_0000_0000_000F
	TriggerDemForecastClear                  uint64 = 0x0098_0000_0000_0010
	TriggerDemPowerRangeAdjustment           uint64 = 0x0098_0000_0000_0011
	TriggerDemPowerRangeAdjustmentClear      uint64 = 0x0098_0000_0000_0012
)

// The CommodityPrice test event triggers, connectedhomeip's values
// (src/app/clusters/commodity-price-server/CommodityPriceTestEventTriggerHandler.h:48-53 at 043d5633; handler CommodityPriceTestEventTriggerHandler.h:61-69).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerCommodityPricePriceUpdate    uint64 = 0x0095_0000_0000_0000
	TriggerCommodityPriceForecastUpdate uint64 = 0x0095_0000_0000_0001
)

// The ElectricalGridConditions test event triggers, connectedhomeip's values
// (src/app/clusters/electrical-grid-conditions-server/ElectricalGridConditionsTestEventTriggerHandler.h:49-55 at 043d5633; handler ElectricalGridConditionsTestEventTriggerHandler.h:63-71).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerGridConditionsCurrentConditionsUpdate  uint64 = 0x00A0_0000_0000_0000
	TriggerGridConditionsForecastConditionsUpdate uint64 = 0x00A0_0000_0000_0001
)

// The CommodityTariff test event triggers, connectedhomeip's values
// (src/app/clusters/commodity-tariff-server/CommodityTariffTestEventTriggerHandler.h:46-54 at 043d5633; handler CommodityTariffTestEventTriggerHandler.h:62-70).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerCommodityTariffTariffDataUpdated uint64 = 0x0700_0000_0000_0000
	TriggerCommodityTariffTariffDataClear   uint64 = 0x0700_0000_0000_0001
	TriggerCommodityTariffTimeShift24h      uint64 = 0x0700_0000_0000_0002
	TriggerCommodityTariffTimeShift4h       uint64 = 0x0700_0000_0000_0003
	TriggerCommodityTariffTimeShiftDisable  uint64 = 0x0700_0000_0000_0004
)

// The CommodityMetering test event triggers, connectedhomeip's values
// (src/app/clusters/commodity-metering-server/CommodityMeteringTestEventTriggerHandler.h:48-50 at 043d5633; handler CommodityMeteringTestEventTriggerHandler.h:62-70).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerCommodityMeteringAttributesValueUpdate      uint64 = 0x0B07_0000_0000_0000
	TriggerCommodityMeteringAttributesValueUpdateClear uint64 = 0x0B07_0000_0000_0001
)
