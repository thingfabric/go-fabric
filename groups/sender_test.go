// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// sent is one datagram a fakeTransport took.
type sent struct {
	group   net.IP
	port    int
	payload []byte
}

// fakeTransport records what a Sender sends.
type fakeTransport struct {
	mu   sync.Mutex
	out  []sent
	fail error
}

func (f *fakeTransport) SendMulticast(group net.IP, port int, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.out = append(f.out, sent{group: slices.Clone(group), port: port, payload: slices.Clone(payload)})
	return nil
}

func (f *fakeTransport) last(t *testing.T) sent {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.out) == 0 {
		t.Fatal("nothing sent")
	}
	return f.out[len(f.out)-1]
}

const (
	senderFabricID datatype.FabricID = 0x0FAB
	senderNodeID   datatype.NodeID   = 0x1B669
)

// The compressed fabric id of connectedhomeip's
// src/crypto/tests/TestChipCryptoPAL.cpp:2644 at 043d5633.
var senderCompressed = [8]byte{0x87, 0xE1, 0xB0, 0x04, 0xE2, 0x35, 0xA1, 0x30}

// senderSetup is a manager on fabric 1 (node id senderNodeID) with key set
// 417 mapped to group 257, a transport and a fixed clock.
func senderSetup(t *testing.T) (*Manager, *memStore, *fakeTransport) {
	t.Helper()
	st := newMemStore()
	st.mu.Lock()
	st.fabrics[1] = store.FabricRecord{FabricIndex: 1, FabricID: senderFabricID, NodeID: senderNodeID, CompressedID: senderCompressed}
	st.mu.Unlock()
	st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 417, EpochKey0: bytes.Repeat([]byte{0xD0}, 16), EpochStart0: 1})
	st.mapGroup(1, 257, 417)
	m, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.clock = clocktest.New(time.UnixMilli(1_700_000_000_000))
	m.counterRandom = fixedStart(0x0010_0000)
	tr := &fakeTransport{}
	m.SetTransport(tr)
	m.SetInteractionModelRevision(versiontest.IM())
	return m, st, tr
}

// TestSenderKeySelection pins the current-key rules of Groups.currentKeyForId
// and KeySets.currentKeyForId (Groups.ts:130-141, KeySets.ts:108-135) and what
// SessionManager.groupSessionForAddress fails on
// (SessionManager.ts:862-894).
func TestSenderKeySelection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.UnixMilli(1_700_000_000_000)
	nowUs := uint64(now.UnixMilli()) * 1000
	k := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

	m, st, _ := senderSetup(t)
	// Slot 1 starts in the future; of the started ones slot 2 is the last and
	// the newest.
	st.putKeySet(1, store.GroupKeySet{
		GroupKeySetID: 5, EpochKey0: k(1), EpochStart0: 10, EpochKey1: k(2), EpochStart1: nowUs + 1,
		EpochKey2: k(3), EpochStart2: nowUs,
	})
	st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 6, EpochKey0: k(4), EpochStart0: nowUs + 1000})
	st.mapGroup(1, 10, 5)
	st.mapGroup(1, 11, 6)
	st.mapGroup(1, 12, 99)
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	s, err := m.Sender(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := OperationalKey(k(3), senderCompressed)
	wantSID, _ := SessionID(want)
	if !bytes.Equal(s.key[:], want) || s.SessionID() != wantSID || s.KeySetID() != 5 || s.GroupID() != 10 || s.FabricIndex() != 1 || s.NodeID() != senderNodeID {
		t.Errorf("sender %+v, want slot 2 of key set 5", s)
	}
	// The start time counts once it is not after now (KeySets.ts:127).
	m.clock = clocktest.New(now.Add(time.Millisecond))
	if s, err := m.Sender(ctx, 1, 11); err != nil || s.KeySetID() != 6 {
		t.Errorf("a key starting now: %v", err)
	}
	m.clock = clocktest.New(now)
	if _, err := m.Sender(ctx, 1, 11); !errors.Is(err, ErrKeyNotStarted) {
		t.Errorf("a key starting in the future: %v, want ErrKeyNotStarted", err)
	}
	for name, gid := range map[string]uint16{"unmapped": 13, "mapped to an absent key set": 12} {
		if _, err := m.Sender(ctx, 1, datatype.GroupID(gid)); !errors.Is(err, ErrNoKey) {
			t.Errorf("%s: %v, want ErrNoKey", name, err)
		}
	}
	if _, err := m.Sender(ctx, 1, 0); !errors.Is(err, ErrInvalidGroupID) {
		t.Errorf("group 0: %v", err)
	}
	if _, err := m.Sender(ctx, 9, 257); !errors.Is(err, ErrNoFabric) {
		t.Errorf("unknown fabric: %v", err)
	}
	m.clock = clocktest.New(time.UnixMilli(-1))
	if _, err := m.Sender(ctx, 1, 257); !errors.Is(err, ErrKeyNotStarted) {
		t.Errorf("a clock before 1970: %v", err)
	}
	m.clock = clocktest.New(now)

	// Without a transport there is no interface (operationalInterface,
	// GroupSession.ts:194-198);
	// without a counter store nothing can be numbered.
	m.SetTransport(nil)
	if _, err := m.Sender(ctx, 1, 257); !errors.Is(err, ErrNoInterface) {
		t.Errorf("no transport: %v", err)
	}
	bare, _ := NewManager(struct{ Store }{st}, nil)
	bare.SetTransport(&fakeTransport{})
	if _, err := bare.Sender(ctx, 1, 257); !errors.Is(err, ErrNoCounterStore) {
		t.Errorf("no counter store: %v", err)
	}
}

