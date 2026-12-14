// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/attestids"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/thread"
)

// reportAttr is the log attribute that binds a record to one recorder:
// the pairing path's own loggers carry it, so a record of one attempt
// does not enter another's capture. A record without it enters every
// running capture.
const reportAttr = "diag_report"

// The recorder's bounds while an attempt runs: the first and the last
// entries of each list are kept, the middle counted as dropped; the
// report's JSON is cut to [diagreport.MaxBytes] at the end.
const (
	keepHead = 500
	keepTail = 2500
)

// pairRecorder records one pairing attempt (Pair or PairDiscovered) into
// a [diagreport.Report] of [diagreport.KindPairing]: its steps through
// the progress hook, its candidates, its messages through the exchange
// manager's observer, its log through the controller's capture handler,
// and the host's environment. It replaces the trace's pairTrace: the
// step that failed last still names the trace's failure.
type pairRecorder struct {
	c   *Controller
	id  string
	clk Clock

	mu         sync.Mutex
	r          diagreport.Report
	open       map[string]int // the running steps' indexes by "n.s name"
	failedStep string
	secrets    *strings.Replacer
	addrs      map[netip.Addr]bool
	sessions   map[uint16]bool
	// reconnecting is set while step 18.1 runs: the addresses the peer
	// set tries for opNode join addrs, and opNode's secure sessions are
	// kept.
	reconnecting bool
	opNode       uint64
	searchStart  time.Time
	node         *client.Node
	msgs         bounded[diagreport.Message]
	logs         bounded[diagreport.LogRecord]
	stop         []func()
}

// newPairRecorder starts the recorder of one attempt: its id, its clock,
// its secrets (passcode, onboarding code, network credentials — scrubbed
// from every text it records) and its capture.
func (c *Controller) newPairRecorder(entry string) *pairRecorder {
	clk := c.clock
	if clk == nil {
		clk = clock.System{}
	}
	rec := &pairRecorder{
		c: c, id: newReportID(), clk: clk, open: map[string]int{}, addrs: map[netip.Addr]bool{}, sessions: map[uint16]bool{},
		secrets: strings.NewReplacer(),
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	rec.r = diagreport.Report{
		Schema: diagreport.SchemaID, Variant: diagreport.Full, Kind: diagreport.KindPairing, ID: rec.id,
		Role: diagreport.RoleController, Start: clk.Now(), Module: moduleInfo(), Salt: salt,
		Pairing: &diagreport.Pairing{Input: diagreport.Input{Entry: entry}},
	}
	return rec
}

// newReportID is a random report id: 16 hex digits.
func newReportID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// moduleInfo is the build's module version, Go version and platform.
func moduleInfo() diagreport.Module {
	m := diagreport.Module{Version: "(devel)", GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if bi.Main.Path == modulePath && bi.Main.Version != "" {
			m.Version = bi.Main.Version
		}
		for _, d := range bi.Deps {
			if d.Path == modulePath {
				m.Version = d.Version
			}
		}
	}
	return m
}

// modulePath is this module's path.
const modulePath = "thingfabric.dev/go-fabric"

// begin starts what the recorder observes beyond the progress hook: the
// environment, the exchange manager's messages and the log capture.
// secrets are the attempt's secret values.
func (rec *pairRecorder) begin(secrets []string, ble bool) {
	var pairs []string
	for _, s := range secrets {
		if len(s) >= 4 {
			pairs = append(pairs, s, "[redacted]")
		}
	}
	rec.mu.Lock()
	rec.secrets = strings.NewReplacer(pairs...)
	rec.r.Environment = environment(rec.c, ble)
	rec.mu.Unlock()
	if mgr := rec.c.mgr; mgr != nil {
		rec.observe(mgr, rec.message)
	}
	if set := rec.c.peers; set != nil {
		if observe, ok := exchangeseam.ObserveContactAttempts.(func(*peer.Set, func(exchangeseam.ContactAttempt)) func()); ok {
			rec.addStop(observe(set, rec.contactAttempt))
		}
	}
	if hub := rec.c.captures; hub != nil {
		hub.add(rec)
		rec.addStop(func() { hub.remove(rec) })
	}
}

// logger is log bound to the recorder (reportAttr).
func (rec *pairRecorder) logger(log *slog.Logger) *slog.Logger {
	if rec == nil || log == nil {
		return log
	}
	return log.With(slog.String(reportAttr, rec.id))
}

// scrub is s without the attempt's secret values; rec.mu is held.
func (rec *pairRecorder) scrub(s string) string { return rec.secrets.Replace(s) }

// secretsReplacer is the attempt's secret scrubber, read under rec.mu.
func (rec *pairRecorder) secretsReplacer() *strings.Replacer {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.secrets
}

// isReportAttr reports the attribute that binds a record to a recorder,
// also inside a group (a logger's WithGroup prefixes it).
func isReportAttr(key string) bool {
	return key == reportAttr || strings.HasSuffix(key, "."+reportAttr)
}

// input records what the attempt was asked to do: opts' transport,
// network and bounds. The passcode is never recorded.
func (rec *pairRecorder) input(opts PairOptions, edit func(*diagreport.Input)) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	in := &rec.r.Pairing.Input
	in.Transport, in.Network = "search", "none"
	if opts.Address != nil {
		in.Transport = "address"
	}
	in.BLE = opts.BLE != nil
	switch {
	case opts.WiFi != nil:
		in.Network, in.WiFiSSID = "wifi", opts.WiFi.SSID
	case opts.Thread != nil:
		in.Network = "thread"
		if v, err := thread.NewDatasetView(opts.Thread.OperationalDataset); err == nil {
			if ch, err := v.Channel(); err == nil {
				in.ThreadChannel = &ch
			}
			if ts, err := v.ActiveTimestamp(); err == nil {
				in.ThreadActiveTimestamp = &ts
			}
			if name, err := v.NetworkName(); err == nil {
				in.ThreadNetworkName = name
			}
			if id, err := v.ExtPANID(); err == nil {
				in.ThreadExtPANID = hex.EncodeToString(id)
			}
		}
	}
	in.SearchTimeoutMS, in.CommissionTimeoutMS = opts.SearchTimeout.Milliseconds(), opts.CommissionTimeout.Milliseconds()
	if edit != nil {
		edit(in)
	}
}

