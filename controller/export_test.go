// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/transport/tcp"
)

// WithCommissioningEdit is opts with edit adjusting the commissioner's
// options last, after Pair set them: a package test's seam in place of a
// field of the API (review C #82).
func WithCommissioningEdit(opts PairOptions, edit func(*CommissioningOptions)) PairOptions {
	opts.editForTest = edit
	return opts
}

// CloseBegun reports whether a Close of c has begun.
func CloseBegun(c *Controller) bool {
	c.closeMu.RLock()
	defer c.closeMu.RUnlock()
	return c.closed
}

// SetTCPListen replaces the TCP listener's constructor New binds with
// until restore runs. A test that calls it does not run in parallel:
// the constructor is the package's.
func SetTCPListen(fn func(tcp.Config) (*tcp.Listener, error)) (restore func()) {
	old := tcpListen
	tcpListen = fn
	return func() { tcpListen = old }
}

// SetRetryAddr replaces the address of the next UDP bind after a TCP
// refusal (portbind.RetryAddr) until restore runs; not in parallel.
func SetRetryAddr(fn func(listen string, err error) string) (restore func()) {
	old := retryAddr
	retryAddr = fn
	return func() { retryAddr = old }
}

// SessionMigrated runs what the controller does when the address monitor
// moved a session of addr to another address (Set.OnSessionMigrated).
func SessionMigrated(c *Controller, addr exchange.PeerAddress) { c.sessionMigrated(addr) }

// PeerSubscriptions are the controller's subscriptions registered as a
// peer's (by peer and subscription id, the ones CloseForPeer closes).
func PeerSubscriptions(c *Controller) []*interaction.Subscription {
	var out []*interaction.Subscription
	for _, s := range c.subs.Active() {
		// A sustained subscription is registered by its current peer
		// subscription's id, which it reports as its own.
		if p := c.subs.GetPeer(s.Peer(), s.ID()); p != nil {
			out = append(out, p)
		}
	}
	return out
}
