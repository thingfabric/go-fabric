// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "slices"

// Code is a diagnosis: why an operation failed, stable across releases
// so a user interface translates by it. Codes are unique across kinds.
type Code string

// The pairing codes of the controller, and [CodeCancelled],
// [CodeInternal] and [CodeHostNoIPv6], which every kind uses. The
// network codes serve the device side too.
const (
	CodeDeviceNotFound           Code = "device-not-found"
	CodePASERefused              Code = "pase-refused"
	CodePASENoResponse           Code = "pase-no-response"
	CodeWindowClosed             Code = "window-closed"
	CodePasscodeMismatch         Code = "passcode-mismatch" //nolint:gosec // G101: a diagnosis code's name, no credential
	CodeDeviceBusy               Code = "device-busy"
	CodeAttestationTestDevice    Code = "attestation-test-device"
	CodeAttestationUntrusted     Code = "attestation-untrusted"
	CodeAttestationRevoked       Code = "attestation-revoked"
	CodeAttestationInvalid       Code = "attestation-invalid"
	CodeAttestationUnverifiable  Code = "attestation-unverifiable"
	CodeNetworkAuthFailed        Code = "network-auth-failed"
	CodeNetworkNotFound          Code = "network-not-found"
	CodeNetworkUnsupported       Code = "network-unsupported"
	CodeNetworkIPFailed          Code = "network-ip-failed"
	CodeNetworkConnectFailed     Code = "network-connect-failed"
	CodeOperationalNotDiscovered Code = "operational-not-discovered"
	CodeOperationalNoResponse    Code = "operational-no-response"
	CodeThreadIsolatedPartition  Code = "thread-isolated-partition"
	CodeFailsafeExpired          Code = "failsafe-expired"
	CodeCommissioningTimeout     Code = "commissioning-timeout"
	CodeFabricTableFull          Code = "fabric-table-full"
	CodeAlreadyOnThisFabric      Code = "already-on-this-fabric"
	CodeTermsRequired            Code = "terms-required"
	CodeHostNoIPv6               Code = "host-no-ipv6"
	CodeHostNoBLE                Code = "host-no-ble"
	CodeCancelled                Code = "cancelled"
	CodeInternal                 Code = "internal"
)

// The pairing codes of the device side (the commissionee): the matrix of
// [classifyCommissionee]. The network codes, [CodeCancelled] and
// [CodeInternal] are shared with the controller.
const (
	CodeControllerNeverConnected          Code = "controller-never-connected"
	CodeBLETransportFailed                Code = "ble-transport-failed"
	CodePASEAbandoned                     Code = "pase-abandoned"
	CodePasscodeAttempts                  Code = "passcode-attempts" //nolint:gosec // G101: a diagnosis code's name, no credential
	CodeWindowClosedAfterFailures         Code = "window-closed-after-failures"
	CodeControllerStoppedEarly            Code = "controller-stopped-early"
	CodeControllerStoppedAfterAttestation Code = "controller-stopped-after-attestation"
	CodeControllerStoppedBeforeNOC        Code = "controller-stopped-before-noc"
	CodeNOCRejected                       Code = "noc-rejected"
	CodeControllerNeverOperational        Code = "controller-never-operational"
	CodeNetworkProvisioningAbandoned      Code = "network-provisioning-abandoned"
	CodeCommissioningCompleteMissing      Code = "commissioning-complete-missing"
)

// Responsibility is who acts on a diagnosis. A user interface groups by
// it.
type Responsibility string

