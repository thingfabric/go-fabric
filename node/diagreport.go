// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/bridgeseam"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/store"
)

// The bounds of the device-side recorder.
const (
	// paseIdle ends a PASE attempt that has not established a session and
	// heard nothing for this long: the PASE establishment bound
	// (bridge pairingClaimTimeout), which the bridge notices lazily.
	paseIdle = 60 * time.Second
	// subscriptionWait is how long a commissioned attempt waits for the
	// first subscription on the new fabric before its report is kept.
	subscriptionWait = 30 * time.Second
	// addressPoll paces the check for a usable IPv6 address after a
	// successful Wi-Fi join, up to addressWait.
	addressPoll = time.Second
	addressWait = 30 * time.Second
	// windowRing is how many log records at Info and above the recorder
	// keeps while a window is open and no attempt runs; an attempt
	// captures down to Debug from its start, the ring before it included.
	windowRing = 200
)

// The node's diagnostic report store keys and log messages
// (internal/diagrecord.Keeper): the index at "node.diagreport.index",
// each report at "node.diagreport.report.<id>", and the marker of an
// attempt running under an armed fail-safe at "node.diagreport.running",
// which a restart turns into a cancelled report.
const (
	nodeReportKeys = "node.diagreport."
	nodeReportLogs = "matter.node.diagreport"
	runningKey     = "node.diagreport.running"
)

// pairRecorder is the node's commissionee recorder (concept v14 §D.2,
// device side): one per commissioning window, cutting one report per
// attempt in it — from a central's BLE connection or a PBKDFParamRequest
// to the end of the fail-safe that followed — and one for a window that
// closed without an attempt to blame (no controller came; too many
// failures). It hears the bridge's PASE and CASE responders, the invoke
// path, the fail-safe and the Wi-Fi server through internal/pairsignal,
// the window through the facade's transition, and the sessions through
// sessionEvents. Every signal only records under mu; finishing a report
// runs on the recorder's own queue.
type pairRecorder struct {
	n     *Node
	clk   Clock
	hub   *diagrecord.Hub
	keep  *diagrecord.Keeper
	log   *slog.Logger
	queue *recorderQueue

	mu sync.Mutex
	// id is the report being recorded, the capture's binding.
	id string
	// capturing reports that the recorder is in the hub.
	capturing bool
	win       *diagreport.Window
	adv       diagreport.Advertisement
	// past are the window's earlier attempts, for the window's report.
	past []diagreport.PASEAttempt
	cur  *attemptRec
	// winBLE are BLE events that belong to no BLE attempt (WindowBLE).
	winBLE []diagreport.BLEEvent
	logs   diagrecord.Bounded[diagreport.LogRecord]
	// base are the window's secrets (the passcode, its codes), extra an
	// attempt's (Wi-Fi credentials); scrub is both.
	base, extra []string
	scrub       *strings.Replacer
	timer       clock.Timer
	stopped     bool
}

// attemptRec is the attempt running in the window.
type attemptRec struct {
	start    time.Time
	pase     diagreport.PASEAttempt
	hasPASE  bool
	failSafe []diagreport.FailSafeEvent
	commands []diagreport.Command
	network  []diagreport.NetworkConnect
	ble      []diagreport.BLEEvent
	handover *diagreport.Handover
	op       diagreport.Operational
	admin    *uint16
	fabric   uint8
	closed   time.Time
	armed    bool
	end      string
	// waiting marks a commissioned attempt waiting for its first
	// subscription.
	waiting bool
	// polling marks the address check after a join running.
	polling bool
}

// newPairRecorder is the node's recorder over its keeper.
func newPairRecorder(n *Node, hub *diagrecord.Hub, keep *diagrecord.Keeper) *pairRecorder {
	return &pairRecorder{n: n, clk: n.Clock(), hub: hub, keep: keep, log: n.logger, queue: newRecorderQueue(), scrub: diagrecord.Secrets(nil)}
}

// ReportID implements diagrecord.Capturer.
func (rec *pairRecorder) ReportID() string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.id
}

// Secrets implements diagrecord.Capturer.
func (rec *pairRecorder) Secrets() *strings.Replacer {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.scrub
}

// Capture implements diagrecord.Capturer.
func (rec *pairRecorder) Capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.logs.Add(diagrecord.LogRecord(rec.scrub, at, level, msg, attrs))
}

// addSecretsLocked adds an attempt's secret values to the scrubber.
func (rec *pairRecorder) addSecretsLocked(values ...string) {
	rec.extra = append(rec.extra, values...)
	rec.scrub = diagrecord.Secrets(append(append([]string(nil), rec.base...), rec.extra...))
}

// windowSecrets are the node's own onboarding data — the configured
// passcode and the codes of the window open now — which the capture must
// never hold (fact note §5 item 1).
func (n *Node) windowSecrets() []string {
	var out []string
	if p := n.cfg.Commissioning.Passcode; p != 0 {
		out = append(out, strconv.FormatUint(uint64(p), 10), fmtPasscode(p))
	}
	if codes, ok := n.WindowCodes(); ok {
		out = append(out, codes.QR, strings.TrimPrefix(codes.QR, "MT:"), codes.Manual, strings.ReplaceAll(codes.Manual, "-", ""))
	}
	if p, err := n.SetupPayload(); err == nil {
		out = append(out, p.QR, strings.TrimPrefix(p.QR, "MT:"), p.Manual, strings.ReplaceAll(p.Manual, "-", ""))
	}
	return out
}

