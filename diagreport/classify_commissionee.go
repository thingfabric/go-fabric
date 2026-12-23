// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Copyright 2019 Nest Labs, Inc, Copyright 2025 NXP, Apache-2.0.

package diagreport

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The commissioning command names a device-side report records
// ([Command].Name) and the classifier reads.
const (
	cmdArmFailSafe              = "ArmFailSafe"
	cmdCommissioningComplete    = "CommissioningComplete"
	cmdAttestationRequest       = "AttestationRequest"
	cmdCertificateChainRequest  = "CertificateChainRequest"
	cmdCSRRequest               = "CSRRequest"
	cmdAddTrustedRootCert       = "AddTrustedRootCertificate"
	cmdAddNOC                   = "AddNOC"
	cmdAddOrUpdateWiFiNetwork   = "AddOrUpdateWiFiNetwork"
	cmdAddOrUpdateThreadNetwork = "AddOrUpdateThreadNetwork"
	cmdConnectNetwork           = "ConnectNetwork"
)

// The device-side end causes the classifier reads ([Commissionee].End).
const (
	endTimer          = "timer-expired"
	endCumulative     = "max-cumulative"
	endDisarmed       = "disarmed"
	endFailedAttempts = "failed-attempts"
)

// stage is how far the commissioner got: the furthest commissioning
// command the node answered with success, then CASE.
type stage int

const (
	stageNone stage = iota
	stageEarly
	stageAttestation
	stageBeforeNOC
	stageNOC
	stageNetworkAdded
	stageConnected
	stageSigma1
	stageOperational
)

var stageNames = [...]string{"PASE only", "ArmFailSafe or regulatory config", "attestation", "CSR or root certificate", "AddNOC", "network added", "network joined", "Sigma1", "CASE on the new fabric"}

// stageOf is the stage a successful command reaches.
func stageOf(name string) stage {
	switch name {
	case cmdAttestationRequest, cmdCertificateChainRequest:
		return stageAttestation
	case cmdCSRRequest, cmdAddTrustedRootCert:
		return stageBeforeNOC
	case cmdAddNOC:
		return stageNOC
	case cmdAddOrUpdateWiFiNetwork, cmdAddOrUpdateThreadNetwork:
		return stageNetworkAdded
	case cmdConnectNetwork:
		return stageConnected
	}
	return stageEarly
}

// bleError reports a BTP close reason that is a transport failure: every
// reason but the central's unsubscribe and the node's own close.
func bleError(reason string) bool {
	return reason != "" && reason != bleCentralUnsubscribed && reason != bleAppClosed
}

// radio is the attempt's radio state, the classifier's third axis: "ip",
// "ble-not-connected", "ble-up" or "ble-closed:<reason>".
type radio struct {
	ble       bool
	connected bool
	closed    *BLEEvent
}

func (rd radio) String() string {
	switch {
	case !rd.ble:
		return "ip"
	case !rd.connected:
		return "ble-not-connected"
	case rd.closed == nil:
		return "ble-up"
	}
	return "ble-closed:" + rd.closed.Reason
}

// failedBefore reports a BTP connection that closed on a transport
// failure before t (any time when t is zero).
func (rd radio) failedBefore(t time.Time) bool {
	return rd.closed != nil && bleError(rd.closed.Reason) && (t.IsZero() || !rd.closed.At.After(t))
}

func radioOf(c *Commissionee, a *PASEAttempt) radio {
	rd := radio{ble: (a != nil && a.Transport == "ble") || (a == nil && slices.Contains(c.Window.Transports, "ble"))}
	if a != nil && a.Transport != "ble" {
		// An attempt over IP has no radio state: a central's events while
		// it ran are the window's (WindowBLE).
		return rd
	}
	for i := range c.BLE {
		e := &c.BLE[i]
		rd.ble = true
		switch e.Kind {
		case "connected":
			rd.connected = true
		case "closed":
			rd.connected = true
			rd.closed = e
		}
	}
	return rd
}

