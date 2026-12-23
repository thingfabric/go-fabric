// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

func u8(v uint8) *uint8    { return &v }
func u16(v uint16) *uint16 { return &v }
func i32(v int32) *int32   { return &v }

// failed is a failed pairing report whose step name failed with e and
// data d, on a host with IPv6.
func failed(name string, e *diagreport.StepError, d *diagreport.StepData) *diagreport.Report {
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindPairing, Outcome: diagreport.OutcomeFailed,
		Pairing:     &diagreport.Pairing{},
		Environment: diagreport.Environment{IPv6: true, Multicast: true, Interfaces: []diagreport.Interface{{Name: "eth0", Up: true, Multicast: true}}},
		Steps:       []diagreport.Step{{Number: 1, Name: name, Result: diagreport.StepFailed, Error: e, Data: d}},
		Failure:     e,
	}
}

func kinds(k ...diagreport.ErrorKind) *diagreport.StepError {
	return &diagreport.StepError{Text: "boom", Kinds: k}
}

// pbkdf is a PBKDFParamRequest to peer and the device's answers.
func pbkdf(answers ...diagreport.Message) []diagreport.Message {
	out := make([]diagreport.Message, 0, 1+len(answers))
	out = append(out, diagreport.Message{Direction: diagreport.Outbound, Session: diagreport.SessionUnsecured, Peer: "[fe80::1]:5540", Opcode: 0x20, Counter: 7})
	for i := range answers {
		a := answers[i]
		a.Direction, a.Session, a.Peer = diagreport.Inbound, diagreport.SessionUnsecured, "[fe80::1]:5540"
		out = append(out, a)
	}
	return out
}

// paseThrough is a complete PASE handshake with peer on the wire.
func paseThrough(peer string) []diagreport.Message {
	out := make([]diagreport.Message, 0, 5)
	for i, op := range []uint8{0x20, 0x21, 0x22, 0x23, 0x24} {
		dir := diagreport.Outbound
		if i%2 == 1 {
			dir = diagreport.Inbound
		}
		out = append(out, diagreport.Message{Direction: dir, Session: diagreport.SessionUnsecured, Peer: peer, Opcode: op, Counter: uint32(10 + i)})
	}
	return out
}

// sigma is a Sigma1 to an operational peer and the device's answers.
func sigma(answers ...diagreport.Message) []diagreport.Message {
	out := make([]diagreport.Message, 0, 1+len(answers))
	out = append(out, diagreport.Message{Direction: diagreport.Outbound, Session: diagreport.SessionUnsecured, Peer: "[fd00::1]:5540", Opcode: 0x30})
	for i := range answers {
		a := answers[i]
		a.Direction, a.Session, a.Peer = diagreport.Inbound, diagreport.SessionUnsecured, "[fd00::1]:5540"
		out = append(out, a)
	}
	return out
}

func attestationStep(findings ...diagreport.AttestationFinding) *diagreport.Report {
	return failed("OperationalCredentials.DeviceAttestation", kinds(diagreport.KindAttestationRejected),
		&diagreport.StepData{Attestation: &diagreport.Attestation{Findings: findings}})
}

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }

// isolatedLeader is the report of #831: the Thread step succeeded (its
// data scan, when given), and the Reconnect step failed with the probe
// reading the device as the Leader of a partition with no routable
// address, three mesh-local ones left out.
func isolatedLeader(scan *diagreport.StepData) *diagreport.Report {
	r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), &diagreport.StepData{
		ReconnectProbe: `the device reports Thread role=Leader on "lab" channel 11, no routable address, 3 mesh-local addresses omitted`,
		Reconnect: &diagreport.ReconnectState{
			ThreadRole: "Leader", ThreadChannel: u16(11), Connected: boolp(true), RoutableAddresses: intp(0), MeshLocalAddresses: 3,
		},
	})
	if scan != nil {
		r.Steps = append([]diagreport.Step{{Number: 16, Sub: 3, Name: "NetworkCommissioning.Thread", Result: diagreport.StepSucceeded, Data: scan}}, r.Steps...)
	}
	return r
}

