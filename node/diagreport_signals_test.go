// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/node"
)

// The recorder's handling of signal sequences a site cannot time
// reliably: the signals are handed to it as the bridge and the core
// servers hand them.

// signalDevice is an uncommissioned device whose recorder the test feeds.
func signalDevice(t *testing.T) (*fabrictest.Site, *fabrictest.Device, func(pairsignal.Event)) {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	dev := site.AddDevice(fabrictest.Topology{})
	return site, dev, func(e pairsignal.Event) { node.PairSignal(dev.Node(), e) }
}

const signalPeer = "[fe80::9]:5540"

// beginArmed is a PASE attempt over IP that armed the fail-safe.
func beginArmed(send func(pairsignal.Event)) {
	send(pairsignal.Event{Kind: pairsignal.PASEReceived, Stage: "pbkdf_param_req", Peer: signalPeer, Transport: "ip"})
	send(pairsignal.Event{Kind: pairsignal.FailSafeArmed, Cause: "pase", Seconds: 60})
}

// signalAddNOC is an AddNOC answered with success, adding fabric.
func signalAddNOC(send func(pairsignal.Event), fabric datatype.FabricIndex) {
	send(pairsignal.Event{
		Kind: pairsignal.Command, Cluster: uint32(opcredsdef.ClusterID), Command: uint32(opcredsdef.CmdAddNoc), PASE: true,
		Fields:   opcredsdef.AddNocRequest{AdminVendorId: 0xFFF1, NocValue: []byte{1}},
		Response: opcredsdef.NocResponse{FabricIndex: &fabric},
	})
}

// deviceReports are dev's device-side reports, kept now.
func deviceReports(t *testing.T, dev *fabrictest.Device) []*diagreport.Report {
	t.Helper()
	node.PairFlush(dev.Node())
	var out []*diagreport.Report
	kept := dev.Node().DiagnosticReports(diagreport.KindPairing)
	for i := range kept {
		if kept[i].Role == diagreport.RoleDevice {
			if r, ok := dev.Node().DiagnosticReport(kept[i].ID); ok {
				out = append(out, r)
			}
		}
	}
	return out
}

// TestNodeDiagnosticReportOtherFabricIgnored: while a second
// administrator commissions the node, the first fabric re-establishes
// CASE and subscribes again. Before AddNOC no Sigma1, CASE or
// subscription is the attempt's; after it, only the new fabric's.
func TestNodeDiagnosticReportOtherFabricIgnored(t *testing.T) {
	t.Run("never operational", func(t *testing.T) {
		_, dev, send := signalDevice(t)
		beginArmed(send)
		send(pairsignal.Event{Kind: pairsignal.Sigma1Received, Peer: signalPeer})
		node.PairCASEOpened(dev.Node(), 1)
		node.PairSubscribed(dev.Node(), 1)
		signalAddNOC(send, 2)
		send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeTimer})
		rs := deviceReports(t, dev)
		if len(rs) != 1 {
			t.Fatalf("%d reports", len(rs))
		}
		op := rs[0].Commissionee.Operational
		if !op.Sigma1At.IsZero() || !op.CASEAt.IsZero() || !op.SubscriptionAt.IsZero() {
			t.Fatalf("the other fabric's sessions were recorded: %+v", op)
		}
		if rs[0].Diagnosis.Code != diagreport.CodeControllerNeverOperational {
			t.Fatalf("code %s", rs[0].Diagnosis.Code)
		}
	})
	t.Run("commissioned", func(t *testing.T) {
		_, dev, send := signalDevice(t)
		beginArmed(send)
		signalAddNOC(send, 2)
		node.PairCASEOpened(dev.Node(), 1)
		node.PairSubscribed(dev.Node(), 1)
		if rs := deviceReports(t, dev); len(rs) != 0 {
			t.Fatalf("kept before the end: %d", len(rs))
		}
		node.PairCASEOpened(dev.Node(), 2)
		send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeCommissioned})
		node.PairSubscribed(dev.Node(), 2)
		rs := deviceReports(t, dev)
		if len(rs) != 1 || rs[0].Outcome != diagreport.OutcomeSucceeded {
			t.Fatalf("reports %d", len(rs))
		}
		if op := rs[0].Commissionee.Operational; op.CASEAt.IsZero() || op.SubscriptionAt.IsZero() {
			t.Fatalf("operational %+v", op)
		}
	})
}

// TestNodeDiagnosticReportPASERestarted: a second PBKDFParamRequest — the
// bridge names it "pbkdf_param_req" — abandons the first attempt.
func TestNodeDiagnosticReportPASERestarted(t *testing.T) {
	_, dev, send := signalDevice(t)
	for range 2 {
		send(pairsignal.Event{Kind: pairsignal.PASEReceived, Stage: "pbkdf_param_req", Peer: signalPeer, Transport: "ip"})
		send(pairsignal.Event{Kind: pairsignal.PASEReplied, Stage: "pbkdf_param_req", Opcode: 0x21, Peer: signalPeer, Transport: "ip"})
	}
	rs := deviceReports(t, dev)
	if len(rs) != 1 {
		t.Fatalf("%d reports", len(rs))
	}
	c := rs[0].Commissionee
	a := c.Attempts[len(c.Attempts)-1]
	if c.End != "pase-restarted" || a.LastReceived != "PBKDFParamRequest" || a.LastSent != "PBKDFParamResponse" || a.Result != diagreport.AttemptAbandoned {
		t.Fatalf("end %q attempt %+v", c.End, a)
	}
}