// fmtPasscode is p zero-padded to eight digits.
func fmtPasscode(p uint32) string {
	s := strconv.FormatUint(uint64(p), 10)
	return strings.Repeat("0", max(0, 8-len(s))) + s
}

// startCaptureLocked begins a report: a new id, an empty log, the
// recorder in the hub — for an attempt (attempt) down to Debug, for a
// window with no attempt running at Info into a short ring, so an open
// window does not turn the node's Debug logging on for its whole life.
func (rec *pairRecorder) startCaptureLocked(attempt bool) {
	rec.id = diagrecord.NewReportID()
	level := slog.LevelInfo
	rec.logs = diagrecord.Ring[diagreport.LogRecord](windowRing)
	if attempt {
		level, rec.logs = slog.LevelDebug, diagrecord.Bounded[diagreport.LogRecord]{}
	}
	if rec.hub != nil {
		rec.capturing = true
		rec.hub.AddAt(rec, level)
	}
}

// captureAttemptLocked moves a window's capture to an attempt's: down to
// Debug from here, the window's ring kept as the log's start.
func (rec *pairRecorder) captureAttemptLocked() {
	ring := rec.logs.Items()
	rec.logs = diagrecord.Bounded[diagreport.LogRecord]{}
	for i := range ring {
		rec.logs.Add(ring[i])
	}
	if rec.hub != nil {
		rec.capturing = true
		rec.hub.AddAt(rec, slog.LevelDebug)
	}
}

// stopCaptureLocked leaves the hub when no window is open and no attempt
// runs.
func (rec *pairRecorder) stopCaptureLocked() {
	if rec.capturing && rec.win == nil && rec.cur == nil && rec.hub != nil {
		rec.capturing = false
		rec.hub.Remove(rec)
	}
}

// window records a window transition: an open starts the window's
// recording, a close ends it with its reason.
//
// st is the state the transition left (bridge.CommissioningWindow's
// transition hook), not the window's live state: a later transition —
// an administrator's window replacing the node's own — may have moved
// that before this runs.
func (rec *pairRecorder) window(win *bridge.CommissioningWindow, st bridge.WindowState, h *commissioningHost) {
	secrets := rec.n.windowSecrets()
	now := rec.clk.Now()
	var snap WindowSnapshot
	onBLE := false
	if st.Open {
		snap = h.snapshot(win)
		if st.Own && h.ble && h.fabrics != nil {
			n, err := h.fabrics.count(context.WithoutCancel(rec.n.life))
			onBLE = err == nil && n == 0
		}
	}
	instance := bridgeseam.Of(rec.n.br).CommissionableInstance()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	if st.Open {
		if rec.win == nil {
			rec.win = &diagreport.Window{Opened: now}
			rec.past = nil
			if rec.cur == nil {
				rec.startCaptureLocked(false)
				rec.winBLE = nil
			}
		}
		rec.base = secrets
		rec.scrub = diagrecord.Secrets(append(append([]string(nil), rec.base...), rec.extra...))
		w := rec.win
		w.Kind, w.TimeoutS, w.Transports = "basic", uint32(st.Timeout/time.Second), []string{"ip"} //nolint:gosec // the bridge bounds a window to 48 h (MaxCommissioningTimeout)
		w.OpenerFabric, w.OpenerVendorID, w.Discriminator = 0, 0, nil
		if !st.Own {
			if !st.Administrator.AdminFabricIsNull {
				w.OpenerFabric = uint8(st.Administrator.AdminFabricIndex)
			}
			if !st.Administrator.AdminVendorIsNull {
				w.OpenerVendorID = uint16(st.Administrator.AdminVendorID)
			}
			if st.SuppliedVerifier {
				w.Kind = "enhanced"
				w.Discriminator = new(st.Discriminator)
			}
		}
		rec.adv = diagreport.Advertisement{
			DNSSD: snap.CommissioningMode != 0, CommissioningMode: snap.CommissioningMode, Discriminator: new(snap.Discriminator),
			VendorID: uint16(h.advert.VendorID), ProductID: h.advert.ProductID,
		}
		rec.adv.Instance = instance
		if onBLE {
			rec.adv.BLE = true
			w.Transports = append(w.Transports, "ble")
		}
		return
	}
	if rec.win == nil {
		return
	}
	rec.win.Closed, rec.win.CloseReason = now, string(st.CloseReason)
	if rec.cur != nil {
		if !rec.cur.armed {
			// PASE had not established a session: the window's close ends
			// it (a commissioning under a fail-safe outlives the window).
			rec.cur.end = rec.win.CloseReason
			rec.finishLocked()
		}
		return
	}
	switch st.CloseReason {
	case bridge.WindowClosedTimeout, bridge.WindowClosedFailedAttempts:
		rec.finishWindowLocked()
	default:
		rec.win = nil
		rec.stopCaptureLocked()
	}
}

