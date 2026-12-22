// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// stepOf is a step the router takes that answers as process does, with what
// handler names of its session and its initiator.
func stepOf(process func([]byte) (mrp.HandshakeReply, error), handler any) func([]byte) (stepResult, error) {
	return func(payload []byte) (stepResult, error) {
		reply, err := process(payload)
		return resultOf(reply, err, handler), err
	}
}

// resultOf is the result of a step that answered with reply and err.
func resultOf(reply mrp.HandshakeReply, err error, handler any) stepResult {
	res := stepResult{reply: reply, peer: statedParams(handler)}
	switch {
	case err != nil || failureReport(reply):
	case establishedBy(reply):
		res.outcome, res.session = stepEstablished, namedSession(handler)
	default:
		res.outcome = stepAdvanced
	}
	return res
}

// establishedSession names the session the adapter's last handshake
// established.
func (a *CaseAdapter) establishedSession() (datatype.SessionID, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.establishedSessionID, a.established
}