// attemptSecrets are the values no text of the report may hold: the
// passcode (as written and zero-padded), the onboarding code (as given
// and without its dashes and spaces), the Wi-Fi credentials, and the
// Thread dataset with its network key and PSKc in hex.
func attemptSecrets(passcode uint32, code string, opts PairOptions) []string {
	out := []string{strconv.FormatUint(uint64(passcode), 10), fmt.Sprintf("%08d", passcode)}
	if code != "" {
		out = append(out, code, strings.NewReplacer("-", "", " ", "").Replace(code))
	}
	if opts.WiFi != nil {
		out = append(out, opts.WiFi.Credentials)
	}
	if opts.Thread != nil {
		ds := opts.Thread.OperationalDataset
		out = append(out, hex.EncodeToString(ds), strings.ToUpper(hex.EncodeToString(ds)), string(ds))
		if v, err := thread.NewDatasetView(ds); err == nil {
			for _, get := range []func() ([]byte, error){v.NetworkKey, v.PSKc} {
				if k, err := get(); err == nil {
					out = append(out, hex.EncodeToString(k), strings.ToUpper(hex.EncodeToString(k)))
				}
			}
		}
	}
	return out
}

// codeInput is the input of a pairing by the code pc: its kind, its
// discriminator, the vendor and product it names and, for a QR code, its
// discovery capabilities.
func codeInput(pc PairingCode) func(*diagreport.Input) {
	return func(in *diagreport.Input) {
		in.CodeKind = "qr"
		if pc.Manual {
			in.CodeKind, in.ShortDiscriminator = "manual", true
		} else {
			caps := pc.Capabilities
			in.Capabilities = &caps
		}
		d := pc.Discriminator
		in.Discriminator = &d
		if pc.VendorID != 0 {
			v, p := uint16(pc.VendorID), pc.ProductID
			in.VendorID, in.ProductID = &v, &p
		}
	}
}

// deviceInput is the input of PairDiscovered for dev.
func deviceInput(dev client.Device) func(*diagreport.Input) {
	return func(in *diagreport.Input) {
		d := dev.D
		in.Discriminator, in.Transport = &d, "discovered"
	}
}

