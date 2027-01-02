// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Apache-2.0.

package bridge

// A CASE-equivalent harness for over-the-wire tests: a bridge whose root
// carries real cluster servers backed by a real SQLite store, one installed
// fabric, and a secure session that resolves to that fabric's controller.
// Requests are sealed by the controller half of the session, pushed through
// [Bridge.dispatch] — the production receive pipeline — and the reply is
// read off a peer socket on the bridge's in-memory network and opened by the controller half again. No
// cluster method is called directly: everything a test observes crossed the
// wire codec in both directions.

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// harnessControllerNodeID is the operational node id of the controller the
// harness session authenticates.
const harnessControllerNodeID datatype.NodeID = 0x0000_0000_0001_B669

// harnessLocalSessionID is the bridge-local id of the harness session.
const harnessLocalSessionID datatype.SessionID = 0x0042

// openHarnessStore opens a file-backed SQLite store with the module schema
// applied and foreign keys enforced on every pooled connection, so the
// cascades the production store relies on run here too.
func openHarnessStore(tb testing.TB) *store.Store {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "matter.db")
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		tb.Fatalf("open store db: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(context.Background(), db, nil); err != nil {
		tb.Fatalf("apply schema: %v", err)
	}
	return store.New(db)
}

// addHarnessFabric installs one fabric row (plus its IPK key set 0, as
// AddNOC does) and returns its index.
func addHarnessFabric(tb testing.TB, st *store.Store, fabricID datatype.FabricID, compressed [8]byte) datatype.FabricIndex {
	tb.Helper()
	ctx := context.Background()
	root := make([]byte, 65)
	root[0] = 0x04
	for i := 1; i < len(root); i++ {
		root[i] = byte(i) ^ byte(fabricID)
	}
	idx, err := st.AddFabric(ctx, store.FabricRecord{
		FabricID: fabricID, NodeID: 0x0000_0000_0000_0B0B, RootPublicKey: root,
		VendorID: 0xFFF1, CompressedID: compressed,
	})
	if err != nil {
		tb.Fatalf("AddFabric: %v", err)
	}
	if err := st.UpsertGroupKeySet(ctx, store.GroupKeySet{
		FabricIndex: idx, GroupKeySetID: 0, EpochKey0: make([]byte, 16),
	}); err != nil {
		tb.Fatalf("install IPK key set: %v", err)
	}
	return idx
}

// harnessLookup is a CASE session lookup: one secure session bound to one
// fabric and one controller subject.
type harnessLookup struct {
	*OperationalSessionLookup // nil: knows no session

	mu      sync.Mutex
	session *channel.Session
	fabric  datatype.FabricIndex
	subject datatype.NodeID
	// pase makes the session a PASE session (see [secureHarness.asPASE]).
	pase bool
}

func (h *harnessLookup) Lookup(id datatype.SessionID) (*channel.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id != harnessLocalSessionID || h.session == nil {
		return nil, false
	}
	return h.session, true
}

func (h *harnessLookup) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	if id != harnessLocalSessionID {
		return SessionDescriptor{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d := SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: h.fabric, PeerNodeID: h.subject}
	if h.pase {
		d.AuthMode = datatype.AuthModePASE
	}
	if h.session != nil {
		d.LocalNodeID = h.session.LocalNodeID()
	}
	return d, true
}

// secureHarness is a started bridge plus the controller half of a CASE
// session into it.
type secureHarness struct {
	t      *testing.T
	bridge *Bridge
	store  *store.Store
	fabric datatype.FabricIndex
	peer   *channel.Session
	conn   *memnet.Conn
	// net is the bridge's network, where further peers open.
	net    *memnet.Network
	lookup *harnessLookup

	mu         sync.Mutex
	exchangeID datatype.ExchangeID
}

// harnessFabricID / harnessCompressedID identify the harness fabric; the
// second is the compressed fabric id of connectedhomeip's
// src/crypto/tests/TestChipCryptoPAL.cpp:2644 at 043d5633.
const harnessFabricID datatype.FabricID = 0x0000_0000_0000_0FAB

var harnessCompressedID = [8]byte{0x87, 0xE1, 0xB0, 0x04, 0xE2, 0x35, 0xA1, 0x30}

// newSecureHarness starts a bridge with root clusters built by roots (given
// the store and the installed fabric index), wires the store as the ACL
// lister and installs the CASE session.
func newSecureHarness(t *testing.T, snap Snapshotter, roots func(st *store.Store, fabric datatype.FabricIndex) []contract.ClusterServer) *secureHarness {
	t.Helper()
	return newSecureHarnessWith(t, func(st *store.Store, fabric datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
		var servers []contract.ClusterServer
		if roots != nil {
			servers = roots(st, fabric)
		}
		return snap, servers
	})
}

