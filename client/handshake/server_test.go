// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// controllerNodeID is our node id on the responder tests' fabric.
const controllerNodeID datatype.NodeID = 0x0000_0000_0001_1111

// responderRig is a CASE server on one manager (the controller) and a
// second manager acting as the node that opens CASE to it, both holding
// identities a bridgetest CA minted on one fabric.
type responderRig struct {
	onResolve  atomic.Pointer[func()]
	server     *handshake.CASEServer
	serverMgr  *exchange.Manager
	serverRec  *recorder
	serverAddr *net.UDPAddr
	store      *handshake.MemoryResumptionStore
	sessions   chan *exchange.Session
	// saved is told of every record the responder saved
	// ([responderRig.accepted]).
	saved chan struct{}
	// onSession, when set, runs in OnSession before the session is
	// passed on.
	onSession atomic.Pointer[func(s *exchange.Session)]

	nodeMgr    *exchange.Manager
	nodeRec    *recorder
	nodeFabric handshake.Fabric
	nodeStore  *handshake.MemoryResumptionStore
	ca         *bridgetest.Commissioner

	// findErr, when set, is what the responder's store answers a lookup
	// by resumption id with; logs holds the responder's log.
	findErr atomic.Pointer[error]
	// saveErr, when set, is what the responder's store answers a save
	// with, saving nothing.
	saveErr atomic.Pointer[error]
	logs    lockedBuffer
}

