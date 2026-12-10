// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package exchangeseam carries the one-way seams into client/exchange that
// are not public API. The first is the one through which a test
// outside client/exchange stamps traffic on a client session: the activity
// a message received from or sent to the peer records
// (exchange.Session.notifyActivity, matter.js Session.ts:142-148 at
// db021da0). The stamps decide which of a peer's sessions is the newest
// and whether the peer counts active, and they are written by the wire
// and by nothing else — a test of the peer set (client/peer) that stands
// in for traffic it did not send has no other way to reach them.
//
// Direction of the edge: package client/exchange installs the hook from
// its init; a test reads it. It mirrors
// [thingfabric.dev/go-fabric/internal/bridgeseam]: exposing the stamp
// on exchange.Session would make it a production affordance every consumer
// sees, when the only honest caller is a test. The seam is
// module-internal, so it cannot become a consumer-visible surface.
//
// The second is the establishing CASE session (client/handshake), in the
// two forms the session's role selects. The initiator's: a secure session
// registered before Sigma3 goes out, which holds what the responder sends
// on it until the initiator has the responder's Success, and its
// activation then. Ahead of matter.js (BD-Matter-CASEClient-SessionBeforeSigma3).
// The responder's: a secure session registered establishing at its
// creation, which processes what the initiator sends and is seen by peer
// loss and close, and its completion when the Success went out (full
// handshake) or arrived (resumption) — matter.js NodeSession.isEstablishing
// and completeEstablishment (NodeSession.ts:209-251 at db91886c). The
// establishing state is the handshake's affair, not a consumer's, so it is
// not a field of exchange.SecureSessionConfig.
//
// The third is the manager's release without its wait, for a transport
// that owns a manager and must release its own resources between the two
// (controller/ble's Channel.Close, #739): exchange.Manager.Close releases
// and then waits for the handlers, and a transport that closed its link
// only after that wait would hold the link for as long as a handler
// blocked in host code. The release alone is no consumer's affair — a
// consumer closes the manager, and Close is idempotent — so it is not a
// method of exchange.Manager.
package exchangeseam

// The hooks, in form V: this package must not import client/exchange
// (client/exchange imports it to install them), so each is held as any and
// carries its function type in its comment; a consumer asserts that type
// once, at its own package initialisation, so a mismatch fails the first
// test that links it, not a call. Each is set by client/exchange's init;
// nil until that package is linked.
var (
	// NotifyActivity is func(*exchange.Session, bool): it records traffic
	// on the session; received true is a message from the peer, which
	// also moves the stamp the peer's active threshold and the
	// newest-session order are judged on.
	NotifyActivity any
	// NewEstablishingSecureSession is func(*exchange.Manager,
	// exchange.SecureSessionConfig) (*exchange.Session, error): it
	// registers in the manager the secure session the config describes,
	// before its handshake finished. For an initiator (Responder false)
	// messages that decrypt on it are held, and exchange.Manager.SessionsFor
	// does not list it, until ActivateSecureSession. For a responder
	// (Responder true) its messages are processed and SessionsFor lists
	// it; the per-peer cap ignores it until
	// CompleteSecureSessionEstablishment.
	NewEstablishingSecureSession any
	// ActivateSecureSession is func(*exchange.Session): it ends the
	// establishment of a session from NewEstablishingSecureSession: it is
	// listed, and the messages it held are delivered in the order
	// received.
	ActivateSecureSession any
	// CompleteSecureSessionEstablishment is func(*exchange.Session,
	// func()) bool: it ends the establishment of a CASE responder's
	// session from NewEstablishingSecureSession and reports whether it is
	// established: false when the session is closing and so never
	// established. onEstablished, when not nil, runs once inside the
	// establishment — after the session became established, before what
	// the establishment sets off (the per-peer cap) — and only in the call
	// that established it.
	CompleteSecureSessionEstablishment any
	// ReleaseManager is func(*exchange.Manager, context.Context): it
	// marks the manager closed and closes every session and attached
	// channel, the channels bounded by ctx, without waiting for the
	// handlers — the release half of exchange.Manager.Close, which a
	// later Close repeats as a no-op before its wait.
	ReleaseManager any
)
