// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// deviceOnly are the codes only the device side returns; the controller's
// table leaves them to TestClassifyCommissionee.
var deviceOnly = map[diagreport.Code]bool{
	diagreport.CodeControllerNeverConnected: true, diagreport.CodeBLETransportFailed: true,
	diagreport.CodePASEAbandoned: true, diagreport.CodePasscodeAttempts: true,
	diagreport.CodeWindowClosedAfterFailures: true, diagreport.CodeControllerStoppedEarly: true,
	diagreport.CodeControllerStoppedAfterAttestation: true, diagreport.CodeControllerStoppedBeforeNOC: true,
	diagreport.CodeNOCRejected: true, diagreport.CodeControllerNeverOperational: true,
	diagreport.CodeNetworkProvisioningAbandoned: true, diagreport.CodeCommissioningCompleteMissing: true,
}

var t0 = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

// device is a failed device-side report with body c.
func device(c *diagreport.Commissionee) *diagreport.Report {
	if c.Window.Kind == "" {
		c.Window = diagreport.Window{Kind: "basic", Opened: t0, Transports: []string{"ip"}}
	}
	return &diagreport.Report{Schema: diagreport.SchemaID, Kind: diagreport.KindPairing, Role: diagreport.RoleDevice, Outcome: diagreport.OutcomeFailed, Commissionee: c}
}

func ok(name string, s int) diagreport.Command {
	return diagreport.Command{At: at(s), Name: name, PASE: true}
}

func pase(transport, sent, received, result, reason string) []diagreport.PASEAttempt {
	return []diagreport.PASEAttempt{{Start: t0, Transport: transport, LastSent: sent, LastReceived: received, Result: result, Reason: reason}}
}

// armedOnPASE is the PASE arm and end with cause.
func armedOnPASE(cause string, end int) []diagreport.FailSafeEvent {
	return []diagreport.FailSafeEvent{
		{At: at(1), Event: diagreport.FailSafeArmed, Via: "pase", Seconds: 60},
		{At: at(end), Event: diagreport.FailSafeEnded, Cause: cause},
	}
}

func established() []diagreport.PASEAttempt {
	return pase("ip", "StatusReport", "Pake3", diagreport.AttemptEstablished, "")
}

func bleClosed(reason string, s int) []diagreport.BLEEvent {
	return []diagreport.BLEEvent{{At: at(0), Kind: "connected", Peer: "AA:BB"}, {At: at(s), Kind: "closed", Reason: reason}}
}

