// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// The send half of group communication: outbound group sessions, framed,
// sealed and privacy-obfuscated group messages to the group's multicast
// address. Mirrors matter.js at 2fc8945be:
// packages/protocol/src/session/SessionManager.ts:862-894
// (groupSessionForAddress), packages/protocol/src/session/GroupSession.ts
// (create, encode), packages/protocol/src/protocol/MessageExchange.ts:752-796
// (the header of a group message) and packages/protocol/src/groups/
// (Groups.currentKeyForId, KeySets.currentKeyForId, errors.ts).

// Errors of [Manager.Sender] and [Sender.Send].
var (
	// ErrKeyNotStarted: the group has a key set, and all of its epochs are
	// still to come. Waiting helps, or a look at the clock; with [ErrNoKey]
	// the provisioning has to go on. Mirrors matter.js GroupKeyNotStartedError
	// and its sibling GroupKeySetMissingError
	// (packages/protocol/src/groups/errors.ts:18-26).
	ErrKeyNotStarted = errors.New("groups: no epoch key of the group's key set has started")
	// ErrSenderEnded is returned by a [Sender] whose key or multicast address
	// is no longer the group's: the key set was removed or written without
	// that key, GroupKeyMap maps the group to no key set or to one without
	// it, or the group's policy moved it to another address. A new
	// [Manager.Sender] has the group's key and address of now.
	ErrSenderEnded = errors.New("groups: the sender has ended, its key or address is no longer the group's")
	// ErrNoInterface is returned when no transport can reach the group's
	// multicast address. Mirrors GroupSession.create's "IPv6 interface not
	// initialized" (GroupSession.ts:194-198).
	ErrNoInterface = errors.New("groups: no interface for the group's multicast address")
	// ErrInvalidGroupID is returned for group id 0. Mirrors
	// GroupId.assertGroupId (packages/types/src/datatype/GroupId.ts:54-58) as
	// SessionManager.groupSessionForAddress applies it
	// (SessionManager.ts:864-865).
	ErrInvalidGroupID = errors.New("groups: 0 is no group id")
	// ErrInvalidGroupOperation is returned for a request a group cannot
	// carry: a timed request, a path naming an endpoint, an incomplete
	// write path. Mirrors matter.js InvalidGroupOperationError as
	// ClientGroupInteraction raises it
	// (packages/node/src/node/client/ClientGroupInteraction.ts:34-80).
	ErrInvalidGroupOperation = errors.New("groups: operation not supported on a group")
)

// groupPort is where group messages are sent: the standard Matter port.
// Mirrors GroupSession.create opening its channel to STANDARD_MATTER_PORT
// (GroupSession.ts:200-203).
const groupPort = 5540

// MulticastTransport sends one datagram to an IPv6 multicast group —
// *udp.Listener (SendMulticast). It is the "UDP interface for the
// multicast address" of matter.js GroupSession.create
// (GroupSession.ts:194-203).
//
// The end of a [Sender] waits for the SendMulticast it has running: the
// call must not wait for a change of the manager's group state.
type MulticastTransport interface {
	SendMulticast(group net.IP, port int, payload []byte) error
}

// SetTransport sets the socket group messages leave through; nil
// detaches it, after which [Manager.Sender] answers [ErrNoInterface].
func (m *Manager) SetTransport(t MulticastTransport) {
	m.senderMu.Lock()
	m.transport = t
	m.senderMu.Unlock()
}

// SetInteractionModelRevision sets the Interaction Model revision the group
// requests state: that of the node or controller that sends them, which
// calls this before it sends. Without one, [Sender.Invoke] and
// [Sender.Write] fail ([im.ErrNoRevision]).
func (m *Manager) SetInteractionModelRevision(rev datatype.InteractionModelRevision) {
	m.senderMu.Lock()
	m.revision = rev
	m.senderMu.Unlock()
}

// interactionModelRevision is what [Manager.SetInteractionModelRevision] set.
func (m *Manager) interactionModelRevision() datatype.InteractionModelRevision {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	return m.revision
}