// progress records a step report.
func (rec *pairRecorder) progress(st PairingStep) {
	now := rec.clk.Now()
	key := fmt.Sprintf("%d.%d %s", st.Number, st.Sub, st.Name)
	reconnect := st.Name == stepReconnect
	var opNode uint64
	if reconnect && st.Phase == PairingStarted {
		// The node is read before rec.mu: its own lock is never taken
		// under the recorder's.
		if n := rec.currentNode(); n != nil {
			if a, ok := n.PeerAddress(); ok {
				opNode = uint64(a.NodeID)
			}
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if reconnect {
		rec.reconnecting = st.Phase == PairingStarted
		if opNode != 0 {
			rec.opNode = opNode
		}
	}
	if st.Phase == PairingStarted {
		rec.open[key] = len(rec.r.Steps)
		rec.r.Steps = append(rec.r.Steps, diagreport.Step{Number: st.Number, Sub: st.Sub, Name: st.Name, Start: now, Result: diagreport.StepRunning})
		return
	}
	i, ok := rec.open[key]
	if !ok {
		i = len(rec.r.Steps)
		rec.r.Steps = append(rec.r.Steps, diagreport.Step{Number: st.Number, Sub: st.Sub, Name: st.Name, Start: now})
	}
	delete(rec.open, key)
	s := &rec.r.Steps[i]
	s.DurationMS = now.Sub(s.Start).Milliseconds()
	switch st.Phase {
	case PairingSucceeded:
		s.Result = diagreport.StepSucceeded
	case PairingSkipped:
		s.Result = diagreport.StepSkipped
	case PairingFailed:
		s.Result = diagreport.StepFailed
		rec.failedStep = st.Name
	case PairingStarted:
		// Handled above: a started step opens its entry and returns.
	}
	s.Error = rec.stepError(st.Err)
	s.Data = rec.stepData(st.Data)
}

// observeMessages hands fn every message of mgr: the exchange manager's
// message observer (internal/exchangeseam), set by client/exchange's init.
func observeMessages(mgr *exchange.Manager, fn func(exchangeseam.MessageEvent)) (stop func()) {
	observe, ok := exchangeseam.ObserveMessages.(func(*exchange.Manager, func(exchangeseam.MessageEvent)) func())
	if !ok {
		return func() {}
	}
	return observe(mgr, fn)
}

// observe hands fn every message of mgr until the recording ends.
func (rec *pairRecorder) observe(mgr *exchange.Manager, fn func(exchangeseam.MessageEvent)) {
	rec.addStop(observeMessages(mgr, fn))
}

// addStop adds what ends one of the recorder's observations.
func (rec *pairRecorder) addStop(stop func()) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.stop = append(rec.stop, stop)
}

// contactAttempt takes the address the peer set tries for the
// commissioned node while the operational reconnect runs: the
// reconnect's CASE messages are those to and from the addresses it
// dials, and nothing else on the wire is attributed to the attempt.
func (rec *pairRecorder) contactAttempt(a exchangeseam.ContactAttempt) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.reconnecting && rec.opNode != 0 && a.NodeID == rec.opNode && a.Addr.IsValid() {
		rec.addrs[a.Addr.Addr().Unmap()] = true
	}
}

// observeBLE records every message of a BTP channel's exchange manager:
// the manager is the attempt's own, opened for this peripheral, so
// nothing on it belongs to another attempt (PASE and the commissioning
// steps before the device joins the operational network).
func (rec *pairRecorder) observeBLE(mgr *exchange.Manager) {
	if rec == nil || mgr == nil {
		return
	}
	rec.observe(mgr, func(ev exchangeseam.MessageEvent) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.add(ev)
	})
}

// stepReconnect is the commissioning's operational reconnect (18.1).
const stepReconnect = "Reconnect"

// currentNode is the node the attempt commissions, nil before it is known.
func (rec *pairRecorder) currentNode() *client.Node {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.node
}

// lastFailed is the name of the step that failed last, "" for none.
func (rec *pairRecorder) lastFailed() string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.failedStep
}

// setNode is the node the attempt commissions: the recorder reads its
// operational node id once the operational reconnect starts.
func (rec *pairRecorder) setNode(n *client.Node) {
	if rec == nil || n == nil {
		return
	}
	rec.mu.Lock()
	rec.node = n
	rec.mu.Unlock()
}

