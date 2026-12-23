// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// In-process restart test for subscription persistence and
// re-establishment (docs/adr/0008). A fake controller on a loopback UDP
// socket subscribes over a CASE session; the bridge is stopped and a new
// bridge is started over the same subscription store; the new bridge
// resolves the controller, opens CASE to it as the initiator, re-sends the
// priming report under the OLD subscription id, and ongoing reports flow
// on the new session. Mirrors matter.js
// packages/node/test/behavior/system/subscriptions/SubscriptionsServerTest.ts
// (restart → subscription re-established with the same id).

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// memSubscriptionStore is an in-memory [SubscriptionStore].
type memSubscriptionStore struct {
	mu   sync.Mutex
	rows map[uint32]memRow
}

type memRow struct {
	fabric  datatype.FabricIndex
	node    datatype.NodeID
	payload []byte
}

func newMemSubscriptionStore() *memSubscriptionStore {
	return &memSubscriptionStore{rows: make(map[uint32]memRow)}
}

func (s *memSubscriptionStore) SaveServerSubscription(_ context.Context, id uint32, fabric datatype.FabricIndex, node datatype.NodeID, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id] = memRow{fabric: fabric, node: node, payload: append([]byte(nil), payload...)}
	return nil
}

func (s *memSubscriptionStore) DeleteServerSubscription(_ context.Context, id uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}

func (s *memSubscriptionStore) DeleteServerSubscriptionsByFabric(_ context.Context, fabric datatype.FabricIndex) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.rows {
		if r.fabric == fabric {
			delete(s.rows, id)
		}
	}
	return nil
}

func (s *memSubscriptionStore) LoadServerSubscriptions(context.Context) ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r.payload)
	}
	return out, nil
}

func (s *memSubscriptionStore) ClearServerSubscriptions(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.rows)
	return nil
}

func (s *memSubscriptionStore) ids() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]uint32, 0, len(s.rows))
	for id := range s.rows {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// resumeVerifier: NOCs are bare public keys; node ids come from a table.
type resumeVerifier struct{ nodes map[string]uint64 }

// Verify places every known NOC on the test fabric, so the initiator's
// fabric binding has something to check.
func (v resumeVerifier) Verify(noc, _ []byte) (sigma.PeerIdentity, error) {
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), noc)
	if err != nil {
		return sigma.PeerIdentity{}, err
	}
	id, ok := v.nodes[string(noc)]
	if !ok {
		return sigma.PeerIdentity{}, errors.New("unknown noc")
	}
	return sigma.PeerIdentity{PublicKey: pub, NodeID: datatype.NodeID(id), FabricID: datatype.FabricID(resumeFabricID)}, nil
}

// resumeFabric is the shared fabric of device and controller.
type resumeFabric struct {
	ipk        [16]byte
	root       []byte
	cfid       [8]byte
	device     *sigma.Identity
	controller *sigma.Identity
	verifier   resumeVerifier
}

const (
	resumeFabricIndex  = 1
	resumeFabricID     = uint64(0xFAB1)
	resumeDeviceNode   = uint64(0xD0D0D0D0)
	resumeCtrlNode     = uint64(0xC0C0C0C0)
	resumeDeviceSIDRun = uint16(0x0101)
	resumeCtrlSIDRun1  = uint16(0x0202)
	resumeCtrlSIDRun2  = uint16(0x0303)
)

func newResumeFabric(t *testing.T) resumeFabric {
	t.Helper()
	ipk := newCaseTestIPK(t)
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root, err := rootKey.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	f := resumeFabric{
		ipk:        ipk,
		root:       root,
		cfid:       [8]byte{1, 2, 3, 4, 5, 6, 7, 8},
		device:     newCaseTestIdentity(t, datatype.NodeID(resumeDeviceNode), datatype.FabricID(resumeFabricID), ipk),
		controller: newCaseTestIdentity(t, datatype.NodeID(resumeCtrlNode), datatype.FabricID(resumeFabricID), ipk),
	}
	f.verifier = resumeVerifier{nodes: map[string]uint64{
		string(f.device.NOC):     resumeDeviceNode,
		string(f.controller.NOC): resumeCtrlNode,
	}}
	return f
}