// senderKey finds the session a send can go on with (GroupSession.matches,
// GroupSession.ts:285-291, in the group's bucket, SessionManager.ts:877-879).
// The operational key is in it because the session id, 16 bits of a hash, may
// be another key's as well.
type senderKey struct {
	fabricIndex datatype.FabricIndex
	groupID     datatype.GroupID
	sessionID   datatype.SessionID
	key         opKey
}

// Sender is an outbound group session: it sends group messages to one
// group of one fabric under the group's current operational key. Obtain
// one from [Manager.Sender]. Group sessions are long-lived and do not use
// MRP: nothing is acknowledged, retransmitted or answered
// (GroupSession.ts:122-124). Safe for concurrent use.
//
// A sender ends with its key and with its address: once the group's key set or
// GroupKeyMap entry changed so that the group no longer has the key, or its
// policy so that the group is on another multicast address, it sends nothing
// more and answers [ErrSenderEnded]; once its fabric is gone, [ErrNoFabric]. It
// stays ended, also when the key or the address comes back. The next epoch of the key set
// starting, or a KeySetWrite that keeps the key in one of its slots, does
// not end it. In matter.js a session a caller holds would send on, while
// connectedhomeip looks the key up for every message
// (notes/parity/by_design.md BD-Matter-GroupSenderEndsWithItsKey), and a
// session keeps the address it was made with
// (BD-Matter-GroupSenderEndsWithItsAddress).
type Sender struct {
	m *Manager

	// sendMu is held for reading across the check of ended and the send
	// after it, so that once end returned nothing leaves any more.
	sendMu sync.RWMutex
	ended  error

	fabricIndex datatype.FabricIndex
	groupID     datatype.GroupID
	sessionID   datatype.SessionID
	fabricID    datatype.FabricID
	keySetID    uint16
	key         opKey
	privacyKey  []byte
	address     net.IP
}

// FabricIndex is the fabric the sender sends on.
func (s *Sender) FabricIndex() datatype.FabricIndex { return s.fabricIndex }

// GroupID is the destination group.
func (s *Sender) GroupID() datatype.GroupID { return s.groupID }

// SessionID is the group session id of the operational key — the
// Session ID of every message the sender sends.
func (s *Sender) SessionID() datatype.SessionID { return s.sessionID }

// KeySetID is the key set whose current epoch key the sender uses.
func (s *Sender) KeySetID() uint16 { return s.keySetID }

// Address is the IPv6 multicast address the sender sends to (port 5540).
func (s *Sender) Address() net.IP { return slices.Clone(s.address) }

// NodeID is this node's node id on the fabric as the manager holds it
// now: the source node id of the next message. An UpdateNOC with another
// node id moves it once the node id is re-read ([Manager.ReloadNodeID]); 0 when
// the fabric is gone. Mirrors matter.js GroupSession, whose nodeId is
// read from the fabric the manager resolves on every access
// (packages/protocol/src/session/GroupSession.ts:235-237, GroupSession.ts:251-253 at
// 2fc8945be).
func (s *Sender) NodeID() datatype.NodeID {
	id, _ := s.liveNodeID()
	return id
}

// liveNodeID reads the fabric's node id under the manager's read lock.
func (s *Sender) liveNodeID() (datatype.NodeID, error) {
	s.m.mu.RLock()
	defer s.m.mu.RUnlock()
	f, ok := s.m.fabrics[s.fabricIndex]
	if !ok {
		return 0, fmt.Errorf("%w: %d", ErrNoFabric, s.fabricIndex)
	}
	return f.nodeID, nil
}