func networkStep(status uint8) *diagreport.Report {
	return failed("NetworkCommissioning.Wifi", kinds(diagreport.KindWiFiSetupFailed),
		&diagreport.StepData{NetworkCommand: "connectNetwork", NetworkingStatus: u8(status), NetworkErrorValue: i32(-3)})
}

// TestClassifyPairing is the controller's catalogue (concept v14 §D.2):
// one synthetic report per signal, and every pairing code covered.
func TestClassifyPairing(t *testing.T) {
	t.Parallel()
	type tc struct {
		name     string
		r        func() *diagreport.Report
		want     diagreport.Code
		evidence string
	}
	cases := []tc{
		{"cancel", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindCancelled), nil)
			r.Outcome = diagreport.OutcomeCancelled
			return r
		}, diagreport.CodeCancelled, "cancelled"},
		{"no candidate", func() *diagreport.Report {
			r := failed("Discovery", kinds(diagreport.KindNoDevice, diagreport.KindDeadlineExceeded), nil)
			r.Pairing.Discovery.Searched = true
			return r
		}, diagreport.CodeDeviceNotFound, "no candidate"},
		{"no IPv6", func() *diagreport.Report {
			r := failed("Discovery", kinds(diagreport.KindNoDevice), nil)
			r.Environment.IPv6 = false
			return r
		}, diagreport.CodeHostNoIPv6, "IPv6"},
		{"BLE-only code without BLE", func() *diagreport.Report {
			r := failed("Discovery", kinds(diagreport.KindNoDevice), nil)
			r.Pairing.Input.Capabilities = u8(0x02)
			return r
		}, diagreport.CodeHostNoBLE, "BLE only"},
		{"Pake2 confirmation", func() *diagreport.Report {
			return failed("PASE", kinds(diagreport.KindPasscodeMismatch, diagreport.KindPASEUnreachable), nil)
		}, diagreport.CodePasscodeMismatch, "Pake2"},
		{"Pake2 confirmation of one candidate", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Pairing.Discovery.Candidates = []diagreport.Candidate{{Error: kinds(diagreport.KindPasscodeMismatch)}}
			return r
		}, diagreport.CodePasscodeMismatch, "Pake2"},
		{"PASE InvalidParam", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Messages = pbkdf(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{General: 1, Code: 2}})
			return r
		}, diagreport.CodePASERefused, "StatusReport"},
		{"PASE Busy", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Messages = pbkdf(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{General: 1, Code: 4}})
			return r
		}, diagreport.CodeDeviceBusy, "StatusReport"},
		{"PBKDFParamRequest acknowledged", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Pairing.Discovery.Candidates = []diagreport.Candidate{{Instance: "A", CommissioningMode: u8(1)}}
			r.Messages = pbkdf(diagreport.Message{Opcode: 0x10, HasAck: true, AckFor: 7})
			return r
		}, diagreport.CodePASENoResponse, "acknowledged but not answered"},
		{"PBKDFParamRequest unanswered", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Messages = pbkdf()
			return r
		}, diagreport.CodePASENoResponse, "neither acknowledged"},
		{"CM=0", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Pairing.Discovery.Candidates = []diagreport.Candidate{{Instance: "A", CommissioningMode: u8(0)}}
			return r
		}, diagreport.CodeWindowClosed, "CM=0"},
		{"BusyWithOtherAdmin", func() *diagreport.Report {
			e := kinds(diagreport.KindGeneralCommissioning)
			e.GeneralCommissioning = &diagreport.GeneralCommissioningResult{Command: "armFailSafe", Code: 4}
			return failed("GeneralCommissioning.ArmFailsafe", e, nil)
		}, diagreport.CodeDeviceBusy, "armFailSafe"},
		{"test PAA", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "CertificationTypeTest"})
		}, diagreport.CodeAttestationTestDevice, "CertificationTypeTest"},
		{"PAA unknown", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "PaaNotTrusted"})
		}, diagreport.CodeAttestationUntrusted, "PaaNotTrusted"},
		{"revoked beats test", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "CertificateRevoked"}, diagreport.AttestationFinding{Level: "error", Check: "CertificationTypeTest"})
		}, diagreport.CodeAttestationRevoked, "CertificateRevoked"},
		{"signature beats test", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "AttestationSignatureInvalid"}, diagreport.AttestationFinding{Level: "error", Check: "TrustedAsTestCertificate"})
		}, diagreport.CodeAttestationInvalid, "AttestationSignatureInvalid"},
		{"DCL unavailable", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "DclServiceUnavailable"})
		}, diagreport.CodeAttestationUnverifiable, "DclServiceUnavailable"},
		{"AuthFailure", func() *diagreport.Report { return networkStep(7) }, diagreport.CodeNetworkAuthFailed, "NetworkingStatus 7"},
		{"NetworkNotFound", func() *diagreport.Report { return networkStep(5) }, diagreport.CodeNetworkNotFound, "NetworkingStatus 5"},
		{"UnsupportedSecurity", func() *diagreport.Report { return networkStep(8) }, diagreport.CodeNetworkUnsupported, "NetworkingStatus 8"},
		{"RegulatoryError", func() *diagreport.Report { return networkStep(6) }, diagreport.CodeNetworkUnsupported, "NetworkingStatus 6"},
		{"IpBindFailed", func() *diagreport.Report { return networkStep(0x0b) }, diagreport.CodeNetworkIPFailed, "NetworkingStatus 11"},
		{"OtherConnectionFailure", func() *diagreport.Report { return networkStep(9) }, diagreport.CodeNetworkConnectFailed, "error value is -3"},
		{"BoundsExceeded", func() *diagreport.Report { return networkStep(2) }, diagreport.CodeInternal, "NetworkingStatus 2"},
		{"no operational answer", func() *diagreport.Report {
			return failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
		}, diagreport.CodeOperationalNotDiscovered, "No operational"},
		{"Thread Leader without a routable address", func() *diagreport.Report {
			return isolatedLeader(nil)
		}, diagreport.CodeThreadIsolatedPartition, "Thread Leader with no routable address"},
		{"Thread Leader, the scan saw the network on another channel", func() *diagreport.Report {
			return isolatedLeader(&diagreport.StepData{
				NetworkCommand: "connectNetwork", NetworkingStatus: u8(0), ScanResults: intp(1), ScanMatched: boolp(true),
				DatasetChannel: u16(11), ScanExtPANIDMatched: boolp(true), ScanChannels: []uint16{25},
			})
		}, diagreport.CodeThreadIsolatedPartition, "on channel 25, the dataset says 11"},
		{"Thread Leader, the scan saw the name with another Extended PAN ID", func() *diagreport.Report {
			return isolatedLeader(&diagreport.StepData{
				NetworkCommand: "connectNetwork", NetworkingStatus: u8(0), ScanResults: intp(1), ScanMatched: boolp(true),
				DatasetChannel: u16(11), ScanExtPANIDMatched: boolp(false),
			})
		}, diagreport.CodeThreadIsolatedPartition, "none with the dataset's Extended PAN ID"},
		{"Thread Leader with a routable address", func() *diagreport.Report {
			r := isolatedLeader(nil)
			r.Steps[len(r.Steps)-1].Data.Reconnect.RoutableAddresses = intp(1)
			return r
		}, diagreport.CodeOperationalNotDiscovered, "No operational"},
		{"Thread Leader, interfaces not read", func() *diagreport.Report {
			r := isolatedLeader(nil)
			r.Steps[len(r.Steps)-1].Data.Reconnect.RoutableAddresses = nil
			return r
		}, diagreport.CodeOperationalNotDiscovered, "No operational"},
		{"Thread Router without a routable address", func() *diagreport.Report {
			r := isolatedLeader(nil)
			r.Steps[len(r.Steps)-1].Data.Reconnect.ThreadRole = "Router"
			return r
		}, diagreport.CodeOperationalNotDiscovered, "No operational"},
		{"Thread Leader, Sigma1 unanswered", func() *diagreport.Report {
			r := isolatedLeader(nil)
			r.Messages = sigma()
			return r
		}, diagreport.CodeThreadIsolatedPartition, "Sigma1 was sent 1 time(s)"},
		{"network failure, the scan saw the network on another channel", func() *diagreport.Report {
			return failed("NetworkCommissioning.Thread", kinds(diagreport.KindThreadSetupFailed), &diagreport.StepData{
				NetworkCommand: "connectNetwork", NetworkingStatus: u8(5), ScanMatched: boolp(true),
				DatasetChannel: u16(11), ScanExtPANIDMatched: boolp(true), ScanChannels: []uint16{25, 26},
			})
		}, diagreport.CodeNetworkNotFound, "on channel 25, 26, the dataset says 11"},
		{"Sigma1 unanswered", func() *diagreport.Report {
			return failed("Reconnect", kinds(diagreport.KindOperativeConnection, diagreport.KindPeerUnresponsive), nil)
		}, diagreport.CodeOperationalNoResponse, "did not answer"},
		{"Sigma1 on the wire", func() *diagreport.Report {
			r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
			r.Messages = []diagreport.Message{{Direction: diagreport.Outbound, Session: diagreport.SessionUnsecured, Peer: "[fd00::1]:5540", Opcode: 0x30}}
			return r
		}, diagreport.CodeOperationalNoResponse, "Sigma1 was sent"},
		{"Sigma1 answered with Busy", func() *diagreport.Report {
			r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
			r.Messages = sigma(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{General: 1, Code: 4}})
			return r
		}, diagreport.CodeDeviceBusy, "Busy"},
		{"Sigma1 answered with another StatusReport", func() *diagreport.Report {
			r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
			r.Messages = sigma(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{General: 1, Code: 2}})
			return r
		}, diagreport.CodeInternal, "code 2"},
		{"Sigma1 answered with Sigma2", func() *diagreport.Report {
			r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
			r.Messages = sigma(diagreport.Message{Opcode: 0x31})
			return r
		}, diagreport.CodeInternal, "Sigma1 was answered"},
		{"CASE Busy in the error", func() *diagreport.Report {
			e := kinds(diagreport.KindOperativeConnection, diagreport.KindSecureChannelStatus)
			e.SecureChannel = &diagreport.StatusReport{General: 1, Code: 4}
			return failed("Reconnect", e, nil)
		}, diagreport.CodeDeviceBusy, "Busy"},
		{"Sigma1 success status ignored", func() *diagreport.Report {
			r := failed("Reconnect", kinds(diagreport.KindOperativeConnection), nil)
			r.Messages = sigma(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{}})
			return r
		}, diagreport.CodeOperationalNoResponse, "not answered"},
		{"CertificateIdNotVerified", func() *diagreport.Report {
			return attestationStep(diagreport.AttestationFinding{Level: "error", Check: "CertificateIdNotVerified"})
		}, diagreport.CodeAttestationUnverifiable, "CertificateIdNotVerified"},
		{"attestation step without a verdict", func() *diagreport.Report {
			return failed("OperationalCredentials.DeviceAttestation", kinds(diagreport.KindPeerUnresponsive), nil)
		}, diagreport.CodeInternal, "DeviceAttestation"},
		{"attestation rejected without findings", func() *diagreport.Report {
			return failed("OperationalCredentials.DeviceAttestation", kinds(diagreport.KindAttestationRejected), nil)
		}, diagreport.CodeAttestationInvalid, "DeviceAttestation"},
		{"PASE through, a later deadline", func() *diagreport.Report {
			r := failed("GeneralCommissioning.ArmFailsafe", kinds(diagreport.KindDeadlineExceeded), nil)
			r.Messages = paseThrough("[fe80::1]:5540")
			return r
		}, diagreport.CodeCommissioningTimeout, "deadline"},
		{"a losing candidate's Busy", func() *diagreport.Report {
			r := failed("Subscribe", kinds(diagreport.KindCommissioning), nil)
			r.Messages = append(pbkdf(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{General: 1, Code: 4}}), paseThrough("[fe80::2]:5540")...)
			return r
		}, diagreport.CodeInternal, "Subscribe"},
		{"PASE stopped mid-handshake", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Messages = pbkdf(diagreport.Message{Opcode: 0x21})
			return r
		}, diagreport.CodePASENoResponse, "stopped before it completed"},
		{"a Success StatusReport is no refusal", func() *diagreport.Report {
			r := failed("PASE", kinds(diagreport.KindPASEUnreachable), nil)
			r.Messages = pbkdf(diagreport.Message{Opcode: 0x40, Status: &diagreport.StatusReport{}})
			return r
		}, diagreport.CodePASENoResponse, "neither acknowledged"},
		{"cancelled in the error only", func() *diagreport.Report {
			return failed("Subscribe", kinds(diagreport.KindCancelled), nil)
		}, diagreport.CodeInternal, "Subscribe"},
		{"NoSharedRoot", func() *diagreport.Report {
			e := kinds(diagreport.KindOperativeConnection, diagreport.KindSecureChannelStatus)
			e.SecureChannel = &diagreport.StatusReport{General: 1, Code: 1}
			return failed("Reconnect", e, nil)
		}, diagreport.CodeFailsafeExpired, "NoSharedRoot"},
		{"NoFailSafe", func() *diagreport.Report {
			e := kinds(diagreport.KindGeneralCommissioning)
			e.GeneralCommissioning = &diagreport.GeneralCommissioningResult{Command: "commissioningComplete", Code: 3}
			return failed("GeneralCommissioning.Complete", e, nil)
		}, diagreport.CodeFailsafeExpired, "NoFailSafe"},
		{"FAILSAFE_REQUIRED", func() *diagreport.Report {
			e := kinds(diagreport.KindIMStatus)
			e.IMStatus = u8(0xca)
			return failed("OperationalCredentials.Certificates", e, nil)
		}, diagreport.CodeFailsafeExpired, "FAILSAFE_REQUIRED"},
		{"own budget", func() *diagreport.Report {
			return failed("NetworkCommissioning.Wifi", kinds(diagreport.KindCommissioningTimeout), nil)
		}, diagreport.CodeCommissioningTimeout, "budget"},
		{"caller's deadline", func() *diagreport.Report {
			return failed("GeneralCommissioning.ArmFailsafe", kinds(diagreport.KindDeadlineExceeded), nil)
		}, diagreport.CodeCommissioningTimeout, "deadline"},
		{"TableFull", func() *diagreport.Report {
			return failed("OperationalCredentials.Certificates", kinds(diagreport.KindFabricTableFull), &diagreport.StepData{NOCCommand: "addNoc", NOCStatus: u8(5)})
		}, diagreport.CodeFabricTableFull, "TableFull"},
		{"fabrics in use", func() *diagreport.Report {
			return failed("GetInitialData", kinds(diagreport.KindFabricTableFull), &diagreport.StepData{CommissionedFabrics: u8(5), SupportedFabrics: u8(5)})
		}, diagreport.CodeFabricTableFull, "5 of 5"},
		{"FabricConflict", func() *diagreport.Report {
			return failed("OperationalCredentials.Certificates", kinds(diagreport.KindAlreadyOnFabric), &diagreport.StepData{NOCCommand: "addNoc", NOCStatus: u8(9)})
		}, diagreport.CodeAlreadyOnThisFabric, "FabricConflict"},
		{"terms required", func() *diagreport.Report {
			e := kinds(diagreport.KindTermsRequired)
			e.TermsVersion = u16(2)
			return failed("GetInitialData", e, nil)
		}, diagreport.CodeTermsRequired, "version 2"},
		{"terms not accepted", func() *diagreport.Report {
			e := kinds(diagreport.KindGeneralCommissioning)
			e.GeneralCommissioning = &diagreport.GeneralCommissioningResult{Command: "setTCAcknowledgements", Code: 5}
			return failed("GeneralCommissioning.ConfigureTermsAndConditions", e, nil)
		}, diagreport.CodeTermsRequired, "ErrorCode 5"},
		{"anything else", func() *diagreport.Report {
			return failed("Subscribe", kinds(diagreport.KindCommissioning), nil)
		}, diagreport.CodeInternal, "Subscribe"},
	}
	seen := map[diagreport.Code]bool{}
	for _, c := range cases {
		d := diagreport.Classify(c.r())
		seen[d.Code] = true
		if d.Code != c.want {
			t.Errorf("%s: code %s, want %s (evidence %q)", c.name, d.Code, c.want, d.Evidence)
			continue
		}
		if !strings.Contains(strings.Join(d.Evidence, " "), c.evidence) {
			t.Errorf("%s: evidence %q lacks %q", c.name, d.Evidence, c.evidence)
		}
		want := diagreport.Describe(c.want)
		if d.Responsibility != want.Responsibility || d.Summary == "" || (c.want != diagreport.CodeCancelled && len(d.Steps) == 0) {
			t.Errorf("%s: diagnosis %+v", c.name, d)
		}
	}
	for _, code := range diagreport.Codes(diagreport.KindPairing) {
		if !seen[code] && !deviceOnly[code] {
			t.Errorf("code %s has no case", code)
		}
	}
}

