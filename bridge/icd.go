// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// ICDAdvertisement is the ICD part of the operational DNS-SD record: the
// ICD TXT key (the operating mode, 0 SIT, 1 LIT), the SAT key, and SII
// left out for a LIT ICD (Core §9.15.1.6.2). Mirrors matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:25-36 (IcdAdvertisement).
type ICDAdvertisement struct {
	Mode             uint8
	ActiveThreshold  time.Duration
	OmitIdleInterval bool
}

// icdPorts is the ICD state of a bridge whose node is an ICD; every field
// is zero for one that is not.
type icdPorts struct {
	// fixedBackoff is the MRP pad, nanoseconds.
	fixedBackoff atomic.Int64
	onActivity   atomic.Pointer[func()]
	advert       atomic.Pointer[func() ICDAdvertisement]
}

// SetLocalFixedMRPBackoff pads every retransmission wait of the bridge's
// reliable sends by d after the exponential backoff, unamplified — an
// ICD's fast-poll interval. Mirrors matter.js IcdManagementServer.ts:257
// (SessionManager.localFixedMrpBackoff) and MRP.ts:134-139, :188
// (fixedBackoff). Zero, the default, pads nothing.
func (b *Bridge) SetLocalFixedMRPBackoff(d time.Duration) {
	b.icd.fixedBackoff.Store(int64(d))
	b.mu.RLock()
	t := b.outboundReliable
	b.mu.RUnlock()
	if t != nil {
		t.fixedBackoff.Store(int64(d))
	}
}

// LocalFixedMRPBackoff is the pad SetLocalFixedMRPBackoff set.
func (b *Bridge) LocalFixedMRPBackoff() time.Duration {
	return time.Duration(b.icd.fixedBackoff.Load())
}

// SetOnInboundActivity sets fn, called for every authenticated inbound
// message — the ICD's mode machine extends its active window on it
// (IcdManagementServer.ts:300-306, the NodeActivity inactive observer).
// nil removes it. fn runs on the receive path and must not block.
func (b *Bridge) SetOnInboundActivity(fn func()) {
	if fn == nil {
		b.icd.onActivity.Store(nil)
		return
	}
	b.icd.onActivity.Store(&fn)
}

func (b *Bridge) noteInboundActivity() {
	if fn := b.icd.onActivity.Load(); fn != nil {
		(*fn)()
	}
}

// SetICDAdvertisement sets the source of the ICD part of every operational
// record the bridge publishes from now on; nil publishes none
// (DeviceAdvertiser.ts:195-197, setIcdAdvertisementProvider). A change of
// what it returns takes effect at the next [Bridge.AnnounceFabric].
func (b *Bridge) SetICDAdvertisement(fn func() ICDAdvertisement) {
	if fn == nil {
		b.icd.advert.Store(nil)
		return
	}
	b.icd.advert.Store(&fn)
}

func (b *Bridge) icdAdvertisement() (ICDAdvertisement, bool) {
	fn := b.icd.advert.Load()
	if fn == nil {
		return ICDAdvertisement{}, false
	}
	return (*fn)(), true
}

// ErrNoUnsecuredRoute reports an unsecured send without a listener.
var ErrNoUnsecuredRoute = errors.New("bridge: no listener for an unsecured send")

// SendUnsecured sends one unsecured Secure Channel message of opcode to
// addr on an exchange of its own, from a random ephemeral node id,
// without MRP: no acknowledgement is asked for and nothing is
// retransmitted — the ICD Check-In (opcode 0x50, Core §4.22.3). It is the
// one-shot form of the CASE initiator's unsecured send
// (sendInitiatedUnsecured). Mirrors matter.js IcdManagementServer.ts:366-391
// (sendUnsecured: an unsecured session, suppressAck, disableMrpLogic).
func (b *Bridge) SendUnsecured(addr *net.UDPAddr, opcode mrp.SCOpcode, payload []byte) error {
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	if listener == nil {
		return ErrNoUnsecuredRoute
	}
	ephemeral, err := randomEphemeralNodeID()
	if err != nil {
		return err
	}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     uint8(opcode),
		ExchangeID: b.nextOutboundExchangeID(),
		ProtocolID: mrp.SecureChannelProtocolID,
	}
	hdr := message.Header{
		SessionID:       0,
		MessageCounter:  b.nextUnsecuredCounter(),
		HasSourceNodeID: true,
		SourceNodeID:    uint64(ephemeral),
	}
	body, err := payloadBytes(proto, payload)
	if err != nil {
		return err
	}
	datagram, err := packetBytes(hdr, body)
	if err != nil {
		return err
	}
	return listener.Send(addr, datagram)
}

