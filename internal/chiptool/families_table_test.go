// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package chiptool

import (
	"regexp"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// This file carries no build tag on purpose: the family table is the
// source of docs/certifiability.md, and TestCertifiabilityDocument (which
// needs no harness) holds that document to it in every `go test ./...`.

// gapClass is the class of a certification case this module does not pass,
// exactly as docs/adr/0011-certifiability-is-a-goal.md names them.
type gapClass string

const (
	// classDefect: go-fabric misbehaves or lacks mandatory behaviour. The
	// reason names the open finding (notes/parity/matter_behaviour_findings.md,
	// "Certification harness" section, keyed by TC id).
	classDefect gapClass = "(a) defect"
	// classNotSupported: optional per spec for the device types exposed and
	// declared so in PICS; the reason names the PICS line.
	classNotSupported gapClass = "(b) not supported"
	// classHarness: the test case or the environment is at fault; the
	// reason cites the evidence.
	classHarness gapClass = "(c) harness"
	// classOutOfScope: Thread on the device side (no Thread radio); the
	// reason names the scope decision. Bluetooth and Wi-Fi commissioning
	// of the node left it with ADR 0031 (milestone 7).
	classOutOfScope gapClass = "(d) out of scope"
	// classNotPortedYet is no gap class but the page's fifth status beside
	// passed and the four classes (owner decision 82): a case the module is
	// unmeasured against that a port or a run can measure now. Either a
	// matter.js certification case at the snapshot's pin that no registered
	// Go-TH port runs (matterJSCasesNotRun), or a family case whose fix is
	// in the tree and whose certification run is pending (an exclude row
	// with runPendingEvidence). checkNotPortedYet holds both.
	classNotPortedYet gapClass = "not ported yet"
)

// controllerRoleCases are matter.js's certification cases with its
// controller as the DUT (support/chip-testing/test/cert at the snapshot's
// pin, checkMatterJSCertCases; the lines below were read at 862ad75f and
// hold at db91886c) that the
// Go controller does not run as the DUT, each with its class and reason;
// the DD onboarding-payload cases, TC-ICDM-6.1, TC-ICDB-1.3 run since phase
// 29b-1 (gocert_dddut_test.go, gocert_icd_test.go), TC-BR-4 since 29b-2
// (gocert_br_test.go). A case the harness
// image lists in a family gets the reason on its row — a manual one
// through manualReason, a not-applicable one beside its PICS —; one no
// family lists is a row of the status page's "Controller role" section.
var controllerRoleCases = map[string]gap{
	// TC-TBRM-3.1.test.ts:133-140: chip's network-manager app as the TH.
	"TBRM/3.1":    {class: classNotSupported, reason: "controller role: the TH is a Thread border router (`--otbr` needs a live OTBR REST API; matter.js runs it against chip's network-manager app only, TC-TBRM-3.1.test.ts:133-140)"},
	"DA/1.9":      pythonDriven("TC-DA-1.9.test.ts:32 TC_DA_1_9.py"),
	"SC/3.5":      pythonDriven("TC-SC-3.5.test.ts:43 TC_SC_3_5.py"),
	"WEBRTCR/2.1": requestorServed("TC-WEBRTCR-2.1.test.ts:18 TC_WEBRTCR_2_1.py"),
	"WEBRTCR/2.2": requestorServed("TC-WEBRTCR-2.2.test.ts:18 TC_WEBRTCR_2_2.py"),
	"WEBRTCR/2.3": requestorServed("TC-WEBRTCR-2.3.test.ts:11 TC_WEBRTCR_2_3.py"),
	"WEBRTCR/2.4": requestorServed("TC-WEBRTCR-2.4.test.ts:11 TC_WEBRTCR_2_4.py"),
	"WEBRTCR/2.5": requestorServed("TC-WEBRTCR-2.5.test.ts:30 TC_WEBRTCR_2_5.py"),
	"WEBRTCR/2.6": requestorServed("TC-WEBRTCR-2.6.test.ts:19 TC_WEBRTCR_2_6.py"),
	"WEBRTCR/2.7": requestorServed("TC-WEBRTCR-2.7.test.ts:18 TC_WEBRTCR_2_7.py"),
}

// pythonDriven is the row of a case matter.js runs as chip's own Python
// script, its controller answering the script's prompts
// (packages/testing/src/chip/cert/prompt-driven-python-test.ts:47,
// PromptDrivenPythonTest); script names the TS line and the script.
func pythonDriven(script string) gap {
	return gap{class: classNotSupported, reason: "controller role: matter.js drives chip's python script (prompt-driven-python-test.ts:47), the DUT answering its prompts — not ported (" + script + ")"}
}

// requestorServed is the row of a WEBRTCR case now that the controller
// serves the WebRtcTransportRequestor (phase 37, controller.Config.Camera):
// matter.js runs these with chip's camera-app as TH_SERVER and the DUT as
// the requestor (support/chip-testing/test/cert/tc-webrtcr-support.ts:139-145
// at db91886c) through the prompt-driven Python runner; that runner is the
// harness's follow-up, so the gap is the harness's (class (c)).
func requestorServed(script string) gap {
	return gap{class: classHarness, reason: "controller role, served since phase 37 (controller.Config.Camera): matter.js drives chip's python script with chip-camera-app as TH_SERVER and the DUT as requestor (tc-webrtcr-support.ts:139-145, prompt-driven-python-test.ts:47) — the prompt-driven runner is a follow-up (" + script + ")"}
}

// gap is one case of a family that is not run, with its class and reason.
type gap struct {
	class  gapClass
	reason string
	// selfSkip marks a case that still runs and must skip itself: its
	// PICS gate is off because the honest PICS says the element is not
	// there (class (b)). The run fails if the case executes anything —
	// the PICS and the case disagree — or does not skip.
	selfSkip bool
}

// edit patches a borrowed case file in the harness container before it runs,
// the way matter.js's chip.testFor(...).edit(...) does
// (support/chip-testing/test/core/*.test.ts). old must occur in the file.
// An edit is only for a case defect (class (c)) and its reason cites the
// matter.js edit or the upstream issue.
type edit struct {
	old, new string
	reason   string
}

// droppedArg is one descriptor argument a case runs without
// (family.dropArgs).
type droppedArg struct {
	flag, value string
	reason      string
}

// family is one matter.js-style family declaration.
type family struct {
	name string
	// deviceType selects the endpoint the family's cluster lives on: the
	// first endpoint advertising it. Zero targets the node as a whole (the
	// core families), runs with the endpoint-0 PICS slice and passes no
	// --endpoint.
	deviceType datatype.DeviceTypeID
	// endpoints overrides deviceType for single cases (case → device type
	// or pseudo key, see pseudoEndpoints): such a case takes its endpoint
	// and that endpoint's PICS slice from the key (familyrun_test.go
	// deviceTypeOf). A case that needs elements the family's endpoint does
	// not serve is pointed at one that does: TC-S-2.2 at a light with
	// LevelControl and ColorControl, TC-DEM-2.6 at the ESA with SFR.
	endpoints map[string]uint32
	// ownEndpoints cases name every endpoint they touch through PIXIT
	// arguments and keep their own default endpoint (0) for the rest; they
	// run with the PICS slice of deviceType's endpoint but get no
	// --endpoint, which would retarget their root-node steps.
	ownEndpoints map[string]bool
	// exclude maps a case ("2.9", "10.*") to the gap it is.
	exclude map[string]gap
	// absent maps a Python case of the family at the harness commit that
	// the family run never reaches — the image's descriptor does not file
	// it, or the loader drops it — to the gap it is, with the measured
	// cause (TestChipPythonCasesCovered, chipcoverage_test.go).
	absent map[string]gap
	// args are extra script arguments per case ("*" for every case).
	args map[string][]string
	// edits patch a case file before it runs.
	edits map[string][]edit
	// dropArgs are descriptor script arguments a case does not get: each
	// a flag and its value as the descriptor gives them, which must occur
	// in the case's arguments, or the run fails (as an edit's old must).
	// For an argument that points the TH at a resource of chip's CI app
	// the daemon does not share; the reason says which.
	dropArgs map[string][]droppedArg //nolint:unused // read by the chiptool-tagged runner (familyrun_test.go)
	// picsEdits patch a case's descriptor PICS expression, the one the
	// runner decides applicability with (skipNotApplicable), for a case
	// whose own gate names a code no PICS defines; the matching file edit
	// goes in edits. Same rules as edits: a case defect, cited.
	picsEdits map[string]edit //nolint:unused // read by the chiptool-tagged runner (familyrun_test.go)
	// uncommissioned cases get a factory-fresh daemon and commission it
	// themselves, with the daemon's discriminator and passcode.
	uncommissioned map[string]bool
	// multicast cases send group (IPv6 multicast) messages to the DUT; they
	// run only on a host where an up, multicast-capable interface has IPv6,
	// and otherwise skip naming the exact command that enables it.
	multicast map[string]bool
	// labPath cases run their non-CI path, the one a test lab runs
	// against a DUT the case did not start: the endpoint's PICS slice with
	// PICS_SDK_CI_ONLY=0 instead of the CI values, and, uncommissioned,
	// the runner leaves the commissioning to the case's own steps (the
	// daemon's --passcode and --discriminator go in args). For a case whose
	// CI path starts a CHIP app as the DUT and never reaches the daemon.
	labPath map[string]bool //nolint:unused // read by the chiptool-tagged runner (familyrun_test.go)
	// perEndpoint cases run once per endpoint of the daemon, each against
	// that endpoint's PICS slice (TC-IDM-10.4, the PICS checker).
	perEndpoint map[string]bool
	// knownProblems lets a case whose CHIP checker reports only recorded
	// problems pass, and only then (see knownProblems).
	knownProblems map[string]knownProblems
	// failsAs lets an excluded case run and requires it to fail exactly as
	// recorded (see recordedFailure); its exclude row carries the class
	// and the reason.
	failsAs map[string]recordedFailure
	// timeout raises the per-case budget (defaultCaseTimeout) for a case
	// that waits longer by design.
	timeout map[string]time.Duration
	// cases names the descriptor family whose cases this row runs, when
	// the row is a second run of that family (CNETWIFI runs CNET's); empty
	// is the row's own name. The run's case ids carry the row's name.
	cases string //nolint:unused // read by the chiptool-tagged runner (familyrun_test.go)
	// variant runs every case against the daemon with that composition
	// (daemonVariants: the flags it adds), with PICS generated from that
	// daemon and a commissioned snapshot of its own. Empty is the
	// certified default composition.
	variant string
}

// The Wi-Fi network of the CNETWIFI run: the defaults of the CNET cases'
// PIXIT.CNET.WIFI_1ST_ACCESSPOINT_SSID and _CREDENTIALS (chip 6170af84
// src/app/tests/suites/certification/Test_TC_CNET_4_5.yaml config,
// hex:7A6967626565686F6D65 and hex:70617373776f7264313233).
const (
	wifiSimSSID       = "zigbeehome"
	wifiSimPassphrase = "password123"
	// variantWiFiSim is the daemon with --wifi-sim (daemonVariants).
	variantWiFiSim = "wifi-sim"
)

// The second compositions of the reference daemon (phase 34), one variant
// each (daemonVariants): the families of the clusters only they serve run
// against them, with PICS generated from them (testdata/pics-<variant>/).
const (
	// variantTLS is the daemon with --tls-sim: TlsCertificateManagement
	// and TlsClientManagement on the root (examples/reference-bridge/tls.go).
	variantTLS = "tls-sim"
	// variantCamera is the daemon with --camera-sim and --tls-sim: a
	// Camera and a Chime after chip's camera-app
	// (examples/reference-bridge/camera.go).
	variantCamera = "camera-sim"
	// variantTimeSyncFull is the daemon with --timesync-full: the root's
	// TimeSynchronization with TimeZone, NTPClient and TimeSyncClient
	// (FeatureMap 0x0B, examples/reference-bridge/timesync.go), for the
	// TIMESYNC cases the default composition (UTCTime and Granularity
	// alone) leaves not applicable. A node-wide feature set, so a variant
	// and not a second device (plan decision D3).
	variantTimeSyncFull = "timesync-full"
	// variantICD is the daemon with --icd-lit at the cadence the ICDB
	// cases start chip's lit-icd app with (--icdIdleModeDuration 10
	// --icdActiveModeDurationMs 10000, e.g. TC_ICDB_1_1.py:21-44 at
	// 043d5633; notes/reads/2026-12-21-cert-wave-fact.md §b): ICD
	// Management with CIP, UAT, LIT and DSLS on the root
	// (examples/reference-bridge/icd.go). ICD is node-wide (D3).
	variantICD = "icd"
	// variantThermostatSchedules is the daemon with
	// --thermostat-schedules: MatterScheduleConfiguration (TSTAT.S.F07) on
	// the demo thermostat, which TC-TSTAT-4.5 needs; the default
	// thermostat declares no MSCH (issue #273).
	variantThermostatSchedules = "thermostat-schedules"
	// variantJointFabric is the daemon with --jointfabric-sim: a
	// JointFabricAdministrator endpoint
	// (examples/reference-bridge/jointfabric.go).
	variantJointFabric = "jointfabric-sim"
	// variantThread is the daemon with --otbr against the virtual OTBR
	// agent (script/otbr-virtual-test.sh): the ThreadBorderRouter endpoint
	// with ThreadNetworkDirectory and the root's ThreadNetworkDiagnostics
	// (examples/reference-bridge/otbr.go).
	variantThread = "thread"
	// variantTC is the daemon with --tc-required: GeneralCommissioning's
	// TermsAndConditions feature, version 1 with acknowledgement bit 1
	// required (examples/reference-bridge/surface.go termsAndConditions).
	variantTC = "tc"
)

// Device types only a variant's daemon has (variantDeviceTypes).
const (
	// dtCamera is the --camera-sim Camera: CameraAvStreamManagement,
	// WebRtcTransportProvider and Requestor, PushAvStreamTransport,
	// CameraAvSettingsUserLevelManagement and ZoneManagement.
	dtCamera = 0x0142
	// dtChime is the --camera-sim Chime.
	dtChime = 0x0146
	// dtJointFabricAdministrator is the --jointfabric-sim administrator:
	// JointFabricAdministrator and JointFabricDatastore.
	dtJointFabricAdministrator = 0x0130
	// dtThreadBorderRouter is the --otbr border router:
	// ThreadBorderRouterManagement, ThreadNetworkDiagnostics and
	// ThreadNetworkDirectory.
	dtThreadBorderRouter = 0x0091
)

// variantDeviceTypes are the device types the harness resolves to an
// endpoint of a variant's daemon besides endpointDeviceTypes; a family row
// of that variant may name them (TestFamilyDeviceTypesResolve).
var variantDeviceTypes = map[string][]uint32{
	variantCamera:      {dtCamera, dtChime},
	variantJointFabric: {dtJointFabricAdministrator},
	variantThread:      {dtThreadBorderRouter},
}

// wifiCaseArgs are a Python CNET case's network and endpoint: the network
// the TH commissioned the DUT onto (TC_CNET_4_1.py:37-40 usage), and the
// root's NetworkCommissioning for the cases' endpoint matchers. chip's
// runner keeps --wifi-ssid / --wifi-passphrase only with a ble-wifi or
// nfc-wifi commissioning method (matter/testing/runner.py
// populate_commissioning_args in the harness image), so the commissioned
// DUT is named as one an in-test ble-wifi commissioning would reach, with
// the onboarding values that method requires; nothing commissions before
// the case.
var wifiCaseArgs = []string{
	"--in-test-commissioning-method", "ble-wifi", "--discriminator", "{discriminator}", "--passcode", "{passcode}",
	"--wifi-ssid", wifiSimSSID, "--wifi-passphrase", wifiSimPassphrase, "--endpoint", "0",
}

// knownProblems is a case that fails only on recorded gaps (by_design.md
// or an open finding). The CHIP spec checkers report every problem they
// find, one "problem:" line each; such a case passes only when every
// problem matches a recorded one and every recorded one still occurs — so
// the rest of what the checker verifies keeps failing the case, and a
// fixed gap cannot linger in the table.
type knownProblems struct {
	class    gapClass
	reason   string
	patterns []*regexp.Regexp //nolint:unused // read by the chiptool-tagged runner (familyrun_test.go)
}

// recordedFailure is how an excluded Python case that still runs must
// fail: the case's own expectation departs from behaviour the module keeps
// on purpose (a by_design.md entry, named by the exclude row's reason).
// The case runs instead of being skipped, so its steps before the failure
// stay measured; it counts as the gap its exclude row names, never as
// passed. The run fails when the case passes — the gap is gone: remove
// both rows — or fails otherwise: output does not match, or it reached a
// different number of steps, so it no longer stops where it is recorded
// to.
type recordedFailure struct {
	// output matches the failure in the case's output: the error the
	// failing step raises, as the run that recorded it printed it.
	output *regexp.Regexp
	// steps is the number of "***** Test Step" lines the case printed up
	// to that failure (caseCounts.Steps), with no step skipped.
	steps int
}

// startUpOnBridged classifies the cases that power-cycle the bridge and
// expect a bridged light's start-up attribute applied.
const startUpOnBridged = "the case reboots the DUT and expects the light's StartUpOnOff / StartUpColorTemperatureMireds applied; matter.js applies the start-up attributes only on an endpoint no Aggregator owns (OnOffServer.ts and ColorControlServer.ts initialize: !endpoint.ownerOfType(AggregatorEndpoint)) — a bridge restart is not the bridged device's power cycle — and every light here is bridged"

// The causes of the absent entries (family.absent), measured in the
// harness image of chip 6170af84 (/etc/chip-version 6170af84) on
// 2026-11-24: that image's /bin/generate-test-descriptor, byte-identical to
// matter.js 862ad75f's support/chip/support/generate-test-descriptor,
// imports every src/python_testing/*.py and skips a file whose import
// raises (:290-296 at 862ad75f; :282-285 at effbe2151, the matter.js commit
// of the 043d5633 base image); re-run in the image it writes the shipped
// /lib/test-descriptor.json and names each skipped file with its error on
// stderr. In the 043d5633 image the cause is not re-measured, nor is it
// measured that the image's generator is effbe2151's (the image lift's
// plan, risk 6): an entry whose case the image's descriptor files after
// all fails TestChipPythonCasesCovered once the family run's golden file
// lists it, and the case is then classified from its run.
const (
	// absentNoNDEF: the case file imports matter.testing.nfc, which imports ndef (NFC).
	absentNoNDEF = "not in the harness image's test descriptor, so the family run never reaches it: the case file imports matter.testing.nfc, which imports ndef, and generate-test-descriptor skips a file whose import raises (:290-296 at matter.js 862ad75f). Measured in the chip 6170af84 image (generate-test-descriptor re-run there: No module named 'ndef'); in the 043d5633 image not re-measured — TestChipPythonCasesCovered fails on this row once a family run's golden file lists the case"
)

// Device types of the reference daemon's bridged endpoints
// (examples/reference-bridge/fleet*.go), named for the family table.
const (
	dtOnOffLight      = 0x0100
	dtColorTempLight  = 0x010C
	dtExtColorLight   = 0x010D
	dtSpeaker         = 0x0022
	dtTempSensor      = 0x0302
	dtWaterValve      = 0x0042
	dtModeSelect      = 0x0027
	dtFan             = 0x002B
	dtSmokeCOAlarm    = 0x0076
	dtPump            = 0x0303
	dtFlowSensor      = 0x0306
	dtLaundryWasher   = 0x0073
	dtRVC             = 0x0074
	dtThermostat      = 0x0301
	dtWindowCovering  = 0x0202
	dtDoorLock        = 0x000A
	dtHumiditySensor  = 0x0307
	dtOccupancySensor = 0x0107
	dtContactSensor   = 0x0015
	dtGenericSwitch   = 0x000F
	dtAirPurifier     = 0x002D
	dtClosure         = 0x0230
	// dtAirQualitySensor carries AirQuality and the ten concentration
	// clusters (examples/reference-bridge/fleet_sensors.go).
	dtAirQualitySensor = 0x002C
	// dtElectricalUtilityMeter is the reference daemon's electricity meter
	// (MeterIdentification, brief F).
	dtElectricalUtilityMeter = 0x0511
	// dtTempControlledCabinet is the reference fridge's cabinet part
	// (examples/reference-bridge/fleet_appliances.go): TemperatureControl
	// and RefrigeratorAndTemperatureControlledCabinetMode. The oven's
	// cavity advertises the same device type; the fridge's is the first
	// endpoint that does (see dtOvenCavity).
	dtTempControlledCabinet = 0x0071
	// dtWaterHeater is the reference water heater
	// (examples/reference-bridge/fleet_energy.go): WaterHeaterManagement
	// (EM, TP), WaterHeaterMode and a HEAT Thermostat.
	dtWaterHeater   = 0x050F
	dtRefrigerator  = 0x0070
	dtDishwasher    = 0x0075
	dtMicrowaveOven = 0x0079
	dtOven          = 0x007B
	// dtOvenCavity is no device type: it names the reference oven's
	// cavity part (examples/reference-bridge/fleet_kitchen.go), the
	// TemperatureControlledCabinet with OvenMode, OvenCavityOperationalState
	// and TemperatureControl. A real device type is 16 bits; the key is the
	// Oven's in the high half and the cabinet's in the low, so it collides
	// with none. It resolves to the first 0x0071 endpoint numbered above
	// the Oven's (bridgeProcess.endpointAfter).
	dtOvenCavity = dtOven<<16 | dtTempControlledCabinet
	// dtEnergyEvse is the reference EV charger
	// (examples/reference-bridge/fleet_evse.go): EnergyEvse and
	// EnergyEvseMode; dtDeviceEnergyManagement is its
	// DeviceEnergyManagement part (DeviceEnergyManagement with
	// PA|PFR|STA|PAU|FA|CON and DeviceEnergyManagementMode).
	dtEnergyEvse             = 0x050C
	dtDeviceEnergyManagement = 0x050D
	// dtStateForecastEsa is no device type: it names the reference
	// daemon's standalone DeviceEnergyManagement endpoint
	// (examples/reference-bridge/fleet_esa.go, FeatureMap 0x7C: SFR, STA,
	// PAU, FA, CON), which TC-DEM-2.6 and 2.8 need (TC_DEM_2_6.py:30,
	// TC_DEM_2_8.py:30 at 6170af84 run chip's app with
	// --featureSet 0x7c). The charger's part is the first 0x050D endpoint;
	// the ESA is the first one numbered above the grid meter's
	// (bridgeProcess.endpointAfter), so the key is the meter's in the high
	// half and DeviceEnergyManagement's in the low, as dtOvenCavity is.
	dtStateForecastEsa = dtElectricalMeter<<16 | dtDeviceEnergyManagement
	// dtElectricalEnergyTariff is the reference daemon's energy tariff
	// (examples/reference-bridge/fleet_energy_market.go): CommodityPrice,
	// ElectricalGridConditions and CommodityTariff; dtElectricalMeter its
	// grid meter: ElectricalPowerMeasurement, ElectricalEnergyMeasurement
	// and CommodityMetering.
	dtElectricalEnergyTariff = 0x0513
	dtElectricalMeter        = 0x0514
	// dtElectricalSensor is the ElectricalSensor part of the reference
	// EV charger (examples/reference-bridge/fleet_evse.go) and of the grid
	// meter (fleet_energy_market.go): ElectricalPowerMeasurement,
	// ElectricalEnergyMeasurement and PowerTopology. The charger's is the
	// first endpoint advertising it.
	dtElectricalSensor = 0x0510
	// dtLaundryDryer is the reference dryer
	// (examples/reference-bridge/fleet_kitchen.go): LaundryDryerControls.
	dtLaundryDryer = 0x007C
	// dtClosurePanel is the reference daemon's closure panel
	// (examples/reference-bridge/fleet_closure.go): ClosureDimension.
	dtClosurePanel = 0x0231
	// dtSoilSensor is the reference daemon's soil moisture sensor
	// (examples/reference-bridge/fleet_sensors.go): SoilMeasurement.
	dtSoilSensor = 0x0045
	// dtCastingVideoPlayer and dtContentApp are the media pair the daemon
	// serves with --media (examples/reference-bridge/media.go, ADR 0022):
	// chip's tv-app endpoints 1 and 3, which the media YAML cases target
	// (config endpoint: 1, and 3 for ALOGIN-12.1 and APBSC-9.1).
	dtCastingVideoPlayer = 0x0023
	dtContentApp         = 0x0024
	// dtPowerSource is the smoke alarm's PowerSource part (the device
	// type's PowerSource component, examples/reference-bridge): the first
	// endpoint that serves the PowerSource cluster, which the alarm's own
	// endpoint does not.
	dtPowerSource = 0x0011
	// dtLightSensor and dtPressureSensor are the reference daemon's
	// illuminance and pressure sensors (examples/reference-bridge/
	// fleet_cert.go): IlluminanceMeasurement and PressureMeasurement.
	dtLightSensor    = 0x0106
	dtPressureSensor = 0x0305
	// dtCooktop is the reference daemon's cooktop, whose OnOff is
	// OffOnly (OO.S.F02, the device type mandates it), and dtCookSurface
	// its cooking zone with TemperatureControl TemperatureLevel
	// (TCTL.S.F01) (examples/reference-bridge/fleet_kitchen.go): the
	// features the default light and cabinet exclude, on a device of their
	// own (plan decision D3).
	dtCooktop     = 0x0078
	dtCookSurface = 0x0077
	// dtNetworkInfrastructureManager is the reference daemon's network
	// manager (examples/reference-bridge/fleet_nim.go):
	// WiFiNetworkManagement, and ThreadBorderRouterManagement,
	// ThreadNetworkDiagnostics and ThreadNetworkDirectory on a SIMULATED
	// border router without radio; the Thread families run against
	// --otbr (variantThread), never against this one.
	dtNetworkInfrastructureManager = 0x0090
)

// endpointDeviceTypes are the device types the harness resolves to an
// endpoint of the reference daemon (familyrun_test.go devicePICS, the first
// endpoint advertising each). A family row or an endpoints entry naming a
// device type outside this list and pseudoEndpoints fails every case of the
// family with "no endpoint advertises device type" (briefs README, first
// wave); TestFamilyDeviceTypesResolve holds the table to it.
var endpointDeviceTypes = []uint32{
	dtOnOffLight, dtColorTempLight, dtExtColorLight, dtSpeaker, dtTempSensor, dtWaterValve, dtModeSelect, dtFan,
	dtSmokeCOAlarm, dtPump, dtFlowSensor, dtLaundryWasher, dtRVC, dtThermostat, dtWindowCovering,
	dtDoorLock, dtHumiditySensor, dtOccupancySensor, dtContactSensor, dtGenericSwitch, dtAirPurifier, dtClosure,
	dtTempControlledCabinet, dtAirQualitySensor, dtWaterHeater, dtElectricalUtilityMeter, dtRefrigerator, dtDishwasher, dtMicrowaveOven, dtOven, dtEnergyEvse, dtDeviceEnergyManagement, dtClosurePanel, dtSoilSensor, dtElectricalEnergyTariff, dtElectricalMeter,
	dtCastingVideoPlayer, dtContentApp, dtElectricalSensor, dtLaundryDryer, dtPowerSource,
	dtLightSensor, dtPressureSensor, dtCooktop, dtCookSurface, dtNetworkInfrastructureManager,
}

// pseudoEndpoints are the keys that name an endpoint by its position: the
// first endpoint advertising the second device type that is numbered above
// the first endpoint advertising the first (bridgeProcess.endpointAfter).
var pseudoEndpoints = map[uint32][2]uint32{
	dtOvenCavity:       {dtOven, dtTempControlledCabinet},
	dtStateForecastEsa: {dtElectricalMeter, dtDeviceEnergyManagement},
}

// chipFamilies is this module's selection of CSA certification families,
// declared the way matter.js declares its own (support/chip-testing/test/
// core/*.test.ts, app-fast/, app-slow/, app-cc/): the whole family runs,
// and every case left out is a gap with its class and reason (ADR 0011).
// The reference set is matter.js's, extended by the family of every cluster
// server the reference daemon exposes; docs/certifiability.md lists the
// families neither runs and why.
var chipFamilies = []family{
	// --- core ---------------------------------------------------------------
	{name: "ACE", multicast: map[string]bool{"1.6": true}},
	{
		name: "ACL",
		// TC-ACL-2.6 reads the AccessControlEntryChanged event the
		// commissioning emitted. Events live in the DUT's memory, as in
		// chip; the harness's commissioned snapshot restarts the daemon,
		// so the case commissions the factory-fresh daemon itself, as the
		// CHIP CI runs it.
		uncommissioned: map[string]bool{"2.6": true},
	},
	{name: "BINFO"},
	{
		name: "BRBINFO", deviceType: dtOnOffLight,
		exclude: map[string]gap{
			"4.1": {classNotSupported, "TC-BRBINFO-4.1 exercises KeepActive of a bridged ICD (BridgedICDSupport, PICS BRBINFO.S.F00=0) against a LIT ICD test app the case starts itself (${LIT_ICD_APP}); the case carries no PICS gate, so it runs regardless (matter.js test/core/BRBINFO.test.ts excludes it for the same reason)", false},
		},
	},
	{
		name: "CADMIN",
		// TC-CADMIN-1.4 opens a Basic window and commissions over it with
		// the setup payload it was given (TC_CADMIN_1_3_4.py:84-88, :126,
		// :155-157); CHIP's CI passes --passcode and --discriminator in the
		// script-args (:39-40), which the image's descriptor drops for a
		// commissioned case. The daemon's are passed, as for TC-JFADMIN-1.2.
		//
		// TC-CADMIN-1.6 and 1.16 open Basic windows of
		// PIXIT.CADMIN.CwDuration seconds. The runner passes 3, as matter.js's
		// YAML runner does (packages/testing/src/chip/config.ts:102, :130 at
		// db91886c) for a test node whose minimum window timeout it lowers to
		// one second (support/chip-testing/src/NodeTestInstance.ts:106); the
		// daemon keeps the specification's 180 s minimum
		// (bridge/commissioning_window.go), so these two run with the cases'
		// own default, 180 (Test_TC_CADMIN_1_6.yaml, Test_TC_CADMIN_1_16.yaml
		// config PIXIT.CADMIN.CwDuration). The later flag wins.
		args: map[string][]string{
			"1.4":  {"--passcode", "{passcode}", "--discriminator", "{discriminator}"},
			"1.6":  {"--PIXIT.CADMIN.CwDuration", "180"},
			"1.16": {"--PIXIT.CADMIN.CwDuration", "180"},
		},
	},
	{name: "CGEN"},
	{
		// CGEN a second time, against the daemon with --tc-required
		// (GeneralCommissioning's TermsAndConditions feature, CGEN.S.F00=1,
		// register row BD-chip-GeneralCommissioning-TermsAndConditions):
		// phase 38. The default run above keeps the certified composition
		// (no TC). The commissioned snapshots acknowledge the terms as a
		// TC-aware commissioner does (tcCommissioningArgs), so 2.1, 2.2 and
		// 2.4 run on them. TC-CGEN-2.5 to 2.11 commission the factory-fresh
		// daemon themselves, as connectedhomeip's CI runs them against its
		// terms-and-conditions app (factory-reset: true,
		// --in-test-commissioning-method on-network): their PIXITs
		// (FailsafeExpiryLengthSeconds 900, TCRevision 1,
		// RequiredTCAcknowledgements 1) and 2.10's --tc-version-to-simulate
		// come from the descriptor's script-args, which the runner passes
		// on (scriptArgs). 2.8 and 2.9 stop at their factory-reset prompt
		// under PICS_USER_PROMPT=0, as in CHIP's CI.
		name: "CGENTC", cases: "CGEN", variant: variantTC,
		uncommissioned: map[string]bool{
			"2.5": true, "2.6": true, "2.7": true, "2.8": true, "2.9": true, "2.10": true, "2.11": true,
		},
	},
	{
		name: "CNET",
		// The Wi-Fi cases the descriptor gates on CNET.S.F00 are not
		// applicable through the PICS; these carry no gate at all. matter.js
		// cuts the set differently (test/core/CNET.test.ts:8-31): it leaves
		// out only 4.23 and 4.11.provisional, and runs 4.1, 4.9, 4.15, 4.16,
		// 4.25, 4.26, 4.27 and 4.29 with --endpoint 0, where they skip
		// themselves. At chip 043d5633 the Python TC-CNET-4.11 and 4.12 are
		// 4.11.provisional and 4.12.provisional (TC_CNET_4_11_provisional.py,
		// renamed from TC_CNET_4_11.py; gated on CNET.S.F00 and CNET.S.F01),
		// and 4.11 and 4.12 are YAML cases again (Test_TC_CNET_4_11.yaml,
		// PICS CNET.S.F00; Test_TC_CNET_4_12.yaml, every step disabled):
		// all four are not applicable through the PICS here, or manual, and
		// so are the new 4.28 (CNET.S.F03, per-device credentials) and 4.30
		// (CNET.C.F00, the DUT as a commissioner). This run is the Ethernet
		// composition, which declares no Wi-Fi feature; the Wi-Fi
		// composition runs them as CNETWIFI below.
		exclude: map[string]gap{
			// 4.11 has a gate since chip 043d5633 and would be not
			// applicable through it. The row stays, with the class the PICS
			// would give, so the case is classified the same across the
			// lift: the golden file of the 6170af84 run holds the ungated
			// Python case, and the runner skips an excluded case before it
			// records a PICS verdict.
			"4.11": {classNotSupported, "TC-CNET-4.11 verifies Wi-Fi ConnectNetwork; the Ethernet composition has no Wi-Fi feature (CNET.S.F00=0). At chip 6170af84 the case was Python without a PICS gate; at 043d5633 it is Test_TC_CNET_4_11.yaml with the PICS CNET.S.F00, and the Python case is 4.11.provisional", false},
			"4.25": {classNotSupported, "TC-CNET-4.25 verifies Wi-Fi per-device credentials; the Ethernet composition has no Wi-Fi feature (CNET.S.F00=0) and the case skips itself; the Wi-Fi composition runs it as CNETWIFI/4.25, where it skips itself (no per-device credentials)", true},
			"4.26": {classNotSupported, "TC-CNET-4.26 verifies Wi-Fi QueryIdentity (per-device credentials); the Ethernet composition has no Wi-Fi feature (CNET.S.F00=0) and the case skips itself; the Wi-Fi composition runs it as CNETWIFI/4.26, where it skips itself (no per-device credentials)", true},
			"4.27": {classNotSupported, "TC-CNET-4.27 verifies Wi-Fi network client identities; the Ethernet composition has no Wi-Fi feature (CNET.S.F00=0) and the case skips itself; the Wi-Fi composition runs it as CNETWIFI/4.27, where it skips itself (no per-device credentials)", true},
			"4.29": {classNotSupported, "TC-CNET-4.29 verifies Wi-Fi ConnectNetwork with per-device credentials; the Ethernet composition has no Wi-Fi feature (CNET.S.F00=0) and the case skips itself once given the endpoint its matcher needs; the Wi-Fi composition runs it as CNETWIFI/4.29, where it skips itself (no per-device credentials)", true},
		},
		args: map[string][]string{
			// These cases' endpoint matchers need --endpoint before they
			// can skip themselves ("The --endpoint flag is required for
			// this test"; matter.js test/core/CNET.test.ts:28-31 passes it
			// to eight cases, these four among them). NetworkCommissioning
			// lives on the root node.
			"4.25": {"--endpoint", "0"},
			"4.26": {"--endpoint", "0"},
			"4.27": {"--endpoint", "0"},
			"4.29": {"--endpoint", "0"},
		},
	},
	{
		// CNET a second time, against the daemon with --wifi-sim
		// (NetworkCommissioning with the Wi-Fi feature, CNET.S.F00=1, over
		// the simulated driver, examples/reference-bridge/wifisim.go):
		// brief BB item 4. The default run above keeps the certified
		// composition (Ethernet). The commissioned snapshots carry the
		// Wi-Fi network a TH commissioning over BLE-Wi-Fi would have
		// configured (provisionWiFiNetwork), and the Python cases get it as
		// --wifi-ssid / --wifi-passphrase.
		name: "CNETWIFI", cases: "CNET", variant: variantWiFiSim,
		exclude: map[string]gap{
			// The harness starts each case's daemon from the commissioned
			// snapshot; the network the snapshot configured survives the
			// restart and is rejoined (WiFiNetworkCommissioning.Start, as
			// chip's Linux driver keeps it: NetworkCommissioningWiFiDriver.cpp
			// :77-128, :135-167 at 6170af84), so 4.1, 4.4 and 4.9 run;
			// the simulated driver knows only --wifi-sim-ssid's network.
			"4.23": {classHarness, "TC-CNET-4.23 steps 0-15 pass on the simulated driver (a wrong SSID is NetworkNotFound, a wrong passphrase AuthFailure, examples/reference-bridge/wifisim.go); step 16 calls the TH's CloseBLEConnection (TC_CNET_4_23.py:498) before its CASE CommissioningComplete, which the harness image's controller, built without BLE, refuses (CHIP_ERROR_UNSUPPORTED_CHIP_FEATURE without CONFIG_NETWORK_LAYER_BLE, src/controller/python/ChipDeviceController-ScriptBinding.cpp:1520-1528): the case assumes a BLE-commissioned DUT. Commissioned over BLE onto Wi-Fi it runs in the BLE cases leg (make chiptool-ble-cases, blecases_test.go), classified there", false},
			"4.25": {classNotSupported, "TC-CNET-4.25 verifies Wi-Fi per-device credentials (NetworkCommissioning PDC); the module serves no PDC, and the case skips itself on an endpoint without it", true},
			"4.26": {classNotSupported, "TC-CNET-4.26 verifies QueryIdentity (per-device credentials); no PDC, the case skips itself", true},
			"4.27": {classNotSupported, "TC-CNET-4.27 verifies Wi-Fi network client identities (per-device credentials); no PDC, the case skips itself", true},
			"4.29": {classNotSupported, "TC-CNET-4.29 verifies ConnectNetwork with per-device credentials; no PDC, the case skips itself", true},
			// 4.11.provisional is the Python TC-CNET-4.11 under its chip
			// 043d5633 name; the YAML 4.11 beside it needs the second access
			// point as well (Fable read 2026-12-21).
			"4.11":             {classHarness, "TC-CNET-4.11 at chip 043d5633 is Test_TC_CNET_4_11.yaml (PICS CNET.S.F00, :23-24; listed manual in src/app/tests/suites/manualTests.json:70; 'temporarily available until the automated Python test is reliable', :15-17). It moves the DUT to a second real access point (PIXIT.CNET.WIFI_2ND_ACCESSPOINT_SSID/_CREDENTIALS, :32-40): ConnectNetwork to it must succeed (step 7, :163-182) and Networks must show it Connected (steps 9, 19, 22, :199-213, :373-387, :411-423), with the TH host's own Wi-Fi switched by operator prompt (steps 8, 12 & 13, 18, :184-197, :246-272, :358-371); the simulated driver has no second network and the harness host no Wi-Fi to switch. The Python case of chip 6170af84 is 4.11.provisional", false},
			"4.11.provisional": {classHarness, "TC-CNET-4.11.provisional moves the DUT between two real access points and switches the TH host's own Wi-Fi with them (PIXIT.CNET.WIFI_2ND_ACCESSPOINT_SSID/_CREDENTIALS, TC_CNET_4_11_provisional.py:1118-1134 at 043d5633, and its host connect steps); the simulated driver has no second network and the harness host no Wi-Fi to switch", false},
		},
		args: map[string][]string{
			"1.4":  wifiCaseArgs,
			"4.1":  wifiCaseArgs,
			"4.3":  wifiCaseArgs,
			"4.4":  wifiCaseArgs,
			"4.9":  wifiCaseArgs,
			"4.15": wifiCaseArgs,
			"4.23": wifiCaseArgs,
			"4.25": wifiCaseArgs,
			"4.26": wifiCaseArgs,
			"4.27": wifiCaseArgs,
			"4.29": wifiCaseArgs,
			// The Python 4.11 under its chip 043d5633 name (excluded above).
			"4.11.provisional": wifiCaseArgs,
		},
	},
	{
		name: "DA",
		// As matter.js passes them (test/core/DA.test.ts): TC_DA_1_7
		// recommissions and needs the onboarding values; TC_DA_1_2 looks
		// for the CD signing certificates relative to its working directory.
		args: map[string][]string{"*": {
			"--passcode", "{passcode}", "--discriminator", "{discriminator}",
			"--string-arg=cd_cert_dir:/credentials/development/cd-certs",
		}},
	},
	{
		name: "DD",
		absent: map[string]gap{
			"1.5":  {classHarness, absentNoNDEF, false},
			"3.23": {classHarness, absentNoNDEF, false},
			"3.24": {classHarness, absentNoNDEF, false},
			// New at chip 043d5633, NFC commissioning cases importing
			// matter.testing.nfc as 3.23 and 3.24 do (TC_DD_3_25.py:25).
			"3.25": {classHarness, absentNoNDEF, false},
			"3.26": {classHarness, absentNoNDEF, false},
			"3.27": {classHarness, absentNoNDEF, false},
		},
		// TC_DD_1_16_17.py is a MatterTestUncommissionedDevice case: it
		// parses the onboarding payload and checks the commissionable
		// advertisement of a factory-new device, without commissioning
		// (TC_DD_1_16_17.py:75, :136-138; chip's CI runs it with
		// factory-reset: true and no commissioning method, header lines
		// 21-61). Against the harness's commissioned snapshot the device no
		// longer advertises and the case fails, so both run on a
		// factory-fresh daemon with its own QR and manual code, as TC-SC-7.1
		// does (matter.js test/core/SC.test.ts chip("SC/7.1").uncommissioned()).
		uncommissioned: map[string]bool{"1.16": true, "1.17": true},
	},
	{name: "DESC"},
	{
		name: "DGGEN",
		edits: map[string][]edit{
			// The YAML cases default PIXIT.DGGEN.ENABLEKEY to a key the
			// harness does not give the DUT; the Python cases get the
			// daemon's key through --hex-arg. matter.js aligns the YAML
			// default the same way (test/core/DGGEN.test.ts).
			"2.1": {{"hex:00112233445566778899aabbccddeeff", "hex:000102030405060708090a0b0c0d0e0f", "align the YAML TestEventTrigger key with the daemon's (matter.js DGGEN.test.ts)"}},
			"2.3": {{"hex:00112233445566778899aabbccddeeff", "hex:000102030405060708090a0b0c0d0e0f", "align the YAML TestEventTrigger key with the daemon's (matter.js DGGEN.test.ts)"}},
		},
		// TC-DGGEN-2.1 waits 2 h 5 min and then 1 h 5 min for
		// TotalOperationalHours to move (connectedhomeip#29580); its budget
		// covers both waits.
		timeout: map[string]time.Duration{"2.1": 3*time.Hour + 40*time.Minute},
	},
	{name: "DT"},
	{
		name: "G", deviceType: dtOnOffLight,
		exclude: map[string]gap{
			"2.2": {classHarness, "TC-G-2.2 step 7a (the Groups revision 4 path) writes MaxGroupsPerFabric+1 GroupKeyMap entries and expects Success; chip's own GroupDataProviderImpl::SetGroupKeyAt refuses the entry beyond MaxGroupsPerFabric at the image commit (src/credentials/GroupDataProviderImpl.cpp:1492, CHIP_ERROR_INVALID_LIST_LENGTH), as does matter.js GroupKeyManagementServer #validateGroupKeyMap (ResourceExhausted) and this module", false},
		},
		edits: map[string][]edit{
			// The case's two Groups endpoints are PIXITs; the defaults (1
			// and 2) name the aggregator here, which has no Groups server.
			// They are set in the case's config rather than on the command
			// line, where the YAML runner would take them as strings and
			// compare them with the integer endpoints the DUT reports.
			"2.4": {
				{"Groups.Endpoint1: 1\n", "Groups.Endpoint1: {ep:0x0100}\n", "PIXIT.G.ENDPOINT1: the on/off light"},
				{"Groups.Endpoint2: 2\n", "Groups.Endpoint2: {ep:0x010C}\n", "PIXIT.G.ENDPOINT2: the colour-temperature light"},
			},
		},
		// TC-G-2.4's KeySetWrite and GroupKeyMap steps address
		// GroupKeyManagement on the root node through the config default.
		ownEndpoints: map[string]bool{"2.4": true},
	},
	{name: "GC", multicast: map[string]bool{"2.8": true}},
	{name: "GRPKEY"},
	{
		name: "IDM",
		absent: map[string]gap{
			"10.7": {classHarness, absentNoNDEF, false},
		},
		args: map[string][]string{
			// The bridge mounts Identify on every bridged endpoint, including
			// device types that do not list it; matter.js passes the same flag
			// for its own test apps (test/core/IDM.test.ts).
			"10.5": {"--bool-arg", "fail_on_extra_clusters:False"},
		},
		perEndpoint: map[string]bool{"10.4": true},
	},
	{name: "OPCREDS"},
	{name: "RR"},
	{
		name:      "SC",
		multicast: map[string]bool{"5.2": true, "5.3": true},
		exclude:   map[string]gap{},
		// TC-SC-4.1 and TC-SC-4.3 follow the SRV target with a bare
		// host-name AAAA query; the daemon's mDNS responder answers it
		// (mdns/answer.go). Both run unconditionally: they failed
		// on an IPv6-capable runner because that answer was missing, not
		// because of the host.
		// TC_SC_7_1 checks the commissionable advertisement of a factory-new
		// device and commissions it (matter.js test/core/SC.test.ts
		// chip("SC/7.1").uncommissioned()).
		uncommissioned: map[string]bool{"7.1": true},
		edits: map[string][]edit{
			// TC-SC-7.1 rejects CHIP's default discriminator and passcode,
			// which the harness runs the daemon with; a product sets its
			// own (docs/certifiability.md, product obligations). matter.js
			// disables the same two checks (test/core/SC.test.ts).
			"7.1": {
				{", 3840,", ", 0000,", "the harness's daemon uses the default discriminator (matter.js SC.test.ts)"},
				{", 20202021,", ", 00000000,", "the harness's daemon uses the default passcode (matter.js SC.test.ts)"},
			},
		},
	},
	{name: "SM"},
	// The root's optional clusters. TimeSynchronization and DiagnosticLogs
	// are mounted; IcdManagement only on the --icd-lit daemon (ICDM and
	// ICDB below). The BIND cases are manual in the image's descriptor;
	// BIND tests the binding client (BIND.C), a role the module does not
	// take.
	//
	// TIMESYNC runs twice, as CGEN does. The default row is the certified
	// composition (UTCTime and Granularity alone), where the TZ, NTPC and
	// TSC cases are not applicable; TIMESYNCFULL runs the same cases
	// against --timesync-full (TZ, NTPC, TSC; NTPS is not declared: the
	// daemon runs no NTP server). Every case hard-codes endpoint 0, and no
	// case uses a time source other than the TH's own clock
	// (notes/reads/2026-12-21-cert-wave-fact.md §b: TC_TIMESYNC_2_2.py
	// :62-63, TC_TIMESYNC_2_4.py:76-77 at 043d5633). TC_TIMESYNC_2_1.py:162 calls
	// abs() with two arguments, a TypeError if reached; it is reached only
	// with UTCTime set and a non-empty DSTOffset list (:153-165), and the
	// commissioned daemon starts with no stored DSTOffset
	// (cluster/core/time_synchronization_features.go:200-202) — if the run
	// shows that branch reached, 2.1 is a (c) harness row citing :162.
	{name: "TIMESYNC"},
	{
		name: "TIMESYNCFULL", cases: "TIMESYNC", variant: variantTimeSyncFull,
	},
	{
		// TC-DLOG-2.1 is a Python case since chip 043d5633 (TC_DLOG_2_1.py,
		// the manual YAML before it) and runs in full: DLOG.S and
		// MCORE.BDX.Initiator are true (testdata/reference-bridge.pics).
		name:    "DLOG",
		exclude: map[string]gap{},
		dropArgs: map[string][]droppedArg{
			// chip's CI starts its app with three log files and hands the TH
			// the same paths; the TH then writes random content there and
			// compares the EndUserSupport transfer with it byte for byte
			// (TC_DLOG_2_1.py:20-45, :167-184, :278-279 at 043d5633). The
			// daemon serves its own logs and never sees the TH's files;
			// without the paths the case skips that comparison
			// (end_user_support_log is None) and checks the rest.
			"2.1": {
				{"--string-arg", "end_user_support_log_path:/tmp/dlog_end_user_support.txt", "the TH's EndUserSupport file, which the daemon does not serve"},
				{"--string-arg", "network_diagnostics_log_path:/tmp/dlog_network_diag.txt", "the TH's NetworkDiagnostics file, which the daemon does not serve"},
				{"--string-arg", "crash_log_path:/tmp/dlog_crash.txt", "the TH's crash file, which the daemon does not serve"},
			},
		},
	},
	// ICDM and ICDB: against the --icd-lit daemon (variantICD) at the
	// cadence of the cases' lit-icd app (idle 10 s, active 10 000 ms). Read
	// from the cases (notes/reads/2026-12-21-cert-wave-fact.md §b at chip
	// 043d5633): the TestEventTrigger cases (ICDM/3.1, ICDB/1.2, 3.1, 3.2)
	// take chip's enable key, which every family daemon is started with
	// (chipTestEnableKey, the cases' --enable-key 000102…0f); the power
	// cycles of ICDM/3.2 step 2c and ICDM/3.4 step 2a do nothing under
	// PICS_SDK_CI_ONLY (TC_ICDM_3_2.py:189, :240-245; TC_ICDM_3_4.py:95,
	// :114-118), which ci-pics-values sets; ICDM/5.1, ICDB/3.1 and 3.2
	// browse the operational DNS-SD TXT key ICD, which the node publishes
	// (mdns/service.go ICD); ICDB/2.3, 2.4 and 2.5 commission a second
	// fabric themselves through an ECM window. No case uses an app-pipe.
	{name: "ICDM", variant: variantICD},
	// ICDB/2.1-2.5 commission the DUT themselves in setup_class
	// (TC_ICDB_2_1_2_2.py:73-92, TC_ICDB_2_3.py:107, TC_ICDB_2_4.py:110-120,
	// TC_ICDB_2_5.py:92-107); the descriptor marks them StartUncommissioned
	// and the runner hands them a factory-fresh daemon and its setup code.
	{name: "ICDB", variant: variantICD},
	// SU and BDX: the software-update requestor cases take chip's OTA
	// provider app and a staged image (TC_SU_2_2.py:39-41 at 6170af84:
	// provider_app_path, ota_image, ota_provider_port), which the
	// runner prepares in the container for every case whose descriptor
	// arguments name them (otaPlumbing), with the case's own --timeout as
	// budget, and stops the provider and collects its logs after each
	// (otaCaseTimeout, otaCleanupCommand, otaProviderLogsScript). The
	// requestor is mounted on the root (brief N); the BDX cases at 6170af84
	// are YAML with every step disabled (Test_TC_BDX_*.yaml), manual in
	// the descriptor.
	//
	// At chip 043d5633 TC_SU_2_7.py is gone, merged into TC_SU_2_2.py:
	// SU/2.2 grows from 7 steps to 11 (TC_SU_2_2.py:143-200), takes about
	// 35 minutes (:49; --timeout 3100, :46) and carries 2.7's expectations —
	// after a cancelled transfer at least 300 s to Idle and a DownloadError
	// with bytesDownloaded > 0 (:898, :939-948), no VersionApplied before
	// the update (:1415-1418), then one full update with a restart and
	// VersionApplied for the new version (:1726-1809). Its new
	// provider_app_pipe / provider_app_pipe_out arguments (:44-45) are the
	// FIFOs of the TH's provider, which step 8 starts with them
	// (:1293-1303) and which creates both itself
	// (examples/ota-provider-app/linux/main.cpp:423-430); otaArgs passes
	// them on. Fixture run 50727187584 at 043d5633 ran SU/2.2 to step 4 and
	// SU/2.5 to step 2; both stop where the requestor behaves as matter.js
	// does and the case as chip's requestor does (fact note
	// notes/reads/2026-12-21-chip-043d5633-u3-fact.md §4, §5; brief
	// chip-image-lift-043d5633 decisions E4, E5).
	{
		name: "SU",
		// TC-SU-2.2 and 2.5 run without an exclude since the owner's
		// decisions of the certification wave (W1b, plan
		// notes/briefs/certification-wave-2026-12.md "Owner-Entscheidungen"):
		// on 2.2 the requestor follows the specification — the BDX idle
		// timeout no shorter than five minutes and the TimeOut reason
		// (Core §11.20.3.5, ADR 0037, U0(f)) —, on 2.5 it does not apply the
		// image of a failed ApplyUpdateRequest and downloads anew, chip's
		// behaviour, which the case waits for (TC_SU_2_5.py:519-537 at
		// 043d5633; owner option (c)). The family run measures both.
		edits: map[string][]edit{
			// Step 3 guards the 180 s DelayedActionTime on the UpdateState
			// subscription and then waits for Downloading on the same
			// queue. The guard consumes every report until its full
			// duration has elapsed, the last 5 s unchecked (tolerance zone,
			// event_attribute_reporting.py:704-739 at 6170af84), and
			// the test anchors the window on *its* receipt of
			// DelayedOnQuery, after the DUT started its timer. A DUT that
			// re-queries at exactly DelayedActionTime, as matter.js
			// schedules it (OtaSoftwareUpdateRequestorServer.ts:676-680,
			// max(delayedActionTime, minimumQueryInterval)), reports
			// Downloading inside that zone, where the guard swallows it,
			// and Phase C waits for a report that already went by (run
			// 38149548973: report at 15:21:57.237, Phase C from
			// 15:21:57.237). The guard ends at the tolerance boundary
			// instead, so Phase C sees the report; the step's own elapsed
			// assertion already allows it (TC_SU_2_2.py:825-828 at 043d5633,
			// `elapsed_s3 >= min_interval_s3 - tolerance_s3`).
			"2.2": {
				{"            duration_sec=min_interval_s3,", "            duration_sec=min_interval_s3 - tolerance_s3,", "end the step-3 guard at the tolerance boundary so the Downloading report reaches Phase C (TC_SU_2_2.py:792-797 at 043d5633)"},
				{"            tolerance_sec=tolerance_s3,", "            tolerance_sec=0.0,", "the guard's tolerance zone is now outside its duration (TC_SU_2_2.py:792-797 at 043d5633)"},
			},
			// Step 3 looks at the image file itself, at the path chip's
			// requestor app downloads to (otaDownloadLink).
			"2.5": {
				{"self.get_downloaded_ota_image_info()", "self.get_downloaded_ota_image_info(" + otaDownloadArg + ")", "look for the image in the daemon's download directory instead of chip's ota-requestor-app's /tmp/test.bin (TC_SU_2_5.py:746, :801 at 043d5633)"},
			},
		},
	},
	{name: "BDX"},
	{name: "BIND"},
	// The root's label, localization and diagnostics clusters (all
	// optional on RootNode), mounted by buildRootLabelsAndDiagnostics in
	// examples/reference-bridge/root_optional.go.
	{name: "FLABEL"},
	{name: "ULABEL"},
	{name: "LCFG"},
	{name: "LTIME"},
	{name: "LUNIT"},
	{name: "DGSW"},
	{name: "DGETH"},
	// WiFiNetworkDiagnostics on the root, from the daemon's simulated Wi-Fi
	// link (--wifi, examples/reference-bridge/wifi.go; brief AM), which the
	// suite starts every daemon with (startBridgeWith). TC-DGWIFI-2.2 is a
	// Python case since chip 043d5633 (TC_DGWIFI_2_2.py, the manual YAML
	// before it); its event steps 3-5 are gated on DGWIFI.S.E00-E02, which
	// the daemon declares false, so they skip. 3.2 is the DUT-as-client
	// case (DGWIFI.C, false in testdata/reference-bridge.pics).
	{name: "DGWIFI"},
	// The node clusters of brief J. Actions is on the Aggregator
	// (examples/reference-bridge/fleet_node.go); every step of
	// Test_TC_ACT_2_1/2_2/3_2.yaml is manual (`disabled: true`) at
	// 6170af84. PowerSourceConfiguration is on the root, where
	// Test_TC_PSCFG_2_1.yaml reads Sources (config endpoint: 0).
	{name: "ACT"},
	{name: "PSCFG"},
	{
		// EcosystemInformation is on the air quality sensor, but both
		// CHIP cases bring their own DUT: a fabric-sync admin and bridge
		// pair the runner starts itself (TC_ECOINFO_2_1.py and
		// TC_ECOINFO_2_2.py CI arguments, header lines 24-27 at
		// 6170af84: "app: examples/fabric-admin/scripts/fabric-sync-app.py").
		name: "ECOINFO",
		exclude: map[string]gap{
			"2.1": {classHarness, "TC_ECOINFO_2_1.py runs against the fabric-sync app it starts itself (CI arguments, header lines 24-27: app: examples/fabric-admin/scripts/fabric-sync-app.py), not against a commissioned DUT", false},
			"2.2": {classHarness, "TC_ECOINFO_2_2.py runs against the fabric-sync app it starts itself (CI arguments, header lines 24-27: app: examples/fabric-admin/scripts/fabric-sync-app.py), not against a commissioned DUT", false},
		},
	},
	// --- application clusters ----------------------------------------------
	{name: "ACFREMON", deviceType: dtAirPurifier},
	{name: "BOOL", deviceType: dtContactSensor},
	{name: "BOOLCFG", deviceType: dtContactSensor},
	// The concentration families, one case each (TC-<FAM>-2.1), all on
	// the reference AirQualitySensor. CDOCONC is CarbonDioxide and
	// CMOCONC CarbonMonoxide (connectedhomeip
	// src/app/tests/suites/certification/Test_TC_CDOCONC_2_1.yaml:29,
	// Test_TC_CMOCONC_2_1.yaml:22).
	{name: "CDOCONC", deviceType: dtAirQualitySensor},
	{name: "CMOCONC", deviceType: dtAirQualitySensor},
	// AIRQUAL, PMICONC (PM2.5) and PMKCONC (PM10): the AirQuality, Pm25 and
	// Pm10 clusters the air quality sensor also serves (connectedhomeip
	// Test_TC_AIRQUAL_2_1.yaml, Test_TC_PMICONC_2_1.yaml,
	// Test_TC_PMKCONC_2_1.yaml).
	{name: "AIRQUAL", deviceType: dtAirQualitySensor},
	{name: "PMICONC", deviceType: dtAirQualitySensor},
	{name: "PMKCONC", deviceType: dtAirQualitySensor},
	{name: "FLDCONC", deviceType: dtAirQualitySensor},
	{name: "NDOCONC", deviceType: dtAirQualitySensor},
	{name: "OZCONC", deviceType: dtAirQualitySensor},
	{name: "PMHCONC", deviceType: dtAirQualitySensor},
	{name: "RNCONC", deviceType: dtAirQualitySensor},
	{name: "TVOCCONC", deviceType: dtAirQualitySensor},
	// SOIL: SoilMeasurement on the soil sensor (connectedhomeip
	// TC_SOIL_2_1.py, TC_SOIL_2_2.py; 2.2 moves the reading through the
	// app pipe's SetSimulatedSoilMoisture).
	{name: "SOIL", deviceType: dtSoilSensor},
	{
		name: "CLCTRL", deviceType: dtClosure,
		// TC_CLCTRL_5_1 gates on "CLCTRL.S.C00", a code no PICS defines:
		// an accepted command's code is CLCTRL.S.C00.Rsp (CHIP's own
		// derivation, matter/testing/pics.py, and every other case of the
		// family). As written the case never runs against a DUT whose Stop
		// is accepted; the gate is corrected, the steps are unchanged.
		picsEdits: map[string]edit{
			"5.1": {"CLCTRL.S.C00", "CLCTRL.S.C00.Rsp", "TC_CLCTRL_5_1 gates on the undefined code CLCTRL.S.C00; Stop is CLCTRL.S.C00.Rsp"},
		},
		edits: map[string][]edit{
			"5.1": {{`"CLCTRL.S", "CLCTRL.S.C00"`, `"CLCTRL.S", "CLCTRL.S.C00.Rsp"`, "TC_CLCTRL_5_1 gates on the undefined code CLCTRL.S.C00; Stop is CLCTRL.S.C00.Rsp"}},
		},
	},
	// CLDIM sets no PIXIT and sends no test event trigger: the CHIP cases
	// at 6170af84 (TC_CLDIM_*.py) name none; they run against the
	// closure panel, whose features are the closure-app panel's.
	{name: "CLDIM", deviceType: dtClosurePanel},
	{
		// The extended colour light serves every ColorControl feature (XY,
		// CT, HS, EHUE, CL), as matter.js's own CHIP test endpoint does
		// (support/chip-testing/src/devices/ExtendedColorLightEndpoint.ts),
		// so every CC case runs against the features it gates on; the
		// colour-temperature light keeps CT-only ColorControl under the
		// LVL family's coupling cases and TC-S-2.2 / 2.4.
		name: "CC", deviceType: dtExtColorLight,
		exclude: map[string]gap{
			// matter.js test/app-cc/CC.1.test.ts excludes the same three.
			"9.1": {classHarness, "TC-CC-9.1 asserts transition results more exactly than a conforming device must meet; matter.js excludes it (test/app-cc/CC.1.test.ts)", false},
			"9.2": {classHarness, "TC-CC-9.2 asserts transition results more exactly than a conforming device must meet; matter.js excludes it (test/app-cc/CC.1.test.ts)", false},
			"9.3": {classHarness, "TC-CC-9.3 asserts transition results more exactly than a conforming device must meet; matter.js excludes it (test/app-cc/CC.1.test.ts)", false},
			"6.5": {classHarness, startUpOnBridged, false},
		},
	},
	{
		name: "DRLK", deviceType: dtDoorLock,
		edits: map[string][]edit{
			// TC_DRLK_2_5.py and TC_DRLK_2_9.py address the lock as endpoint 1
			// (src/python_testing/TC_DRLK_2_5.py:184, TC_DRLK_2_9.py:363 at
			// the image commit) rather than the case's --endpoint; the
			// daemon's lock is a bridged endpoint.
			"2.5": {{"self.app_cluster_endpoint = 1\n", "self.app_cluster_endpoint = {ep:0x000A}\n", "the lock is the daemon's bridged door lock, not endpoint 1"}},
			"2.9": {{"self.app_cluster_endpoint = 1\n", "self.app_cluster_endpoint = {ep:0x000A}\n", "the lock is the daemon's bridged door lock, not endpoint 1"}},
		},
	},
	// EPREF runs on the thermostat, which serves EnergyPreference (BALA).
	{name: "EPREF", deviceType: dtThermostat},
	// EWATERHTR 2.2 and 2.3 drive the tank through the
	// WaterHeaterManagement test event triggers (0x0094...), which the
	// daemon's tank model answers as connectedhomeip's water-heater app
	// does (examples/reference-bridge/fleet_energy.go).
	{name: "EWATERHTR", deviceType: dtWaterHeater},
	// MTRID: MeterIdentification on the electricity meter (connectedhomeip
	// TC_MTRID_2_1.py, TC_MTRID_3_1.py).
	{name: "MTRID", deviceType: dtElectricalUtilityMeter},
	// DEM, DEMM, EEVSE and EEVSEM run on the EV charger and its
	// DeviceEnergyManagement part; TC_EEVSE_2_x and TC_DEM_2_x drive them
	// through the EnergyEvse (0x0099...) and DeviceEnergyManagement
	// (0x0098...) test event triggers, which the charger answers as
	// connectedhomeip's evse-app does (examples/reference-bridge/
	// fleet_evse.go).
	// SETRF and COMMTR run on the energy tariff and the grid meter;
	// TC_SETRF_2_2/2_3 and TC_COMMTR_3_1 drive them through the
	// CommodityTariff (0x0700...) and CommodityMetering (0x0b07...) test
	// event triggers, which the daemon answers as connectedhomeip's
	// energy-gateway app does (examples/reference-bridge/
	// fleet_energy_market.go).
	{name: "SETRF", deviceType: dtElectricalEnergyTariff},
	{name: "SEPR", deviceType: dtElectricalEnergyTariff},
	{name: "COMMTR", deviceType: dtElectricalMeter},
	// EEM and EPM run on the grid meter too; TC_EEM_2_2 and TC_EPM_2_2
	// drive its readings through the EnergyReporting (0x0091...) test
	// event triggers, which the meter answers as connectedhomeip's
	// energy-management app's FakeReadings does
	// (examples/reference-bridge/fleet_energy_market.go).
	{name: "EEM", deviceType: dtElectricalMeter},
	{name: "EPM", deviceType: dtElectricalMeter},
	{
		name: "PWRTL", deviceType: dtElectricalSensor,
		exclude: map[string]gap{
			"2.2": {classNotSupported, "TC-PWRTL-2.2 needs PowerTopology's ElectricalCircuit feature (has_feature(kElectricalCircuit), TC_PWRTL_2_2.py:76 at 6170af84), which the model at the matter.js pin does not define (parity/schema.json PowerTopology: NODE, TREE, SET, DYPF); the case skips itself (matter.js test/core/PWRTL.test.ts:13-14 leaves out only PWRTL/2.2/run2, for another reason: it targets an all-devices-app device type that matter.js does not implement)", true},
		},
	},
	// EGC: ElectricalGridConditions on the energy tariff
	// (fleet_energy_market.go, FORE); TC_EGC_2_2/2_3 drive it through the
	// 0x00A0... triggers (TC_EGCTestBase.py:36-37 at 6170af84),
	// which the daemon answers as the energy-gateway app does.
	{
		name: "EGC", deviceType: dtElectricalEnergyTariff,
		// TC_EGC_2_3.py:61-64 gates on "EGC.F00", a code no PICS defines:
		// a cluster feature's PICS code is <PICS>.S.F<bit>, as the case
		// family's sibling gates (TC_EGC_2_1.py:64 "EGC.S") and every
		// device-generated slice name it (testdata/pics), so the honest
		// PICS would leave the Forecasting case unrun on a device that
		// serves FORE.
		picsEdits: map[string]edit{
			"2.3": {"EGC.F00", "EGC.S.F00", "TC_EGC_2_3 gates on the undefined code EGC.F00 (TC_EGC_2_3.py:63); ElectricalGridConditions Forecasting is EGC.S.F00"},
		},
		edits: map[string][]edit{
			"2.3": {{`"EGC.F00"`, `"EGC.S.F00"`, "TC_EGC_2_3 gates on the undefined code EGC.F00 (TC_EGC_2_3.py:63); ElectricalGridConditions Forecasting is EGC.S.F00"}},
		},
	},
	// DEM/2.6 and 2.8 need StateForecastReporting (DEM.S.F02), which the
	// charger's part does not have; they run on the standalone ESA
	// (fleet_esa.go, FeatureMap 0x7C as TC_DEM_2_6.py:30 and
	// TC_DEM_2_8.py:30 start chip's app) with its own PICS slice. 2.9
	// (PFR & SFR) and 2.11 (F07) stay not applicable on both
	// (BD-chip-DeviceEnergyManagement-EnergyEvse-RulesInServer).
	{
		name: "DEM", deviceType: dtDeviceEnergyManagement,
		endpoints: map[string]uint32{"2.6": dtStateForecastEsa, "2.8": dtStateForecastEsa},
	},
	{name: "DEMM", deviceType: dtDeviceEnergyManagement},
	// TC-EEVSE-2.2 step 9 wrote to endpoint 1 until chip 713685f93cf
	// (#75797) made it the case's own endpoint (TC_EEVSE_2_2.py:297 at
	// 043d5633); the edit that patched it here went with the image lift.
	{name: "EEVSE", deviceType: dtEnergyEvse},
	{name: "EEVSEM", deviceType: dtEnergyEvse},
	{
		// TC-FAN-3.5 runs on chip's fan without OnOff (--device fan-no-onoff,
		// TC_FAN_3_5.py:24-25) and never switches one on: it writes
		// PercentSetting 50, reads PercentCurrent, sends Step Increase
		// (:114-115) and expects PercentCurrent to rise (:119-121).
		// The ceiling fan's OnOff is off at the start and holds the currents
		// at zero (chip's ApplyOnOffToFan, LoggingFanDelegate.cpp:55-80 at
		// 043d5633; examples/reference-bridge/fleet_climate.go setPower), so
		// the case runs on the air purifier, whose FanControl has the same
		// features (MultiSpeed, Auto, Rocking, Step) and no OnOff.
		// TC-FAN-3.5.provisional switches OnOff on when present
		// (TC_FAN_3_5_provisional.py:1173-1178) and stays on the fan.
		name: "FAN", deviceType: dtFan,
		endpoints: map[string]uint32{"3.5": dtAirPurifier},
	},
	{name: "HEPAFREMON", deviceType: dtAirPurifier},
	{
		name: "FLW", deviceType: dtFlowSensor,
		exclude: map[string]gap{
			"2.2": {classHarness, "TC-FLW-2.2 has an operator change the measured value between two reads (a UserPrompt under FLW.M.FlowChange); an unattended run has no operator, and the YAML case has no app-pipe step that would stand in", false},
		},
	},
	{
		name: "I", deviceType: dtOnOffLight,
		exclude: map[string]gap{
			"2.4": {classHarness, "TC-I-2.4 checks the Q-quality reporting of IdentifyTime added in Matter 1.4.2 against an expectation chip has not merged yet (connectedhomeip#42128); matter.js excludes it until then (test/app-slow/I.test.ts)", false},
		},
	},
	{name: "LVL", deviceType: dtColorTempLight},
	{name: "LWM", deviceType: dtLaundryWasher},
	{name: "WASHERCTRL", deviceType: dtLaundryWasher},
	{name: "DRYERCTRL", deviceType: dtLaundryDryer},
	{
		name: "MOD", deviceType: dtModeSelect,
		edits: map[string][]edit{
			// The mode TC-MOD-2.1 changes to is a PIXIT whose default (4)
			// is a mode of CHIP's sample app; the daemon's selector offers
			// 0-2 (examples/reference-bridge/fleet.go newDemoSelector). Set
			// in the config, not on the command line, where the runner
			// would compare the string "2" with the integer CurrentMode.
			"2.1": {{"defaultValue: 4\n", "defaultValue: 2\n", "PIXIT NewMode: a mode of the daemon's selector"}},
		},
	},
	{name: "OCC", deviceType: dtOccupancySensor},
	// ILL and PRS: the illuminance and pressure sensors. ILL/2.2 and
	// PRS/2.2 have an operator change the measured value, behind
	// PICS_USER_PROMPT and PRS.M.PressureChange, both 0 in ci-pics-values,
	// so an unattended run reads the range attributes only
	// (Test_TC_ILL_2_2.yaml:55-66, :79; Test_TC_PRS_2_2.yaml:47, :66 at
	// 043d5633; notes/reads/2026-12-21-cert-wave-fact.md §b).
	{name: "ILL", deviceType: dtLightSensor},
	{name: "PRS", deviceType: dtPressureSensor},
	// ACS: AmbientContextSensing on the hall occupancy sensor, a host
	// server (no device type at the pin lists the cluster). The four cases
	// take the pipe path with the descriptor's --bool-arg
	// simulate_ambientsensing:True (TC_ACS_2_1.py:20-35, :76 at 043d5633),
	// and the runner passes every case the daemon's --app-pipe. The pipe
	// commands are TC_ACS_2_1.py:108-112 and :126-130 and
	// TC_ACS_3_3.py:501-505 (notes/reads/2026-12-21-cert-wave-fact.md §b).
	// ci-pics-values has no ACS line at all; the cases' ACS.S comes from
	// the device's generated slice.
	{
		name: "ACS", deviceType: dtOccupancySensor,
		exclude: map[string]gap{
			"2.1": {classHarness, "TC-ACS-2.1 step 9 reads ObjectCount when the attribute is served and requires it to be at least 1 (TC_ACS_2_1.py:301-309 at 043d5633), but nothing before it sets a count: the case's CI pipe commands set the supported contexts, sensor fusion and one detection, no count (:106-131). chip's CI sensor does not enable ObjectCount (LoggingAmbientContextSensor.cpp:34-36 enables no optional attribute; AmbientContextSensingCluster.h:76), so in chip's CI step 9 is skipped (TC_ACS_2_1.py:310-311); the daemon serves it at the cluster's start value 0, chip's too (AmbientContextSensingCluster.h:166), and TC-ACS-3.3 sets it through the pipe (TC_ACS_3_3.py:502-504)", false},
		},
	},
	// WIFINM: the network manager's WiFiNetworkManagement, with the
	// network's SSID and passphrase set at start (TC-WIFINM-2.1 reads both,
	// Test_TC_WIFINM_2_1.yaml:36-63 at 043d5633).
	{name: "WIFINM", deviceType: dtNetworkInfrastructureManager},
	{
		name: "OO", deviceType: dtOnOffLight,
		edits: map[string][]edit{
			// chip caps OffWaitTime at 215 where the specification sets no
			// such bound, and expects 30 s exactly; matter.js relaxes both
			// (test/app-slow/OO.test.ts).
			"2.3": {
				{"maxValue: 215", "maxValue: 300", "chip's OffWaitTime cap is not in the specification (matter.js OO.test.ts)"},
				{"value: 30000", "value: 30500", "a 30 s wait measured to the millisecond (matter.js OO.test.ts)"},
			},
		},
		// TC-OO-2.6 needs OffOnly (OO.S.F02), which excludes the light's
		// Lighting feature: it runs on the cooktop, whose device type
		// mandates OffOnly.
		endpoints: map[string]uint32{"2.6": dtCooktop},
		exclude: map[string]gap{
			"2.4": {classHarness, startUpOnBridged, false},
			"2.8": {classHarness, "TC-OO-2.8 expects OnTime and OffWaitTime reported only on a change larger than 10 or to 0 — chip's OnOffLightingCluster.cpp SetOnTime/SetOffWaitTime (kValueDeltaReportTrigger), an SDK choice: Matter 1.6.1 gives neither attribute the Q quality (matter.js on-off.element.ts), and matter.js OnOffServer reports every countdown tick, as the daemon now does", false},
		},
	},
	{name: "OPSTATE", deviceType: dtLaundryWasher},
	{name: "PCC", deviceType: dtPump},
	// PS runs on the PowerSource part: the SmokeCoAlarm endpoint lists the
	// part, not the cluster (BD-Matter-PowerSource-DeviceTypeOnPart), so
	// TC-PS-2.1 read PS.S false there and stopped running.
	{name: "PS", deviceType: dtPowerSource},
	{
		name: "RH", deviceType: dtHumiditySensor,
		exclude: map[string]gap{
			"2.2": {classHarness, "TC-RH-2.2 has an operator change the measured value between two reads (a UserPrompt under RH.M.ManuallyControlled); an unattended run has no operator, and the YAML case has no app-pipe step that would stand in", false},
		},
	},
	{
		name: "RVCCLEANM", deviceType: dtRVC,
		args: map[string][]string{
			// The clean modes are PIXITs; the case's CI values name the
			// rvc-app's (1-3). The daemon's vacuum offers Vacuum (0) and
			// Mop (1) (examples/reference-bridge/fleet_appliances.go).
			"2.1": {"--int-arg", "PIXIT.RVCCLEANM.MODE_CHANGE_OK:1", "--int-arg", "PIXIT.RVCCLEANM.MODE_CHANGE_FAIL:1"},
		},
	},
	{name: "RVCOPSTATE", deviceType: dtRVC},
	// TCCM and TCTL set no PIXIT: connectedhomeip TC_TCCM_1_2.py and
	// TC_TCTL_2_3.py (at 6170af84) and Test_TC_TCTL_*.yaml name none;
	// Test_TC_TCCM_2_1.yaml names PIXIT.TCCM.MODE_CHANGE_* only in its
	// steps' verification text, not in its config.
	{name: "TCCM", deviceType: dtTempControlledCabinet},
	{
		// TC-TCTL-2.3 and 3.3 need TemperatureLevel (TCTL.S.F01), which
		// excludes the cabinet's TemperatureNumber: they run on the
		// cooktop's cooking zone.
		name: "TCTL", deviceType: dtTempControlledCabinet,
		endpoints: map[string]uint32{"2.3": dtCookSurface, "3.3": dtCookSurface},
	},
	// The kitchen appliances (examples/reference-bridge/fleet_kitchen.go,
	// fleet_appliances.go): DishwasherAlarm on the dishwasher,
	// RefrigeratorAlarm on the fridge, OvenCavityOperationalState and
	// OvenMode on the oven's cavity, MicrowaveOvenControl and
	// MicrowaveOvenMode on the microwave.
	{name: "DISHALM", deviceType: dtDishwasher},
	// DISHM: DishwasherMode on the dishwasher, modes 0 Normal, 1 Heavy,
	// 2 Light. TC-DISHM-2.1's CI PIXITs MODE_CHANGE_OK 0 and
	// MODE_CHANGE_FAIL 2 (TC_DISHM_2_1.py:18-42 at 043d5633) are modes of
	// the daemon's, so the descriptor's script-args stand; the case toggles
	// the failing transition through the app-pipe
	// ({"Name":"ModeChange","Device":"DishWasher","Type":"ToggleFailTransition"},
	// :187, :238), which the daemon answers as chip's all-clusters app does.
	{name: "DISHM", deviceType: dtDishwasher},
	{name: "REFALM", deviceType: dtRefrigerator},
	{
		name: "OVENOPSTATE", deviceType: dtOvenCavity,
		edits: map[string][]edit{
			// TC_OVENOPSTATE_2_6 subscribes on endpoint 1 whatever --endpoint
			// says (TC_OVENOPSTATE_2_6.py:68-71, the --endpoint line commented
			// out); the daemon's endpoint 1 is the aggregator, without the
			// cluster, so the subscribe is INVALID_ACTION. TC_OPSTATE_2_6.py:74-76
			// takes the case's endpoint.
			"2.6": {{"await self.TEST_TC_OPSTATE_BASE_2_6(endpoint=1)\n", "await self.TEST_TC_OPSTATE_BASE_2_6(endpoint=self.get_endpoint())\n", "TC_OVENOPSTATE_2_6.py:71 hard-codes endpoint 1 (its --endpoint line :68 is commented out); the oven cavity is the daemon's bridged endpoint"}},
		},
	},
	{name: "OTCCM", deviceType: dtOvenCavity},
	{name: "MWOCTRL", deviceType: dtMicrowaveOven},
	{name: "MWOM", deviceType: dtMicrowaveOven},
	{name: "RVCRUNM", deviceType: dtRVC},
	{
		name: "S", deviceType: dtOnOffLight, multicast: map[string]bool{"2.3": true},
		args: map[string][]string{
			// TC-S-2.6 fills the scene table of three fabrics, one AddScene
			// per 1 s subscription report, inside the harness's 90 s default
			// test budget — sized for chip's 16-entry table. matter.js's
			// table, which the module mirrors, holds 128 (3 x 63 quota,
			// bounded by the table): ~165 s of reports. The budget is the
			// harness's, the assertions are unchanged.
			"2.6": {"--timeout", "600"},
		},
		// TC-S-2.2 and 2.4 configure a scene over every scene-capable
		// cluster of the endpoint (OnOff, LevelControl, ColorControl): the
		// colour-temperature light has all three, the on/off light only
		// OnOff.
		endpoints: map[string]uint32{"2.2": dtColorTempLight, "2.4": dtColorTempLight},
		edits: map[string][]edit{
			// matter.js test/app-fast/S.test.ts: chip expects the unset
			// values of a ScenesManagement server that no longer tracks
			// CurrentScene, CurrentGroup and SceneValid; revision 1, which
			// matter.js and this module implement, still tracks them.
			"2.2": {
				{"CurrentScene: 0xFF,", "CurrentScene: 0x01,", "revision 1 tracks CurrentScene (matter.js S.test.ts)"},
				{"CurrentGroup: 0x00,", "CurrentGroup: G1,", "revision 1 tracks CurrentGroup (matter.js S.test.ts)"},
				{"SceneValid: false,", "SceneValid: true,", "revision 1 tracks SceneValid (matter.js S.test.ts)"},
			},
		},
	},
	// SEAR sets no PIXIT: TC_SEAR_*.py at 6170af84 name none; the
	// vacuum's ServiceArea serves MAPS and PROG (fleet_servicearea.go).
	{name: "SEAR", deviceType: dtRVC},
	{name: "SMOKECO", deviceType: dtSmokeCOAlarm},
	{
		name: "SWTCH", deviceType: dtGenericSwitch,
		exclude: map[string]gap{
			"2.2": {classNotSupported, "TC-SWTCH-2.2 runs only on a latching switch (PICS SWTCH.S.F00=0: the daemon's switch is momentary)", true},
			"2.6": {classNotSupported, "TC-SWTCH-2.6 runs only with ActionSwitch (PICS SWTCH.S.F05=0): the daemon's button serves MomentarySwitchRelease, which ActionSwitch excludes (MSR conformance \"[MS & !AS]\", switch.element.ts)", true},
		},
	},
	{
		name: "TMP", deviceType: dtTempSensor,
		exclude: map[string]gap{
			"2.2": {classHarness, "TC-TMP-2.2 has an operator change the measured value between two reads (a UserPrompt under TMP.M.ManuallyControlled); an unattended run has no operator, and the YAML case has no app-pipe step that would stand in", false},
		},
	},
	{
		name: "TSTAT", deviceType: dtThermostat,
		// TC_TSTAT_4_5 gates on its PICS with @pics on the class
		// (TC_TSTAT_4_5.py:92-93 at chip 043d5633). The decorator sets _pics
		// on the object it decorates (matter_testing_infrastructure/matter/
		// testing/decorators.py:411-415) and get_test_pics reads it from the
		// test method (matter_testing.py:2125-2126), which the generator
		// writes into the descriptor (matter.js support/chip/support/
		// generate-test-descriptor:415-417 at effbe2151): the class's gate
		// does not reach the descriptor, and the case ran to a pass that
		// skipped steps 2b-8d itself on the FeatureMap (:656-663; run
		// 50727187584, 46 of 88 steps skipped). The expression is the
		// class's, so the run files the case not applicable on a thermostat
		// without MSCH, as TSTAT/2.3 on F05.
		picsEdits: map[string]edit{
			"4.5": {"", "TSTAT.S & TSTAT.S.F07", "TC_TSTAT_4_5's gate is @pics on the class (TC_TSTAT_4_5.py:92-93 at 043d5633), which the descriptor does not carry"},
		},
	},
	{
		// TSTAT a second time, against --thermostat-schedules: TC-TSTAT-4.5
		// runs its schedule steps 2b-8d only with MSCH (TC_TSTAT_4_5.py
		// :656-662 at 043d5633), which the default thermostat does not
		// declare (TSTAT.S.F07=0). The case commissions a second fabric for
		// its BUSY and INVALID_IN_STATE steps itself (:1260-1271).
		name: "TSTATMSCH", cases: "TSTAT", deviceType: dtThermostat, variant: variantThermostatSchedules,
		picsEdits: map[string]edit{
			"4.5": {"", "TSTAT.S & TSTAT.S.F07", "TC_TSTAT_4_5's gate is @pics on the class (TC_TSTAT_4_5.py:92-93 at 043d5633), which the descriptor does not carry"},
		},
		edits: map[string][]edit{
			// Steps 44 and 45 hold the handles to the type "octstr"
			// (Test_TC_TSTAT_2_1.yaml:695, :703 at 043d5633), a name chip's
			// YAML runner does not know: its type constraint admits bytes as
			// octet_string or long_octet_string only and lets a null through
			// (scripts/py_matter_yamltests/matter/yamltests/constraints.py:151-153,
			// :265-268), so the step passes only while the handle is null, as on
			// the default thermostat. The schedules thermostat has an active
			// schedule ("Weekdays").
			"2.1": {{"type: octstr\n", "type: octet_string\n", "Test_TC_TSTAT_2_1.yaml:695, :703 name the type octstr, which chip's YAML runner does not know (constraints.py:265-268)"}},
		},
	},
	{name: "TSUIC", deviceType: dtThermostat},
	{
		// 3.2 and 3.3 run against the garden tap's Level feature and
		// DefaultOpenLevel, which every harness daemon enables
		// (harnessExtensions, BD-chip-Valve-RulesInServer).
		name: "VALCC", deviceType: dtWaterValve,
	},
	{name: "WHM", deviceType: dtWaterHeater},
	{name: "WNCV", deviceType: dtWindowCovering},
	// --- media (ADR 0022) ---------------------------------------------------
	// The media families run against the daemon's --media pair
	// (examples/reference-bridge/media.go), a simulation of chip's tv-app:
	// the casting video player for every family but the content app's
	// ApplicationBasic and AccountLogin, whose cases target the tv-app's
	// content app (Test_TC_APBSC_9_1.yaml and Test_TC_ALOGIN_12_1.yaml,
	// config endpoint: 3). The image's descriptor lists the cases whose
	// every step is disabled as manual; the
	// Python cases gate on PICS codes past the model at the pin
	// (MEDIAPLAYBACK.S.A000b/A000c, CONTENTLAUNCHER.S.F05/F06/A0003,
	// ALOGIN.S.F00) and are not applicable.
	{name: "ALOGIN", deviceType: dtContentApp},
	{name: "APBSC", deviceType: dtContentApp},
	{
		name: "APPLAUNCHER", deviceType: dtCastingVideoPlayer,
		edits: map[string][]edit{
			// The ApplicationBasic endpoint the StopApp / HideApp steps read
			// is a config variable naming the tv-app's content app (3,
			// Test_TC_APPLAUNCHER_3_8.yaml:18 and _3_9.yaml:18); here the
			// content app is the daemon's ContentApp endpoint. Set in the
			// config, as TC-G-2.4's endpoints are.
			"3.8": {{"ApplicationBasic.Endpoint: 3\n", "ApplicationBasic.Endpoint: {ep:0x0024}\n", "PIXIT: the ApplicationBasic endpoint is the daemon's content app"}},
			"3.9": {{"ApplicationBasic.Endpoint: 3\n", "ApplicationBasic.Endpoint: {ep:0x0024}\n", "PIXIT: the ApplicationBasic endpoint is the daemon's content app"}},
		},
	},
	{name: "APPOBSERVER", deviceType: dtCastingVideoPlayer},
	{name: "AUDIOOUTPUT", deviceType: dtCastingVideoPlayer},
	{name: "CHANNEL", deviceType: dtCastingVideoPlayer},
	{name: "CONTENTLAUNCHER", deviceType: dtCastingVideoPlayer},
	{name: "KEYPADINPUT", deviceType: dtCastingVideoPlayer},
	{name: "LOWPOWER", deviceType: dtCastingVideoPlayer},
	{name: "MEDIAINPUT", deviceType: dtCastingVideoPlayer},
	{
		name: "MEDIAPLAYBACK", deviceType: dtCastingVideoPlayer,
		exclude: map[string]gap{
			"6.8": {classHarness, "TC-MEDIAPLAYBACK-6.8 step 1 (and the reads after DeactivateTextTrack) expects ActiveTextTrack to read a TrackStruct with an empty ID and a null TrackAttributes (Test_TC_MEDIAPLAYBACK_6_8.yaml:26-31), the tv-app's empty track under chip's revision 3; the model at the pin makes TrackAttributes mandatory and not nullable (matter.js media-playback.element.ts:206-208) and ActiveTextTrack itself nullable (:71-74), so the daemon reads null while no text track is active", false},
		},
	},
	{name: "TGTNAV", deviceType: dtCastingVideoPlayer},
	{name: "WAKEONLAN", deviceType: dtCastingVideoPlayer},
	// MESS: Messages (cluster/core) on the video player, after the
	// tv-app's endpoint 1 (tv-app.matter:4407-4424; TC_MESS_1_1.py CI
	// arguments: app ${TV_APP}, --endpoint 1). On the default composition
	// since the certification wave: every suite daemon runs --media with
	// --media-messages (bridge_test.go startBridgeWith), because chip's
	// TC-IDM-10.5 at 043d5633 judges a device type's revision term against
	// the endpoint's declared revision (matter/testing/conformance.py
	// :329-336, device_conformance_tests.py:421-424;
	// notes/reads/2026-12-21-cert-wave-fact.md §d).
	{
		name: "MESS", deviceType: dtCastingVideoPlayer,
		exclude: map[string]gap{
			"1.1": {classNotSupported, "TC-MESS-1.1 runs only on an endpoint with SpokenMessages or AudioMessages (TC_MESS_1_1.py:76, TC_MESSTestBase.py:42-50 at 6170af84); the player's Messages, like the tv-app's (featureMap 0, tv-app.matter:4419), has neither, and the case skips itself", true},
		},
	},

	// --- The second compositions (phase 34) ---------------------------------
	//
	// TLSCERT and TLSCLIENT: the root's TlsCertificateManagement and
	// TlsClientManagement (node.Config.TLS) of the --tls-sim daemon
	// (examples/reference-bridge/tls.go); chip runs them against its
	// all-clusters app's root (TC_TLSCERT_2_1.py and TC_TLSCLIENT_2_1.py
	// CI arguments, --endpoint 0, at 6170af84).
	{
		// TC-TLSCERT-2.2 and 2.9 run without an exclude since the
		// certification wave: a read of ProvisionedRootCertificates or
		// ProvisionedClientCertificates omits the certificate fields over a
		// session without Large Messages (Core §14.4.4.3, §14.4.4.4,
		// §14.4.5.2, §14.4.5.4; ADR 0037,
		// BD-Spec-TlsCertificateManagement-LargeMessageFields). Their steps
		// that read the certificates over a large-payload session need that
		// read to reach the daemon over TCP; the family run measures it.
		name: "TLSCERT", variant: variantTLS,
	},
	{name: "TLSCLIENT", variant: variantTLS},
	// The camera families: the --camera-sim Camera and Chime after chip's
	// camera-app (examples/reference-bridge/camera.go), which chip's CI
	// runs them against (the cases' CI arguments: app ${CAMERA_APP},
	// --endpoint 1). The image's descriptor files the WEBRTCP cases under
	// two names, WEBRTCP and WebRTCP (the case titles' spelling); each is
	// a row. A case whose CI starts the camera-app with
	// --camera-deferred-offer or --camera-test-videosrc starts the daemon
	// with the same switch (daemonAppArgs).
	{
		name: "WEBRTCP", deviceType: dtCamera, variant: variantCamera,
		edits: map[string][]edit{
			// Step 2 sends its ProvideOffers to endpoint 1, step 3 to the
			// case's endpoint (TC_WEBRTCP_2_16.py:159, :173).
			"2.16": {{"cmd=provide_offer_cmd,\n                endpoint=1,", "cmd=provide_offer_cmd,\n                endpoint=endpoint,", "step 2 addresses endpoint 1, the camera-app's camera, where step 3 uses the case's endpoint (TC_WEBRTCP_2_16.py:159, :173); the daemon's camera is a bridged endpoint"}},
			// Step 2's SolicitOffer names the DUT's endpoint as the
			// requestor's (TC_WEBRTCP_2_11.py:139); the TH's requestor is
			// endpoint 1 (WebRTCTransportRequestorManager.h:46), as its
			// siblings send (TC_WEBRTCP_2_12.py:143, TC_WEBRTCP_2_33.py:96-100).
			"2.11": {{"originatingEndpointID=endpoint,", "originatingEndpointID=1,", "step 2 sends the DUT's endpoint as OriginatingEndpointID (TC_WEBRTCP_2_11.py:139 at 043d5633), where the TH's WebRTC Transport Requestor is endpoint 1 (WebRTCTransportRequestorManager.h:46, .cpp:46-48) and its access control denies any other endpoint (WebRTCAccessControl.cpp:53-61); chip's camera-app sends its Offer to OriginatingEndpointID (webrtc-provider-manager.cpp:200, :1234), which coincides with 1 only because its camera is endpoint 1; the daemon's camera is a bridged endpoint, and its Offer to endpoint 52 was answered UNSUPPORTED_ACCESS in run 50879775811; the sibling cases send 1 (TC_WEBRTCP_2_12.py:143, TC_WEBRTCP_2_33.py:96-100)"}},
		},
		// The --camera-sim camera has no media stack. Measured in run
		// 45361353348: these cases waited for the DUT's Answer to a
		// ProvideOffer until the 90 s body timeout. Since decision 652 the sim
		// sends a synthetic Answer (AVSM 2.16 and 2.17 pass, run 45371120681);
		// these three then wait for the DUT's ICE candidates and media, which
		// the sim cannot produce — inferred from the case lines, not run.
		exclude: map[string]gap{
			"2.11": runPending("WEBRTCP/2.11", "step 3 waits 30 s for the camera's Offer command after SolicitOffer (TC_WEBRTCP_2_11.py:149-163 at 043d5633), which chip's camera-app creates unless the session count exceeds its maximum, when it sends End (OutOfResources) and returns first (webrtc-provider-manager.cpp:306-322, :323-339 at 043d5633); in run 50838531641 the --camera-sim camera sent none, and it now sends a synthetic offer (examples/reference-bridge/camera_webrtc.go offerSolicited); in run 50879775811 it sent one, to the endpoint the case names as the requestor's, and the TH denied it (UNSUPPORTED_ACCESS), which the case edit above addresses"),
			"2.22": {classHarness, "TC-WEBRTCP-2.22 step 2 waits for the DUT's Answer to its ProvideOffer, then its ICE candidates and a connected peer (TC_WEBRTCP_2_22.py:143, :161, :167 at 6170af84); the --camera-sim camera answers ProvideOfferResponse and has no media stack to make an answer from (examples/reference-bridge/camera.go ProvideOffer), where chip's camera-app takes it from libdatachannel (webrtc-provider-manager.cpp:531-532, :1124-1150). The case's PICS (:76-84) omit the Answer code its sibling 2.17 gates on (WEBRTCR.C.C01.Tx, TC_WEBRTCP_2_17.py:82), which this DUT declares false; the body times out after 90 s", false},
			"2.23": {classHarness, "TC-WEBRTCP-2.23 step 3 waits for the DUT's Answer, its ICE candidates and a connected peer (TC_WEBRTCP_2_23.py:190, :208, :214 at 6170af84); the --camera-sim camera has no media stack to answer from (see 2.22), and the case's PICS (:78-86) omit the Answer code 2.17 gates on", false},
			"2.33": {classHarness, "TC-WEBRTCP-2.33 step 2 waits for the DUT's Answer, its ICE candidates, a connected peer and RTP video frames and audio packets from the DUT (TC_WEBRTCP_2_33.py:110, :127, :132, :160, :165 at 6170af84); the --camera-sim camera captures, encodes and sends nothing (see 2.22), and the case's PICS (:172-180) omit the Answer code 2.17 gates on", false},
		},
	},
	{name: "WebRTCP", deviceType: dtCamera, variant: variantCamera},
	{
		name: "AVSM", deviceType: dtCamera, variant: variantCamera,
		// TC_AVSM_2_18 to 2_21 gate on AVSM.S.F_VDO, F_ADO and F_SNP
		// (TC_AVSM_2_18.py:82-83, 2_19:78-79, 2_20:78-79, 2_21:73-74),
		// codes no PICS defines: a feature's code is AVSM.S.Fnn (CHIP's
		// derivation, and ci-pics-values's AVSM.S.F00-F04). The gates are
		// corrected, the steps unchanged.
		picsEdits: map[string]edit{
			"2.18": {"AVSM.S.F_VDO", "AVSM.S.F01", "TC_AVSM_2_18 gates on the undefined code AVSM.S.F_VDO; Video is AVSM.S.F01"},
			"2.19": {"AVSM.S.F_ADO", "AVSM.S.F00", "TC_AVSM_2_19 gates on the undefined code AVSM.S.F_ADO; Audio is AVSM.S.F00"},
			"2.20": {"AVSM.S.F_SNP", "AVSM.S.F02", "TC_AVSM_2_20 gates on the undefined code AVSM.S.F_SNP; Snapshot is AVSM.S.F02"},
			"2.21": {"AVSM.S.F_VDO", "AVSM.S.F01", "TC_AVSM_2_21 gates on the undefined code AVSM.S.F_VDO; Video is AVSM.S.F01"},
		},
		edits: map[string][]edit{
			"2.18": {{`"AVSM.S", "AVSM.S.F_VDO"`, `"AVSM.S", "AVSM.S.F01"`, "TC_AVSM_2_18 gates on the undefined code AVSM.S.F_VDO; Video is AVSM.S.F01"}},
			"2.19": {{`"AVSM.S", "AVSM.S.F_ADO"`, `"AVSM.S", "AVSM.S.F00"`, "TC_AVSM_2_19 gates on the undefined code AVSM.S.F_ADO; Audio is AVSM.S.F00"}},
			"2.20": {{`"AVSM.S", "AVSM.S.F_SNP"`, `"AVSM.S", "AVSM.S.F02"`, "TC_AVSM_2_20 gates on the undefined code AVSM.S.F_SNP; Snapshot is AVSM.S.F02"}},
			"2.21": {{`"AVSM.S", "AVSM.S.F_VDO"`, `"AVSM.S", "AVSM.S.F01"`, "TC_AVSM_2_21 gates on the undefined code AVSM.S.F_VDO; Video is AVSM.S.F01"}},
		},
	},
	{name: "AVSUM", deviceType: dtCamera, variant: variantCamera},
	{name: "ZONEMGMT", deviceType: dtCamera, variant: variantCamera},
	{
		name: "PAVST", deviceType: dtCamera, variant: variantCamera,
		exclude: map[string]gap{
			"2.15": {classNotSupported, "TC-PAVST-2.15 drives UpdateMotionZoneOptions (command 0x08), which the matter.js snapshot does not carry (push-av-stream-transport.element.ts at db91886c lists commands 0x00-0x07); the module's server answers UNSUPPORTED_COMMAND", false},
			"2.8":  {classHarness, "TC-PAVST-2.8 step 4 has TH2, a second controller on a fresh fabric commissioned on-network, send FindTransport — a Large Message (\"L\") command, push-av-stream-transport.element.ts:130 at db91886c — with MRP_PAYLOAD and expects NOT_FOUND (TC_PAVST_2_8.py:179-189, TC_PAVSTTestBase.py:352-368, matter_testing.py:3105 at 6170af84); the module answers INVALID_TRANSPORT_TYPE (0xD1) on a UDP session, as matter.js does (CommandInvokeResponse.ts:281-285). chip's engine carries the same gate (InteractionModelEngine.cpp:1875-1884), inert for its code-driven clusters because its generator drops kLargeMessage (sdk_generator.py:62; PushAvStreamTransport Metadata.h:79-81): chip's camera-app answers NOT_FOUND there (PushAVStreamTransportLogic.cpp:1576-1585) only because that gate is inert. Kept by owner decision 183, notes/parity/by_design.md BD-chip-LargeMessageGateEnforced", false},
		},
		// Measured in run 44018148063 (certification families,
		// app-camera): PAVST/2.8 failed with {Tests:1 TestsSkipped:0
		// Steps:5 StepsSkipped:0}, the verdict lines naming
		// "InteractionModelError: InvalidTransportType (0xd1)".
		failsAs: map[string]recordedFailure{
			"2.8": {output: regexp.MustCompile(`InteractionModelError: InvalidTransportType \(0xd1\)`), steps: 5},
		},
	},
	{name: "PAVSTI", deviceType: dtCamera, variant: variantCamera},
	// CHIME: run1 drives the camera-app's endpoint 1 (TC_CHIME_2_1.py CI
	// arguments); here the Chime is a device of its own.
	{name: "CHIME", deviceType: dtChime, variant: variantCamera},
	// JFADMIN and JFDS: the --jointfabric-sim administrator
	// (examples/reference-bridge/jointfabric.go). Every case starts its
	// administrator itself; see the reasons.
	{
		name: "JFADMIN", deviceType: dtJointFabricAdministrator, variant: variantJointFabric,
		// TC-JFADMIN-1.2 has a lab path without the RPC: the case commissions
		// the administrator it is given and drives its commands
		// (TC_JFADMIN_1_2.py:98-103 and the steps from :140).
		labPath:        map[string]bool{"1.2": true},
		uncommissioned: map[string]bool{"1.2": true},
		args:           map[string][]string{"1.2": {"--passcode", "{passcode}", "--discriminator", "{discriminator}"}},
		edits: map[string][]edit{
			"1.2": {
				{"_JOINT_FABRIC_ADMINISTRATOR_ENDPOINT = 1\n", "_JOINT_FABRIC_ADMINISTRATOR_ENDPOINT = {ep:0x0130}\n", "the administrator is the daemon's bridged JointFabricAdministrator, not endpoint 1 (TC_JFADMIN_1_2.py:57)"},
				// The lab path never assigns jf_admin (TC_JFADMIN_1_2.py:88 is
				// the app path's), and teardown_class reads it unguarded
				// (:105-107): the case passes its 17 steps and then errors in
				// teardown. A guard the case file lacks at the harness pin.
				{"        if self.jf_admin is not None:\n", "        if getattr(self, \"jf_admin\", None) is not None:\n", "teardown_class reads jf_admin, which the lab path never sets (TC_JFADMIN_1_2.py:88, :105-107)"},
			},
		},
		exclude: map[string]gap{
			"1.1": {classHarness, "TC-JFADMIN-1.1 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFADMIN_1_1.py:131-162; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"1.4": {classHarness, "TC-JFADMIN-1.4 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFADMIN_1_4.py:194-212; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.1": {classHarness, "TC-JFADMIN-2.1 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFADMIN_2_1.py:155-170; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.2": {classHarness, "TC-JFADMIN-2.2 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFADMIN_2_2.py:259-270; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
		},
	},
	{
		name: "JFDS", deviceType: dtJointFabricAdministrator, variant: variantJointFabric,
		exclude: map[string]gap{
			"2.1": {classHarness, "TC-JFDS-2.1 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFDS_2_1.py:95-130; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.2": {classHarness, "TC-JFDS-2.2 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFDS_2_2.py:99-120; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.3": {classHarness, "TC-JFDS-2.3 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFDS_2_3.py:99-120; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.4": {classHarness, "TC-JFDS-2.4 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFDS_2_4.py:108-130; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
			"2.5": {classHarness, "TC-JFDS-2.5 drives the administrator through chip's jf-control-app and the administrator app's pigweed RPC JointFabric service (TC_JFDS_2_5.py:124-162; examples/common/pigweed/protos/joint_fabric_service.proto at 6170af84): with the CI PICS it starts chip's own jf-admin-app as the DUT and never reaches the daemon, without them it needs the DUT's RPC server (dut_rpc_server_ip/_port); the daemon serves no pigweed RPC, an SDK test interface outside Matter", false},
		},
	},
	// TBRM, DGTHREAD and THNETDIR: the --otbr border router against the
	// virtual OTBR agent (script/otbr-virtual-test.sh): ThreadBorderRouter-
	// Management, ThreadNetworkDiagnostics (the four counts) and
	// ThreadNetworkDirectory on the 0x0091 endpoint
	// (examples/reference-bridge/otbr.go). chip runs TBRM and THNETDIR
	// against its network-manager app's endpoint 1 and DGTHREAD against the
	// root of a Thread device (Test_TC_DGTHREAD_2_1.yaml config endpoint
	// 0); the daemon has no Thread radio (ADR 0027), so DGTHREAD reads the
	// border router's diagnostics. They run in the thread group, on
	// dispatch and weekly (.github/workflows/otbr-virtual.yml).
	{
		// The golden counts assume a fresh agent without an active dataset,
		// as script/otbr-virtual-test.sh and otbr-virtual.yml start it:
		// TC-TBRM-2.3 runs its ArmFailSafe, ActiveDatasetRequest and
		// CommissioningComplete steps only then (Test_TC_TBRM_2_3.yaml:53,
		// "If the ActiveDatasetTimestamp attribute not null, go to step 5"),
		// 16 steps; against an agent a previous run configured it skips the
		// three (run 41978050704 against the golden of a reused container).
		name: "TBRM", deviceType: dtThreadBorderRouter, variant: variantThread,
		exclude: map[string]gap{
			"2.2": {classHarness, "TC-TBRM-2.2 step 13 compares the GetActiveDatasetRequest answer byte for byte with the dataset the case set (Test_TC_TBRM_2_2.yaml:158-166, PIXIT.TBRM.THREAD_ACTIVE_DATASET); an OpenThread border router serializes the dataset's TLVs in its own order (the virtual agent answers the Network Name TLV after the Mesh-Local Prefix), and the module answers the border router's bytes, as chip's TBRM server answers its Thread stack's; chip runs the case against network-manager-app's simulated stack, which keeps the bytes as set", false},
		},
	},
	{name: "DGTHREAD", deviceType: dtThreadBorderRouter, variant: variantThread},
	{name: "THNETDIR", deviceType: dtThreadBorderRouter, variant: variantThread},
}