// classifyCommissionee is the device side's code and evidence: the
// matrix (last commissioning command answered with success) × (how the
// fail-safe or the attempt ended) × (radio state).
func classifyCommissionee(r *Report) (code Code, evidence []string, extra []StepHint) {
	var ev []string
	note := func(format string, args ...any) { ev = append(ev, fmt.Sprintf(format, args...)) }
	c := r.Commissionee
	if c == nil {
		return CodeInternal, []string{"The device-side report has no commissionee body."}, nil
	}
	var a *PASEAttempt
	if n := len(c.Attempts); n > 0 {
		a = &c.Attempts[n-1]
	}
	rd := radioOf(c, a)
	note("Radio: %s.", rd)
	if c.End != "" {
		note("The attempt ended: %s.", c.End)
	}
	if c.AdminVendorID == nil {
		note("The controller's ecosystem is unknown to the device: only AddNOC names its vendor.")
	} else {
		note("AddNOC named admin vendor 0x%04X (ecosystem %s).", *c.AdminVendorID, nonEmpty(c.Ecosystem, "unknown"))
	}
	switch c.End {
	case "revoked", "shutdown", "restart", "host-closed", "replaced", "blocked":
		note("Cancelled on the device side (%s), not by the controller.", c.End)
		return CodeCancelled, ev, nil
	}
	if r.Outcome == OutcomeCancelled {
		note("The attempt was cancelled.")
		return CodeCancelled, ev, nil
	}
	if !armed(c) {
		code := classifyBeforeFailSafe(c, a, rd, note)
		return code, ev, nil
	}
	code, extra = classifyWithFailSafe(c, rd, note)
	return code, ev, extra
}

// armed reports a fail-safe the attempt armed.
func armed(c *Commissionee) bool {
	for i := range c.FailSafe {
		if c.FailSafe[i].Event != FailSafeEnded {
			return true
		}
	}
	return false
}

// classifyBeforeFailSafe is the verdict before a fail-safe exists: the end
// is a PASE or a window event.
func classifyBeforeFailSafe(c *Commissionee, a *PASEAttempt, rd radio, note func(string, ...any)) Code {
	if c.End == endFailedAttempts || (a != nil && a.Reason == "locked-out") {
		reasons := make([]string, 0, len(c.Attempts))
		for i := range c.Attempts {
			reasons = append(reasons, nonEmpty(c.Attempts[i].Reason, nonEmpty(c.Attempts[i].FailSafeEnd, c.Attempts[i].Result)))
		}
		note("The window closed after %d failed attempts: %s.", max(c.Window.Failures, len(c.Attempts)), strings.Join(reasons, ", "))
		return CodeWindowClosedAfterFailures
	}
	if a == nil {
		if rd.connected {
			note("A central connected over BLE, and the BTP session did not carry a PASE request.")
			if rd.closed != nil {
				note("The BLE connection closed: %s.", rd.closed.Reason)
			}
			return CodeBLETransportFailed
		}
		if rd.ble {
			note("BLE advertised; no central connected (ble-not-connected).")
		}
		switch q := c.Advertisement.Queries; {
		case q == nil:
			note("Whether a controller looked for the commissionable record is unknown.")
		case q.Count == 0:
			note("The responder answered no query for the commissionable service.")
		default:
			note("The responder answered %d queries for the commissionable service — a hint that a browser was on the link, not that this controller looked for this device.", q.Count)
		}
		return CodeControllerNeverConnected
	}
	note("PASE attempt over %s: last sent %s, last received %s, %s (%s).", a.Transport, nonEmpty(a.LastSent, "nothing"), nonEmpty(a.LastReceived, "nothing"), a.Result, nonEmpty(a.Reason, "no reason"))
	switch a.Reason {
	case "peer-rejected-confirmation":
		note("The controller answered our Pake2 with InvalidParam instead of Pake3: it could not verify the device's confirmation, which is how a wrong setup code shows.")
		return CodePasscodeAttempts
	case "confirmation-mismatch":
		note("The controller's Pake3 did not verify: the setup code it used does not match.")
		return CodePasscodeAttempts
	case "malformed", "invalid":
		note("The device refused the controller's PASE message as invalid: a controller protocol error.")
		return CodeInternal
	case "no-request":
		if rd.failedBefore(time.Time{}) {
			note("The BTP session failed before a PASE request: %s.", rd.closed.Reason)
			return CodeBLETransportFailed
		}
		return CodePASEAbandoned
	}
	if a.LastSent == "Pake2" && rd.failedBefore(time.Time{}) {
		note("After our Pake2 the BLE connection failed: %s.", rd.closed.Reason)
		return CodeBLETransportFailed
	}
	if a.Transport == "ble" && rd.failedBefore(time.Time{}) && a.LastReceived == "" {
		return CodeBLETransportFailed
	}
	return CodePASEAbandoned
}