// fabricOf is our side of the bridgetest CA's fabric as node nodeID with
// fabric index index.
func fabricOf(t *testing.T, c *bridgetest.Commissioner, nodeID datatype.NodeID, index uint8) handshake.Fabric {
	t.Helper()
	id := c.ControllerIdentity(nodeID)
	id.FabricIndex = datatype.FabricIndex(index)
	verifier, err := mattercert.NewVerifier(c.RootPublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return handshake.Fabric{Identity: &id, RootPublicKey: c.RootPublicKey(), Verifier: verifier}
}

func newResponderRig(t *testing.T) *responderRig {
	t.Helper()
	c := bridgetest.Dial(t, "127.0.0.1:5540", bridgetest.Options{Passcode: testPasscode, FabricID: testFabricID, NodeID: testNodeID, Seed: 11})
	r := &responderRig{
		store:     &handshake.MemoryResumptionStore{},
		nodeStore: &handshake.MemoryResumptionStore{},
		sessions:  make(chan *exchange.Session, 8),
		saved:     make(chan struct{}, 64),
		ca:        c,
	}
	r.serverMgr, r.serverRec = newManager(t)
	r.serverAddr = r.serverRec.l.LocalAddr()
	server, err := handshake.NewCASEServer(r.serverMgr, handshake.CASEServerConfig{
		Fabrics:    hookedFabrics{handshake.FabricList{fabricOf(t, c, controllerNodeID, 1)}, &r.onResolve},
		Resumption: savingStore{r.store, r.saved, &r.findErr, &r.saveErr},
		Logger:     slog.New(slog.NewTextHandler(&r.logs, nil)),
		OnSession: func(s *exchange.Session, fabricIndex datatype.FabricIndex) {
			if fabricIndex != 1 || s.FabricIndex() != 1 {
				t.Errorf("OnSession fabric index %d / %d", fabricIndex, s.FabricIndex())
			}
			if fn := r.onSession.Load(); fn != nil {
				(*fn)(s)
			}
			r.sessions <- s
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Register()
	t.Cleanup(server.Close)
	r.server = server
	r.nodeMgr, r.nodeRec = newManager(t)
	// The node's own fabric index for the fabric need not be ours.
	r.nodeFabric = fabricOf(t, c, testNodeID, 3)
	return r
}

// hookedFabrics runs onResolve, when set, before a Sigma1's destination is looked up:
// after the Sigma1 was taken and before its answer is made.
type hookedFabrics struct {
	handshake.FabricResolver
	onResolve *atomic.Pointer[func()]
}

func (f hookedFabrics) FabricForDestination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (handshake.Fabric, bool) {
	if fn := f.onResolve.Load(); fn != nil {
		(*fn)()
	}
	return f.FabricResolver.FabricForDestination(destinationID, initiatorRandom)
}

// open runs the node's CASE to the controller.
func (r *responderRig) open(ctx context.Context, fabric handshake.Fabric) (*exchange.Session, bool, error) {
	return handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(r.serverAddr), fabric, controllerNodeID, handshake.CASEOptions{Resumption: r.nodeStore})
}

// accepted returns the next session the responder handed over, once its
// record is saved too: the responder hands a session over as it is
// established and saves its record after (CaseServer.ts:341, :367 at
// 2fc8945be), so a test that resumes next waits for both.
func (r *responderRig) accepted(t *testing.T) *exchange.Session {
	t.Helper()
	var s *exchange.Session
	deadline := time.After(10 * time.Second)
	select {
	case s = <-r.sessions:
	case <-deadline:
		t.Fatal("no session reached OnSession")
		return nil
	}
	select {
	case <-r.saved:
	case <-deadline:
		t.Fatal("the responder saved no record for the session it handed over")
	}
	return s
}

// savingStore is a resumption store that tells saved of every record it
// saved.
type savingStore struct {
	*handshake.MemoryResumptionStore
	saved   chan<- struct{}
	findErr *atomic.Pointer[error]
	saveErr *atomic.Pointer[error]
}

// FindByResumptionID implements handshake.ResumptionStore: the rig's
// findErr when set, else the record in memory.
func (s savingStore) FindByResumptionID(ctx context.Context, id []byte) (handshake.ResumptionRecord, bool, error) {
	if err := s.findErr.Load(); err != nil {
		return handshake.ResumptionRecord{}, false, *err
	}
	return s.MemoryResumptionStore.FindByResumptionID(ctx, id)
}

// SaveResumptionRecord implements handshake.ResumptionStore.
func (s savingStore) SaveResumptionRecord(ctx context.Context, rec handshake.ResumptionRecord) error {
	var err error
	if failure := s.saveErr.Load(); failure != nil {
		err = *failure
	} else {
		err = s.MemoryResumptionStore.SaveResumptionRecord(ctx, rec)
	}
	select {
	case s.saved <- struct{}{}:
	default:
	}
	return err
}

// ping sends one reliable IM message on s and waits for the
// acknowledgement — proof that both directions' keys hold.
func ping(t *testing.T, m *exchange.Manager, s *exchange.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	x, err := m.Initiate(s, im.InteractionModelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	if err := x.Send(ctx, im.OpcodeStatusResponse, []byte{0x15, 0x24, 0x00, 0x00, 0x18}, exchange.SendOptions{}); err != nil {
		t.Fatalf("ping on session %d: %v", s.ID(), err)
	}
}

func statusCount(reports []mrp.StatusReport, general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode) int {
	n := 0
	for _, r := range reports {
		if r.General == general && mrp.SecureChannelStatusCode(r.Protocol) == code {
			n++
		}
	}
	return n
}

// TestCASEServerFullAndResumed: the node opens CASE to the controller —
// a full handshake (Sigma1, Sigma2, Sigma3, Success; CaseServer.ts:231-370),
// then a second one resumed from the record both sides saved
// (Sigma2_Resume, the initiator's Success; :157-229). Both sessions reach
// OnSession, carry traffic in both directions, and the record moves to the
// resumption id Sigma2_Resume issued.
func TestCASEServerFullAndResumed(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client, resumed, err := r.open(ctx, r.nodeFabric)
	if err != nil {
		t.Fatalf("CASE to the controller: %v", err)
	}
	server := r.accepted(t)
	if resumed || server.Resumed() || server.PeerNodeID() != testNodeID || server.NodeID() != controllerNodeID || server.FabricIndex() != 1 {
		t.Fatalf("server session resumed %v peer %X local %X fabric %d", server.Resumed(), server.PeerNodeID(), server.NodeID(), server.FabricIndex())
	}
	if server.PeerSessionID() != client.ID() || client.PeerSessionID() != server.ID() {
		t.Fatalf("session ids: server %d→%d, client %d→%d", server.ID(), server.PeerSessionID(), client.ID(), client.PeerSessionID())
	}
	if p := server.ReportedParameters(); p == nil || p.SessionIdleInterval == 0 {
		t.Fatalf("Sigma1 session parameters not reported: %+v", p)
	}
	ping(t, r.nodeMgr, client)
	ping(t, r.serverMgr, server)
	rec, ok, _ := r.store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	nodeRec, _, _ := r.nodeStore.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 3, NodeID: controllerNodeID})
	if !ok || !bytes.Equal(rec.ResumptionID, nodeRec.ResumptionID) || !bytes.Equal(rec.SharedSecret, nodeRec.SharedSecret) {
		t.Fatalf("server record %+v (%v) does not match the node's %+v", rec, ok, nodeRec)
	}
	if byID, ok, _ := r.store.FindByResumptionID(context.Background(), rec.ResumptionID); !ok || byID.Peer != rec.Peer {
		t.Fatalf("FindByResumptionID = %+v, %v", byID, ok)
	}
	// Each side saves its record in its own role: the responder's is not
	// the initiator's, the node's client's is.
	if rec.Initiator || !nodeRec.Initiator {
		t.Fatalf("roles after the full handshake: server Initiator %v, node %v; want false, true", rec.Initiator, nodeRec.Initiator)
	}
	// The resumption below copies each side's record; the role it saves is
	// its own, not the copied record's — flip both to show it.
	rec.Initiator, nodeRec.Initiator = true, false
	if err := r.store.SaveResumptionRecord(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if err := r.nodeStore.SaveResumptionRecord(context.Background(), nodeRec); err != nil {
		t.Fatal(err)
	}

	client2, resumed, err := r.open(ctx, r.nodeFabric)
	if err != nil {
		t.Fatalf("second CASE: %v", err)
	}
	server2 := r.accepted(t)
	if !resumed || !server2.Resumed() || server2.ID() == server.ID() || server2.PeerNodeID() != testNodeID {
		t.Fatalf("second handshake resumed %v/%v, ids %d/%d", resumed, server2.Resumed(), server2.ID(), server.ID())
	}
	ping(t, r.nodeMgr, client2)
	ping(t, r.serverMgr, server2)
	moved, _, _ := r.store.FindResumptionRecord(context.Background(), rec.Peer)
	nodeMoved, _, _ := r.nodeStore.FindResumptionRecord(context.Background(), nodeRec.Peer)
	if bytes.Equal(moved.ResumptionID, rec.ResumptionID) || !bytes.Equal(moved.ResumptionID, nodeMoved.ResumptionID) {
		t.Fatal("the resumed handshake did not move both records to the new resumption id")
	}
	if moved.Initiator || !nodeMoved.Initiator {
		t.Fatalf("roles after the resumption: server Initiator %v, node %v; want false, true", moved.Initiator, nodeMoved.Initiator)
	}
	if n := len(r.serverRec.unsecuredStatusReports()); n != 1 {
		t.Fatalf("%d StatusReports sent, want the one Success of the full handshake", n)
	}
}

// TestCASEServerUnknownFabric: a Sigma1 whose destination id names no
// fabric of ours is answered with NoSharedTrustRoots (FabricNotFoundError,
// FabricManager.ts:381; CaseServer.ts:90-92); the node sees the peer's
// status, a transient error.
func TestCASEServerUnknownFabric(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	other := bridgetest.Dial(t, "127.0.0.1:5540", bridgetest.Options{Passcode: testPasscode, FabricID: testFabricID + 1, NodeID: testNodeID, Seed: 12})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _, err := r.open(ctx, fabricOf(t, other, testNodeID, 1))
	var se *exchange.StatusReportError
	if !errors.As(err, &se) || mrp.SecureChannelStatusCode(se.Report.Protocol) != mrp.SecureChannelStatusNoSharedTrustRoots {
		t.Fatalf("CASE to a foreign fabric = %v, want NoSharedTrustRoots", err)
	}
	if n := statusCount(r.serverRec.unsecuredStatusReports(), mrp.GeneralStatusFailure, mrp.SecureChannelStatusNoSharedTrustRoots); n != 1 {
		t.Fatalf("%d NoSharedTrustRoots reports sent, want 1", n)
	}
}

// TestCASEServerStatusReportThatCannotLeave: a StatusReport the socket
// refuses ends the server's handshake without it — Serve logs the failed
// send and returns; the unsecured session closes either way (Serve's
// doc). The node's retransmitted Sigma1 runs the handshake again,
// since a Sigma1 that matched no fabric is not remembered, and its
// StatusReport reaches the node. The test reaches the failed send in every
// run and fails when no StatusReport was refused. The socket refuses the
// standalone acknowledgements too, which would end the retransmission.
func TestCASEServerStatusReportThatCannotLeave(t *testing.T) {
	t.Parallel()
	for name, slow := range map[string]bool{"report at once": false, "report after the acknowledgement was due": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newResponderRig(t)
			refused, ackDue := refuseFirst(r.serverRec, mrp.SCOpcodeStatusReport)
			other := bridgetest.Dial(t, "127.0.0.1:5540", bridgetest.Options{Passcode: testPasscode, FabricID: testFabricID + 1, NodeID: testNodeID, Seed: 13})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if slow {
				r.resolveAfter(ctx, ackDue)
			}
			_, _, err := r.open(ctx, fabricOf(t, other, testNodeID, 1))
			if !refused.Load() {
				t.Fatal("no StatusReport was refused: the test did not run the path it names")
			}
			var se *exchange.StatusReportError
			if !errors.As(err, &se) || mrp.SecureChannelStatusCode(se.Report.Protocol) != mrp.SecureChannelStatusNoSharedTrustRoots {
				t.Fatalf("CASE to a foreign fabric after a refused StatusReport = %v, want NoSharedTrustRoots; the controller sent %v, the node %v", err, r.serverRec.opcodesSent(), r.nodeRec.opcodesSent())
			}
		})
	}
}

// refuseFirst has the socket of rec refuse the first unsecured message with opcode
// and every standalone acknowledgement: the peer's message counts as unanswered and
// goes on being retransmitted, however long the answer took. refused tells that the
// message was refused, ackDue closes with the first refused acknowledgement.
func refuseFirst(rec *recorder, opcode mrp.SCOpcode) (refused *atomic.Bool, ackDue <-chan struct{}) {
	refused = &atomic.Bool{}
	due := make(chan struct{})
	var once sync.Once
	rec.setRefuse(func(d []byte) error {
		op, _, ok := unsecuredMessage(d)
		switch {
		case ok && op == mrp.StandaloneAckOpcode:
			once.Do(func() { close(due) })
		case !ok || op != opcode || !refused.CompareAndSwap(false, true):
			return nil
		}
		return errors.New("send refused by the socket")
	})
	return refused, due
}

// resolveAfter holds the responder's answers to a Sigma1 until done closes or ctx ends.
func (r *responderRig) resolveAfter(ctx context.Context, done <-chan struct{}) {
	wait := func() {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	r.onResolve.Store(&wait)
}

// TestCASEServerBadSigma3: a Sigma3 whose signature does not verify ends
// the handshake with InvalidParam (CaseServer.ts:317, :94-95 at
// 2fc8945be); no session.
func TestCASEServerBadSigma3(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	bad := r.nodeFabric
	id := *bad.Identity
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id.Signer = key
	bad.Identity = &id
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _, err = r.open(ctx, bad)
	var se *exchange.StatusReportError
	if !errors.As(err, &se) || mrp.SecureChannelStatusCode(se.Report.Protocol) != mrp.SecureChannelStatusInvalidParam {
		t.Fatalf("CASE with a forged Sigma3 = %v, want InvalidParam", err)
	}
	if n := invalidParams(r.serverRec.unsecuredStatusReports()); n != 1 {
		t.Fatalf("%d InvalidParam reports sent, want 1", n)
	}
	select {
	case s := <-r.sessions:
		t.Fatalf("a session was established: %d", s.ID())
	default:
	}
}

// TestCASEServerResumeMICFallsBack: a resuming Sigma1 whose MIC does not
// decrypt with the record's secret falls back to the full handshake
// silently (CaseServer.ts:170-179).
func TestCASEServerResumeMICFallsBack(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
		t.Fatalf("CASE: %v", err)
	}
	r.accepted(t)
	addr := exchange.PeerAddress{FabricIndex: 3, NodeID: controllerNodeID}
	rec, _, _ := r.nodeStore.FindResumptionRecord(context.Background(), addr)
	rec.SharedSecret = bytes.Repeat([]byte{0x5A}, len(rec.SharedSecret))
	if err := r.nodeStore.SaveResumptionRecord(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	client, resumed, err := r.open(ctx, r.nodeFabric)
	if err != nil {
		t.Fatalf("CASE with a wrong secret: %v", err)
	}
	server := r.accepted(t)
	if resumed || server.Resumed() {
		t.Fatal("resumed although the MIC cannot decrypt")
	}
	ping(t, r.nodeMgr, client)
	if n := invalidParams(r.serverRec.unsecuredStatusReports()); n != 0 {
		t.Fatalf("%d InvalidParam reports sent, want none", n)
	}
}

// TestCASEServerRegistersTheResumedSessionBeforeSigma2Resume: the
// responder of a resumption holds the session in its manager before its
// Sigma2_Resume leaves, so the initiator's first message on the session,
// which may follow Sigma2_Resume at once, finds it. Registered after the
// send, that message could meet no session and be dropped — over TCP,
// which does not retransmit, for good. The check reads the manager as the
// datagram goes to the socket, so it does not depend on scheduling.
func TestCASEServerRegistersTheResumedSessionBeforeSigma2Resume(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
		t.Fatalf("CASE: %v", err)
	}
	r.accepted(t)

	type look struct {
		id         uint16
		registered bool
	}
	looks := make(chan look, 4)
	r.serverRec.setHook(func(d []byte) {
		opcode, payload, ok := unsecuredMessage(d)
		if !ok || opcode != mrp.SCOpcodeSigma2Resume {
			return
		}
		s2r, err := sigma.UnmarshalSigma2Resume(payload)
		if err != nil {
			t.Errorf("Sigma2_Resume: %v", err)
			return
		}
		looks <- look{id: uint16(s2r.ResponderSessionID), registered: r.serverMgr.Session(s2r.ResponderSessionID) != nil}
	})
	client, resumed, err := r.open(ctx, r.nodeFabric)
	if err != nil {
		t.Fatalf("resumed CASE: %v", err)
	}
	server := r.accepted(t)
	if !resumed || !server.Resumed() {
		t.Fatalf("resumed %v/%v, want a resumption", resumed, server.Resumed())
	}
	select {
	case l := <-looks:
		if datatype.SessionID(l.id) != server.ID() {
			t.Fatalf("Sigma2_Resume names session %d, the responder's is %d", l.id, server.ID())
		}
		if !l.registered {
			t.Fatalf("session %d was not in the responder's manager when its Sigma2_Resume was sent", l.id)
		}
	default:
		t.Fatal("no Sigma2_Resume sent")
	}
	ping(t, r.nodeMgr, client)
	ping(t, r.serverMgr, server)
}

// TestCASEServerResumptionPairRequired: a Sigma1 with a resumption id but
// no resume MIC is refused with InvalidParam (UnexpectedDataError,
// CaseServer.ts:111-112).
func TestCASEServerResumptionPairRequired(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	us, err := r.nodeMgr.NewUnsecuredSession(route.FromUDPAddr(r.serverAddr), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer us.Close()
	x, err := r.nodeMgr.Initiate(us, mrp.SecureChannelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	sigma1 := sigma.Sigma1{InitiatorSessionID: 7, InitiatorEphPubKey: bytes.Repeat([]byte{4}, 65), ResumptionID: bytes.Repeat([]byte{1}, 16)}
	if err := x.Send(ctx, uint8(mrp.SCOpcodeSigma1), sigma1.Marshal(), exchange.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	msg, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	report, ok := mrp.DecodeStatusReport(msg.Payload)
	if mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodeStatusReport || !ok || mrp.SecureChannelStatusCode(report.Protocol) != mrp.SecureChannelStatusInvalidParam {
		t.Fatalf("answer 0x%02X %+v, want InvalidParam", msg.Opcode, report)
	}
}

// TestCASEServerClose: after Close the manager no longer routes Sigma1 to
// the responder; NewCASEServer refuses a missing resolver.
func TestCASEServerClose(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	r.server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(r.serverAddr), r.nodeFabric, controllerNodeID, handshake.CASEOptions{}); err == nil {
		t.Fatal("CASE succeeded against a closed responder")
	}
	if _, err := handshake.NewCASEServer(r.serverMgr, handshake.CASEServerConfig{}); err == nil {
		t.Fatal("NewCASEServer without Fabrics accepted")
	}
}

// TestCASEServerHoldsAtMostFiveSessionsPerPeer: the sessions one peer
// establishes with the responder are capped at five, the least recently
// used closed without a CloseSession on the wire — matter.js
// SessionManager.ts:214 MAX_SESSIONS_PER_PEER and :787-818
// #evictExcessSessionsFor at 2fc8945be. The newest session survives.
func TestCASEServerHoldsAtMostFiveSessionsPerPeer(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	const opened = 12
	accepted := make([]*exchange.Session, 0, opened)
	for i := range opened {
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE %d to the controller: %v", i, err)
		}
		accepted = append(accepted, r.accepted(t))
	}
	held := r.serverMgr.SessionsFor(exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	if len(held) != 5 {
		t.Fatalf("the node holds %d sessions on the controller after opening %d; want 5", len(held), opened)
	}
	for i, s := range accepted {
		if want := i < opened-5; s.IsClosed() != want {
			t.Errorf("session %d of %d: closed %v, want %v", i, opened, s.IsClosed(), want)
		}
	}
}

// TestCASEServerHandsTheSessionOverAsItIsEstablished: the responder hands
// a session over ([handshake.CASEServerConfig] OnSession) inside its
// establishment, before what the establishment sets off — the per-peer
// cap's eviction of the peer's least recently used session — runs, for a
// resumed and a full handshake alike: no effect of the establishment is
// observable while the peer does not hold the session yet. matter.js
// adopts the session on the established set's added event and queues the
// eviction (packages/protocol/src/session/SessionManager.ts:772-776,
// :1274-1292, packages/protocol/src/peer/PeerSet.ts:104 at 2fc8945be).
func TestCASEServerHandsTheSessionOverAsItIsEstablished(t *testing.T) {
	t.Parallel()
	for _, resumed := range []bool{true, false} {
		name := map[bool]string{true: "resumed", false: "full"}[resumed]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newResponderRig(t)
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			open := func() {
				t.Helper()
				opts := handshake.CASEOptions{}
				if resumed {
					opts.Resumption = r.nodeStore
				}
				if _, _, err := handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(r.serverAddr), r.nodeFabric, controllerNodeID, opts); err != nil {
					t.Fatalf("CASE to the controller: %v", err)
				}
			}
			held := make([]*exchange.Session, 0, 5)
			for range 5 {
				open()
				held = append(held, r.accepted(t))
			}
			oldest := held[0]
			var closedAtHandOver atomic.Bool
			hook := func(*exchange.Session) { closedAtHandOver.Store(oldest.IsClosed()) }
			r.onSession.Store(&hook)
			open()
			newest := r.accepted(t)
			if newest.Resumed() != resumed {
				t.Fatalf("the sixth session resumed %v; want %v", newest.Resumed(), resumed)
			}
			if !oldest.IsClosed() {
				t.Fatal("the sixth session evicted none of the peer's sessions")
			}
			if closedAtHandOver.Load() {
				t.Fatal("the establishment's eviction ran before the session was handed over")
			}
		})
	}
}

