// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// A subscription on a session another stack of the node keeps
// (foreign_session.go) runs through the bridge's own subscription server:
// every case here runs a request on a session of the bridge and on one of
// the other stack and compares what the peer gets and what the bridge keeps.
// matter.js has one server for every session, whoever opened it
// (packages/node/src/node/server/InteractionServer.ts:240-268 at 2fc8945be).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

const (
	stackOwnID    datatype.SessionID = 10 // the bridge's session of the peer
	stackBesideID datatype.SessionID = 11 // another one, for a request beside a running conversation
	stackOtherID  datatype.SessionID = 20 // the other stack's session of the same peer
	stackPeer     datatype.NodeID    = 0xAAAA
	stackNode     uint64             = 0x1111
)

// stackMessage is one message a peer got: its opcode, its payload and the
// exchange it came on.
type stackMessage struct {
	opcode   uint8
	payload  []byte
	exchange datatype.ExchangeID
	// meanwhile, on a message to send, runs before it goes out.
	meanwhile func()
}

// fakeForeignSession is a session of another stack. Its peer answers
// every ReportData with answer's status, Success without one.
type fakeForeignSession struct {
	id datatype.SessionID

	mu   sync.Mutex
	d    SessionDescriptor
	got  []stackMessage
	next datatype.ExchangeID
	open int
	// answer, when set, is the peer's answer to report n (0 the first);
	// answered false leaves it unanswered.
	answer func(n int) (status contract.Status, answered bool)
	// reports counts the ReportData messages.
	reports int
	// closed fails every later call, as an exchange layer does once the
	// session is gone.
	closed bool
	// onDescribe, when set, runs after the session was described.
	onDescribe func()
	// anonymous sessions have no identity, and unchallenged ones no
	// attestation challenge.
	anonymous, unchallenged bool
	// onSend, when set, runs before a message is taken.
	onSend func(opcode uint8)
}

var errFakeSessionClosed = errors.New("test: session closed")

func newFakeForeignSession(id datatype.SessionID, fabric datatype.FabricIndex, node datatype.NodeID, cats ...uint32) *fakeForeignSession {
	return &fakeForeignSession{id: id, next: 0x500, d: SessionDescriptor{
		AuthMode: datatype.AuthModeCASE, Fabric: fabric, PeerNodeID: node, PeerCATs: cats, LocalNodeID: datatype.NodeID(stackNode),
	}}
}

func (s *fakeForeignSession) ID() datatype.SessionID { return s.id }
func (s *fakeForeignSession) Descriptor() SessionDescriptor {
	s.mu.Lock()
	d, hook := s.d, s.onDescribe
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return d
}

func (*fakeForeignSession) PeerAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv6loopback, Port: 5541}
}

func (s *fakeForeignSession) Identity() any {
	if s.anonymous {
		return nil
	}
	return s
}

func (s *fakeForeignSession) AttestationChallenge() []byte {
	if s.unchallenged {
		return nil
	}
	return bytes.Repeat([]byte{0xC4}, 16)
}

// InitiateBDX opens none; its error names the session asked.
func (s *fakeForeignSession) InitiateBDX() (bdx.Exchange, error) {
	return nil, fmt.Errorf("%w: BDX on %d", errFakeSessionClosed, s.id)
}
func (*fakeForeignSession) LargeMessages() bool { return false }
func (*fakeForeignSession) MaxPayload() int     { return 0 }

func (s *fakeForeignSession) Initiate() (ForeignExchange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errFakeSessionClosed
	}
	s.next++
	s.open++
	return &fakeForeignExchange{s: s, id: s.next}, nil
}

