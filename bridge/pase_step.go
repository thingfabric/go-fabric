// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// errPairingAborted is the outcome of a PASE step whose pairing ended with
// its acceptor: the window closed, or another took its place. It is no
// failure of the pairing: nothing is sent and no attempt is counted.
var errPairingAborted = errors.New("bridge: the PASE pairing ended with its commissioning window")

// paseStep is one PASE message in its handler. Guarded by the router's mu.
type paseStep struct {
	// window is the generation of the window the pairing began in.
	window uint64
	// aborted: the acceptor was detached or replaced while it ran.
	aborted bool
}

// paseSessionOf names a PASE session and the window it was established in.
type paseSessionOf struct {
	id     datatype.SessionID
	window uint64
}

// inPaseStep is process as a step of the pairing key with handler h: it
// answers [errPairingAborted] when the pairing's acceptor went before or
// while the handler ran. A session the handler established by then is
// closed, and the fail-safe it armed ends; the one of a session established
// in the next window meanwhile stays.
//
// matter.js aborts the pairing in progress when its PASE server closes
// (packages/protocol/src/session/pase/PaseServer.ts:231-234 at effbe2151):
// the message it waits for never comes. A pairing already past its Pake3
// creates its session all the same (:184-202); here that session goes
// (BD-Matter-PaseSessionOfAClosedWindow).
func (b *Bridge) inPaseStep(key HandshakeKey, h PaseHandler, process func([]byte) (mrp.HandshakeReply, error)) func([]byte) (mrp.HandshakeReply, error) {
	return func(payload []byte) (mrp.HandshakeReply, error) {
		step := b.sc.beginPaseStep(key)
		if step == nil {
			return mrp.HandshakeReply{}, errPairingAborted
		}
		reply, err := process(payload)
		var id datatype.SessionID
		if rep, ok := h.(establishedSessionReporter); ok && err == nil {
			if sid, established := rep.establishedSession(); established {
				id = sid
			}
		}
		if !b.sc.endPaseStep(step, id) {
			return reply, err
		}
		if id != 0 {
			b.closePASESessionAndFailSafe(b.runValues(), id)
		}
		return mrp.HandshakeReply{}, errPairingAborted
	}
}

// pairingAborted ends the handling of a message of the pairing key, over
// src, whose acceptor went: the message is acknowledged and no more.
func (b *Bridge) pairingAborted(src net.Addr, key HandshakeKey, stage string) {
	b.logger.Info("matter.rx.sc.pase_aborted",
		slog.String("stage", stage),
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(key.ExchangeID)))
	b.releaseHandshake(src, key)
}

// closePASESession closes the PASE session id as a revoke does
// ([Bridge.closePASESessionsOnRevoke]) and reports whether there was one
// that was not closing yet.
func (b *Bridge) closePASESession(ctx context.Context, id datatype.SessionID) bool {
	if !slices.Contains(b.listPASESessions(), id) {
		return false
	}
	b.revokePASESessions(ctx, []datatype.SessionID{id})
	return true
}

// closePASESessionAndFailSafe is [Bridge.closePASESession] that ends the
// fail-safe the session armed with it.
func (b *Bridge) closePASESessionAndFailSafe(ctx context.Context, id datatype.SessionID) {
	if !b.closePASESession(ctx, id) {
		return
	}
	if w := b.gate.attemptWin(); w != nil {
		w.expireFailSafeOf(ctx, id)
	}
}

// closePASESessionOfWindow closes the PASE session established last, with
// the fail-safe it armed, if the window it was established in is window or,
// with earlier, one before it: what is left to do once a window is closed,
// for a pairing that completed in it unseen — after a revoke closed the
// sessions open at its start, or before the window's open failed.
func (b *Bridge) closePASESessionOfWindow(ctx context.Context, window uint64, earlier bool) {
	s := b.sc.lastPaseSession()
	if s.id != 0 && (s.window == window || earlier && s.window < window) {
		b.closePASESessionAndFailSafe(ctx, s.id)
	}
}