// TestNodeDiagnosticReportRestartAfterCommissioned: a restart while a
// commissioned attempt waits for its first subscription keeps a
// succeeded report, not a cancelled one.
func TestNodeDiagnosticReportRestartAfterCommissioned(t *testing.T) {
	_, dev, send := signalDevice(t)
	beginArmed(send)
	signalAddNOC(send, 1)
	send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeCommissioned})
	node.PairFlush(dev.Node())
	node.PairRestarted(dev.Node())
	rs := deviceReports(t, dev)
	if len(rs) != 1 {
		t.Fatalf("%d reports", len(rs))
	}
	if rs[0].Outcome != diagreport.OutcomeSucceeded || rs[0].Commissionee.End != pairsignal.FailSafeCommissioned || rs[0].Commissionee.AdminVendorID == nil {
		t.Fatalf("outcome %s, body %+v", rs[0].Outcome, rs[0].Commissionee)
	}
}

// TestNodeDiagnosticReportStrayBLE: a central that drops while an attempt
// runs over IP is the window's evidence, not the attempt's radio state.
func TestNodeDiagnosticReportStrayBLE(t *testing.T) {
	_, dev, send := signalDevice(t)
	beginArmed(send)
	send(pairsignal.Event{Kind: pairsignal.BTP, Stage: "connected", Peer: "aa:bb:cc:dd:ee:ff"})
	send(pairsignal.Event{Kind: pairsignal.BTP, Stage: "closed", Cause: "remote-disconnected", Peer: "aa:bb:cc:dd:ee:ff"})
	send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeTimer})
	rs := deviceReports(t, dev)
	if len(rs) != 1 {
		t.Fatalf("%d reports", len(rs))
	}
	c := rs[0].Commissionee
	if len(c.BLE) != 0 || rs[0].Diagnosis.Code == diagreport.CodeBLETransportFailed {
		t.Fatalf("BLE %+v, code %s", c.BLE, rs[0].Diagnosis.Code)
	}
	if c.Window.Opened.IsZero() == (len(c.WindowBLE) == 2) {
		t.Fatalf("window %+v, window BLE %+v", c.Window, c.WindowBLE)
	}
}

// TestNodeDiagnosticReportWindowReplaced: an administrator's window that
// replaces the node's own ends a PASE attempt with "replaced" — the state
// of the close's transition, not the window's state when the hook runs,
// which is the new window's already.
func TestNodeDiagnosticReportWindowReplaced(t *testing.T) {
	_, dev, send := signalDevice(t)
	win := dev.Node().Bridge().CommissioningWindow()
	if !win.IsOpen(context.Background()) {
		if err := dev.Node().OpenBasicWindow(context.Background(), randomCredentials(t, 0)); err != nil {
			t.Fatal(err)
		}
	}
	send(pairsignal.Event{Kind: pairsignal.PASEReceived, Stage: "pbkdf_param_req", Peer: signalPeer, Transport: "ip"})
	if err := win.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600, Kind: core.WindowKindBasic, Discriminator: 0x0ABC}); err != nil {
		t.Fatal(err)
	}
	rs := deviceReports(t, dev)
	if len(rs) != 1 {
		t.Fatalf("%d reports", len(rs))
	}
	if rs[0].Commissionee.End != "replaced" || rs[0].Outcome != diagreport.OutcomeCancelled {
		t.Fatalf("end %q outcome %s", rs[0].Commissionee.End, rs[0].Outcome)
	}
}

// TestNodeDiagnosticReportSecretBeforeHandling: the Wi-Fi credentials the
// server hands over before it handles AddOrUpdateWiFiNetwork are scrubbed
// from a log line the handling writes, in every form.
func TestNodeDiagnosticReportSecretBeforeHandling(t *testing.T) {
	_, dev, send := signalDevice(t)
	beginArmed(send)
	secret := []byte("hunter22-wifi")
	send(pairsignal.Event{Kind: pairsignal.Secret, Secret: secret})
	node.PairLog(dev.Node(), "joining with hunter22-wifi (68756e74657232322d77696669)")
	send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeTimer})
	rs := deviceReports(t, dev)
	if len(rs) != 1 {
		t.Fatalf("%d reports", len(rs))
	}
	found := false
	for _, l := range rs[0].Log {
		if strings.Contains(l.Message, "hunter22") || strings.Contains(l.Message, "68756e74") {
			t.Fatalf("log line holds the credential: %q", l.Message)
		}
		found = found || strings.HasPrefix(l.Message, "joining with [redacted]")
	}
	if !found {
		t.Fatalf("the scrubbed line is missing: %+v", rs[0].Log)
	}
}

// TestNodeDiagnosticReportHostSection: a host's section is added to the
// node's device-side report, a secret attribute in it redacted; removed,
// it adds nothing.
func TestNodeDiagnosticReportHostSection(t *testing.T) {
	_, dev, send := signalDevice(t)
	remove := dev.Node().AddDiagnosticSection(diagreport.KindPairing, func(_ context.Context, _ *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{{Source: "host", Title: "Host view", Attrs: []diagreport.Attr{{Key: "entity", Value: "light.kitchen"}, {Key: "password", Value: "nope"}}}}
	})
	beginArmed(send)
	send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeTimer})
	rs := deviceReports(t, dev)
	if len(rs) != 1 || len(rs[0].Sections) != 1 {
		t.Fatalf("reports %d", len(rs))
	}
	if a := rs[0].Sections[0].Attrs; a[0].Value != "light.kitchen" || a[1].Value != "[redacted]" {
		t.Fatalf("section attrs %+v", a)
	}
	remove()
	beginArmed(send)
	send(pairsignal.Event{Kind: pairsignal.FailSafeEnded, Cause: pairsignal.FailSafeTimer})
	if rs := deviceReports(t, dev); len(rs) != 2 || len(rs[0].Sections)+len(rs[1].Sections) != 1 {
		t.Fatalf("after remove: %d reports", len(rs))
	}
}