func (s *fakeForeignSession) messages() []stackMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func (s *fakeForeignSession) set(fn func(s *fakeForeignSession)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

// fakeForeignExchange is one exchange of a [fakeForeignSession].
type fakeForeignExchange struct {
	s  *fakeForeignSession
	id datatype.ExchangeID
	n  int // the report sent last
	// follow, when set, is the peer's next message once an answer of the
	// node reached it; ok false sends none.
	follow func() (opcode uint8, payload []byte, ok bool)
	// chunked: the message sent last is one the peer answers with a status.
	chunked bool
	// onID, when set, runs when the bridge asks for the id, which it does
	// once it looked the exchange's session up.
	onID func()
}

func (x *fakeForeignExchange) ID() datatype.ExchangeID {
	if x.onID != nil {
		x.onID()
	}
	return x.id
}

func (x *fakeForeignExchange) Send(ctx context.Context, opcode uint8, payload []byte, _ ForeignSendOptions) error {
	x.s.mu.Lock()
	hook := x.s.onSend
	x.s.mu.Unlock()
	if hook != nil {
		hook(opcode)
	}
	x.s.mu.Lock()
	defer x.s.mu.Unlock()
	if x.s.closed {
		return errFakeSessionClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opcode == im.OpcodeReportData {
		x.n = x.s.reports
		x.s.reports++
	}
	x.chunked = opcode == im.OpcodeReportData || opcode == im.OpcodeInvokeResponse
	x.s.got = append(x.s.got, stackMessage{opcode: opcode, payload: slices.Clone(payload), exchange: x.id})
	return nil
}

func (x *fakeForeignExchange) Receive(ctx context.Context, timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error) {
	x.s.mu.Lock()
	answer, closed := x.s.answer, x.s.closed
	x.s.mu.Unlock()
	if closed {
		return 0, nil, errFakeSessionClosed
	}
	status, answered := contract.StatusSuccess, x.chunked
	if !x.chunked && x.follow != nil {
		if opcode, payload, ok := x.follow(); ok {
			return opcode, payload, nil
		}
	}
	if x.chunked && answer != nil {
		status, answered = answer(x.n)
	}
	if answered {
		body, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: status})
		return im.OpcodeStatusResponse, body, err
	}
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	select {
	case <-time.After(timeout):
		return 0, nil, errors.New("test: no answer")
	case <-abort:
		return 0, nil, errors.New("test: aborted")
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (x *fakeForeignExchange) Close() {
	x.s.mu.Lock()
	defer x.s.mu.Unlock()
	x.s.open--
}

// stackRig is a started bridge with one session of the peer in each stack.
// ownEnd is the peer's end of a session of the bridge.
type ownEnd struct {
	id   datatype.SessionID
	conn *memnet.Conn
	addr udpRoute
	peer *channel.Session
}

type stackRig struct {
	b   *Bridge
	mgr *subscription.Manager
	acl *switchableACL
	ownEnd
	// beside is a second session of the bridge with the same peer, for a
	// request sent while another conversation runs.
	beside ownEnd
	other  *fakeForeignSession
	remove func()
	seen   *invokeFacts
	// commissioning is the session the last command of
	// OperationalCredentials could move onto a fabric.
	commissioning *contract.CommissioningSession
	// exchanges counts the exchanges the peer opened.
	exchanges int
}

// newStackRig serves an OnOff server and an AccessControl server on the
// root endpoint. The peer holds View on the OnOff cluster of fabric 1.
func newStackRig(t *testing.T, cfg subscription.Config) *stackRig {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	r := &stackRig{b: b, acl: &switchableACL{}, seen: &invokeFacts{}, commissioning: new(contract.CommissioningSession)}
	r.acl.set(stackView(0x0006, wideCluster))
	ac, err := core.NewAccessControl(t.Context(), core.AccessControlConfig{Version: versiontest.Profile(), Store: &aclStoreFake{entries: []store.ACLEntry{
		{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(stackPeer)}},
		{FabricIndex: 2, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0xBEEF}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}, wideServer{r.seen}, ac, credentialsServer{r.commissioning}})
	b.AttachACLLister(r.acl)
	if err := b.Reassemble(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.id, r.beside.id = stackOwnID, stackBesideID
	var own, beside *channel.Session
	own, r.peer = identityTestPair(t, stackNode, uint64(stackPeer), 0x10, 0x20)
	beside, r.beside.peer = identityTestPair(t, stackNode, uint64(stackPeer), 0x30, 0x40)
	b.AttachSessionLookup(identityTestLookup{
		sess:    map[datatype.SessionID]*channel.Session{stackOwnID: own, stackBesideID: beside},
		fabric:  map[datatype.SessionID]uint8{stackOwnID: 1, stackBesideID: 1},
		subject: map[datatype.SessionID]uint64{stackOwnID: uint64(stackPeer), stackBesideID: uint64(stackPeer)},
	})
	r.mgr = subscription.NewManager(cfg, nil)
	if err := b.AttachSubscriptionManager(r.mgr); err != nil && !errors.Is(err, ErrRequiredPortFixed) {
		t.Fatal(err)
	}
	r.conn, r.addr = openPeerSocket(t, nw)
	r.beside.conn, r.beside.addr = openPeerSocket(t, nw)
	r.other = newFakeForeignSession(stackOtherID, 1, stackPeer)
	if r.remove, err = b.AddForeignSession(r.other); err != nil {
		t.Fatal(err)
	}
	return r
}

// credentialsServer stands for OperationalCredentials and notes the
// commissioning session a command gets.
type credentialsServer struct {
	seen *contract.CommissioningSession
}

func (credentialsServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(opcredsdef.ClusterID)
	d.AcceptedCommands = []datatype.CommandID{opcredsdef.CmdRemoveFabric}
	return d
}

func (credentialsServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (credentialsServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, contract.StatusError{Status: contract.StatusUnsupportedWrite}
}

func (s credentialsServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	*s.seen = contract.CommissioningSessionFromContext(ctx)
	return nil, nil
}

// The bridge refuses the cluster's server without it.
func (credentialsServer) OnAdminEntryInstalled(func(contract.ACLEntry)) (stop func()) {
	return func() {}
}

// wideServer serves six attributes of 400 bytes each: more than one message
// carries.
type wideServer struct{ seen *invokeFacts }

// invokeFacts is what a command's server read of the session it came on.
type invokeFacts struct {
	id        datatype.SessionID
	session   any
	challenge []byte
	subject   contract.Subject
	open      core.BDXExchangeOpener
}

const wideCluster datatype.ClusterID = 0xFFF1FC01

func (wideServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(wideCluster, 0, 1, 2, 3, 4, 5)
	d.AcceptedCommands = []datatype.CommandID{0, 1}
	return d
}

func (wideServer) MatterRead(_ context.Context, id datatype.AttributeID) (any, bool) {
	return strings.Repeat("x", 400), id < 6
}

func (wideServer) MatterWrite(_ context.Context, id datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{id}, nil
}

// MatterInvoke notes the session's facts; command 1 fails.
func (w wideServer) MatterInvoke(ctx context.Context, id datatype.CommandID, _ any) (any, error) {
	*w.seen = invokeFacts{core.InvokeSessionIDFromContext(ctx), core.InvokeSessionFromContext(ctx), core.InvokeAttestationChallengeFromContext(ctx), contract.SubjectOf(ctx), core.InvokeBDXFromContext(ctx)}
	if id != 0 {
		return nil, contract.StatusError{Status: contract.StatusFailure}
	}
	return nil, nil
}

// stackView grants the peer View on clusters of fabric 1.
func stackView(clusters ...datatype.ClusterID) contract.ACLEntry {
	e := contract.ACLEntry{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(stackPeer)}}
	for _, c := range clusters {
		e.Targets = append(e.Targets, contract.ACLTarget{Cluster: &c})
	}
	return e
}

func stackPath(cluster datatype.ClusterID, attribute datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Cluster: cluster, Attribute: attribute}
}

// subscribe sends payload as a SubscribeRequest on the bridge's session or
// on the other stack's and returns what the peer got until the request was
// served, every report answered Success.
func (r *stackRig) subscribe(t *testing.T, onOther bool, payload []byte) []stackMessage {
	t.Helper()
	return r.request(t, onOther, im.OpcodeSubscribeRequest, payload)
}

// request is [stackRig.subscribe] for a request with opcode.
func (r *stackRig) request(t *testing.T, onOther bool, opcode uint8, payload []byte) []stackMessage {
	t.Helper()
	return r.converse(t, onOther, stackMessage{opcode: opcode, payload: payload})
}

// converse sends msgs one after the other on one exchange, each once the
// one before was served; a message's meanwhile runs before it is sent.
func (r *stackRig) converse(t *testing.T, onOther bool, msgs ...stackMessage) []stackMessage {
	t.Helper()
	r.exchanges++
	if onOther {
		before := len(r.other.messages())
		x := &fakeForeignExchange{s: r.other, id: datatype.ExchangeID(0x100 + r.exchanges)}
		r.other.set(func(s *fakeForeignSession) { s.open++ })
		next := 1
		x.follow = func() (opcode uint8, payload []byte, ok bool) {
			if next == len(msgs) {
				return 0, nil, false
			}
			m := msgs[next]
			next++
			if m.meanwhile != nil {
				m.meanwhile()
			}
			return m.opcode, m.payload, true
		}
		_ = r.b.ServeRequest(t.Context(), stackOtherID, x, msgs[0].opcode, msgs[0].payload)
		x.Close()
		return r.other.messages()[before:]
	}
	return r.converseOn(t, r.ownEnd, datatype.ExchangeID(0x100+r.exchanges), msgs...) //nolint:gosec // a test's few exchanges
}

// converseOn is [stackRig.converse] on a session of the bridge.
func (r *stackRig) converseOn(t *testing.T, on ownEnd, exchangeID datatype.ExchangeID, msgs ...stackMessage) []stackMessage {
	t.Helper()
	hdr := &message.Header{SessionID: on.id, MessageCounter: 201}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, m := range msgs {
			if m.meanwhile != nil {
				m.meanwhile()
			}
			_ = r.b.handleIMOpcode(t.Context(), inbound{src: on.addr, hdr: hdr, proto: message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: m.opcode, ExchangeID: exchangeID, Initiator: true}}, m.payload)
		}
	}()
	var got []stackMessage
	for {
		synctest.Wait()
		served := false
		select {
		case <-done:
			served = true
		default:
		}
		buf := make([]byte, 2048)
		_ = on.conn.SetReadDeadline(time.Now().Add(time.Millisecond))
		n, _, err := on.conn.ReadFromUDP(buf)
		if err != nil {
			if served {
				return got
			}
			continue
		}
		hdr, hl, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		plain, _, err := on.peer.Decrypt(&hdr, buf[hl:n])
		if err != nil {
			t.Fatal(err)
		}
		p, pl, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, stackMessage{opcode: p.Opcode, payload: plain[pl:], exchange: p.ExchangeID})
		if p.Opcode == im.OpcodeReportData {
			r.b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: on.id, ExchangeID: p.ExchangeID, Initiator: p.Initiator}, contract.StatusSuccess)
		}
	}
}

func subscribePayload(t *testing.T, req im.SubscribeRequest) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM())
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// refusal is the status of the StatusResponse that is all the peer got.
func refusal(t *testing.T, got []stackMessage) contract.Status {
	t.Helper()
	if len(got) != 1 || got[0].opcode != im.OpcodeStatusResponse {
		t.Fatalf("the peer got %+v, want one StatusResponse", got)
	}
	sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(got[0].payload))
	if err != nil {
		t.Fatal(err)
	}
	return sr.Status
}

// established decodes the priming report and the SubscribeResponse that are
// all the peer got.
func established(t *testing.T, got []stackMessage) (*im.ReportData, im.SubscribeResponse) {
	t.Helper()
	if len(got) != 2 || got[0].opcode != im.OpcodeReportData || got[1].opcode != im.OpcodeSubscribeResponse {
		t.Fatalf("the peer got %+v, want one ReportData and the SubscribeResponse", got)
	}
	if got[0].exchange != got[1].exchange {
		t.Fatalf("the answers went out on exchanges %d and %d, want the request's", got[0].exchange, got[1].exchange)
	}
	rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(got[0].payload), reportedValueReader, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := im.UnmarshalSubscribeResponseTLV(tlv.NewDecoder(got[1].payload))
	if err != nil {
		t.Fatal(err)
	}
	return &rd, resp
}

// onBothStacks runs body once per stack, each on a rig of its own.
func onBothStacks(t *testing.T, cfg subscription.Config, body func(t *testing.T, r *stackRig, onOther bool)) {
	t.Helper()
	for _, onOther := range []bool{false, true} {
		name := "a session of the bridge"
		if onOther {
			name = "a session of the other stack"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) { body(t, newStackRig(t, cfg), onOther) })
		})
	}
}

