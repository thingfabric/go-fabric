// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package chipdm

import (
	"slices"
	"strings"
)

// Class is why a difference between the snapshot and CHIP's data model is
// acknowledged. Class (iii), representation only, has no entries: those
// differences are normalized away in compare.go and counted per rule.
type Class string

const (
	// ClassMatterJS (i): the snapshot keeps matter.js's value: the entry's
	// reason is the specification text matter.js cites, a matter.js override
	// (support/models/src/local/) with its stated reason, or matter.js's own
	// by-design table.
	ClassMatterJS Class = "i"

	// ClassCHIP (ii): the snapshot differs from CHIP's data model and the
	// difference is not explained by (i): CHIP's is the model the
	// certification cases use.
	// A certifiability risk wherever go-fabric's behaviour depends on the
	// snapshot's value; each entry says whether it does.
	ClassCHIP Class = "ii"

	// ClassHarness (iv): the certification harness's own data-model
	// parsing already corrects or excuses the difference.
	ClassHarness Class = "iv"
)

// Acknowledgement is one reviewed difference. It matches a Difference by
// property and both values exactly — a change on either side stops it
// matching, so the difference surfaces again — and by path: "*." in front is
// one element or more, "*" inside is one (matter.js by-design.ts matches,
// extended by the segment wildcard). Paths and values compare canonically.
type Acknowledgement struct {
	Class    Class
	Path     string
	Property string
	Chip     string
	Ours     string
	Reason   string

	// Source cites where the reason is established.
	Source string

	// Impact is, for class (ii), whether go-fabric's behaviour depends on
	// the snapshot's value and what was done about it.
	Impact string
}

const (
	byDesign      = "matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES"
	localOverride = "matter.js support/models/src/local/"
	specParsing   = "connectedhomeip src/python_testing/matter_testing_infrastructure/matter/testing/spec_parsing.py build_xml_clusters"
	okNotSuccess  = "One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change"
	sentinel      = "The constraint is a range or a sentinel; CHIP's XML has only the sentinel"
	unscaled      = "percent100ths counts hundredths, so 0.01 percent is 1; CHIP writes the percent value"
	critical      = "The priority depends on the state, CRITICAL for some and INFO allowed for the rest; " +
		"matter.js takes CRITICAL for all, in an override of DoorLock"
	fieldSelected = "The conformance refers to a field of the request; CHIP's XML gives the request alone"
	modeStatus    = "A mode cluster has status codes of its own, in matter.js the type ModeChangeStatus; CHIP gives the field the global status type"
	respMax       = "RESP_MAX is 900: matter.js has the number, CHIP the name"
	elements      = "matter.js packages/model/src/standard/elements/"
	enumRange     = "The specification reserves the manufacturer range of this enum; matter.js models it as a range " +
		"member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values"
	wncvTable = "matter.js states the lift / tilt feature each covering type needs; the specification's enum table " +
		"has no conformance column, so CHIP marks every value M"
)

