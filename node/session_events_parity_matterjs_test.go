// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
)

// sessionLog records the Observers' session hooks.
type sessionLog struct {
	mu     sync.Mutex
	events []string
	last   map[string]node.SessionInfo
}

func (l *sessionLog) add(kind string, s node.SessionInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s.PASE {
		kind += "(pase)"
	}
	l.events = append(l.events, kind)
	if l.last == nil {
		l.last = map[string]node.SessionInfo{}
	}
	l.last[kind] = s
}

func (l *sessionLog) count(kind string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.events {
		if e == kind {
			n++
		}
	}
	return n
}

func (l *sessionLog) lastOf(kind string) node.SessionInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last[kind]
}

// TestSessionEventsParity ports the emission points of matter.js
// SessionsBehavior (packages/node/src/behavior/system/sessions/
// SessionsBehavior.ts at effbe2151): `opened` for an established session
// but not a PASE one (:58-65), `subscriptionsChanged` when a subscription
// is added to it (:76-95), and `closed` for an announced session (:67-74)
// — here when the fabric is removed and its sessions go (W5-api-19).
func TestSessionEventsParity(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	log := &sessionLog{}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Observers.OnSessionOpened = func(_ context.Context, s node.SessionInfo) { log.add("opened", s) }
		cfg.Observers.OnSessionClosed = func(_ context.Context, s node.SessionInfo) { log.add("closed", s) }
		cfg.Observers.OnSubscriptionsChanged = func(_ context.Context, s node.SessionInfo) { log.add("subscriptions", s) }
	}}})
	ctx := parityCtx(t)
	if err := site.Eventually(ctx, "a CASE session announced", func() bool { return log.count("opened") > 0 }); err != nil {
		t.Fatal(err)
	}
	if n := log.count("opened(pase)"); n != 0 {
		t.Errorf("%d PASE sessions announced, want none (SessionsBehavior.ts:58)", n)
	}
	opened := log.lastOf("opened")
	if opened.FabricIndex == 0 || opened.PeerNodeID == 0 {
		t.Errorf("opened %+v, want the CASE session's fabric and peer", opened)
	}

	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: bidef.ClusterID, Attribute: bidef.AttrNodeLabel, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{path}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := site.Eventually(ctx, "the subscription reported", func() bool {
		return log.count("subscriptions") > 0 && log.lastOf("subscriptions").Subscriptions == 1
	}); err != nil {
		t.Fatalf("%v; events %v", err, log.events)
	}

	idx := fabricIndexOf(t, p)
	if err := site.Run(ctx, func(ctx context.Context) error {
		return p.Device.Act(func(n *node.Node) error { return n.RemoveFabric(ctx, idx) })
	}); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the session closed", func() bool { return log.count("closed") > 0 }); err != nil {
		t.Fatalf("%v; events %v", err, log.events)
	}
	if closed := log.lastOf("closed"); closed.ID == 0 || closed.FabricIndex != idx {
		t.Errorf("closed %+v, want a session of fabric %d", closed, idx)
	}
}