// TestSubscribeGatesOnEitherStack: every refusal of a SubscribeRequest, in
// the order the bridge asks them, comes with the same status and the same
// side effects on both stacks. The peer holds one subscription on each
// session before: a KeepSubscriptions=false request ends both or neither,
// whichever session it came on (InteractionServer.ts:657-675 at 2fc8945be
// walks every session of the peer).
func TestSubscribeGatesOnEitherStack(t *testing.T) {
	t.Parallel()
	good := stackPath(0x0006, 0)
	tooMany := slices.Repeat([]im.ConcreteAttributePath{good}, im.MaxReadPaths+1)
	for _, tc := range []struct {
		name     string
		payload  func(t *testing.T) []byte
		prepare  func(r *stackRig, id datatype.SessionID)
		want     contract.Status
		tornDown bool
	}{
		{name: "a request that does not decode", payload: func(*testing.T) []byte { return []byte{0x15, 0x24} }, want: contract.StatusFailure},
		{name: "over the path ceiling", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: tooMany})
		}, want: contract.StatusPathsExhausted},
		{name: "every chunk wait of the session taken", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{good}})
		}, prepare: func(r *stackRig, id datatype.SessionID) {
			for range maxChunkWaitsPerSession {
				r.b.claimChunkWait(context.Background(), id, true)
			}
		}, want: contract.StatusBusy},
		{name: "no path", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60})
		}, want: contract.StatusInvalidAction, tornDown: true},
		{name: "an illegal path", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{{HasEndpoint: true, HasAttribute: true}}})
		}, want: contract.StatusInvalidAction, tornDown: true},
		{name: "an inverted cadence", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MinIntervalFloor: 90, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{good}})
		}, want: contract.StatusInvalidAction, tornDown: true},
		{name: "a path the subject may not read", payload: func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}})
		}, want: contract.StatusInvalidAction, tornDown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			onBothStacks(t, subscription.Config{Version: versiontest.Profile()}, func(t *testing.T, r *stackRig, onOther bool) {
				t.Helper()
				for _, id := range []datatype.SessionID{stackOwnID, stackOtherID} {
					if _, err := r.mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: stackPeer, SessionID: id, MaxIntervalCeiling: 60, KeepSubscriptions: true, AttributePaths: []im.ConcreteAttributePath{good}}); err != nil {
						t.Fatal(err)
					}
				}
				id := stackOwnID
				if onOther {
					id = stackOtherID
				}
				if tc.prepare != nil {
					tc.prepare(r, id)
				}
				if got := refusal(t, r.subscribe(t, onOther, tc.payload(t))); got != tc.want {
					t.Errorf("answered %s, want %s", got, tc.want)
				}
				want := 2
				if tc.tornDown {
					want = 0
				}
				if n := r.mgr.Active(); n != want {
					t.Errorf("%d subscriptions after the refusal, want %d", n, want)
				}
			})
		})
	}
}

// TestSubscribeQuotaOnEitherStack: a fabric at its quota makes room for a
// request that reads something and refuses one that reads nothing without
// ending anybody's subscription.
func TestSubscribeQuotaOnEitherStack(t *testing.T) {
	t.Parallel()
	fill := func(t *testing.T, r *stackRig) uint32 {
		t.Helper()
		sub, err := r.mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: 0xCCCC, SessionID: 30, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{stackPath(0x0006, 0)}})
		if err != nil {
			t.Fatal(err)
		}
		return sub.ID
	}
	t.Run("a readable path", func(t *testing.T) {
		t.Parallel()
		onBothStacks(t, subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 1}, func(t *testing.T, r *stackRig, onOther bool) {
			t.Helper()
			oldest := fill(t, r)
			_, resp := established(t, r.subscribe(t, onOther, subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}})))
			if _, err := r.mgr.Get(oldest); err == nil {
				t.Error("the oldest subscription is still there")
			}
			if _, err := r.mgr.Get(resp.SubscriptionID); err != nil || r.mgr.Active() != 1 {
				t.Errorf("subscription %d: %v; %d active, want 1", resp.SubscriptionID, err, r.mgr.Active())
			}
		})
	})
	t.Run("no readable path", func(t *testing.T) {
		t.Parallel()
		onBothStacks(t, subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 1}, func(t *testing.T, r *stackRig, onOther bool) {
			t.Helper()
			oldest := fill(t, r)
			if got := refusal(t, r.subscribe(t, onOther, subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}}))); got != contract.StatusInvalidAction {
				t.Errorf("answered %s, want INVALID_ACTION", got)
			}
			if _, err := r.mgr.Get(oldest); err != nil {
				t.Error("a subject that may read nothing ended another's subscription")
			}
		})
	})
}

// TestPrimingContentOnEitherStack: the same request primes the same reports
// on both stacks: the subject's grant decides what a wildcard shows, and a
// fabric-filtered read of a fabric-scoped list shows the peer's fabric only.
func TestPrimingContentOnEitherStack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		grant contract.ACLEntry
		paths []im.ConcreteAttributePath
		check func(t *testing.T, rd *im.ReportData)
	}{
		{"View on one cluster, a wildcard", stackView(0x0006), []im.ConcreteAttributePath{{}}, func(t *testing.T, rd *im.ReportData) {
			t.Helper()
			for _, rep := range rd.Reports {
				if rep.Path.Cluster != 0x0006 {
					t.Errorf("a report of cluster %#x, on which the subject holds nothing", rep.Path.Cluster)
				}
			}
			if len(rd.Reports) == 0 {
				t.Error("no report of the cluster the subject may read")
			}
		}},
		{"the ACL, fabric-filtered", func() contract.ACLEntry {
			e := stackView()
			e.Privilege = datatype.PrivilegeAdminister
			return e
		}(), []im.ConcreteAttributePath{accessControlACLPath()}, func(t *testing.T, rd *im.ReportData) {
			t.Helper()
			if len(rd.Reports) != 1 || rd.Reports[0].IsStatus {
				t.Fatalf("reports %+v, want the ACL", rd.Reports)
			}
			if acl, ok := rd.Reports[0].Value.Value.([]acdef.AccessControlEntryStruct); !ok || len(acl) != 1 || acl[0].FabricIndex != 1 {
				t.Errorf("ACL %+v, want fabric 1's one entry", rd.Reports[0].Value.Value)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
				r.acl.set(tc.grant)
				req := subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, FabricFiltered: true, MaxIntervalCeiling: 60, AttributeRequests: tc.paths})
				own, _ := established(t, r.subscribe(t, false, req))
				other, _ := established(t, r.subscribe(t, true, req))
				tc.check(t, other)
				own.SubscriptionID, other.SubscriptionID = 0, 0
				if !reflect.DeepEqual(own, other) {
					t.Errorf("primed on the bridge's session\n%+v\nand on the other stack's\n%+v", own, other)
				}
			})
		})
	}
}

// subscribeOther establishes a subscription on the other stack's session to
// the OnOff attribute and returns it.
func (r *stackRig) subscribeOther(t *testing.T) *subscription.Subscription {
	t.Helper()
	_, resp := established(t, r.subscribe(t, true, subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}})))
	sub, err := r.mgr.Get(resp.SubscriptionID)
	if err != nil {
		t.Fatal(err)
	}
	if sub.CurrentSessionID() != stackOtherID {
		t.Fatalf("the subscription reports on session %d, want %d", sub.CurrentSessionID(), stackOtherID)
	}
	target, _ := r.b.plantedTarget(sub.ID)
	if kept, ok := target.src.(*foreignRoute); !ok || kept.exchange != nil {
		t.Fatalf("the subscription keeps the route %#v, want the session's without the request's exchange", target.src)
	}
	return sub
}

// change marks the OnOff attribute changed and runs one pass of the engine.
func (r *stackRig) change(at time.Duration) {
	r.mgr.OnAttributeChanged(stackPath(0x0006, 0))
	subscriptionseam.Of(r.mgr).Tick(context.Background(), time.Now().Add(at))
}