// Acknowledged is the reviewed table. Class (i) entries from matter.js's
// by-design.ts cite its entry; the reason is in this module's words.
var Acknowledged = []Acknowledgement{
	// --- (i) matter.js by-design.ts ---------------------------------------
	{ClassMatterJS, "ClosureDimension.Resolution", "default", "0.01", "1", unscaled, byDesign, ""},
	{ClassMatterJS, "ClosureDimension.StepValue", "default", "0.01", "1", unscaled, byDesign, ""},
	{ClassMatterJS, "GeneralCommissioning.ArmFailSafeResponse.ErrorCode", "default", "success", "0", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "GeneralCommissioning.SetRegulatoryConfigResponse.ErrorCode", "default", "success", "0", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "GeneralCommissioning.CommissioningCompleteResponse.ErrorCode", "default", "success", "0", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "GeneralCommissioning.SetTcAcknowledgementsResponse.ErrorCode", "default", "success", "0", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "OperationalCredentials.NocResponse.FabricIndex", "conformance", "statuscode==success,o", "statuscode==ok,o", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "JointFabricAdministrator.IcaccsrResponse.Icaccsr", "conformance", "statuscode==success,o", "statuscode==ok,o", okNotSuccess, byDesign, ""},
	{ClassMatterJS, "DoorLock.DoorStateChange", "priority", "desc", "critical", critical, byDesign, ""},
	{ClassMatterJS, "DoorLock.LockOperation", "priority", "desc", "critical", critical, byDesign, ""},
	{ClassMatterJS, "DoorLock.LockOperationError", "priority", "desc", "critical", critical, byDesign, ""},
	{ClassMatterJS, "DoorLock.ClearWeekDaySchedule.WeekDayIndex", "constraint", "254", "1tonumberofweekdayschedulessupportedperuser,254", sentinel, byDesign, ""},
	{ClassMatterJS, "DoorLock.ClearYearDaySchedule.YearDayIndex", "constraint", "254", "1tonumberofyeardayschedulessupportedperuser,254", sentinel, byDesign, ""},
	{ClassMatterJS, "DoorLock.ClearHolidaySchedule.HolidayIndex", "constraint", "254", "1tonumberofholidayschedulessupported,254", sentinel, byDesign, ""},
	{ClassMatterJS, "DoorLock.ClearUser.UserIndex", "constraint", "65534", "1tonumberoftotaluserssupported,65534", sentinel, byDesign, ""},
	{
		ClassMatterJS, "IlluminanceMeasurement.MeasuredValue", "constraint", "0", "0,minmeasuredvaluetomaxmeasuredvalue",
		"The constraint is 0 or a range; CHIP's XML has only the 0", byDesign, "",
	},
	{
		ClassMatterJS, "Thermostat.SetpointChangeAmount", "type", "int16s", "temperaturedifference",
		"A temperature type in the specification, its base integer in CHIP", byDesign, "",
	},
	{
		ClassMatterJS, "ContentLauncher.ContentSearchStruct.ParameterList", "default", "0", "undefined",
		"No fallback in the specification; CHIP has a 0, which no list can be", byDesign, "",
	},
	{ClassMatterJS, "*.SolicitOfferResponse.VideoStreamId", "conformance", "solicitoffer,d", "solicitoffer.videostreamid,d", fieldSelected, byDesign, ""},
	{ClassMatterJS, "*.SolicitOfferResponse.AudioStreamId", "conformance", "solicitoffer,d", "solicitoffer.audiostreamid,d", fieldSelected, byDesign, ""},
	{ClassMatterJS, "*.ProvideOfferResponse.VideoStreamId", "conformance", "provideoffer,d", "provideoffer.videostreamid,d", fieldSelected, byDesign, ""},
	{ClassMatterJS, "*.ProvideOfferResponse.AudioStreamId", "conformance", "provideoffer,d", "provideoffer.audiostreamid,d", fieldSelected, byDesign, ""},
	{
		ClassMatterJS, "KeypadInput.CecKeyCodeEnum.Reserved", "field", "present", "absent",
		"A reserved code is no value; CHIP lists it", byDesign, "",
	},
	{
		ClassMatterJS, "Messages.MessageID", "datatype", "absent", "present",
		"A type of the cluster, which CHIP's tools have built in", byDesign, "",
	},
	{
		ClassMatterJS, "ScenesManagement.LogicalSceneTable", "datatype", "absent", "present",
		"A type of the cluster, missing in CHIP's XML", byDesign, "",
	},
	{ClassMatterJS, "*.ModeChangeStatus", "datatype", "absent", "present", modeStatus, byDesign, ""},
	{ClassMatterJS, "RvcCleanMode.StatusCodeEnum", "datatype", "present", "absent", "In matter.js the type is called ModeChangeStatus", byDesign, ""},
	{ClassMatterJS, "RvcRunMode.StatusCodeEnum", "datatype", "present", "absent", "In matter.js the type is called ModeChangeStatus", byDesign, ""},
	{
		ClassMatterJS, "Thermostat.MinSetpointDeadBand", "constraint", "0to127", "0to12.7°c",
		"One bound in two notations: degrees here, the encoded tenths in CHIP", byDesign, "",
	},
	{ClassMatterJS, "OperationalCredentials.AttestationResponse.AttestationElements", "constraint", "maxresp_max", "max900", respMax, byDesign, ""},
	{ClassMatterJS, "OperationalCredentials.CsrResponse.NocsrElements", "constraint", "maxresp_max", "max900", respMax, byDesign, ""},
	{
		ClassMatterJS, "OtaSoftwareUpdateRequestor.AnnounceOtaProvider", "access fabric", "absent", "F",
		"A fabric-scoped command; the XML has no mark for that", byDesign, "",
	},

	// --- (i) matter.js overrides (support/models/src/local/) ---------------
	{
		ClassMatterJS, "ColorControl.RemainingTime", "constraint", "max65534", "0to65535",
		"65535 stands for \"endless\" while a color loop runs", localOverride + "ColorControlOverrides.ts", "",
	},
	{
		ClassMatterJS, "ColorControl.ColorTemperatureMireds", "constraint", "max65279", "colortempphysicalminmiredstocolortempphysicalmaxmireds",
		"The physical bounds the specification's prose states, which validate a value against the device", localOverride + "ColorControlOverrides.ts", "",
	},
	{
		ClassMatterJS, "CommodityTariff.TariffComponentStruct.PeakPeriod", "default", "0", "undefined",
		"The specification states 0 as the default of a struct-typed field, which no struct can be", localOverride + "CommodityTariffOverrides.ts", "",
	},
	{
		ClassMatterJS, "CommodityTariff.TariffComponentStruct.PowerThreshold", "default", "0", "undefined",
		"The specification states 0 as the default of a struct-typed field, which no struct can be", localOverride + "CommodityTariffOverrides.ts", "",
	},
	{
		ClassMatterJS, "FanControl.FanModeEnum.Medium", "conformance", "[low]", "o",
		"\"[Low]\" names another enum value, which a value's conformance cannot be evaluated against", localOverride + "FanControl.ts", "",
	},
	{
		ClassMatterJS, "JointFabricDatastore.DatastoreAccessControlEntryStruct.Subjects", "constraint", "maxsubjectsperaccesscontrolentry", "none",
		"The bound is an attribute of another cluster (Access Control), which a constraint cannot reach", localOverride + "JointFabricDatastoreOverrides.ts", "",
	},
	{
		ClassMatterJS, "JointFabricDatastore.DatastoreAccessControlEntryStruct.Targets", "constraint", "maxtargetsperaccesscontrolentry", "none",
		"The bound is an attribute of another cluster (Access Control), which a constraint cannot reach", localOverride + "JointFabricDatastoreOverrides.ts", "",
	},
	{
		ClassMatterJS, "LocalizationConfiguration.ActiveLocale", "constraint", "max35", "insupportedlocales",
		"Validates the value against SupportedLocales, whose entries the specification bounds to 35", localOverride + "LocalizationConfigurationOverrides.ts", "",
	},
	{
		ClassMatterJS, "OtaSoftwareUpdateRequestor.UpdateStateProgress", "quality", "nullable", "nullable quieter",
		"The specification asks nodes not to over-report progress; Q states that", localOverride + "OtaSoftwareUpdateRequestor.ts", "",
	},
	{
		ClassMatterJS, "UserLabel.LabelList", "constraint", "desc", "min0",
		"\"Minimum 4\" means a node supports at least four entries; an empty list is valid", localOverride + "UserLabelOverrides.ts", "",
	},
	{
		ClassMatterJS, "TlsClientManagement.FindEndpointResponse.Endpoint", "constraint", "0to65534", "none",
		"The bound is TLSEndpointID's, a number's, and stands on a struct, where it cannot be applied",
		localOverride + "TlsClientManagementOverrides.ts", "",
	},
	{
		ClassMatterJS, "DoorLock.OperatingModesBitmap.AlwaysSet", "field", "absent", "present",
		"The bitmap is inverse; the bits the specification leaves unnamed are always set", localOverride + "DoorLockOverrides.ts", "",
	},
	{
		ClassMatterJS, "Thermostat.HVACSystemTypeBitmap", "datatype", "absent", "present",
		"Types of the attributes Matter 1.5.1 removed, kept for clients until 1.7", localOverride + "ThermostatOverrides.ts", "",
	},
	{
		ClassMatterJS, "Thermostat.ProgrammingOperationModeBitmap", "datatype", "absent", "present",
		"Types of the attributes Matter 1.5.1 removed, kept for clients until 1.7", localOverride + "ThermostatOverrides.ts", "",
	},
	{ClassMatterJS, "WindowCovering.TypeEnum.*", "conformance", "m", "!tl&lf", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.TypeEnum.*", "conformance", "m", "!lf&tl", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.TypeEnum.*", "conformance", "m", "!lf&tl|!tl&lf", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.TypeEnum.*", "conformance", "m", "o", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.EndProductTypeEnum.*", "conformance", "m", "!tl&lf", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.EndProductTypeEnum.*", "conformance", "m", "!lf&tl", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.EndProductTypeEnum.*", "conformance", "m", "lf&tl", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{ClassMatterJS, "WindowCovering.EndProductTypeEnum.*", "conformance", "m", "!lf&tl|!tl&lf", wncvTable, localOverride + "WindowCoveringOverrides.ts", ""},
	{
		ClassMatterJS, "WindowCovering.TypeEnum.TiltBlindLift", "field", "absent", "present",
		"Value 8 keeps its earlier name; CHIP names it TiltBlindLiftAndTilt (same value)", localOverride + "WindowCoveringOverrides.ts", "",
	},
	{
		ClassMatterJS, "WindowCovering.TypeEnum.TiltBlindLiftAndTilt", "field", "present", "absent",
		"Value 8 keeps its earlier name TiltBlindLift (same value)", localOverride + "WindowCoveringOverrides.ts", "",
	},
	{
		ClassMatterJS, "WindowCovering.GoToLiftPercentage.Ignored", "field", "absent", "present",
		"The specification defines a second field CHIP does not use; matter.js disallows it (X) to follow the de-facto standard",
		localOverride + "WindowCoveringOverrides.ts", "",
	},
	{
		ClassMatterJS, "WindowCovering.GoToTiltPercentage.Ignored", "field", "absent", "present",
		"The specification defines a second field CHIP does not use; matter.js disallows it (X) to follow the de-facto standard",
		localOverride + "WindowCoveringOverrides.ts", "",
	},
	{
		ClassMatterJS, "ModeSelect.StandardNamespace", "type", "enum16", "namespace",
		"The namespace type lists the standard namespace ids and no other, as wide as a semantic tag's " +
			"NamespaceID (enum8); none of them needs more; TLV carries the value at its own width",
		localOverride + "ModeSelectOverrides.ts", "",
	},
	{
		ClassMatterJS, "WindowCovering.MovementStatus", "datatype", "absent", "present",
		"The formal type of the OperationalStatus bit fields, which the specification describes in prose", localOverride + "WindowCoveringOverrides.ts", "",
	},

	// --- (i) matter.js models the specification's enum ranges --------------
	{ClassMatterJS, "*.ModeTag.MfgTags", "field", "absent", "present", enumRange, elements + "mode-base.element.ts", ""},
	{ClassMatterJS, "*.ErrorStateEnum.ManufacturerError", "field", "absent", "present", enumRange, elements + "operational-state.element.ts", ""},
	{ClassMatterJS, "*.OperationalStateEnum.ManufacturerStates", "field", "absent", "present", enumRange, elements + "operational-state.element.ts", ""},
	{ClassMatterJS, "ClosureControl.ClosureErrorEnum.ManufacturerError", "field", "absent", "present", enumRange, elements + "closure-control.element.ts", ""},
	{ClassMatterJS, "IlluminanceMeasurement.LightSensorTypeEnum.Ms", "field", "absent", "present", enumRange, elements + "illuminance-measurement.element.ts", ""},

	// --- (ii) the snapshot differs from CHIP's data model -------------------
	{
		ClassCHIP, "GroupKeyManagement.GroupKeySetStruct.GroupKeyMulticastPolicy", "conformance", "d", "o",
		"matter.js's 1.6.1 scrape and CHIP's data model state D; a matter.js override, by its own comment written when " +
			"the specification said \"P, M\", forces O for every revision",
		localOverride + "GroupKeyManagementOverrides.ts; support/models/src/v1.6.1/spec.ts GroupKeySetStruct",
		"No certification case names the field (grep). go-fabric's KeySetReadResponse reports field 8 as matter.js's " +
			"GroupKeyManagementServer does while its model defines the field, which a D field still is, so the behaviour " +
			"stays; CHIP's group-key-mgmt-server does not name the field (grep). Finding recorded; upstream candidate " +
			"(gate the override until 1.6.1).",
	},
	{
		ClassCHIP, "semtag.Label", "conformance", "mfgcode!=null,o", "o",
		"A tag of a manufacturer has to have a Label in CHIP's data model; in matter.js it may, by a TODO " +
			"in its source",
		localOverride + "semtag.ts",
		"Behaviour depends on it where a host enables the Descriptor TagList (cluster/core/descriptor.go " +
			"EnableTagList, AddTags; off by default): both refuse a tag with a manufacturer code and no label, as " +
			"CHIP's data model and TC-DESC-2.1 ask (notes/parity/by_design.md, BD-Spec-Descriptor-ManufacturerTagLabel); " +
			"the snapshot keeps matter.js's value. Known upstream TODO.",
	},

	// --- (iv) the harness excuses it -----------------------------------------
	{
		ClassHarness, "Thermostat.AtomicRequest", "command", "absent", "present",
		"CHIP defines AtomicRequest globally (globals/Commands.xml); the harness adds it to Thermostat from revision 8 " +
			"with conformance Presets | Schedules and Operate privilege, as matter.js models it there (PRES | MSCH, " +
			"the features those attributes require)",
		specParsing + " (\"Need automated parsing for atomic attributes\"); " + localOverride + "ThermostatOverrides.ts", "",
	},
	{
		ClassHarness, "Thermostat.AtomicResponse", "command", "absent", "present",
		"CHIP defines AtomicResponse globally (globals/Commands.xml); the harness adds it to Thermostat from revision 8 " +
			"with conformance Presets | Schedules and Operate privilege, as matter.js models it there (PRES | MSCH, " +
			"the features those attributes require)",
		specParsing + " (\"Need automated parsing for atomic attributes\"); " + localOverride + "ThermostatOverrides.ts", "",
	},
}

// matches is by-design.ts matches, with a "*" segment matching any one
// segment.
func (a *Acknowledgement) matches(d Difference) bool {
	if a.Property != d.Property || a.Chip != d.Chip || a.Ours != d.Ours {
		return false
	}
	pattern := a.Path
	wildcard := strings.HasPrefix(pattern, "*.")
	if wildcard {
		pattern = pattern[2:]
	}
	want := strings.Split(pattern, ".")
	got := strings.Split(d.Path, ".")
	if wildcard {
		// One element at least has to come before it.
		if len(want) >= len(got) {
			return false
		}
		got = got[len(got)-len(want):]
	} else if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] != "*" && canonicalName(want[i]) != canonicalName(got[i]) {
			return false
		}
	}
	return true
}