// classifyWithFailSafe is the verdict with a fail-safe: the furthest
// command answered with success × the fail-safe's end × the radio.
func classifyWithFailSafe(c *Commissionee, rd radio, note func(string, ...any)) (Code, []StepHint) {
	st, code := furthestStage(c, note)
	if code != "" {
		return code, nil
	}
	end, endAt := c.End, time.Time{}
	for i := range c.FailSafe {
		if e := &c.FailSafe[i]; e.Event == FailSafeEnded {
			end, endAt = e.Cause, e.At
		}
	}
	note("Furthest step the controller completed: %s; the fail-safe ended: %s.", stageNames[st], nonEmpty(end, "not yet"))
	timerEnd := end == endTimer || end == endCumulative
	if timerEnd && st < stageConnected && rd.failedBefore(endAt) {
		note("The BLE connection failed (%s) before the fail-safe timer ended the attempt.", rd.closed.Reason)
		return CodeBLETransportFailed, nil
	}
	sub := end
	if !c.PASEClosedByPeer.IsZero() && (endAt.IsZero() || !c.PASEClosedByPeer.After(endAt)) && st < stageSigma1 {
		sub = "session-closed"
	}
	return stageCode(c, st, end, sub, note)
}

// furthestStage is the furthest stage the controller completed, or the
// code of a command or a network join that failed on the way.
func furthestStage(c *Commissionee, note func(string, ...any)) (stage, Code) {
	st := stageNone
	for i := range c.Commands {
		cmd := &c.Commands[i]
		switch {
		case cmd.Name == cmdAddNOC && !cmd.OK():
			note("AddNOC was answered with status %s.", commandStatus(cmd))
			return st, CodeNOCRejected
		case cmd.Name == cmdCommissioningComplete && !cmd.OK():
			note("CommissioningComplete was refused (%s): the sub-case refused.", commandStatus(cmd))
			return st, CodeCommissioningCompleteMissing
		case cmd.Name == cmdConnectNetwork && !cmd.OK():
			if code := networkCode(cmd.Code, cmd.ErrorValue, cmd.DebugText, note); code != "" {
				return st, code
			}
		case cmd.OK():
			if s := stageOf(cmd.Name); s > st {
				st = s
			}
		}
	}
	if n := len(c.Network); n > 0 && c.Network[n-1].Status != 0 {
		last := &c.Network[n-1]
		if code := networkCode(&last.Status, last.ErrorValue, last.DebugText, note); code != "" {
			return st, code
		}
	}
	if !c.Operational.Sigma1At.IsZero() && st < stageSigma1 {
		st = stageSigma1
	}
	if !c.Operational.CASEAt.IsZero() {
		st = stageOperational
	}
	return st, ""
}

// stageCode is the code for the furthest stage, the fail-safe's end and
// its sub-signal.
func stageCode(c *Commissionee, st stage, end, sub string, note func(string, ...any)) (Code, []StepHint) {
	switch st {
	case stageNone, stageEarly:
		note("Sub-signal: %s.", sub)
		return CodeControllerStoppedEarly, nil
	case stageAttestation:
		if end == endDisarmed && extendedAfter(c) {
			sub = "disarmed-after-extension"
		}
		note("Sub-signal: %s.", sub)
		if sub == endTimer || sub == endCumulative {
			note("The controller fell silent after the attestation (lost contact, or it stopped without disarming).")
		}
		switch sub {
		case "disarmed-after-extension":
			// chip's commissioner, with an attestation delegate, extends the
			// fail-safe while it asks the user (CHIPDeviceController.cpp:1652-1657,
			// :1808-1828 at 043d5633).
			note("The controller extended the fail-safe after reading the attestation and then disarmed it: the pattern chip's commissioner shows when it asks the user whether to accept a device it does not trust — not a verdict the device can see.")
			return CodeControllerStoppedAfterAttestation, []StepHint{hintControllerAllowTest}
		case endDisarmed:
			// A commissioner disarms when a step fails: chip's AutoCommissioner
			// moves a failed step to kCleanup (controller/AutoCommissioner.cpp:477-480),
			// whose step is CleanupCommissioning (CHIPDeviceController.cpp:4652-4653;
			// the fallback when the delegate itself fails is :2469-2477), which
			// sends ArmFailSafe(0) when the failure was before network setup
			// (:2354-2361) at 043d5633; ControllerCommissioningFlow.ts:477, :1153
			// at effbe2151.
			note("The controller disarmed the fail-safe after reading the attestation: a deliberate stop, which is what chip's and matter.js's commissioners do when a step fails.")
			return CodeControllerStoppedAfterAttestation, []StepHint{hintControllerAllowTest}
		}
		return CodeControllerStoppedAfterAttestation, nil
	case stageBeforeNOC:
		note("Sub-signal: %s.", sub)
		return CodeControllerStoppedBeforeNOC, nil
	case stageNOC:
		if end == endDisarmed {
			note("The controller disarmed the fail-safe after AddNOC: a deliberate stop, not a failure to connect.")
			return CodeControllerStoppedEarly, nil
		}
		note("Sub-signal: %s.", sub)
		return CodeControllerNeverOperational, nil
	case stageNetworkAdded:
		note("The controller added a network but sent no ConnectNetwork (%s).", sub)
		return CodeNetworkProvisioningAbandoned, nil
	case stageConnected:
		if h := c.Handover; h != nil && h.AddressAt.IsZero() {
			note("The device joined the network but the host had no usable IPv6 address afterwards.")
			return CodeNetworkIPFailed, nil
		}
		note("The device joined the network; no CASE Sigma1 arrived (%s).", sub)
		return CodeControllerNeverOperational, nil
	case stageSigma1:
		if f := c.Operational.CASEFailure; f != nil {
			note("The CASE responder answered Sigma1 with status (general %d, code %d).", f.General, f.Code)
			return CodeInternal, nil
		}
		note("A CASE Sigma1 arrived but the handshake never finished (%s).", sub)
		return CodeControllerNeverOperational, nil
	case stageOperational:
	}
	note("CASE on the new fabric was established; no CommissioningComplete (%s).", sub)
	return CodeCommissioningCompleteMissing, nil
}

