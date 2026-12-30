// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// A port of matter.js packages/protocol/test/protocol/ExchangeManagerTest.ts
// at 2fc8945be, describe "inbound group messages": the cases on the source
// address of a datagram ("gives each message the address of its own
// datagram", ExchangeManagerTest.ts:323), an unsupported protocol ("drops a
// group message for an unsupported protocol at debug level",
// ExchangeManagerTest.ts:522) and the R and A flags. They run through the
// device's receive path of a group datagram, [Bridge.dispatchGroupMessage]
// behind the UDP handler (matter.js #receiveMessage, its group branch).
// Others of that describe are in
// groups:TestExchangeManagerInboundGroupMessages.

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"

	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// sealProto is groupSender.seal with the payload header given whole.
func (g *groupSender) sealProto(groupID datatype.GroupID, proto message.ProtocolHeader, payload []byte) []byte {
	g.t.Helper()
	g.counter++
	plain := append(headerBytes(proto), payload...)
	hdr := message.Header{
		SessionID: g.sessionID, MessageCounter: g.counter,
		HasSourceNodeID: true, SourceNodeID: g.source,
		DestSize: message.DestGroup, DestGroupID: uint16(groupID),
		SessionType: message.SessionGroup, Privacy: true,
	}
	raw := headerBytes(hdr)
	nonce := make([]byte, aesccm.NonceSize)
	nonce[0] = raw[3]
	binary.LittleEndian.PutUint32(nonce[1:5], uint32(g.counter))
	binary.LittleEndian.PutUint64(nonce[5:13], g.source)
	ccm, err := aesccm.New(g.opKey)
	if err != nil {
		g.t.Fatal(err)
	}
	sealed, err := ccm.Seal(nil, nonce, plain, raw)
	if err != nil {
		g.t.Fatal(err)
	}
	out := append(slices.Clone(raw), sealed...)
	pk, err := groups.PrivacyKey(g.opKey)
	if err != nil {
		g.t.Fatal(err)
	}
	region := out[4:len(raw)]
	mask, err := channel.PrivacyKeystream(pk, g.sessionID, out[len(out)-aesccm.TagSize:], len(region))
	if err != nil {
		g.t.Fatal(err)
	}
	if err := channel.ApplyPrivacyMask(mask, region); err != nil {
		g.t.Fatal(err)
	}
	return out
}