// collidingEpochKeys finds two epoch keys whose operational keys under
// senderCompressed derive the same group session id.
func collidingEpochKeys(t *testing.T) (a, b []byte) {
	t.Helper()
	seen := map[uint16][]byte{}
	for i := range uint32(1 << 20) {
		ek := make([]byte, 16)
		ek[0], ek[1], ek[2], ek[3] = byte(i), byte(i>>8), byte(i>>16), 0xEE
		op, _ := OperationalKey(ek, senderCompressed)
		sid, _ := SessionID(op)
		if prev, ok := seen[uint16(sid)]; ok {
			return prev, ek
		}
		seen[uint16(sid)] = ek
	}
	t.Fatal("no session id collision found")
	return nil, nil
}

// TestSenderCacheIsKeyedByKey: two key sets whose keys hash to one session id
// get two sessions, as only an equal key finds a cached one
// (GroupSession.matches, GroupSession.ts:285-291; SessionManager.ts:875-882).
func TestSenderCacheIsKeyedByKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, _ := senderSetup(t)
	a, b := collidingEpochKeys(t)
	st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 20, EpochKey0: a, EpochStart0: 1})
	st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 21, EpochKey0: b, EpochStart0: 1})
	st.mapGroup(1, 30, 20)
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	sa, err := m.Sender(ctx, 1, 30)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := m.Sender(ctx, 1, 30); again != sa {
		t.Error("the same key did not reuse its session")
	}
	st.mapGroup(1, 30, 21)
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	sb, err := m.Sender(ctx, 1, 30)
	if err != nil {
		t.Fatal(err)
	}
	if sb == sa || sb.SessionID() != sa.SessionID() || bytes.Equal(sb.key[:], sa.key[:]) || sb.KeySetID() != 21 {
		t.Fatalf("colliding session id reused the other key's session: %p %p", sa, sb)
	}
	st.mapGroup(1, 30, 20)
	_ = m.Reload(ctx, 1)
	if back, err := m.Sender(ctx, 1, 30); err != nil || back == sa || back.key != sa.key {
		t.Errorf("returning to the first key: %v, want a new session of that key, its first one ended", err)
	}
}