// TestReportsOnTheOtherStacksSession: each report opens an exchange of its
// own on the session and closes it; the peer's answer settles it — Success
// keeps the subscription, another status ends it, three reports without an
// answer end it and leave the session
// (packages/node/src/node/server/ServerSubscription.ts:563-610, :976-988 at
// 2fc8945be).
func TestReportsOnTheOtherStacksSession(t *testing.T) {
	t.Parallel()
	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			before := len(r.other.messages())
			r.change(time.Second)
			r.change(2 * time.Second)
			got := r.other.messages()[before:]
			if len(got) != 2 || got[0].exchange == got[1].exchange || got[0].opcode != im.OpcodeReportData {
				t.Fatalf("two changes went out as %+v, want two reports on two exchanges", got)
			}
			if sub.IsClosed() || r.other.open != 0 {
				t.Fatalf("closed %v, %d exchanges open; want an open subscription and none", sub.IsClosed(), r.other.open)
			}
		})
	})
	t.Run("a keep-alive", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			before := len(r.other.messages())
			subscriptionseam.Of(r.mgr).Tick(context.Background(), time.Now().Add(sub.SendInterval()+time.Second))
			if got := r.other.messages()[before:]; len(got) != 1 || got[0].opcode != im.OpcodeReportData {
				t.Fatalf("the send interval's end brought %+v, want one empty report", got)
			}
		})
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			r.other.set(func(s *fakeForeignSession) {
				s.answer = func(int) (contract.Status, bool) { return contract.StatusInvalidSubscription, true }
			})
			r.change(time.Second)
			if !sub.IsClosed() {
				t.Fatal("the subscription outlived the peer's INVALID_SUBSCRIPTION")
			}
		})
	})
	t.Run("unanswered three times", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			r.other.set(func(s *fakeForeignSession) {
				s.answer = func(int) (contract.Status, bool) { return 0, false }
			})
			for i := 1; i <= sendErrorRetryLimit; i++ {
				r.change(time.Duration(i) * time.Minute)
				if sub.IsClosed() {
					t.Fatalf("closed after %d unanswered reports", i)
				}
			}
			r.change(5 * time.Minute)
			if !sub.IsClosed() {
				t.Fatal("still open after three unanswered reports")
			}
			if r.b.routes.foreignSession(stackOtherID) == nil {
				t.Fatal("the unanswered reports ended the session")
			}
		})
	})
	t.Run("given up by the engine's stop", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			r.other.set(func(s *fakeForeignSession) {
				s.answer = func(int) (contract.Status, bool) { return 0, false }
			})
			ctx, stop := context.WithCancel(t.Context())
			reported := make(chan struct{})
			go func() {
				defer close(reported)
				r.mgr.OnAttributeChanged(stackPath(0x0006, 0))
				subscriptionseam.Of(r.mgr).Tick(ctx, time.Now().Add(time.Second))
			}()
			synctest.Wait()
			stop()
			<-reported
			// No verdict on the peer: nothing counted, the change owed again.
			if _, counted := r.b.failedUpdatesOf(sub.ID); counted || sub.IsClosed() {
				t.Fatalf("a report given up counted as failed (%v), closed %v", counted, sub.IsClosed())
			}
			before := len(r.other.messages())
			r.other.set(func(s *fakeForeignSession) { s.answer = nil })
			subscriptionseam.Of(r.mgr).Tick(t.Context(), time.Now().Add(sub.SendInterval()+time.Minute))
			after := r.other.messages()[before:]
			if len(after) != 1 {
				t.Fatalf("%d reports after, want one", len(after))
			}
			rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(after[0].payload), reportedValueReader, nil)
			if err != nil || len(rd.Reports) != 1 {
				t.Fatalf("the next report is %+v, %v; want the change again", rd, err)
			}
		})
	})
	t.Run("the grant removed", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			before := len(r.other.messages())
			r.acl.set(otherAdminEntry(0xA0AD))
			r.change(time.Second)
			r.change(2 * time.Second)
			if !sub.IsClosed() {
				t.Fatal("the subscription outlived its subject's last grant")
			}
			for _, m := range r.other.messages()[before:] {
				rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(m.payload), reportedValueReader, nil)
				if err != nil || len(rd.Reports) != 0 {
					t.Fatalf("a report after the grant went: %+v, %v", rd, err)
				}
			}
		})
	})
}

// TestForeignSessionEnd: the subscriptions of a session of the other
// stack close with it, a report under way is given up without a verdict on
// the peer, nothing is sent after, and the id is free for another session.
func TestForeignSessionEnd(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
		sub := r.subscribeOther(t)
		r.other.set(func(s *fakeForeignSession) {
			s.answer = func(int) (contract.Status, bool) { return 0, false }
		})
		reported := make(chan struct{})
		go func() {
			defer close(reported)
			r.change(time.Second)
		}()
		synctest.Wait() // the report waits for its answer
		start := time.Now()
		r.remove()
		<-reported
		if waited := time.Since(start); waited != 0 {
			t.Errorf("the report waited %s past its session's end", waited)
		}
		if !sub.IsClosed() || r.mgr.Active() != 0 {
			t.Fatalf("closed %v, %d active after the session's end", sub.IsClosed(), r.mgr.Active())
		}
		if _, ok := r.b.plantedTarget(sub.ID); ok {
			t.Error("the subscription's route outlived it")
		}
		after := len(r.other.messages())
		r.change(time.Minute)
		if n := len(r.other.messages()); n != after {
			t.Errorf("%d messages after the session's end", n-after)
		}
		if d, known := r.b.describeSession(stackOtherID); known {
			t.Errorf("the session is still described: %+v", d)
		}
		if _, err := r.b.AddForeignSession(newFakeForeignSession(stackOtherID, 1, 0xDDDD)); err != nil {
			t.Errorf("the id is not free: %v", err)
		}
		r.remove() // a second end, after another session took the id
		if r.b.routes.foreignSession(stackOtherID) == nil {
			t.Error("a session's second end took the session that has its id now")
		}
	})
}

// TestForeignSessionRefused: a session without a CASE subject is not
// added; one that lost its subject, an id both stacks know, and a session
// the bridge was not told of have none, so no request on them is admitted.
func TestForeignSessionRefused(t *testing.T) {
	t.Parallel()
	good := im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}}
	inBubble(t, func(t *testing.T) {
		r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
		for name, d := range map[string]SessionDescriptor{
			"PASE":                {AuthMode: datatype.AuthModePASE, Fabric: 1, PeerNodeID: stackPeer},
			"no auth mode":        {Fabric: 1, PeerNodeID: stackPeer},
			"no fabric":           {AuthMode: datatype.AuthModeCASE, PeerNodeID: stackPeer},
			"unresolvable fabric": {AuthMode: datatype.AuthModeCASE, Fabric: 0xFF, PeerNodeID: stackPeer},
			"no peer node":        {AuthMode: datatype.AuthModeCASE, Fabric: 1},
		} {
			s := newFakeForeignSession(21, 1, stackPeer)
			s.d = d
			if _, err := r.b.AddForeignSession(s); !errors.Is(err, ErrForeignSessionSubject) {
				t.Errorf("%s: %v, want ErrForeignSessionSubject", name, err)
			}
			// The same descriptor on a session added before gives no subject.
			r.other.set(func(o *fakeForeignSession) { o.d = d })
			if got := refusal(t, r.subscribe(t, true, subscribePayload(t, good))); got != contract.StatusInvalidAction {
				t.Errorf("%s: a request was answered %s, want INVALID_ACTION", name, got)
			}
			if n := r.mgr.Active(); n != 0 {
				t.Errorf("%s: %d subscriptions", name, n)
			}
		}
		nameless := newFakeForeignSession(23, 1, stackPeer)
		nameless.anonymous = true
		if _, err := r.b.AddForeignSession(nameless); !errors.Is(err, ErrForeignSessionIdentity) {
			t.Errorf("a session without an identity: %v, want ErrForeignSessionIdentity", err)
		}
		if _, err := r.b.AddForeignSession(newFakeForeignSession(stackOwnID, 1, stackPeer)); !errors.Is(err, ErrForeignSessionID) {
			t.Errorf("the id of a session of the bridge: %v, want ErrForeignSessionID", err)
		}
		if _, err := r.b.AddForeignSession(newFakeForeignSession(stackOtherID, 1, stackPeer)); !errors.Is(err, ErrForeignSessionID) {
			t.Errorf("the id of another session of the stack: %v, want ErrForeignSessionID", err)
		}

		// An id both stacks know, however it came about, has no subject.
		r.b.routes.addForeign(stackOwnID, &foreignRoute{session: newFakeForeignSession(stackOwnID, 1, stackPeer)})
		if s := r.b.sessionSubject(stackOwnID, true); !reflect.DeepEqual(s, contract.Subject{}) {
			t.Errorf("an id of two sessions has the subject %+v", s)
		}

		stray := newFakeForeignSession(40, 1, stackPeer)
		x, _ := stray.Initiate()
		if err := r.b.ServeRequest(t.Context(), 40, x, im.OpcodeSubscribeRequest, subscribePayload(t, good)); !errors.Is(err, ErrForeignSessionUnknown) {
			t.Errorf("a request on an unknown session: %v", err)
		}
		if got := refusal(t, stray.messages()); got != contract.StatusUnsupportedAccess {
			t.Errorf("a request on an unknown session was answered %s", got)
		}
	})
}