// signal records one pairsignal event.
func (rec *pairRecorder) signal(e pairsignal.Event) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	if e.At.IsZero() {
		e.At = rec.clk.Now()
	}
	switch e.Kind {
	case pairsignal.BTP:
		rec.btpLocked(e)
	case pairsignal.PASEReceived, pairsignal.PASEReplied, pairsignal.PASEFailed, pairsignal.PASEPeerStatus, pairsignal.PASEClaimExpired, pairsignal.PASERefused:
		rec.paseLocked(e)
	case pairsignal.FailSafeArmed, pairsignal.FailSafeEnded:
		rec.failSafeLocked(e)
	case pairsignal.Command:
		rec.commandLocked(e)
	case pairsignal.WiFiConnect:
		rec.wifiLocked(e)
	case pairsignal.PeerClosedSession:
		if a := rec.cur; a != nil && e.PASE && a.closed.IsZero() {
			a.closed = e.At
		}
	case pairsignal.Secret:
		if rec.capturing && len(e.Secret) > 0 {
			rec.addSecretsLocked(credentialForms(e.Secret)...)
		}
	case pairsignal.Sigma1Received:
		// Only after AddNOC: before it a Sigma1 is another fabric's — a
		// multi-admin commissioning while an earlier fabric reconnects.
		// The responder does not know the fabric at Sigma1 yet.
		if a := rec.cur; a != nil && a.armed && a.fabric != 0 && a.op.Sigma1At.IsZero() {
			a.op.Sigma1At = e.At
			if a.handover != nil && a.handover.Sigma1At.IsZero() {
				a.handover.Sigma1At = e.At
			}
		}
	case pairsignal.CASEFailed:
		if a := rec.cur; a != nil && a.armed && a.fabric != 0 && a.op.CASEFailure == nil {
			a.op.CASEFailure = &diagreport.StatusReport{General: e.General, ProtocolID: 0, Code: e.Code}
		}
	case pairsignal.SubscriptionEstablished, pairsignal.ReportDelivered, pairsignal.SubscriptionEnding,
		pairsignal.SubscriptionClosed, pairsignal.FabricClosing, pairsignal.DNSSD, pairsignal.Sigma1Resolved:
		// The reachability recorder's signals (diagreport_reach.go).
	case pairsignal.Interaction, pairsignal.InteractionRefused, pairsignal.EndpointsNamed:
		// The composition and command recorders' signals
		// (diagreport_comp.go, diagreport_cmd.go).
	case pairsignal.OTAQuery, pairsignal.OTAApply, pairsignal.OTANotify, pairsignal.OTAReason, pairsignal.OTALookup,
		pairsignal.OTAState, pairsignal.OTARequestorQuery, pairsignal.OTARequestorApply, pairsignal.OTADownload,
		pairsignal.OTARequestorEvent:
		// The ota recorder's signals (diagreport_ota.go).
	}
}

// beginLocked starts an attempt at e.
func (rec *pairRecorder) beginLocked(e pairsignal.Event) *attemptRec {
	if rec.cur != nil {
		return rec.cur
	}
	if rec.win == nil {
		// An attempt outside a recorded window (a PASE request after the
		// window closed): recorded on its own.
		rec.startCaptureLocked(true)
	} else {
		rec.captureAttemptLocked()
	}
	a := &attemptRec{start: e.At}
	a.pase = diagreport.PASEAttempt{Start: e.At, Peer: e.Peer, Transport: nonEmptyString(e.Transport, "ip"), Result: diagreport.AttemptRunning}
	rec.cur = a
	rec.armIdleLocked()
	return a
}

// btpLocked records a BLE connection event.
func (rec *pairRecorder) btpLocked(e pairsignal.Event) {
	ev := diagreport.BLEEvent{At: e.At, Kind: e.Stage, Peer: e.Peer, Versions: e.Versions, RequestMTU: e.MTU, LinkMTU: e.LinkMTU, Window: e.Window, SegmentSize: e.SegmentSize, Reason: e.Cause}
	a := rec.cur
	if a == nil && e.Stage == "connected" {
		a = rec.beginLocked(e)
		a.pase.Transport = "ble"
	}
	if a == nil || a.pase.Transport != "ble" {
		// A central's event while no BLE attempt runs — a stray connect
		// or drop while an attempt runs over IP: the window's evidence,
		// never the attempt's radio state.
		if rec.win != nil && len(rec.winBLE) < 64 {
			rec.winBLE = append(rec.winBLE, ev)
		}
		return
	}
	if len(a.ble) < 64 {
		a.ble = append(a.ble, ev)
	}
	if e.Stage != "closed" {
		return
	}
	if a.handover != nil && a.handover.BLEClosedAt.IsZero() {
		a.handover.BLEClosedAt, a.handover.BLECloseReason = e.At, e.Cause
	}
	if !a.hasPASE {
		a.pase.Result, a.pase.Reason, a.end = diagreport.AttemptAbandoned, "no-request", "ble-closed"
		rec.finishLocked()
	}
}

// paseStages name the bridge's PASE stages (bridge/securechannel.go
// handlePase) by their opcode names.
var paseStages = map[string]string{"pbkdf_param_req": "PBKDFParamRequest", "pake1": "Pake1", "pake3": "Pake3"}

// opcodeNames name the PASE messages the recorder notes.
var opcodeNames = map[uint8]string{0x20: "PBKDFParamRequest", 0x21: "PBKDFParamResponse", 0x22: "Pake1", 0x23: "Pake2", 0x24: "Pake3", 0x40: "StatusReport"}