// TestClassifyFrame: a success is the zero diagnosis, a kind without a
// classifier is internal, and the bypass step is never offered for a
// revoked or invalid attestation.
func TestClassifyFrame(t *testing.T) {
	t.Parallel()
	if d := diagreport.Classify(&diagreport.Report{Kind: diagreport.KindPairing, Outcome: diagreport.OutcomeSucceeded}); d.Code != "" {
		t.Fatalf("success %+v", d)
	}
	if d := diagreport.Classify(&diagreport.Report{Kind: "later", Outcome: diagreport.OutcomeFailed}); d.Code != diagreport.CodeInternal {
		t.Fatalf("unknown kind %+v", d)
	}
	if c, ok := diagreport.ClassifierOf(diagreport.KindPairing); !ok || c.Kind() != diagreport.KindPairing {
		t.Fatal("no pairing classifier")
	}
	if diagreport.Codes("later") != nil {
		t.Fatal("codes of an unknown kind")
	}
	for _, code := range []diagreport.Code{diagreport.CodeAttestationRevoked, diagreport.CodeAttestationInvalid} {
		for _, s := range diagreport.Describe(code).Steps {
			if s.ID == "allow-uncertified" {
				t.Fatalf("%s offers the bypass", code)
			}
		}
	}
	if d := diagreport.Describe("nope"); d.Code != diagreport.CodeInternal {
		t.Fatalf("unknown code %+v", d)
	}
}