// extendedAfter reports an ArmFailSafe with a new expiry the node answered
// with success after the AttestationRequest: the controller kept the
// attempt alive past the attestation. The commands' order decides, not
// their times, which a clock may not tell apart.
func extendedAfter(c *Commissionee) bool {
	attested := false
	for i := range c.Commands {
		cmd := &c.Commands[i]
		switch {
		case cmd.Name == cmdAttestationRequest && cmd.OK():
			attested = true
		case attested && cmd.Name == cmdArmFailSafe && cmd.OK() && (cmd.ExpirySeconds == nil || *cmd.ExpirySeconds > 0):
			return true
		}
	}
	return false
}

// commandStatus is a command's answer as text.
func commandStatus(c *Command) string {
	if c.IMStatus != 0 {
		return fmt.Sprintf("IM 0x%02X", c.IMStatus)
	}
	if c.Code != nil {
		return strconv.FormatUint(uint64(*c.Code), 10)
	}
	return "success"
}

// The IEEE 802.11 reason codes the classifier groups (chip's grouping
// in its Linux wpa_supplicant driver, and verdict 2 for the
// four-way-handshake timeout of a wrong WPA2 passphrase).
var (
	wifiAuthReasons = map[int32]bool{2: true, 3: true, 15: true, 23: true}
	wifiAPReasons   = map[int32]bool{4: true, 5: true, 8: true, 12: true, 34: true}
)

// networkCode is the device-side network code of a failed join: from a
// typed NetworkingStatus, else from the driver's reason in errorValue;
// "" for a success.
func networkCode(status *uint8, errValue *int32, debug string, note func(string, ...any)) Code {
	if status == nil || *status == 0 {
		return ""
	}
	note("The Wi-Fi join failed: NetworkingStatus %d, error value %s, %q.", *status, optInt(errValue), debug)
	switch *status {
	case ncNetworkNotFound:
		return CodeNetworkNotFound
	case ncAuthFailure:
		return CodeNetworkAuthFailed
	case ncUnsupportedSecurity, ncRegulatoryError:
		return CodeNetworkUnsupported
	case ncIPBindFailed:
		return CodeNetworkIPFailed
	}
	if errValue != nil {
		reason := *errValue
		if reason < 0 {
			reason = -reason
		}
		switch {
		case wifiAuthReasons[reason]:
			note("Reason %d is an authentication failure — most likely the password.", reason)
			return CodeNetworkAuthFailed
		case wifiAPReasons[reason]:
			note("Reason %d is on the access point's side.", reason)
		}
	}
	return CodeNetworkConnectFailed
}

func optInt(v *int32) string {
	if v == nil {
		return "none"
	}
	return strconv.Itoa(int(*v))
}