// paseLocked records a PASE responder event (fact note §1.3).
func (rec *pairRecorder) paseLocked(e pairsignal.Event) {
	if e.Kind == pairsignal.PASERefused {
		if rec.win != nil {
			rec.past = append(rec.past, diagreport.PASEAttempt{Start: e.At, End: e.At, Peer: e.Peer, Transport: nonEmptyString(e.Transport, "ip"), Result: diagreport.AttemptRefused, Reason: e.Cause})
			if len(rec.past) > 64 {
				rec.past = rec.past[1:]
			}
		}
		return
	}
	if name, ok := paseStages[e.Stage]; ok {
		e.Stage = name
	}
	a := rec.cur
	if a == nil {
		if e.Kind != pairsignal.PASEReceived {
			return
		}
		a = rec.beginLocked(e)
	}
	if a.armed {
		return
	}
	rec.armIdleLocked()
	p := &a.pase
	switch e.Kind {
	case pairsignal.PASEReceived:
		if e.Stage == "PBKDFParamRequest" && a.hasPASE && p.LastReceived != "" {
			// A new request: the previous handshake was abandoned.
			p.Result, p.Reason, a.end = diagreport.AttemptAbandoned, "timer", "pase-restarted"
			rec.finishLocked()
			a = rec.beginLocked(e)
			p = &a.pase
		}
		a.hasPASE = true
		p.LastReceived = e.Stage
		if p.Peer == "" || p.Transport == "ip" {
			p.Peer = e.Peer
		}
	case pairsignal.PASEReplied:
		p.LastSent = nonEmptyString(opcodeNames[e.Opcode], e.Stage)
		if e.Opcode == 0x40 && p.LastReceived == "Pake3" {
			p.Result = diagreport.AttemptEstablished
		}
	case pairsignal.PASEFailed:
		p.LastSent, p.Result = "StatusReport", diagreport.AttemptFailed
		switch e.Cause {
		case "confirmation":
			p.Reason = "confirmation-mismatch"
		default:
			p.Reason = e.Cause
		}
		a.end = "pase-failed"
		rec.finishLocked()
	case pairsignal.PASEPeerStatus:
		p.LastReceived = "StatusReport"
		p.PeerStatus = &diagreport.StatusReport{General: e.General, ProtocolID: 0, Code: e.Code}
		if p.LastSent == "Pake2" {
			p.Result, p.Reason = diagreport.AttemptFailed, "peer-rejected-confirmation"
		} else {
			p.Result, p.Reason = diagreport.AttemptAbandoned, "peer-cancelled"
		}
		a.end = "pase-failed"
		rec.finishLocked()
	case pairsignal.PASEClaimExpired:
		if p.Result == diagreport.AttemptRunning {
			p.Result, p.Reason, a.end = diagreport.AttemptAbandoned, "timer", "pase-failed"
			rec.finishLocked()
		}
	default:
		// The other kinds are not PASE signals (signal routes them).
	}
}

// armIdleLocked (re)starts the PASE idle bound of the running attempt.
func (rec *pairRecorder) armIdleLocked() {
	if rec.timer != nil {
		rec.timer.Reset(paseIdle)
		return
	}
	rec.timer = rec.clk.AfterFunc(paseIdle, rec.idle)
}

// idle ends an attempt that went quiet before the fail-safe was armed.
func (rec *pairRecorder) idle() {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	a := rec.cur
	if a == nil || a.armed || rec.stopped {
		return
	}
	if a.pase.Result == diagreport.AttemptRunning {
		a.pase.Result, a.pase.Reason = diagreport.AttemptAbandoned, "timer"
		if !a.hasPASE {
			a.pase.Reason = "no-request"
		}
	}
	a.end = "pase-failed"
	rec.finishLocked()
}

// failSafeLocked records an arm, extension or end (fact note §1.4).
func (rec *pairRecorder) failSafeLocked(e pairsignal.Event) {
	a := rec.cur
	if a == nil {
		if e.Kind != pairsignal.FailSafeArmed || e.Cause != "pase" {
			// An arm over CASE outside a commissioning window, or an end
			// with nothing recorded: not a commissioning attempt.
			return
		}
		a = rec.beginLocked(e)
	}
	if e.Kind == pairsignal.FailSafeArmed {
		ev := diagreport.FailSafeEvent{At: e.At, Event: diagreport.FailSafeArmed, Via: e.Cause, Seconds: e.Seconds, FabricIndex: e.FabricIndex}
		if e.Extended {
			ev.Event = diagreport.FailSafeExtended
		}
		if !a.armed {
			a.armed = true
			if rec.timer != nil {
				rec.timer.Stop()
			}
			a.pase.Result = diagreport.AttemptEstablished
			rec.markRunningLocked("")
		}
		if len(a.failSafe) < 64 {
			a.failSafe = append(a.failSafe, ev)
		}
		return
	}
	ev := diagreport.FailSafeEvent{At: e.At, Event: diagreport.FailSafeEnded, Cause: e.Cause, FabricIndex: e.FabricIndex, FabricAdded: e.FabricAdded}
	if e.Cause != pairsignal.FailSafeTimer && e.Cause != pairsignal.FailSafeCumulative && e.Cause != pairsignal.FailSafeCommissioned {
		if !e.Expires.IsZero() {
			ev.RemainingMS = max(0, e.Expires.Sub(e.At).Milliseconds())
		}
		if !e.Cumulative.IsZero() {
			ev.CumulativeRemainingMS = max(0, e.Cumulative.Sub(e.At).Milliseconds())
		}
	}
	a.failSafe = append(a.failSafe, ev)
	a.end = e.Cause
	if e.Cause == pairsignal.FailSafeTimer && !a.closed.IsZero() {
		a.pase.FailSafeEnd = "session-closed"
	}
	if e.Cause == pairsignal.FailSafeCommissioned {
		// The marker now says commissioned: a restart in the wait for the
		// first subscription keeps a succeeded report, not a cancelled one.
		rec.markRunningLocked(pairsignal.FailSafeCommissioned)
		if !a.op.SubscriptionAt.IsZero() {
			rec.finishLocked()
			return
		}
		a.waiting = true
		rec.clk.AfterFunc(subscriptionWait, func() { rec.subscriptionTimeout(a) })
		return
	}
	rec.finishLocked()
}

