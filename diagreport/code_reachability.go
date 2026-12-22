// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

// The reachability codes of the device side (notes/reads/2026-12-14-fact-reachability-report.md
// §3.1 with the final names of §7.7): why an ecosystem shows this node as
// "No response". [CodeHostNoIPv6] and [CodeMDNSSelfUnresolvable] serve
// both roles.
const (
	CodeFabricRemoved                    Code = "fabric-removed"
	CodeFabricRolledBack                 Code = "fabric-rolled-back"
	CodeFabricNOCUpdated                 Code = "fabric-noc-updated"
	CodeSigma1UnknownFabric              Code = "sigma1-unknown-fabric"
	CodeCASERejectedByUs                 Code = "case-rejected-by-us"
	CodeControllerSilent                 Code = "controller-silent"
	CodeControllerResolvingNotConnecting Code = "controller-resolving-not-connecting"
	CodeHandshakeNotCompleting           Code = "handshake-not-completing"
	CodeControllerSessionChurn           Code = "controller-session-churn"
	CodeSessionEvicted                   Code = "session-evicted"
	CodeNodeRestarted                    Code = "node-restarted"
	CodeSubscriptionRefusedByPeer        Code = "subscription-refused-by-peer"
	CodeMDNSAnnounceMissing              Code = "mdns-announce-missing"
	CodeMDNSSendFailed                   Code = "mdns-send-failed"
	CodeMDNSSelfUnresolvable             Code = "mdns-self-unresolvable"
)

// The reachability codes of the controller (fact note §3.2, §7.7): why a
// commissioned node is unreachable or its reconnect hangs.
const (
	CodePeerLeftFabric           Code = "peer-left-fabric"
	CodePeerNotOnFabric          Code = "peer-not-on-fabric"
	CodePeerClosedSession        Code = "peer-closed-session"
	CodePeerNotAdvertising       Code = "peer-not-advertising"
	CodePeerNoResponse           Code = "peer-no-response"
	CodePeerAddressChanged       Code = "peer-address-changed"
	CodePeerRestarted            Code = "peer-restarted"
	CodeSessionLost              Code = "session-lost"
	CodeCASERejectedByPeer       Code = "case-rejected-by-peer"
	CodePeerBusy                 Code = "peer-busy"
	CodeIPv6RouteMissing         Code = "ipv6-route-missing"
	CodeICDAsleep                Code = "icd-asleep"
	CodeICDCheckInMissed         Code = "icd-checkin-missed"
	CodeICDNotRegistered         Code = "icd-not-registered"
	CodeRetryPending             Code = "retry-pending"
	CodeIPv6LinkLocalOnly        Code = "ipv6-link-local-only"
	CodeClockImplausible         Code = "clock-implausible"
	CodeMDNSQueriesNotObservable Code = "mdns-queries-not-observable"
)

// The reachability findings ([Finding] codes, not diagnoses): probe
// results that stand beside a diagnosis (fact note §7.7).
var reachabilityFindings = []Code{CodeIPv6LinkLocalOnly, CodeClockImplausible, CodeMDNSQueriesNotObservable}

