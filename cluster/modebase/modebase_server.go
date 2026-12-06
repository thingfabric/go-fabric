// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package modebase contains one server for the Matter ModeBase cluster
// family, instantiated for the derivations the appliance device types
// use: LaundryWasherMode (0x0051, LaundryWasher and LaundryDryer),
// RvcRunMode (0x0054, mandatory on RoboticVacuumCleaner), RvcCleanMode
// (0x0055), DishwasherMode (0x0059), OvenMode, MicrowaveOvenMode,
// RefrigeratorAndTemperatureControlledCabinetMode, EnergyEvseMode,
// WaterHeaterMode and DeviceEnergyManagementMode (ids from their
// generated definitions).
//
// ModeSelect (0x0050) is not a ModeBase cluster and stays in
// cluster/modeselect.
//
// The server holds CurrentMode, as matter.js's mode servers do
// (packages/node/src/behaviors/<derivation>-mode/*ModeServer.ts), and
// mirrors what they enforce:
//
//   - SupportedModes: no label and no mode value twice
//     (ModeUtils.assertSupportedModes), plus the derivation's required
//     tags — RvcRunMode at least one Idle and one Cleaning mode, and no
//     mode with two or more of Idle, Cleaning and Mapping (the refusal's
//     text, [ErrExclusiveTags], is matter.js's own); RvcCleanMode at
//     least one Vacuum or Mop mode; LaundryWasherMode and DishwasherMode
//     at least one Normal mode; OvenMode at least one Bake mode;
//     RefrigeratorAndTemperatureControlledCabinetMode at least one Auto
//     mode; MicrowaveOvenMode exactly one Normal mode and Normal never
//     with Defrost; EnergyEvseMode a Manual mode without TimeOfUse and
//     SolarCharging; WaterHeaterMode a Manual and an Off mode, and Off,
//     Manual and Timed only in single-tag modes; DeviceEnergyManagementMode
//     a NoOptimization, a LocalOptimization and a GridOptimization mode,
//     and NoOptimization never with an optimization tag;
//   - CurrentMode is always a supported mode (ModeUtils.assertMode);
//   - ChangeToMode answers UnsupportedMode for a mode not in
//     SupportedModes and Success for the current one
//     (ModeUtils.assertModeChange); RvcRunMode without DIRECTMODECH
//     answers InvalidInMode for a change between two non-Idle modes
//     (Server.runModeLocked); otherwise it asks the host's
//     [ModeChanger] — matter.js's default sets CurrentMode at once; a
//     device decides here, and may refuse with GenericFailure,
//     InvalidInMode or a derivation's own status (Stuck, BatteryLow,
//     CleaningInProgress, …). On Success CurrentMode becomes NewMode.
//
// StartUpMode and OnMode — and with OnMode the DEPONOFF feature — are
// disallowed ("X") by every derivation served here in Matter 1.6.1, so
// they are neither served nor configurable. MicrowaveOvenMode's
// definition also disallows ChangeToMode and its response: that server
// accepts no command and needs no [ModeChanger].
//
// The schema constraints matter.js validates the state against
// (SupportedModes "2 to 255", Label "max 64", ModeTags "1 to 8") hold at
// construction, as does the ModeBase specification text matter.js carries
// in mode-base.resource.ts but does not check: the tags of one mode are
// distinct, no two modes have the same tag set, and every mode has a
// standard (MfgCode-less) tag.
//
// Each derivation is built on its generated definition
// (cluster/spec/laundrywashermode, rvcrunmode, rvccleanmode,
// dishwashermode, ovenmode, refrigeratorandtemperaturecontrolledcabinetmode,
// microwaveovenmode, energyevsemode, waterheatermode,
// deviceenergymanagementmode; ADR 0013): the ids, the tag and status values, the
// attribute, command and event lists, FeatureMap, ClusterRevision, the
// feature check and the write answers come from it. The rules above are
// what this package adds, as matter.js's mode servers add them.
package modebase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	"thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	"thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	"thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	"thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	"thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	rtcc "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// Cluster ids (the generated definitions').
const (
	ClusterIDLaundryWasherMode = laundrywashermode.ClusterID
	ClusterIDRvcRunMode        = rvcrunmode.ClusterID
	ClusterIDRvcCleanMode      = rvccleanmode.ClusterID
	ClusterIDDishwasherMode    = dishwashermode.ClusterID

	ClusterIDOvenMode                                        = ovenmode.ClusterID
	ClusterIDRefrigeratorAndTemperatureControlledCabinetMode = rtcc.ClusterID
	ClusterIDMicrowaveOvenMode                               = microwaveovenmode.ClusterID
	ClusterIDEnergyEvseMode                                  = energyevsemode.ClusterID
	ClusterIDWaterHeaterMode                                 = waterheatermode.ClusterID
	ClusterIDDeviceEnergyManagementMode                      = deviceenergymanagementmode.ClusterID
)

// Attribute ids, ModeBase's and so every derivation's. StartUpMode
// (0x0002) and OnMode (0x0003) are "X" in every derivation served here.
const (
	AttrSupportedModes = rvcrunmode.AttrSupportedModes // M, list[ModeOptionStruct] 2 to 255, F
	AttrCurrentMode    = rvcrunmode.AttrCurrentMode    // M, uint8, N
)

// Command ids.
const (
	CmdChangeToMode         = rvcrunmode.CmdChangeToMode
	CmdChangeToModeResponse = rvcrunmode.CmdChangeToModeResponse
)

// Feature is a FeatureMap bit.
type Feature uint32

// FeatureDirectModeChange is RvcRunMode / RvcCleanMode DIRECTMODECH,
// constraint "20" (rvc-run-mode.element.ts:23,
// rvc-clean-mode.element.ts:23) — connectedhomeip agrees, 0x100000
// (zzz_generated/app-common/clusters/RvcRunMode/Enums.h:76,
// RvcCleanMode/Enums.h:70 at the harness pin
// 6170af8461b10b1766044122ac83332c6d00ab20): the device changes modes
// while the RVC Run Mode is not Idle. Without it RvcRunMode refuses a
// change between two non-Idle modes itself (see [Server.MatterInvoke]). The other derivations define no feature; DEPONOFF
// is "X" everywhere.
const FeatureDirectModeChange = Feature(rvcrunmode.FeatureDirectModeChange)