// TestThreadIsolatedPartitionSurvivesJSON (#831): the probe state and the
// scan comparison are report data under their JSON names, kept by the
// public variant, so a report read back classifies the same.
func TestThreadIsolatedPartitionSurvivesJSON(t *testing.T) {
	t.Parallel()
	r := isolatedLeader(&diagreport.StepData{
		NetworkCommand: "connectNetwork", NetworkingStatus: u8(0), ScanResults: intp(1), ScanMatched: boolp(true),
		DatasetChannel: u16(11), ScanExtPANIDMatched: boolp(true), ScanChannels: []uint16{25},
	})
	b, err := r.JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"reconnect":{"thread_role":"Leader","thread_channel":11,"connected":true,"routable_addresses":0,"mesh_local_addresses":3}`,
		`"dataset_channel":11,"scan_ext_pan_id_matched":true,"scan_channels":[25]`,
	} {
		if !strings.Contains(compact.String(), want) {
			t.Fatalf("public JSON lacks %s:\n%s", want, compact.String())
		}
	}
	var back diagreport.Report
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	d := diagreport.Classify(&back)
	if d.Code != diagreport.CodeThreadIsolatedPartition || !d.Likely || !strings.Contains(strings.Join(d.Evidence, " "), "on channel 25, the dataset says 11") {
		t.Fatalf("read back: %+v", d)
	}
}
