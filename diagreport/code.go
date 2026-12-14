// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package diagreport

// Code is a diagnosis: why an operation failed, stable across releases
// so a user interface translates by it. Codes are unique across kinds.
type Code string

// The pairing codes of the controller: concept v14 §D.2's controller
// rows, and [CodeCancelled] and [CodeInternal], which every kind uses.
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
)

// StepHint is one guided step of a diagnosis: a stable ID a user
// interface translates by, and the English default text.
type StepHint struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Diagnosis is what [Classify] reads from a report. The zero value is a
// successful attempt's.
type Diagnosis struct {
	Code Code `json:"code,omitempty"`
	// Responsibility is who acts first; Shared, when set, who shares it
	// (concept v14 §D.2 names two for several codes).
	Responsibility Responsibility `json:"responsibility,omitempty"`
	Shared         Responsibility `json:"shared,omitempty"`
	// Summary is the English default sentence of Code.
	Summary string `json:"summary,omitempty"`
	// Steps are the guided steps, in the order to try them.
	Steps []StepHint `json:"steps,omitempty"`
	// Evidence are the observations the diagnosis rests on, as sentences.
	Evidence []string `json:"evidence,omitempty"`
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
	hintIPv6Routing       = StepHint{"ipv6-routing", "Check IPv6 routing between the host and the device's network (for Thread: the border router's route)."}
	hintRestartDevice     = StepHint{"restart-device", "Restart the device, keep it close, and pair again."}
	hintRetry             = StepHint{"retry", "Retry the pairing; restart the device first if it is still in a half-finished state."}
	hintRemoveFabric      = StepHint{"remove-fabric", "The device is paired with as many ecosystems as it supports: remove it from one of them, then retry."}
	hintAlreadyPaired     = StepHint{"already-paired", "The device is already paired with this controller; nothing to do."}
	hintAcceptTerms       = StepHint{"accept-terms", "Read and accept the device's terms and conditions, then pair again."}
	hintHostIPv6          = StepHint{"host-ipv6", "Enable IPv6 on a network interface of this host that reaches the device."}
	hintHostBLE           = StepHint{"host-ble", "This code pairs over Bluetooth only: configure a Bluetooth adapter for the host."}
	hintReportIssue       = StepHint{"report-issue", "Download the report and open an issue with it."}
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
		ResponsibilityUser, "", "The setup code does not match the device.",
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
	CodeInternal: {
		ResponsibilityModule, "", "The pairing failed for a reason this software does not classify.",
		[]StepHint{hintReportIssue},
	},
}

// Codes are the codes [Classify] returns for reports of k, in catalogue
// order; none for a kind without a classifier.
func Codes(k Kind) []Code {
	if k != KindPairing {
		return nil
	}
	return []Code{
		CodeDeviceNotFound, CodePASERefused, CodePASENoResponse, CodeWindowClosed, CodePasscodeMismatch,
		CodeDeviceBusy, CodeAttestationTestDevice, CodeAttestationUntrusted, CodeAttestationRevoked,
		CodeAttestationInvalid, CodeAttestationUnverifiable, CodeNetworkAuthFailed, CodeNetworkNotFound,
		CodeNetworkUnsupported, CodeNetworkIPFailed, CodeNetworkConnectFailed, CodeOperationalNotDiscovered,
		CodeOperationalNoResponse, CodeFailsafeExpired, CodeCommissioningTimeout, CodeFabricTableFull,
		CodeAlreadyOnThisFabric, CodeTermsRequired, CodeHostNoIPv6, CodeHostNoBLE, CodeCancelled, CodeInternal,
	}
}

// Describe is c's diagnosis without evidence: its responsibility, its
// English sentence and its steps. An unknown code is [CodeInternal]'s.
func Describe(c Code) Diagnosis {
	e, ok := catalogue[c]
	if !ok {
		c, e = CodeInternal, catalogue[CodeInternal]
	}
	return Diagnosis{
		Code: c, Responsibility: e.responsibility, Shared: e.shared, Summary: e.summary,
		Steps: append([]StepHint(nil), e.steps...),
	}
}
