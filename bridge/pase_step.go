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
)

// errPairingAborted is the outcome of a PASE step whose pairing was over when
// the step was: its window closed or another acceptor took its place, or
// another of its messages ended it. It is no further failure of the pairing:
// nothing is sent and no attempt is counted.
var errPairingAborted = errors.New("bridge: the PASE pairing was over before its message was handled")

// paseStep is one PASE message in its handler. Guarded by the router's mu.
type paseStep struct {
	// claim is the pairing's claim of the slot.
	claim uint64
	// stage is the message it handles.
	stage paseStage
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

// inPaseStep is the step of stage of the pairing key in its handler h. A
// step that is refused or establishes the session ends the pairing, and the
// result carries the pairing's span; so a pairing ends once, by one of its
// messages, and counts once (matter.js
// packages/protocol/src/session/pase/PaseServer.ts:98-120 at effbe2151).
//
// It answers [errPairingAborted] when the pairing was over before or while
// the handler ran. A session the handler established by then is closed, and
// the fail-safe it armed ends; the one of a session established in the next
// window meanwhile stays. matter.js aborts the pairing in progress when its
// PASE server closes (PaseServer.ts:231-234 at effbe2151): the message it
// waits for never comes. A pairing already past its Pake3 creates its session
// all the same (PaseServer.ts:184-202); here that session goes
// (BD-Matter-PaseSessionOfAClosedWindow).
//
// A handler that panics ends the pairing as a refused step does, unanswered:
// the panic goes on to the transport, which contains it.
func (b *Bridge) inPaseStep(src net.Addr, key HandshakeKey, stage paseStage, h PaseHandler) func(payload []byte) (stepResult, error) {
	return func(payload []byte) (stepResult, error) {
		before := b.listPASESessions()
		running, span, err := b.sc.beginPaseStep(key, stage)
		if err != nil {
			return stepResult{span: span}, err
		}
		returned := false
		defer func() {
			if !returned {
				b.endPanickedStep(src, key, running)
			}
		}()
		res, err := paseStepperOf(h).step(stage, payload)
		returned = true
		ends := res.outcome != stepAdvanced
		span, over := b.sc.endPaseStep(running, res.session, ends, b.listPASESessions())
		if !over {
			res.span = span
			return res, err
		}
		switch {
		case res.session != 0:
			b.closePASESessionAndFailSafe(b.runValues(), res.session)
		case res.outcome == stepEstablished:
			// A host's own handler does not name its session: every one that
			// opened during the step goes, but those another step recorded.
			for _, id := range b.listPASESessions() {
				if !slices.Contains(before, id) && !b.sc.paseSessionRecorded(id) {
					b.closePASESessionAndFailSafe(b.runValues(), id)
				}
			}
		}
		return stepResult{}, errPairingAborted
	}
}

// errPaseHandlerPanicked ends the span of a pairing whose handler panicked.
var errPaseHandlerPanicked = errors.New("bridge: the PASE handler panicked")

// endPanickedStep ends the pairing key, over src, whose handler panicked in
// step: its slot is free, and it counts as one failed attempt.
func (b *Bridge) endPanickedStep(src net.Addr, key HandshakeKey, step *paseStep) {
	span, over := b.sc.endPaseStep(step, 0, true, b.listPASESessions())
	if over {
		return
	}
	b.recordFailedAttempt(span.context(b.runValues()), attemptPASEPairing)
	span.end(errPaseHandlerPanicked)
	b.releaseHandshake(src, key)
}

// pairingAborted ends the handling of a message of the pairing key, over
// src, whose acceptor went: the message is acknowledged and no more.
func (b *Bridge) pairingAborted(src net.Addr, key HandshakeKey, stage paseStage) {
	b.logger.Info("matter.rx.sc.pase_aborted",
		slog.String("stage", stage.String()),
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

// closePASESessionsOf closes the PASE sessions established in the window
// through names and in every window before it, each with the fail-safe it
// armed: what is left to do once a window is revoked, for a pairing that
// completed in it after the revoke closed the sessions open at its start.
func (b *Bridge) closePASESessionsOf(ctx context.Context, through uint64) {
	for _, s := range b.sc.takePaseSessions(through) {
		b.closePASESessionAndFailSafe(ctx, s.id)
	}
}