// Status is a ModeChangeStatus value.
type Status uint8

// ModeChangeStatus values: ModeBase's and the derivations' own, from the
// generated ModeChangeStatus enums.
const (
	StatusSuccess               = Status(rvcrunmode.ModeChangeStatusSuccess)
	StatusUnsupportedMode       = Status(rvcrunmode.ModeChangeStatusUnsupportedMode)
	StatusGenericFailure        = Status(rvcrunmode.ModeChangeStatusGenericFailure)
	StatusInvalidInMode         = Status(rvcrunmode.ModeChangeStatusInvalidInMode)
	StatusCleaningInProgress    = Status(rvccleanmode.ModeChangeStatusCleaningInProgress)  // RvcCleanMode
	StatusStuck                 = Status(rvcrunmode.ModeChangeStatusStuck)                 // RvcRunMode
	StatusDustBinMissing        = Status(rvcrunmode.ModeChangeStatusDustBinMissing)        // RvcRunMode
	StatusDustBinFull           = Status(rvcrunmode.ModeChangeStatusDustBinFull)           // RvcRunMode
	StatusWaterTankEmpty        = Status(rvcrunmode.ModeChangeStatusWaterTankEmpty)        // RvcRunMode
	StatusWaterTankMissing      = Status(rvcrunmode.ModeChangeStatusWaterTankMissing)      // RvcRunMode
	StatusWaterTankLidOpen      = Status(rvcrunmode.ModeChangeStatusWaterTankLidOpen)      // RvcRunMode
	StatusMopCleaningPadMissing = Status(rvcrunmode.ModeChangeStatusMopCleaningPadMissing) // RvcRunMode
	StatusBatteryLow            = Status(rvcrunmode.ModeChangeStatusBatteryLow)            // RvcRunMode
)

// ModeTag values: the common ModeBase tags and each derivation's own, from
// the generated ModeTag enums.
const (
	TagAuto      = uint16(rvcrunmode.ModeTagAuto)
	TagQuick     = uint16(rvcrunmode.ModeTagQuick)
	TagQuiet     = uint16(rvcrunmode.ModeTagQuiet)
	TagLowNoise  = uint16(rvcrunmode.ModeTagLowNoise)
	TagLowEnergy = uint16(rvcrunmode.ModeTagLowEnergy)
	TagVacation  = uint16(rvcrunmode.ModeTagVacation)
	TagMin       = uint16(rvcrunmode.ModeTagMin)
	TagMax       = uint16(rvcrunmode.ModeTagMax)
	TagNight     = uint16(rvcrunmode.ModeTagNight)
	TagDay       = uint16(rvcrunmode.ModeTagDay)

	LaundryTagNormal   = uint16(laundrywashermode.ModeTagNormal)
	LaundryTagDelicate = uint16(laundrywashermode.ModeTagDelicate)
	LaundryTagHeavy    = uint16(laundrywashermode.ModeTagHeavy)
	LaundryTagWhites   = uint16(laundrywashermode.ModeTagWhites)

	DishwasherTagNormal = uint16(dishwashermode.ModeTagNormal)
	DishwasherTagHeavy  = uint16(dishwashermode.ModeTagHeavy)
	DishwasherTagLight  = uint16(dishwashermode.ModeTagLight)

	RvcRunTagIdle     = uint16(rvcrunmode.ModeTagIdle)
	RvcRunTagCleaning = uint16(rvcrunmode.ModeTagCleaning)
	RvcRunTagMapping  = uint16(rvcrunmode.ModeTagMapping)

	RvcCleanTagDeepClean     = uint16(rvccleanmode.ModeTagDeepClean)
	RvcCleanTagVacuum        = uint16(rvccleanmode.ModeTagVacuum)
	RvcCleanTagMop           = uint16(rvccleanmode.ModeTagMop)
	RvcCleanTagVacuumThenMop = uint16(rvccleanmode.ModeTagVacuumThenMop)

	OvenTagBake            = uint16(ovenmode.ModeTagBake)
	OvenTagConvection      = uint16(ovenmode.ModeTagConvection)
	OvenTagGrill           = uint16(ovenmode.ModeTagGrill)
	OvenTagRoast           = uint16(ovenmode.ModeTagRoast)
	OvenTagClean           = uint16(ovenmode.ModeTagClean)
	OvenTagConvectionBake  = uint16(ovenmode.ModeTagConvectionBake)
	OvenTagConvectionRoast = uint16(ovenmode.ModeTagConvectionRoast)
	OvenTagWarming         = uint16(ovenmode.ModeTagWarming)
	OvenTagProofing        = uint16(ovenmode.ModeTagProofing)
	OvenTagSteam           = uint16(ovenmode.ModeTagSteam)
	OvenTagAirFry          = uint16(ovenmode.ModeTagAirFry)
	OvenTagAirSousVide     = uint16(ovenmode.ModeTagAirSousVide)
	OvenTagFrozenFood      = uint16(ovenmode.ModeTagFrozenFood)

	RefrigeratorTagRapidCool   = uint16(rtcc.ModeTagRapidCool)
	RefrigeratorTagRapidFreeze = uint16(rtcc.ModeTagRapidFreeze)

	MicrowaveTagNormal  = uint16(microwaveovenmode.ModeTagNormal)
	MicrowaveTagDefrost = uint16(microwaveovenmode.ModeTagDefrost)

	EvseTagManual        = uint16(energyevsemode.ModeTagManual)
	EvseTagTimeOfUse     = uint16(energyevsemode.ModeTagTimeOfUse)
	EvseTagSolarCharging = uint16(energyevsemode.ModeTagSolarCharging)
	EvseTagV2X           = uint16(energyevsemode.ModeTagV2X)

	WaterHeaterTagOff    = uint16(waterheatermode.ModeTagOff)
	WaterHeaterTagManual = uint16(waterheatermode.ModeTagManual)
	WaterHeaterTagTimed  = uint16(waterheatermode.ModeTagTimed)

	DemTagNoOptimization     = uint16(deviceenergymanagementmode.ModeTagNoOptimization)
	DemTagDeviceOptimization = uint16(deviceenergymanagementmode.ModeTagDeviceOptimization)
	DemTagLocalOptimization  = uint16(deviceenergymanagementmode.ModeTagLocalOptimization)
	DemTagGridOptimization   = uint16(deviceenergymanagementmode.ModeTagGridOptimization)
)

