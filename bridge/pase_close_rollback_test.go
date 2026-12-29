// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/internal/failsafetest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
)

// rollbackRig is a bridge with a real session table holding a
// commissioning's PASE session and a CASE session on the same fabric, the
// root's GeneralCommissioning wired by the bridge alone, and an ACL that
// grants Administer to the CASE subject only: a request on the PASE
// session is served only through the commissioning channel's implicit
// Administer grant.
type rollbackRig struct {
	b                 *Bridge
	gc                *core.GeneralCommissioning
	fs                *core.FailSafeControl
	mgr               *operational.Manager
	peerConn          deadlineConn
	peers             map[datatype.SessionID]*channel.Session
	pasePeer          *channel.Session
	casePeer          *channel.Session
	paseSession       uint16
	caseSession       uint16
	pasePeerSession   uint16
	casePeerSession   uint16
	exchange          datatype.ExchangeID
	peerAddr          *net.UDPAddr
	afterRollbackHook func(ctx context.Context)
}

// newRollbackRig builds the rig; adopt puts the PASE session on the
// fabric, as AddNOC does.
func newRollbackRig(t *testing.T, adopt bool) *rollbackRig {
	t.Helper()
	const (
		bridgeNodeID datatype.NodeID      = 0x0B0B
		peerNodeID   datatype.NodeID      = 0x1234
		fabric       datatype.FabricIndex = 1
	)
	r := &rollbackRig{pasePeerSession: 0x0177, casePeerSession: 0x0191, exchange: 0x6000}
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	nw := newTestNet()
	b := startOnLogged(t, nw, wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: clk},
		slog.New(slog.DiscardHandler), nil)
	r.b = b
	b.AttachACLLister(caseAdministerACL{fabric: fabric, subject: uint64(peerNodeID)})
	gc, gcRole := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{
		Version:            versiontest.Profile(),
		LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 600, Clock: clk,
	})
	r.gc = gc
	r.fs = gcRole.Control()
	// The host's hook runs before the bridge's session closer
	// (trackRollbackLocked): what it defers past the response runs
	// before a close the closer defers.
	gcRole.OnExpiry(func(ctx context.Context, _ core.FailSafeExpiry) {
		if r.afterRollbackHook != nil {
			r.afterRollbackHook(ctx)
		}
	})
	mustAttachRoot(t, b, []contract.ClusterServer{gc})

	mgr := operational.NewManager()
	mgr.SetClock(clk)
	b.AttachSessionRegistry(mgr)
	r.mgr = mgr
	b.AttachSessionLookup(mustSessionLookup(t, func(id datatype.SessionID) (*channel.Session, bool) {
		if e, ok := r.open(uint16(id)); ok {
			return e.Session(), true
		}
		return nil, false
	}, func(id datatype.SessionID) (SessionDescriptor, bool) {
		if e, ok := r.open(uint16(id)); ok && e.Session() != nil {
			return entryDescriptor(e), true
		}
		return SessionDescriptor{}, false
	}))

	secret := []byte("pase-shared-secret")
	paseStake, err := mgr.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	r.paseSession = uint16(paseStake.ID)
	if _, err := mgr.OpenFromPase(paseStake, operational.PASESession{LocalNodeID: bridgeNodeID, PeerNodeID: peerNodeID + 1, PeerSessionID: datatype.SessionID(r.pasePeerSession), SharedSecret: secret}); err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	if adopt {
		if err := mgr.AdoptFabricIndex(datatype.SessionID(r.paseSession), fabric); err != nil {
			t.Fatalf("AdoptFabricIndex: %v", err)
		}
	}
	derived, err := hkdf.Key(sha256.New, secret, nil, "SessionKeys", 48)
	if err != nil {
		t.Fatal(err)
	}
	r.pasePeer, err = channel.New(channel.Config{
		EncryptKey: derived[0:16], DecryptKey: derived[16:32],
		LocalNodeID: peerNodeID + 1, PeerNodeID: bridgeNodeID, InitialCounter: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	var keys sigma.SessionKeys
	for i := range keys.I2RKey {
		keys.I2RKey[i], keys.R2IKey[i] = byte(0x10+i), byte(0x60+i)
	}
	caseStake, err := mgr.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	r.caseSession = uint16(caseStake.ID)
	if _, err := openStaked(mgr, caseStake, fabric, bridgeNodeID, peerNodeID, datatype.SessionID(r.casePeerSession), nil, keys); err != nil {
		t.Fatalf("openStaked: %v", err)
	}
	r.casePeer, err = channel.New(channel.Config{
		EncryptKey: keys.I2RKey[:], DecryptKey: keys.R2IKey[:],
		LocalNodeID: peerNodeID, PeerNodeID: bridgeNodeID, InitialCounter: 4000,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.peers = map[datatype.SessionID]*channel.Session{datatype.SessionID(r.pasePeerSession): r.pasePeer, datatype.SessionID(r.casePeerSession): r.casePeer}
	peer := memPeer(t, nw)
	r.peerConn, r.peerAddr = peer, peer.UDPAddr()
	return r
}

// open reports the session table's entry for id, if it is open.
func (r *rollbackRig) open(id uint16) (*operational.Entry, bool) {
	e, err := r.mgr.Get(datatype.SessionID(id))
	return e, err == nil && e != nil
}

// sendOver dispatches payload on the PASE session (pase) or the CASE one.
func (r *rollbackRig) sendOver(t *testing.T, pase bool, payload []byte) error {
	t.Helper()
	r.exchange++
	peer, session := r.casePeer, r.caseSession
	if pase {
		peer, session = r.pasePeer, r.paseSession
	}
	return r.b.dispatch(context.Background(), encryptIMFromPeer(t, peer, datatype.SessionID(session), message.ProtocolHeader{
		Opcode: im.OpcodeInvokeRequest, ExchangeID: r.exchange, Initiator: true, NeedsAck: true,
	}, payload), routeOf(r.peerAddr))
}

// invokeResponsesOn counts the InvokeResponses among got that went out on
// the peer session peerSession.
func invokeResponsesOn(got []peerDatagram, peerSession uint16) int {
	n := 0
	for _, d := range got {
		if d.sessionID == datatype.SessionID(peerSession) && d.proto.ProtocolID == im.InteractionModelProtocolID &&
			d.proto.Opcode == im.OpcodeInvokeResponse {
			n++
		}
	}
	return n
}

// paseProbe is what a request on the PASE session got when it was sent in
// the window between the rollback's handler and its response's
// after-response work.
type paseProbe struct {
	sessionOpen bool  // the PASE session was still in the table when the response was out
	err         error // the probe's dispatch error
}

// TestArmFailSafeZeroClosesThePASESessionByTheExchangeItArrivedOn pins
// when the rollback of ArmFailSafe with expiry 0 closes the PASE session.
// matter.js hands the command's exchange down
// (packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:90-95,
// packages/protocol/src/common/FailsafeTimer.ts:61-65,
// packages/protocol/src/common/FailsafeContext.ts:283 at 2fc8945be) and
// the force close defers only for an exchange of the PASE session itself
// (packages/protocol/src/session/Session.ts:336-339, :315-317 at
// 2fc8945be): over CASE the PASE session is closed inside the handler,
// before the response; over the PASE session it closes once the response
// is out. A close deferred past the response for every interaction would
// leave the PASE session open after a response over CASE.
func TestArmFailSafeZeroClosesThePASESessionByTheExchangeItArrivedOn(t *testing.T) {
	t.Parallel()
	// probeAfterResponse arms the rig so that, when the rollback runs, a
	// request on the PASE session — ArmFailSafe(60), which needs
	// Administer — is sent once the rollback's response is out and before
	// any close the bridge deferred past it.
	probeAfterResponse := func(t *testing.T, r *rollbackRig) <-chan paseProbe {
		t.Helper()
		got := make(chan paseProbe, 1)
		r.afterRollbackHook = func(ctx context.Context) {
			if !im.DeferAfterResponse(ctx, func() {
				_, open := r.open(r.paseSession)
				done := make(chan error, 1)
				go func() { done <- r.sendOver(t, true, encodeArmFailSafe(t, 60)) }()
				wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				select {
				case err := <-done:
					got <- paseProbe{sessionOpen: open, err: err}
				case <-wait.Done():
					t.Error("the probe on the PASE session did not return")
					got <- paseProbe{sessionOpen: open, err: wait.Err()}
				}
			}) {
				t.Error("the rollback's context carries no pending after-response list: the test checks nothing")
			}
		}
		return got
	}

	t.Run("over CASE, closed before the response", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newRollbackRig(t, true)
			// The commissioning's fail-safe, moved onto the fabric by AddNOC.
			if err := r.fs.ArmFailSafeFor(context.Background(), 60, 1); err != nil {
				t.Fatalf("ArmFailSafeFor: %v", err)
			}
			probe := probeAfterResponse(t, r)
			if err := r.sendOver(t, false, encodeArmFailSafe(t, 0)); err != nil {
				t.Fatalf("dispatch of ArmFailSafe(0) over CASE: %v", err)
			}
			p := <-probe
			got := readPeerDatagrams(t, r.peerConn, r.b.LocalAddr(), 300*time.Millisecond, r.peers)
			if n := invokeResponsesOn(got, r.casePeerSession); n != 1 {
				t.Fatalf("InvokeResponses on the CASE session = %d, want the ArmFailSafeResponse: %+v", n, got)
			}
			// The PASE session was gone by the time the response was out.
			if p.sessionOpen {
				t.Errorf("the PASE session %d was still open after the ArmFailSafeResponse went out over CASE; matter.js closes it inside the handler", r.paseSession)
			}
			// A request on it in that window is not served.
			if !errors.Is(p.err, ErrSessionMissing) {
				t.Errorf("a request on the PASE session after the rollback = %v, want ErrSessionMissing", p.err)
			}
			if n := invokeResponsesOn(got, r.pasePeerSession); n != 0 {
				t.Errorf("the bridge answered %d request(s) on the PASE session after the rollback closed it", n)
			}
			if r.gc.FailSafeArmed() {
				t.Error("a request on the PASE session re-armed the fail-safe its rollback had just ended")
			}
			if _, ok := r.open(r.caseSession); !ok {
				t.Error("the CASE session the command arrived on was closed")
			}
		})
	})

	t.Run("over the PASE session, closed after the response", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newRollbackRig(t, false)
			if err := r.sendOver(t, true, encodeArmFailSafe(t, 60)); err != nil {
				t.Fatalf("dispatch of ArmFailSafe(60) over PASE: %v", err)
			}
			if !r.gc.FailSafeArmed() {
				t.Fatal("ArmFailSafe(60) over PASE did not arm the fail-safe: the test checks nothing")
			}
			_ = readPeerDatagrams(t, r.peerConn, r.b.LocalAddr(), 300*time.Millisecond, r.peers)
			var openAfterResponse bool
			r.afterRollbackHook = func(ctx context.Context) {
				if !im.DeferAfterResponse(ctx, func() { _, openAfterResponse = r.open(r.paseSession) }) {
					t.Error("the rollback's context carries no pending after-response list: the test checks nothing")
				}
			}
			if err := r.sendOver(t, true, encodeArmFailSafe(t, 0)); err != nil {
				t.Fatalf("dispatch of ArmFailSafe(0) over PASE: %v", err)
			}
			got := readPeerDatagrams(t, r.peerConn, r.b.LocalAddr(), 300*time.Millisecond, r.peers)
			if n := invokeResponsesOn(got, r.pasePeerSession); n != 1 {
				t.Fatalf("InvokeResponses on the PASE session = %d, want the ArmFailSafeResponse: %+v", n, got)
			}
			if !openAfterResponse {
				t.Error("the PASE session closed before its own ArmFailSafeResponse was out")
			}
			if _, ok := r.open(r.paseSession); ok {
				t.Errorf("the PASE session %d is still open after the response of its rollback", r.paseSession)
			}
		})
	})
}
