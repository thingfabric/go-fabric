// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type linkKey struct{}

// TestReportLinks: a change told with its context links the next report
// of each subscription it marks — once per change, the first
// maxReportLinks since the last report — and the links leave with the
// report; a subscription the change does not reach keeps none, and a
// closed one records nothing.
func TestReportLinks(t *testing.T) {
	t.Parallel()
	onOff := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 1, Cluster: 0x0006, Attribute: 0x0000}
	onTime := onOff
	onTime.Attribute = 0x4001
	level := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 1, Cluster: 0x0008, Attribute: 0x0000}
	m := newTestManager(Config{Version: versiontest.Profile()})
	subscribe := func(p im.ConcreteAttributePath) *Subscription {
		t.Helper()
		sub, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 3600, AttributePaths: []im.ConcreteAttributePath{p}})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	wildcardOnOff := subscribe(im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, Endpoint: 1, Cluster: 0x0006})
	levelOnly := subscribe(level)
	closed := subscribe(onOff)
	closed.close()

	for i := range maxReportLinks + 3 {
		m.OnAttributesChangedLinked(context.WithValue(context.Background(), linkKey{}, i), []im.ConcreteAttributePath{onOff, onTime})
	}
	work, due := wildcardOnOff.drainDue(time.Now(), nil, true)
	if !due || len(work.paths) != 2 {
		t.Fatalf("due %v with paths %v, want both paths", due, work.paths)
	}
	if len(work.links) != maxReportLinks {
		t.Fatalf("%d links, want %d", len(work.links), maxReportLinks)
	}
	for i, l := range work.links {
		if l.Value(linkKey{}) != i {
			t.Errorf("link %d is change %v, want the first changes in order", i, l.Value(linkKey{}))
		}
	}
	if work, _ := wildcardOnOff.drainDue(time.Now(), nil, true); len(work.links) != 0 {
		t.Errorf("links outlived their report: %d", len(work.links))
	}
	levelOnly.mu.Lock()
	if len(levelOnly.pendingLinks) != 0 {
		t.Errorf("a subscription the change does not reach keeps %d links", len(levelOnly.pendingLinks))
	}
	levelOnly.mu.Unlock()
	closed.mu.Lock()
	if len(closed.pendingLinks) != 0 || len(closed.pendingDirty) != 0 {
		t.Errorf("a closed subscription recorded %d links, %d paths", len(closed.pendingLinks), len(closed.pendingDirty))
	}
	closed.mu.Unlock()
}