// ModeTag is one tag of a mode. MfgCode, when set, makes it a
// manufacturer-specific tag in that vendor's namespace.
type ModeTag struct {
	MfgCode *datatype.VendorID
	Value   uint16
}

// ModeOption is one SupportedModes entry.
type ModeOption struct {
	Label string
	Mode  uint8
	Tags  []ModeTag
}

// ModeChanger is the host port: it moves the device to a supported mode
// other than the current one. Success makes NewMode the CurrentMode; any
// other status is the response's — GenericFailure, InvalidInMode, a status
// the derivation defines, or a product-specific one (0x80 and above) —
// with text for the user. A Go error answers the invoke with FAILURE.
type ModeChanger interface {
	ChangeToMode(ctx context.Context, newMode uint8) (status Status, text string, err error)
}

// Config carries the construction parameters.
type Config struct {
	// Changer applies a ChangeToMode; required where the definition
	// accepts ChangeToMode (every derivation but MicrowaveOvenMode).
	Changer ModeChanger
	// SupportedModes is fixed for the server's life (quality F).
	SupportedModes []ModeOption
	// CurrentMode is the initial mode, a supported one.
	CurrentMode uint8
	// Features: FeatureDirectModeChange on RvcRunMode / RvcCleanMode.
	Features Feature
}

// Configuration and setter errors.
var (
	ErrNoChanger         = errors.New("modebase: a ModeChanger is required")
	ErrUnknownFeature    = errors.New("modebase: feature not defined for this cluster")
	ErrModeCount         = errors.New("modebase: SupportedModes needs 2 to 255 entries")
	ErrDuplicateLabel    = errors.New("modebase: duplicate label in supportedModes")
	ErrDuplicateMode     = errors.New("modebase: duplicate mode in supportedModes")
	ErrLabel             = errors.New("modebase: label exceeds 64 bytes")
	ErrTagCount          = errors.New("modebase: a mode has more or fewer mode tags than its ModeTags constraint allows")
	ErrDuplicateTag      = errors.New("modebase: a mode lists a tag twice")
	ErrDuplicateTagSet   = errors.New("modebase: two modes have the same set of tags")
	ErrNoStandardTag     = errors.New("modebase: a mode needs at least one standard tag")
	ErrRequiredTag       = errors.New("modebase: supportedModes lacks a tag the cluster requires")
	ErrExclusiveTags     = errors.New("modebase: provided supportedModes must not have Idle, Cleaning and Mapping mode tags together in one mode")
	ErrTagCombination    = errors.New("modebase: supportedModes combine tags the cluster forbids together")
	ErrUnsupportedMode   = errors.New("modebase: can not use unsupported mode")
	ErrInvalidHostStatus = errors.New("modebase: the mode changer answered a reserved status")
)

// kind is one ModeBase derivation: its generated definition, its
// ModeChangeStatus enum (ModeBase's values and its own) and the
// SupportedModes rule its matter.js server adds.
type kind struct {
	def      *spec.Cluster
	statuses *spec.Enum
	check    func([]ModeOption) error
	// supportedModes and response build the derivation's own generated
	// values, so SupportedModes is the definition's list and a
	// ChangeToModeResponse names its own cluster's response command
	// ([spec.ResponsePayload]).
	supportedModes func([]ModeOption) any
	response       func(status Status, text string) any
}

var (
	laundryWasherKind = kind{laundrywashermode.Definition, laundrywashermode.ModeChangeStatusDef, requireTag(LaundryTagNormal, "Normal"), laundrywashermodeModes, laundrywashermodeResponse}
	dishwasherKind    = kind{dishwashermode.Definition, dishwashermode.ModeChangeStatusDef, requireTag(DishwasherTagNormal, "Normal"), dishwashermodeModes, dishwashermodeResponse}
	rvcRunKind        = kind{rvcrunmode.Definition, rvcrunmode.ModeChangeStatusDef, checkRvcRun, rvcrunmodeModes, rvcrunmodeResponse}
	rvcCleanKind      = kind{rvccleanmode.Definition, rvccleanmode.ModeChangeStatusDef, checkRvcClean, rvccleanmodeModes, rvccleanmodeResponse}
	ovenKind          = kind{ovenmode.Definition, ovenmode.ModeChangeStatusDef, requireTag(OvenTagBake, "Bake"), ovenmodeModes, ovenmodeResponse}
	refrigeratorKind  = kind{rtcc.Definition, rtcc.ModeChangeStatusDef, requireTag(uint16(rtcc.ModeTagAuto), "Auto"), rtccModes, rtccResponse}
	microwaveKind     = kind{microwaveovenmode.Definition, microwaveovenmode.ModeChangeStatusDef, checkMicrowaveOven, microwaveovenmodeModes, microwaveovenmodeResponse}
	evseKind          = kind{energyevsemode.Definition, energyevsemode.ModeChangeStatusDef, checkEnergyEvse, energyevsemodeModes, energyevsemodeResponse}
	waterHeaterKind   = kind{waterheatermode.Definition, waterheatermode.ModeChangeStatusDef, checkWaterHeater, waterheatermodeModes, waterheatermodeResponse}
	demKind           = kind{deviceenergymanagementmode.Definition, deviceenergymanagementmode.ModeChangeStatusDef, checkDeviceEnergyManagement, deviceenergymanagementmodeModes, deviceenergymanagementmodeResponse}
)

// The per-derivation builders of [kind]: the same ModeBase shapes, each in
// its derivation's generated types.