// TestSupersessionAcrossStacks: a subscription follows its subscriber to a
// newer session of either stack and reports there from then on, keeping its
// id; the older session stays. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:819-834 at 2fc8945be
// (#follow, for a session of either role). A newer session that is gone
// already takes nothing: the subscription closes, which is this module's own.
func TestSupersessionAcrossStacks(t *testing.T) {
	t.Parallel()
	readOwn := func(t *testing.T, r *stackRig) uint8 {
		t.Helper()
		_ = r.conn.SetReadDeadline(time.Now().Add(time.Millisecond))
		buf := make([]byte, 2048)
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("nothing arrived on the bridge's session: %v", err)
		}
		hdr, hl, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		plain, _, err := r.peer.Decrypt(&hdr, buf[hl:n])
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatal(err)
		}
		r.b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: stackOwnID, ExchangeID: p.ExchangeID, Initiator: p.Initiator}, contract.StatusSuccess)
		return p.Opcode
	}
	t.Run("from the other stack to the bridge", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			r.b.routes.storePeer(stackOwnID, r.addr)
			r.b.SessionSuperseded(stackOtherID, stackOwnID)
			before := len(r.other.messages())
			reported := make(chan struct{})
			go func() { defer close(reported); r.change(time.Second) }()
			synctest.Wait()
			if op := readOwn(t, r); op != im.OpcodeReportData {
				t.Fatalf("opcode %#x, want ReportData", op)
			}
			<-reported
			if sub.IsClosed() || len(r.other.messages()) != before {
				t.Fatalf("closed %v, %d messages on the session it left", sub.IsClosed(), len(r.other.messages())-before)
			}
			r.remove() // the older session's end does not reach it
			if sub.IsClosed() {
				t.Fatal("the end of the session it left closed the subscription")
			}
		})
	})
	t.Run("to a session of the bridge its peer is silent on", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			r.b.SessionSuperseded(stackOtherID, stackOwnID)
			target, _ := r.b.plantedTarget(sub.ID)
			if target.sessionID != stackOwnID || target.src == nil || target.src.String() != r.other.PeerAddr().String() {
				t.Fatalf("routed on session %d to %v, want session %d at the address the peer had", target.sessionID, target.src, stackOwnID)
			}
		})
	})
	t.Run("from the bridge to the other stack", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			_, resp := established(t, r.subscribe(t, false, subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}})))
			r.b.SessionSuperseded(stackOwnID, stackOtherID)
			r.change(time.Second)
			got := r.other.messages()
			if len(got) != 1 || got[0].opcode != im.OpcodeReportData {
				t.Fatalf("the newer session got %+v, want the report", got)
			}
			if rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(got[0].payload), reportedValueReader, nil); err != nil || len(rd.Reports) != 1 {
				t.Fatalf("the report is %+v, %v; want the change, read as the newer session's subject", rd, err)
			}
			if sub, err := r.mgr.Get(resp.SubscriptionID); err != nil || sub.CurrentSessionID() != stackOtherID {
				t.Fatalf("subscription %d: %v", resp.SubscriptionID, err)
			}
		})
	})
	t.Run("to a session that is gone", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			_, resp := established(t, r.subscribe(t, false, subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}})))
			r.remove()
			r.b.SessionSuperseded(stackOwnID, stackOtherID)
			if _, err := r.mgr.Get(resp.SubscriptionID); err == nil {
				t.Fatal("the subscription stayed on a session that is gone")
			}
		})
	})
	t.Run("not to another subject", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			sub := r.subscribeOther(t)
			if _, err := r.b.AddForeignSession(newFakeForeignSession(22, 2, stackPeer)); err != nil {
				t.Fatal(err)
			}
			r.b.SessionSuperseded(stackOtherID, 22)
			if sub.CurrentSessionID() != stackOtherID || sub.IsClosed() {
				t.Fatalf("on session %d, closed %v; want it left where it was", sub.CurrentSessionID(), sub.IsClosed())
			}
		})
	})
}

// TestPersistOnTheOtherStacksSession: a subscription on the other stack's
// session is recorded once, by id, fabric and peer node, as every other
// (packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts:134-166
// at 2fc8945be); the record goes with the session while the node runs and
// outlives it at the shutdown, and with persistence off there is none.
func TestPersistOnTheOtherStacksSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		on, shutdown   bool
		wantAfterwards int
	}{
		{"on", true, false, 0},
		{"on, at the shutdown", true, true, 1},
		{"off", false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
				st := newMemSubscriptionStore()
				r.b.AttachSubscriptionStore(st)
				r.b.SetSubscriptionPersistence(tc.on)
				sub := r.subscribeOther(t)
				st.mu.Lock()
				row, ok := st.rows[sub.ID]
				if ok != tc.on || len(st.rows) > 1 || (ok && (row.fabric != 1 || row.node != stackPeer)) {
					t.Errorf("records %+v with persistence %v, want subscription %d's on fabric 1 for node %#x alone or none", st.rows, tc.on, sub.ID, stackPeer)
				}
				st.mu.Unlock()
				if tc.shutdown {
					r.mgr.BeginShutdown()
				}
				r.remove()
				if got := st.ids(); len(got) != tc.wantAfterwards {
					t.Errorf("records %v after the session, want %d", got, tc.wantAfterwards)
				}
			})
		})
	}
}

// TestForeignSessionEndsWhilePriming: a session that ends at any point of
// the priming leaves no subscription, no route and no chunk wait behind.
func TestForeignSessionEndsWhilePriming(t *testing.T) {
	t.Parallel()
	for _, at := range []uint8{im.OpcodeReportData, im.OpcodeSubscribeResponse} {
		t.Run(map[uint8]string{im.OpcodeReportData: "at the report", im.OpcodeSubscribeResponse: "at the response"}[at], func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
				ended := make(chan struct{})
				r.other.set(func(s *fakeForeignSession) {
					var once sync.Once
					s.onSend = func(opcode uint8) {
						if opcode != at {
							return
						}
						once.Do(func() {
							go func() {
								defer close(ended)
								r.remove()
								r.other.set(func(s *fakeForeignSession) { s.closed = true })
							}()
						})
					}
				})
				r.subscribe(t, true, subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}}))
				<-ended
				synctest.Wait()
				if n := r.mgr.Active(); n != 0 {
					t.Errorf("%d subscriptions on a session that is gone", n)
				}
				for range maxChunkWaitsPerSession {
					if _, ok := r.b.claimChunkWait(t.Context(), stackOtherID, true); !ok {
						t.Fatal("a chunk wait of the session was never given back")
					}
				}
			})
		})
	}
}

// TestForeignSessionEndsWhileARequestIsAdmitted: a session that ends
// between the request's lookup and its admission — at each read of its
// descriptor in turn — admits nothing: the subscription is taken back, no
// report goes out, and the end does not have to be noticed by a failed send.
func TestForeignSessionEndsWhileARequestIsAdmitted(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		for at := 1; ; at++ {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			calls := 0
			r.other.set(func(s *fakeForeignSession) {
				s.onDescribe = func() {
					calls++
					if calls == at {
						r.remove()
					}
				}
			})
			got := r.subscribe(t, true, subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}}))
			if calls < at {
				if at < 3 {
					t.Fatalf("the session was described %d times: the test shows nothing", calls)
				}
				return // every read before the priming was tried
			}
			if n := r.mgr.Active(); n != 0 {
				t.Fatalf("gone at read %d: %d subscriptions", at, n)
			}
			refusal(t, got)
		}
	})
}

