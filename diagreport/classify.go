// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Wire constants the classifier reads. Their sources are the fact note of
// concept v14 (notes/reads/2026-12-14-fact-pairing-report.md §2).
const (
	// Secure Channel protocol status codes (chip
	// src/protocols/secure_channel/Constants.h:80-83 at 043d5633).
	scNoSharedRoot = 0x0001
	scInvalidParam = 0x0002
	scBusy         = 0x0004
	// Secure Channel opcodes.
	opPBKDFParamRequest  = 0x20
	opPBKDFParamResponse = 0x21
	opPake2              = 0x23
	opSigma1             = 0x30
	opSigma2             = 0x31
	opSigma2Resume       = 0x33
	opStatusReport       = 0x40
	// GeneralCommissioning CommissioningErrorEnum.
	gcNoFailSafe                    = 3
	gcBusyWithOtherAdmin            = 4
	gcRequiredTCNotAccepted         = 5
	gcTCAcknowledgementsNotReceived = 6
	gcTCMinVersionNotMet            = 7
	// NetworkCommissioningStatusEnum.
	ncOutOfRange             = 1
	ncNetworkNotFound        = 5
	ncRegulatoryError        = 6
	ncAuthFailure            = 7
	ncUnsupportedSecurity    = 8
	ncOtherConnectionFailure = 9
	ncIPBindFailed           = 0x0b
	ncUnknownError           = 0x0c
	// NodeOperationalCertStatusEnum.
	nocTableFull      = 5
	nocFabricConflict = 9
	// The Interaction Model status FAILSAFE_REQUIRED.
	imFailsafeRequired = 0xca
	// The step names the classifier reads.
	stepDiscovery = "Discovery"
	stepPASE      = "PASE"
	stepReconnect = "Reconnect"
)

// Classifier reads the reports of one [Kind] into a [Diagnosis]. Each
// kind has one; [Classify] dispatches to it.
type Classifier interface {
	// Kind is the kind the classifier reads.
	Kind() Kind
	// Classify is r's diagnosis; r is of Kind and did not succeed.
	Classify(r *Report) Diagnosis
}

// ClassifierOf is the classifier of k, false for a kind this release
// does not classify.
func ClassifierOf(k Kind) (Classifier, bool) {
	c, ok := classifiers[k]
	return c, ok
}

var classifiers = map[Kind]Classifier{
	KindPairing: pairingClassifier{}, KindReachability: reachabilityClassifier{},
	KindComposition: compositionClassifier{}, KindCommand: commandClassifier{},
	KindOTA: otaClassifier{}, KindCamera: cameraClassifier{}, KindStartup: startupClassifier{},
}

// recordKinds are the kinds whose classifier reads a successful report
// too: a rolling record, which holds the incident it recovered from, and
// an update or a stream session, whose outcome alone does not say whether
// something went wrong on the way (a refused signal, a retried transfer),
// and a start, which may have run degraded.
var recordKinds = map[Kind]bool{KindReachability: true, KindComposition: true, KindCommand: true, KindOTA: true, KindCamera: true, KindStartup: true}

// Classify is r's diagnosis by its kind's classifier ([ClassifierOf]). A
// successful operation is the zero Diagnosis — except a rolling record
// (a reachability, composition or command report) or an ota or camera
// report, whose classifier also reads a successful record for the incident it recovered from (a
// restart, a moved address, a lost session, a change in use), and a
// startup report, whose start may have run degraded; a kind
// without a classifier is [CodeInternal]. It is a pure function of r.
func Classify(r *Report) Diagnosis {
	if r == nil || (r.Outcome == OutcomeSucceeded && !recordKinds[r.Kind]) {
		return Diagnosis{}
	}
	c, ok := ClassifierOf(r.Kind)
	if !ok {
		d := Describe(CodeInternal)
		d.Evidence = []string{"No classifier reads reports of kind \"" + string(r.Kind) + "\"."}
		return d
	}
	return c.Classify(r)
}