// subscriptionTimeout keeps a commissioned attempt that no subscription
// followed: the first subscription is an observation, not a step that can
// fail the attempt (fact note §1.6).
func (rec *pairRecorder) subscriptionTimeout(a *attemptRec) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.cur == a && a.waiting {
		rec.finishLocked()
	}
}

// commandLocked records an answered commissioning command.
func (rec *pairRecorder) commandLocked(e pairsignal.Event) {
	a := rec.cur
	if a == nil {
		return
	}
	cmd, fabric, ok := commandOf(e, rec.addSecretsLocked)
	if !ok {
		return
	}
	if len(a.commands) < 128 {
		a.commands = append(a.commands, cmd)
	}
	switch {
	case cmd.Name == "AddNOC" && cmd.OK() && cmd.AdminVendorID != nil:
		a.admin, a.fabric = cmd.AdminVendorID, fabric
	case cmd.Name == "ConnectNetwork" && a.pase.Transport == "ble":
		if a.handover == nil {
			a.handover = &diagreport.Handover{Shape: "concurrent"}
		}
		if a.handover.ConnectNetworkAt.IsZero() {
			a.handover.ConnectNetworkAt = cmd.At
		}
	}
}

// wifiLocked records the Wi-Fi driver's connect result where the server
// received it — the NetworkCommissioning attributes are cleared on a
// rollback (fact note §3) — and, after a successful join, starts the
// check for a usable IPv6 address.
func (rec *pairRecorder) wifiLocked(e pairsignal.Event) {
	a := rec.cur
	if a == nil {
		return
	}
	nc := diagreport.NetworkConnect{At: e.At, ErrorValue: e.ErrorValue, DebugText: e.DebugText, DurationMS: e.Duration.Milliseconds()}
	if e.ClusterCode != nil {
		nc.Status = *e.ClusterCode
	}
	if len(a.network) < 32 {
		a.network = append(a.network, nc)
	}
	if nc.Status != 0 {
		return
	}
	if a.handover == nil {
		a.handover = &diagreport.Handover{Shape: "concurrent"}
	}
	if a.handover.ConnectNetworkAt.IsZero() {
		a.handover.ConnectNetworkAt = e.At
	}
	if !a.polling && a.handover.AddressAt.IsZero() {
		a.polling = true
		rec.queue.goTrack(func() { rec.pollAddress(a, e.At) })
	}
}

// pollAddress samples the host's interfaces until one that is up and
// multicast-capable carries IPv6, or addressWait passed, or the attempt
// ended.
func (rec *pairRecorder) pollAddress(a *attemptRec, since time.Time) {
	for {
		if diagrecord.Environment("", false, false).IPv6 {
			rec.addressed(a)
			return
		}
		rec.mu.Lock()
		done := rec.cur != a || rec.stopped || rec.clk.Now().Sub(since) > addressWait
		rec.mu.Unlock()
		if done {
			return
		}
		t := rec.clk.NewTimer(addressPoll)
		select {
		case <-t.C():
		case <-rec.queue.done:
			t.Stop()
			return
		}
	}
}

// addressed records that the host has an IPv6 address, for the attempt that
// still runs. One that ended has its report cut, which holds this very
// timeline and is encoded without mu.
func (rec *pairRecorder) addressed(a *attemptRec) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.cur == a && a.handover != nil && a.handover.AddressAt.IsZero() {
		a.handover.AddressAt = rec.clk.Now()
	}
}

// caseOpened records a CASE session on the attempt's new fabric.
func (rec *pairRecorder) caseOpened(fabric uint8) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if a := rec.cur; a != nil && a.armed && a.op.CASEAt.IsZero() && a.fabric != 0 && a.fabric == fabric {
		a.op.CASEAt = rec.clk.Now()
	}
}

// subscribed records the first subscription on the attempt's new fabric
// and keeps a commissioned attempt that waited for it.
func (rec *pairRecorder) subscribed(fabric uint8) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	a := rec.cur
	if a == nil || !a.op.SubscriptionAt.IsZero() || a.fabric == 0 || a.fabric != fabric {
		return
	}
	a.op.SubscriptionAt = rec.clk.Now()
	if a.waiting {
		rec.finishLocked()
	}
}

