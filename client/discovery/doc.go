// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package discovery is the controller's DNS-SD browser: it finds
// commissionable nodes on the network and follows the operational
// instance of a commissioned one (ADR 0020, stage 1).
//
// It has the behaviour of these parts of matter.js's discovery stack, read
// at 2fc8945be:
//
//   - [Names] and [Name] are the shared record cache, matter.js
//     DnssdNames and DnssdName (packages/general/src/net/dns-sd/).
//   - [Service] is the live view of one DNS-SD service name, matter.js
//     IpService; [Service.Resolve] runs IpServiceResolution.
//   - [Solicitor] sends the queries, once or on a retry schedule,
//     matter.js DnssdSolicitor / QueryMulticaster.
//   - [TXTData] and [ParseTXTData] are the TXT parser, matter.js
//     DiscoveryData of packages/protocol/src/common/Scanner.ts.
//   - [Scanner] is matter.js's CommissionableMdnsScanner
//     (packages/protocol/src/mdns/).
//   - [Names.Service] gives the operational service of one node, the way
//     a matter.js Peer owns an IpService for its
//     `<CFID>-<NODEID>._matter._tcp.local` name.
//
// matter.js runs this stack on one JavaScript event loop and coalesces most
// of what one tick of it changes. Here the unit is a turn, and all it
// changes is coalesced (notes/parity/by_design.md BD-Matter-DnssdNameTurn).
// A turn is one exported call, one received packet or the timers due at one
// time, run under the one lock that guards a [Names] and everything built
// on it. In a turn, after its own work, each name whose records changed
// tells its observers once and a name nothing needs is dropped; then each
// service whose addresses or parameters changed tells its observers once;
// and last one query is put together for all that was asked for on the way.
// Two calls in a row are two turns, so they send two. Packets and callbacks
// leave after the lock is released ([Names] has the rule for callbacks).
//
// The package imports mdns, clock, datatype, internal/netiface, internal/observe,
// internal/ordered, internal/outbox and the standard library only; it does not import
// bridge/, node/, device/ or endpoint/ (ADR 0020).
package discovery
