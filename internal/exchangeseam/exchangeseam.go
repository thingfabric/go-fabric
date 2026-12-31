// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package exchangeseam carries the one-way seams into client/exchange that
// are not public API. The first is the one through which a test
// outside client/exchange stamps traffic on a client session: the activity
// a message received from or sent to the peer records
// (exchange.Session.notifyActivity, matter.js Session.ts:142-148 at
// 2fc8945be). The stamps decide which of a peer's sessions is the newest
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
// and completeEstablishment (NodeSession.ts:216-258 at 2fc8945be). The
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
//
// The fourth is the manager's tracer port, for the handshakes and the
// interactions that run on the manager: the tracer is configured once,
// on exchange.Config, and the packages above read it here rather than
// through an exported accessor — a consumer configures the tracer, it
// never needs to read it back.
//
// The fifth is a session's cipher, for a test that reads the wire: with it
// the test decrypts what an in-memory network carried to the session.
package exchangeseam

import (
	"net/netip"
	"time"
)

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
	// ObserveMessages is func(*exchange.Manager, func(MessageEvent))
	// (stop func()): it registers fn for every message the manager sends,
	// retransmits or receives, at header level, until stop. fn runs inline
	// on the sending or receiving goroutine, outside the manager's locks;
	// a message an exchange sends is reported under that exchange's own
	// lock (the send and its record are one step there), so fn must not
	// block and must not call into the exchange layer. The diagnostic
	// report's recorder (controller/diagreport.go) is its one user.
	ObserveMessages any
	// ObserveContactAttempts is func(*peer.Set, func(ContactAttempt))
	// (stop func()), set by client/peer's init: it registers fn for every
	// operational contact attempt of the set's connection processes — the
	// peer and the address a CASE handshake is about to be tried on —
	// until stop. fn runs on the attempt's goroutine, outside the set's
	// and the peer's locks. The diagnostic report's recorder takes the
	// addresses a commissioning's operational reconnect dials from it, so
	// it attributes the reconnect's Sigma1s by address and not by opcode.
	ObserveContactAttempts any
	// ManagerTracer is func(*exchange.Manager) tracing.Port: the tracer
	// port of the manager's exchange.Config.Tracer, the zero port for a
	// nil manager. client/handshake and client/interaction begin their
	// spans on it, so the stack has one wiring point.
	ManagerTracer any
	// ManagerClock is func(*exchange.Manager) clock.Clock: the manager's
	// clock, on which client/handshake ends the steps of a handshake that the
	// caller's cancel does not reach.
	ManagerClock any
	// ExchangeTracer is func(*exchange.Exchange) tracing.Port: the tracer
	// port of the exchange's manager, for a handler that holds only the
	// exchange a peer opened.
	ExchangeTracer any
	// SecureChannel is func(*exchange.Session) *channel.Session: the
	// session's cipher, nil on the unsecured session. TESTING ONLY.
	SecureChannel any
)

// ContactAttempt is one operational contact attempt of a peer set: the
// peer by fabric index and node id, and the address tried.
type ContactAttempt struct {
	FabricIndex uint8
	NodeID      uint64
	Addr        netip.AddrPort
	TCP         bool
}

// MessageEvent is one message an exchange manager sent or received, at
// header level: never its payload, only the decoded status of a Secure
// Channel StatusReport or an Interaction Model StatusResponse.
type MessageEvent struct {
	At       time.Time
	Outbound bool
	// Secure reports an encrypted session, FabricIndex its fabric (0 on a
	// PASE session).
	Secure      bool
	FabricIndex uint8
	SessionID   uint16
	PeerNodeID  uint64
	// Peer is the session's route: its address, or a BLE peripheral.
	Peer       string
	PeerAddr   netip.AddrPort
	ExchangeID uint16
	Initiator  bool
	ProtocolID uint16
	Opcode     uint8
	Counter    uint32
	NeedsAck   bool
	HasAck     bool
	AckCounter uint32
	Duplicate  bool
	// Retransmission is 0 for a first transmission, n for the n-th
	// retransmission.
	Retransmission int
	// Size is the application payload's length in bytes.
	Size int
	// HasStatus marks a Secure Channel StatusReport: General, StatusProtocol
	// (vendor in the upper half) and StatusCode are its fields.
	HasStatus      bool
	General        uint16
	StatusProtocol uint32
	StatusCode     uint16
	// IMStatus is an Interaction Model StatusResponse's status, -1 for
	// another message.
	IMStatus int
}