// outcomeOf is an attempt's outcome by its end.
func outcomeOf(end string) diagreport.Outcome {
	switch end {
	case pairsignal.FailSafeCommissioned:
		return diagreport.OutcomeSucceeded
	case pairsignal.FailSafeRevoked, pairsignal.FailSafeShutdown, "restart", "host-closed", "replaced", "blocked":
		return diagreport.OutcomeCancelled
	}
	return diagreport.OutcomeFailed
}

// finishLocked cuts the running attempt's report and hands it to the
// queue; the window's recording goes on.
func (rec *pairRecorder) finishLocked() {
	a := rec.cur
	if a == nil {
		return
	}
	rec.cur = nil
	if rec.timer != nil {
		rec.timer.Stop()
	}
	now := rec.clk.Now()
	a.pase.End = now
	if a.pase.Result == diagreport.AttemptRunning {
		a.pase.Result = diagreport.AttemptAbandoned
	}
	if a.armed && a.end != pairsignal.FailSafeCommissioned {
		a.pase.FailSafeEnd = nonEmptyString(a.pase.FailSafeEnd, a.end)
	}
	outcome := outcomeOf(a.end)
	c := rec.bodyLocked()
	c.Attempts = append(c.Attempts, a.pase)
	c.FailSafe, c.Commands, c.Network, c.BLE, c.Handover, c.Operational = a.failSafe, a.commands, a.network, a.ble, a.handover, a.op
	c.PASEClosedByPeer, c.End = a.closed, a.end
	if a.admin != nil {
		c.AdminVendorID, c.Ecosystem = a.admin, nonEmptyString(diagreport.EcosystemOf(*a.admin), "unknown")
	}
	r := rec.reportLocked(a.start, now, outcome, c)
	if a.admin != nil {
		r.Fabrics = []diagreport.Fabric{{Index: a.fabric, AdminVendorID: *a.admin, Ecosystem: diagreport.EcosystemOf(*a.admin)}}
	}
	if rec.win != nil {
		if outcome == diagreport.OutcomeFailed {
			rec.win.Failures++
		}
		rec.past = append(rec.past, a.pase)
		if len(rec.past) > 64 {
			rec.past = rec.past[1:]
		}
		if !rec.win.Closed.IsZero() {
			rec.win = nil
		}
	}
	rec.extra = nil
	rec.scrub = diagrecord.Secrets(rec.base)
	armed := a.armed
	rec.queue.run(func() { rec.keepReport(r, armed) })
	if rec.win != nil {
		rec.startCaptureLocked(false)
	}
	rec.stopCaptureLocked()
}

// finishWindowLocked cuts the report of a window that closed with no
// attempt running: no controller came, or too many attempts failed.
func (rec *pairRecorder) finishWindowLocked() {
	now := rec.clk.Now()
	c := rec.bodyLocked()
	c.End = rec.win.CloseReason
	r := rec.reportLocked(rec.win.Opened, now, diagreport.OutcomeFailed, c)
	rec.win = nil
	rec.queue.run(func() { rec.keepReport(r, false) })
	rec.stopCaptureLocked()
}

// bodyLocked is the window's part of a body.
func (rec *pairRecorder) bodyLocked() *diagreport.Commissionee {
	c := &diagreport.Commissionee{Advertisement: rec.adv, Ecosystem: "unknown"}
	if rec.win != nil {
		c.Window = *rec.win
		c.Window.Transports = append([]string(nil), rec.win.Transports...)
	}
	c.Attempts = append([]diagreport.PASEAttempt(nil), rec.past...)
	c.WindowBLE = append([]diagreport.BLEEvent(nil), rec.winBLE...)
	return c
}

// reportLocked is the report of c with the capture's log.
func (rec *pairRecorder) reportLocked(start, end time.Time, outcome diagreport.Outcome, c *diagreport.Commissionee) *diagreport.Report {
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindPairing, ID: rec.id, Role: diagreport.RoleDevice,
		Start: start, End: end, Outcome: outcome, Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(),
		Commissionee: c, Steps: []diagreport.Step{},
	}
	r.Log = rec.logs.Items()
	r.NoteTruncated("log", rec.logs.Dropped)
	return r
}

