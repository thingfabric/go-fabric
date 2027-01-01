// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// invokeCommits are the commits one request opened: what it read of each cluster
// before its commands ran, and which of them have ended.
type invokeCommits struct {
	before map[invokedCluster]map[datatype.AttributeID]attributeReading
	wiring *changeWiring

	// mu guards ended.
	mu    sync.Mutex
	ended map[invokedCluster]bool
}

// end ends the request's part in the commit of key and returns what it holds; ok
// false, and nothing, when it has ended already.
func (c *invokeCommits) end(key invokedCluster) (e invokeEnd, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended[key] {
		return invokeEnd{}, false
	}
	c.ended[key] = true
	return c.wiring.endInvoke(key), true
}

// whileDue is ctx for the commands commits are opened for. A command that does not
// come back withholds its cluster's reports no longer than the others wait for it
// ([sessionturn.Overdue]): the commits end then, and a change the cluster's server
// reports later is reported at once. What the command changes without a report of its
// server is still found when it returns ([Bridge.reportInvokeChanges]); the cluster's
// version may advance twice for one change.
func (b *Bridge) whileDue(ctx context.Context, commits *invokeCommits) context.Context {
	if commits == nil {
		return ctx
	}
	return sessionturn.OnOverdue(ctx, func() {
		b.contain("invoke_overdue", func() { b.endInvokeCommits(ctx, commits) })
	})
}

// endInvokeCommits ends each commit that has not ended, and reports what the servers
// reported while the command ran, without a comparison.
func (b *Bridge) endInvokeCommits(ctx context.Context, commits *invokeCommits) {
	left := make(map[invokedCluster]invokeEnd)
	for key := range commits.before {
		if e, ok := commits.end(key); ok {
			left[key] = e
		}
	}
	mgr, topo := b.subscriptionManagerLocked(), b.Topology()
	for key, e := range left {
		b.reportCommandChange(ctx, topo, mgr, key, e)
	}
}
