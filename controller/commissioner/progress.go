// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"

	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
)

// StepPhase is where a commissioning step stands in a [Step] report.
type StepPhase uint8

// The phases of a step. A step is reported Started, then exactly one of
// Succeeded, Failed or Skipped — matter.js's CommissioningStepResultCode
// Success / Failure / Skipped (packages/protocol/src/peer/
// ControllerCommissioningFlow.ts:179-184 at effbe2151); its Stop, which
// ends the flow early (:425-427), is reported Succeeded.
const (
	StepStarted StepPhase = iota + 1
	StepSucceeded
	StepFailed
	StepSkipped
)

// String is the phase's name: started, succeeded, failed, skipped.
func (p StepPhase) String() string {
	switch p {
	case StepStarted:
		return "started"
	case StepSucceeded:
		return "succeeded"
	case StepFailed:
		return "failed"
	case StepSkipped:
		return "skipped"
	}
	return "unknown"
}

// Step is one report of commissioning progress ([Options].Progress).
//
// Number, Sub and Name are matter.js's CommissioningStep stepNumber,
// subStepNumber and name verbatim (ControllerCommissioningFlow.ts:200-215,
// the list :565-685 at effbe2151) — "GetInitialData" 0.1,
// "GeneralCommissioning.ArmFailsafe" 7.1, …, "Reconnect" 18.1 (which
// includes the operational CASE connection, step 19, :657),
// "GeneralCommissioning.Complete" 20.1,
// "OperationalCredentials.UpdateFabricLabel" 98.1 — the steps
// executeCommissioning runs and logs one by one (:411). matter.js names no
// step for what runs before the flow; the two reports of it are this
// module's own: [StepDiscovery] 2.1 (the controller's search for the
// device over DNS-SD or BLE) and [StepPASE] 2.2 (the PASE session over
// the commissioning channel), numbered after the "initial phase step 2"
// matter.js's #expireFailsafe names (:1138-1140) — device discovery and
// commissioning channel establishment in the specification's
// commissioning flow. Reports arrive in execution order, so 2.x precedes 0.1.
// matter.js names no step for what runs after the flow either; the
// module reports the node's start as [StepSubscribe] 21.1, its own
// number after the flow's 20.1 (the initial read and the default
// subscription, packages/node/src/behavior/system/commissioning/
// CommissioningClient.ts:357-375 at effbe2151), reported after the
// flow's last step — 98.1 here, as this port does not run matter.js's
// 99.1 AdditionalLogic.AddDefaultOtaProvider. It has no Skipped case:
// every successful commissioning starts the node, and a failed step is
// the last report (:468-491).
//
// Err is the error of a Failed step: the step's own, or that of the
// failsafe bookkeeping after it (ControllerCommissioningFlow.ts:429-455). A recoverable failure
// (RecoverableCommissioningError, :459-464) is reported Failed and the
// flow goes on; a step whose result is Failure without an error — 98.1
// without a fabric index (:1593-1599) — is Failed with a nil Err.
type Step struct {
	Number uint8
	Sub    uint8
	Name   string
	Phase  StepPhase
	Err    error
	// Data is what the step's responses said ([StepData]), on the
	// report that ends a step of the flow; nil on a Started report and
	// for a step that gathered none.
	Data *StepData
}

// The names of the two steps before the flow and the one after it, this
// module's (see [Step]).
const (
	StepDiscovery = "Discovery"
	StepPASE      = "PASE"
	StepSubscribe = "Subscribe"
)

// stepID is what identifies a step in the reports and in the traces.
type stepID struct {
	number, sub uint8
	name        string
}

var (
	discoveryStep = stepID{2, 1, StepDiscovery}
	paseStep      = stepID{2, 2, StepPASE}
	subscribeStep = stepID{21, 1, StepSubscribe}
)

// report calls progress, if any, under ctx without its cancellation.
func (id stepID) report(ctx context.Context, progress func(context.Context, Step), phase StepPhase, err error, data *StepData) {
	if progress != nil {
		progress(context.WithoutCancel(ctx), Step{Number: id.number, Sub: id.sub, Name: id.name, Phase: phase, Err: err, Data: data})
	}
}

// ReportSubscribe reports the [StepSubscribe] step through progress, a nil
// progress reporting nothing. The node starts after
// [Commissioner.Commission] returned, so its caller reports it, with the
// context of its own operation; progress gets it without its cancellation.
func ReportSubscribe(ctx context.Context, progress func(context.Context, Step), phase StepPhase, err error) {
	subscribeStep.report(ctx, progress, phase, err, nil)
}

// ReportDiscovery reports the [StepDiscovery] step through progress, a nil
// progress reporting nothing. The search for the device runs before
// [Commissioner.Commission], so its caller reports it, with the context of
// its own operation; progress gets it without its cancellation.
func ReportDiscovery(ctx context.Context, progress func(context.Context, Step), phase StepPhase, err error) {
	discoveryStep.report(ctx, progress, phase, err, nil)
}

