// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"database/sql"
	"log/slog"
	"net/netip"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/tcp"
)

// WithCommissioningEdit is opts with edit adjusting the commissioner's
// options last, after Pair set them: a package test's seam in place of a
// field of the API.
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

// OnGroupPolicyChanged runs fn inside a [Groups.Set] that changed the address
// policy, before the group is mapped to its key set.
func OnGroupPolicyChanged(c *Controller, fn func()) {
	c.groups.mgr.OnGroupcastChanged(func(context.Context, datatype.FabricIndex) { fn() })
}

// GroupsHoldRequests reports whether a request to a group would wait now for a
// change of the groups.
func GroupsHoldRequests(c *Controller) bool {
	c.groups.gate.mu.Lock()
	defer c.groups.gate.mu.Unlock()
	return c.groups.gate.changing
}

// PeerSubscriptions are the controller's subscriptions registered as a
// peer's (by peer and subscription id, the ones CloseForPeer closes).
func PeerSubscriptions(c *Controller) []*interaction.Subscription {
	peerSubscription := interactionseam.PeerSubscription.(func(*interaction.Subscriptions, exchange.PeerAddress, uint32) *interaction.Subscription) //nolint:forcetypeassert // the seam's type
	var out []*interaction.Subscription
	for _, s := range c.subs.Active() {
		// A sustained subscription is registered by its current peer
		// subscription's id, which it reports as its own.
		if p := peerSubscription(c.subs, s.Peer(), s.ID()); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// LoadDiagnosticReports is what a controller on db would load of the kept
// diagnostic reports: their heads, newest first.
func LoadDiagnosticReports(ctx context.Context, db *sql.DB) ([]diagreport.Summary, error) {
	k := newReportKeeper(store.New(db), slog.Default())
	if err := k.Load(ctx); err != nil {
		return nil, err
	}
	return k.Summaries(""), nil
}

// DeviceAtForTest is a device at ip and port, for a package test.
func DeviceAtForTest(ip string, port uint16) client.Device {
	return client.Device{Addresses: []discovery.Address{{IP: netip.MustParseAddr(ip), Port: port}}}
}

// addrPort is ip on the Matter port.
func addrPort(ip string) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr(ip), 5540) }

// WithoutIPSearch is opts with the IP network left out of Pair's search,
// so a site device that is on the network is reached over BLE.
func WithoutIPSearch(opts PairOptions) PairOptions {
	opts.withoutIP = true
	return opts
}

// ServedACL is the access control list c's own endpoints are served under.
func ServedACL(ctx context.Context, c *Controller, fabric datatype.FabricIndex) ([]contract.ACLEntry, error) {
	return servedACL{c: c, s: c.served, ota: c.otaProvider != nil}.ListACL(ctx, fabric)
}

// PublishedRecords are the records the controller's advertiser holds.
func PublishedRecords(c *Controller) []mdns.Service { return c.announced.adv.Active() }