// pairingClassifier reads [KindPairing] reports: from the wire signals
// the report recorded — the StatusReport a device answered
// PBKDFParamRequest with, an acknowledgement without an answer, a key
// confirmation that did not verify, the GeneralCommissioning,
// NetworkCommissioning and OperationalCredentials codes, the attestation
// findings — rather than from the error's type alone.
type pairingClassifier struct{}

func (pairingClassifier) Kind() Kind { return KindPairing }

func (pairingClassifier) Classify(r *Report) Diagnosis {
	if r.Role == RoleDevice {
		code, ev, extra := classifyCommissionee(r)
		d := Describe(code)
		d.Steps = append(d.Steps, extra...)
		d.Evidence = ev
		return d
	}
	code, ev := classify(r)
	d := Describe(code)
	d.Evidence = ev
	return d
}

// emptyPairing is the body a pairing report without one reads as.
var emptyPairing Pairing

// pairingBody is r's pairing body, an empty one when it has none.
func pairingBody(r *Report) *Pairing {
	if r.Pairing != nil {
		return r.Pairing
	}
	return &emptyPairing
}

// failure is the typed error the classifier reads first: the failed
// step's, else the attempt's.
func failure(r *Report) (*Step, *StepError) {
	st := r.FailedStep()
	if st != nil && st.Error != nil {
		return st, st.Error
	}
	return st, r.Failure
}

// classify is the pairing classifier's code and evidence.
func classify(r *Report) (code Code, evidence []string) {
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	st, fe := failure(r)
	if st != nil {
		note("Step %d.%d %s failed.", st.Number, st.Sub, st.Name)
	}
	if r.Outcome == OutcomeCancelled {
		note("The caller cancelled the attempt.")
		return CodeCancelled, ev
	}
	errs := []*StepError{fe, r.Failure}
	has := func(k ErrorKind) bool {
		for _, e := range errs {
			if e.Has(k) {
				return true
			}
		}
		return false
	}
	// Terms first: a device requiring terms says so before AddNOC.
	for _, e := range errs {
		if e == nil {
			continue
		}
		if e.TermsVersion != nil {
			note("The device requires terms and conditions version %d or later.", *e.TermsVersion)
			return CodeTermsRequired, ev
		}
		if gc := e.GeneralCommissioning; gc != nil {
			note("GeneralCommissioning %s answered ErrorCode %d.", gc.Command, gc.Code)
			switch gc.Code {
			case gcRequiredTCNotAccepted, gcTCAcknowledgementsNotReceived, gcTCMinVersionNotMet:
				return CodeTermsRequired, ev
			case gcBusyWithOtherAdmin:
				return CodeDeviceBusy, ev
			case gcNoFailSafe:
				note("The device holds no fail-safe (NoFailSafe).")
				return CodeFailsafeExpired, ev
			}
		}
		if e.IMStatus != nil && *e.IMStatus == imFailsafeRequired {
			note("The device answered FAILSAFE_REQUIRED.")
			return CodeFailsafeExpired, ev
		}
	}
	if code, ok := classifyData(r, st, note); ok {
		return code, ev
	}
	switch {
	case has(KindFabricTableFull):
		return CodeFabricTableFull, ev
	case has(KindAlreadyOnFabric):
		return CodeAlreadyOnThisFabric, ev
	case has(KindAttestationRejected) || has(KindAttestationValidation) || attestationFindings(st, fe):
		return classifyAttestation(r, fe, note), ev
	case has(KindWiFiSetupFailed) || has(KindThreadSetupFailed):
		note("The network setup failed without a networking status.")
		return CodeNetworkConnectFailed, ev
	case has(KindOperativeConnection) || (st != nil && st.Name == stepReconnect):
		return classifyOperational(r, errs, note), ev
	case has(KindCommissioningTimeout):
		note("The commissioner's own budget ran out.")
		return CodeCommissioningTimeout, ev
	}
	if code, ok := classifyReach(r, st, has, note); ok {
		return code, ev
	}
	if has(KindDeadlineExceeded) {
		note("The attempt's deadline passed.")
		return CodeCommissioningTimeout, ev
	}
	return CodeInternal, ev
}