func (f resumeFabric) ResolveSigma1Destination(dest [32]byte, random [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	if sigma.ComputeDestinationID(f.controller.IPK, random, f.root, f.controller.FabricID, f.controller.NodeID) == dest {
		return f.controller, f.verifier, true
	}
	return nil, nil, false
}

func (f resumeFabric) ResolveFabricIndex(index datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	return f.controller, f.verifier, index == f.controller.FabricIndex
}

func (resumeFabric) CommitResolution() {}

// silentAnswer makes the fake controller swallow ReportData without a
// StatusResponse.
const silentAnswer = contract.Status(0xFF)

// reportSeen is one ReportData the fake controller received.
type reportSeen struct {
	subID     uint32
	sessionID datatype.SessionID
	attrs     int
	// payload is the ReportData's TLV, for a test that reads more.
	payload []byte
}

// fakeController plays the controller: a subscriber over a CASE session,
// and the CASE responder the restarted device dials.
type fakeController struct {
	t    *testing.T
	fab  resumeFabric
	conn udp.PacketConn
	addr *net.UDPAddr

	mu       sync.Mutex
	bridge   *net.UDPAddr
	sess     *channel.Session
	localSID datatype.SessionID
	peerSID  datatype.SessionID
	resp     *sigma.Responder
	answer   contract.Status
	counter  datatype.MessageCounter

	reports chan reportSeen
	subResp chan uint32
	sigma1s chan struct{}
	// statusSent is the counter of the CASE StatusReport this responder
	// sent; acked receives the counters the device's standalone acks
	// acknowledge on the unsecured session.
	statusSent uint32
	acked      chan uint32
	// secureHook, when set, sees every message on the secure session
	// first; returning true consumes it (the fake OTA provider of
	// ota_provider_e2e_test.go answers Invoke and BDX through it).
	secureHook func(hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool
	// secureOut, when set, carries every secure message this controller
	// sends instead of its UDP socket (a TCP connection to the bridge).
	secureOut func(msg []byte) error
}

// newFakeController is a controller of fab on n.
func newFakeController(t *testing.T, n *memnet.Network, fab resumeFabric) *fakeController {
	t.Helper()
	peer := memPeer(t, n)
	conn, addr := udp.PacketConn(peer), peer.UDPAddr()
	c := &fakeController{
		t: t, fab: fab, conn: conn, addr: addr, answer: contract.StatusSuccess,
		reports: make(chan reportSeen, 16),
		subResp: make(chan uint32, 4),
		sigma1s: make(chan struct{}, 4),
		acked:   make(chan uint32, 8),
	}
	go c.serve()
	return c
}

func (c *fakeController) setBridge(a *net.UDPAddr) {
	c.mu.Lock()
	c.bridge = a
	c.mu.Unlock()
}

func (c *fakeController) bridgeAddr() *net.UDPAddr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bridge
}

func (c *fakeController) setSession(sess *channel.Session, localSID, peerSID datatype.SessionID) {
	c.mu.Lock()
	c.sess, c.localSID, c.peerSID = sess, localSID, peerSID
	c.mu.Unlock()
}

func (c *fakeController) serve() {
	buf := make([]byte, 9000)
	for {
		n, _, err := c.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		c.handle(append([]byte(nil), buf[:n]...))
	}
}

func (c *fakeController) handle(datagram []byte) {
	hdr, hdrLen, err := message.UnmarshalHeader(datagram)
	if err != nil {
		return
	}
	body := datagram[hdrLen:]
	if hdr.SessionID == 0 {
		c.handleUnsecured(&hdr, body)
		return
	}
	c.mu.Lock()
	sess, localSID := c.sess, c.localSID
	c.mu.Unlock()
	if sess == nil || hdr.SessionID != localSID {
		return
	}
	plain, _, err := sess.Decrypt(&hdr, body)
	if err != nil {
		return
	}
	proto, protoLen, err := message.UnmarshalProtocolHeader(plain)
	if err != nil {
		return
	}
	payload := plain[protoLen:]
	c.mu.Lock()
	hook := c.secureHook
	c.mu.Unlock()
	if hook != nil && hook(&hdr, proto, payload) {
		return
	}
	if proto.ProtocolID != im.InteractionModelProtocolID {
		return
	}
	switch proto.Opcode {
	case im.OpcodeReportData:
		subID, attrs := decodeReportSummary(payload)
		c.mu.Lock()
		answer := c.answer
		c.mu.Unlock()
		// Seen before it is answered: once the bridge has the answer, the
		// report is in the channel.
		c.reports <- reportSeen{subID: subID, sessionID: hdr.SessionID, attrs: attrs, payload: slices.Clone(payload)}
		if !reportSuppressesResponse(payload) && answer != silentAnswer {
			sr, _ := EncodeStatusResponse(im.StatusResponse{Status: answer})
			c.sendSecureAck(proto, hdr.MessageCounter, im.OpcodeStatusResponse, sr)
		}
	case im.OpcodeSubscribeResponse:
		subID, _ := decodeReportSummary(payload) // SubscriptionId is tag 0 in both
		c.subResp <- subID
	}
}

func (c *fakeController) sendSecure(inReplyTo message.ProtocolHeader, opcode uint8, payload []byte) {
	c.sendSecureAck(inReplyTo, 0, opcode, payload)
}

// sendSecureAck sends on the secure session, piggybacking an ack of
// ackCounter when it is non-zero.
func (c *fakeController) sendSecureAck(inReplyTo message.ProtocolHeader, ackCounter datatype.MessageCounter, opcode uint8, payload []byte) {
	c.mu.Lock()
	sess, peerSID, out := c.sess, c.peerSID, c.secureOut
	c.mu.Unlock()
	proto := message.ProtocolHeader{
		Initiator:  !inReplyTo.Initiator,
		Opcode:     opcode,
		ExchangeID: inReplyTo.ExchangeID,
		ProtocolID: inReplyTo.ProtocolID,
		HasAck:     ackCounter != 0,
		AckCounter: ackCounter,
	}
	hdr := message.Header{SessionID: peerSID}
	enc, err := sess.Encrypt(&hdr, append(headerBytes(proto), payload...))
	if err != nil {
		c.t.Errorf("controller encrypt: %v", err)
		return
	}
	if out != nil {
		_ = out(append(headerBytes(hdr), enc...))
		return
	}
	_, _ = c.conn.WriteToUDP(append(headerBytes(hdr), enc...), c.bridgeAddr())
}

func (c *fakeController) sendUnsecured(to *message.Header, inReplyTo message.ProtocolHeader, opcode mrp.SCOpcode, payload []byte) {
	c.mu.Lock()
	c.counter++
	counter := c.counter
	c.mu.Unlock()
	hdr := message.Header{SessionID: 0, MessageCounter: counter}
	if to.HasSourceNodeID {
		hdr.DestSize = message.DestNodeID
		hdr.DestNodeID = to.SourceNodeID
	}
	proto := message.ProtocolHeader{
		Initiator:  false,
		HasAck:     true,
		AckCounter: to.MessageCounter,
		Opcode:     uint8(opcode),
		ExchangeID: inReplyTo.ExchangeID,
		ProtocolID: mrp.SecureChannelProtocolID,
	}
	datagram := append(headerBytes(hdr), headerBytes(proto)...)
	_, _ = c.conn.WriteToUDP(append(datagram, payload...), c.bridgeAddr())
}

// handleUnsecured answers the device's CASE handshake as the responder.
func (c *fakeController) handleUnsecured(hdr *message.Header, body []byte) {
	proto, protoLen, err := message.UnmarshalProtocolHeader(body)
	if err != nil || proto.ProtocolID != mrp.SecureChannelProtocolID {
		return
	}
	payload := body[protoLen:]
	switch mrp.SCOpcode(proto.Opcode) {
	case mrp.StandaloneAckOpcode:
		if proto.HasAck {
			c.acked <- uint32(proto.AckCounter)
		}
	case mrp.SCOpcodeSigma1:
		resp := sigma.NewResponder(sigma.ResponderConfig{
			Identity: c.fab.controller, Verifier: c.fab.verifier, SessionID: datatype.SessionID(resumeCtrlSIDRun2),
			Resolver: c.fab,
		})
		sigma2, err := sigma2Of(resp.ProcessSigma1(payload))
		if err != nil {
			c.t.Errorf("controller ProcessSigma1: %v", err)
			return
		}
		c.mu.Lock()
		c.resp = resp
		c.mu.Unlock()
		c.sigma1s <- struct{}{}
		c.sendUnsecured(hdr, proto, mrp.SCOpcodeSigma2, sigma2.Marshal())
	case mrp.SCOpcodeSigma3:
		c.mu.Lock()
		resp := c.resp
		c.mu.Unlock()
		if resp == nil {
			return
		}
		est, err := resp.ProcessSigma3(payload)
		if err != nil {
			c.t.Errorf("controller ProcessSigma3: %v", err)
			return
		}
		sess, err := channel.New(channel.Config{
			EncryptKey:    est.Keys.R2IKey[:],
			DecryptKey:    est.Keys.I2RKey[:],
			LocalNodeID:   datatype.NodeID(resumeCtrlNode),
			PeerNodeID:    est.PeerNodeID,
			PeerSessionID: est.PeerSessionID,
		})
		if err != nil {
			c.t.Errorf("controller session: %v", err)
			return
		}
		c.setSession(sess, datatype.SessionID(resumeCtrlSIDRun2), est.PeerSessionID)
		ok := secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)
		c.mu.Lock()
		c.statusSent = uint32(c.counter + 1)
		c.mu.Unlock()
		c.sendUnsecured(hdr, proto, mrp.SCOpcodeStatusReport, ok)
	default:
	}
}

