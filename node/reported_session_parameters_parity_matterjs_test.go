// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

// A port of matter.js packages/node/test/node/ReportedSessionParametersTest.ts
// at effbe2151: both ends keep what the peer sent in PASE and CASE
// establishment (:46-54) and in a resumed CASE session (:56-76). The
// controller's record is client/exchange.Session.ReportedParameters, the
// device's is node.SessionInfo.PeerIdleInterval (secure/operational.Entry
// .PeerMRPIntervals). The intervals are the test's (:16-17): the controller
// 2345 ms / 234 ms, the device 1234 ms / 321 ms.

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

const (
	rspControllerIdle = 2345 * time.Millisecond
	rspDeviceIdle     = 1234 * time.Millisecond
)

func rspOptions() fabrictest.PairOptions {
	return fabrictest.PairOptions{
		Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
			cfg.Sessions = &node.SessionIntervals{Idle: rspDeviceIdle, Active: 321 * time.Millisecond}
		}},
		Controller: fabrictest.ControllerOptions{Sessions: &controller.SessionIntervals{Idle: rspControllerIdle, Active: 234 * time.Millisecond}},
	}
}

// deviceReportedIdle is the matter.js helper reportedIdle(sessions, isPase)
// on the device's side (ReportedSessionParametersTest.ts:42-44): the PeerIdleInterval of every open session
// of the kind.
func deviceReportedIdle(n *node.Node, pase bool) []time.Duration {
	var out []time.Duration
	sessions := n.SessionDiagnostics().Sessions
	for i := range sessions {
		if sessions[i].PASE == pase {
			out = append(out, sessions[i].PeerIdleInterval)
		}
	}
	return out
}

func wantAll(t *testing.T, what string, got []time.Duration, want time.Duration) {
	t.Helper()
	if len(got) == 0 {
		t.Fatalf("%s: no session", what)
	}
	for _, g := range got {
		if g != want {
			t.Errorf("%s: reported idle %v, want %v (all: %v)", what, g, want, got)
		}
	}
}

// TestReportedSessionParametersParityMatterJS ports "holds what the peer
// sent in PASE and CASE establishment" (ReportedSessionParametersTest.ts:46-54).
func TestReportedSessionParametersParityMatterJS(t *testing.T) {
	holdSite(t)
	site := quietSite(t)
	opts := rspOptions()
	ctrl := site.AddController(opts.Controller)
	ctx := context.Background()

	// PASE: the device's record of the controller, the controller's of the
	// device (ReportedSessionParametersTest.ts:50-51). A device of its own: a device holds one PASE
	// session at a time, so the commissioning below pairs a second one.
	paseDev := site.AddDevice(opts.Device)
	pase, err := ctrl.PASE(ctx, paseDev)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "device PASE", deviceReportedIdle(paseDev.Node(), true), rspControllerIdle)
	if rp := fabrictestseam.PairOf(pase).PASESession().ReportedParameters(); rp == nil || time.Duration(rp.SessionIdleInterval)*time.Millisecond != rspDeviceIdle {
		t.Errorf("controller PASE: reported %+v, want idle %v", rp, rspDeviceIdle)
	}

	// CASE (ReportedSessionParametersTest.ts:52-53), on a second device commissioned to the end.
	dev := site.AddDevice(opts.Device)
	pair, err := ctrl.Commission(ctx, dev, opts.Commission)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "device CASE", deviceReportedIdle(dev.Node(), false), rspControllerIdle)
	var ctrlIdle []time.Duration
	for _, s := range fabrictestseam.PairOf(pair).Peer().Sessions() {
		if rp := s.ReportedParameters(); rp != nil {
			ctrlIdle = append(ctrlIdle, time.Duration(rp.SessionIdleInterval)*time.Millisecond)
		}
	}
	wantAll(t, "controller CASE", ctrlIdle, rspDeviceIdle)
}

// awaitDeviceRecord waits until the device of p holds the resumption
// record the controller resumes from. The controller saves its record
// before its CASE handshake returns; the device saves its own only once
// its Success went out (node caseEstablishment.save after
// bridge.completeEstablishment), on the goroutine of the handshake's
// unsecured session, so commissioning can finish — and a resuming Sigma1
// arrive on another unsecured session — before the device's record is in
// place. The device then answers with a full Sigma2, and no session is
// resumed: CI run 48004770790 (#726). matter.js saves the responder's
// record later still, after the Success's acknowledgement wait
// (packages/protocol/src/session/case/CaseServer.ts:341, :367 at
// effbe2151); its test resolves the graceful closes with macrotasks
// before it reconnects (packages/node/test/node/ReportedSessionParametersTest.ts:64-68).
// The same wait as clientPair.awaitResponderRecord (#578).
func awaitDeviceRecord(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair) {
	t.Helper()
	mine, ok, _ := fabrictestseam.ControllerOf(p.Controller).Resumption().FindResumptionRecord(context.Background(), fabrictestseam.PairOf(p).Peer().Address())
	if !ok {
		t.Fatal("the controller holds no resumption record of the device")
	}
	if err := site.Eventually(ctx, "the device's resumption record of the controller", func() bool {
		sessions := p.Device.Node().SessionDiagnostics().Sessions
		for i := range sessions {
			if sessions[i].PASE {
				continue
			}
			theirs, err := p.Device.Node().Store().GetResumptionByPeer(ctx, sessions[i].FabricIndex, sessions[i].PeerNodeID)
			if err == nil && bytes.Equal(theirs.ResumptionID, mine.ResumptionID) {
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
}

// TestReportedSessionParametersResumedParityMatterJS ports "holds what the
// peer sent in a resumed CASE session" (ReportedSessionParametersTest.ts:56-76): after the controller
// drops its session, the next interaction resumes CASE (Sigma2_Resume) and
// both ends still hold the peer's intervals.
func TestReportedSessionParametersResumedParityMatterJS(t *testing.T) {
	holdSite(t)
	// The site keeps its debug log for a failure (#726).
	site := loggedSite(t)
	p := site.CommissionedPair(rspOptions())
	ctx := context.Background()
	awaitDeviceRecord(ctx, t, site, p)

	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0028, Attribute: 0x0001} // BasicInformation.VendorName
	// Under Site.Run: the reconnect's timers run on the site's clock.
	err := site.Run(ctx, func(ctx context.Context) error {
		fabrictestseam.PairOf(p).Peer().Disconnect(ctx, errors.New("test: drop the session for a resume"))
		_, err := fabrictestseam.PairOf(p).Interaction().Read(ctx, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{path}})
		return err
	})
	if err != nil {
		t.Fatalf("read after the drop: %v", err)
	}
	resumed := false
	var resumedID datatype.SessionID
	for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
		if !s.Resumed() {
			continue
		}
		resumed = true
		resumedID = s.PeerSessionID()
		if rp := s.ReportedParameters(); rp == nil || time.Duration(rp.SessionIdleInterval)*time.Millisecond != rspDeviceIdle {
			t.Errorf("controller resumed CASE: reported %+v, want idle %v", rp, rspDeviceIdle)
		}
	}
	if !resumed {
		t.Fatal("no resumed CASE session on the controller")
	}
	// The device establishes a resumed session on the controller's
	// Success, which its read can overtake, and lists none still
	// establishing: wait for it, so the check below covers it and not only
	// the session the controller dropped.
	if err := site.Eventually(ctx, "the resumed session on the device", func() bool {
		for _, s := range p.Device.Node().SessionDiagnostics().Sessions {
			if s.ID == resumedID {
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	wantAll(t, "device resumed CASE", deviceReportedIdle(p.Device.Node(), false), rspControllerIdle)
}