// The responsibilities.
const (
	// ResponsibilityUser: the person pairing (a code, a window, a
	// setting).
	ResponsibilityUser Responsibility = "user"
	// ResponsibilityEnvironment: the network or the host.
	ResponsibilityEnvironment Responsibility = "environment"
	// ResponsibilityDevice: the device being paired.
	ResponsibilityDevice Responsibility = "device"
	// ResponsibilityVendor: the device's manufacturer.
	ResponsibilityVendor Responsibility = "vendor"
	// ResponsibilityModule: this software; the report belongs in an issue.
	ResponsibilityModule Responsibility = "module"
	// ResponsibilityOpen: the signal does not say.
	ResponsibilityOpen Responsibility = "open"
	// ResponsibilityNone: nothing to act on (a cancel).
	ResponsibilityNone Responsibility = "none"
	// ResponsibilityHost: the host application that embeds this module —
	// its device mapping, its answers to commands and writes; its
	// repository is where the report belongs.
	ResponsibilityHost Responsibility = "host"
)

// StepHint is one guided step of a diagnosis: a stable ID a user
// interface translates by, and the English default text.
type StepHint struct {
	ID   string `json:"id" public:"keep"`
	Text string `json:"text" public:"text"`
}

// Diagnosis is what [Classify] reads from a report. The zero value is a
// successful attempt's.
type Diagnosis struct {
	Code Code `json:"code,omitempty" public:"keep"`
	// Responsibility is who acts first; Shared, when set, who shares it
	// (several codes name two).
	Responsibility Responsibility `json:"responsibility,omitempty" public:"keep"`
	Shared         Responsibility `json:"shared,omitempty" public:"keep"`
	// Summary is the English default sentence of Code.
	Summary string `json:"summary,omitempty" public:"text"`
	// Steps are the guided steps, in the order to try them.
	Steps []StepHint `json:"steps,omitempty"`
	// Evidence are the observations the diagnosis rests on, as sentences.
	Evidence []string `json:"evidence,omitempty" public:"text"`
	// Likely marks a verdict that rests on a correlation the signal does
	// not prove: the report states it as likely, never as certain, and
	// its evidence names what it cannot tell apart.
	Likely bool `json:"likely,omitempty"`
}

// entry is one row of the catalogue.
type entry struct {
	responsibility, shared Responsibility
	summary                string
	steps                  []StepHint
}