// classifyData reads the codes a step's responses carried.
func classifyData(r *Report, st *Step, note func(string, ...any)) (Code, bool) {
	var data []*StepData
	if st != nil && st.Data != nil {
		data = append(data, st.Data)
	}
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if d := r.Steps[i].Data; d != nil && r.Steps[i].Result == StepFailed && (st == nil || &r.Steps[i] != st) {
			data = append(data, d)
		}
	}
	for _, d := range data {
		if d.NOCStatus != nil {
			switch *d.NOCStatus {
			case nocTableFull:
				note("%s answered StatusCode TableFull.", nonEmpty(d.NOCCommand, "AddNOC"))
				return CodeFabricTableFull, true
			case nocFabricConflict:
				note("%s answered StatusCode FabricConflict.", nonEmpty(d.NOCCommand, "AddNOC"))
				return CodeAlreadyOnThisFabric, true
			}
		}
		if d.CommissionedFabrics != nil && d.SupportedFabrics != nil && *d.CommissionedFabrics >= *d.SupportedFabrics {
			note("The device has %d of %d fabrics in use.", *d.CommissionedFabrics, *d.SupportedFabrics)
			return CodeFabricTableFull, true
		}
		if d.NetworkingStatus != nil {
			s := *d.NetworkingStatus
			note("%s answered NetworkingStatus %d.", nonEmpty(d.NetworkCommand, "the network command"), s)
			if d.NetworkErrorValue != nil {
				note("The device's connect error value is %d.", *d.NetworkErrorValue)
			}
			if d.ScanMatched != nil && !*d.ScanMatched {
				note("The network was not among the device's scan results (a hint, not a verdict).")
			}
			scanDatasetNote(d, note)
			switch s {
			case ncAuthFailure:
				return CodeNetworkAuthFailed, true
			case ncNetworkNotFound:
				return CodeNetworkNotFound, true
			case ncUnsupportedSecurity, ncRegulatoryError:
				return CodeNetworkUnsupported, true
			case ncIPBindFailed:
				return CodeNetworkIPFailed, true
			case ncOtherConnectionFailure, ncUnknownError:
				return CodeNetworkConnectFailed, true
			default:
				if s >= ncOutOfRange {
					return CodeInternal, true
				}
			}
		}
	}
	return "", false
}

// The attestation checks by the code they lead to (matter.js
// DeviceAttestationCheck names, which controller/attestation keeps).
var (
	revokedChecks = map[string]bool{"CertificateRevoked": true}
	testChecks    = map[string]bool{
		"TrustedAsTestCertificate": true, "CertificationTypeTest": true, "CertificationTypeProvisional": true,
	}
	// CertificateIdNotVerified is declared by matter.js and never emitted
	// (DeviceAttestationValidator.ts:53, the TODO at :577-578 at
	// effbe2151): the certificate id could not be checked, which says
	// nothing about trust.
	unverifiableChecks = map[string]bool{"DclServiceUnavailable": true, "PaaTrustStoreTimeMismatch": true, "CertificateIdNotVerified": true}
	untrustedChecks    = map[string]bool{"PaaNotTrusted": true, "CdSignerUnknown": true}
)