func laundrywashermodeModes(modes []ModeOption) any {
	out := make([]laundrywashermode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]laundrywashermode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = laundrywashermode.ModeTagStruct{MfgCode: t.MfgCode, Value: laundrywashermode.ModeTag(t.Value)}
		}
		out[i] = laundrywashermode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func laundrywashermodeResponse(status Status, text string) any {
	return laundrywashermode.ChangeToModeResponse{Status: laundrywashermode.ModeChangeStatus(status), StatusText: text}
}

func dishwashermodeModes(modes []ModeOption) any {
	out := make([]dishwashermode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]dishwashermode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = dishwashermode.ModeTagStruct{MfgCode: t.MfgCode, Value: dishwashermode.ModeTag(t.Value)}
		}
		out[i] = dishwashermode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func dishwashermodeResponse(status Status, text string) any {
	return dishwashermode.ChangeToModeResponse{Status: dishwashermode.ModeChangeStatus(status), StatusText: text}
}

func rvcrunmodeModes(modes []ModeOption) any {
	out := make([]rvcrunmode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]rvcrunmode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = rvcrunmode.ModeTagStruct{MfgCode: t.MfgCode, Value: rvcrunmode.ModeTag(t.Value)}
		}
		out[i] = rvcrunmode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func rvcrunmodeResponse(status Status, text string) any {
	return rvcrunmode.ChangeToModeResponse{Status: rvcrunmode.ModeChangeStatus(status), StatusText: text}
}

func rvccleanmodeModes(modes []ModeOption) any {
	out := make([]rvccleanmode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]rvccleanmode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = rvccleanmode.ModeTagStruct{MfgCode: t.MfgCode, Value: rvccleanmode.ModeTag(t.Value)}
		}
		out[i] = rvccleanmode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func rvccleanmodeResponse(status Status, text string) any {
	return rvccleanmode.ChangeToModeResponse{Status: rvccleanmode.ModeChangeStatus(status), StatusText: text}
}

func ovenmodeModes(modes []ModeOption) any {
	out := make([]ovenmode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]ovenmode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = ovenmode.ModeTagStruct{MfgCode: t.MfgCode, Value: ovenmode.ModeTag(t.Value)}
		}
		out[i] = ovenmode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func ovenmodeResponse(status Status, text string) any {
	return ovenmode.ChangeToModeResponse{Status: ovenmode.ModeChangeStatus(status), StatusText: text}
}

func rtccModes(modes []ModeOption) any {
	out := make([]rtcc.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]rtcc.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = rtcc.ModeTagStruct{MfgCode: t.MfgCode, Value: rtcc.ModeTag(t.Value)}
		}
		out[i] = rtcc.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func rtccResponse(status Status, text string) any {
	return rtcc.ChangeToModeResponse{Status: rtcc.ModeChangeStatus(status), StatusText: text}
}

func microwaveovenmodeModes(modes []ModeOption) any {
	out := make([]microwaveovenmode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]microwaveovenmode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = microwaveovenmode.ModeTagStruct{MfgCode: t.MfgCode, Value: microwaveovenmode.ModeTag(t.Value)}
		}
		out[i] = microwaveovenmode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func microwaveovenmodeResponse(status Status, text string) any {
	return microwaveovenmode.ChangeToModeResponse{Status: microwaveovenmode.ModeChangeStatus(status), StatusText: text}
}

func energyevsemodeModes(modes []ModeOption) any {
	out := make([]energyevsemode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]energyevsemode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = energyevsemode.ModeTagStruct{MfgCode: t.MfgCode, Value: energyevsemode.ModeTag(t.Value)}
		}
		out[i] = energyevsemode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func energyevsemodeResponse(status Status, text string) any {
	return energyevsemode.ChangeToModeResponse{Status: energyevsemode.ModeChangeStatus(status), StatusText: text}
}

func waterheatermodeModes(modes []ModeOption) any {
	out := make([]waterheatermode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]waterheatermode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = waterheatermode.ModeTagStruct{MfgCode: t.MfgCode, Value: waterheatermode.ModeTag(t.Value)}
		}
		out[i] = waterheatermode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func waterheatermodeResponse(status Status, text string) any {
	return waterheatermode.ChangeToModeResponse{Status: waterheatermode.ModeChangeStatus(status), StatusText: text}
}

func deviceenergymanagementmodeModes(modes []ModeOption) any {
	out := make([]deviceenergymanagementmode.ModeOptionStruct, len(modes))
	for i, m := range modes {
		tags := make([]deviceenergymanagementmode.ModeTagStruct, len(m.Tags))
		for j, t := range m.Tags {
			tags[j] = deviceenergymanagementmode.ModeTagStruct{MfgCode: t.MfgCode, Value: deviceenergymanagementmode.ModeTag(t.Value)}
		}
		out[i] = deviceenergymanagementmode.ModeOptionStruct{Label: m.Label, Mode: m.Mode, ModeTags: tags}
	}
	return out
}

func deviceenergymanagementmodeResponse(status Status, text string) any {
	return deviceenergymanagementmode.ChangeToModeResponse{Status: deviceenergymanagementmode.ModeChangeStatus(status), StatusText: text}
}

func hasTag(m ModeOption, values ...uint16) bool {
	return slices.ContainsFunc(m.Tags, func(t ModeTag) bool { return slices.Contains(values, t.Value) })
}

// requireTag mirrors LaundryWasherModeServer / DishwasherModeServer
// #assertSupportedModes: "Provided supportedModes need to include at least
// Normal mode tag"; with Bake it mirrors OvenModeServer's, with Auto
// RefrigeratorAndTemperatureControlledCabinetModeServer's
// (packages/node/src/behaviors/<derivation>-mode/*ModeServer.ts).
func requireTag(value uint16, name string) func([]ModeOption) error {
	return func(modes []ModeOption) error {
		if !slices.ContainsFunc(modes, func(m ModeOption) bool { return hasTag(m, value) }) {
			return fmt.Errorf("%w: at least one %s mode", ErrRequiredTag, name)
		}
		return nil
	}
}