// TestSenderDatagramMatchesMatterJS: with the fixture's counter and exchange
// id, the Sender's datagram is the one matter.js's GroupSession.encode
// produced (testdata/group-crypto-fixtures.json) — header, payload header
// and privacy included.
func TestSenderDatagramMatchesMatterJS(t *testing.T) {
	t.Parallel()
	var fixtures []cryptoFixture
	if err := json.Unmarshal(cryptoFixturesJSON, &fixtures); err != nil {
		t.Fatal(err)
	}
	var ran int
	for _, f := range fixtures {
		if !f.Privacy {
			continue // a Sender always sets the P flag (usePrivacy, GroupSession.ts:227-229)
		}
		ran++
		// The node id is read from the manager's fabric (Sender.liveNodeID).
		m := &Manager{fabrics: map[datatype.FabricIndex]*fabricGroups{1: {index: 1, nodeID: datatype.NodeID(mustUint(t, f.SourceNodeID))}}}
		s := &Sender{
			m: m, fabricIndex: 1, sessionID: f.GroupSessionID, groupID: f.GroupID,
			key: opKey(mustHex(t, f.OperationalKey)), privacyKey: mustHex(t, f.PrivacyKey),
		}
		plain := mustHex(t, f.Plaintext)
		// Plaintext = payload header (6 bytes: flags, opcode, exchange id,
		// protocol id) followed by the IM payload.
		ph, n, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.encode(f.Counter, f.ExchangeID, plain[n:], ph.ProtocolID, ph.Opcode)
		if err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(got) != f.Datagram {
			t.Errorf("%s:\nsender    %x\nmatter.js %s", f.Label, got, f.Datagram)
		}
	}
	if ran == 0 {
		t.Fatal("no privacy fixture")
	}
}

// TestSenderSendsTheGroupMessage: the datagram goes to the group's multicast
// address on port 5540 and decodes on the receive side as a group message
// from this node — P flag, counter of the node-global counter, a new
// initiator exchange per message, no acknowledgement requested
// (MessageExchange.ts:706, :752-796).
func TestSenderSendsTheGroupMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, tr := senderSetup(t)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Address().Equal(MulticastAddress(senderFabricID, 257)) {
		t.Errorf("address %s", s.Address())
	}
	// A receiver on the same fabric and keys.
	rx, _ := NewManager(st, nil)
	exchanges := make([]uint16, 0, 3)
	for i := range 3 {
		if err := s.Send(ctx, []byte{0x15, 0x18}, 0x0001, 0x08); err != nil {
			t.Fatal(err)
		}
		out := tr.last(t)
		if !out.group.Equal(s.Address()) || out.port != 5540 {
			t.Fatalf("sent to [%s]:%d", out.group, out.port)
		}
		if out.payload[3] != 0x81 || out.payload[0] != 0x06 {
			t.Fatalf("flags %#x / security flags %#x, want S|group and P|group", out.payload[0], out.payload[3])
		}
		msg, err := rx.Decode(ctx, out.payload)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Duplicate || msg.SourceNodeID != senderNodeID || msg.GroupID != 257 || msg.Header.SessionID != s.SessionID() ||
			!msg.Header.Privacy || msg.Header.MessageCounter != datatype.MessageCounter(0x0010_0001+uint32(i)) || msg.KeySetID != 417 {
			t.Fatalf("decoded %+v", msg)
		}
		ph, n, err := message.UnmarshalProtocolHeader(msg.Payload)
		if err != nil || !ph.Initiator || ph.NeedsAck || ph.HasAck || ph.ProtocolID != 1 || ph.Opcode != 8 || !bytes.Equal(msg.Payload[n:], []byte{0x15, 0x18}) {
			t.Fatalf("payload header %+v (%v)", ph, err)
		}
		exchanges = append(exchanges, uint16(ph.ExchangeID))
	}
	if exchanges[1] != exchanges[0]+1 || exchanges[2] != exchanges[1]+1 {
		t.Errorf("exchange ids %v do not count up", exchanges)
	}
	if v, _ := st.metaValue(GroupDataCounterKey); v != 0x0010_0000+1000 {
		t.Errorf("counter mark %d", v)
	}

	// A transport failure surfaces; a detached transport is no interface.
	tr.mu.Lock()
	tr.fail = errors.New("boom")
	tr.mu.Unlock()
	if err := s.Send(ctx, nil, 1, 8); err == nil || errors.Is(err, ErrNoInterface) {
		t.Errorf("transport failure: %v", err)
	}
	m.SetTransport(nil)
	if err := s.Send(ctx, nil, 1, 8); !errors.Is(err, ErrNoInterface) {
		t.Errorf("detached transport: %v", err)
	}
	// A failing counter persist fails the send.
	m.SetTransport(tr)
	st.mu.Lock()
	st.failMetaSet = errors.New("disk")
	st.mu.Unlock()
	m.counter.mu.Lock()
	m.counter.value = m.counter.reserved - 1
	m.counter.mu.Unlock()
	if err := s.Send(ctx, nil, 1, 8); err == nil {
		t.Error("a send past an unpersisted mark went out")
	}
	st.mu.Lock()
	st.failMetaSet = nil
	st.mu.Unlock()

	// The fabric's removal closes its sessions.
	m.ForgetFabric(1)
	if err := s.Send(ctx, nil, 1, 8); !errors.Is(err, ErrNoFabric) {
		t.Errorf("after the fabric left: %v", err)
	}
}