// awaitStatusAck waits for the device's standalone ack of the CASE
// StatusReport: the initiator acknowledges the responder's last message
// when the handshake's exchange ends, as matter.js MessageExchange.destroy
// does — without it the responder retransmits the StatusReport until its
// MRP budget runs out.
func (c *fakeController) awaitStatusAck(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		n, _ := recvWithin(t, c.acked, time.Until(deadline), "the device never acknowledged the CASE StatusReport")
		c.mu.Lock()
		want := c.statusSent
		c.mu.Unlock()
		if n == want {
			return
		}
	}
}

func (c *fakeController) subscribe(req im.SubscribeRequest) {
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc)
	payload, err := enc.Bytes()
	if err != nil {
		c.t.Fatal(err)
	}
	c.sendSecure(message.ProtocolHeader{
		Initiator:  false, // so the request goes out with Initiator=true
		ExchangeID: 0x0777,
		ProtocolID: im.InteractionModelProtocolID,
	}, im.OpcodeSubscribeRequest, payload)
}

func (c *fakeController) nextReport(t *testing.T, within time.Duration) reportSeen {
	t.Helper()
	r, _ := recvWithin(t, c.reports, within, "controller saw no ReportData in time")
	return r
}

// decodeReportSummary reads SubscriptionId (context tag 0) and counts the
// AttributeReports (tag 1) of a ReportData or SubscribeResponse.
func decodeReportSummary(payload []byte) (subID uint32, attrs int) {
	dec := tlv.NewDecoder(payload)
	depth := 0
	inAttrs := false
	for {
		el, err := dec.Next()
		if errors.Is(err, io.EOF) || err != nil {
			return subID, attrs
		}
		switch {
		case el.IsEndContainer:
			depth--
			if depth == 1 {
				inAttrs = false
			}
		case el.IsContainer:
			if depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 1 {
				inAttrs = true
			} else if depth == 2 && inAttrs {
				attrs++
			}
			depth++
		default:
			if depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 0 {
				subID = uint32(el.Uint) //nolint:gosec // test decode of a uint32 field
			}
		}
	}
}