// The reachability report's guided steps.
var (
	hintPairAgainEcosystem = StepHint{"pair-again-ecosystem", "Pair the device again with the ecosystem whose fabric was removed, if the removal was not intended; the report names who removed it."}
	hintSeePairingReport   = StepHint{"see-pairing-report", "The pairing did not finish: see the pairing report of that attempt."}
	hintNone               = StepHint{"none", "Nothing to do: the controller reconnects on its own."}
	hintPairAgainLost      = StepHint{"pair-again-lost", "If an ecosystem lost this device (a reset of its hub or app), pair the device again there."}
	hintRejectReason       = StepHint{"reject-reason", "Act on the reason this device gave for the rejection (certificate chain, signature, resumption); this device does not reject a certificate for its validity period, so its clock is not the cause."}
	hintRestartHub         = StepHint{"restart-hub", "Restart the ecosystem's hub or controller, or wait: a controller may wait an hour or more (up to about 90 minutes) before it tries again."}
	hintOneNetwork         = StepHint{"one-network", "Check that the hub and this device are on one network, with IPv6 and multicast passing."}
	hintAdvertisedAddrs    = StepHint{"advertised-addresses", "Check the addresses this device advertises: the controller must be able to route to one of them."}
	hintFirewallUDP        = StepHint{"firewall-udp", "Check that no firewall blocks the Matter UDP port (5540 by default; the report's addresses show the one in use) in either direction."}
	hintReturnPath         = StepHint{"return-path", "This device's answers do not reach the controller: check the return path (asymmetric routing, the source address, a firewall on the way back)."}
	hintControllerLoop     = StepHint{"controller-loop", "A controller opens sessions in a loop: restart it; if it repeats, report it to the ecosystem."}
	hintRestartedWait      = StepHint{"restarted-wait", "Wait for the controller's next attempt, or restart the hub; this device announced itself again after its restart."}
	hintHostMulticast      = StepHint{"host-multicast", "Give a container host networking, and allow UDP 5353 and IPv6 multicast (check IGMP/MLD snooping on switches and access points)."}
	hintMDNSDefect         = StepHint{"mdns-defect", "Restart this software; if the announcement is missing again, report it as a defect."}
	hintInterfaceUp        = StepHint{"interface-up", "Check the network interfaces the announcement failed on: they are down, have no address, or refuse multicast."}
	hintPairAgainReset     = StepHint{"pair-again-reset", "Reset the device and pair it again; the cause (another administrator, a reset, lost storage) is not visible from here."}
	hintWatchFollowing     = StepHint{"watch-following", "Nothing to do now: the controller reconnects; if it repeats, look at what follows the close."}
	hintPowerNetwork       = StepHint{"power-network", "Check the device's power and network, and an mDNS reflector if the device sits on another VLAN."}
	hintPowerCycle         = StepHint{"power-cycle", "Power-cycle the device; for Thread, check the border router."}
	hintRestartCount       = StepHint{"restart-count", "The device restarted; if it restarts often, check its power supply."}
	hintNetworkQuality     = StepHint{"network-quality", "If this repeats, check the network's quality between the host and the device."}
	hintClocks             = StepHint{"clocks", "Check this host's clock; if it is right, the device's clock or the validity of this controller's certificates."}
	hintWaitBusy           = StepHint{"wait-busy", "Wait: the device asked for a delay; the next attempt is in the report."}
	hintRouterAdverts      = StepHint{"router-adverts", "Check the border router and the router advertisements, and that the host accepts RA routes."}
	hintWakeDevice         = StepHint{"wake-device", "Wake the device (press its button), or wait for its next check-in."}
	hintBattery            = StepHint{"battery", "Wake the device or replace its battery; if it is awake, register this controller as its check-in client again."}
	hintRegisterCheckIn    = StepHint{"register-check-in", "Register this controller as the device's check-in client."}
	hintConnectNow         = StepHint{"connect-now", "Ask the controller to connect now instead of waiting for the next attempt."}
	hintRoutableAddress    = StepHint{"routable-address", "Give the host a routable IPv6 address (ULA or global) if a hub needs one."}
	hintSetClock           = StepHint{"set-clock", "Set this host's clock (NTP)."}
	hintSystemResponder    = StepHint{"system-responder", "A system DNS-SD responder answers for this device: queries are not visible to it."}
)

// likelyCodes are the verdicts stated as likely ([Diagnosis].Likely): each
// rests on a correlation its signal does not prove (fact note §3, §7.6).
var likelyCodes = map[Code]bool{
	CodeControllerResolvingNotConnecting: true,
	CodePeerNotAdvertising:               true,
	CodePeerNoResponse:                   true,
	CodeSessionLost:                      true,
	// A Thread network without a border router that advertises an
	// off-mesh-routable prefix reads the same as a partition the device
	// formed on its own.
	CodeThreadIsolatedPartition: true,
}