// TestNextExchangeIDWraps: ExchangeCounter wraps past 0xFFFF to 0
// (ExchangeManager.ts:803-817).
func TestNextExchangeIDWraps(t *testing.T) {
	t.Parallel()
	m, _ := NewManager(newMemStore(), nil)
	m.exchangeSeeded, m.exchangeID = true, 0xFFFE
	for _, want := range []uint16{0xFFFF, 0, 1} {
		if got, err := m.nextExchangeID(); err != nil || got != datatype.ExchangeID(want) {
			t.Fatalf("%#x (%v), want %#x", got, err, want)
		}
	}
}

// u8Fields is a one-field command payload.
type u8Fields uint8

func (v u8Fields) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(v))
	_ = enc.EndContainer()
}

type boolValue bool

func (v boolValue) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { enc.PutBool(tag, bool(v)) }

var (
	_ spec.Encodable = u8Fields(0)
	_ spec.Encodable = boolValue(false)
)

// decodeSent opens the last datagram and returns its IM payload and opcode.
func decodeSent(t *testing.T, rx *Manager, tr *fakeTransport) (payload []byte, opcode uint8) {
	t.Helper()
	msg, err := rx.Decode(context.Background(), tr.last(t).payload)
	if err != nil {
		t.Fatal(err)
	}
	ph, n, err := message.UnmarshalProtocolHeader(msg.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return msg.Payload[n:], ph.Opcode
}

// TestSenderInvokeAndWrite: a group invoke or write carries
// SuppressResponse, names no endpoint and is not timed; a path naming an
// endpoint, a timed request or an incomplete write path is refused
// (ClientGroupInteraction.ts:44-81).
func TestSenderInvokeAndWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, tr := senderSetup(t)
	rx, _ := NewManager(st, nil)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	read := func(_ im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
		if el.IsContainer {
			return spec.ReadContainer(dec, el)
		}
		return spec.Node{El: el}, nil
	}

	for _, fields := range []spec.Encodable{u8Fields(7), nil} {
		if err := s.Invoke(ctx, spec.CustomRequest{Cluster: 0x0006, Command: 0x02, Fields: fields}, RequestOptions{}); err != nil {
			t.Fatal(err)
		}
		payload, opcode := decodeSent(t, rx, tr)
		req, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(payload), read)
		if err != nil || opcode != im.OpcodeInvokeRequest {
			t.Fatalf("InvokeRequest: %v (opcode %#x)", err, opcode)
		}
		if !req.SuppressResponse || req.TimedRequest || len(req.Invokes) != 1 {
			t.Fatalf("InvokeRequest %+v", req)
		}
		p, wildcard := req.Invokes[0].Path.(im.WildcardCommandPath)
		if !wildcard || p.Cluster != 0x0006 || p.Command != 0x02 {
			t.Errorf("path %+v", p)
		}
	}
	for name, err := range map[string]error{
		"no request": s.Invoke(ctx, nil, RequestOptions{}),
		"timed":      s.Invoke(ctx, spec.CustomRequest{Cluster: 6, Command: 2}, RequestOptions{Timed: true}),
	} {
		if !errors.Is(err, ErrInvalidGroupOperation) {
			t.Errorf("invoke %s: %v", name, err)
		}
	}

	path := im.ConcreteAttributePath{Cluster: 0x0006, Attribute: 0x4003, HasCluster: true, HasAttribute: true}
	if err := s.Write(ctx, path, boolValue(true), RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	payload, opcode := decodeSent(t, rx, tr)
	w, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(payload), func(_ im.ConcreteAttributePath, el tlv.Element, _ *tlv.Decoder) (im.AttributeValue, error) {
		return im.AttributeValue{Value: el.Bool}, nil
	})
	if err != nil || opcode != im.OpcodeWriteRequest {
		t.Fatalf("WriteRequest: %v (opcode %#x)", err, opcode)
	}
	if !w.SuppressResponse || w.TimedRequest || len(w.Writes) != 1 || w.Writes[0].Path.HasEndpoint ||
		w.Writes[0].Path.Cluster != 6 || w.Writes[0].Path.Attribute != 0x4003 || w.Writes[0].Value.Value != true {
		t.Fatalf("WriteRequest %+v", w)
	}
	withEndpoint := path
	withEndpoint.Endpoint, withEndpoint.HasEndpoint = 1, true
	noAttr := path
	noAttr.HasAttribute = false
	noCluster := path
	noCluster.HasCluster = false
	for name, err := range map[string]error{
		"endpoint":   s.Write(ctx, withEndpoint, boolValue(true), RequestOptions{}),
		"attribute":  s.Write(ctx, noAttr, boolValue(true), RequestOptions{}),
		"cluster":    s.Write(ctx, noCluster, boolValue(true), RequestOptions{}),
		"timed":      s.Write(ctx, path, boolValue(true), RequestOptions{Timed: true}),
		"null value": s.Write(ctx, path, nil, RequestOptions{}),
	} {
		if !errors.Is(err, ErrInvalidGroupOperation) {
			t.Errorf("write %s: %v", name, err)
		}
	}
}