// reportSuppressesResponse reads SuppressResponse (context tag 4).
func reportSuppressesResponse(payload []byte) bool {
	dec := tlv.NewDecoder(payload)
	depth := 0
	for {
		el, err := dec.Next()
		if err != nil {
			return false
		}
		switch {
		case el.IsEndContainer:
			depth--
		case el.IsContainer:
			depth++
		default:
			if depth == 1 && el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 4 {
				return el.Bool
			}
		}
	}
}

// resumeDevice is one run of the device: a started bridge with a real
// operational session manager, an ACL'd AccessControl cluster to
// subscribe to, and the shared subscription store.
type resumeDevice struct {
	br       *Bridge
	net      *memnet.Network
	sessions *operational.Manager
	subs     *subscription.Manager
	// farewells counts the CloseSessions the sessions' manager had sent.
	farewells *atomic.Int32
}

// farewellCount is a session manager that counts the CloseSessions its owner
// sends.
type farewellCount struct {
	*operational.Manager
	n *atomic.Int32
}

func (r farewellCount) Own(o operational.Owner) (release func(), err error) {
	send := o.SendCloseSession
	o.SendCloseSession = func(id datatype.SessionID, sess *channel.Session) {
		r.n.Add(1)
		send(id, sess)
	}
	return r.Manager.Own(o)
}

type nopResumptionStore struct{}

func (nopResumptionStore) UpsertResumption(context.Context, store.ResumptionRecord) error { return nil }

func (nopResumptionStore) GetResumptionByID(context.Context, []byte) (store.ResumptionRecord, error) {
	return store.ResumptionRecord{}, errors.New("none")
}

func (nopResumptionStore) GetResumptionByPeer(context.Context, datatype.FabricIndex, datatype.NodeID) (store.ResumptionRecord, error) {
	return store.ResumptionRecord{}, errors.New("none")
}

func (nopResumptionStore) RemoveResumption(context.Context, datatype.FabricIndex, datatype.NodeID) error {
	return nil
}

// startResumeDevice starts a device serving n; a test whose controller
// and devices share one network opens it first.
func startResumeDevice(t *testing.T, n *memnet.Network, st SubscriptionStore, configure func(*Bridge, *operational.Manager)) *resumeDevice {
	t.Helper()
	return startResumeDeviceWith(t, n, st, []store.ACLEntry{{FabricIndex: resumeFabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}, nil, configure)
}

// startResumeDeviceWith is [startResumeDevice] with the fabric's ACL
// entries and further root cluster servers beside AccessControl.
func startResumeDeviceWith(t *testing.T, n *memnet.Network, st SubscriptionStore, entries []store.ACLEntry, extra []contract.ClusterServer, configure func(*Bridge, *operational.Manager)) *resumeDevice {
	t.Helper()
	br, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	acl := &aclStoreFake{entries: entries}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: acl})
	if err != nil {
		t.Fatal(err)
	}
	mustAttachRoot(t, br, append([]contract.ClusterServer{ac}, extra...))
	br.AttachACLLister(core.StoredACL{Store: acl})
	sessions := operational.NewManager()
	br.AttachSessionLookup(mustSessionLookup(t, func(id datatype.SessionID) (*channel.Session, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil || e.Session() == nil {
			return nil, false
		}
		return e.Session(), true
	}, func(id datatype.SessionID) (SessionDescriptor, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil || e.Session() == nil {
			return SessionDescriptor{}, false
		}
		return entryDescriptor(e), true
	}, SessionResolvers{}))
	subs := subscription.NewManager(subscription.Config{TickInterval: 20 * time.Millisecond}, nil)
	br.AttachSubscriptionManager(subs)
	sessions.OnSessionClose(subs.CloseSession)
	farewells := new(atomic.Int32)
	if err := br.AttachSessionRegistry(farewellCount{sessions, farewells}); err != nil {
		t.Fatal(err)
	}
	br.AttachSubscriptionStore(st)
	serveOn(t, br, n)
	if configure != nil {
		configure(br, sessions)
	}
	ctx, cancel := context.WithCancel(context.Background())
	subs.Start(ctx)
	skipRequiredPortCheck(br)
	if err := br.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	d := &resumeDevice{br: br, net: n, sessions: sessions, subs: subs, farewells: farewells}
	t.Cleanup(func() {
		d.stop()
		cancel()
	})
	return d
}