// emGroupLog keeps every record, at every level.
type emGroupLog struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *emGroupLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *emGroupLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *emGroupLog) WithGroup(string) slog.Handler            { return h }
func (h *emGroupLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

func TestExchangeManagerGroupReceive(t *testing.T) {
	t.Parallel()

	t.Run("gives each message the address of its own datagram", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			gh := newGroupcastHarness(t, 1)
			gh.bridge.startGroupNetworking(&fakeMulticastMember{joined: map[string]bool{}})
			lamps := gh.lampIDs()
			key := bytes.Repeat([]byte{0x5A}, 16)
			if st := gh.gcStatus(t, 0x00, joinGroupFields(0x0101, lamps, 0x0042, key, bptr(true), nil, u8ptr(uint8(groupcastdef.MulticastAddrPolicyIanaAddr)))); st != contract.StatusSuccess {
				t.Fatalf("JoinGroup: %v", st)
			}
			if st := gh.gcStatus(t, 0x05, func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(0), 1) }); st != contract.StatusSuccess {
				t.Fatalf("GroupcastTesting: %v", st)
			}
			mark := gh.lastEventNumber()
			sender := newGroupSender(t, key)
			toggle := groupInvoke(t, 0x0006, 0x02, nil)
			ips := []net.IP{net.ParseIP("fd00::1"), net.ParseIP("fd00::2")}
			for _, ip := range ips {
				gh.bridge.handleDatagram(sender.seal(0x0101, im.OpcodeInvokeRequest, toggle), &net.UDPAddr{IP: ip, Port: 5540})
			}
			evs := gh.groupcastTestingEvents(uint64(mark + 1))
			if len(evs) != 2 {
				t.Fatalf("GroupcastTesting events = %+v, want two", evs)
			}
			for i, ev := range evs {
				if ev.GroupcastTestResult != groupcastdef.GroupcastTestResultSuccess || ev.SourceIpAddress == nil || !slices.Equal(*ev.SourceIpAddress, ips[i].To16()) {
					t.Errorf("event %d: result %d from %x, want Success from %s", i, ev.GroupcastTestResult, ev.SourceIpAddress, ips[i])
				}
			}
		})
	})

	// ExchangeManagerTest.ts:728-758 at 2fc8945be through the receive
	// path: a group Toggle with the R or A flag runs nothing and is not
	// reported to Groupcast testing; a clean Toggle under its counter runs.
	for _, tc := range []struct {
		flag string
		set  func(*message.ProtocolHeader)
	}{
		{"R", func(p *message.ProtocolHeader) { p.NeedsAck = true }},
		{"A", func(p *message.ProtocolHeader) { p.HasAck, p.AckCounter = true, 0x1000 }},
	} {
		t.Run("does not run a group Toggle with the "+tc.flag+" flag and accepts its counter afterwards", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				gh := newGroupcastHarness(t, 1)
				gh.bridge.startGroupNetworking(&fakeMulticastMember{joined: map[string]bool{}})
				lamps := gh.lampIDs()
				key := bytes.Repeat([]byte{0x5B}, 16)
				if st := gh.gcStatus(t, 0x00, joinGroupFields(0x0101, lamps, 0x0042, key, bptr(true), nil, u8ptr(uint8(groupcastdef.MulticastAddrPolicyIanaAddr)))); st != contract.StatusSuccess {
					t.Fatalf("JoinGroup: %v", st)
				}
				if st := gh.gcStatus(t, 0x05, func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(0), 1) }); st != contract.StatusSuccess {
					t.Fatalf("GroupcastTesting: %v", st)
				}
				mark := gh.lastEventNumber()
				sender := newGroupSender(t, key)
				toggle := groupInvoke(t, 0x0006, 0x02, nil)
				src := udpRoute{&net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540}}
				proto := message.ProtocolHeader{Initiator: true, Opcode: im.OpcodeInvokeRequest, ExchangeID: 0x4100, ProtocolID: im.InteractionModelProtocolID}
				flagged := proto
				tc.set(&flagged)
				gh.bridge.handleDatagram(sender.sealProto(0x0101, flagged, toggle), src.UDPAddr)
				if got := gh.counts(); got[uint16(lamps[0])] != 0 {
					t.Fatalf("the %s-flagged Toggle ran: %v", tc.flag, got)
				}
				if evs := gh.groupcastTestingEvents(uint64(mark + 1)); len(evs) != 0 {
					t.Fatalf("GroupcastTesting events %+v, want none for the dropped message", evs)
				}
				sender.counter-- // the clean message reuses the counter
				gh.bridge.handleDatagram(sender.sealProto(0x0101, proto, toggle), src.UDPAddr)
				if got := gh.counts(); got[uint16(lamps[0])] != 1 {
					t.Fatalf("lamp counts %v, want the clean Toggle run once", got)
				}
				evs := gh.groupcastTestingEvents(uint64(mark + 1))
				if len(evs) != 1 || evs[0].GroupcastTestResult != groupcastdef.GroupcastTestResultSuccess {
					t.Fatalf("GroupcastTesting events %+v, want one Success", evs)
				}
			})
		})
	}

	t.Run("drops a group message for an unsupported protocol at debug level", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			gh := newGroupsHarness(t, 1)
			lamps := gh.lampIDs()
			key := bytes.Repeat([]byte{0xA1}, 16)
			gh.provisionGroup(t, 0x01A1, key, 0x0101, "Kitchen", lamps[0])
			// A bridge of its own over the provisioned group state, so the
			// recording logger is set before any goroutine reads it.
			rec := &emGroupLog{}
			b := &Bridge{cfg: Config{Version: versiontest.Profile()}, logger: slog.New(rec), groupMessaging: gh.groups}
			sender := newGroupSender(t, key)
			for _, initiator := range []bool{false, true} {
				datagram := sender.sealProto(0x0101, message.ProtocolHeader{Initiator: initiator, Opcode: 0x01, ExchangeID: 0x4100, ProtocolID: 0x7777}, nil)
				if err := b.dispatchGroupMessage(context.Background(), datagram, routeOf(&net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540})); err != nil {
					t.Fatalf("initiator %v: %v", initiator, err)
				}
			}
			if got := gh.counts(); got[uint16(lamps[0])] != 0 {
				t.Fatalf("a message for protocol 0x7777 reached the lamp: %v", got)
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if len(rec.records) != 2 {
				t.Errorf("%d records, want the two drop lines", len(rec.records))
			}
			for _, r := range rec.records {
				if r.Level > slog.LevelDebug || r.Message != "matter.rx.group.not_interaction" {
					t.Errorf("record %q at %v, want matter.rx.group.not_interaction at debug", r.Message, r.Level)
				}
			}
		})
	})
}