// TestSenderOmitFalseFlags: a group request keeps both flags — its
// SuppressResponse true, its TimedRequest false — unless OmitFalseFlags
// forces the false TimedRequest out; SuppressResponse stays (im.RequestFlagsForSending
// with group set, matter.js InteractionMessenger.ts:1647-1651 at 2fc8945be). It
// does so at every Matter version, one from whose revision on unicast requests
// leave the false flags out included: a group's receivers are not known.
// An own test, not a port: matter.js's group case (ClientGroupTest.ts:49)
// checks that the caller's request object is not mutated, which has no Go
// counterpart.
func TestSenderOmitFalseFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	topTags := func(payload []byte) map[uint32]bool {
		t.Helper()
		dec := tlv.NewDecoder(payload)
		if _, err := dec.Next(); err != nil {
			t.Fatal(err)
		}
		tags := map[uint32]bool{}
		for {
			el, err := dec.Next()
			if err != nil {
				t.Fatal(err)
			}
			if el.IsEndContainer {
				return tags
			}
			tags[el.Tag.Number] = true
			if el.IsContainer {
				if _, err := spec.ReadContainer(dec, el); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	path := im.ConcreteAttributePath{Cluster: 0x0006, Attribute: 0x4003, HasCluster: true, HasAttribute: true}
	for _, rev := range []datatype.InteractionModelRevision{versiontest.IM(), versiontest.PreviewInteractionModelRevision} {
		m, st, tr := senderSetup(t)
		m.SetInteractionModelRevision(rev)
		rx, _ := NewManager(st, nil)
		s, err := m.Sender(ctx, 1, 257)
		if err != nil {
			t.Fatal(err)
		}
		for _, omit := range []bool{false, true} {
			if err := s.Invoke(ctx, spec.CustomRequest{Cluster: 0x0006, Command: 0x02}, RequestOptions{OmitFalseFlags: omit}); err != nil {
				t.Fatal(err)
			}
			payload, _ := decodeSent(t, rx, tr)
			if tags := topTags(payload); !tags[0] || tags[1] == omit {
				t.Errorf("revision %d, invoke, omit %v: fields %v, want SuppressResponse and TimedRequest %v", rev, omit, tags, !omit)
			}
			if err := s.Write(ctx, path, boolValue(true), RequestOptions{OmitFalseFlags: omit}); err != nil {
				t.Fatal(err)
			}
			payload, _ = decodeSent(t, rx, tr)
			if tags := topTags(payload); !tags[0] || tags[1] == omit {
				t.Errorf("revision %d, write, omit %v: fields %v, want SuppressResponse and TimedRequest %v", rev, omit, tags, !omit)
			}
		}
	}
}

// TestSenderWithoutARevisionSendsNothing: a manager nobody told its Matter
// version's revision refuses a group request rather than state one.
func TestSenderWithoutARevisionSendsNothing(t *testing.T) {
	t.Parallel()
	m, _, tr := senderSetup(t)
	m.SetInteractionModelRevision(0)
	s, err := m.Sender(context.Background(), 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Invoke(context.Background(), spec.CustomRequest{Cluster: 0x0006, Command: 0x02}, RequestOptions{}); !errors.Is(err, im.ErrNoRevision) {
		t.Errorf("invoke: %v, want im.ErrNoRevision", err)
	}
	if len(tr.out) != 0 {
		t.Errorf("%d datagrams sent, want none", len(tr.out))
	}
}

// TestSenderEndsWithItsKey: a kept sender ends when the group no longer has
// its key — the key set removed or written without it, the group unmapped or
// mapped to another key set — and stays ended when the key comes back. A new
// sender has the group's key of now. The next epoch starting, another epoch
// key written beside it, or another group's change leaves it.
func TestSenderEndsWithItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }
	const set, group = 417, 257
	original := store.GroupKeySet{GroupKeySetID: set, EpochKey0: k(0xD0), EpochStart0: 1}
	for name, tc := range map[string]struct {
		change func(m *Manager, st *memStore)
		ends   bool
		none   bool // the group has no key afterwards
	}{
		"key set removed": {ends: true, none: true, change: func(_ *Manager, st *memStore) {
			st.mu.Lock()
			defer st.mu.Unlock()
			st.sets[1] = nil
		}},
		"key set replaced": {ends: true, change: func(_ *Manager, st *memStore) {
			st.putKeySet(1, store.GroupKeySet{GroupKeySetID: set, EpochKey0: k(1), EpochStart0: 1})
		}},
		"unmapped": {ends: true, none: true, change: func(_ *Manager, st *memStore) {
			st.mu.Lock()
			defer st.mu.Unlock()
			st.maps[1] = nil
		}},
		"mapped to another key set": {ends: true, change: func(_ *Manager, st *memStore) {
			st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 5, EpochKey0: k(1), EpochStart0: 1})
			st.mapGroup(1, group, 5)
		}},
		"next epoch key beside it": {change: func(_ *Manager, st *memStore) {
			ks := original
			ks.EpochKey1, ks.EpochStart1 = k(1), 2
			st.putKeySet(1, ks)
		}},
		"another group's key set": {change: func(_ *Manager, st *memStore) {
			st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 5, EpochKey0: k(1), EpochStart0: 1})
			st.mapGroup(1, 2, 5)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, st, tr := senderSetup(t)
			s, err := m.Sender(ctx, 1, group)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(m, st)
			if err := m.Reload(ctx, 1); err != nil {
				t.Fatal(err)
			}
			err = s.Send(ctx, nil, 1, 8)
			if !tc.ends {
				if err != nil {
					t.Errorf("Send after the change: %v, want the sender to go on", err)
				}
				return
			}
			if !errors.Is(err, ErrSenderEnded) || len(tr.out) != 0 {
				t.Fatalf("Send after the change: %v with %d datagrams, want ErrSenderEnded and none", err, len(tr.out))
			}
			next, err := m.Sender(ctx, 1, group)
			switch {
			case tc.none:
				if !errors.Is(err, ErrNoKey) {
					t.Errorf("a new sender: %v, want ErrNoKey", err)
				}
			case err != nil || next == s || bytes.Equal(next.key[:], s.key[:]):
				t.Errorf("a new sender: %v, %p after %p; want one with the new key", err, next, s)
			}
			st.putKeySet(1, original)
			st.mapGroup(1, group, set)
			if err := m.Reload(ctx, 1); err != nil {
				t.Fatal(err)
			}
			if err := s.Send(ctx, nil, 1, 8); !errors.Is(err, ErrSenderEnded) {
				t.Errorf("Send once the key is back: %v, want ErrSenderEnded", err)
			}
			if back, err := m.Sender(ctx, 1, group); err != nil || back == s || back.Send(ctx, nil, 1, 8) != nil {
				t.Errorf("a new sender with the key back: %v", err)
			}
		})
	}
}