func (d *resumeDevice) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = d.br.Stop(ctx)
	d.subs.Stop()
}

func (d *resumeDevice) addr(t *testing.T) *net.UDPAddr {
	t.Helper()
	a, err := net.ResolveUDPAddr("udp", d.br.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// staticResolver answers the operational query with a fixed address and
// the TXT intervals in intervals (zero: none stated).
type staticResolver struct {
	addr      *net.UDPAddr
	calls     chan [8]byte
	intervals sessionparams.Intervals
}

func (r staticResolver) ResolveOperational(_ context.Context, cfid [8]byte, _ datatype.NodeID) (OperationalInstance, error) {
	if r.calls != nil {
		r.calls <- cfid
	}
	return OperationalInstance{Addresses: []*net.UDPAddr{r.addr}, Intervals: r.intervals}, nil
}

func resumeInitiatorProvider(fab resumeFabric, sessions *operational.Manager) CaseInitiatorProvider {
	return func(_ context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (*CaseInitiation, error) {
		stake, err := sessions.AllocateStake()
		if err != nil {
			return nil, err
		}
		ini, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
			Identity: fab.device, Verifier: fab.verifier, SessionID: stake.ID,
			PeerNodeID: peerNodeID, RootPublicKey: fab.root,
		})
		if err != nil {
			return nil, err
		}
		return &CaseInitiation{
			Initiator:          ini,
			CompressedFabricID: fab.cfid,
			OnEstablished: func(_ context.Context, res sigma.InitiatorResult, _ *sessionparams.Parameters) error {
				_, err := sessions.OpenFromSigmaAsInitiator(stake, operational.CASESession{FabricIndex: fabricIndex, LocalNodeID: datatype.NodeID(resumeDeviceNode), PeerNodeID: res.PeerNodeID, PeerSessionID: res.PeerSessionID, PeerCATs: res.PeerCATs, Keys: res.Keys})
				return err
			},
			OnAbandoned: func() { sessions.ReleaseStake(stake) },
		}, nil
	}
}

// subscribeOverCASE runs the first run's subscription: a pre-shared CASE
// session (the handshake itself is covered elsewhere) and a real
// SubscribeRequest over the wire. Returns the subscription id.
func subscribeOverCASE(t *testing.T, dev *resumeDevice, ctrl *fakeController) uint32 {
	t.Helper()
	return subscribeOverCASEWith(t, dev, ctrl, im.SubscribeRequest{
		KeepSubscriptions:  true,
		MinIntervalFloor:   0,
		MaxIntervalCeiling: 120,
		FabricFiltered:     true,
		AttributeRequests:  []im.ConcreteAttributePath{accessControlACLPath()},
	})
}

// subscribeOverCASEWith is [subscribeOverCASE] with req.
func subscribeOverCASEWith(t *testing.T, dev *resumeDevice, ctrl *fakeController, req im.SubscribeRequest) uint32 {
	t.Helper()
	var keys sigma.SessionKeys
	_, _ = rand.Read(keys.I2RKey[:])
	_, _ = rand.Read(keys.R2IKey[:])
	if _, err := openAt(dev.sessions, datatype.SessionID(resumeDeviceSIDRun), false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode), datatype.SessionID(resumeCtrlSIDRun1), nil, keys); err != nil {
		t.Fatal(err)
	}
	sess, err := channel.New(channel.Config{
		EncryptKey: keys.I2RKey[:], DecryptKey: keys.R2IKey[:],
		LocalNodeID: datatype.NodeID(resumeCtrlNode), PeerNodeID: datatype.NodeID(resumeDeviceNode), PeerSessionID: datatype.SessionID(resumeDeviceSIDRun),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.setSession(sess, datatype.SessionID(resumeCtrlSIDRun1), datatype.SessionID(resumeDeviceSIDRun))
	ctrl.subscribe(req)
	priming := ctrl.nextReport(t, 3*time.Second)
	if priming.attrs == 0 {
		t.Fatal("first-run priming report carried no attribute")
	}
	id, _ := recvWithin(t, ctrl.subResp, 3*time.Second, "no SubscribeResponse")
	if id == 0 || id != priming.subID {
		t.Fatalf("SubscribeResponse id %#x, priming id %#x", id, priming.subID)
	}
	return id
}

// TestSubscriptionResumption_RestartEndToEnd is the restart scenario the
// whole feature exists for.
func TestSubscriptionResumption_RestartEndToEnd(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		runRestartEndToEnd(t, false)
	})
}