// checkRvcRun mirrors RvcRunModeServer #assertSupportedModes.
func checkRvcRun(modes []ModeOption) error {
	if err := requireTag(RvcRunTagIdle, "Idle")(modes); err != nil {
		return err
	}
	if err := requireTag(RvcRunTagCleaning, "Cleaning")(modes); err != nil {
		return err
	}
	for _, m := range modes {
		n := 0
		for _, v := range []uint16{RvcRunTagIdle, RvcRunTagCleaning, RvcRunTagMapping} {
			if hasTag(m, v) {
				n++
			}
		}
		if n > 1 {
			return fmt.Errorf("%w: mode %d", ErrExclusiveTags, m.Mode)
		}
	}
	return nil
}

// checkRvcClean mirrors RvcCleanModeServer #assertSupportedModes: "at
// least Vacuum or Mop mode tag".
func checkRvcClean(modes []ModeOption) error {
	if !slices.ContainsFunc(modes, func(m ModeOption) bool { return hasTag(m, RvcCleanTagVacuum, RvcCleanTagMop) }) {
		return fmt.Errorf("%w: at least one Vacuum or Mop mode", ErrRequiredTag)
	}
	return nil
}

// someMode reports whether a mode satisfies f.
func someMode(modes []ModeOption, f func(ModeOption) bool) bool { return slices.ContainsFunc(modes, f) }

// checkMicrowaveOven mirrors MicrowaveOvenModeServer #assertSupportedModes
// (packages/node/src/behaviors/microwave-oven-mode/MicrowaveOvenModeServer.ts):
// "exactly one Normal mode tag", and "must not have Normal and Defrost
// mode tags together in one mode".
func checkMicrowaveOven(modes []ModeOption) error {
	normal := 0
	for _, m := range modes {
		if hasTag(m, MicrowaveTagNormal) {
			normal++
		}
	}
	if normal != 1 {
		return fmt.Errorf("%w: exactly one Normal mode, have %d", ErrRequiredTag, normal)
	}
	if someMode(modes, func(m ModeOption) bool { return hasTag(m, MicrowaveTagNormal) && hasTag(m, MicrowaveTagDefrost) }) {
		return fmt.Errorf("%w: Normal and Defrost in one mode", ErrTagCombination)
	}
	return nil
}

// checkEnergyEvse mirrors EnergyEvseModeServer #assertSupportedModes
// (packages/node/src/behaviors/energy-evse-mode/EnergyEvseModeServer.ts):
// "Provided supportedModes need to include at least one Manual mode tag,
// but not together with TimeOfUse or SolarCharging".
func checkEnergyEvse(modes []ModeOption) error {
	if !someMode(modes, func(m ModeOption) bool {
		return hasTag(m, EvseTagManual) && !hasTag(m, EvseTagTimeOfUse, EvseTagSolarCharging)
	}) {
		return fmt.Errorf("%w: at least one Manual mode without TimeOfUse or SolarCharging", ErrRequiredTag)
	}
	return nil
}

// checkWaterHeater mirrors WaterHeaterModeServer #assertSupportedModes
// (packages/node/src/behaviors/water-heater-mode/WaterHeaterModeServer.ts)
// as its code reads, not its message: every one of Manual and Off occurs
// in some mode, and no mode with Off, Manual or Timed has more than one
// tag.
func checkWaterHeater(modes []ModeOption) error {
	for _, v := range []uint16{WaterHeaterTagManual, WaterHeaterTagOff} {
		if !someMode(modes, func(m ModeOption) bool { return hasTag(m, v) }) {
			return fmt.Errorf("%w: a Manual and an Off mode", ErrRequiredTag)
		}
	}
	for _, v := range []uint16{WaterHeaterTagOff, WaterHeaterTagManual, WaterHeaterTagTimed} {
		if someMode(modes, func(m ModeOption) bool { return hasTag(m, v) && len(m.Tags) > 1 }) {
			return fmt.Errorf("%w: Off, Manual or Timed in a mode with more than one tag", ErrTagCombination)
		}
	}
	return nil
}

// checkDeviceEnergyManagement mirrors DeviceEnergyManagementModeServer
// #assertSupportedModes
// (packages/node/src/behaviors/device-energy-management-mode/DeviceEnergyManagementModeServer.ts):
// each of NoOptimization, LocalOptimization and GridOptimization occurs in
// some mode, and none of DeviceOptimization, LocalOptimization and
// GridOptimization occurs in a mode that also has NoOptimization.
func checkDeviceEnergyManagement(modes []ModeOption) error {
	for _, v := range []uint16{DemTagNoOptimization, DemTagLocalOptimization, DemTagGridOptimization} {
		if !someMode(modes, func(m ModeOption) bool { return hasTag(m, v) }) {
			return fmt.Errorf("%w: a NoOptimization, a LocalOptimization and a GridOptimization mode", ErrRequiredTag)
		}
	}
	for _, v := range []uint16{DemTagDeviceOptimization, DemTagLocalOptimization, DemTagGridOptimization} {
		if someMode(modes, func(m ModeOption) bool { return hasTag(m, v) && hasTag(m, DemTagNoOptimization) }) {
			return fmt.Errorf("%w: NoOptimization with an optimization tag in one mode", ErrTagCombination)
		}
	}
	return nil
}

// Server implements [contract.ClusterServer] for one ModeBase derivation.
//
// Its state — SupportedModes and CurrentMode — is its own; the generated
// store beside it ([specserver.SelfHeld]) reads that state through a source and
// carries the typed server's command path: a ChangeToMode is admitted
// against the definition with the state's values as peers, a host's
// handler or the server's own logic runs, and the response is checked
// ([specserver.InvokeHeld], decision 154).
type Server struct {
	cluster.AttributeChanges
	specserver.SelfHeld
	k       kind
	bounds  bounds
	inst    *specserver.Elements
	srv     *specserver.Server
	changer ModeChanger
	modes   []ModeOption

	// cmd serialises ChangeToMode: the read of CurrentMode, its checks,
	// the host's change and the store are one step (R2-P6-conc-1414).
	cmd sync.Mutex
	// mu guards current.
	mu      sync.Mutex
	current uint8
}

