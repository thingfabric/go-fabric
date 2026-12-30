// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/readpass"
)

// readRun is one read while its reports are generated: a ReadRequest or a
// subscription's priming report. Its context ends with the session the read
// runs on, so a walk over the node that hands nothing out — every result
// denied, or held by the reader — ends when nobody is left to send it to,
// not only at the wait for a chunk's answer.
type readRun struct {
	cancel context.CancelCauseFunc
	pass   *readpass.Pass
	stops  []func() bool
	leave  func()
}

// beginRead starts a read of subject on sessionID. The returned context
// carries subject and the read's access-control view ([readpass.Pass]); it
// ends with ctx and with the session, its cause an [errChunkWaitAborted].
// The caller defers run.end.
func (b *Bridge) beginRead(ctx context.Context, subject contract.Subject, sessionID datatype.SessionID) (context.Context, *readRun) {
	run := &readRun{}
	readCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	run.cancel = cancel
	run.endsWith(ctx)
	run.leave = b.routing.sessionReads.enter(sessionID, run)
	readCtx, run.pass = readpass.Begin(contract.WithSubject(readCtx, subject), subject)
	return readCtx, run
}

// endsWith ends the read with ctx too: a subscription's life, the bridge's
// run.
func (r *readRun) endsWith(ctx context.Context) {
	r.stops = append(r.stops, context.AfterFunc(ctx, func() { r.cancel(errChunkWaitAborted) }))
}

// end releases the read.
func (r *readRun) end() {
	for _, stop := range r.stops {
		stop()
	}
	r.leave()
	r.cancel(nil)
}

// sessionReads holds the reads under way per session.
type sessionReads struct {
	mu   sync.Mutex
	runs map[datatype.SessionID]map[*readRun]struct{}
}

func (s *sessionReads) enter(sessionID datatype.SessionID, run *readRun) (leave func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs == nil {
		s.runs = map[datatype.SessionID]map[*readRun]struct{}{}
	}
	if s.runs[sessionID] == nil {
		s.runs[sessionID] = map[*readRun]struct{}{}
	}
	s.runs[sessionID][run] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.runs[sessionID], run)
		if len(s.runs[sessionID]) == 0 {
			delete(s.runs, sessionID)
		}
	}
}

// end ends every read of sessionID, whose session closed.
func (s *sessionReads) end(sessionID datatype.SessionID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for run := range s.runs[sessionID] {
		run.cancel(fmt.Errorf("%w: %w: session %d closed", errChunkWaitAborted, errChunkWaitDisarmed, sessionID))
	}
}