// TestSubscriptionResumption_RestartEndToEndWithMRP runs the same restart
// with the MRP tracker wired, so the initiator's Sigma1/Sigma3 and the
// priming report travel reliably and the controller's replies carry the
// piggybacked acknowledgements.
func TestSubscriptionResumption_RestartEndToEndWithMRP(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		runRestartEndToEnd(t, true)
	})
}

func runRestartEndToEnd(t *testing.T, withMRP bool) {
	t.Helper()
	fab := newResumeFabric(t)
	st := newMemSubscriptionStore()
	nw := newTestNet()
	ctrl := newFakeController(t, nw, fab)
	mrpWiring := func(br *Bridge) {
		if withMRP {
			br.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay))
		}
	}

	// --- run 1: subscribe, persist ---------------------------------------
	run1 := startResumeDevice(t, nw, st, func(br *Bridge, _ *operational.Manager) { mrpWiring(br) })
	ctrl.setBridge(run1.addr(t))
	subID := subscribeOverCASE(t, run1, ctrl)
	settle(t, "the subscription to be persisted", func() bool { return slices.Equal(st.ids(), []uint32{subID}) })

	// --- restart: the session closes with the bridge, the record stays ----
	run1.stop()
	if got := st.ids(); !slices.Equal(got, []uint32{subID}) {
		t.Fatalf("after Stop the store holds %v — a session close must not forget the subscription", got)
	}

	resolverCalls := make(chan [8]byte, 2)
	run2 := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
		mrpWiring(br)
		br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
		br.AttachOperationalResolver(staticResolver{addr: ctrl.addr, calls: resolverCalls})
	})
	ctrl.setBridge(run2.addr(t))
	if n := formerSubscriptionCount(run2.br); n != 1 {
		t.Fatalf("former subscriptions after Start = %d, want 1", n)
	}
	if got := st.ids(); len(got) != 0 {
		t.Fatalf("Start must begin the run's record from empty, store holds %v", got)
	}

	res := run2.br.ReestablishFormerSubscriptions(context.Background())
	if res.Former != 1 || !slices.Equal(res.Reestablished, []uint32{subID}) {
		t.Fatalf("ReestablishFormerSubscriptions = %+v, want subscription %#x back", res, subID)
	}
	if cfid := <-resolverCalls; cfid != fab.cfid {
		t.Fatalf("resolver asked for fabric %x", cfid)
	}

	// The handshake's last message, the responder's StatusReport, is
	// acknowledged.
	ctrl.awaitStatusAck(t)

	// The priming report arrived on the NEW session under the OLD id.
	priming := ctrl.nextReport(t, time.Second)
	if priming.subID != subID || priming.sessionID != datatype.SessionID(resumeCtrlSIDRun2) || priming.attrs == 0 {
		t.Fatalf("priming after restart = %+v, want id %#x on session %#x with data", priming, subID, resumeCtrlSIDRun2)
	}
	select {
	case id := <-ctrl.subResp:
		t.Fatalf("a re-established subscription must not send a SubscribeResponse (got %#x)", id)
	default:
	}
	if got, err := run2.subs.Get(subID); err != nil || got.CurrentSessionID() == 0 {
		t.Fatalf("subscription %#x not live in the new manager: %v", subID, err)
	}
	if got := st.ids(); !slices.Equal(got, []uint32{subID}) {
		t.Fatalf("re-established subscription not recorded again: store %v", got)
	}

	// Ongoing reports flow on the new session under the old id.
	run2.subs.OnAttributeChanged(accessControlACLPath())
	ongoing := ctrl.nextReport(t, 2*time.Second)
	if ongoing.subID != subID || ongoing.sessionID != datatype.SessionID(resumeCtrlSIDRun2) {
		t.Fatalf("ongoing report = %+v, want id %#x on the new session", ongoing, subID)
	}
}