// modeSource answers the store's reads from the server's own state.
type modeSource struct{ s *Server }

// MatterAttribute implements [specserver.Source].
func (m modeSource) MatterAttribute(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case AttrSupportedModes, AttrCurrentMode:
		return m.s.MatterRead(attrID)
	}
	return nil, false
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterAttributeLister  = (*Server)(nil)
	_ contract.ClusterCommandLister    = (*Server)(nil)
	_ contract.ClusterEventLister      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
)

// NewLaundryWasherMode builds a LaundryWasherMode (0x0051) server.
func NewLaundryWasherMode(cfg Config) (*Server, error) { return newServer(laundryWasherKind, cfg) }

// NewDishwasherMode builds a DishwasherMode (0x0059) server.
func NewDishwasherMode(cfg Config) (*Server, error) { return newServer(dishwasherKind, cfg) }

// NewRvcRunMode builds an RvcRunMode (0x0054) server.
func NewRvcRunMode(cfg Config) (*Server, error) { return newServer(rvcRunKind, cfg) }

// NewRvcCleanMode builds an RvcCleanMode (0x0055) server.
func NewRvcCleanMode(cfg Config) (*Server, error) { return newServer(rvcCleanKind, cfg) }

// NewOvenMode builds an OvenMode server.
func NewOvenMode(cfg Config) (*Server, error) { return newServer(ovenKind, cfg) }

// NewRefrigeratorAndTemperatureControlledCabinetMode builds a
// RefrigeratorAndTemperatureControlledCabinetMode server.
func NewRefrigeratorAndTemperatureControlledCabinetMode(cfg Config) (*Server, error) {
	return newServer(refrigeratorKind, cfg)
}

// NewMicrowaveOvenMode builds a MicrowaveOvenMode server. Its definition
// disallows ChangeToMode, so Config.Changer is not used.
func NewMicrowaveOvenMode(cfg Config) (*Server, error) { return newServer(microwaveKind, cfg) }

// NewEnergyEvseMode builds an EnergyEvseMode server.
func NewEnergyEvseMode(cfg Config) (*Server, error) { return newServer(evseKind, cfg) }

// NewWaterHeaterMode builds a WaterHeaterMode server.
func NewWaterHeaterMode(cfg Config) (*Server, error) { return newServer(waterHeaterKind, cfg) }

// NewDeviceEnergyManagementMode builds a DeviceEnergyManagementMode server.
func NewDeviceEnergyManagementMode(cfg Config) (*Server, error) { return newServer(demKind, cfg) }

func newServer(k kind, cfg Config) (*Server, error) {
	// An undefined bit, or DEPONOFF — "X" in every derivation served here.
	inst, err := specserver.NewElements(k.def, specserver.Selection{Features: uint32(cfg.Features)})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownFeature, err)
	}
	accepts := inst.Accepts(CmdChangeToMode)
	if cfg.Changer == nil && accepts {
		return nil, ErrNoChanger
	}
	b := boundsOf(k.def)
	if err := checkModes(cfg.SupportedModes, b); err != nil {
		return nil, err
	}
	if err := k.check(cfg.SupportedModes); err != nil {
		return nil, err
	}
	modes := make([]ModeOption, len(cfg.SupportedModes))
	for i, m := range cfg.SupportedModes {
		modes[i] = ModeOption{Label: m.Label, Mode: m.Mode, Tags: slices.Clone(m.Tags)}
	}
	s := &Server{k: k, bounds: b, changer: cfg.Changer, modes: modes, current: cfg.CurrentMode}
	sc := specserver.Config{Source: modeSource{s}}
	if accepts {
		sc.Handlers = map[datatype.CommandID]specserver.CommandHandler{CmdChangeToMode: s.changeToMode}
	}
	srv, err := specserver.New(k.def, specserver.Selection{Features: uint32(cfg.Features)}, sc)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownFeature, err)
	}
	s.srv, s.inst, s.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	// The mode servers' initialize: ModeUtils.assertMode(supportedModes,
	// currentMode).
	if !s.supports(cfg.CurrentMode) {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedMode, cfg.CurrentMode)
	}
	return s, nil
}

// bounds are the derivation's schema limits, each read from its generated
// definition: the SupportedModes count, a ModeOptionStruct's Label and
// ModeTags, and the ChangeToModeResponse StatusText. The ModeTags bound is
// "1 to 8" in every derivation but MicrowaveOvenMode, whose "max 8" has
// no lower bound. matter.js's ModeUtils.assertSupportedModes
// (packages/node/src/behaviors/mode-base/ModeUtils.ts:16-29) checks only
// duplicate labels and modes, so the counts and lengths are the schema's
// alone.
type bounds struct {
	modesMin, modesMax int
	labelMax           int
	tagMin, tagMax     int
	statusTextMax      int
}

// boundsOf reads [bounds] from def.
func boundsOf(def *spec.Cluster) bounds {
	var b bounds
	modes := def.Attribute(AttrSupportedModes)
	b.modesMin, b.modesMax = constraintBounds(modes.Constraint)
	option := modes.Type.Entry.Type.Struct.Fields
	_, b.labelMax = constraintBounds(fieldNamed(option, "Label").Constraint)
	b.tagMin, b.tagMax = constraintBounds(fieldNamed(option, "ModeTags").Constraint)
	if response := def.Command(CmdChangeToModeResponse, spec.Response); response != nil {
		_, b.statusTextMax = constraintBounds(fieldNamed(response.Fields, "StatusText").Constraint)
	}
	return b
}

// fieldNamed is the field of fields called name.
func fieldNamed(fields []spec.Field, name string) spec.Field {
	return fields[slices.IndexFunc(fields, func(f spec.Field) bool { return f.Name == name })]
}

// constraintBounds is c's range; an absent lower bound is 0.
func constraintBounds(c spec.Constraint) (lo, hi int) {
	if c.Min != nil {
		lo = int(c.Min.Int)
	}
	return lo, int(c.Max.Int)
}

