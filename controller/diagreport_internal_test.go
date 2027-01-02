// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	threaddiag "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
)

// TestCaptureRedactsAtTheSource: while an attempt runs, the controller's
// handler hands it every record down to Debug, whatever the host's level;
// a secret attribute's value and the attempt's secret values never reach
// the report; a record bound to another attempt does not enter it; the
// host's handler still sees only its own level; after the attempt
// nothing is captured.
func TestCaptureRedactsAtTheSource(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	c.captures = &diagrecord.Hub{}
	var host strings.Builder
	log := slog.New(diagrecord.NewHandler(slog.NewTextHandler(&host, &slog.HandlerOptions{Level: slog.LevelWarn}), c.captures))
	rec := c.newPairRecorder("pair")
	rec.begin(stack{}, attemptSecrets(20202021, "MT:Y.K90AFN00KA0648G00", PairOptions{WiFi: &WiFiNetwork{SSID: "HomeNet", Credentials: "hunter2-wifi"}}), false)
	other := c.newPairRecorder("pair")
	c.captures.Add(other)
	log.With(slog.Group("g", slog.String("note", "MT:Y.K90AFN00KA0648G00"))).Debug("matter.test.debug",
		slog.Int("passcode", 20202021), slog.String("detail", "passcode 20202021, password hunter2-wifi"), slog.String("ssid", "HomeNet"))
	rec.logger(log).Info("matter.test.own")
	other.logger(log).Info("matter.test.other")
	log.Warn("matter.test.warn")
	rec.progress(PairingStep{Number: 2, Sub: 2, Name: "PASE", Phase: PairingStarted})
	rec.progress(PairingStep{Number: 2, Sub: 2, Name: "PASE", Phase: PairingFailed, Err: errors.New("bad code 20202021")})
	r := rec.finish(context.Background(), errors.New("failed with hunter2-wifi"))
	log.Debug("matter.test.after")
	c.captures.Remove(other)
	b, _ := r.JSON(diagreport.Full)
	out := string(b)
	for _, leak := range []string{"20202021", "hunter2-wifi", "Y.K90AFN00KA0648G00", "matter.test.other", "matter.test.after"} {
		if strings.Contains(out, leak) {
			t.Errorf("the report holds %q", leak)
		}
	}
	for _, want := range []string{"matter.test.debug", "matter.test.own", "matter.test.warn", "HomeNet", "[redacted]", `"g.note"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	if strings.Contains(host.String(), "matter.test.debug") || !strings.Contains(host.String(), "matter.test.warn") {
		t.Fatalf("the host's handler saw %q", host.String())
	}
	if c.captures.Running() != 0 {
		t.Fatal("a capture still runs")
	}
	if g := slog.New(diagrecord.NewHandler(slog.DiscardHandler, c.captures)).WithGroup(""); g == nil {
		t.Fatal("WithGroup")
	}
}

// TestRecorderUncancelableIsNoStep: the report that a cancel comes too late
// neither ends the running step nor enters the diagnostic report as one.
func TestRecorderUncancelableIsNoStep(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	c.captures = &diagrecord.Hub{}
	rec := c.newPairRecorder("pair")
	for _, phase := range []PairingPhase{PairingStarted, PairingUncancelable, PairingSucceeded} {
		rec.progress(PairingStep{Number: 20, Sub: 1, Name: commissioner.StepComplete, Phase: phase})
		if want := diagreport.StepRunning; phase == PairingUncancelable && rec.r.Steps[0].Result != want {
			t.Errorf("the step is %q after the report, want %q", rec.r.Steps[0].Result, want)
		}
	}
	if s := rec.r.Steps; len(s) != 1 || s[0].Result != diagreport.StepSucceeded {
		t.Fatalf("steps %+v, want the one that succeeded", s)
	}
}

// TestRecorderMessages: the recorder keeps a candidate's messages and
// the sessions they travelled on; while the operational reconnect runs,
// the messages to and from the addresses the peer set dials for the
// commissioned node — not another node's CASE in the same window, and
// nothing the set dials after the reconnect ended.
func TestRecorderMessages(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	rec := c.newPairRecorder("pair")
	idx := rec.candidate("ip", DeviceAtForTest("fe80::1", 5540))
	ev := func(ip string, secure bool, session uint16, op uint8) exchangeseam.MessageEvent {
		return exchangeseam.MessageEvent{PeerAddr: addrPort(ip), Secure: secure, SessionID: session, Opcode: op, IMStatus: -1}
	}
	rec.message(ev("fe80::1", false, 0, 0x20))
	rec.message(ev("fe80::2", false, 0, 0x20))
	rec.message(exchangeseam.MessageEvent{PeerAddr: addrPort("fe80::1"), Secure: true, SessionID: 9, Opcode: 8, ProtocolID: 1, IMStatus: -1})
	rec.message(exchangeseam.MessageEvent{Secure: true, SessionID: 9, Opcode: 1, ProtocolID: 1, IMStatus: 0x80})
	rec.message(ev("fd00::7", false, 0, 0x30)) // before the reconnect: no attempt named it
	rec.mu.Lock()
	rec.opNode = 0x77
	rec.mu.Unlock()
	rec.progress(PairingStep{Number: 18, Sub: 1, Name: "Reconnect", Phase: PairingStarted})
	rec.contactAttempt(exchangeseam.ContactAttempt{NodeID: 0x77, Addr: addrPort("fd00::7")})
	rec.contactAttempt(exchangeseam.ContactAttempt{NodeID: 0x88, Addr: addrPort("fd00::8")})
	rec.message(ev("fd00::7", false, 0, 0x30))
	rec.message(ev("fd00::8", false, 0, 0x30)) // a second node's CASE in the window
	rec.message(exchangeseam.MessageEvent{PeerAddr: addrPort("fd00::8"), Opcode: 0x31, IMStatus: -1})
	rec.message(exchangeseam.MessageEvent{PeerAddr: addrPort("fd00::7"), Opcode: 0x40, HasStatus: true, General: 1, StatusCode: 1, IMStatus: -1})
	rec.message(exchangeseam.MessageEvent{PeerAddr: addrPort("fd00::9"), Secure: true, FabricIndex: 1, PeerNodeID: 0x88, SessionID: 20, Opcode: 8, ProtocolID: 1, IMStatus: -1})
	rec.progress(PairingStep{Number: 18, Sub: 1, Name: "Reconnect", Phase: PairingFailed, Err: errors.New("x")})
	rec.contactAttempt(exchangeseam.ContactAttempt{NodeID: 0x77, Addr: addrPort("fd00::a")})
	rec.message(ev("fd00::a", false, 0, 0x30)) // after the reconnect
	rec.candidateEnded(idx, false, errors.New("x"))
	r := rec.finish(context.Background(), errors.New("x"))
	if len(r.Messages) != 5 {
		t.Fatalf("messages %+v", r.Messages)
	}
	if r.Messages[1].Session != diagreport.SessionPASE || r.Messages[2].IMStatus == nil || *r.Messages[2].IMStatus != 0x80 || r.Messages[3].Opcode != 0x30 || r.Messages[4].Status == nil {
		t.Fatalf("messages %+v", r.Messages)
	}
	if r.Pairing.Discovery.Candidates[0].Result != "failed" {
		t.Fatalf("candidate %+v", r.Pairing.Discovery.Candidates[0])
	}
}

// TestCaptureAcrossAttempts: a record no attempt is named in reaches every
// running recorder scrubbed of every attempt's secrets, and the binding
// holds inside a logger's group.
func TestCaptureAcrossAttempts(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	c.captures = &diagrecord.Hub{}
	log := slog.New(diagrecord.NewHandler(slog.DiscardHandler, c.captures))
	one, two := c.newPairRecorder("pair"), c.newPairRecorder("pair")
	one.begin(stack{}, []string{"11112222"}, false)
	two.begin(stack{}, []string{"33334444"}, false)
	log.Info("matter.test.unbound", slog.String("detail", "codes 11112222 and 33334444"))
	log.WithGroup("g").With(slog.String(diagrecord.ReportAttr, two.id)).Info("matter.test.grouped")
	for _, rec := range []*pairRecorder{one, two} {
		rec.progress(PairingStep{Number: 2, Sub: 2, Name: "PASE", Phase: PairingStarted})
	}
	r1 := one.finish(context.Background(), nil)
	r2 := two.finish(context.Background(), nil)
	b1, _ := r1.JSON(diagreport.Full)
	b2, _ := r2.JSON(diagreport.Full)
	for _, b := range [][]byte{b1, b2} {
		if strings.Contains(string(b), "11112222") || strings.Contains(string(b), "33334444") {
			t.Fatalf("a report holds an attempt's secret: %s", b)
		}
		if !strings.Contains(string(b), "matter.test.unbound") {
			t.Fatal("the unbound record is missing")
		}
	}
	if strings.Contains(string(b1), "matter.test.grouped") || !strings.Contains(string(b2), "matter.test.grouped") {
		t.Fatal("the grouped binding was not honoured")
	}
}

// TestStepDataCarriesThreadComparison (#831): the commissioner's probe
// state and Thread scan comparison reach the report's step data as data.
func TestStepDataCarriesThreadComparison(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	rec := c.newPairRecorder("pair")
	ch, matched, routable, connected, leader := uint16(11), true, 0, true, threaddiag.RoutingRoleLeader
	rec.mu.Lock()
	d := rec.stepData(&commissioner.StepData{
		DatasetChannel: &ch, ScanExtPANIDMatched: &matched, ScanChannels: []uint16{25},
		Reconnect: &commissioner.ReconnectState{ThreadRole: &leader, ThreadChannel: &ch, Connected: &connected, Interfaces: &commissioner.ReconnectInterfaces{MeshLocal: 3}},
	})
	rec.mu.Unlock()
	if d.DatasetChannel == nil || *d.DatasetChannel != 11 || d.ScanExtPANIDMatched == nil || !*d.ScanExtPANIDMatched || len(d.ScanChannels) != 1 || d.ScanChannels[0] != 25 {
		t.Fatalf("scan comparison %+v", d)
	}
	want := &diagreport.ReconnectState{ThreadRole: "Leader", ThreadChannel: &ch, Connected: &connected, RoutableAddresses: &routable, MeshLocalAddresses: 3}
	if !reflect.DeepEqual(d.Reconnect, want) {
		t.Fatalf("reconnect %+v", d.Reconnect)
	}
}

// TestStepDataNamesCommandsAsTheReportFormat: the report's JSON names the
// command a status answers as it always has, whichever types the
// commissioner's data has, and names none without a status.
func TestStepDataNamesCommandsAsTheReportFormat(t *testing.T) {
	t.Parallel()
	c, _ := traced()
	rec := c.newPairRecorder("pair")
	rec.mu.Lock()
	defer rec.mu.Unlock()
	net, noc := netcommdef.NetworkCommissioningStatusAuthFailure, opcredsdef.NodeOperationalCertStatusTableFull
	for _, tc := range []struct {
		data *commissioner.StepData
		want string
	}{
		{&commissioner.StepData{NetworkCommand: netcommdef.CmdAddOrUpdateWiFiNetwork, NetworkingStatus: &net}, `{"networking_status":7,"network_command":"addOrUpdateWiFiNetwork"}`},
		{&commissioner.StepData{NetworkCommand: netcommdef.CmdAddOrUpdateThreadNetwork, NetworkingStatus: &net}, `{"networking_status":7,"network_command":"addOrUpdateThreadNetwork"}`},
		{&commissioner.StepData{NetworkCommand: netcommdef.CmdConnectNetwork, NetworkingStatus: &net}, `{"networking_status":7,"network_command":"connectNetwork"}`},
		{&commissioner.StepData{NOCCommand: opcredsdef.CmdAddNoc, NOCStatus: &noc}, `{"noc_command":"addNoc","noc_status":5}`},
		{&commissioner.StepData{NOCCommand: opcredsdef.CmdUpdateFabricLabel, NOCStatus: &noc}, `{"noc_command":"updateFabricLabel","noc_status":5}`},
		{&commissioner.StepData{Reconnect: &commissioner.ReconnectState{}}, `{"reconnect_probe":"the device reports no network state","reconnect":{}}`},
		{&commissioner.StepData{}, `{}`},
	} {
		got, err := json.Marshal(rec.stepData(tc.data))
		if err != nil || string(got) != tc.want {
			t.Errorf("%s (%v), want %s", got, err, tc.want)
		}
	}
}