// TestSubscriptionResumption_InvalidSubscriptionDropsTheRecord: a
// controller that no longer knows the subscription answers the priming
// report with InvalidSubscription; the subscription is not re-created and
// not recorded again (matter.js drops it).
func TestSubscriptionResumption_InvalidSubscriptionDropsTheRecord(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		run1 := startResumeDevice(t, nw, st, nil)
		ctrl.setBridge(run1.addr(t))
		subID := subscribeOverCASE(t, run1, ctrl)
		settle(t, "persist", func() bool { return len(st.ids()) == 1 })
		run1.stop()

		ctrl.mu.Lock()
		ctrl.answer = contract.StatusInvalidSubscription
		ctrl.mu.Unlock()
		run2 := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(run2.addr(t))
		res := run2.br.ReestablishFormerSubscriptions(context.Background())
		if len(res.Reestablished) != 0 {
			t.Fatalf("re-established %v despite InvalidSubscription", res.Reestablished)
		}
		if _, err := run2.subs.Get(subID); err == nil {
			t.Fatal("rejected subscription still live")
		}
		if got := st.ids(); len(got) != 0 {
			t.Fatalf("rejected subscription recorded again: %v", got)
		}
	})
}

// TestSubscriptionResumption_UnreachablePeerIsDropped: no initiator, no
// resolver — or a resolver that never answers — costs the peer its former
// subscriptions, within the 2 s budget, and nothing else.
func TestSubscriptionResumption_UnreachablePeerIsDropped(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		st := newMemSubscriptionStore()
		rec := subscription.PeerSubscription{
			SubscriptionID: 0x55, FabricIndex: 1, PeerNodeID: 0xC0,
			AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()},
			MinIntervalFloor:  1, MaxIntervalCeiling: 60, MaxInterval: 60, SendInterval: 48 * time.Second,
		}
		payload, err := subscription.MarshalPeerSubscription(rec)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.SaveServerSubscription(context.Background(), rec.SubscriptionID, 1, 0xC0, payload)

		nw := newTestNet()
		dev := startResumeDevice(t, nw, st, nil) // nothing to reach the peer with
		start := time.Now()
		res := dev.br.ReestablishFormerSubscriptions(context.Background())
		if res.Former != 1 || len(res.Reestablished) != 0 {
			t.Fatalf("result = %+v", res)
		}
		if elapsed := time.Since(start); elapsed > subscription.ReestablishTimeout+time.Second {
			t.Fatalf("giving up took %s", elapsed)
		}
		if again := dev.br.ReestablishFormerSubscriptions(context.Background()); again.Former != 0 {
			t.Fatal("the former set must be consumed by the first call")
		}
		if got := st.ids(); len(got) != 0 {
			t.Fatalf("an unreachable peer's subscription must not be recorded again: %v", got)
		}
	})
}

// TestSubscriptionResumption_PeerThatSubscribesIsSkipped: a peer that
// begins a normal subscribe while re-establishment runs is left alone
// (matter.js subscriptionEstablishmentStarted block-list). Two halves: a
// real SubscribeRequest lands the peer on the block list, and a blocked
// peer is never dialled.
func TestSubscriptionResumption_PeerThatSubscribesIsSkipped(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		dialled := make(chan struct{}, 1)
		dev := startResumeDevice(t, nw, st, func(br *Bridge, _ *operational.Manager) {
			br.AttachCaseInitiatorProvider(func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
				dialled <- struct{}{}
				return nil, errors.New("must not be reached")
			})
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(dev.addr(t))

		// Half 1: while a re-establishment is in flight, a normal subscribe
		// from the peer blocks it.
		block := &peerBlockList{peers: make(map[peerKey]struct{})}
		dev.br.resumption.mu.Lock()
		dev.br.resumption.block = block
		dev.br.resumption.mu.Unlock()
		_ = subscribeOverCASE(t, dev, ctrl)
		peer := peerKey{fabricIndex: resumeFabricIndex, nodeID: datatype.NodeID(resumeCtrlNode)}
		if !block.has(peer) {
			t.Fatal("a SubscribeRequest from the peer did not block its re-establishment")
		}

		// Half 2: a blocked peer is skipped without being dialled.
		recs := []subscription.PeerSubscription{{
			SubscriptionID: 0x77, FabricIndex: resumeFabricIndex, PeerNodeID: datatype.NodeID(resumeCtrlNode),
			AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}, MinIntervalFloor: 1, MaxIntervalCeiling: 60, MaxInterval: 60,
		}}
		if ids := dev.br.reestablishPeer(context.Background(), peer, recs, block); len(ids) != 0 {
			t.Fatalf("blocked peer re-established %v", ids)
		}
		select {
		case <-dialled:
			t.Fatal("a blocked peer was dialled")
		default:
		}
	})
}