// candidate records a device the attempt tries; it returns its index.
func (rec *pairRecorder) candidate(transport string, dev client.Device) int {
	if rec == nil {
		return -1
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	c := diagreport.Candidate{At: rec.clk.Now(), Transport: transport, Instance: dev.InstanceID, Hostname: dev.Hostname, Discriminator: dev.D}
	if dev.InstanceID != "" || dev.CM != 0 || dev.VP != nil {
		cm := dev.CM
		c.CommissioningMode = &cm
	}
	for _, a := range dev.Addresses {
		ip := a.IP.Unmap()
		rec.addrs[ip] = true
		c.Addresses = append(c.Addresses, diagreport.Address{IP: ip.String(), Port: a.Port, Class: diagreport.ClassOf(ip)})
	}
	c.TXT = txtOf(dev.TXTData)
	if disc := &rec.r.Pairing.Discovery; disc.Searched && len(disc.Candidates) == 0 {
		disc.DurationMS = c.At.Sub(rec.searchStart).Milliseconds()
	}
	rec.r.Pairing.Discovery.Candidates = append(rec.r.Pairing.Discovery.Candidates, c)
	return len(rec.r.Pairing.Discovery.Candidates) - 1
}

// txtOf is a TXT record's keys as text.
func txtOf(t discovery.TXTData) map[string]string {
	out := map[string]string{}
	put := func(k string, v *string) {
		if v != nil {
			out[k] = *v
		}
	}
	put("VP", t.VP)
	put("DN", t.DN)
	put("RI", t.RI)
	put("PI", t.PI)
	if t.DT != nil {
		out["DT"] = strconv.FormatUint(uint64(*t.DT), 10)
	}
	if t.PH != nil {
		out["PH"] = strconv.FormatUint(uint64(*t.PH), 10)
	}
	if t.ICD != nil {
		out["ICD"] = strconv.Itoa(int(*t.ICD))
	}
	for k, d := range map[string]*time.Duration{"SII": t.SII, "SAI": t.SAI, "SAT": t.SAT} {
		if d != nil {
			out[k] = strconv.FormatInt(d.Milliseconds(), 10)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// candidateEnded records how candidate i ended: won, abandoned (another
// candidate won while it ran) or failed with err.
func (rec *pairRecorder) candidateEnded(i int, won bool, err error) {
	if rec == nil || i < 0 {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	disc := &rec.r.Pairing.Discovery
	c := &disc.Candidates[i]
	switch {
	case won || c.Result == "won":
		c.Result, disc.Winner = "won", c.Transport
	case err == nil:
		c.Result = "succeeded"
	case disc.Winner != "" && errors.Is(err, context.Canceled):
		c.Result = "abandoned"
	default:
		c.Result = "failed"
	}
	if err != nil {
		c.Error = rec.stepError(err)
	}
}

// candidateWon marks candidate i the winner.
func (rec *pairRecorder) candidateWon(i int) {
	if rec == nil || i < 0 {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	disc := &rec.r.Pairing.Discovery
	disc.Candidates[i].Result, disc.Winner = "won", disc.Candidates[i].Transport
}

// searchStarted records that the attempt searches: the search's
// duration runs to the first candidate, or to the attempt's end when
// none was found.
func (rec *pairRecorder) searchStarted() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.r.Pairing.Discovery.Searched, rec.searchStart = true, rec.clk.Now()
}

// message records a message of the exchange manager that belongs to the
// attempt: one to or from a candidate's address or an address the
// operational reconnect dialled, one of a session such a message travelled
// on, and while the reconnect runs the commissioned node's sessions.
func (rec *pairRecorder) message(ev exchangeseam.MessageEvent) {
	ip := ev.PeerAddr.Addr().Unmap()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	keep := (ip.IsValid() && rec.addrs[ip]) || (ev.Secure && rec.sessions[ev.SessionID]) ||
		(rec.reconnecting && ev.Secure && ev.FabricIndex != 0 && rec.opNode != 0 && ev.PeerNodeID == rec.opNode)
	if !keep {
		return
	}
	if ev.Secure {
		rec.sessions[ev.SessionID] = true
	}
	rec.add(ev)
}

// add records ev at header level; rec.mu is held.
func (rec *pairRecorder) add(ev exchangeseam.MessageEvent) {
	m := diagreport.Message{
		At: ev.At, Direction: diagreport.Inbound, Session: diagreport.SessionUnsecured, SessionID: ev.SessionID, Peer: ev.Peer,
		Exchange: ev.ExchangeID, Initiator: ev.Initiator, ProtocolID: ev.ProtocolID, Opcode: ev.Opcode,
		Name: diagreport.MessageName(ev.ProtocolID, ev.Opcode), Counter: ev.Counter, NeedsAck: ev.NeedsAck,
		HasAck: ev.HasAck, Duplicate: ev.Duplicate, Retransmission: ev.Retransmission, Size: ev.Size,
	}
	if ev.HasAck {
		m.AckFor = ev.AckCounter
	}
	if ev.Outbound {
		m.Direction = diagreport.Outbound
	}
	switch {
	case ev.Secure && ev.FabricIndex == 0:
		m.Session = diagreport.SessionPASE
	case ev.Secure:
		m.Session = diagreport.SessionCASE
	}
	if ev.HasStatus {
		m.Status = &diagreport.StatusReport{General: ev.General, ProtocolID: ev.StatusProtocol, Code: ev.StatusCode}
	}
	if ev.IMStatus >= 0 {
		s := uint8(ev.IMStatus) //nolint:gosec // a one-byte TLV value
		m.IMStatus = &s
	}
	rec.msgs.add(m)
}

// secretAttr reports a log attribute key whose value is a secret: never
// in a report, in either variant (concept v14 §D.3).
func secretAttr(key string) bool {
	k := strings.ToLower(key)
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	switch k {
	case "passcode", "manual_code", "qr_code", "onboarding_code", "pending_key", "key", "credentials", "password",
		"psk", "pskc", "network_key", "dataset", "operational_dataset", "ipk", "ipk_value", "epoch_key", "verifier",
		"pake_verifier", "salt_verifier", "w0", "w1", "ke", "secret", "shared_secret", "resumption_secret",
		"challenge", "attestation_challenge", "private_key", "symmetric_key", "verification_key":
		return true
	}
	return strings.Contains(k, "passcode") || strings.Contains(k, "password") || strings.Contains(k, "secret") || strings.Contains(k, "private")
}

// capture records a log record: secret attributes' values replaced, the
// attempt's secret values scrubbed from every text.
func (rec *pairRecorder) capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	lr := diagreport.LogRecord{At: at, Level: level.String(), Message: rec.scrub(msg)}
	for _, a := range attrs {
		if isReportAttr(a.Key) {
			continue
		}
		v := "[redacted]"
		if !secretAttr(a.Key) {
			v = rec.scrub(a.Value.String())
		}
		lr.Attrs = append(lr.Attrs, diagreport.Attr{Key: a.Key, Value: v})
	}
	rec.logs.add(lr)
}

// stepError is err's typed data, its text scrubbed; nil for nil. rec.mu
// is held.
func (rec *pairRecorder) stepError(err error) *diagreport.StepError {
	if err == nil {
		return nil
	}
	e := &diagreport.StepError{Text: rec.scrub(err.Error())}
	kind := func(k diagreport.ErrorKind, match bool) {
		if match {
			e.Kinds = append(e.Kinds, k)
		}
	}
	kind(diagreport.KindCancelled, errors.Is(err, context.Canceled))
	kind(diagreport.KindDeadlineExceeded, errors.Is(err, context.DeadlineExceeded))
	kind(diagreport.KindNoDevice, errors.Is(err, ErrNoDevice))
	kind(diagreport.KindConfiguration, errors.Is(err, ErrConfiguration))
	kind(diagreport.KindPasscodeMismatch, errors.Is(err, handshake.ErrPasscodeMismatch))
	kind(diagreport.KindUnexpectedData, errors.Is(err, handshake.ErrUnexpectedData))
	var unreachable *commissioner.PairRetransmissionLimitReachedError
	var peerErr *commissioner.PeerCommunicationError
	kind(diagreport.KindPASEUnreachable, errors.As(err, &unreachable) || errors.As(err, &peerErr))
	var unresponsive *exchange.PeerUnresponsiveError
	var missing *exchange.PeerMessageMissingError
	kind(diagreport.KindPeerUnresponsive, errors.As(err, &unresponsive) || errors.As(err, &missing))
	kind(diagreport.KindTransient, errors.Is(err, exchange.ErrTransient))
	kind(diagreport.KindNetwork, errors.Is(err, exchange.ErrNetwork))
	kind(diagreport.KindCommissioningTimeout, errors.Is(err, commissioner.ErrCommissioningTimeout))
	kind(diagreport.KindFabricTableFull, errors.Is(err, commissioner.ErrMaximumCommissionedFabricsReached))
	kind(diagreport.KindAlreadyOnFabric, errors.Is(err, commissioner.ErrDeviceAlreadyCommissionedToThisFabric))
	kind(diagreport.KindFabricLabelConflict, errors.Is(err, commissioner.ErrFabricLabelConflict))
	kind(diagreport.KindNodeIDConflict, errors.Is(err, commissioner.ErrNodeIDConflict))
	kind(diagreport.KindOperativeConnection, errors.Is(err, commissioner.ErrOperativeConnectionFailed))
	kind(diagreport.KindAttestationRejected, errors.Is(err, commissioner.ErrAttestationRejected))
	kind(diagreport.KindWiFiSetupFailed, errors.Is(err, commissioner.ErrWifiNetworkSetupFailed))
	kind(diagreport.KindThreadSetupFailed, errors.Is(err, commissioner.ErrThreadNetworkSetupFailed))
	kind(diagreport.KindNetworkNotConfigured, errors.Is(err, commissioner.ErrWifiOrThreadNetworkCredentialsNotConfigured))
	kind(diagreport.KindCommissioning, errors.Is(err, commissioner.ErrCommissioning))
	kind(diagreport.KindNotPersisted, errors.Is(err, client.ErrNotPersisted))
	var sr *exchange.StatusReportError
	if errors.As(err, &sr) {
		e.Kinds = append(e.Kinds, diagreport.KindSecureChannelStatus)
		e.SecureChannel = &diagreport.StatusReport{
			General: uint16(sr.Report.General), ProtocolID: uint32(sr.Report.VendorID)<<16 | uint32(sr.Report.ProtocolID), Code: sr.Report.Protocol,
		}
	}
	var se *interaction.StatusError
	if errors.As(err, &se) {
		e.Kinds = append(e.Kinds, diagreport.KindIMStatus)
		s := uint8(se.Status)
		e.IMStatus, e.ClusterStatus = &s, se.ClusterStatus
	}
	var gc *commissioner.GeneralCommissioningError
	if errors.As(err, &gc) {
		e.Kinds = append(e.Kinds, diagreport.KindGeneralCommissioning)
		e.GeneralCommissioning = &diagreport.GeneralCommissioningResult{Command: gc.Command, Code: uint8(gc.Code), DebugText: rec.scrub(gc.DebugText)}
	}
	var tr *commissioner.TermsRequiredError
	if errors.As(err, &tr) {
		e.Kinds = append(e.Kinds, diagreport.KindTermsRequired)
		v := tr.Version
		e.TermsVersion = &v
	}
	var ae *attestation.Error
	if errors.As(err, &ae) {
		e.Kinds = append(e.Kinds, diagreport.KindAttestationValidation)
		e.Attestation = &diagreport.AttestationFinding{Level: string(attestation.LevelError), Check: string(ae.Check), Message: rec.scrub(ae.Message)}
	}
	return e
}

// stepData is the commissioner's evidence of a step, nil for none. rec.mu
// is held.
func (rec *pairRecorder) stepData(ev *commissioner.StepData) *diagreport.StepData {
	if ev == nil {
		return nil
	}
	d := &diagreport.StepData{
		NetworkCommand: ev.NetworkCommand, NetworkErrorValue: ev.NetworkErrorValue, NetworkDebugText: rec.scrub(ev.NetworkDebugText),
		ScanResults: ev.ScanResults, ScanMatched: ev.ScanMatched, NOCCommand: ev.NOCCommand, NOCStatus: ev.NOCStatus,
		CommissionedFabrics: ev.CommissionedFabrics, SupportedFabrics: ev.SupportedFabrics, ReconnectProbe: rec.scrub(ev.ReconnectProbe),
	}
	if ev.NetworkingStatus != nil {
		s := uint8(*ev.NetworkingStatus)
		d.NetworkingStatus = &s
	}
	if ev.ScanStatus != nil {
		s := uint8(*ev.ScanStatus)
		d.ScanStatus = &s
	}
	if a := ev.Attestation; a != nil {
		att := &diagreport.Attestation{TestPAA: a.TestPAA, TestCDSigner: a.TestCDSigner, Accepted: a.Accepted, DAC: certificateOf(a.DAC), PAI: certificateOf(a.PAI)}
		for _, f := range a.Findings {
			att.Findings = append(att.Findings, diagreport.AttestationFinding{Level: string(f.Level), Check: string(f.Check), Message: rec.scrub(f.Message)})
		}
		d.Attestation = att
	}
	return d
}

// certificateOf identifies an attestation certificate (X.509 DER); nil
// for one that does not parse.
func certificateOf(der []byte) *diagreport.Certificate {
	if len(der) == 0 {
		return nil
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil
	}
	c := &diagreport.Certificate{Subject: cert.Subject.String(), KeyID: hex.EncodeToString(cert.SubjectKeyId)}
	if cert.SerialNumber != nil {
		c.Serial = cert.SerialNumber.Text(16)
	}
	// The DN's Matter vendor and product id attributes, read leniently:
	// a report describes the certificate, it does not judge it.
	if vid, pid, err := attestids.FromName(cert.Subject, true); err == nil {
		if vid != nil {
			v := uint16(*vid)
			c.VendorID = &v
		}
		c.ProductID = pid
	}
	return c
}

// environment is the host as the attempt sees it: its interfaces with
// their address classes, whether one carries IPv6 with multicast, the
// DNS-SD stack, BLE and the clock.
func environment(c *Controller, ble bool) diagreport.Environment {
	env := diagreport.Environment{BLE: ble, Clock: "system"}
	if c.names != nil {
		env.MDNS = "go-fabric client/discovery"
	}
	if c.injectedClock {
		env.Clock = "injected"
	}
	env.Hostname, _ = os.Hostname()
	ifs, err := net.Interfaces()
	if err != nil {
		env.Error = err.Error()
		return env
	}
	for _, ifc := range ifs {
		in := diagreport.Interface{
			Name: ifc.Name, MAC: ifc.HardwareAddr.String(), Up: ifc.Flags&net.FlagUp != 0,
			Loopback: ifc.Flags&net.FlagLoopback != 0, Multicast: ifc.Flags&net.FlagMulticast != 0,
		}
		addrs, _ := ifc.Addrs()
		v6 := false
		for _, a := range addrs {
			pfx, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := pfx.Addr().Unmap()
			v6 = v6 || ip.Is6()
			in.Addresses = append(in.Addresses, diagreport.Address{IP: ip.String(), Class: diagreport.ClassOf(ip)})
		}
		usable := in.Up && !in.Loopback && in.Multicast
		env.Multicast = env.Multicast || usable
		env.IPv6 = env.IPv6 || (usable && v6)
		env.Interfaces = append(env.Interfaces, in)
	}
	return env
}

// finish ends the recording with the attempt's result and returns the
// report: classified, its lists bounded, cut to the size cap; nil for an
// attempt that reported no step (an argument the entry refused).
func (rec *pairRecorder) finish(ctx context.Context, err error) *diagreport.Report {
	rec.mu.Lock()
	stops := rec.stop
	rec.stop = nil
	rec.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.r.Steps) == 0 {
		return nil
	}
	r := rec.r
	r.End = rec.clk.Now()
	if disc := &r.Pairing.Discovery; disc.Searched && len(disc.Candidates) == 0 {
		disc.DurationMS = r.End.Sub(rec.searchStart).Milliseconds()
	}
	for _, i := range rec.open {
		s := &r.Steps[i]
		s.DurationMS = r.End.Sub(s.Start).Milliseconds()
	}
	switch {
	case err == nil:
		r.Outcome = diagreport.OutcomeSucceeded
	case errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled):
		r.Outcome = diagreport.OutcomeCancelled
	default:
		r.Outcome = diagreport.OutcomeFailed
	}
	if err != nil {
		r.Error = rec.scrub(err.Error())
		r.Failure = rec.stepError(err)
	}
	if f := rec.c.fabric; f != nil {
		v := uint16(f.RootVendorID)
		r.Fabrics = append(r.Fabrics, diagreport.Fabric{
			Index: uint8(f.FabricIndex), FabricID: fmt.Sprintf("%016X", uint64(f.FabricID)),
			AdminVendorID: v, RootVendorID: v, Ecosystem: diagreport.EcosystemOf(v), Own: true,
		})
	}
	r.Messages = rec.msgs.items()
	r.Log = rec.logs.items()
	r.NoteTruncated("messages", rec.msgs.dropped)
	r.NoteTruncated("log", rec.logs.dropped)
	out := r.Clone()
	out.Diagnosis = diagreport.Classify(out)
	out.Fit(diagreport.MaxBytes)
	return out
}

// hostSections adds the sections the host's sources supply for r, their
// texts scrubbed of the attempt's secrets as everything else.
func (rec *pairRecorder) hostSections(ctx context.Context, r *diagreport.Report) {
	k := rec.c.reports
	if k == nil {
		return
	}
	secs := k.sections(ctx, r)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, s := range secs {
		s.Text = rec.scrub(s.Text)
		for i := range s.Attrs {
			if secretAttr(s.Attrs[i].Key) {
				s.Attrs[i].Value = "[redacted]"
			} else {
				s.Attrs[i].Value = rec.scrub(s.Attrs[i].Value)
			}
		}
		r.Sections = append(r.Sections, s)
	}
	r.Fit(diagreport.MaxBytes)
}

// bounded keeps the first keepHead and the last keepTail entries it is
// given and counts the others.
type bounded[T any] struct {
	head    []T
	tail    []T // a ring once full; next is its oldest entry
	next    int
	dropped int
}

func (b *bounded[T]) add(v T) {
	switch {
	case len(b.head) < keepHead:
		b.head = append(b.head, v)
	case len(b.tail) < keepTail:
		b.tail = append(b.tail, v)
	default:
		b.tail[b.next] = v
		b.next = (b.next + 1) % keepTail
		b.dropped++
	}
}

// items are the kept entries in order.
func (b *bounded[T]) items() []T {
	out := make([]T, 0, len(b.head)+len(b.tail))
	out = append(out, b.head...)
	out = append(out, b.tail[b.next:]...)
	return append(out, b.tail[:b.next]...)
}

// captureHub is the set of running recorders the controller's log
// handler copies records to.
type captureHub struct {
	running atomic.Int32
	mu      sync.Mutex
	recs    []*pairRecorder
}

func (h *captureHub) add(rec *pairRecorder) {
	h.mu.Lock()
	h.recs = append(h.recs, rec)
	h.running.Store(int32(len(h.recs))) //nolint:gosec // a handful of attempts
	h.mu.Unlock()
}

func (h *captureHub) remove(rec *pairRecorder) {
	h.mu.Lock()
	for i, r := range h.recs {
		if r == rec {
			h.recs = append(h.recs[:i:i], h.recs[i+1:]...)
			break
		}
	}
	h.running.Store(int32(len(h.recs))) //nolint:gosec // a handful of attempts
	h.mu.Unlock()
}

func (h *captureHub) snapshot() []*pairRecorder {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*pairRecorder(nil), h.recs...)
}

// captureHandler is the controller's log handler: inner as the host
// configured it, and while an attempt runs a copy of every record, at
// every level down to Debug whatever inner's level, to the running
// recorders — to the one a record's reportAttr names, else to all.
type captureHandler struct {
	hub    *captureHub
	inner  slog.Handler
	attrs  []slog.Attr
	prefix string
}

func newCaptureHandler(inner slog.Handler, hub *captureHub) *captureHandler {
	return &captureHandler{hub: hub, inner: inner}
}

func (h *captureHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.hub.running.Load() > 0 || h.inner.Enabled(ctx, level)
}

func (h *captureHandler) Handle(ctx context.Context, r slog.Record) error {
	if h.hub.running.Load() > 0 {
		attrs := make([]slog.Attr, len(h.attrs), len(h.attrs)+r.NumAttrs())
		copy(attrs, h.attrs)
		r.Attrs(func(a slog.Attr) bool {
			attrs = flattenAttr(attrs, h.prefix, a)
			return true
		})
		target := ""
		for _, a := range attrs {
			if isReportAttr(a.Key) {
				target = a.Value.String()
			}
		}
		recs := h.hub.snapshot()
		msg := r.Message
		if target == "" && len(recs) > 1 {
			// A record no attempt is named in goes to every running
			// recorder: scrubbed first with every attempt's secrets, so no
			// attempt's report holds another's.
			msg, attrs = scrubAll(recs, msg, attrs)
		}
		for _, rec := range recs {
			if target == "" || target == rec.id {
				rec.capture(r.Time, r.Level, msg, attrs)
			}
		}
	}
	if h.inner.Enabled(ctx, r.Level) {
		return h.inner.Handle(ctx, r)
	}
	return nil
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	own := append([]slog.Attr(nil), h.attrs...)
	for _, a := range attrs {
		own = flattenAttr(own, h.prefix, a)
	}
	return &captureHandler{hub: h.hub, inner: h.inner.WithAttrs(attrs), attrs: own, prefix: h.prefix}
}

func (h *captureHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &captureHandler{hub: h.hub, inner: h.inner.WithGroup(name), attrs: h.attrs, prefix: h.prefix + name + "."}
}

// scrubAll is msg and attrs with the secrets of every recorder in recs
// replaced; a secret attribute's value is left to capture, which drops it.
func scrubAll(recs []*pairRecorder, msg string, attrs []slog.Attr) (string, []slog.Attr) {
	out := make([]slog.Attr, len(attrs))
	copy(out, attrs)
	for _, rec := range recs {
		rp := rec.secretsReplacer()
		msg = rp.Replace(msg)
		for i := range out {
			out[i].Value = slog.StringValue(rp.Replace(out[i].Value.String()))
		}
	}
	return msg, out
}

// flattenAttr appends a to dst resolved, its key prefixed, groups
// expanded (logring's flatten).
func flattenAttr(dst []slog.Attr, prefix string, a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p = prefix + a.Key + "."
		}
		for _, m := range a.Value.Group() {
			dst = flattenAttr(dst, p, m)
		}
		return dst
	}
	if a.Equal(slog.Attr{}) {
		return dst
	}
	a.Key = prefix + a.Key
	return append(dst, a)
}