// The guided steps, by ID.
var (
	hintCommissioningMode = StepHint{"commissioning-mode", "Put the device into pairing mode (see its manual), or factory-reset it if it was paired before."}
	hintSameNetwork       = StepHint{"same-network", "Keep the device and this host on the same network segment (no guest network, no separating VLAN)."}
	hintIPv6Multicast     = StepHint{"ipv6-multicast", "Make sure IPv6 and multicast (mDNS) pass between the host and the device; some routers and access points filter them."}
	hintBLERange          = StepHint{"ble-range", "Bring the device within Bluetooth range of the host's adapter."}
	hintReopenWindow      = StepHint{"reopen-window", "Open the device's pairing window again, then retry."}
	hintOtherAttempt      = StepHint{"other-attempt", "Make sure no other app or controller is pairing the device at the same time."}
	hintWindowOpen        = StepHint{"window-open", "Check that the pairing window is open: on the device, or in the app of the ecosystem it is already paired with (\"share device\" / \"pairing mode\")."}
	hintReachability      = StepHint{"reachability", "Check that the device is reachable from this host (same network, IPv6)."}
	hintRescanCode        = StepHint{"rescan-code", "Scan or type the setup code again; check that it is the code of this device."}
	hintRightDevice       = StepHint{"right-device", "Make sure no other device is in pairing mode nearby: the attempt may have reached a different one."}
	hintCloseOtherAdmin   = StepHint{"close-other-admin", "Another ecosystem is configuring the device: finish or cancel that, wait a minute, then retry."}
	hintAllowUncertified  = StepHint{"allow-uncertified", "This is a development or test device: allow uncertified devices in the settings to pair it."}
	hintTrustStore        = StepHint{"trust-store", "The device's attestation root is not trusted: check the trust store / DCL settings, or ask the manufacturer."}
	hintManufacturer      = StepHint{"manufacturer", "Contact the device's manufacturer: its certificates are not acceptable. Do not bypass this check."}
	hintCounterfeit       = StepHint{"counterfeit", "The device's attestation does not verify; it may be faulty or counterfeit. Do not bypass this check."}
	hintInternet          = StepHint{"internet", "Check the host's internet connection: the attestation check needs the Distributed Compliance Ledger."}
	hintHostClock         = StepHint{"host-clock", "Check the host's date and time."}
	hintWiFiPassword      = StepHint{"wifi-password", "Check the Wi-Fi password (or the Thread dataset)."}
	hintWiFiSSID          = StepHint{"wifi-ssid", "Check the network name; most devices join 2.4 GHz networks only."}
	hintWiFiRange         = StepHint{"wifi-range", "Move the device closer to the access point or border router."}
	hintSecurityMode      = StepHint{"security-mode", "Use a security mode the device supports (WPA2-Personal is the common one) and check the regulatory country setting."}
	hintDHCP              = StepHint{"dhcp", "Check that the network hands out addresses (DHCP / IPv6 SLAAC)."}
	hintRestartDeviceAP   = StepHint{"restart-device-ap", "Restart the device and the access point, then retry."}
	hintMDNS              = StepHint{"mdns", "Check that mDNS passes between the device's network and the host; for Thread, check the border router."}
	hintThreadDataset     = StepHint{"thread-dataset", "The Thread dataset handed to the device does not match the border routers' active dataset (channel, active timestamp, network key): the device formed a network of its own."}
	hintCompareDataset    = StepHint{"compare-dataset", "Compare the dataset this controller holds with the border router's active dataset, take the border router's current one, then pair again."}
	hintIPv6Routing       = StepHint{"ipv6-routing", "Check IPv6 routing between the host and the device's network (for Thread: the border router's route)."}
	hintRestartDevice     = StepHint{"restart-device", "Restart the device, keep it close, and pair again."}
	hintRetry             = StepHint{"retry", "Retry the pairing; restart the device first if it is still in a half-finished state."}
	hintRemoveFabric      = StepHint{"remove-fabric", "The device is paired with as many ecosystems as it supports: remove it from one of them, then retry."}
	hintAlreadyPaired     = StepHint{"already-paired", "The device is already paired with this controller; nothing to do."}
	hintAcceptTerms       = StepHint{"accept-terms", "Read and accept the device's terms and conditions, then pair again."}
	hintHostIPv6          = StepHint{"host-ipv6", "Enable IPv6 on a network interface of this host that reaches the device."}
	hintHostBLE           = StepHint{"host-ble", "This code pairs over Bluetooth only: configure a Bluetooth adapter for the host."}
	hintReportIssue       = StepHint{"report-issue", "Download the report and open an issue with it."}

	// The device side's steps.
	hintControllerRange     = StepHint{"controller-range", "Keep the phone or hub that pairs within Bluetooth range of this device, and retry."}
	hintStartPairing        = StepHint{"start-pairing", "Start the pairing in the ecosystem's app (\"add device\") while the pairing window is open, and scan this device's code."}
	hintControllerNetwork   = StepHint{"controller-network", "Make sure the phone or hub is on the same network as this device, with IPv6 and mDNS passing."}
	hintCheckCode           = StepHint{"check-code", "Check that the code the app scanned or typed is this device's setup code."}
	hintRetryPairing        = StepHint{"retry-pairing", "Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point."}
	hintReopenOwnWindow     = StepHint{"reopen-own-window", "Open the pairing window again, then retry."}
	hintControllerLog       = StepHint{"controller-log", "Check the ecosystem app's message or log: the controller stopped, and the device cannot see why."}
	hintControllerAllowTest = StepHint{"controller-allow-uncertified", "If this is a development or test device, allow uncertified devices in the ecosystem's app (where it offers that), then pair again."}
	hintEcosystemCA         = StepHint{"ecosystem-ca", "The controller stopped before issuing the device its certificate: check the ecosystem's account and hub, then retry."}
	hintNOCStatus           = StepHint{"noc-status", "The device refused the certificate the controller sent; the status says why (a full fabric table: remove the device from an ecosystem first)."}
	hintOperationalReach    = StepHint{"operational-reach", "Check that the controller reaches the device on its operational network (same network, IPv6 routing, mDNS)."}
	hintNetworkCredentials  = StepHint{"network-credentials", "The controller stored the network but did not ask the device to join it: check the network settings in the ecosystem's app, then retry."}
	hintCompleteMissing     = StepHint{"complete-missing", "The controller reached the device operationally but did not finish: retry the pairing; if it repeats, report it with the ecosystem's log."}
)