// keepReport classifies r, adds the host's sections and keeps it — on the
// recorder's queue, never on a signal's goroutine.
func (rec *pairRecorder) keepReport(r *diagreport.Report, wasArmed bool) {
	ctx := context.WithoutCancel(rec.n.life)
	r.Environment = diagrecord.Environment("go-fabric mdns", rec.n.cfg.Network.hasBLE(), rec.n.cfg.Clock != nil)
	r.Diagnosis = diagreport.Classify(r)
	if r.Outcome != diagreport.OutcomeSucceeded {
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	r.Sections = rec.keep.Sections(ctx, r)
	for i := range r.Sections {
		s := &r.Sections[i]
		for j := range s.Attrs {
			if diagrecord.SecretAttr(s.Attrs[j].Key) {
				s.Attrs[j].Value = "[redacted]"
			}
		}
	}
	rec.keep.Add(ctx, r)
	if wasArmed && rec.n.st != nil {
		if err := rec.n.st.DeleteSettings(ctx, store.Setting(runningKey)); err != nil {
			rec.log.DebugContext(ctx, nodeReportLogs+".marker", slog.Any("err", err))
		}
	}
}

// runningMarker is what a restart finds of an attempt that ran under an
// armed fail-safe.
type runningMarker struct {
	ID    string    `json:"id"`
	Start time.Time `json:"start"`
	// Window is the window's kind.
	Window string `json:"window,omitempty"`
	// End is "commissioned" once CommissioningComplete succeeded, the
	// attempt waiting for its first subscription.
	End string `json:"end,omitempty"`
	// AdminVendorID is AddNOC's, once it succeeded.
	AdminVendorID *uint16 `json:"admin_vendor_id,omitempty"`
}

// markRunningLocked persists the marker of the attempt that just armed the
// fail-safe, or rewrites it with the attempt's end.
func (rec *pairRecorder) markRunningLocked(end string) {
	if rec.n.st == nil || rec.cur == nil {
		return
	}
	m := runningMarker{ID: rec.id, Start: rec.cur.start, End: end, AdminVendorID: rec.cur.admin}
	if rec.win != nil {
		m.Window = rec.win.Kind
	}
	rec.queue.run(func() {
		b, err := json.Marshal(m)
		if err == nil {
			err = rec.n.st.SetSetting(context.WithoutCancel(rec.n.life), store.Setting(runningKey), string(b))
		}
		if err != nil {
			rec.log.Debug(nodeReportLogs+".marker", slog.Any("err", err))
		}
	})
}

// restarted turns the marker of an attempt a restart interrupted into its
// report: cancelled, end "restart" (fact note §1.4: chip cleans up at
// boot when a restart hit the fabric commit under the fail-safe,
// src/app/server/Server.cpp:672-690 at 043d5633).
func (rec *pairRecorder) restarted(ctx context.Context) {
	if rec.n.st == nil {
		return
	}
	v, ok, err := rec.n.st.GetSetting(ctx, store.Setting(runningKey))
	if err != nil || !ok {
		return
	}
	var m runningMarker
	if json.Unmarshal([]byte(v), &m) == nil && m.ID != "" {
		now := rec.clk.Now()
		c := &diagreport.Commissionee{Window: diagreport.Window{Kind: m.Window}, End: "restart", Ecosystem: "unknown"}
		outcome := diagreport.OutcomeCancelled
		if m.End == pairsignal.FailSafeCommissioned {
			// Commissioned; only the wait for the first subscription was
			// cut short.
			outcome, c.End = diagreport.OutcomeSucceeded, m.End
		}
		if m.AdminVendorID != nil {
			c.AdminVendorID, c.Ecosystem = m.AdminVendorID, nonEmptyString(diagreport.EcosystemOf(*m.AdminVendorID), "unknown")
		}
		r := &diagreport.Report{
			Schema: diagreport.SchemaID, Kind: diagreport.KindPairing, ID: m.ID, Role: diagreport.RoleDevice,
			Start: m.Start, End: now, Outcome: outcome, Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(),
			Steps: []diagreport.Step{}, Commissionee: c,
		}
		rec.keepReport(r, true) //nolint:contextcheck // a kept report is written under the node's lifetime (keepReport), not a caller's context
		return
	}
	_ = rec.n.st.DeleteSettings(ctx, store.Setting(runningKey))
}

// stop ends the recording: an attempt still running ends as shut down,
// and the queue drains.
func (rec *pairRecorder) stop() {
	rec.mu.Lock()
	if !rec.stopped {
		if a := rec.cur; a != nil {
			if a.end == "" || a.waiting {
				a.end = nonEmptyString(a.end, pairsignal.FailSafeShutdown)
			}
			rec.finishLocked()
		}
		rec.stopped = true
		rec.win = nil
		rec.stopCaptureLocked()
		if rec.timer != nil {
			rec.timer.Stop()
		}
	}
	rec.mu.Unlock()
	rec.queue.stop()
}

func nonEmptyString(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// recorderQueue runs the recorder's work — keeping reports, the marker,
// the address check — in order on one goroutine, off every signal's
// path; stop drains it.
type recorderQueue struct {
	mu      sync.Mutex
	jobs    []func()
	running bool
	stopped bool
	wg      sync.WaitGroup
	done    chan struct{}
}

func newRecorderQueue() *recorderQueue { return &recorderQueue{done: make(chan struct{})} }

// run queues fn; after stop it is dropped.
func (q *recorderQueue) run(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return
	}
	q.jobs = append(q.jobs, fn)
	if !q.running {
		q.running = true
		q.wg.Add(1)
		go q.drain()
	}
}

func (q *recorderQueue) drain() {
	defer q.wg.Done()
	for {
		q.mu.Lock()
		if len(q.jobs) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		fn := q.jobs[0]
		q.jobs = q.jobs[1:]
		q.mu.Unlock()
		fn()
	}
}

// settle waits until the jobs queued before it have run, ctx ends or the
// queue stops. It must not be called from a job of the queue.
func (q *recorderQueue) settle(ctx context.Context) {
	ran := make(chan struct{})
	q.run(func() { close(ran) })
	select {
	case <-ran:
	case <-ctx.Done():
	case <-q.done:
	}
}

// goTrack runs fn on its own goroutine, waited for by stop.
func (q *recorderQueue) goTrack(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return
	}
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		fn()
	}()
}

