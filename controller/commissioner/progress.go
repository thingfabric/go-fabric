// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	threaddiag "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
)

// StepPhase is where a commissioning step stands in a [Step] report.
type StepPhase uint8

// The phases of a step. A step is reported Started, then exactly one of
// Succeeded, Failed or Skipped; the step [StepComplete] has
// [StepUncancelable] in between. The ends are matter.js's CommissioningStepResultCode
// Success / Failure / Skipped (packages/protocol/src/peer/
// ControllerCommissioningFlow.ts:179-184 at 2fc8945be); its Stop, which
// ends the flow early (:425-427), is reported Succeeded.
const (
	StepStarted StepPhase = iota + 1
	StepSucceeded
	StepFailed
	StepSkipped
	// StepUncancelable is the report of [StepComplete] that a cancel comes too
	// late from here on: the last thing before CommissioningComplete goes out,
	// once per commissioning, however often the command is retransmitted, and
	// this module's own. Whether the caller's ctx, or its
	// deadline, ended the commissioning is decided once, right before the
	// report. Either ctx had ended: the step fails with the cancel, this
	// report does not come and the command is not sent. Or the report comes
	// and the command follows, and a ctx that ends from then on, while the
	// report is on its way too, changes nothing. So a host that has canceled
	// learns from this report, and not from the order of its own calls, that
	// the cancel was too late. Beside the flow a session lost at that very
	// moment keeps the command from going out; the step fails then.
	//
	// It does not say that the device keeps the fabric: the step's end does,
	// or an [UnconfirmedError]. The command waits for the hook to
	// return while the device's fail-safe runs, and no cancel ends that wait,
	// nor does the controller's close, which ends the wait for the device's
	// answer that follows:
	// a hook that takes longer than what is left of the fail-safe costs the
	// commissioning.
	StepUncancelable
)

// String is the phase's name: started, succeeded, failed, skipped,
// uncancelable.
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
	case StepUncancelable:
		return "uncancelable"
	}
	return "unknown"
}

// Step is one report of commissioning progress ([Options].Progress).
//
// Number, Sub and Name are matter.js's CommissioningStep stepNumber,
// subStepNumber and name verbatim (ControllerCommissioningFlow.ts:200-215,
// the list :565-685 at 2fc8945be) — "GetInitialData" 0.1,
// "GeneralCommissioning.ArmFailsafe" 7.1, …, "Reconnect" 18.1 (which
// includes the operational CASE connection, step 19, :657),
// "GeneralCommissioning.Complete" 20.1,
// "OperationalCredentials.UpdateFabricLabel" 98.1 — the steps
// executeCommissioning runs and logs one by one (:411). matter.js names no
// step for what runs before the flow; the two reports of it are this
// module's own: [StepDiscovery] 2.1 (the controller's search for the
// device over DNS-SD or BLE) and [StepPASE] 2.2 (the PASE session over
// the commissioning channel), numbered after the "initial phase step 2"
// matter.js's #expireFailsafe names (:1138-1140): it finds the device and
// opens the PASE channel. Reports arrive in execution order, so 2.x precedes 0.1.
// matter.js names no step for what runs after the flow either; the
// module reports the node's start as [StepSubscribe] 21.1, its own
// number after the flow's 20.1 (the initial read and the default
// subscription, packages/node/src/behavior/system/commissioning/
// CommissioningClient.ts:357-375 at 2fc8945be), reported after the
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
	// report that ends a step of the flow; nil on a Started and an
	// Uncancelable report and for a step that gathered none.
	Data *StepData
}

// The names of the two steps before the flow and the one after it, this
// module's (see [Step]).
const (
	StepDiscovery = "Discovery"
	StepPASE      = "PASE"
	StepSubscribe = "Subscribe"
)

// StepComplete is the name of the flow's step that sends CommissioningComplete,
// matter.js's (see [Step]): the one that reports [StepUncancelable].
const StepComplete = "GeneralCommissioning.Complete"

// StepID is what identifies a step: the Number, Sub and Name of its reports,
// and the name of its span in a trace.
type StepID struct {
	Number uint8
	Sub    uint8
	Name   string
}

// The steps outside the flow (see [Step]). Who runs one reports it: the search
// for the device precedes [Commissioner.Commission], the node's start follows
// it.
var (
	DiscoveryStep = StepID{2, 1, StepDiscovery}
	PASEStep      = StepID{2, 2, StepPASE}
	SubscribeStep = StepID{21, 1, StepSubscribe}
)

// CompleteStep is the step [StepComplete]. The flow reports it, and who sends
// CommissioningComplete without the flow (client.Registry.CompleteCommissioning,
// client.Registry.ResumeCommissioning).
var CompleteStep = StepID{20, 1, StepComplete}

// Report reports the step through progress; a nil progress reports nothing.
// progress gets ctx, the context of the caller's operation, without its
// cancellation.
func (id StepID) Report(ctx context.Context, progress func(context.Context, Step), phase StepPhase, err error) {
	id.report(ctx, progress, phase, err, nil)
}

