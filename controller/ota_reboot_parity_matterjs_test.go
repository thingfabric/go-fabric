// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/node"
)

// The reboot-armer case of matter.js's OtaTest
// (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151) that runs a
// device and listens on the report notifications the armer is fed;
// controller.ObserveArmer is that listener here (export_ota_test.go).

// reportLog records the sessions the armer is told the device's reports
// arrived over.
type reportLog struct {
	mu       sync.Mutex
	sessions []*exchange.Session
}

func observeReports(r *otaRig, p exchange.PeerAddress) *reportLog {
	l := &reportLog{}
	controller.ObserveArmer(r.c, &controller.ArmerObserver{
		ReportStarted: func(s peer.ArmerSession) {
			if s.Peer() == p {
				l.mu.Lock()
				l.sessions = append(l.sessions, controller.ArmerSessionOf(s))
				l.mu.Unlock()
			}
		},
	})
	return l
}

func (l *reportLog) reports() []*exchange.Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sessions)
}

// TestOTAReportAnnouncesItsSessionParity ports OtaTest.ts:1075-1135: each
// report the device pushes over the sustained subscription announces to
// the armer the session it arrived over — the peer's one live session
// (ClientSubscriptions.reportStarted, which the armer observes at
// RebootResubscribeArmer.ts:77 at effbe2151; the Go controller's
// reportStarted).
func TestOTAReportAnnouncesItsSessionParity(t *testing.T) {
	t.Parallel()
	r := newOTARigWith(t, nil, nil)
	p := r.peer(t)
	log := observeReports(r, p)
	set := func(v uint32) {
		t.Helper()
		if err := r.dev.Act(func(n *node.Node) error {
			return n.Root().BasicInformation.SetSoftwareVersion(context.Background(), v, "v")
		}); err != nil {
			t.Fatal(err)
		}
	}
	set(99)
	r.eventually(t, "the first report", func() bool { return len(log.reports()) >= 1 })
	first := len(log.reports())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := r.site.Step(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	set(100)
	r.eventually(t, "the second report", func() bool { return len(log.reports()) > first })
	live := controller.PeerSessions(r.c, p)
	if len(live) != 1 {
		t.Fatalf("%d live sessions with the device, want 1", len(live))
	}
	for i, s := range log.reports() {
		if s != live[0] {
			t.Fatalf("report %d announced session %v, want the live %v", i, s, live[0])
		}
	}
}

// TestOTASessionActivityIsThePeersLastMessage: the update manager is given
// when a node last sent on a session, for its admission of a query
// (SoftwareUpdateManager.ts:1845, :1863 at effbe2151); a session the stack
// does not hold has none.
func TestOTASessionActivityIsThePeersLastMessage(t *testing.T) {
	t.Parallel()
	r := newOTARigWith(t, nil, nil)
	live := controller.PeerSessions(r.c, r.peer(t))
	if len(live) == 0 {
		t.Fatal("no session with the device")
	}
	at, ok := controller.SessionActivity(r.c, live[0].ID())
	if !ok || !at.Equal(live[0].ActiveTimestamp()) {
		t.Fatalf("activity %v, %v; want %v", at, ok, live[0].ActiveTimestamp())
	}
	if _, ok := controller.SessionActivity(r.c, 0); ok {
		t.Fatal("an activity for a session the stack does not hold")
	}
}