// catalogue holds the code's responsibility, sentence and steps.
var catalogue = map[Code]entry{
	CodeDeviceNotFound: {
		ResponsibilityEnvironment, ResponsibilityUser, "No device answered the search for this code.",
		[]StepHint{hintCommissioningMode, hintSameNetwork, hintIPv6Multicast, hintBLERange},
	},
	CodePASERefused: {
		ResponsibilityUser, "", "The device refused to start pairing: its pairing window is closed, or another attempt just failed.",
		[]StepHint{hintReopenWindow, hintOtherAttempt},
	},
	CodePASENoResponse: {
		ResponsibilityEnvironment, ResponsibilityUser, "The device was found but did not answer the pairing request.",
		[]StepHint{hintWindowOpen, hintOtherAttempt, hintReachability},
	},
	CodeWindowClosed: {
		ResponsibilityUser, "", "The device is not in pairing mode.",
		[]StepHint{hintWindowOpen},
	},
	CodePasscodeMismatch: {
		ResponsibilityUser, "", "The device refused the setup code: it is another device's, or was mistyped.",
		[]StepHint{hintRescanCode, hintRightDevice},
	},
	CodeDeviceBusy: {
		ResponsibilityUser, ResponsibilityDevice, "The device is busy with another administrator.",
		[]StepHint{hintCloseOtherAdmin},
	},
	CodeAttestationTestDevice: {
		ResponsibilityUser, "", "The device is a development or test device, which is not accepted by default.",
		[]StepHint{hintAllowUncertified},
	},
	CodeAttestationUntrusted: {
		ResponsibilityUser, ResponsibilityVendor, "The device's certificates are not trusted by this controller.",
		[]StepHint{hintTrustStore},
	},
	CodeAttestationRevoked: {
		ResponsibilityDevice, ResponsibilityVendor, "The device's certificate has been revoked.",
		[]StepHint{hintManufacturer},
	},
	CodeAttestationInvalid: {
		ResponsibilityDevice, "", "The device's attestation is invalid.",
		[]StepHint{hintCounterfeit, hintManufacturer},
	},
	CodeAttestationUnverifiable: {
		ResponsibilityEnvironment, "", "The device's attestation could not be verified right now.",
		[]StepHint{hintInternet, hintHostClock},
	},
	CodeNetworkAuthFailed: {
		ResponsibilityUser, "", "The device could not authenticate to the network.",
		[]StepHint{hintWiFiPassword},
	},
	CodeNetworkNotFound: {
		ResponsibilityUser, ResponsibilityEnvironment, "The device did not find the network.",
		[]StepHint{hintWiFiSSID, hintWiFiRange},
	},
	CodeNetworkUnsupported: {
		ResponsibilityEnvironment, "", "The device does not support the network's security or regulatory settings.",
		[]StepHint{hintSecurityMode},
	},
	CodeNetworkIPFailed: {
		ResponsibilityEnvironment, "", "The device joined the network but got no IP address.",
		[]StepHint{hintDHCP},
	},
	CodeNetworkConnectFailed: {
		ResponsibilityOpen, "", "The device could not connect to the network.",
		[]StepHint{hintRestartDeviceAP, hintWiFiRange},
	},
	CodeOperationalNotDiscovered: {
		ResponsibilityEnvironment, "", "After joining the network the device could not be found on it.",
		[]StepHint{hintMDNS, hintSameNetwork},
	},
	CodeOperationalNoResponse: {
		ResponsibilityEnvironment, "", "The device was found on its network but did not answer the secure connection.",
		[]StepHint{hintIPv6Routing},
	},
	CodeThreadIsolatedPartition: {
		ResponsibilityEnvironment, ResponsibilityUser, "The device joined no border router's Thread network: it leads a partition of its own, likely from a stale dataset.",
		[]StepHint{hintThreadDataset, hintCompareDataset},
	},
	CodeFailsafeExpired: {
		ResponsibilityDevice, ResponsibilityEnvironment, "The device gave up the pairing (its fail-safe expired) before it was finished.",
		[]StepHint{hintRestartDevice},
	},
	CodeCommissioningTimeout: {
		ResponsibilityEnvironment, "", "The pairing did not finish in time.",
		[]StepHint{hintRetry},
	},
	CodeFabricTableFull: {
		ResponsibilityUser, "", "The device cannot join another ecosystem.",
		[]StepHint{hintRemoveFabric},
	},
	CodeAlreadyOnThisFabric: {
		ResponsibilityUser, "", "The device is already paired with this controller.",
		[]StepHint{hintAlreadyPaired},
	},
	CodeTermsRequired: {
		ResponsibilityUser, "", "The device requires its terms and conditions to be accepted.",
		[]StepHint{hintAcceptTerms},
	},
	CodeHostNoIPv6: {
		ResponsibilityEnvironment, "", "This host has no network interface with IPv6 and multicast.",
		[]StepHint{hintHostIPv6},
	},
	CodeHostNoBLE: {
		ResponsibilityEnvironment, "", "This code pairs over Bluetooth, and the host has no Bluetooth adapter configured.",
		[]StepHint{hintHostBLE},
	},
	CodeCancelled: {ResponsibilityNone, "", "The pairing was cancelled.", nil},
	CodeControllerNeverConnected: {
		ResponsibilityUser, ResponsibilityEnvironment, "No controller connected while the pairing window was open.",
		[]StepHint{hintStartPairing, hintControllerNetwork, hintControllerRange},
	},
	CodeBLETransportFailed: {
		ResponsibilityEnvironment, "", "The Bluetooth connection to the controller failed during pairing.",
		[]StepHint{hintControllerRange, hintRetryPairing},
	},
	CodePASEAbandoned: {
		ResponsibilityOpen, "", "A controller started pairing and stopped before the setup code was checked.",
		[]StepHint{hintRetryPairing, hintControllerNetwork},
	},
	CodePasscodeAttempts: {
		ResponsibilityUser, "", "The controller's setup code did not match this device.",
		[]StepHint{hintCheckCode},
	},
	CodeWindowClosedAfterFailures: {
		ResponsibilityUser, "", "The pairing window closed after too many failed attempts.",
		[]StepHint{hintCheckCode, hintReopenOwnWindow},
	},
	CodeControllerStoppedEarly: {
		ResponsibilityOpen, "", "The controller stopped pairing before it checked the device's attestation.",
		[]StepHint{hintControllerLog, hintRetryPairing},
	},
	CodeControllerStoppedAfterAttestation: {
		ResponsibilityOpen, "", "The controller stopped after reading the device's attestation. A controller that does not accept a device's certificates stops here; chip's commissioner, when it has an attestation delegate, asks the user first (CHIPDeviceController.cpp:1652-1657, :1814-1829). The device cannot see the controller's reason.",
		[]StepHint{hintControllerLog},
	},
	CodeControllerStoppedBeforeNOC: {
		ResponsibilityOpen, "", "The controller stopped before it sent the device its operational certificate.",
		[]StepHint{hintEcosystemCA, hintRetryPairing},
	},
	CodeNOCRejected: {
		ResponsibilityDevice, ResponsibilityUser, "The device refused the operational certificate the controller sent.",
		[]StepHint{hintNOCStatus},
	},
	CodeControllerNeverOperational: {
		ResponsibilityEnvironment, "", "The device was given its certificate, but the controller never connected to it on its operational network.",
		[]StepHint{hintOperationalReach, hintRetryPairing},
	},
	CodeNetworkProvisioningAbandoned: {
		ResponsibilityOpen, "", "The controller stored the network but never asked the device to join it.",
		[]StepHint{hintNetworkCredentials},
	},
	CodeCommissioningCompleteMissing: {
		ResponsibilityOpen, "", "The controller connected to the device operationally but did not complete the pairing.",
		[]StepHint{hintCompleteMissing},
	},
	CodeInternal: {
		ResponsibilityModule, "", "The pairing failed for a reason this software does not classify.",
		[]StepHint{hintReportIssue},
	},
}