// TestSubscriptionResumption_DisabledRecordsNothing: the
// persistenceEnabled=false switch.
func TestSubscriptionResumption_DisabledRecordsNothing(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		var socket func() *ownedSocket
		run1 := startResumeDevice(t, nw, st, func(br *Bridge, _ *operational.Manager) {
			br.SetSubscriptionPersistence(false)
			socket = useOwnedSocketOn(t, br, nw)
		})
		if subscriptionPersistenceEnabled(run1.br) {
			t.Fatal("switch did not take")
		}
		ctrl.setBridge(run1.addr(t))
		_ = subscribeOverCASE(t, run1, ctrl)
		// The bridge decides on the record after it sent the SubscribeResponse,
		// still in the request's handler: once the handler of every datagram
		// the bridge read has returned, the decision is made (before review
		// II, phase 5 a 50 ms sleep stood here, R2-P5-tassert-12).
		socket().waitHandled(t)
		if got := st.ids(); len(got) != 0 {
			t.Fatalf("persistence disabled, store holds %v", got)
		}
	})
}

// TestSubscriptionResumption_FabricRemovalForgetsRows: removing a fabric
// deletes its persisted subscriptions at once.
func TestSubscriptionResumption_FabricRemovalForgetsRows(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		run1 := startResumeDevice(t, nw, st, nil)
		ctrl.setBridge(run1.addr(t))
		_ = subscribeOverCASE(t, run1, ctrl)
		settle(t, "persist", func() bool { return len(st.ids()) == 1 })
		run1.br.EmitFabricRemoved(context.Background(), resumeFabricIndex)
		if got := st.ids(); len(got) != 0 {
			t.Fatalf("fabric removed, store still holds %v", got)
		}
	})
}

// TestSubscriptionResumption_PeerReplacingSubscriptionForgetsIt: a
// KeepSubscriptions=false subscribe from the same peer terminates the old
// subscription, which is forgotten; the new one is recorded.
func TestSubscriptionResumption_PeerReplacingSubscriptionForgetsIt(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		run1 := startResumeDevice(t, nw, st, nil)
		ctrl.setBridge(run1.addr(t))
		first := subscribeOverCASE(t, run1, ctrl)
		settle(t, "persist", func() bool { return slices.Equal(st.ids(), []uint32{first}) })

		ctrl.subscribe(im.SubscribeRequest{
			KeepSubscriptions:  false,
			MaxIntervalCeiling: 60,
			AttributeRequests:  []im.ConcreteAttributePath{accessControlACLPath()},
		})
		second := ctrl.nextReport(t, 3*time.Second).subID
		<-ctrl.subResp
		settle(t, "the replacement to be recorded alone", func() bool { return slices.Equal(st.ids(), []uint32{second}) })
		if second == first {
			t.Fatal("replacement reused the id")
		}
	})
}

// TestSubscriptionResumption_SilentPeerStopsThatPeersLoop: a priming
// report that goes unanswered is a transport failure, and the peer's
// remaining former subscriptions are not attempted (matter.js breaks the
// loop on TransientPeerCommunicationError / NoResponseTimeoutError).
func TestSubscriptionResumption_SilentPeerStopsThatPeersLoop(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		st := newMemSubscriptionStore()
		for _, id := range []uint32{0x101, 0x102} {
			rec := subscription.PeerSubscription{
				SubscriptionID: id, FabricIndex: resumeFabricIndex, PeerNodeID: datatype.NodeID(resumeCtrlNode),
				AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()},
				MinIntervalFloor:  1, MaxIntervalCeiling: 60, MaxInterval: 60, SendInterval: 48 * time.Second,
			}
			payload, err := subscription.MarshalPeerSubscription(rec)
			if err != nil {
				t.Fatal(err)
			}
			_ = st.SaveServerSubscription(context.Background(), id, resumeFabricIndex, datatype.NodeID(resumeCtrlNode), payload)
		}
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		ctrl.mu.Lock()
		ctrl.answer = silentAnswer
		ctrl.mu.Unlock()
		dev := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
			br.reports.setChunkTimeoutOverride(200 * time.Millisecond)
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(dev.addr(t))
		res := dev.br.ReestablishFormerSubscriptions(context.Background())
		if len(res.Reestablished) != 0 || res.Former != 2 {
			t.Fatalf("result = %+v", res)
		}
		_ = ctrl.nextReport(t, time.Second)
		quietFor(t, ctrl.reports, 300*time.Millisecond, "second priming report sent after the peer went silent")
		if dev.subs.Active() != 0 || len(st.ids()) != 0 {
			t.Fatalf("active=%d stored=%v, want nothing", dev.subs.Active(), st.ids())
		}
	})
}

// subscriptionPersistenceEnabled reports the switch
// [Bridge.SetSubscriptionPersistence] sets.
func subscriptionPersistenceEnabled(b *Bridge) bool {
	b.resumption.mu.Lock()
	defer b.resumption.mu.Unlock()
	return !b.resumption.disabled
}

// formerSubscriptionCount reports how many subscriptions of the previous
// run wait for [Bridge.ReestablishFormerSubscriptions].
func formerSubscriptionCount(b *Bridge) int {
	b.resumption.mu.Lock()
	defer b.resumption.mu.Unlock()
	return len(b.resumption.former)
}