// classifyAttestation splits an attestation failure by responsibility:
// revoked, invalid (signature, nonce, chain, VID/PID), test device,
// unverifiable (DCL, clock), untrusted — in that precedence, so a device
// whose chain does not verify never gets the "allow uncertified" step.
func classifyAttestation(r *Report, fe *StepError, note func(string, ...any)) Code {
	var findings []AttestationFinding
	var att *Attestation
	for i := range r.Steps {
		if d := r.Steps[i].Data; d != nil && d.Attestation != nil {
			att = d.Attestation
		}
	}
	if att != nil {
		findings = append(findings, att.Findings...)
	}
	if fe != nil && fe.Attestation != nil {
		findings = append(findings, *fe.Attestation)
	}
	var hard []AttestationFinding
	for _, f := range findings {
		if f.Level == "error" || f.Level == "" {
			hard = append(hard, f)
		}
	}
	if len(hard) == 0 {
		hard = findings
	}
	matches := func(set map[string]bool) bool {
		for _, f := range hard {
			if set[f.Check] {
				return true
			}
		}
		return false
	}
	other := func() bool {
		for _, f := range hard {
			if !revokedChecks[f.Check] && !testChecks[f.Check] && !unverifiableChecks[f.Check] && !untrustedChecks[f.Check] {
				return true
			}
		}
		return false
	}
	for _, f := range hard {
		note("Attestation finding %s (%s).", f.Check, f.Level)
	}
	test := matches(testChecks) || (att != nil && (att.TestPAA || att.TestCDSigner))
	switch {
	case matches(revokedChecks):
		return CodeAttestationRevoked
	case other() && len(hard) > 0:
		return CodeAttestationInvalid
	case test:
		return CodeAttestationTestDevice
	case matches(unverifiableChecks):
		return CodeAttestationUnverifiable
	case matches(untrustedChecks):
		return CodeAttestationUntrusted
	}
	return CodeAttestationInvalid
}

// attestationFindings reports whether the failed step recorded
// attestation findings: an attestation step that failed for another
// reason (the device did not answer, an IM error, a timeout) is not an
// attestation verdict and falls through to the other readings.
func attestationFindings(st *Step, fe *StepError) bool {
	if fe != nil && fe.Attestation != nil {
		return true
	}
	return st != nil && st.Data != nil && st.Data.Attestation != nil && len(st.Data.Attestation.Findings) > 0
}

// classifyOperational splits a failed operational reconnect by what was
// observed: a NoSharedRoot answer (the device rolled the fabric back:
// its fail-safe expired), a Sigma1 that went unanswered, or no
// operational record at all.
func classifyOperational(r *Report, errs []*StepError, note func(string, ...any)) Code {
	sigma := wireSigma(r)
	status := sigma.status
	for _, e := range errs {
		if e == nil || e.SecureChannel == nil {
			continue
		}
		if e.SecureChannel.Code == scNoSharedRoot {
			sigma.noSharedRoot = true
		} else {
			status = e.SecureChannel
		}
	}
	switch {
	case sigma.noSharedRoot:
		note("CASE was answered with StatusReport NoSharedRoot: the device no longer holds the new fabric.")
		return CodeFailsafeExpired
	case status != nil && status.Code == scBusy: // a CASE responder busy with another handshake (chip src/protocols/secure_channel/CASEServer.cpp:122 at 043d5633)
		note("CASE was answered with StatusReport Busy: the device is establishing another session.")
		return CodeDeviceBusy
	case status != nil:
		note("CASE was answered with StatusReport general %d, protocol %#x, code %d.", status.General, status.ProtocolID, status.Code)
		return CodeInternal
	case sigma.answered:
		note("Sigma1 was answered; the operational CASE handshake failed after it.")
		return CodeInternal
	}
	if rs := reconnectState(r); isolatedPartition(rs) {
		note("The reconnect probe read the device as Thread Leader with no routable address (%d mesh-local addresses): it leads a partition no border router serves.", rs.MeshLocalAddresses)
		if rs.ThreadChannel != nil {
			note("The device's Thread channel is %d.", *rs.ThreadChannel)
		}
		for i := range r.Steps {
			if d := r.Steps[i].Data; d != nil {
				scanDatasetNote(d, note)
			}
		}
		if sigma.sent {
			note("Sigma1 was sent %d time(s) and not answered.", sigma.count)
		}
		note("A Thread network without a border router that advertises an off-mesh-routable prefix reads the same.")
		return CodeThreadIsolatedPartition
	}
	for _, e := range errs {
		if e.Has(KindPeerUnresponsive) {
			note("The device did not answer the operational CASE handshake.")
			return CodeOperationalNoResponse
		}
	}
	if sigma.sent {
		note("Sigma1 was sent %d time(s) and not answered.", sigma.count)
		return CodeOperationalNoResponse
	}
	note("No operational CASE answer was observed after AddNOC: no Sigma1 was sent.")
	return CodeOperationalNotDiscovered
}