// checkModes validates SupportedModes against ModeUtils.assertSupportedModes,
// the schema constraints ([bounds]) and the ModeBase specification text.
func checkModes(modes []ModeOption, b bounds) error {
	if len(modes) < b.modesMin || len(modes) > b.modesMax {
		return fmt.Errorf("%w: %d", ErrModeCount, len(modes))
	}
	labels := map[string]bool{}
	values := map[uint8]bool{}
	var tagSets [][]ModeTag
	for _, m := range modes {
		if labels[m.Label] {
			return fmt.Errorf("%w: %s", ErrDuplicateLabel, m.Label)
		}
		if values[m.Mode] {
			return fmt.Errorf("%w: %d", ErrDuplicateMode, m.Mode)
		}
		labels[m.Label], values[m.Mode] = true, true
		if len(m.Label) > b.labelMax || !utf8.ValidString(m.Label) {
			return fmt.Errorf("%w: mode %d", ErrLabel, m.Mode)
		}
		if len(m.Tags) < b.tagMin || len(m.Tags) > b.tagMax {
			return fmt.Errorf("%w: mode %d has %d", ErrTagCount, m.Mode, len(m.Tags))
		}
		// "Each mode tag in this field shall be distinct from other mode
		// tags in this field" and "A mode option shall be associated with
		// at least one standard mode tag" (mode-base.resource.ts,
		// ModeOptionStruct.ModeTags) — for a mode that lists tags: an empty
		// list is what MicrowaveOvenMode's "max 8" allows.
		standard := false
		for i, t := range m.Tags {
			if slices.ContainsFunc(m.Tags[:i], func(u ModeTag) bool { return sameTag(t, u) }) {
				return fmt.Errorf("%w: mode %d", ErrDuplicateTag, m.Mode)
			}
			standard = standard || t.MfgCode == nil
		}
		if !standard && len(m.Tags) > 0 {
			return fmt.Errorf("%w: mode %d", ErrNoStandardTag, m.Mode)
		}
		// "The set of ModeTags listed in each entry in this list shall be
		// distinct from the sets of ModeTags listed in the other entries"
		// (mode-base.resource.ts, SupportedModes).
		for _, other := range tagSets {
			if sameTagSet(m.Tags, other) {
				return fmt.Errorf("%w: mode %d", ErrDuplicateTagSet, m.Mode)
			}
		}
		tagSets = append(tagSets, m.Tags)
	}
	return nil
}

func sameTag(a, b ModeTag) bool {
	return a.Value == b.Value && (a.MfgCode == nil) == (b.MfgCode == nil) && (a.MfgCode == nil || *a.MfgCode == *b.MfgCode)
}

// sameTagSet compares two tag lists as sets; each list's tags are
// distinct.
func sameTagSet(a, b []ModeTag) bool {
	if len(a) != len(b) {
		return false
	}
	for _, t := range a {
		if !slices.ContainsFunc(b, func(u ModeTag) bool { return sameTag(t, u) }) {
			return false
		}
	}
	return true
}

func (s *Server) supports(mode uint8) bool {
	return slices.ContainsFunc(s.modes, func(m ModeOption) bool { return m.Mode == mode })
}

// Revision returns the cluster revision of the generated definition.
func (s *Server) Revision() uint16 { return s.inst.Revision() }

// MatterClusterID returns the derivation's cluster id.
func (s *Server) MatterClusterID() datatype.ClusterID { return s.inst.MatterClusterID() }

// MatterAttributes implements [contract.ClusterAttributeLister].
func (s *Server) MatterAttributes() []datatype.AttributeID { return s.inst.MatterAttributes() }

// MatterReportable lists CurrentMode; SupportedModes is fixed.
func (s *Server) MatterReportable() []datatype.AttributeID { return s.inst.MatterReportable() }

// MatterAcceptedCommands implements [contract.ClusterCommandLister].
func (s *Server) MatterAcceptedCommands() []datatype.CommandID {
	return s.inst.MatterAcceptedCommands()
}

// MatterGeneratedCommands implements [contract.ClusterCommandLister].
func (s *Server) MatterGeneratedCommands() []datatype.CommandID {
	return s.inst.MatterGeneratedCommands()
}

// MatterEvents implements [contract.ClusterEventLister]: ModeBase defines
// no event.
func (s *Server) MatterEvents() []datatype.EventID { return s.inst.MatterEvents() }

// MatterRead resolves an attribute.
func (s *Server) MatterRead(attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	switch attrID {
	case AttrSupportedModes:
		return s.k.supportedModes(s.modes), true
	case AttrCurrentMode:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.current, true
	}
	return nil, false
}

// MatterWrite refuses every write: SupportedModes and CurrentMode are
// read-only, StartUpMode and OnMode are not served. The definition
// answers each with its status.
func (s *Server) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	_, err := s.inst.ValidateWrite(attrID, value, nil)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *Server) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke answers ChangeToMode with a ChangeToModeResponse where the
// definition accepts it (MicrowaveOvenMode's does not): the request held
// to the definition, then a host's handler ([specserver.SelfHeld.Handle]) or
// the server's own logic, the response checked ([specserver.InvokeHeld]).
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// changeToMode is the server's own ChangeToMode, which [specserver.InvokeHeld]
// runs when the host registered no handler with [specserver.SelfHeld.Handle];
// the request's model check is the endpoint dispatcher's
// ([specserver.CheckRequest]).
func (s *Server) changeToMode(ctx context.Context, fields any) (any, error) {
	newMode, ok := changeToModeRequest(fields)
	if !ok {
		return nil, statusError{im.StatusInvalidCommand, fmt.Sprintf("modebase: ChangeToMode fields %T", fields)}
	}
	s.cmd.Lock()
	defer s.cmd.Unlock()
	s.mu.Lock()
	current := s.current
	s.mu.Unlock()
	// ModeUtils.assertModeChange.
	if newMode == current {
		return s.k.response(StatusSuccess, ""), nil
	}
	if !s.supports(newMode) {
		return s.k.response(StatusUnsupportedMode, fmt.Sprintf("Unsupported mode: %d", newMode)), nil
	}
	if s.runModeLocked(current, newMode) {
		return s.k.response(StatusInvalidInMode, "Change to a non-idle mode is only allowed from idle"), nil
	}
	status, text, err := s.changer.ChangeToMode(ctx, newMode)
	if err != nil {
		return nil, fmt.Errorf("modebase: ChangeToMode %d: %w", newMode, err)
	}
	if !s.validHostStatus(status) {
		return nil, statusError{im.StatusFailure, fmt.Sprintf("%v: 0x%02X", ErrInvalidHostStatus, uint8(status))}
	}
	if status == StatusSuccess {
		s.setCurrent(contract.OriginCommand, newMode)
	}
	return s.k.response(status, truncate(text, s.bounds.statusTextMax)), nil
}

