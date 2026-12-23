// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// authModeLookup describes each session it holds with its auth mode.
type authModeLookup map[datatype.SessionID]datatype.AuthMode

func (l authModeLookup) Lookup(datatype.SessionID) (*channel.Session, bool) { return nil, false }

func (l authModeLookup) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	m, ok := l[id]
	return SessionDescriptor{AuthMode: m}, ok
}

// armedFailSafe is a fail-safe the window checks and the bridge expires.
type armedFailSafe struct{ armed atomic.Bool }

func (f *armedFailSafe) FailSafeArmed() bool                         { return f.armed.Load() }
func (f *armedFailSafe) ExpireFailSafeArmedOverPASE(context.Context) { f.armed.Store(false) }
func (f *armedFailSafe) ExpireFailSafeOnPASEClosed(context.Context)  { f.armed.Store(false) }
func (f *armedFailSafe) ExpireFailSafeOfPASESession(context.Context, datatype.SessionID) {
	f.armed.Store(false)
}

// TestPeerCloseSessionOnPASEEndsTheFailSafe: the peer's CloseSession on a
// PASE session ends the fail-safe (matter.js
// packages/protocol/src/common/FailsafeContext.ts:77-86 at effbe2151;
// connectedhomeip src/app/server/CommissioningWindowManager.cpp:676-690 at
// 043d5633); one on a CASE session does not reach the fail-safe, as in
// connectedhomeip — matter.js would end a fail-safe that CASE session
// armed (by_design BD-chip-FailSafeEndsOnPASECloseOnly).
func TestPeerCloseSessionOnPASEEndsTheFailSafe(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachSessionRegistry(&fakeSessionRegistry{})
		b.AttachSessionLookup(authModeLookup{7: datatype.AuthModeCASE, 9: datatype.AuthModePASE})
		fs := &armedFailSafe{}
		w, err := NewCommissioningWindow(CommissioningWindowConfig{FailSafeChecker: fs, FailSafeExpirer: fs})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.AttachCommissioningWindow(w); err != nil {
			t.Fatal(err)
		}
		fs.armed.Store(true)
		proto := scProto(mrp.SCOpcodeStatusReport, 5, false, 0)
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: 7, MessageCounter: 1}, proto: proto}, closeSessionStatusReportBody()); err != nil {
			t.Fatal(err)
		}
		if !fs.armed.Load() {
			t.Fatal("a CASE session's CloseSession ended the fail-safe")
		}
		if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: 9, MessageCounter: 1}, proto: proto}, closeSessionStatusReportBody()); err != nil {
			t.Fatal(err)
		}
		if fs.armed.Load() {
			t.Fatal("the PASE session's CloseSession left the fail-safe armed")
		}
	})
}