// Reconciliation is a comparison held against the acknowledged table.
type Reconciliation struct {
	// Explained maps each acknowledgement to the differences it explains.
	Explained map[int][]Difference

	// Unexplained are differences no acknowledgement matches.
	Unexplained []Difference

	// Stale are acknowledgements that match no difference.
	Stale []Acknowledgement
}

// Reconcile holds differences against acknowledgements. Every difference
// must be explained and every acknowledgement must still explain one.
func Reconcile(diffs []Difference, acks []Acknowledgement) Reconciliation {
	r := Reconciliation{Explained: map[int][]Difference{}}
	for _, d := range diffs {
		found := false
		for i := range acks {
			if acks[i].matches(d) {
				r.Explained[i] = append(r.Explained[i], d)
				found = true
				break
			}
		}
		if !found {
			r.Unexplained = append(r.Unexplained, d)
		}
	}
	for i := range acks {
		if len(r.Explained[i]) == 0 {
			r.Stale = append(r.Stale, acks[i])
		}
	}
	return r
}

// CountByClass counts the explained differences per class.
func (r Reconciliation) CountByClass(acks []Acknowledgement) map[Class]int {
	out := map[Class]int{}
	keys := make([]int, 0, len(r.Explained))
	for i := range r.Explained {
		keys = append(keys, i)
	}
	slices.Sort(keys)
	for _, i := range keys {
		out[acks[i].Class] += len(r.Explained[i])
	}
	return out
}