// report is [StepID.Report] with the data the step gathered.
func (id StepID) report(ctx context.Context, progress func(context.Context, Step), phase StepPhase, err error, data *StepData) {
	if progress != nil {
		progress(context.WithoutCancel(ctx), Step{Number: id.Number, Sub: id.Sub, Name: id.Name, Phase: phase, Err: err, Data: data})
	}
}

// StepData is what a step's responses said beside its error: the
// codes a device answered that the step's error keeps only as text, as
// matter.js's errors do (WifiNetworkSetupFailedError carries the debug
// text, not the networkingStatus; ControllerCommissioningFlow.ts:1803-1806
// at 2fc8945be). It is the typed sub-status chip's CompletionStatus
// carries (src/controller/CommissioningDelegate.h:185-206 at 043d5633).
// A [Step] report that ends a step carries the data the step
// gathered, nil when it gathered none; the controller's diagnostic report
// reads it (diagreport.StepData).
type StepData struct {
	// NetworkingStatus is a NetworkCommissioning response's, nil when the
	// step got none; NetworkCommand (AddOrUpdateWiFiNetwork,
	// AddOrUpdateThreadNetwork or ConnectNetwork) is the command it
	// answers, NetworkErrorValue and NetworkDebugText what else it said. The
	// text's length is the device's, bounded by the message and not by the
	// model.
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
// device's network; a field the device left out is unset. Its String is the
// state in words, as the step's failure names it.
type ReconnectState struct {
	// NetworkingStatus and ConnectError are the root's NetworkCommissioning
	// LastNetworkingStatus and LastConnectErrorValue; Connected is whether
	// any of its Networks is connected.
	NetworkingStatus *netcomm.NetworkCommissioningStatusEnum
	ConnectError     *int32
	Connected        *bool
	// ThreadRole, NetworkName and ThreadChannel are ThreadNetworkDiagnostics
	// RoutingRole, NetworkName and Channel.
	ThreadRole    *threaddiag.RoutingRoleEnum
	NetworkName   *string
	ThreadChannel *uint16
	// Interfaces is what GeneralDiagnostics NetworkInterfaces says, nil when
	// it was not read.
	Interfaces *ReconnectInterfaces
}

// ReconnectInterfaces are the addresses of the device's operational
// interfaces, by their use to the operational connection.
type ReconnectInterfaces struct {
	// Routable are the ones the connection can use: routable, and not Thread
	// mesh-local — on Thread, off-mesh-routable.
	Routable []netip.Addr
	// MeshLocal counts the Thread mesh-local ones left out.
	MeshLocal int
}

// ThreadRoleName is the ThreadRole's name in the schema ("Leader", "Router",
// …): "undefined" for a number without a name, "" for no role.
func (s ReconnectState) ThreadRoleName() string {
	if s.ThreadRole == nil {
		return ""
	}
	return enumName(threaddiag.RoutingRoleEnumDef, uint64(*s.ThreadRole))
}

// networkingStatusName is the NetworkingStatus's name in the schema; "" for
// none.
func (s ReconnectState) networkingStatusName() string {
	if s.NetworkingStatus == nil {
		return ""
	}
	return enumName(netcomm.NetworkCommissioningStatusEnumDef, uint64(*s.NetworkingStatus))
}

// String is the state in words, e.g. "the device reports Thread
// role=Unassigned, last networking status=NetworkNotFound". The network id (an
// SSID or an extended PAN id) is not part of it.
func (s ReconnectState) String() string {
	var parts []string
	if s.ThreadRole != nil {
		t := "Thread role=" + s.ThreadRoleName()
		if s.NetworkName != nil && *s.NetworkName != "" {
			t += fmt.Sprintf(" on %q", *s.NetworkName)
		}
		if s.ThreadChannel != nil {
			t += fmt.Sprintf(" channel %d", *s.ThreadChannel)
		}
		parts = append(parts, t)
	}
	if s.NetworkingStatus != nil {
		t := "last networking status=" + s.networkingStatusName()
		if s.ConnectError != nil {
			t += fmt.Sprintf(" (error %d)", *s.ConnectError)
		}
		parts = append(parts, t)
	}
	if s.Connected != nil {
		parts = append(parts, fmt.Sprintf("network connected=%t", *s.Connected))
	}
	if s.Interfaces != nil {
		parts = append(parts, s.Interfaces.words()...)
	}
	if len(parts) == 0 {
		return "the device reports no network state"
	}
	return "the device reports " + strings.Join(parts, ", ")
}

func (i ReconnectInterfaces) words() []string {
	words := []string{"no routable address"}
	if len(i.Routable) > 0 {
		words[0] = "addresses " + addrList(i.Routable) + "; not reachable at them"
	}
	switch i.MeshLocal {
	case 0:
	case 1:
		words = append(words, "1 mesh-local address omitted")
	default:
		words = append(words, fmt.Sprintf("%d mesh-local addresses omitted", i.MeshLocal))
	}
	return words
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