// revokedTransport counts the datagrams that leave after revoked was set.
type revokedTransport struct {
	revoked, sent, late atomic.Int64
}

func (f *revokedTransport) SendMulticast(net.IP, int, []byte) error {
	f.sent.Add(1)
	runtime.Gosched() // a removal that does not wait for the send passes here
	f.late.Add(f.revoked.Load())
	return nil
}

// TestSenderEndsBesideSends: senders are asked for and used while the key
// set is removed. Once the removal returned, no datagram leaves, from a
// sender kept before it or from one asked for while it ran.
func TestSenderEndsBesideSends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for range 50 {
		m, st, _ := senderSetup(t)
		tr := &revokedTransport{}
		m.SetTransport(tr)
		var (
			wg      sync.WaitGroup
			started = make(chan struct{}, 4)
			stop    = make(chan struct{})
		)
		for i := range 4 {
			wg.Go(func() {
				kept, err := m.Sender(ctx, 1, 257)
				if err != nil {
					t.Error(err)
				}
				started <- struct{}{}
				for last := false; !last; {
					// Read before the pass, so that each sender makes a
					// whole one after the removal.
					select {
					case <-stop:
						last = true
					default:
					}
					s := kept
					if i%2 == 1 {
						if s, err = m.Sender(ctx, 1, 257); err != nil {
							if !errors.Is(err, ErrNoKey) {
								t.Error(err)
							}
							s = kept
						}
					}
					if err := s.Send(ctx, nil, 1, 8); err != nil && !errors.Is(err, ErrSenderEnded) {
						t.Error(err)
					}
				}
			})
		}
		for range 4 {
			<-started
		}
		st.mu.Lock()
		st.sets[1] = nil
		st.mu.Unlock()
		if err := m.Reload(ctx, 1); err != nil {
			t.Fatal(err)
		}
		tr.revoked.Store(1)
		close(stop)
		wg.Wait()
		if n := tr.late.Load(); n != 0 {
			t.Fatalf("%d of %d datagrams left after the key set was removed", n, tr.sent.Load())
		}
	}
}