// reachCatalogue holds the reachability codes' responsibility, sentence
// and steps; [Describe] reads it after the pairing catalogue.
var reachCatalogue = map[Code]entry{
	CodeFabricRemoved: {
		responsibility: ResponsibilityUser, summary: "The fabric was removed from this device by a RemoveFabric command.",
		steps: []StepHint{hintPairAgainEcosystem},
	},
	CodeFabricRolledBack: {
		responsibility: ResponsibilityOpen, summary: "The fabric was added during a pairing and rolled back when the fail-safe expired: the pairing never finished.",
		steps: []StepHint{hintSeePairingReport},
	},
	CodeFabricNOCUpdated: {
		responsibility: ResponsibilityNone, summary: "The fabric's certificate was updated (UpdateNOC), which closes its sessions on purpose.",
		steps: []StepHint{hintNone},
	},
	CodeSigma1UnknownFabric: {
		responsibility: ResponsibilityOpen, summary: "A controller tried to connect for a fabric this device does not hold.",
		steps: []StepHint{hintPairAgainLost},
	},
	CodeCASERejectedByUs: {
		responsibility: ResponsibilityOpen, summary: "This device rejected a controller's secure connection; its own error names the reason.",
		steps: []StepHint{hintRejectReason},
	},
	CodeControllerSilent: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityOpen,
		summary: "The controller stopped acknowledging this device's reports and has not tried to connect since.",
		steps:   []StepHint{hintRestartHub, hintOneNetwork},
	},
	CodeControllerResolvingNotConnecting: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Likely: a controller looks this device up by name but its connection never arrives — unicast to the advertised address fails.",
		steps:          []StepHint{hintAdvertisedAddrs, hintFirewallUDP, hintIPv6Routing},
	},
	CodeHandshakeNotCompleting: {
		responsibility: ResponsibilityEnvironment, summary: "A controller starts the secure connection repeatedly, but this device's answers do not reach it.",
		steps: []StepHint{hintReturnPath, hintFirewallUDP},
	},
	CodeControllerSessionChurn: {
		responsibility: ResponsibilityOpen, summary: "A controller opens new sessions in a loop, evicting its own older ones.",
		steps: []StepHint{hintControllerLoop},
	},
	CodeSessionEvicted: {
		responsibility: ResponsibilityNone, summary: "This device closed a controller's least recently used session to stay within a session limit (per peer, or the full session table).",
		steps: []StepHint{hintNone},
	},
	CodeNodeRestarted: {
		responsibility: ResponsibilityNone, shared: ResponsibilityEnvironment,
		summary: "This device restarted and the controller has not reconnected since.",
		steps:   []StepHint{hintRestartedWait},
	},
	CodeSubscriptionRefusedByPeer: {
		responsibility: ResponsibilityNone, summary: "The controller refused one of this device's reports, which ends the subscription; it subscribes again.",
		steps: []StepHint{hintNone},
	},
	CodeMDNSAnnounceMissing: {
		responsibility: ResponsibilityModule, summary: "This host's addresses changed and no DNS-SD announcement followed.",
		steps: []StepHint{hintMDNSDefect, hintReportIssue},
	},
	CodeMDNSSendFailed: {
		responsibility: ResponsibilityEnvironment, summary: "A DNS-SD announcement of this device reached no network interface.",
		steps: []StepHint{hintInterfaceUp, hintHostMulticast},
	},
	CodeMDNSSelfUnresolvable: {
		responsibility: ResponsibilityEnvironment, summary: "This host cannot resolve its own DNS-SD record over multicast.",
		steps: []StepHint{hintHostMulticast},
	},
	CodePeerLeftFabric: {
		responsibility: ResponsibilityUser, summary: "The device announced that it left this controller's fabric (Leave event).",
		steps: []StepHint{hintRetryPairing},
	},
	CodePeerNotOnFabric: {
		responsibility: ResponsibilityUser, shared: ResponsibilityOpen,
		summary: "The device answers but no longer holds this controller's fabric.",
		steps:   []StepHint{hintPairAgainReset},
	},
	CodePeerClosedSession: {
		responsibility: ResponsibilityNone, summary: "The device closed its secure session with this controller (CloseSession).",
		steps: []StepHint{hintWatchFollowing},
	},
	CodePeerNotAdvertising: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityEnvironment,
		summary: "Likely: the device is not on the network — no operational record answered, and its last address is silent.",
		steps:   []StepHint{hintPowerNetwork, hintMDNS},
	},
	CodePeerNoResponse: {
		responsibility: ResponsibilityDevice, shared: ResponsibilityEnvironment,
		summary: "Likely: the device is advertised but does not answer the secure connection on any of its addresses.",
		steps:   []StepHint{hintPowerCycle, hintFirewallUDP},
	},
	CodePeerAddressChanged: {
		responsibility: ResponsibilityNone, summary: "The device's address changed; the session moved to the new address.",
		steps: []StepHint{hintNone},
	},
	CodePeerRestarted: {
		responsibility: ResponsibilityNone, summary: "The device restarted.",
		steps: []StepHint{hintRestartCount},
	},
	CodeSessionLost: {
		responsibility: ResponsibilityEnvironment,
		summary:        "Likely: the session was lost without a restart of the device; a new session and subscription followed.",
		steps:          []StepHint{hintNetworkQuality},
	},
	CodeCASERejectedByPeer: {
		responsibility: ResponsibilityOpen, summary: "The device rejected this controller's secure connection (InvalidParam); it does not say why.",
		steps: []StepHint{hintClocks},
	},
	CodePeerBusy: {
		responsibility: ResponsibilityDevice, summary: "The device answers Busy repeatedly.",
		steps: []StepHint{hintWaitBusy},
	},
	CodeIPv6RouteMissing: {
		responsibility: ResponsibilityEnvironment, summary: "This host has no IPv6 route to the device's address.",
		steps: []StepHint{hintRouterAdverts, hintIPv6Routing},
	},
	CodeICDAsleep: {
		responsibility: ResponsibilityNone, summary: "The device is an intermittently connected device and sleeps; its next check-in is not due yet.",
		steps: []StepHint{hintWakeDevice},
	},
	CodeICDCheckInMissed: {
		responsibility: ResponsibilityDevice, summary: "The device missed its expected check-in.",
		steps: []StepHint{hintBattery},
	},
	CodeICDNotRegistered: {
		responsibility: ResponsibilityModule, shared: ResponsibilityUser,
		summary: "The device sleeps long and this controller holds no check-in registration: no wake signal will come.",
		steps:   []StepHint{hintRegisterCheckIn},
	},
	CodeRetryPending: {
		responsibility: ResponsibilityNone, summary: "No attempt runs now; the controller tries again later.",
		steps: []StepHint{hintConnectNow},
	},
	CodeIPv6LinkLocalOnly: {
		responsibility: ResponsibilityEnvironment, summary: "This host has only link-local IPv6 addresses.",
		steps: []StepHint{hintRoutableAddress},
	},
	CodeClockImplausible: {
		responsibility: ResponsibilityEnvironment, summary: "This host's clock is implausible.",
		steps: []StepHint{hintSetClock},
	},
	CodeMDNSQueriesNotObservable: {
		responsibility: ResponsibilityNone, summary: "DNS-SD queries for this device are not observable here: absent queries prove nothing.",
		steps: []StepHint{hintSystemResponder},
	},
}