// TestClassifyCommissionee is the matrix of the fact note
// (notes/reads/2026-12-14-fact-pairing-report-node.md §4), row by row.
func TestClassifyCommissionee(t *testing.T) {
	t.Parallel()
	attest := []diagreport.Command{ok("ArmFailSafe", 2), ok("AttestationRequest", 3), ok("CertificateChainRequest", 4)}
	cases := []struct {
		name     string
		c        *diagreport.Commissionee
		want     diagreport.Code
		evidence string
		step     string
	}{
		{"window open, nothing, ip", &diagreport.Commissionee{End: "timeout", Advertisement: diagreport.Advertisement{Queries: &diagreport.QueryHint{Count: 3}}}, diagreport.CodeControllerNeverConnected, "3 queries", ""},
		{"window open, nothing, query unknown", &diagreport.Commissionee{End: "timeout"}, diagreport.CodeControllerNeverConnected, "unknown", ""},
		{"window open, BLE advertised, no central", &diagreport.Commissionee{End: "timeout", Window: diagreport.Window{Kind: "basic", Transports: []string{"ip", "ble"}}}, diagreport.CodeControllerNeverConnected, "ble-not-connected", ""},
		{"central connected, no BTP request", &diagreport.Commissionee{End: "timeout", BLE: bleClosed("receive-timed-out", 15)}, diagreport.CodeBLETransportFailed, "receive-timed-out", ""},
		{"BTP up, no PBKDFParamRequest, BTP error", &diagreport.Commissionee{Attempts: pase("ble", "", "", diagreport.AttemptAbandoned, "no-request"), BLE: bleClosed("fragment-ack-timed-out", 20)}, diagreport.CodeBLETransportFailed, "fragment-ack-timed-out", ""},
		{"BTP up, no PBKDFParamRequest, unsubscribed", &diagreport.Commissionee{Attempts: pase("ble", "", "", diagreport.AttemptAbandoned, "no-request"), BLE: bleClosed("central-unsubscribed", 20)}, diagreport.CodePASEAbandoned, "no-request", ""},
		{"PBKDFParamRequest malformed", &diagreport.Commissionee{Attempts: pase("ip", "StatusReport", "PBKDFParamRequest", diagreport.AttemptFailed, "malformed")}, diagreport.CodeInternal, "protocol error", ""},
		{"PBKDFParamResponse sent, no Pake1", &diagreport.Commissionee{Attempts: pase("ip", "PBKDFParamResponse", "PBKDFParamRequest", diagreport.AttemptAbandoned, "timer")}, diagreport.CodePASEAbandoned, "timer", ""},
		{"peer cancelled before Pake1", &diagreport.Commissionee{Attempts: pase("ip", "PBKDFParamResponse", "StatusReport", diagreport.AttemptAbandoned, "peer-cancelled")}, diagreport.CodePASEAbandoned, "peer-cancelled", ""},
		{"Pake2 sent, peer InvalidParam", &diagreport.Commissionee{Attempts: pase("ip", "Pake2", "StatusReport", diagreport.AttemptFailed, "peer-rejected-confirmation")}, diagreport.CodePasscodeAttempts, "instead of Pake3", ""},
		{"Pake3 cA mismatch", &diagreport.Commissionee{Attempts: pase("ip", "StatusReport", "Pake3", diagreport.AttemptFailed, "confirmation-mismatch")}, diagreport.CodePasscodeAttempts, "did not verify", ""},
		{"Pake2 sent, nothing, BLE closed", &diagreport.Commissionee{Attempts: pase("ble", "Pake2", "Pake1", diagreport.AttemptAbandoned, "timer"), BLE: bleClosed("remote-device-disconnected", 30)}, diagreport.CodeBLETransportFailed, "remote-device-disconnected", ""},
		{"Pake2 sent, nothing, ip", &diagreport.Commissionee{Attempts: pase("ip", "Pake2", "Pake1", diagreport.AttemptAbandoned, "timer")}, diagreport.CodePASEAbandoned, "timer", ""},
		{"20th failure", &diagreport.Commissionee{End: "failed-attempts", Window: diagreport.Window{Kind: "basic", Failures: 20}, Attempts: pase("ip", "Pake2", "StatusReport", diagreport.AttemptFailed, "peer-rejected-confirmation")}, diagreport.CodeWindowClosedAfterFailures, "20 failed", ""},
		{"PASE only, timer", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61)}, diagreport.CodeControllerStoppedEarly, "timer-expired", ""},
		{"PASE only, disarmed", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("disarmed", 5), Commands: []diagreport.Command{ok("ArmFailSafe", 4)}}, diagreport.CodeControllerStoppedEarly, "disarmed", ""},
		{"PASE only, session closed", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), PASEClosedByPeer: at(5)}, diagreport.CodeControllerStoppedEarly, "session-closed", ""},
		{"PASE only, BLE closed then timer", &diagreport.Commissionee{Attempts: pase("ble", "StatusReport", "Pake3", diagreport.AttemptEstablished, ""), FailSafe: armedOnPASE("timer-expired", 61), BLE: bleClosed("remote-device-disconnected", 10)}, diagreport.CodeBLETransportFailed, "before the fail-safe timer", ""},
		{"attestation, timer", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: attest}, diagreport.CodeControllerStoppedAfterAttestation, "fell silent", ""},
		{"attestation, disarmed", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("disarmed", 10), Commands: attest}, diagreport.CodeControllerStoppedAfterAttestation, "deliberate stop", "controller-allow-uncertified"},
		{"attestation, disarmed after extension", &diagreport.Commissionee{
			Attempts: established(), Commands: append(attest, diagreport.Command{At: at(5), Name: "ArmFailSafe", ExpirySeconds: u16(600)}, diagreport.Command{At: at(90), Name: "ArmFailSafe", ExpirySeconds: u16(0)}),
			FailSafe: []diagreport.FailSafeEvent{
				{At: at(1), Event: diagreport.FailSafeArmed, Via: "pase", Seconds: 60},
				{At: at(5), Event: diagreport.FailSafeExtended, Via: "command", Seconds: 600},
				{At: at(90), Event: diagreport.FailSafeEnded, Cause: "disarmed"},
			},
		}, diagreport.CodeControllerStoppedAfterAttestation, "disarmed-after-extension", "controller-allow-uncertified"},
		{"before NOC", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("CSRRequest", 5), ok("AddTrustedRootCertificate", 6))}, diagreport.CodeControllerStoppedBeforeNOC, "CSR", ""},
		{"AddNOC refused", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, diagreport.Command{At: at(7), Name: "AddNOC", Code: u8(5)})}, diagreport.CodeNOCRejected, "status 5", ""},
		{"AddNOC, nothing", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7))}, diagreport.CodeControllerNeverOperational, "AddNOC", ""},
		{"AddNOC, disarmed", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("disarmed", 30), Commands: append(attest, ok("AddNOC", 7))}, diagreport.CodeControllerStoppedEarly, "deliberate", ""},
		{"network added, no connect", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7), ok("AddOrUpdateWiFiNetwork", 8))}, diagreport.CodeNetworkProvisioningAbandoned, "no ConnectNetwork", ""},
		{"join failed, auth reason", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7)), Network: []diagreport.NetworkConnect{{At: at(9), Status: 12, ErrorValue: i32(-15)}}}, diagreport.CodeNetworkAuthFailed, "password", ""},
		{"join failed, AP reason", &diagreport.Commissionee{Attempts: established(), Commands: []diagreport.Command{{At: at(9), Name: "ConnectNetwork", Code: u8(12), ErrorValue: i32(5)}}, FailSafe: armedOnPASE("timer-expired", 61)}, diagreport.CodeNetworkConnectFailed, "access point", ""},
		{"join failed, not found", &diagreport.Commissionee{Attempts: established(), Commands: []diagreport.Command{{At: at(9), Name: "ConnectNetwork", Code: u8(5)}}, FailSafe: armedOnPASE("timer-expired", 61)}, diagreport.CodeNetworkNotFound, "NetworkingStatus 5", ""},
		{"join failed, unsupported", &diagreport.Commissionee{Attempts: established(), Network: []diagreport.NetworkConnect{{Status: 8}}, FailSafe: armedOnPASE("timer-expired", 61)}, diagreport.CodeNetworkUnsupported, "NetworkingStatus 8", ""},
		{"joined, no address", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7), ok("AddOrUpdateWiFiNetwork", 8), ok("ConnectNetwork", 9)), Handover: &diagreport.Handover{Shape: "concurrent", ConnectNetworkAt: at(9)}}, diagreport.CodeNetworkIPFailed, "no usable IPv6", ""},
		{"joined, address, no Sigma1", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7), ok("AddOrUpdateWiFiNetwork", 8), ok("ConnectNetwork", 9)), Handover: &diagreport.Handover{Shape: "concurrent", AddressAt: at(12)}}, diagreport.CodeControllerNeverOperational, "no CASE Sigma1", ""},
		{"Sigma1, CASE failed", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7)), Operational: diagreport.Operational{Sigma1At: at(20), CASEFailure: &diagreport.StatusReport{General: 1, ProtocolID: 0, Code: 1}}}, diagreport.CodeInternal, "Sigma1", ""},
		{"IP attempt, stray BLE drop", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: attest, WindowBLE: bleClosed("remote-disconnected", 5)}, diagreport.CodeControllerStoppedAfterAttestation, "Radio: ip.", ""},
		{"Sigma1, handshake unfinished", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7)), Operational: diagreport.Operational{Sigma1At: at(20)}}, diagreport.CodeControllerNeverOperational, "never finished", ""},
		{"CASE, no complete", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7)), Operational: diagreport.Operational{Sigma1At: at(20), CASEAt: at(21)}}, diagreport.CodeCommissioningCompleteMissing, "no CommissioningComplete", ""},
		{"complete refused", &diagreport.Commissionee{Attempts: established(), FailSafe: armedOnPASE("timer-expired", 61), Commands: append(attest, ok("AddNOC", 7), diagreport.Command{At: at(22), Name: "CommissioningComplete", Code: u8(3)})}, diagreport.CodeCommissioningCompleteMissing, "refused", ""},
		{"revoked", &diagreport.Commissionee{End: "revoked", Attempts: established(), FailSafe: armedOnPASE("revoked", 10)}, diagreport.CodeCancelled, "revoked", ""},
		{"shutdown", &diagreport.Commissionee{End: "shutdown", Attempts: established(), FailSafe: armedOnPASE("shutdown", 10)}, diagreport.CodeCancelled, "shutdown", ""},
		{"restart", &diagreport.Commissionee{End: "restart"}, diagreport.CodeCancelled, "restart", ""},
	}
	seen := map[diagreport.Code]bool{}
	for _, c := range cases {
		d := diagreport.Classify(device(c.c))
		seen[d.Code] = true
		if d.Code != c.want {
			t.Errorf("%s: code %s, want %s (evidence %q)", c.name, d.Code, c.want, d.Evidence)
			continue
		}
		if !strings.Contains(strings.Join(d.Evidence, " "), c.evidence) {
			t.Errorf("%s: evidence %q lacks %q", c.name, d.Evidence, c.evidence)
		}
		bypass := false
		for _, s := range d.Steps {
			bypass = bypass || s.ID == "controller-allow-uncertified" || s.ID == "allow-uncertified"
		}
		if bypass != (c.step == "controller-allow-uncertified") {
			t.Errorf("%s: steps %+v", c.name, d.Steps)
		}
		if d.Summary == "" || (c.want != diagreport.CodeCancelled && len(d.Steps) == 0) {
			t.Errorf("%s: diagnosis %+v", c.name, d)
		}
	}
	for code := range deviceOnly {
		if !seen[code] {
			t.Errorf("device code %s has no case", code)
		}
	}
	if d := diagreport.Classify(&diagreport.Report{Kind: diagreport.KindPairing, Role: diagreport.RoleDevice, Outcome: diagreport.OutcomeFailed}); d.Code != diagreport.CodeInternal {
		t.Fatalf("no body %+v", d)
	}
}