// TestRequestOfASessionWhoseIDWasGivenAnother: a session ends once the
// bridge looked a request's session up, and another peer's takes its id. The
// request is the old session's and has no subject; it is not served as the
// new peer's, who may read and write where the old one may not.
func TestRequestOfASessionWhoseIDWasGivenAnother(t *testing.T) {
	t.Parallel()
	path := stackPath(wideCluster, 0)
	for name, tc := range map[string]struct {
		opcode  uint8
		want    contract.Status
		payload func(t *testing.T) []byte
	}{
		"read": {im.OpcodeReadRequest, contract.StatusUnsupportedAccess, func(t *testing.T) []byte {
			t.Helper()
			return readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{path}})
		}},
		"write":  {im.OpcodeWriteRequest, contract.StatusUnsupportedAccess, func(t *testing.T) []byte { t.Helper(); return writePayload(t, 0, nil) }},
		"invoke": {im.OpcodeInvokeRequest, contract.StatusUnsupportedAccess, func(t *testing.T) []byte { t.Helper(); return invokePayload(t, nil, 0) }},
		"subscribe": {im.OpcodeSubscribeRequest, contract.StatusUnsupportedAccess, func(t *testing.T) []byte {
			t.Helper()
			return subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{path}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newWriteRig(t)
				const newPeer datatype.NodeID = 0x2222
				e := stackView()
				e.Privilege, e.Subjects = datatype.PrivilegeAdminister, []uint64{uint64(newPeer)}
				r.acl.set(e)
				x := &fakeForeignExchange{s: r.other, id: 0x100}
				x.onID = func() {
					x.onID = nil
					r.remove()
					next := newFakeForeignSession(stackOtherID, 1, newPeer)
					if _, err := r.b.AddForeignSession(next); err != nil {
						t.Error(err)
					}
					own, _ := next.Initiate()
					if err := r.b.ServeRequest(t.Context(), stackOtherID, own, im.OpcodeSubscribeRequest, subscribePayload(t, im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{path}})); err != nil {
						t.Error(err)
					}
				}
				_ = r.b.ServeRequest(t.Context(), stackOtherID, x, tc.opcode, tc.payload(t))
				if s := r.seen.subject; s.NodeID != 0 {
					t.Errorf("the command ran for node %#x", s.NodeID)
				}
				if n := r.mgr.Active(); n != 1 {
					t.Errorf("%d subscriptions, want the new peer's", n)
				}
				got := r.other.messages()
				if len(got) == 0 {
					t.Fatal("no answer")
				}
				if s := firstStatus(t, got[0]); s != tc.want {
					t.Errorf("answered %s, want %s", s, tc.want)
				}
			})
		})
	}
}

// firstStatus is the status of m's first path or command, or of the message
// itself: Success for a value.
func firstStatus(t *testing.T, m stackMessage) contract.Status {
	t.Helper()
	switch m.opcode {
	case im.OpcodeReportData:
		report, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(m.payload), nil, nil)
		if err != nil || len(report.Reports) == 0 {
			t.Fatalf("%+v, %v", report, err)
		}
		return report.Reports[0].Status.Status
	case im.OpcodeInvokeResponse:
		resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(m.payload), nil)
		if err != nil || len(resp.Responses) == 0 {
			t.Fatalf("%+v, %v", resp, err)
		}
		return resp.Responses[0].Status.Status
	default:
		return writeAnswer(t, m)
	}
}

// TestStopDuringAReportOnTheOtherStacksSession: the bridge's Stop does not
// wait out the peer's answer to a report on a session of the other stack.
func TestStopDuringAReportOnTheOtherStacksSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
		r.subscribeOther(t)
		r.other.set(func(s *fakeForeignSession) {
			s.answer = func(int) (contract.Status, bool) { return 0, false }
		})
		reported := make(chan struct{})
		go func() { defer close(reported); r.change(time.Second) }()
		synctest.Wait()
		if err := r.b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-reported:
		case <-time.After(time.Second):
			t.Fatal("the report outlived the bridge's Stop")
		}
	})
}

// readPayload is a ReadRequest's message.
func readPayload(t *testing.T, req im.ReadRequest) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM())
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// sameAnswers fails unless the peer got the same messages, byte for byte.
func sameAnswers(t *testing.T, own, other []stackMessage) {
	t.Helper()
	if len(own) != len(other) {
		t.Fatalf("%d messages on the bridge's session, %d on the other stack's", len(own), len(other))
	}
	for i := range own {
		if own[i].opcode != other[i].opcode || !bytes.Equal(own[i].payload, other[i].payload) {
			t.Errorf("message %d: opcode %#x, % X on the bridge's session; opcode %#x, % X on the other stack's", i, own[i].opcode, own[i].payload, other[i].opcode, other[i].payload)
		}
	}
}

// TestReadOnEitherStack: a read is answered with the same messages on both
// stacks — the values, a denied path's status, the refusals, a report of
// several chunks — and is held to the same bound of chunk waits.
func TestReadOnEitherStack(t *testing.T) {
	t.Parallel()
	good := stackPath(0x0006, 0)
	for _, tc := range []struct {
		name    string
		payload func(t *testing.T) []byte
		busy    bool
		check   func(t *testing.T, got []stackMessage)
	}{
		{name: "a value and a denied path", payload: func(t *testing.T) []byte {
			t.Helper()
			return readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{good, accessControlACLPath()}})
		}, check: func(t *testing.T, got []stackMessage) {
			t.Helper()
			rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(got[0].payload), reportedValueReader, nil)
			if err != nil || len(rd.Reports) != 2 {
				t.Fatalf("%+v, %v; want a value and a status", rd, err)
			}
		}},
		{name: "several chunks", payload: func(t *testing.T) []byte {
			t.Helper()
			return readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{HasCluster: true, Cluster: wideCluster}}})
		}, check: func(t *testing.T, got []stackMessage) {
			t.Helper()
			if len(got) < 3 {
				t.Fatalf("%d messages: the test shows no chunking", len(got))
			}
		}},
		{name: "several chunks, every chunk wait taken", busy: true, payload: func(t *testing.T) []byte {
			t.Helper()
			return readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{HasCluster: true, Cluster: wideCluster}}})
		}, check: func(t *testing.T, got []stackMessage) {
			t.Helper()
			if s := refusal(t, got); s != contract.StatusBusy {
				t.Fatalf("answered %s, want BUSY", s)
			}
		}},
		{name: "an illegal path", payload: func(t *testing.T) []byte {
			t.Helper()
			return readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{HasEndpoint: true, HasAttribute: true}}})
		}, check: func(t *testing.T, got []stackMessage) {
			t.Helper()
			if s := refusal(t, got); s != contract.StatusInvalidAction {
				t.Fatalf("answered %s, want INVALID_ACTION", s)
			}
		}},
		{name: "a request that does not decode", payload: func(*testing.T) []byte { return []byte{0x15, 0x24} }, check: func(t *testing.T, got []stackMessage) {
			t.Helper()
			refusal(t, got)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
				if tc.busy {
					for range maxChunkWaitsPerSession {
						r.b.claimChunkWait(t.Context(), stackOwnID, true)
						r.b.claimChunkWait(t.Context(), stackOtherID, true)
					}
				}
				payload := tc.payload(t)
				own := r.request(t, false, im.OpcodeReadRequest, payload)
				other := r.request(t, true, im.OpcodeReadRequest, payload)
				tc.check(t, other)
				sameAnswers(t, own, other)
			})
		})
	}
}

// writePayload is a WriteRequest of one value to attribute of the wide
// server.
func writePayload(t *testing.T, attribute datatype.AttributeID, edit func(*im.WriteRequest)) []byte {
	t.Helper()
	req := im.WriteRequest{Writes: []im.AttributeWrite{{Path: stackPath(wideCluster, attribute), Value: im.AttributeValue{Value: "v"}}}}
	if edit != nil {
		edit(&req)
	}
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM(), defaultAttributeValueWriter)
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// writeAnswer is the one status of the WriteResponse m, or of the
// StatusResponse that refused the request whole.
func writeAnswer(t *testing.T, m stackMessage) contract.Status {
	t.Helper()
	if m.opcode == im.OpcodeStatusResponse {
		return refusal(t, []stackMessage{m})
	}
	resp, err := im.UnmarshalWriteResponseTLV(tlv.NewDecoder(m.payload))
	if err != nil || len(resp.Responses) != 1 {
		t.Fatalf("%+v, %v; want a WriteResponse of one status", resp, err)
	}
	return resp.Responses[0].Status.Status
}