// newSecureHarnessWith is newSecureHarness for a setup that needs the
// store before it can build its topology (a group state, say).
func newSecureHarnessWith(t *testing.T, setup func(st *store.Store, fabric datatype.FabricIndex) (Snapshotter, []contract.ClusterServer)) *secureHarness {
	t.Helper()
	st := openHarnessStore(t)
	fabric := addHarnessFabric(t, st, harnessFabricID, harnessCompressedID)

	snap, roots := setup(st, fabric)
	if snap == nil {
		snap = wbEmptySnapshotter
	}
	b, n := newStartedBridgeWithSnapshotterNet(t, snap)
	b.AttachACLLister(core.StoredACL{Store: st})
	if roots != nil {
		mustAttachRoot(t, b, roots)
	}
	if err := b.Reassemble(context.Background()); err != nil {
		t.Fatalf("Reassemble: %v", err)
	}

	encKey := make([]byte, 16) // bridge → controller
	decKey := make([]byte, 16) // controller → bridge
	for i := range encKey {
		encKey[i] = byte(0x40 + i)
		decKey[i] = byte(0x80 + i)
	}
	bridgeSess, err := channel.New(channel.Config{
		EncryptKey: encKey, DecryptKey: decKey,
		LocalNodeID: 0x0B0B, PeerNodeID: harnessControllerNodeID,
		PeerSessionID: 0x0777, InitialCounter: 1000,
	})
	if err != nil {
		t.Fatalf("channel.New (bridge): %v", err)
	}
	peerSess, err := channel.New(channel.Config{
		EncryptKey: decKey, DecryptKey: encKey,
		LocalNodeID: harnessControllerNodeID, PeerNodeID: 0x0B0B,
		InitialCounter: 5000,
	})
	if err != nil {
		t.Fatalf("channel.New (controller): %v", err)
	}
	lookup := &harnessLookup{session: bridgeSess, fabric: fabric, subject: harnessControllerNodeID}
	b.AttachSessionLookup(lookup)

	conn := memPeer(t, n)
	return &secureHarness{t: t, bridge: b, store: st, fabric: fabric, peer: peerSess, conn: conn, net: n, lookup: lookup, exchangeID: 0x100}
}

// asPASE turns the harness session into a PASE session that has no fabric
// yet — a second commissioner's, opened while the harness fabric already
// exists: no subject, FabricIndex 0.
func (h *secureHarness) asPASE() {
	h.lookup.mu.Lock()
	defer h.lookup.mu.Unlock()
	h.lookup.pase, h.lookup.fabric, h.lookup.subject = true, 0, 0
}

// allowAll installs a wildcard CASE Administer entry for the harness fabric.
func (h *secureHarness) allowAll() {
	h.t.Helper()
	if err := h.store.ReplaceACL(context.Background(), h.fabric, []store.ACLEntry{{
		FabricIndex: h.fabric, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{uint64(harnessControllerNodeID)},
	}}); err != nil {
		h.t.Fatalf("ReplaceACL: %v", err)
	}
}

// exchange seals one IM request on a fresh exchange, dispatches it and
// returns the reply opcode and payload. ok=false means nothing came back.
func (h *secureHarness) exchange(opcode uint8, payload []byte) (replyOpcode uint8, replyPayload []byte, ok bool) {
	h.t.Helper()
	h.mu.Lock()
	h.exchangeID++
	xid := h.exchangeID
	h.mu.Unlock()
	return h.exchangeOn(xid, opcode, payload)
}

// exchangeOn is [secureHarness.exchange] on exchange xid, so a test sends
// the further messages of one exchange (the chunks of a chunked write).
func (h *secureHarness) exchangeOn(xid datatype.ExchangeID, opcode uint8, payload []byte) (replyOpcode uint8, replyPayload []byte, ok bool) {
	h.t.Helper()
	src, _ := h.conn.LocalAddr().(*net.UDPAddr)
	if err := h.bridge.dispatch(context.Background(), h.sealOn(xid, opcode, payload), routeOf(src)); err != nil {
		h.t.Fatalf("dispatch: %v", err)
	}
	return h.replyOn(xid)
}

// sealOn is the datagram of one IM request of the controller on exchange xid.
func (h *secureHarness) sealOn(xid datatype.ExchangeID, opcode uint8, payload []byte) []byte {
	h.t.Helper()
	proto := message.ProtocolHeader{
		Initiator: true, NeedsAck: true, Opcode: opcode,
		ExchangeID: xid, ProtocolID: im.InteractionModelProtocolID,
	}
	plain := append(headerBytes(proto), payload...)
	hdr := message.Header{SessionID: harnessLocalSessionID}
	sealed, err := h.peer.Encrypt(&hdr, plain)
	if err != nil {
		h.t.Fatalf("controller Encrypt: %v", err)
	}
	return append(headerBytes(hdr), sealed...)
}

