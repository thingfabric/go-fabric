// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

// The command codes of the device side
// (notes/reads/2026-12-14-fact-composition-command-report.md §B.4 and
// §E): who refused or failed an Invoke or a Write — Matter (access,
// path, timed, validation, the interaction), the device's own logic, the
// host — or whether the host accepted it and the device did not follow.
const (
	CodeACLDenied                Code = "acl-denied"
	CodeTimedRequired            Code = "timed-required"
	CodeTimedMismatch            Code = "timed-mismatch"
	CodeTimedExpired             Code = "timed-expired"
	CodePathUnknown              Code = "path-unknown"
	CodeNotWritable              Code = "not-writable"
	CodePayloadInvalid           Code = "payload-invalid"
	CodeConstraintRefused        Code = "constraint-refused"
	CodeDataVersionMismatch      Code = "data-version-mismatch"
	CodeWriteBusy                Code = "write-busy"
	CodeServerRefused            Code = "server-refused"
	CodeNoAccessingFabric        Code = "no-accessing-fabric"
	CodeTransportUnsupported     Code = "transport-unsupported"
	CodeInteractionBusy          Code = "interaction-busy"
	CodeHostRefused              Code = "host-refused"
	CodeHostError                Code = "host-error"
	CodeHostSlow                 Code = "host-slow"
	CodeAcceptedNotApplied       Code = "accepted-not-applied"
	CodeAcceptedThenReverted     Code = "accepted-then-reverted"
	CodeRequestNotReceived       Code = "request-not-received"
	CodeDeviceUnreachableCommand Code = "device-unreachable-command"
)

// The command report's guided steps.
var (
	hintCheckACL          = StepHint{"check-acl", "The controller's fabric holds no privilege for this endpoint or cluster: check its access control entries (the reachability report lists who wrote them)."}
	hintRestrictedARL     = StepHint{"access-restricted", "The access is restricted by the device's access restriction list for this fabric (ACCESS_RESTRICTED)."}
	hintControllerDefect  = StepHint{"controller-defect", "The controller sent a request this device must refuse: restart the controller; if it repeats, report it to the ecosystem."}
	hintTimedLatency      = StepHint{"timed-latency", "The timed action came after its window: the controller sent it late or the network between it and this device is slow; the report shows by how much."}
	hintStaleController   = StepHint{"stale-controller", "Restart the controller; if the element should exist, check the host's mapping of the device."}
	hintValueRange        = StepHint{"value-range", "The value is outside the range the device declares; if the range is wrong, check the host's mapping of the device."}
	hintTransient         = StepHint{"transient", "Nothing to do once; if it repeats, likely two controllers write the same attribute."}
	hintNoFabric          = StepHint{"no-fabric", "The controller sent a fabric-scoped request on a session without a fabric (before AddNOC, over PASE): an ordering defect of the controller."}
	hintLargeMessage      = StepHint{"large-message", "The command needs a session that carries large messages (TCP); the controller sent it on one that does not."}
	hintSessionBusy       = StepHint{"session-busy", "Nothing to do once; if it repeats, the controller sends more batched or chunked requests on one session at once than this device takes."}
	hintDeviceLogic       = StepHint{"device-logic", "The device's own logic refused the request in its current state: the status names why."}
	hintHostRepository    = StepHint{"host-repository", "The host refused or failed the request: its section of this report says why; the host's repository is where it belongs."}
	hintHostSlow          = StepHint{"host-slow", "The host answered after the controller likely gave up waiting: the controller reported a timeout although the action may have happened. Make the host answer within the budget the report shows."}
	hintDeviceDidNotAct   = StepHint{"device-did-not-act", "The host accepted the request, but the device's state did not change: a controller's view may flip back. Check that the host passes the request to the device."}
	hintDeviceOverridden  = StepHint{"device-overridden", "The device took the new state and went back: it refused or was overridden (a local control, an automation); the host's section may say why."}
	hintRequestNeverCame  = StepHint{"request-never-came", "No request for this device arrived in that time: it never reached this device; see the reachability report of the controller's fabric."}
	hintBridgedDeviceDown = StepHint{"bridged-device-down", "The bridged device is unreachable: check it and the host's link to it."}
)

// commandLikely are the command verdicts stated as likely: what the
// controller did with a late answer, and why no request came, are not
// visible to the device (fact note §E.2, §E.3).
var commandLikely = map[Code]bool{CodeHostSlow: true, CodeRequestNotReceived: true}