// Codes are the codes [Classify] returns for reports of k, in catalogue
// order — for a pairing the controller's, then the device side's; for a
// reachability report the device side's, then the controller's, then the
// shared ones; none for a kind without a classifier.
func Codes(k Kind) []Code {
	switch k {
	case KindReachability:
		return reachabilityCodes()
	case KindComposition:
		return CompositionCodes()
	case KindCommand:
		return CommandCodes()
	case KindOTA:
		return OTACodes()
	case KindCamera:
		return CameraCodes()
	case KindStartup:
		return slices.Concat(StartupCodes(), StartupFindingCodes())
	case KindPairing:
	default:
		return nil
	}
	return []Code{
		CodeDeviceNotFound, CodePASERefused, CodePASENoResponse, CodeWindowClosed, CodePasscodeMismatch,
		CodeDeviceBusy, CodeAttestationTestDevice, CodeAttestationUntrusted, CodeAttestationRevoked,
		CodeAttestationInvalid, CodeAttestationUnverifiable, CodeNetworkAuthFailed, CodeNetworkNotFound,
		CodeNetworkUnsupported, CodeNetworkIPFailed, CodeNetworkConnectFailed, CodeOperationalNotDiscovered,
		CodeOperationalNoResponse, CodeThreadIsolatedPartition, CodeFailsafeExpired, CodeCommissioningTimeout, CodeFabricTableFull,
		CodeAlreadyOnThisFabric, CodeTermsRequired, CodeHostNoIPv6, CodeHostNoBLE, CodeCancelled, CodeInternal,
		CodeControllerNeverConnected, CodeBLETransportFailed, CodePASEAbandoned, CodePasscodeAttempts,
		CodeWindowClosedAfterFailures, CodeControllerStoppedEarly, CodeControllerStoppedAfterAttestation,
		CodeControllerStoppedBeforeNOC, CodeNOCRejected, CodeControllerNeverOperational,
		CodeNetworkProvisioningAbandoned, CodeCommissioningCompleteMissing,
	}
}

// Describe is c's diagnosis without evidence: its responsibility, its
// English sentence and its steps. An unknown code is [CodeInternal]'s.
func Describe(c Code) Diagnosis {
	e, ok := catalogue[c]
	if !ok {
		e, ok = reachCatalogue[c]
	}
	if !ok {
		e, ok = compCatalogue[c]
	}
	if !ok {
		e, ok = commandCatalogue[c]
	}
	if !ok {
		e, ok = otaCatalogue[c]
	}
	if !ok {
		e, ok = cameraCatalogue[c]
	}
	if !ok {
		e, ok = startupCatalogue[c]
	}
	if !ok {
		c, e = CodeInternal, catalogue[CodeInternal]
	}
	return Diagnosis{
		Code: c, Responsibility: e.responsibility, Shared: e.shared, Summary: e.summary,
		Steps: append([]StepHint(nil), e.steps...), Likely: likelyCodes[c] || compLikely[c] || commandLikely[c] || otaLikely[c] || cameraLikely[c],
	}
}