// replyOn is the bridge's next IM message on exchange xid; ok=false means
// nothing came back.
func (h *secureHarness) replyOn(xid datatype.ExchangeID) (replyOpcode uint8, replyPayload []byte, ok bool) {
	h.t.Helper()
	buf := make([]byte, 4096)
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = h.conn.SetReadDeadline(deadline)
		n, src, err := h.conn.ReadFromUDP(buf)
		if err != nil {
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				return 0, nil, false
			}
			h.t.Fatalf("ReadFromUDP: %v", err)
		}
		rhdr, hdrLen, err := message.UnmarshalHeader(buf[:n])
		if err != nil {
			h.t.Fatalf("reply header: %v", err)
		}
		body, _, err := h.peer.Decrypt(&rhdr, append([]byte(nil), buf[hdrLen:n]...))
		if err != nil {
			h.t.Fatalf("controller Decrypt: %v (%s)", err, strayDatagram(h.conn, src, h.bridge.LocalAddr(), buf[:n]))
		}
		rproto, protoLen, err := message.UnmarshalProtocolHeader(body)
		if err != nil {
			h.t.Fatalf("reply protocol header: %v", err)
		}
		if rproto.ExchangeID != xid || rproto.ProtocolID != im.InteractionModelProtocolID {
			continue // a standalone ack, or another exchange's datagram
		}
		return rproto.Opcode, body[protoLen:], true
	}
}

// invoke sends a single-command InvokeRequest and returns the decoded reply.
func (h *secureHarness) invoke(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, command datatype.CommandID, fields func(enc *tlv.Encoder)) tlvNode {
	h.t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), false) // SuppressResponse
	enc.PutBool(tlv.ContextTag(1), false) // TimedRequest
	enc.StartArray(tlv.ContextTag(2))
	enc.StartStruct(tlv.AnonymousTag())
	im.ConcreteCommandPath{Endpoint: endpoint, Cluster: cluster, Command: command}.MarshalTLV(enc, tlv.ContextTag(0))
	enc.StartStruct(tlv.ContextTag(1))
	if fields != nil {
		fields(enc)
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	enc.PutUint(tlv.ContextTag(0xFF), 12)
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		h.t.Fatalf("encode InvokeRequest: %v", err)
	}
	op, payload, ok := h.exchange(im.OpcodeInvokeRequest, body)
	if !ok {
		h.t.Fatal("no reply to InvokeRequest")
	}
	if op != im.OpcodeInvokeResponse {
		h.t.Fatalf("reply opcode = 0x%02X, want InvokeResponse", op)
	}
	return decodeTLVTree(h.t, payload)
}

// invokeResult splits a single-entry InvokeResponse into either its
// CommandDataIB (command id + fields) or its CommandStatusIB status.
func invokeResult(t *testing.T, resp tlvNode) (command datatype.CommandID, fields tlvNode, status contract.Status, isStatus bool) {
	t.Helper()
	ib := resp.mustChild(t, 1).Children
	if len(ib) != 1 {
		t.Fatalf("InvokeResponses has %d entries, want 1", len(ib))
	}
	entry := ib[0]
	if data, ok := entry.child(0); ok {
		path := data.mustChild(t, 0)
		return datatype.CommandID(path.mustChild(t, 2).El.Uint), data.mustChild(t, 1), 0, false
	}
	st := entry.mustChild(t, 1)
	return 0, tlvNode{}, contract.Status(st.mustChild(t, 1).mustChild(t, 0).El.Uint), true
}

// tlvNode is a decoded TLV element and, for a container, its children.
type tlvNode struct {
	El       tlv.Element
	Children []tlvNode
}

// child returns the direct child carrying context tag n.
func (n tlvNode) child(tag uint64) (tlvNode, bool) {
	for _, c := range n.Children {
		if c.El.Tag.Kind == tlv.TagKindContext && uint64(c.El.Tag.Number) == tag {
			return c, true
		}
	}
	return tlvNode{}, false
}

func (n tlvNode) mustChild(t *testing.T, tag uint64) tlvNode {
	t.Helper()
	c, ok := n.child(tag)
	if !ok {
		t.Fatalf("TLV element has no context tag %d", tag)
	}
	return c
}

// decodeTLVTree decodes one top-level TLV element into a tree.
func decodeTLVTree(t *testing.T, raw []byte) tlvNode {
	t.Helper()
	dec := tlv.NewDecoder(raw)
	el, err := dec.Next()
	if err != nil {
		t.Fatalf("decode TLV: %v", err)
	}
	return decodeTLVNode(t, dec, el)
}

func decodeTLVNode(t *testing.T, dec *tlv.Decoder, el tlv.Element) tlvNode {
	t.Helper()
	n := tlvNode{El: el}
	if !el.IsContainer {
		return n
	}
	for {
		c, err := dec.Next()
		if err != nil {
			t.Fatalf("decode TLV: %v", err)
		}
		if c.IsEndContainer {
			return n
		}
		n.Children = append(n.Children, decodeTLVNode(t, dec, c))
	}
}