// stop runs what is queued and waits for it.
func (q *recorderQueue) stop() {
	q.mu.Lock()
	if !q.stopped {
		q.stopped = true
		close(q.done)
	}
	q.mu.Unlock()
	q.wg.Wait()
}

// loadDiagnosticReports builds the keeper over the node's store, loads
// the kept reports and the recorder, and keeps the report of an attempt a
// restart interrupted.
func (n *Node) loadDiagnosticReports(ctx context.Context) error {
	var st store.Settings
	if n.st != nil {
		st = n.st
	}
	n.reports = diagrecord.NewKeeper(st, n.logger, nodeReportKeys, nodeReportLogs)
	if err := n.reports.Load(ctx); err != nil {
		return fmt.Errorf("node: diagnostic reports: %w", err)
	}
	n.pairRec = newPairRecorder(n, n.captures, n.reports)
	n.reachRec = newReachRecorder(n, n.reports)
	n.compRec = newCompRecorder(n, n.reports)
	n.cmdRec = newCmdRecorder(n, n.reports)
	n.otaRec = newOTARecorder(n, n.reports) //nolint:contextcheck // a kept report is written under the node's lifetime, as the reachability recorder's
	n.pairRec.restarted(ctx)
	return nil
}

// wirePairRecorder hands the recorder's sink to the bridge, the
// fail-safe and the Wi-Fi server, and its window hook to the window.
func (n *Node) wirePairRecorder() {
	rec := n.pairRec
	if rec == nil {
		return
	}
	// One sink, four recorders: the pairing, reachability, composition
	// and command recorders hear the same signals.
	sink := pairsignal.Sink(rec.signal)
	if reach, comp, cmd := n.reachRec, n.compRec, n.cmdRec; reach != nil && comp != nil && cmd != nil {
		sink = func(e pairsignal.Event) {
			rec.signal(e)
			reach.signal(e)
			comp.signal(e)
			cmd.signal(e)
		}
	}
	bridgeseam.Of(n.br).SetPairingSink(sink)
	if g := n.root.GeneralCommissioning; g != nil {
		observeFailSafe(g, sink)
	}
	if w := n.root.WiFiNetworkCommissioning; w != nil {
		observeWiFiConnect(w, sink)
	}
}

// KeptDiagnosticReports is how many reports of each kind the node keeps:
// the newest, in its store, so they survive a restart.
const KeptDiagnosticReports = diagrecord.Kept

// DiagnosticReports returns the heads of the diagnostic reports the node
// keeps, newest first: of kind, or of every kind for "". This release
// records [diagreport.KindPairing] on the commissionee side
// ([diagreport.RoleDevice]): one report per commissioning attempt — from
// a central's BLE connection or a PBKDFParamRequest to the end of the
// fail-safe that followed — and one per commissioning window that closed
// with no controller or after too many failed attempts — and
// [diagreport.KindReachability]: per fabric, on demand
// ([Node.DiagnoseReachability]), when a fabric's subscriptions all ended
// and its controller did not come back, and when a fabric is removed —
// and [diagreport.KindComposition] on demand ([Node.DiagnoseComposition])
// and [diagreport.KindCommand] per endpoint, on demand
// ([Node.DiagnoseCommand]) and after a host's failure — and
// [diagreport.KindOTA] per update attempt, as a requestor and per
// requestor of the node's provider, on demand ([Node.DiagnoseUpdate]) and
// when the attempt ends. The newest
// [KeptDiagnosticReports] of each kind are kept in the store and survive
// a restart, a successful attempt compact.
func (n *Node) DiagnosticReports(kind DiagnosticReportKind) []DiagnosticReportSummary {
	if n.reports == nil {
		return nil
	}
	return n.reports.Summaries(kind)
}

// DiagnosticReport returns a copy of the kept report id, false for an id
// the node does not keep. The report is the full variant: no secret, every
// identifier; [diagreport.Report.Public] is the one fit for a public issue.
func (n *Node) DiagnosticReport(id string) (*DiagnosticReport, bool) {
	if n.reports == nil {
		return nil, false
	}
	return n.reports.Get(id)
}

// OnDiagnosticReport registers fn for every report the node keeps from now
// on, with the report's head; [Node.DiagnosticReport] reads the report. fn
// runs on the recorder's own goroutine after the report was kept; it must
// not block. A panicking fn is logged
// (matter.node.diagreport.observer_panic) and the others run. fn takes
// the context of the operation whose report was kept, without its
// cancellation. It returns the unsubscribe function.
func (n *Node) OnDiagnosticReport(fn func(ctx context.Context, s DiagnosticReportSummary)) (unsubscribe func()) {
	if fn == nil || n.reports == nil {
		return func() {}
	}
	return n.reports.OnReport(fn)
}

// AddDiagnosticSection registers src as a source of the host's own
// sections in every report of kind the node keeps from now on — the
// host's view of the attempt, which the module cannot see (concept v14
// §I.3). src runs before the report is kept and the observers hear of it,
// on a copy of the report, bounded by 2 s; it returns its sections
// structured and already free of secrets, and the public rendering
// redacts them again. It returns the function that removes src.
func (n *Node) AddDiagnosticSection(kind DiagnosticReportKind, src DiagnosticSectionSource) (remove func()) {
	if src == nil || n.reports == nil {
		return func() {}
	}
	return n.reports.AddSource(kind, src)
}
