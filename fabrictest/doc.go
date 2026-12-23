// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fabrictest runs Matter devices and controllers of this module in
// one test process, on an in-memory network and one test clock, so a test
// commissions a device and talks to it over the wire with no chip-tool, no
// radio and no socket.
//
// It follows matter.js's testing support at the pinned commit
// (packages/node/src/testing): [Site] is MockSite (mock-site.ts) — devices
// and controllers on one simulated network, closed with the site; [Device]
// exposes what MockServerNode does (mock-server-node.ts) — the node (its
// store and endpoints through [Device.Node]), local server access
// ([Device.Act]); the wire helpers [Read], [Write], [Invoke] and
// [Subscribe] follow the
// `interaction` namespace of node-helpers.ts; and the site's default clock
// is a [thingfabric.dev/go-fabric/clock/clocktest.Fake], matter.js's
// MockTime (packages/testing/src/mocks/time.ts).
//
// A test of a device mapping:
//
//	site := fabrictest.NewSite(t, fabrictest.Options{})
//	pair := site.CommissionedPair(fabrictest.PairOptions{
//		Device: fabrictest.Topology{Bridged: []node.Endpoint{myPlug}},
//	})
//	ep, _ := pair.Device.EndpointOf("plug:1")
//	// onoffdef is thingfabric.dev/go-fabric/cluster/spec/onoff, client
//	// thingfabric.dev/go-fabric/controller/client
//	res, err := fabrictest.Invoke(ctx, pair, ep, onoffdef.ToggleRequest{})
//
// A site takes a [TB], the part of [testing.TB] the package calls: a
// test passes its *testing.T, and the site closes when the test ends. Code
// that runs outside a test — a program, a command, an Example — passes a
// [Program] instead, which holds the site's temporary directory, cleanups,
// log and context until [Program.Close], and panics on what would fail a
// test ([Program.Fatalf]). The package example runs that way, with a
// checked output.
//
// What runs:
//
//   - A device is a node.Node ([Site.AddDevice]) with its own in-memory
//     stores (store/memstore and endpoint/memstore; on SQLite in the
//     test's temporary directory with [Options].StoreOnDisk), an
//     mdns.Noop advertiser and the site's clock (node.Config.Clock). Its bridge serves the
//     production transport/udp.Listener over a socket of the in-memory
//     network, so every datagram it receives, answers or initiates takes
//     the production UDP path. [Device.Restart] starts a new node on the
//     same store and address.
//   - A controller ([Site.AddController]) is the module's controller stack
//     (controller/, ADR 0020): exchange manager, DNS-SD cache, certificate
//     authority, fabric, peer set, subscription registry, commissioner with
//     its CASE responder and client node registry, all on the site's clock.
//     [Controller.CommissionNode] commissions a device through the registry
//     as matter.js controller.peers.commission does, and
//     [Controller.Restart] starts the stack again on its stores.
//   - The in-memory network ([Network]) addresses every host like UDP, by
//     an IPv6 link-local address the site hands out (fe80::<index>, port
//     5540), and can lose, delay (on the site's clock) and duplicate
//     datagrams ([NetOptions]). The site answers the controllers' DNS-SD
//     queries from what the devices publish: the commissionable record
//     while a window is open, the operational record per fabric.
//   - Multicast ([Network.Members], [Device.MulticastGroups],
//     [Network.WatchMemberships], [Network.FailJoins]) follows matter.js's
//     MockNetwork (packages/general/src/net/mock/MockNetwork.ts): a host's
//     production listener joins and leaves IPv6 multicast groups on the
//     in-memory network, which keeps them per host address — past the
//     socket's close, as MockNetwork keeps them on the host — and delivers a
//     datagram sent to a group to every host holding it. A test asserts the
//     groups a node joined, the joins and leaves it made, and injects join
//     failures; the site has one interface per host and routes nothing. A
//     node's group messages (node.Node.Groups' senders) leave through its
//     bridge's socket on the network, as MockUdpSocket.send sends them, so
//     a [Network.Filter] sees each as one datagram to the group and every
//     member receives it.
//   - [Options].Loopback puts every host on a real UDP socket on [::1]
//     instead, for a test that needs sockets. On a fake clock such a site
//     runs alone among the process's loopback sites: a parallel test's
//     [NewSite] waits until the open one's test ends.
//
// Time. A fake clock moves only when the test moves it — [Site.Step] —
// or inside [Site.Run] and [Site.Eventually], which every helper here
// uses: while the work has not finished, they advance the clock to its
// next deadline each time the site has been quiet for the settle period
// — no datagram sent or queued, no work counted in hand on a host
// (internal/inflight: a datagram being handled, a message an exchange's
// reader has not finished with, a report being sent, a host callback, a
// node's start or stop), and no goroutine of the process working but the
// sites' own pollers (on an in-memory site with a fake clock for at most a
// short grace, on any other for at most a second with nothing on the site
// moving; before a step to a far deadline longer, a fifth of its length) — so
// a timer the work waits on fires. That is MockTime.resolve, which moves
// time only while no task and no host operation is pending. A site given
// clock.System runs on the wall clock, and Run only runs the work.
//
// What the site leaves to the test. A test fails on what it asserts and
// on the site's own refusals: a host that cannot be built, an address in
// use, a wait that ran out ([ErrWaited], naming the work in flight). Some
// things reach the test's log only: an error of what the site closes, at
// the end or at a restart (a node's stop, a store's or a socket's close),
// and a controller socket's serve that ended before its stack stopped it;
// counted work that held a fake clock past a second with nothing moving
// (on an in-memory site 100 ms, in a process idle all that time), and a process that stayed busy as long, after which the site moves on —
// as matter.js's MockTime abandons a host operation pending past
// MAX_HOST_ASYNC_MS (packages/testing/src/mocks/time.ts:70, :170-177 at
// effbe2151). A stuck host operation does not fail a test by itself.
// DNS-SD is answered from the records the devices publish, each on an
// mdns.Noop advertiser, so the production responder (its announcements,
// goodbyes and question handling) is not on the path; and [Pair.Grant]
// writes the access control list to the device's store, not through the
// AccessControl cluster, so it emits no AccessControl event
// (R2-P6-test-2519).
//
// The package is test support: it is imported from _test.go files, its
// hosts accept the CSA test attestation chain and their credentials are
// fixed and public.
package fabrictest