// newWriteRig is newStackRig with the peer allowed to write.
func newWriteRig(t *testing.T) *stackRig {
	t.Helper()
	r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
	e := stackView()
	e.Privilege = datatype.PrivilegeAdminister
	r.acl.set(e)
	return r
}

func more(req *im.WriteRequest) { req.MoreChunkedMessages = true }

// TestWriteHoldAcrossStacks: an attribute a chunked write holds on one stack
// is BUSY to a write on the other until the last chunk, and free after.
func TestWriteHoldAcrossStacks(t *testing.T) {
	t.Parallel()
	for _, onOther := range []bool{false, true} {
		t.Run(map[bool]string{false: "held on the bridge", true: "held on the other stack"}[onOther], func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newWriteRig(t)
				var during contract.Status
				got := r.converse(t, onOther,
					stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, more)},
					stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, nil), meanwhile: func() {
						during = r.oneWrite(t, !onOther, 0)
					}})
				if during != contract.StatusBusy {
					t.Errorf("a write on the other stack was answered %s under the hold, want BUSY", during)
				}
				var own []contract.Status
				for _, m := range got {
					if m.opcode == im.OpcodeWriteResponse {
						own = append(own, writeAnswer(t, m))
					}
				}
				if after := r.oneWrite(t, !onOther, 0); after != contract.StatusSuccess {
					t.Errorf("a write after the last chunk was answered %s", after)
				}
				if len(own) != 2 || own[0] != contract.StatusSuccess || own[1] != contract.StatusSuccess {
					t.Errorf("the chunks were answered %v, want Success twice", own)
				}
			})
		})
	}
}

// oneWrite is the status of a write of attribute by the peer beside whatever
// else runs, on a second session of either stack.
func (r *stackRig) oneWrite(t *testing.T, onOther bool, attribute datatype.AttributeID) contract.Status {
	t.Helper()
	var got []stackMessage
	if !onOther {
		got = r.converseOn(t, r.beside, 0x700, stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, attribute, nil)})
	} else {
		s := newFakeForeignSession(31, 1, stackPeer)
		remove, err := r.b.AddForeignSession(s)
		if err != nil {
			t.Error(err)
			return contract.StatusFailure
		}
		defer remove()
		_ = r.b.ServeRequest(t.Context(), 31, &fakeForeignExchange{s: s, id: 0x700}, im.OpcodeWriteRequest, writePayload(t, attribute, nil))
		got = s.messages()
	}
	if len(got) != 1 {
		t.Errorf("%d answers to one write", len(got))
		return contract.StatusFailure
	}
	return writeAnswer(t, got[0])
}

// TestWriteRefusalsOnEitherStack: what the bridge refuses of a write, it
// refuses on both stacks, and a suppressed request is answered with nothing.
func TestWriteRefusalsOnEitherStack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		msgs func(t *testing.T) []stackMessage
		want []contract.Status
	}{
		{"a Timed flag without a window", func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, func(r *im.WriteRequest) { r.TimedRequest = true })}}
		}, []contract.Status{contract.StatusTimedRequestMismatch}},
		{"suppressed", func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, func(r *im.WriteRequest) { r.SuppressResponse = true })}}
		}, nil},
		{"chunked and suppressed", func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, func(r *im.WriteRequest) { r.SuppressResponse, r.MoreChunkedMessages = true, true })}}
		}, nil},
		{"a later chunk suppressed", func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{
				{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, more)},
				{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, func(r *im.WriteRequest) { r.SuppressResponse = true })},
			}
		}, []contract.Status{contract.StatusSuccess}},
		{"a request that does not decode", func(*testing.T) []stackMessage {
			return []stackMessage{{opcode: im.OpcodeWriteRequest, payload: []byte{0x15, 0x24}}}
		}, []contract.Status{contract.StatusFailure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, onOther := range []bool{false, true} {
				inBubble(t, func(t *testing.T) {
					r := newWriteRig(t)
					var got []contract.Status
					for _, m := range r.converse(t, onOther, tc.msgs(t)...) {
						got = append(got, writeAnswer(t, m))
					}
					if !slices.Equal(got, tc.want) {
						t.Errorf("on the other stack %v: answered %v, want %v", onOther, got, tc.want)
					}
					if s := r.oneWrite(t, onOther, 0); s != contract.StatusSuccess {
						t.Errorf("on the other stack %v: a hold was left: the next write is %s", onOther, s)
					}
				})
			}
		})
	}
}

// TestAbandonedChunkedWriteOnTheOtherStack: a chunked write whose exchange
// ends without its last chunk gives its hold back with the exchange.
func TestAbandonedChunkedWriteOnTheOtherStack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newWriteRig(t)
		start := time.Now()
		r.converse(t, true, stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, more)})
		if waited := time.Since(start); waited != writeTxTTL {
			t.Errorf("the next chunk was waited for %s, want %s", waited, writeTxTTL)
		}
		if s := r.oneWrite(t, false, 0); s != contract.StatusSuccess {
			t.Errorf("a write after the abandoned one: %s", s)
		}
	})
}

// TestChunkedWritesOpenOnTheOtherStack: a session of the other stack is held
// to the same number of open chunked writes.
func TestChunkedWritesOpenOnTheOtherStack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newWriteRig(t)
		for i := range maxChunkedWritesPerSession {
			key := mrp.ExchangeKey{SessionID: stackOtherID, ExchangeID: datatype.ExchangeID(i)}
			if r.b.chunkWriteTransaction(key, true) == nil {
				t.Fatal("a chunked write within the bound was refused")
			}
		}
		got := r.converse(t, true, stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, more)})
		if len(got) != 1 || writeAnswer(t, got[0]) != contract.StatusBusy {
			t.Fatalf("answered %+v, want BUSY", got)
		}
	})
}

// invokePayload is an InvokeRequest of commands of the wide server.
func invokePayload(t *testing.T, edit func(*im.InvokeRequest), commands ...datatype.CommandID) []byte {
	t.Helper()
	req := im.InvokeRequest{}
	for i, c := range commands {
		req.Invokes = append(req.Invokes, im.CommandInvocation{
			Path:       im.ConcreteCommandPath{Cluster: wideCluster, Command: c},
			CommandRef: uint16(i), HasCommandRef: len(commands) > 1, //nolint:gosec // a test's few commands
		})
	}
	if edit != nil {
		edit(&req)
	}
	enc := tlv.NewEncoder()
	im.MarshalInvokeRequestTLV(enc, versiontest.IM(), req, defaultCommandFieldsWriter)
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestInvokeOnEitherStack: an invoke is answered with the same messages on
// both stacks, a refusal included.
func TestInvokeOnEitherStack(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]func(t *testing.T) []byte{
		"a command":            func(t *testing.T) []byte { t.Helper(); return invokePayload(t, nil, 0) },
		"a command that fails": func(t *testing.T) []byte { t.Helper(); return invokePayload(t, nil, 1) },
		"an unknown command":   func(t *testing.T) []byte { t.Helper(); return invokePayload(t, nil, 9) },
		"suppressed": func(t *testing.T) []byte {
			t.Helper()
			return invokePayload(t, func(r *im.InvokeRequest) { r.SuppressResponse = true }, 0)
		},
		"a Timed flag without a window": func(t *testing.T) []byte {
			t.Helper()
			return invokePayload(t, func(r *im.InvokeRequest) { r.TimedRequest = true }, 0)
		},
		"a batch beyond the bound": func(t *testing.T) []byte {
			t.Helper()
			return invokePayload(t, nil, slices.Repeat([]datatype.CommandID{0}, 300)...)
		},
		"a request that does not decode": func(*testing.T) []byte { return []byte{0x15, 0x24} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newWriteRig(t)
				body := payload(t)
				own := r.request(t, false, im.OpcodeInvokeRequest, body)
				other := r.request(t, true, im.OpcodeInvokeRequest, body)
				sameAnswers(t, own, other)
				if (name == "suppressed") != (len(other) == 0) {
					t.Errorf("%d answers", len(other))
				}
			})
		})
	}
}