// runModeLocked is RvcRunMode's DIRECTMODECH rule, the one this server can
// judge on its own: without the feature, a change between two modes that
// both lack the Idle tag answers InvalidInMode ("If the implementation
// does not support such a change, the ChangeToModeResponse command shall
// have the StatusCode field set to the InvalidInMode value",
// packages/model/src/standard/resources/rvc-run-mode.resource.ts:24-28);
// a change to or from an Idle mode stays the host's. matter.js's
// RvcRunModeServer.changeToMode does not check it
// (packages/node/src/behaviors/rvc-run-mode/RvcRunModeServer.ts:71-77);
// this mirrors connectedhomeip's RVC example, the device the CSA case
// TC_RVCRUNM_2_2 (steps 6-7) is written against
// (examples/rvc-app/rvc-common/src/rvc-device.cpp:53-57 at the harness pin
// 6170af8461b10b1766044122ac83332c6d00ab20). RvcCleanMode's rule reads
// RvcRunMode's CurrentMode, which this server cannot see: there the host's
// [ModeChanger] answers InvalidInMode.
func (s *Server) runModeLocked(current, newMode uint8) bool {
	if s.k.def != rvcrunmode.Definition || s.inst.FeatureMap()&uint32(FeatureDirectModeChange) != 0 {
		return false
	}
	return !s.modeHasTag(current, RvcRunTagIdle) && !s.modeHasTag(newMode, RvcRunTagIdle)
}

// modeHasTag reports whether the supported mode carries the standard tag.
func (s *Server) modeHasTag(mode uint8, tag uint16) bool {
	for _, m := range s.modes {
		if m.Mode == mode {
			return slices.ContainsFunc(m.Tags, func(t ModeTag) bool { return t.MfgCode == nil && t.Value == tag })
		}
	}
	return false
}

// changeToModeRequest reads the request the bridge hands over: the
// derivation's generated ChangeToModeRequest, which its definition decodes
// (bridge/fields_definition.go), by value or by pointer; the payload is
// ModeBase's in every derivation.
func changeToModeRequest(fields any) (newMode uint8, ok bool) {
	for _, of := range newModeOf {
		if mode, ok := of(fields); ok {
			return mode, true
		}
	}
	return 0, false
}

// newModeOf reads NewMode from each derivation's generated request.
var newModeOf = []func(any) (uint8, bool){
	modeOf[laundrywashermode.ChangeToModeRequest](func(r laundrywashermode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[rvcrunmode.ChangeToModeRequest](func(r rvcrunmode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[rvccleanmode.ChangeToModeRequest](func(r rvccleanmode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[dishwashermode.ChangeToModeRequest](func(r dishwashermode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[ovenmode.ChangeToModeRequest](func(r ovenmode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[rtcc.ChangeToModeRequest](func(r rtcc.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[energyevsemode.ChangeToModeRequest](func(r energyevsemode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[waterheatermode.ChangeToModeRequest](func(r waterheatermode.ChangeToModeRequest) uint8 { return r.NewMode }),
	modeOf[deviceenergymanagementmode.ChangeToModeRequest](func(r deviceenergymanagementmode.ChangeToModeRequest) uint8 { return r.NewMode }),
}

// modeOf adapts one generated request type, by value or by pointer
// ([specserver.RequestOf]).
func modeOf[T any](get func(T) uint8) func(any) (uint8, bool) {
	return func(fields any) (uint8, bool) {
		r, ok := specserver.RequestOf[T](fields)
		if !ok {
			return 0, false
		}
		return get(r), true
	}
}

// validHostStatus accepts what a device may answer: ModeChangeStatus as
// the definition allows, incl. the manufacturer range — Success,
// GenericFailure, InvalidInMode, a status the derivation defines, or one
// in MfgCodes (128..191, mode-base.element.ts:79 "MfgCodes", constraint
// "128 to 191"). UnsupportedMode is the server's own answer. This
// is the module's own guard on the host port: matter.js's ModeBase server
// checks no host status.
func (s *Server) validHostStatus(st Status) bool {
	if st == StatusUnsupportedMode {
		return false
	}
	return s.inst.EnumSupported(s.k.statuses, uint64(st))
}

// truncate cuts text to at most n bytes on a rune boundary.
func truncate(text string, n int) string {
	if len(text) <= n {
		return text
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// SetCurrentMode records a mode change the device made on its own — "the
// value of this attribute may change at any time via an out-of-band
// interaction" (mode-base.resource.ts, CurrentMode). The mode must be a
// supported one, as the mode servers' currentMode$Changing reactor
// asserts (ModeUtils.assertMode).
func (s *Server) SetCurrentMode(mode uint8) error {
	if !s.supports(mode) {
		return fmt.Errorf("%w: %d", ErrUnsupportedMode, mode)
	}
	s.setCurrent(contract.OriginHostSet, mode)
	return nil
}

func (s *Server) setCurrent(origin contract.Origin, mode uint8) {
	s.mu.Lock()
	if s.current == mode {
		s.mu.Unlock()
		return
	}
	s.current = mode
	s.mu.Unlock()
	s.NotifyFrom(origin, AttrCurrentMode)
}

// statusError carries an exact IM status to the dispatcher.
type statusError struct {
	status im.StatusCode
	msg    string
}

func (e statusError) Error() string                   { return e.msg }
func (e statusError) MatterStatusCode() im.StatusCode { return e.status }

var _ im.StatusCodeError = statusError{}
