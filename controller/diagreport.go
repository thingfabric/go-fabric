// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/attestids"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/thread"
)

// pairRecorder records one pairing attempt ([Controller.Pair]) into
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
	msgs         diagrecord.Bounded[diagreport.Message]
	logs         diagrecord.Bounded[diagreport.LogRecord]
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
		c: c, id: diagrecord.NewReportID(), clk: clk, open: map[string]int{}, addrs: map[netip.Addr]bool{}, sessions: map[uint16]bool{},
		secrets: strings.NewReplacer(),
	}
	salt := diagrecord.NewSalt()
	rec.r = diagreport.Report{
		Schema: diagreport.SchemaID, Variant: diagreport.Full, Kind: diagreport.KindPairing, ID: rec.id,
		Role: diagreport.RoleController, Start: clk.Now(), Module: diagrecord.ModuleInfo(), Salt: salt,
		Pairing: &diagreport.Pairing{Input: diagreport.Input{Entry: entry}},
	}
	return rec
}

// begin starts what the recorder observes beyond the progress hook: the
// environment, the exchange manager's messages and the log capture.
// secrets are the attempt's secret values. st is the stack the pairing
// took under the closed gate ([Controller.open]): the controller's own
// fields are not read again, Close clears them without that gate's
// readers.
func (rec *pairRecorder) begin(st stack, secrets []string, ble bool) {
	rec.mu.Lock()
	rec.secrets = diagrecord.Secrets(secrets)
	mdns := ""
	if st.names != nil {
		mdns = "go-fabric client/discovery"
	}
	rec.r.Environment = diagrecord.Environment(mdns, ble, rec.c.injectedClock)
	rec.mu.Unlock()
	if mgr := st.mgr; mgr != nil {
		rec.observe(mgr, rec.message)
	}
	if set := st.peers; set != nil {
		if observe, ok := exchangeseam.ObserveContactAttempts.(func(*peer.Set, func(exchangeseam.ContactAttempt)) func()); ok {
			rec.addStop(observe(set, rec.contactAttempt))
		}
	}
	if hub := rec.c.captures; hub != nil {
		hub.Add(rec)
		rec.addStop(func() { hub.Remove(rec) })
	}
}

// logger is log bound to the recorder (diagrecord.ReportAttr).
func (rec *pairRecorder) logger(log *slog.Logger) *slog.Logger {
	if rec == nil || log == nil {
		return log
	}
	return log.With(slog.String(diagrecord.ReportAttr, rec.id))
}

// scrub is s without the attempt's secret values; rec.mu is held.
func (rec *pairRecorder) scrub(s string) string { return rec.secrets.Replace(s) }

// ReportID implements [diagrecord.Capturer].
func (rec *pairRecorder) ReportID() string { return rec.id }

// Secrets implements [diagrecord.Capturer]: the attempt's secret
// scrubber, read under rec.mu.
func (rec *pairRecorder) Secrets() *strings.Replacer {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.secrets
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

// deviceInput is the input of a pairing of dev, a [Discovered] target.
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
	c := diagreport.Candidate{At: rec.clk.Now(), Transport: transport, Instance: dev.InstanceID, Hostname: dev.Hostname, Discriminator: &dev.D}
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

// transport is the discovery transport the attempt reached its device
// over: the winning candidate's, else the last candidate's, "" when the
// attempt tried none.
func (rec *pairRecorder) transport() string {
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	disc := &rec.r.Pairing.Discovery
	if disc.Winner != "" || len(disc.Candidates) == 0 {
		return disc.Winner
	}
	return disc.Candidates[len(disc.Candidates)-1].Transport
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
	rec.msgs.Add(m)
}

// Capture implements [diagrecord.Capturer]: a log record with secret
// attributes' values replaced and the attempt's secret values scrubbed
// from every text.
func (rec *pairRecorder) Capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.logs.Add(diagrecord.LogRecord(rec.secrets, at, level, msg, attrs))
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

// reportCommand is a command as the report names it: its schema name with a
// small first letter, "connectNetwork"; "" for one the schema does not name.
func reportCommand(cluster datatype.ClusterID, command datatype.CommandID) string {
	name, ok := versiondef.Any(func(p *schema.VersionProfile) (string, bool) { return p.CommandName(cluster, command) })
	if !ok {
		return ""
	}
	return strings.ToLower(name[:1]) + name[1:]
}

// stepData is the commissioner's evidence of a step, nil for none. rec.mu
// is held.
func (rec *pairRecorder) stepData(ev *commissioner.StepData) *diagreport.StepData {
	if ev == nil {
		return nil
	}
	d := &diagreport.StepData{
		NetworkErrorValue: ev.NetworkErrorValue, NetworkDebugText: rec.scrub(ev.NetworkDebugText),
		ScanResults: ev.ScanResults, ScanMatched: ev.ScanMatched,
		CommissionedFabrics: ev.CommissionedFabrics, SupportedFabrics: ev.SupportedFabrics,
		DatasetChannel: ev.DatasetChannel, ScanExtPANIDMatched: ev.ScanExtPANIDMatched, ScanChannels: slices.Clone(ev.ScanChannels),
	}
	if rs := ev.Reconnect; rs != nil {
		d.ReconnectProbe = rec.scrub(rs.String())
		d.Reconnect = &diagreport.ReconnectState{
			ThreadRole: rs.ThreadRoleName(), ThreadChannel: rs.ThreadChannel, Connected: rs.Connected,
		}
		if ifaces := rs.Interfaces; ifaces != nil {
			n := len(ifaces.Routable)
			d.Reconnect.RoutableAddresses, d.Reconnect.MeshLocalAddresses = &n, ifaces.MeshLocal
		}
	}
	if ev.NetworkingStatus != nil {
		s := uint8(*ev.NetworkingStatus)
		d.NetworkCommand, d.NetworkingStatus = reportCommand(netcommdef.ClusterID, ev.NetworkCommand), &s
	}
	if ev.NOCStatus != nil {
		s := uint8(*ev.NOCStatus)
		d.NOCCommand, d.NOCStatus = reportCommand(opcredsdef.ClusterID, ev.NOCCommand), &s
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
	r.Messages = rec.msgs.Items()
	r.Log = rec.logs.Items()
	r.NoteTruncated("messages", rec.msgs.Dropped)
	r.NoteTruncated("log", rec.logs.Dropped)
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
	secs := k.Sections(ctx, r)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, s := range secs {
		s.Text = rec.scrub(s.Text)
		for i := range s.Attrs {
			if diagrecord.SecretAttr(s.Attrs[i].Key) {
				s.Attrs[i].Value = "[redacted]"
			} else {
				s.Attrs[i].Value = rec.scrub(s.Attrs[i].Value)
			}
		}
		r.Sections = append(r.Sections, s)
	}
	r.Fit(diagreport.MaxBytes)
}