// reachabilityCodes are [Codes] of [KindReachability]: the device side's,
// the controller's, the shared ones, then the findings.
func reachabilityCodes() []Code {
	return append([]Code{
		CodeFabricRemoved, CodeFabricRolledBack, CodeFabricNOCUpdated, CodeSigma1UnknownFabric,
		CodeCASERejectedByUs, CodeControllerSilent, CodeControllerResolvingNotConnecting,
		CodeHandshakeNotCompleting, CodeControllerSessionChurn, CodeSessionEvicted, CodeNodeRestarted,
		CodeSubscriptionRefusedByPeer, CodeMDNSAnnounceMissing, CodeMDNSSendFailed,
		CodePeerLeftFabric, CodePeerNotOnFabric, CodePeerClosedSession, CodePeerNotAdvertising,
		CodePeerNoResponse, CodePeerAddressChanged, CodePeerRestarted, CodeSessionLost,
		CodeCASERejectedByPeer, CodePeerBusy, CodeIPv6RouteMissing, CodeICDAsleep, CodeICDCheckInMissed,
		CodeICDNotRegistered, CodeRetryPending,
		CodeHostNoIPv6, CodeMDNSSelfUnresolvable,
	}, reachabilityFindings...)
}

// NodeReachabilityCodes and ControllerReachabilityCodes are the
// diagnoses each role's reachability classifier returns (fact note §7.7:
// 16 and 17, sharing [CodeHostNoIPv6] and [CodeMDNSSelfUnresolvable]).
func NodeReachabilityCodes() []Code {
	return []Code{
		CodeFabricRemoved, CodeFabricRolledBack, CodeFabricNOCUpdated, CodeSigma1UnknownFabric,
		CodeCASERejectedByUs, CodeControllerSilent, CodeControllerResolvingNotConnecting,
		CodeHandshakeNotCompleting, CodeControllerSessionChurn, CodeSessionEvicted, CodeNodeRestarted,
		CodeSubscriptionRefusedByPeer, CodeMDNSAnnounceMissing, CodeMDNSSendFailed, CodeMDNSSelfUnresolvable,
		CodeHostNoIPv6,
	}
}

// ControllerReachabilityCodes are the controller-side reachability codes:
// the 17 of the fact note's §7.7, [CodeHostNoIPv6] and
// [CodeMDNSSelfUnresolvable] shared with the node.
func ControllerReachabilityCodes() []Code {
	return []Code{
		CodePeerLeftFabric, CodePeerNotOnFabric, CodePeerClosedSession, CodePeerNotAdvertising,
		CodePeerNoResponse, CodePeerAddressChanged, CodePeerRestarted, CodeSessionLost,
		CodeCASERejectedByPeer, CodePeerBusy, CodeIPv6RouteMissing, CodeICDAsleep, CodeICDCheckInMissed,
		CodeICDNotRegistered, CodeRetryPending, CodeHostNoIPv6, CodeMDNSSelfUnresolvable,
	}
}

// ReachabilityFindingCodes are the codes a reachability report's
// [Finding]s carry beside the diagnosis and not as one: the three
// findings of fact note §7.7.
func ReachabilityFindingCodes() []Code { return append([]Code(nil), reachabilityFindings...) }