// StepData is what a step's responses said beside its error: the
// codes a device answered that the step's error keeps only as text, as
// matter.js's errors do (WifiNetworkSetupFailedError carries the debug
// text, not the networkingStatus; ControllerCommissioningFlow.ts:1803-1806
// at effbe2151). It is the typed sub-status chip's CompletionStatus
// carries (src/controller/CommissioningDelegate.h:185-206 at 043d5633).
// A [Step] report that ends a step carries the data the step
// gathered, nil when it gathered none; the controller's diagnostic report
// reads it (diagreport.StepData).
type StepData struct {
	// NetworkingStatus is a NetworkCommissioning response's, nil when the
	// step got none; NetworkCommand (AddOrUpdateWiFiNetwork,
	// AddOrUpdateThreadNetwork or ConnectNetwork) is the command it
	// answers, NetworkErrorValue and NetworkDebugText what else it said.
	NetworkCommand    datatype.CommandID
	NetworkingStatus  *netcomm.NetworkCommissioningStatusEnum
	NetworkErrorValue *int32
	NetworkDebugText  string
	// ScanStatus, ScanResults and ScanMatched are the ScanNetworks the
	// network step ran: its status, the networks found, and whether the
	// wanted one was among them (nil when the scan did not say).
	ScanStatus  *netcomm.NetworkCommissioningStatusEnum
	ScanResults *int
	ScanMatched *bool
	// DatasetChannel, ScanExtPANIDMatched and ScanChannels compare a
	// Thread scan with the operational dataset to be provisioned: the
	// dataset's channel, whether a scan result carries the dataset's
	// Extended PAN ID, and the channels those results are on, in scan
	// order. ScanMatched compares the network name only (matter.js); a
	// network found by its Extended PAN ID on another channel than the
	// dataset's is a stale dataset (a hint, not a verdict). Each is nil
	// when the dataset does not carry it or the scan returned no results.
	DatasetChannel      *uint16
	ScanExtPANIDMatched *bool
	ScanChannels        []uint16
	// NOCStatus is the StatusCode of an OperationalCredentials response,
	// nil when the step got none, and NOCCommand (AddNoc or
	// UpdateFabricLabel) the command it answers.
	NOCCommand datatype.CommandID
	NOCStatus  *opcredsdef.NodeOperationalCertStatusEnum
	// CommissionedFabrics and SupportedFabrics are the counts the fabric
	// check read.
	CommissionedFabrics *uint8
	SupportedFabrics    *uint8
	// Attestation is the attestation step's verdict.
	Attestation *AttestationData
	// Reconnect is the device's last network state the reconnect probe
	// read (reconnect_probe.go), nil when it read none.
	Reconnect *ReconnectState
}

// ReconnectState is what the last probe of step 18.1 could read of the
// device's network; a field the device left out is unset.
type ReconnectState struct {
	// Summary is the state in words, as the step's failure names it.
	Summary string
	// ThreadRole is ThreadNetworkDiagnostics RoutingRole, by name ("Leader",
	// "Router", …). "undefined" is a number without a name, "" no RoutingRole
	// at all.
	ThreadRole string
	// ThreadChannel is ThreadNetworkDiagnostics Channel.
	ThreadChannel *uint16
	// Connected is whether any of the root's NetworkCommissioning
	// Networks is connected.
	Connected *bool
	// RoutableAddresses counts the addresses of the device's operational
	// interfaces the operational connection can use (routable, not Thread
	// mesh-local — on Thread, an off-mesh-routable address);
	// MeshLocalAddresses counts the Thread mesh-local ones left out. Nil
	// when GeneralDiagnostics NetworkInterfaces was not read.
	RoutableAddresses  *int
	MeshLocalAddresses int
}

// AttestationData is the attestation step's verdict: the findings the
// policy judged, the validator's test-root and test-signer marks, whether
// the policy accepted, and the device's DAC and PAI (DER; certificates
// are public).
type AttestationData struct {
	Findings     []attestation.Finding
	TestPAA      bool
	TestCDSigner bool
	Accepted     bool
	DAC, PAI     []byte
}

// noteData edits the data of the step that runs.
func (f *flow) noteData(edit func(*StepData)) {
	f.evMu.Lock()
	defer f.evMu.Unlock()
	if f.ev == nil {
		f.ev = &StepData{}
	}
	edit(f.ev)
}

// takeData is the data gathered since the last take.
func (f *flow) takeData() *StepData {
	f.evMu.Lock()
	defer f.evMu.Unlock()
	ev := f.ev
	f.ev = nil
	return ev
}

// noteNetwork records a NetworkCommissioning response.
func (f *flow) noteNetwork(command datatype.CommandID, status netcomm.NetworkCommissioningStatusEnum, errorValue *int32, debug *string) {
	f.noteData(func(e *StepData) {
		e.NetworkCommand, e.NetworkingStatus, e.NetworkErrorValue = command, &status, errorValue
		e.NetworkDebugText = ""
		if debug != nil {
			e.NetworkDebugText = *debug
		}
	})
}

// noteScan records a ScanNetworks result.
func (f *flow) noteScan(status netcomm.NetworkCommissioningStatusEnum, results int, matched *bool) {
	f.noteData(func(e *StepData) { e.ScanStatus, e.ScanResults, e.ScanMatched = &status, &results, matched })
}

// noteScanDataset records a Thread scan's comparison with the dataset
// (datasetScan).
func (f *flow) noteScanDataset(c datasetScanComparison) {
	f.noteData(func(e *StepData) {
		e.DatasetChannel, e.ScanExtPANIDMatched, e.ScanChannels = c.datasetChannel, c.matched, c.channels
	})
}