// TestCommissioneePublic: the public variant hashes the device side's
// identifiers, drops an enhanced window's discriminator, scrubs the
// debug texts, and the Markdown names the window and the ecosystem.
func TestCommissioneePublic(t *testing.T) {
	t.Parallel()
	r := device(&diagreport.Commissionee{
		Window:        diagreport.Window{Kind: "enhanced", Opened: t0, Discriminator: u16(1234), Transports: []string{"ip"}},
		Advertisement: diagreport.Advertisement{DNSSD: true, Instance: "0123456789ABCDEF", CommissioningMode: 2, Discriminator: u16(3841)},
		Attempts:      []diagreport.PASEAttempt{{Start: t0, Peer: "[fe80::1]:5540", Transport: "ip", Result: diagreport.AttemptEstablished}},
		BLE:           []diagreport.BLEEvent{{At: t0, Kind: "connected", Peer: "11:22:33:44:55:66"}},
		WindowBLE:     []diagreport.BLEEvent{{At: t0, Kind: "closed", Peer: "66:55:44:33:22:11", Reason: "remote-disconnected"}},
		Commands: []diagreport.Command{
			{At: at(2), Name: "AddOrUpdateWiFiNetwork", SSID: "HomeNet"},
			{At: at(3), Name: "ConnectNetwork", Code: u8(12), DebugText: "join HomeNet failed"},
		},
		Ecosystem: "unknown",
	})
	r.Salt = []byte("0123456789abcdef")
	r.Diagnosis = diagreport.Classify(r)
	pub := r.Public()
	b, err := pub.JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"HomeNet", "0123456789ABCDEF", "fe80::1", "11:22:33:44:55:66", "1234", "3841", "66:55:44:33:22:11"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("public report holds %q", leak)
		}
	}
	md := r.Markdown(diagreport.Full)
	for _, want := range []string{"Commissioning window", "enhanced window", "ecosystem: unknown", "ConnectNetwork"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q", want)
		}
	}
}