// currentKey selects the key a sender uses for groupID: the key set
// GroupKeyMap maps the group to, and of it the newest epoch key that has
// already started (Core §4.17.3.1). Mirrors Groups.currentKeyForId
// (Groups.ts:130-141) and KeySets.currentKeyForId (KeySets.ts:108-135):
//
//   - no mapping (Groups.ts:131-134) or one to a key set that is not there
//     (Groups.ts:135-139): GroupKeySetMissingError — [ErrNoKey];
//   - KeySets.ts:126-133 the epochs in slot order, those whose start time
//     (Timestamp.fromMicroseconds, microseconds to milliseconds) is not after
//     Time.nowMs, the last of them; none: GroupKeyNotStartedError —
//     [ErrKeyNotStarted].
//
// Key set 0, the IPK, never reaches here: the manager holds it apart from
// the operational key sets (fabricGroups.ipk), so a group mapped to it has
// no key set the fabric holds — in matter.js it has no session id and
// SessionManager.ts:868-873 fails.
// Called with m.mu held.
func (f *fabricGroups) currentKey(groupID datatype.GroupID, nowMs int64) (uint16, epochKey, error) {
	ksID, ok := f.idMap[groupID]
	if !ok {
		return 0, epochKey{}, fmt.Errorf("%w: GroupKeyMap has no entry for group %d", ErrNoKey, groupID)
	}
	ks, ok := f.keySets[ksID]
	if !ok {
		return 0, epochKey{}, fmt.Errorf("%w: GroupKeyMap maps group %d to key set %d, and the fabric has no such key set", ErrNoKey, groupID, ksID)
	}
	var (
		current epochKey
		found   bool
	)
	for _, e := range ks.epochs {
		// startTime <= now with startTime = start / 1000 in milliseconds,
		// compared exactly in microseconds.
		if nowMs >= 0 && e.start <= uint64(nowMs)*1000 {
			current, found = e, true
		}
	}
	if !found {
		return 0, epochKey{}, fmt.Errorf("%w: all epochs of key set %d start later", ErrKeyNotStarted, ksID)
	}
	return ksID, current, nil
}