// PeerSessionAddress returns the authenticated UDP address of the CASE
// session of nodeID on fabricIndex the peer was active on last, nil when
// the bridge holds none. matter.js's Check-In sender prefers the peer
// descriptor's cached operationalAddress (IcdManagementServer.ts:362-365
// at effbe2151), which it sets when a session is added and when that
// session's network address changes (packages/protocol/src/peer/Peer.ts:141-164,
// PeerSet.ts:116-124, :317-318), not at each receive; this module takes
// the session the peer sent on last, as [Bridge.livePeerLink] does — the
// registry's activity order, or its session list newest last — among
// those with a UDP address; a registry without either is walked in no
// order (review II, R2-C2-par-0353; by_design
// BD-Matter-ICD-CheckInAddressLastActive).
func (b *Bridge) PeerSessionAddress(fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) *net.UDPAddr {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	var found *net.UDPAddr
	udp := func(id datatype.SessionID) bool {
		raw, _ := b.routes.peerAddr(id)
		addr, ok := raw.(*net.UDPAddr)
		if !ok || addr == nil {
			return false
		}
		found = addr
		return true
	}
	if f, ok := reg.(NewestPeerSessionFinder); ok {
		if _, ok := f.NewestSessionForPeer(fabricIndex, nodeID, udp); ok {
			return found
		}
		return nil
	}
	if lister, ok := reg.(PeerSessionLister); ok {
		ids := lister.SessionIDsForPeer(fabricIndex, nodeID)
		for i := len(ids) - 1; i >= 0; i-- {
			if udp(ids[i]) {
				return found
			}
		}
		return nil
	}
	b.routes.rangePeers(func(sid datatype.SessionID, v net.Addr) bool {
		addr, ok := v.(*net.UDPAddr)
		if !ok || addr == nil {
			return true
		}
		if d, known := b.describeSession(sid); !known || d.Fabric != fabricIndex || d.PeerNodeID != nodeID {
			return true
		}
		found = addr
		return false
	})
	return found
}

// ResolveOperationalAddress resolves a peer's operational instance through
// the attached operational resolver (AttachOperationalResolver); nil
// without a resolver or an answer.
func (b *Bridge) ResolveOperationalAddress(ctx context.Context, compressedFabricID [8]byte, nodeID datatype.NodeID) (*net.UDPAddr, error) {
	b.resumption.mu.Lock()
	r := b.resumption.resolver
	b.resumption.mu.Unlock()
	if r == nil {
		return nil, nil
	}
	inst, err := r.ResolveOperational(ctx, compressedFabricID, nodeID)
	if err != nil || len(inst.Addresses) == 0 {
		return nil, err
	}
	return inst.Addresses[0], nil
}

// ActiveSubscriptionSubjects is the subject of every CASE session on
// fabricIndex that holds an active subscription, a session the bridge no
// longer resolves left out. Mirrors matter.js IcdCheckInSuppression.ts:39-53
// (activeSubscriptionSubjects), over the bridge's subscription targets.
func (b *Bridge) ActiveSubscriptionSubjects(fabricIndex datatype.FabricIndex) []icd.SubscriptionSubject {
	var out []icd.SubscriptionSubject
	seen := map[datatype.SessionID]bool{}
	b.reports.rangeTargets(func(_, v any) bool {
		t, ok := v.(subTarget)
		if !ok || t.subject.IsPASE() || t.subject.Fabric != fabricIndex || seen[t.sessionID] {
			return true
		}
		if b.resolveSessionFabric(t.sessionID) != fabricIndex {
			return true // the session is gone, or closing
		}
		seen[t.sessionID] = true
		out = append(out, icd.SubscriptionSubject{NodeID: t.subject.NodeID, CATs: append([]uint32(nil), t.subject.CATs...)})
		return true
	})
	return out
}