// TestInvokeSessionFacts: a command finds the session it came on, whichever
// stack keeps it: the session's own id, identity and challenge, the peer's
// subject and exchanges on that very session.
func TestInvokeSessionFacts(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newWriteRig(t)
		r.request(t, false, im.OpcodeInvokeRequest, invokePayload(t, nil, 0))
		own := *r.seen
		r.request(t, true, im.OpcodeInvokeRequest, invokePayload(t, nil, 0))
		other := *r.seen
		if own.id != stackOwnID || own.session == nil || own.open == nil {
			t.Errorf("on the bridge's session: id %d, session %v", own.id, own.session)
		}
		if other.id != stackOtherID || other.session != any(r.other) || !bytes.Equal(other.challenge, r.other.AttestationChallenge()) {
			t.Errorf("on the other stack's session: id %d, session %v, challenge % X; want that session's", other.id, other.session, other.challenge)
		}
		if !reflect.DeepEqual(own.subject, other.subject) {
			t.Errorf("subjects %+v and %+v", own.subject, other.subject)
		}
		if _, err := other.open(t.Context()); !errors.Is(err, errFakeSessionClosed) {
			t.Errorf("a BDX exchange of the command on the other stack's session: %v, want that session asked", err)
		}

		// A session without a challenge has none: not the one of a session
		// of the bridge.
		r.other.unchallenged = true
		r.request(t, true, im.OpcodeInvokeRequest, invokePayload(t, nil, 0))
		if c := r.seen.challenge; len(c) != 0 {
			t.Errorf("a session without a challenge gave the command % X", c)
		}
	})
}

// TestCommandOfTheOtherStackMovesNoSession: a commissioning command
// moves the session it came on. A session the node opened is none, and its command
// moves no session of the bridge that has the id by then.
func TestCommandOfTheOtherStackMovesNoSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newWriteRig(t)
		for _, tc := range []struct {
			onOther bool
			want    datatype.SessionID
		}{{false, stackOwnID}, {true, 0}} {
			*r.commissioning = nil
			r.request(t, tc.onOther, im.OpcodeInvokeRequest, invokePayload(t, func(req *im.InvokeRequest) {
				req.Invokes[0].Path = im.ConcreteCommandPath{Cluster: opcredsdef.ClusterID, Command: opcredsdef.CmdRemoveFabric}
				req.Invokes[0].Fields = opcredsdef.RemoveFabricRequest{FabricIndex: 1}
			}, 0))
			if s, ok := (*r.commissioning).(commissioningSession); !ok || s.sessionID != tc.want {
				t.Errorf("on the other stack %t: the command can move %+v, want session %d", tc.onOther, *r.commissioning, tc.want)
			}
		}
	})
}

// TestSubscriptionKeepsTheRequestsSubject: every report of a subscription is
// authorised as the peer whose request was judged, whatever the session is
// described as afterwards.
func TestSubscriptionKeepsTheRequestsSubject(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		targets := 0
		for at := 1; ; at++ {
			r := newStackRig(t, subscription.Config{Version: versiontest.Profile()})
			calls := 0
			r.other.set(func(s *fakeForeignSession) {
				s.onDescribe = func() {
					calls++
					if calls == at {
						s.set(func(s *fakeForeignSession) { s.d.PeerNodeID = 0x2222 })
					}
				}
			})
			r.subscribe(t, true, subscribePayload(t, im.SubscribeRequest{KeepSubscriptions: true, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{stackPath(0x0006, 0)}}))
			if calls < at {
				if targets == 0 {
					t.Fatal("no subscription was made: the test shows nothing")
				}
				return
			}
			for target := range r.b.reports.targets() {
				targets++
				if target.subject.NodeID != stackPeer || target.subject.LargeMessage {
					t.Errorf("described anew after read %d: the reports go to %+v", at, target.subject)
				}
			}
		}
	})
}

// TestTimedInteractionOnEitherStack: the timed window's rules are the same on
// both stacks, answer for answer.
func TestTimedInteractionOnEitherStack(t *testing.T) {
	t.Parallel()
	window := func(t *testing.T) stackMessage {
		t.Helper()
		enc := tlv.NewEncoder()
		im.TimedRequest{TimeoutMs: 500}.MarshalTLV(enc, versiontest.IM())
		body, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return stackMessage{opcode: im.OpcodeTimedRequest, payload: body}
	}
	timedWrite := func(t *testing.T, edit func(*im.WriteRequest)) stackMessage {
		t.Helper()
		return stackMessage{opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, func(r *im.WriteRequest) {
			r.TimedRequest = true
			if edit != nil {
				edit(r)
			}
		})}
	}
	timedInvoke := func(t *testing.T) stackMessage {
		t.Helper()
		return stackMessage{opcode: im.OpcodeInvokeRequest, payload: invokePayload(t, func(r *im.InvokeRequest) { r.TimedRequest = true }, 0)}
	}
	for _, tc := range []struct {
		name string
		msgs func(t *testing.T) []stackMessage
		// full leaves the session no timed interaction to open.
		full bool
		// last is the final answer: a message type, and the status of a
		// StatusResponse.
		opcode uint8
		status contract.Status
	}{
		{name: "a write in time", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t), timedWrite(t, nil)}
		}, opcode: im.OpcodeWriteResponse},
		{name: "an invoke in time", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t), timedInvoke(t)}
		}, opcode: im.OpcodeInvokeResponse},
		{name: "an invoke too late", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			late := timedInvoke(t)
			late.meanwhile = func() { time.Sleep(time.Second) }
			return []stackMessage{window(t), late}
		}, opcode: im.OpcodeStatusResponse, status: contract.StatusTimeout},
		{name: "a write without the flag", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t), {opcode: im.OpcodeWriteRequest, payload: writePayload(t, 0, nil)}}
		}, opcode: im.OpcodeStatusResponse, status: contract.StatusTimedRequestMismatch},
		{name: "a chunked write", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t), timedWrite(t, more)}
		}, opcode: im.OpcodeStatusResponse, status: contract.StatusInvalidAction},
		{name: "a second TimedRequest", msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t), window(t)}
		}, opcode: im.OpcodeStatusResponse, status: contract.StatusInvalidAction},
		{name: "every timed interaction of the session open", full: true, msgs: func(t *testing.T) []stackMessage {
			t.Helper()
			return []stackMessage{window(t)}
		}, opcode: im.OpcodeStatusResponse, status: contract.StatusBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newWriteRig(t)
				if tc.full {
					for _, id := range []datatype.SessionID{stackOwnID, stackOtherID} {
						for i := range maxPendingTimedRequests {
							r.b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: id, ExchangeID: datatype.ExchangeID(i)}, time.Now().Add(time.Hour))
						}
					}
				}
				own := r.converse(t, false, tc.msgs(t)...)
				other := r.converse(t, true, tc.msgs(t)...)
				sameAnswers(t, own, other)
				last := other[len(other)-1]
				if last.opcode != tc.opcode || last.opcode == im.OpcodeStatusResponse && refusal(t, other[len(other)-1:]) != tc.status {
					t.Errorf("answered %+v at last, want opcode %#x, %s", last, tc.opcode, tc.status)
				}
			})
		})
	}
}

// TestAbandonedTimedWindowOnTheOtherStack: a timed interaction whose write or
// invoke never comes leaves no window behind once its exchange ended.
func TestAbandonedTimedWindowOnTheOtherStack(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newWriteRig(t)
		enc := tlv.NewEncoder()
		im.TimedRequest{TimeoutMs: 500}.MarshalTLV(enc, versiontest.IM())
		body, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		r.converse(t, true, stackMessage{opcode: im.OpcodeTimedRequest, payload: body})
		if r.b.routing.hasTimedDeadlines() {
			t.Fatal("the window outlived its exchange")
		}
	})
}

// reportedValueReader reads a value of a report: the ACL with its entries'
// FabricIndex, which attributeValueReader, the reader of a write, takes out,
// every other value as a written one.
func reportedValueReader(path im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	if path.Cluster != acdef.ClusterID || path.Attribute != acdef.AttrAcl || !el.IsContainer {
		return attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, el, dec)
	}
	n, err := spec.ReadContainer(dec, el)
	if err != nil {
		return im.AttributeValue{}, err
	}
	entries, err := spec.DecodeList(spec.DecodeStruct[acdef.AccessControlEntryStruct])(n)
	return im.AttributeValue{Value: entries}, err
}