// Sender returns the group's outbound session, made on first use and shared
// from then on. What can be missing is found here, before anything is sent: a
// valid group id ([ErrInvalidGroupID]), the fabric ([ErrNoFabric]), a key in
// force ([ErrNoKey], [ErrKeyNotStarted]), a transport ([ErrNoInterface]) and a
// store for the counter ([ErrNoCounterStore]).
//
// The multicast address is the group's policy's at this moment
// ([Manager.MulticastAddressFor]); a later change of the policy that moves the
// group ends the Sender ([ErrSenderEnded]).
//
// Mirrors matter.js SessionManager.groupSessionForAddress
// (SessionManager.ts:862-894) with GroupSession.create
// (GroupSession.ts:179-217).
func (m *Manager) Sender(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (*Sender, error) {
	if groupID == 0 {
		return nil, ErrInvalidGroupID
	}
	for {
		s, err := m.sender(ctx, fabricIndex, groupID)
		if s != nil || err != nil {
			return s, err
		}
		// The group's keys or its address changed since they were read: read
		// them again.
	}
}

// sender is one try of [Manager.Sender]: nil, nil when the key it read was
// no longer the group's, or the address, by the time the session was to be
// kept.
func (m *Manager) sender(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (*Sender, error) {
	// The clock is read before the fabric's read lock, and the counter
	// is created with no lock of the manager held but its own: a store
	// call under senderMu would hold up a second Sender, which held mu
	// while it waited.
	nowMs := m.sendClock().UnixMilli()
	var (
		keySetID uint16
		fabricID datatype.FabricID
		ek       epochKey
		address  net.IP
	)
	if err := m.view(ctx, fabricIndex, func(f *fabricGroups) (err error) {
		keySetID, ek, err = f.currentKey(groupID, nowMs)
		address, fabricID = f.multicastAddress(groupID), f.fabricID
		return err
	}); err != nil {
		return nil, err
	}

	key := senderKey{fabricIndex: fabricIndex, groupID: groupID, sessionID: ek.sessionID, key: ek.key}
	if s, err := m.cachedSender(key); s != nil || err != nil {
		return s, err
	}
	if _, err := m.groupDataCounter(ctx); err != nil {
		return nil, err
	}
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	if s, ok := m.senders[key]; ok {
		return s, nil
	}
	if m.transport == nil {
		return nil, ErrNoInterface
	}
	// A change of the keys or of the policy publishes it first and ends the
	// kept sessions after, under senderMu (takeSenders): it either is seen
	// here or finds this session.
	m.mu.RLock()
	now, ok := m.fabrics[fabricIndex]
	current := ok && now.hasKey(groupID, ek.key) && now.multicastAddress(groupID).Equal(address)
	m.mu.RUnlock()
	if !current {
		return nil, nil //nolint:nilnil // nil, nil is "try again" ([Manager.Sender])
	}
	s := &Sender{
		m: m, fabricIndex: fabricIndex, fabricID: fabricID, groupID: groupID, sessionID: ek.sessionID, keySetID: keySetID,
		key: ek.key, privacyKey: slices.Clone(ek.privacy), address: address,
	}
	m.senders[key] = s
	m.logger.Debug("matter.groups.sender_created",
		slog.Int("fabric_index", int(fabricIndex)), slog.Int("group_id", int(groupID)),
		slog.Int("session_id", int(ek.sessionID)), slog.Int("key_set", int(keySetID)), slog.String("address", address.String()))
	return s, nil
}

// cachedSender is the cached session for key, or [ErrNoInterface] without
// a transport; nil, nil when a new session is to be made.
func (m *Manager) cachedSender(key senderKey) (*Sender, error) {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	if s, ok := m.senders[key]; ok {
		return s, nil
	}
	if m.transport == nil {
		return nil, ErrNoInterface
	}
	return nil, nil //nolint:nilnil // nil, nil is "make one": the cache holds none and a transport is set
}

// closeSenders closes and drops the cached sessions of a removed fabric: a
// closed [Sender] answers [ErrNoFabric]. In matter.js the fabric closes the
// sessions it holds, and GroupSession.close leaves the manager
// (GroupSession.ts:472-476).
func (m *Manager) closeSenders(fabricIndex datatype.FabricIndex) {
	ended := m.takeSenders(fabricIndex, func(*Sender) bool { return true })
	endSenders(ended, fmt.Errorf("%w: %d (its group session is closed)", ErrNoFabric, fabricIndex))
}

// endMovedSenders ends the fabric's cached sessions whose group is on another
// multicast address now. The caller changed the Groupcast properties and holds
// no lock.
func (m *Manager) endMovedSenders(fabricIndex datatype.FabricIndex) {
	ended := m.takeSenders(fabricIndex, func(s *Sender) bool {
		m.mu.RLock()
		defer m.mu.RUnlock()
		f, ok := m.fabrics[fabricIndex]
		return ok && !f.multicastAddress(s.groupID).Equal(s.address)
	})
	endSenders(ended, ErrSenderEnded)
}

// takeSenders takes the fabric's cached sessions that end says out of the
// cache, for [endSenders].
func (m *Manager) takeSenders(fabricIndex datatype.FabricIndex, end func(*Sender) bool) []*Sender {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	var out []*Sender
	for k, s := range m.senders {
		if k.fabricIndex == fabricIndex && end(s) {
			delete(m.senders, k)
			out = append(out, s)
		}
	}
	return out
}

// endSenders ends the senders with the error their sends answer from now
// on. It waits for the datagram one of them is sending, so the caller holds
// no lock.
func endSenders(senders []*Sender, err error) {
	for _, s := range senders {
		s.sendMu.Lock()
		s.ended = err
		s.sendMu.Unlock()
	}
}

// hasKey reports whether key is one of the epoch keys of the key set
// GroupKeyMap maps groupID to, started or not. Called with m.mu held, or on
// a fabric just installed: its key sets and map never change.
func (f *fabricGroups) hasKey(groupID datatype.GroupID, key opKey) bool {
	ksID, ok := f.idMap[groupID]
	if !ok {
		return false
	}
	ks, ok := f.keySets[ksID]
	return ok && slices.ContainsFunc(ks.epochs, func(e epochKey) bool { return e.key == key })
}

// nextExchangeID hands out the exchange id of a new initiated exchange: a
// random start, then incremented, wrapping past 0xFFFF to 0. Mirrors matter.js
// ExchangeCounter (packages/protocol/src/protocol/ExchangeManager.ts:803-817)
// as the exchange manager uses it for a new exchange (ExchangeManager.ts:191).
func (m *Manager) nextExchangeID() (datatype.ExchangeID, error) {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	if !m.exchangeSeeded {
		var b [2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("groups: exchange id seed: %w", err)
		}
		m.exchangeID, m.exchangeSeeded = datatype.ExchangeID(binary.LittleEndian.Uint16(b[:])), true
	}
	// 0 follows 0xFFFF, as in matter.js (ExchangeManager.ts:812-814).
	m.exchangeID++
	return m.exchangeID, nil
}

// Send sends one message — protocol and opcode with their payload — to the
// group as the initiator of a new exchange. Nobody acknowledges it: a nil
// error means that it left, once, for the group's multicast address and port
// 5540.
//
// The next value of the group data counter goes into the header, which has the
// P flag set; with it, the group session id, the group and our node id on the
// fabric a receiver finds the key. Header and payload are then sealed under
// the operational key ([channel.EncryptGroup],
// [channel.ObfuscateGroupHeader]).
//
// Mirrors matter.js: the header of a group message
// (MessageExchange.ts:752-796), GroupSession.encode
// (GroupSession.ts:305-333) and MessageCodec.encodePacket
// (MessageCodec.ts:451-456).
func (s *Sender) Send(ctx context.Context, payload []byte, protocol uint16, opcode uint8) error {
	return s.send(ctx, payload, protocol, opcode, nil)
}

// send is [Sender.Send]; leaving, when not nil, is called with the message's
// exchange id right before the message goes to the transport.
func (s *Sender) send(ctx context.Context, payload []byte, protocol uint16, opcode uint8, leaving func(datatype.ExchangeID)) error {
	if err := s.end(); err != nil { // before a counter value is spent
		return err
	}
	datagram, exchangeID, err := s.seal(ctx, payload, protocol, opcode)
	if err != nil {
		return err
	}
	s.m.senderMu.Lock()
	t := s.m.transport
	s.m.senderMu.Unlock()
	if t == nil {
		return ErrNoInterface
	}
	if leaving != nil {
		leaving(exchangeID)
	}
	s.sendMu.RLock()
	defer s.sendMu.RUnlock()
	if s.ended != nil {
		return s.ended
	}
	if err := t.SendMulticast(s.address, groupPort, datagram); err != nil {
		return fmt.Errorf("groups: send to [%s]:%d: %w", s.address, groupPort, err)
	}
	return nil
}

// end is the error of a sender that ended, nil before.
func (s *Sender) end() error {
	s.sendMu.RLock()
	defer s.sendMu.RUnlock()
	return s.ended
}

// seal builds the datagram of one group message, on an exchange of its own.
func (s *Sender) seal(ctx context.Context, payload []byte, protocol uint16, opcode uint8) ([]byte, datatype.ExchangeID, error) {
	counter, err := s.m.groupDataCounter(ctx)
	if err != nil {
		return nil, 0, err
	}
	messageID, err := counter.next(ctx)
	if err != nil {
		return nil, 0, err
	}
	exchangeID, err := s.m.nextExchangeID()
	if err != nil {
		return nil, 0, err
	}
	datagram, err := s.encode(messageID, exchangeID, payload, protocol, opcode)
	return datagram, exchangeID, err
}

// encode frames, seals and obfuscates one group message with the given
// message counter and exchange id.
func (s *Sender) encode(messageID datatype.MessageCounter, exchangeID datatype.ExchangeID, payload []byte, protocol uint16, opcode uint8) ([]byte, error) {
	nodeID, err := s.liveNodeID()
	if err != nil {
		return nil, err
	}
	hdr := message.Header{
		SessionID: s.sessionID, MessageCounter: messageID,
		HasSourceNodeID: true, SourceNodeID: uint64(nodeID),
		DestSize: message.DestGroup, DestGroupID: uint16(s.groupID),
		SessionType: message.SessionGroup, Privacy: true,
	}
	ph := message.ProtocolHeader{Initiator: true, Opcode: opcode, ExchangeID: exchangeID, ProtocolID: protocol}
	plain, err := ph.MarshalPayload()
	if err != nil {
		return nil, err
	}
	plain = append(plain, payload...)
	headerBytes, ciphertext, err := channel.EncryptGroup(s.key[:], nodeID, hdr, plain)
	if err != nil {
		return nil, err
	}
	wireHeader, err := channel.ObfuscateGroupHeader(s.privacyKey, s.sessionID, headerBytes, ciphertext)
	if err != nil {
		return nil, err
	}
	return append(wireHeader, ciphertext...), nil
}