// TestSenderOfAKeyRemovedMeanwhile: the key set is removed between the
// read of a new sender's key and its session. The sender returned has a key
// the group has.
func TestSenderOfAKeyRemovedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, _ := senderSetup(t)
	fresh := bytes.Repeat([]byte{1}, 16)
	var once sync.Once
	m.counterRandom = func() (uint32, error) { // the counter is created between the two
		once.Do(func() {
			st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 417, EpochKey0: fresh, EpochStart0: 1})
			if err := m.Reload(ctx, 1); err != nil {
				t.Error(err)
			}
		})
		return 1, nil
	}
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := OperationalKey(fresh, senderCompressed); !bytes.Equal(s.key[:], want) {
		t.Error("the sender has the removed key")
	}
}

// TestSenderEndsWithItsAddress: a sender ends when the group's policy moves the
// group to another multicast address — the properties written, removed, or gone
// with the group's last endpoint — and a new one sends to the address of now.
// Properties that leave the address leave the sender.
func TestSenderEndsWithItsAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const group = 257
	policy := func(p groupcastdef.MulticastAddrPolicyEnum) func(*testing.T, *Manager) {
		return func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.UpdateGroupProperties(ctx, 1, group, func(g *GroupProperties) { g.McastAddrPolicy = p }); err != nil {
				t.Fatal(err)
			}
		}
	}
	iana, perGroup := policy(groupcastdef.MulticastAddrPolicyIanaAddr), policy(groupcastdef.MulticastAddrPolicyPerGroup)
	own := MulticastAddress(senderFabricID, group)
	for name, tc := range map[string]struct {
		before, change func(*testing.T, *Manager)
		address        net.IP // afterwards
		stays          bool
	}{
		"to the shared address": {change: iana, address: IANAGroupcastAddress},
		"to its own address":    {before: iana, change: perGroup, address: own},
		"properties removed": {before: iana, address: own, change: func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.RemoveGroupProperties(ctx, 1, group); err != nil {
				t.Fatal(err)
			}
		}},
		"last endpoint removed": {address: own, before: func(t *testing.T, m *Manager) {
			t.Helper()
			iana(t, m)
			if err := m.AddEndpointForGroup(ctx, 1, group, 1, nil); err != nil {
				t.Fatal(err)
			}
		}, change: func(t *testing.T, m *Manager) {
			t.Helper()
			if _, err := m.RemoveEndpoint(ctx, 1, 1, group, false); err != nil {
				t.Fatal(err)
			}
		}},
		"the policy it had": {change: perGroup, address: own, stays: true},
		"another group's": {address: own, stays: true, change: func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.UpdateGroupProperties(ctx, 1, 2, func(g *GroupProperties) { g.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr }); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _, tr := senderSetup(t)
			if tc.before != nil {
				tc.before(t, m)
			}
			s, err := m.Sender(ctx, 1, group)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(t, m)
			if err := s.Send(ctx, nil, 1, 8); tc.stays != (err == nil) || err != nil && !errors.Is(err, ErrSenderEnded) {
				t.Errorf("Send after the change: %v, want the sender to go on: %v", err, tc.stays)
			}
			next, err := m.Sender(ctx, 1, group)
			if err != nil {
				t.Fatal(err)
			}
			if err := next.Send(ctx, nil, 1, 8); err != nil {
				t.Fatal(err)
			}
			if got := tr.last(t).group; !got.Equal(tc.address) {
				t.Errorf("a new sender sends to %s, want %s", got, tc.address)
			}
		})
	}
}

// TestSenderOfAnAddressChangedMeanwhile: the policy moves the group between the
// read of a new sender's address and its session. The sender returned has the
// address of now.
func TestSenderOfAnAddressChangedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _ := senderSetup(t)
	var once sync.Once
	m.counterRandom = func() (uint32, error) { // the counter is created between the two
		once.Do(func() {
			if err := m.UpdateGroupProperties(ctx, 1, 257, func(g *GroupProperties) { g.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr }); err != nil {
				t.Error(err)
			}
		})
		return 1, nil
	}
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Address().Equal(IANAGroupcastAddress) {
		t.Errorf("the sender sends to %s, want %s", s.Address(), IANAGroupcastAddress)
	}
}