// TestCASEServerSlowerThanTheStandaloneAck: a responder that takes longer for its
// Sigma2 than an acknowledgement may wait sends the acknowledgement of the Sigma1 on
// its own and the Sigma2 right behind it, without one. The initiator handles them in
// that order, however long the first takes: a Sigma2 handled first is dropped for the
// acknowledgement it lacks and its retransmissions count as duplicates, so the
// handshake would never end.
func TestCASEServerSlowerThanTheStandaloneAck(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	acked, sentAgain, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var ackOnce, holdOnce, handledOnce sync.Once
	var sigma2s atomic.Int32
	r.serverRec.setHook(func(d []byte) {
		switch op, _, ok := unsecuredMessage(d); {
		case !ok:
		case op == mrp.StandaloneAckOpcode:
			ackOnce.Do(func() { close(acked) })
		case op == mrp.SCOpcodeSigma2:
			if sigma2s.Add(1) == 2 {
				close(sentAgain)
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r.resolveAfter(ctx, acked)
	// The acknowledgement is held until the Sigma2 behind it was sent a second
	// time: the first one arrived long ago and nobody has handled it.
	r.nodeRec.setBeforeHandle(func(d []byte) {
		switch op, _, ok := unsecuredMessage(d); {
		case !ok:
		case op == mrp.StandaloneAckOpcode:
			holdOnce.Do(func() { // a later one acknowledges the Sigma3
				select {
				case <-sentAgain:
				case <-handled:
					t.Error("the Sigma2 was handled before the acknowledgement that came first")
				case <-ctx.Done():
				}
			})
		case op == mrp.SCOpcodeSigma2:
			handledOnce.Do(func() { close(handled) })
		}
	})
	if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
		t.Fatalf("CASE with a responder slower than the standalone acknowledgement: %v; the responder sent %v, the initiator %v", err, r.serverRec.opcodesSent(), r.nodeRec.opcodesSent())
	}
}