// commandCatalogue holds the command codes' responsibility, sentence and
// steps; [Describe] reads it after the other catalogues.
var commandCatalogue = map[Code]entry{
	CodeACLDenied: {
		responsibility: ResponsibilityUser, shared: ResponsibilityOpen,
		summary: "The access check refused the controller's request.",
		steps:   []StepHint{hintCheckACL},
	},
	CodeTimedRequired: {
		responsibility: ResponsibilityOpen, summary: "The request needs a timed interaction and came without one.",
		steps: []StepHint{hintControllerDefect},
	},
	CodeTimedMismatch: {
		responsibility: ResponsibilityOpen, summary: "The request's timed flag did not match the Timed Request before it.",
		steps: []StepHint{hintControllerDefect},
	},
	CodeTimedExpired: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityOpen,
		summary: "The timed action arrived after the window its Timed Request opened.",
		steps:   []StepHint{hintTimedLatency},
	},
	CodePathUnknown: {
		responsibility: ResponsibilityOpen, summary: "The request names an endpoint, cluster, command or attribute this device does not serve.",
		steps: []StepHint{hintStaleController},
	},
	CodeNotWritable: {
		responsibility: ResponsibilityOpen, summary: "The request writes an attribute that is not writable.",
		steps: []StepHint{hintControllerDefect},
	},
	CodePayloadInvalid: {
		responsibility: ResponsibilityOpen, summary: "The request's payload does not decode as the command or attribute defines it.",
		steps: []StepHint{hintControllerDefect},
	},
	CodeConstraintRefused: {
		responsibility: ResponsibilityUser, shared: ResponsibilityHost,
		summary: "A value of the request is outside what the device declares (CONSTRAINT_ERROR).",
		steps:   []StepHint{hintValueRange},
	},
	CodeDataVersionMismatch: {
		responsibility: ResponsibilityNone, summary: "The write named a DataVersion the attribute no longer has.",
		steps: []StepHint{hintTransient},
	},
	CodeWriteBusy: {
		responsibility: ResponsibilityNone, summary: "Another write held the attribute (BUSY).",
		steps: []StepHint{hintTransient},
	},
	CodeNoAccessingFabric: {
		responsibility: ResponsibilityOpen, summary: "The request names a fabric-scoped element on a session without an accessing fabric (UNSUPPORTED_ACCESS).",
		steps: []StepHint{hintNoFabric},
	},
	CodeTransportUnsupported: {
		responsibility: ResponsibilityOpen, summary: "The command needs a transport for large messages, and the session has none (INVALID_TRANSPORT_TYPE).",
		steps: []StepHint{hintLargeMessage},
	},
	CodeInteractionBusy: {
		responsibility: ResponsibilityNone, summary: "The session already held as many batched or chunked interactions as this device serves at once (BUSY).",
		steps: []StepHint{hintSessionBusy},
	},
	CodeServerRefused: {
		responsibility: ResponsibilityOpen, summary: "The device's cluster logic refused the request with a status of its own.",
		steps: []StepHint{hintDeviceLogic},
	},
	CodeHostRefused: {
		responsibility: ResponsibilityHost, summary: "The host refused the request with a status it chose.",
		steps: []StepHint{hintHostRepository},
	},
	CodeHostError: {
		responsibility: ResponsibilityHost, summary: "The host failed the request with an error of no status (answered FAILURE).",
		steps: []StepHint{hintHostRepository},
	},
	CodeHostSlow: {
		responsibility: ResponsibilityHost,
		summary:        "Likely: the host answered after the controller stopped waiting, so the controller reported a timeout.",
		steps:          []StepHint{hintHostSlow},
	},
	CodeAcceptedNotApplied: {
		responsibility: ResponsibilityHost, shared: ResponsibilityDevice,
		summary: "The request was accepted, and the target attribute did not change within the window.",
		steps:   []StepHint{hintDeviceDidNotAct},
	},
	CodeAcceptedThenReverted: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityHost,
		summary: "The request was accepted; the target attribute changed and came back within the window.",
		steps:   []StepHint{hintDeviceOverridden},
	},
	CodeRequestNotReceived: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Likely: no request for this endpoint arrived in the window asked about; it did not reach this device.",
		steps:          []StepHint{hintRequestNeverCame},
	},
	CodeDeviceUnreachableCommand: {
		responsibility: ResponsibilityDevice, summary: "The request came while the bridged device was unreachable.",
		steps: []StepHint{hintBridgedDeviceDown},
	},
}

// CommandCodes are the codes the command classifier returns.
func CommandCodes() []Code {
	return []Code{
		CodeACLDenied, CodeTimedRequired, CodeTimedMismatch, CodeTimedExpired, CodePathUnknown, CodeNotWritable,
		CodePayloadInvalid, CodeConstraintRefused, CodeDataVersionMismatch, CodeWriteBusy, CodeNoAccessingFabric,
		CodeTransportUnsupported, CodeInteractionBusy, CodeServerRefused,
		CodeHostRefused, CodeHostError, CodeHostSlow, CodeAcceptedNotApplied, CodeAcceptedThenReverted,
		CodeRequestNotReceived, CodeDeviceUnreachableCommand,
	}
}
