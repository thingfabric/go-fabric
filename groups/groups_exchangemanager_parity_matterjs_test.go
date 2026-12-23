// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package groups

// A port of matter.js packages/protocol/test/protocol/ExchangeManagerTest.ts
// at effbe2151, describe "inbound group messages": the cases whose subject
// is the decode of a group datagram (matter.js SessionManager
// .groupSessionFromPacket and GroupSession.decode). The subject here is
// [Manager.Decode] and the report [DecodeError.Event] the bridge hands to
// Groupcast testing (bridge/group_messaging.go dispatchGroupMessage). The
// fixture is groupReceiver (ExchangeManagerTest.ts:224-293): fabric 1,
// key set 1 with epoch key 000102…0f, group 2 mapped to key set 1 — the
// same as secureSessionGroupFabric.

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/message"
)

var emSourceIP = net.ParseIP("fd00::1")

// emOpKey is the current operational key of key set 1 and its session id.
func emOpKey(t *testing.T, st *memStore) ([]byte, datatype.SessionID) {
	t.Helper()
	st.mu.Lock()
	compressed := st.fabrics[1].CompressedID
	st.mu.Unlock()
	op, err := OperationalKey(mustHex(t, "000102030405060708090a0b0c0d0e0f"), compressed)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := SessionID(op)
	if err != nil {
		t.Fatal(err)
	}
	return op, sid
}

// emCheckIn is checkInDatagram (ExchangeManagerTest.ts:295-302): a privacy
// group datagram to group 2 under key set 1 carrying proto.
func emCheckIn(t *testing.T, st *memStore, source uint64, counter datatype.MessageCounter, proto message.ProtocolHeader) []byte {
	t.Helper()
	op, sid := emOpKey(t, st)
	return sealGroup(t, op, datatype.GroupID(sid), 2, source, counter, true, headerBytes(proto))
}

// emPlainHeader is groupHeaderWith (group-datagrams.ts:168-193 at
// effbe2151) without its tweaks: a plain group header for sessionID,
// counter 0x3000, source node 5, group 2, followed by payload unencrypted.
func emPlainHeader(sessionID datatype.SessionID, payload []byte) []byte {
	hdr := headerBytes(message.Header{
		SessionID: sessionID, MessageCounter: 0x3000,
		HasSourceNodeID: true, SourceNodeID: 5,
		DestSize: message.DestGroup, DestGroupID: 2,
		SessionType: message.SessionGroup,
	})
	return append(hdr, payload...)
}

// emWantReport asserts err is a rejection whose Event reports result for
// fabric 1.
func emWantReport(t *testing.T, err error, result groupcastdef.GroupcastTestResultEnum) {
	t.Helper()
	var rejected *DecodeError
	if !errors.As(err, &rejected) {
		t.Fatalf("Decode err = %v, want a *DecodeError", err)
	}
	if got := rejected.Event(emSourceIP).ResultFor(1); got != result {
		t.Fatalf("result for fabric 1 = %d, want %d (rejection %+v)", got, result, rejected)
	}
}

func emWindows(m *Manager) int {
	m.receptionMu.Lock()
	defer m.receptionMu.Unlock()
	n := 0
	for _, perKey := range m.reception {
		n += len(perKey.windows)
	}
	return n
}

func TestExchangeManagerInboundGroupMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	checkIn := message.ProtocolHeader{Initiator: true, Opcode: 0x50, ExchangeID: 0x1234, ProtocolID: 0x0000}

	t.Run("fails every copy of a message whose key set GroupKeyMap maps only to another group", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		secureSessionKeyMap(t, m, st, 1, [2]uint16{3, 1})
		datagram := emCheckIn(t, st, 1, 0x2000, checkIn)
		for range 3 {
			r := secureSessionRejection(t, m, datagram)
			if !slices.Equal(r.CandidateFabrics, []datatype.FabricIndex{1}) {
				t.Fatalf("candidates %v, want [1]", r.CandidateFabrics)
			}
			if got := r.Event(emSourceIP).ResultFor(1); got != groupcastdef.GroupcastTestResultFailedAuth {
				t.Fatalf("result %d, want FailedAuth (never MessageReplay)", got)
			}
		}
		if n := emWindows(m); n != 0 {
			t.Fatalf("%d reception windows, want none: the counter was never committed", n)
		}
	})

	t.Run("fails every copy of a message whose authenticated payload does not parse", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		op, sid := emOpKey(t, st)
		// Flags 0x00, opcode, exchange id: three bytes, no protocol id.
		datagram := sealGroup(t, op, datatype.GroupID(sid), 2, 1, 0x2000, true, []byte{0x00, 0x50, 0x01})
		for range 3 {
			_, err := m.Decode(ctx, datagram)
			emWantReport(t, err, groupcastdef.GroupcastTestResultFailedAuth)
		}
		if n := emWindows(m); n != 0 {
			t.Fatalf("%d reception windows, want none", n)
		}
	})

	t.Run("drops a message without a mapped key set and logs nothing above debug", func(t *testing.T) {
		t.Parallel()
		// Decode level: the log line is the bridge's Debug
		// matter.rx.group.drop (bridge/group_messaging.go:174).
		m, st, _ := secureSessionGroupFabric(t)
		secureSessionUnmap(t, m, st)
		datagram := emCheckIn(t, st, 1, 0x2000, checkIn)
		for range 2 {
			msg, err := m.Decode(ctx, datagram)
			if msg != nil || !errors.Is(err, ErrNoKey) {
				t.Fatalf("Decode = %+v, %v; want ErrNoKey", msg, err)
			}
			emWantReport(t, err, groupcastdef.GroupcastTestResultNoAvailableKey)
		}
	})

	t.Run("keeps replay state per source node", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		dup := make([]bool, 0, 3)
		sources := make([]datatype.NodeID, 0, 3)
		for _, src := range []uint64{0x10, 0x11, 0x10} {
			msg, err := m.Decode(ctx, emCheckIn(t, st, src, 0x2000, checkIn))
			if err != nil {
				t.Fatal(err)
			}
			dup = append(dup, msg.Duplicate)
			sources = append(sources, msg.SourceNodeID)
		}
		if !slices.Equal(dup, []bool{false, false, true}) || !slices.Equal(sources, []datatype.NodeID{0x10, 0x11, 0x10}) {
			t.Fatalf("duplicates %v of sources %v, want only the third a replay", dup, sources)
		}
	})

	// ExchangeManagerTest.ts:451-478 at effbe2151 (groupHeaderWith,
	// groupDatagramToNode of group-datagrams.ts:164-200): a plain group
	// header whose cleartext bytes break the fixed-header rules is dropped
	// as malformed, before any key, and nothing is reported.
	for _, tc := range []struct {
		what  string
		build func(sid datatype.SessionID) []byte
	}{
		{"a group message without destination group id", func(sid datatype.SessionID) []byte {
			d := emPlainHeader(sid, nil)[:16]
			d[0] = d[0]&^0x03 | 0x01
			return slices.Concat(d, make([]byte, 8), make([]byte, 32))
		}},
		{"a group control message", func(sid datatype.SessionID) []byte {
			d := emPlainHeader(sid, make([]byte, 32))
			d[3] |= 0x40
			return d
		}},
		{"a group message with an unsupported header version", func(sid datatype.SessionID) []byte {
			d := emPlainHeader(sid, make([]byte, 32))
			d[0] = d[0]&0x0f | 1<<4
			return d
		}},
		{"a group message with both destination flags", func(sid datatype.SessionID) []byte {
			d := emPlainHeader(sid, make([]byte, 32))
			d[0] |= 0x01
			return d
		}},
	} {
		t.Run("drops "+tc.what+" unreported before trying any key", func(t *testing.T) {
			t.Parallel()
			m, st, _ := secureSessionGroupFabric(t)
			_, sid := emOpKey(t, st)
			msg, err := m.Decode(ctx, tc.build(sid))
			if msg != nil || !errors.Is(err, ErrMalformed) {
				t.Fatalf("Decode = %+v, %v; want ErrMalformed", msg, err)
			}
			var rejected *DecodeError
			if errors.As(err, &rejected) {
				t.Fatalf("Decode err = %v is a *DecodeError: the drop would be reported", err)
			}
		})
	}

	t.Run("reports a plain group message with a payload shorter than the MIC as failed authentication", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		_, sid := emOpKey(t, st)
		_, err := m.Decode(ctx, emPlainHeader(sid, make([]byte, 15)))
		emWantReport(t, err, groupcastdef.GroupcastTestResultFailedAuth)
	})

	t.Run("reports a privacy group message with a payload shorter than the MIC as failed authentication", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		// 18 bytes of header, the masked part included.
		datagram := emCheckIn(t, st, 1, 0x2000, checkIn)[:18+15]
		_, err := m.Decode(ctx, datagram)
		emWantReport(t, err, groupcastdef.GroupcastTestResultFailedAuth)
	})

	t.Run("reports a group message with a payload longer than AES-CCM allows as failed authentication", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		_, sid := emOpKey(t, st)
		_, err := m.Decode(ctx, emPlainHeader(sid, make([]byte, 0x10010)))
		emWantReport(t, err, groupcastdef.GroupcastTestResultFailedAuth)
	})

	t.Run("reports a short group message on session id 0 as without key", func(t *testing.T) {
		t.Parallel()
		m, _, _ := secureSessionGroupFabric(t)
		_, err := m.Decode(ctx, emPlainHeader(0, make([]byte, 4)))
		if !errors.Is(err, ErrNoKey) {
			t.Fatalf("err = %v, want ErrNoKey", err)
		}
		emWantReport(t, err, groupcastdef.GroupcastTestResultNoAvailableKey)
	})

	t.Run("tries the keys of a group message whose payload is as long as the MIC", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		op, sid := emOpKey(t, st)
		// matter.js counts the decrypt calls; Go has no such seam. A
		// payload of exactly the MIC, sealed over an empty plaintext under
		// the key, tells the same: the key opens it — the group's owner
		// is the candidate's fabric, set only once a candidate opened the
		// message — and the empty payload header then fails it.
		datagram := sealGroup(t, op, datatype.GroupID(sid), 2, 5, 0x3000, false, nil)
		r := secureSessionRejection(t, m, datagram)
		if !r.HasGroupID || r.GroupID != 2 || r.GroupFabricIndex != 1 {
			t.Fatalf("rejection %+v, want group 2 owned by fabric 1: the key was not tried", r)
		}
		emWantReport(t, r, groupcastdef.GroupcastTestResultFailedAuth)
	})

	// ExchangeManagerTest.ts:728-758: the R or the A flag drops a group data
	// message without a report and without use of its counter
	// (SessionManager.ts:917-925 at effbe2151).
	for _, tc := range []struct {
		flag  string
		proto message.ProtocolHeader
	}{
		{"R", message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: 0x50, ExchangeID: 0x1234}},
		{"A", message.ProtocolHeader{Initiator: true, HasAck: true, AckCounter: 0x1000, Opcode: 0x50, ExchangeID: 0x1234}},
	} {
		t.Run("drops a group data message with the "+tc.flag+" flag before it creates a session", func(t *testing.T) {
			t.Parallel()
			m, st, _ := secureSessionGroupFabric(t)
			msg, err := m.Decode(ctx, emCheckIn(t, st, 1, 0x2000, tc.proto))
			if msg != nil || err == nil {
				t.Fatalf("Decode = %+v, %v; want the message dropped", msg, err)
			}
			var rejected *DecodeError
			if errors.As(err, &rejected) {
				t.Fatalf("Decode err = %v is a *DecodeError: the drop would be reported", err)
			}
			if n := emWindows(m); n != 0 {
				t.Fatalf("%d reception windows, want none", n)
			}
		})

		t.Run("does not commit the counter of a group data message with the "+tc.flag+" flag", func(t *testing.T) {
			t.Parallel()
			m, st, _ := secureSessionGroupFabric(t)
			if msg, err := m.Decode(ctx, emCheckIn(t, st, 1, 0x2000, tc.proto)); msg != nil || err == nil {
				t.Fatalf("flagged Decode = %+v, %v; want the message dropped", msg, err)
			}
			msg, err := m.Decode(ctx, emCheckIn(t, st, 1, 0x2000, checkIn))
			if err != nil {
				t.Fatal(err)
			}
			if msg.Duplicate {
				t.Fatal("the clean message under the flagged one's counter is a replay: the counter was committed")
			}
		})
	}

	t.Run("sends as the current node ID through an exchange opened before the fabric's node ID changed", func(t *testing.T) {
		t.Parallel()
		// ExchangeManagerTest.ts:812-838 at effbe2151: a sender made
		// before an UpdateNOC with a new node id (store row rewritten,
		// the node reloading the fabric) sends as the new one, and a
		// received message names it as the local node.
		m, st, tr := secureSessionGroupFabric(t)
		s, err := m.Sender(ctx, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		rec := st.fabrics[1]
		rec.NodeID = 2
		st.fabrics[1] = rec
		st.mu.Unlock()
		if err := m.ReloadNodeID(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if got := s.NodeID(); got != 2 {
			t.Fatalf("Sender.NodeID = %d, want 2", got)
		}
		if err := s.Send(ctx, []byte{0x15}, 0x0001, 0x05); err != nil {
			t.Fatal(err)
		}
		msg, err := m.Decode(ctx, tr.last(t).payload)
		if err != nil {
			t.Fatal(err)
		}
		if msg.SourceNodeID != 2 || msg.LocalNodeID != 2 {
			t.Fatalf("source node %d, local node %d; want 2 for both", msg.SourceNodeID, msg.LocalNodeID)
		}
	})

	t.Run("re-reads the node id of a stored fabric only", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		if err := m.ReloadNodeID(ctx, 9); !errors.Is(err, ErrNoFabric) {
			t.Fatalf("ReloadNodeID of an unknown fabric = %v, want ErrNoFabric", err)
		}
		readErr := errors.New("store down")
		st.mu.Lock()
		st.failGet = readErr
		st.mu.Unlock()
		if err := m.ReloadNodeID(ctx, 1); !errors.Is(err, readErr) {
			t.Fatalf("ReloadNodeID with a failing store = %v, want its error", err)
		}
	})

	t.Run("tries the keys of a privacy group message with message extensions", func(t *testing.T) {
		t.Parallel()
		m, st, _ := secureSessionGroupFabric(t)
		// Two bytes put in and announced break the MIC.
		sent := emCheckIn(t, st, 1, 0x2000, checkIn)
		datagram := slices.Concat(sent[:18], []byte{0x00, 0x00}, sent[18:])
		datagram[3] |= 0x20
		r := secureSessionRejection(t, m, datagram)
		if !slices.Equal(r.CandidateFabrics, []datatype.FabricIndex{1}) {
			t.Fatalf("candidates %v, want [1]: the key was tried", r.CandidateFabrics)
		}
		emWantReport(t, r, groupcastdef.GroupcastTestResultFailedAuth)
	})
}