// reconnectState is the last reconnect probe state a step recorded, nil
// for none.
func reconnectState(r *Report) *ReconnectState {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if d := r.Steps[i].Data; d != nil && d.Reconnect != nil {
			return d.Reconnect
		}
	}
	return nil
}

// isolatedPartition reports whether the device read as the Leader of a
// Thread partition with no address the operational connection can use:
// RoutingRole Leader (RoutingRoleEnum value 6, named by the generated
// threadnetworkdiagnostics.RoutingRoleEnumDef the commissioner reads it
// by) and its operational interfaces read with no routable,
// non-mesh-local address. A device that joined a border router's
// partition holds the off-mesh-routable address the border router's
// prefix gives it.
func isolatedPartition(rs *ReconnectState) bool {
	return rs != nil && rs.ThreadRole == "Leader" && rs.RoutableAddresses != nil && *rs.RoutableAddresses == 0
}

// scanDatasetNote notes what a Thread scan's comparison with the
// dataset found: the dataset's Extended PAN ID on another channel, or a
// network of the dataset's name with another Extended PAN ID.
func scanDatasetNote(d *StepData, note func(string, ...any)) {
	if d.ScanExtPANIDMatched == nil {
		return
	}
	if !*d.ScanExtPANIDMatched {
		if d.ScanMatched != nil && *d.ScanMatched {
			note("The scan found a network of the dataset's name, but none with the dataset's Extended PAN ID (a hint, not a verdict).")
		}
		return
	}
	if d.DatasetChannel == nil || slices.Contains(d.ScanChannels, *d.DatasetChannel) {
		return
	}
	chs := make([]string, len(d.ScanChannels))
	for i, ch := range d.ScanChannels {
		chs[i] = strconv.Itoa(int(ch))
	}
	note("The scan found the dataset's network on channel %s, the dataset says %d: the dataset is likely stale (a hint, not a verdict).", strings.Join(chs, ", "), *d.DatasetChannel)
}

// classifyReach reads a failure to find or reach the device: no
// candidate, a passcode the device's key confirmation refuted, a PASE
// StatusReport, an acknowledged or unanswered PBKDFParamRequest.
func classifyReach(r *Report, st *Step, has func(ErrorKind) bool, note func(string, ...any)) (Code, bool) {
	stage := has(KindNoDevice) || has(KindPASEUnreachable) || has(KindPasscodeMismatch) ||
		(st != nil && (st.Name == stepPASE || strings.HasPrefix(st.Name, stepDiscovery)))
	pase := wirePASE(r)
	if !stage && !pase.sent {
		return "", false
	}
	mismatch := has(KindPasscodeMismatch)
	cands := pairingBody(r).Discovery.Candidates
	for i := range cands {
		mismatch = mismatch || cands[i].Error.Has(KindPasscodeMismatch)
	}
	if mismatch {
		note("The device's PASE key confirmation (Pake2) did not verify against the setup code.")
		return CodePasscodeMismatch, true
	}
	if pase.answered {
		if !stage {
			// PASE went through: a later step failed, and what a losing
			// race candidate answered says nothing about it.
			return "", false
		}
		note("The device answered PBKDFParamRequest; the PASE handshake stopped before it completed.")
		return CodePASENoResponse, true
	}
	if pase.status != nil {
		note("The device answered PBKDFParamRequest with StatusReport general %d, protocol code %d.", pase.status.General, pase.status.Code)
		if pase.status.Code == scBusy {
			return CodeDeviceBusy, true
		}
		return CodePASERefused, true
	}
	if len(cands) == 0 && !pase.sent {
		return reachNoCandidate(r, note), true
	}
	for i := range cands {
		c := &cands[i]
		if c.CommissioningMode != nil && *c.CommissioningMode == 0 {
			note("Candidate %s advertises CM=0: it is not in commissioning mode.", nonEmpty(c.Instance, "?"))
			return CodeWindowClosed, true
		}
	}
	if !r.Environment.IPv6 && !pairingBody(r).Input.BLE && r.Environment.Error == "" && len(r.Environment.Interfaces) > 0 {
		note("No interface of the host is up with IPv6 and multicast.")
		return CodeHostNoIPv6, true
	}
	switch {
	case pase.sent && pase.acked:
		note("PBKDFParamRequest was acknowledged but not answered: the device is there and not listening for pairing.")
	case pase.sent:
		note("PBKDFParamRequest was sent %d time(s) and neither acknowledged nor answered.", pase.count)
	default:
		note("A candidate was found; no PASE answer was observed.")
	}
	return CodePASENoResponse, true
}

