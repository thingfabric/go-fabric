// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// paseCloses are the PASE sessions the bridge is closing: each from the moment
// its close is decided to the moment it ran. Meanwhile it is closed by no other
// way and keeps no new PASE exchange out ([Bridge.paseSessionExists]).
//
// mu is a leaf lock: nothing of the bridge, no port and no session registry is
// called under it, only a timer's Stop.
type paseCloses struct {
	mu   sync.RWMutex
	byID map[datatype.SessionID]*paseClose
}

// paseClose is the close of one PASE session.
type paseClose struct {
	// waits: it runs once the session has become idle, the graceful close of a
	// revoke ([Bridge.closePASESessionsOnRevoke]). The others run on their own.
	waits bool
	// cap runs a waiting close at [paseCloseDeferralCap], and timed looks at the
	// session again when its latest timed window elapses.
	cap, timed clock.Timer
}

func (c *paseClose) stop() {
	for _, t := range []clock.Timer{c.cap, c.timed} {
		if t != nil {
			t.Stop()
		}
	}
	c.cap, c.timed = nil, nil
}

// begin makes each of ids a closing session, one whose close waits for it to
// become idle with waits, and returns those that were not closing already: a
// closing session is not closed again (Session.ts:305-307 at effbe2151).
func (p *paseCloses) begin(ids []datatype.SessionID, waits bool) []datatype.SessionID {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID == nil {
		p.byID = make(map[datatype.SessionID]*paseClose)
	}
	var begun []datatype.SessionID
	for _, id := range ids {
		if _, closing := p.byID[id]; !closing {
			p.byID[id] = &paseClose{waits: waits}
			begun = append(begun, id)
		}
	}
	return begun
}

// end forgets the closes of ids: they ran, or went another way.
func (p *paseCloses) end(ids ...datatype.SessionID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		if c := p.byID[id]; c != nil {
			c.stop()
			delete(p.byID, id)
		}
	}
}

// anyOpen reports whether one of ids is not closing.
func (p *paseCloses) anyOpen(ids []datatype.SessionID) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.ContainsFunc(ids, func(id datatype.SessionID) bool { return p.byID[id] == nil })
}

// waiting returns the sessions whose close waits.
func (p *paseCloses) waiting() []datatype.SessionID {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var ids []datatype.SessionID
	for id, c := range p.byID {
		if c.waits {
			ids = append(ids, id)
		}
	}
	return ids
}

// waits reports whether sessionID's close waits. The receive path asks for
// every message.
func (p *paseCloses) waits(sessionID datatype.SessionID) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.waitingLocked(sessionID) != nil
}

func (p *paseCloses) waitingLocked(sessionID datatype.SessionID) *paseClose {
	if c := p.byID[sessionID]; c != nil && c.waits {
		return c
	}
	return nil
}

// setCap gives sessionID's waiting close the timer t for its cap. A close that
// ran meanwhile, or has one, takes none: t is stopped.
func (p *paseCloses) setCap(sessionID datatype.SessionID, t clock.Timer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.waitingLocked(sessionID); c != nil && c.cap == nil {
		c.cap = t
		return
	}
	t.Stop()
}

// setTimed gives sessionID's waiting close the timer t for its next look at the
// session, in place of the one it had. A close that ran meanwhile takes none: t
// is stopped.
func (p *paseCloses) setTimed(sessionID datatype.SessionID, t clock.Timer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.waitingLocked(sessionID)
	if c == nil {
		t.Stop()
		return
	}
	if c.timed != nil {
		c.timed.Stop()
	}
	c.timed = t
}

// run ends the wait of sessionID's close, for the one caller that runs it, or
// forgets it; false when none waits. The session is closing until
// [paseCloses.end].
func (p *paseCloses) run(sessionID datatype.SessionID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.waitingLocked(sessionID)
	if c == nil {
		return false
	}
	c.stop()
	c.waits = false
	return true
}
