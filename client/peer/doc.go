// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package peer is the controller's view of the nodes on its fabrics: a
// [Set] of [Peer]s, each with its [Descriptor], its sessions, the
// connection process that establishes a CASE session when none is live,
// and the address monitor that follows the node's operational address
// (ADR 0020, stage 1). It is composed of client/discovery (the node's
// operational DNS-SD service and its status), client/exchange (the sessions
// and exchanges) and client/handshake (the CASE client). Its behaviour is
// that of matter.js's peers (packages/protocol/src/peer/ at effbe2151:
// PeerSet.ts, Peer.ts, PeerConnection.ts, PeerAddressMonitor.ts,
// PeerDescriptor.ts, PeerTimingParameters.ts); each file says what it has
// from there.
//
// The network profiles (network.go, NetworkProfile.ts at effbe2151)
// throttle the peers' connections, exchanges and probes per network and
// pad their MRP backoff with the network's margin; a peer's profile
// follows its medium ([Peer.SetMedium]).
//
// A peer is reached over UDP, or over TCP when an interaction requires it
// or the peer's transport preference asks for it and the peer serves it
// (transport.go, Peer.ts:358-416).
//
// Out of scope here, by ADR 0020's stage split: group peers, the BasicInformation and LIT ICD inputs of the
// session parameters (stage 4) and the client interaction (stage 3)
// beyond the liveness probe.
package peer