// reachNoCandidate is a search that found nothing: the host's own lack of
// IPv6 or BLE first, else the device.
func reachNoCandidate(r *Report, note func(string, ...any)) Code {
	env := r.Environment
	if !env.IPv6 && env.Error == "" && len(env.Interfaces) > 0 && !pairingBody(r).Input.BLE {
		note("No interface of the host is up with IPv6 and multicast.")
		return CodeHostNoIPv6
	}
	// A QR code whose discovery capabilities name BLE alone (bit 1) on a
	// host without BLE.
	if pairingBody(r).Input.Capabilities != nil && *pairingBody(r).Input.Capabilities&0x06 == 0x02 && !env.BLE {
		note("The code's discovery capabilities name BLE only, and no BLE central is configured.")
		return CodeHostNoBLE
	}
	note("The search found no candidate.")
	return CodeDeviceNotFound
}

// paseWire is what the messages say about PASE.
type paseWire struct {
	sent, acked, answered bool
	count                 int
	status                *StatusReport
}

// wirePASE reads the attempt's PBKDFParamRequests, their acknowledgements
// and the device's answers on the unsecured sessions.
func wirePASE(r *Report) paseWire {
	var w paseWire
	requests := map[string]map[uint32]bool{} // peer → counters
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Session != SessionUnsecured || m.ProtocolID != 0 {
			continue
		}
		switch {
		case m.Direction == Outbound && m.Opcode == opPBKDFParamRequest:
			w.sent = true
			w.count++
			if requests[m.Peer] == nil {
				requests[m.Peer] = map[uint32]bool{}
			}
			requests[m.Peer][m.Counter] = true
		case m.Direction == Inbound && requests[m.Peer] != nil:
			if m.HasAck && requests[m.Peer][m.AckFor] {
				w.acked = true
			}
			switch m.Opcode {
			case opPBKDFParamResponse, opPake2:
				w.answered = true
			case opStatusReport:
				if m.Status != nil && m.Status.General != 0 && w.status == nil && !w.answered {
					s := *m.Status
					w.status = &s
				}
			}
		}
	}
	return w
}

// sigmaWire is what the messages say about the operational CASE.
type sigmaWire struct {
	sent, answered, noSharedRoot bool
	count                        int
	// status is the last error StatusReport other than NoSharedRoot.
	status *StatusReport
}

// wireSigma reads the attempt's Sigma1s and their answers.
func wireSigma(r *Report) sigmaWire {
	var w sigmaWire
	peers := map[string]bool{}
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Session != SessionUnsecured || m.ProtocolID != 0 {
			continue
		}
		switch {
		case m.Direction == Outbound && m.Opcode == opSigma1:
			w.sent = true
			w.count++
			peers[m.Peer] = true
		case m.Direction == Inbound && peers[m.Peer]:
			switch m.Opcode {
			case opSigma2, opSigma2Resume:
				w.answered = true
			case opStatusReport:
				switch {
				case m.Status == nil || m.Status.General == 0:
				case m.Status.Code == scNoSharedRoot:
					w.noSharedRoot = true
				default:
					w.status = m.Status
				}
			}
		}
	}
	return w
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
