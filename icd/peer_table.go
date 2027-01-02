// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/icd/FabricIcd.ts (matter.js) — pin lifts are followed function by function.

package icd

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd/checkin"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// ErrUnknownPeer reports a peer the table holds no registration of —
// matter.js's ImplementationError of FabricIcd.ts:138-144.
var ErrUnknownPeer = errors.New("icd: no registration for this ICD peer on the fabric")

// Peer is a registered ICD peer of the controller with its key and the
// counter state Check-Ins are validated against. Mirrors matter.js
// FabricIcd.ts:289-297 (FabricIcd.Peer).
type Peer struct {
	PeerNodeID   datatype.NodeID
	Key          []byte
	CounterStart uint32
	LastOffset   uint32
	// PendingKey is the key a refresh offered the peer and nobody
	// confirmed yet; nil for none.
	PendingKey []byte
}

func (p Peer) clone() Peer {
	p.Key = bytes.Clone(p.Key)
	p.PendingKey = bytes.Clone(p.PendingKey)
	return p
}

// ReceivedCheckIn is what a peer's handler receives for a Check-In that
// decrypted and was fresh (FabricIcd.ts:300-304).
type ReceivedCheckIn struct {
	PeerNodeID          datatype.NodeID
	Counter             uint32
	ActiveModeThreshold uint16
}

// CheckInHandler is a registered peer's Check-In handler (FabricIcd.ts:306).
type CheckInHandler func(ReceivedCheckIn)

// peerNode is what the table holds of a node: its wakefulness for as long as
// it is on the fabric, and its registration while it has one.
type peerNode struct {
	wakefulness  *PeerWakefulness
	registration *peerRegistration // nil between two registrations
}

type peerRegistration struct {
	peer    Peer
	handler CheckInHandler
}

// PeerTable is the controller role of one fabric's ICD state: the
// registered peers with their keys and counter state, one
// [PeerWakefulness] per peer for its lifetime on the fabric, and the
// trial decryption of a received Check-In. It is runtime state; the ICD
// client persists the registrations and feeds them back on start
// (FabricIcd.ts:16-23). Safe for concurrent use.
//
// Mirrors matter.js packages/protocol/src/icd/FabricIcd.ts:24-273, the
// members of the controller role (:62-272).
type PeerTable struct {
	clock  clock.Clock
	logger *slog.Logger

	// mu guards nodes and what they hold. A registration and whether its
	// wakefulness awaits the peer change together under it, so it is taken
	// before a wakefulness's lock, never after. The handler, the
	// wakefulness's callbacks and the fed observers run outside it.
	mu sync.Mutex
	// nodes iterates the registered ones in the order of their
	// registrations, as matter.js's Map of peers does.
	nodes ordered.Map[datatype.NodeID, *peerNode]
	fed   observe.Listeners[datatype.NodeID]
}

// NewPeerTable returns an empty table whose wakefulness timers run on c
// (nil: the system clock); nil logger is slog.Default.
func NewPeerTable(c clock.Clock, logger *slog.Logger) *PeerTable {
	if logger == nil {
		logger = slog.Default()
	}
	return &PeerTable{clock: clock.Or(c), logger: logger}
}

// registered is the peer's registration, nil without one. The caller holds
// t.mu.
func (t *PeerTable) registered(peerNodeID datatype.NodeID) *peerRegistration {
	if n, ok := t.nodes.Get(peerNodeID); ok {
		return n.registration
	}
	return nil
}

// OnPeerFed registers fn for a new registration. A sustained subscription that
// began without a wakefulness learns by it that WakefulnessFor has one now
// (FabricIcd.ts:35-42, peerFed). Observers run in the order they were
// registered; one that panics is logged and the others still run. It returns
// the unsubscribe function.
func (t *PeerTable) OnPeerFed(fn func(peerNodeID datatype.NodeID)) (unsubscribe func()) {
	return t.fed.Add(fn)
}

// AddPeer has the table use this key and handler for the peer from now on,
// whether it had others or none; the peer's wakefulness goes on. Observers of
// [PeerTable.OnPeerFed] hear of a peer that was not registered before
// (FabricIcd.ts:66-78).
func (t *PeerTable) AddPeer(p Peer, handler CheckInHandler) {
	t.mu.Lock()
	n, known := t.nodes.Get(p.PeerNodeID)
	if !known {
		n = &peerNode{wakefulness: NewPeerWakefulness(t.clock)}
	}
	was := n.registration != nil
	if !was {
		t.nodes.Delete(p.PeerNodeID) // a new registration goes to the end
		t.nodes.Set(p.PeerNodeID, n)
	}
	n.registration = &peerRegistration{peer: p.clone(), handler: handler}
	if !was {
		n.wakefulness.resume()
	}
	t.mu.Unlock()
	if !was {
		n.wakefulness.tell()
		t.fed.Emit(t.logger, "icd.peer.observer_failed", "peer_fed", p.PeerNodeID)
	}
}

// SetPendingKey lets the peer use either key while a refresh is under way:
// whether it took the new one is not known before the confirmation, which can
// get lost (FabricIcd.ts:86-88, Core §4.22.3.4, §9.16.7.1).
func (t *PeerTable) SetPendingKey(peerNodeID datatype.NodeID, key []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	reg := t.registered(peerNodeID)
	if reg == nil {
		return fmt.Errorf("%w: %#x", ErrUnknownPeer, peerNodeID)
	}
	reg.peer.PendingKey = bytes.Clone(key)
	return nil
}

// RefreshNeeded says whether the key's counter is far enough on for a new key.
// Ask right before the refresh, since one may have been completed since
// (FabricIcd.ts:96-99).
func (t *PeerTable) RefreshNeeded(peerNodeID datatype.NodeID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	reg := t.registered(peerNodeID)
	return reg != nil && checkin.RefreshNeededAt(reg.peer.LastOffset)
}

// ConfirmKey ends a key refresh with the peer's answer. The peer may have used
// the new key for a Check-In already; then the key is in place and only its
// CounterStart is corrected, unless the last counter lies before counterStart.
// false is an answer about neither of the peer's keys (FabricIcd.ts:113-136).
func (t *PeerTable) ConfirmKey(peerNodeID datatype.NodeID, key []byte, counterStart uint32) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	reg := t.registered(peerNodeID)
	if reg == nil {
		return false, fmt.Errorf("%w: %#x", ErrUnknownPeer, peerNodeID)
	}
	p := &reg.peer
	if p.PendingKey != nil && bytes.Equal(p.PendingKey, key) {
		p.Key, p.PendingKey, p.CounterStart, p.LastOffset = bytes.Clone(key), nil, counterStart, 0
		return true, nil
	}
	if !bytes.Equal(p.Key, key) {
		return false, nil
	}
	last := p.CounterStart + p.LastOffset
	v := checkin.ValidateCounter(last, counterStart, 0)
	if v.RefreshNeeded {
		t.logger.Info("icd.peer.keep_checkin_baseline", slog.Uint64("node_id", uint64(peerNodeID)),
			slog.Uint64("counter_start", uint64(counterStart)), slog.Uint64("last_counter", uint64(last)))
		return true, nil
	}
	p.CounterStart, p.LastOffset = counterStart, v.Offset
	return true, nil
}

// PeerFor returns a copy of the peer's registration (FabricIcd.ts:146-148).
func (t *PeerTable) PeerFor(peerNodeID datatype.NodeID) (Peer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	reg := t.registered(peerNodeID)
	if reg == nil {
		return Peer{}, false
	}
	return reg.peer.clone(), true
}

// WakefulnessFor returns a registered peer's wakefulness, nil for a peer
// not registered (FabricIcd.ts:151-153).
func (t *PeerTable) WakefulnessFor(peerNodeID datatype.NodeID) *PeerWakefulness {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n, ok := t.nodes.Get(peerNodeID); ok && n.registration != nil {
		return n.wakefulness
	}
	return nil
}

// DeletePeer suspends the peer's wakefulness and keeps it, for a registration
// that comes back (FabricIcd.ts:159-163).
func (t *PeerTable) DeletePeer(peerNodeID datatype.NodeID) {
	t.mu.Lock()
	n, ok := t.nodes.Get(peerNodeID)
	ended := ok && n.registration != nil
	if ended {
		n.registration = nil
		n.wakefulness.suspend()
	}
	t.mu.Unlock()
	if ended {
		n.wakefulness.tell()
	}
}

// RemovePeer forgets the node altogether, for one that is off the fabric
// (FabricIcd.ts:166-170).
func (t *PeerTable) RemovePeer(peerNodeID datatype.NodeID) {
	t.mu.Lock()
	n, ok := t.nodes.Delete(peerNodeID)
	if ok {
		n.wakefulness.close()
	}
	t.mu.Unlock()
	if ok {
		n.wakefulness.tell()
	}
}

// NotePeerActive records a message received from the peer
// (FabricIcd.ts:173-175).
func (t *PeerTable) NotePeerActive(peerNodeID datatype.NodeID) {
	t.mu.Lock()
	n, ok := t.nodes.Get(peerNodeID)
	t.mu.Unlock()
	if ok {
		n.wakefulness.NoteActive()
	}
}

// HasPeers reports a registered peer (FabricIcd.ts:177-179).
func (t *PeerTable) HasPeers() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for n := range t.nodes.Values() {
		if n.registration != nil {
			return true
		}
	}
	return false
}

// Close tears the table down for shutdown: every wakefulness's timers stop
// and the peers go; nothing is unpersisted (FabricIcd.ts:185-192).
func (t *PeerTable) Close() {
	t.mu.Lock()
	nodes := slices.Collect(t.nodes.Values())
	t.nodes.Clear()
	for _, n := range nodes {
		n.wakefulness.close()
	}
	t.mu.Unlock()
	for _, n := range nodes {
		n.wakefulness.tell()
	}
}

// ProcessCheckIn is given every Check-In the node receives. No field names the
// sender, so each peer's keys are tried, the pending one of a refresh too; if
// that one fits, the refresh is over. true means that a peer was found, false
// that the message is somebody else's. A counter that is not new is a replay:
// nothing happens, but the result is true. For a new one the handler runs
// last, when counter and wakefulness are up to date.
//
// Mirrors matter.js FabricIcd.ts:207-272 (processCheckIn, #decrypt; Core
// §4.22.4.2). An error that is not a failed decryption — a key that is not 16
// bytes — is returned, as matter.js rethrows it (:266-268).
func (t *PeerTable) ProcessCheckIn(payload []byte) (bool, error) {
	t.mu.Lock()
	ids := slices.Collect(t.nodes.Keys())
	t.mu.Unlock()
	for _, id := range ids {
		t.mu.Lock()
		reg := t.registered(id)
		if reg == nil {
			t.mu.Unlock()
			continue
		}
		p := reg.peer.clone()
		t.mu.Unlock()
		counter, threshold, key, decoded, err := t.decrypt(p, payload)
		if err != nil {
			return false, err
		}
		if !decoded {
			continue
		}
		t.mu.Lock()
		n, ok := t.nodes.Get(id)
		if !ok || n.registration == nil {
			t.mu.Unlock()
			continue
		}
		cur, handler := &n.registration.peer, n.registration.handler
		var v checkin.Validation
		underPendingKey := false
		switch {
		case bytes.Equal(key, cur.Key):
			v = checkin.ValidateCounter(counter, cur.CounterStart, cur.LastOffset)
			if !v.Valid {
				t.mu.Unlock()
				t.logger.Info("icd.peer.replayed_checkin", slog.Uint64("node_id", uint64(id)))
				return true, nil
			}
		case cur.PendingKey != nil && bytes.Equal(key, cur.PendingKey):
			// One counter serves all keys of a peer, so the old key's last
			// value is the least the first one under the new key can be.
			start := cur.CounterStart + cur.LastOffset
			v = checkin.ValidateCounter(counter, start, 0)
			if !v.Valid || v.RefreshNeeded {
				t.mu.Unlock()
				t.logger.Info("icd.peer.replayed_checkin", slog.Uint64("node_id", uint64(id)))
				return true, nil
			}
			cur.Key, cur.PendingKey, cur.CounterStart = bytes.Clone(key), nil, start
			underPendingKey = true
		default:
			// Neither is the key by now: it was changed in between.
			t.mu.Unlock()
			continue
		}
		cur.LastOffset = v.Offset
		start := cur.CounterStart
		t.mu.Unlock()
		if underPendingKey {
			t.logger.Info("icd.peer.refreshed_key_checkin", slog.Uint64("node_id", uint64(id)),
				slog.Uint64("counter", uint64(counter)), slog.Uint64("counter_start", uint64(start)))
		}
		t.logger.Debug("icd.peer.checkin_accepted", slog.Uint64("node_id", uint64(id)),
			slog.Uint64("counter", uint64(counter)), slog.Uint64("last_offset", uint64(v.Offset)),
			slog.Int("active_mode_threshold", int(threshold)), slog.Bool("under_pending_key", underPendingKey))
		active := time.Duration(threshold) * time.Millisecond
		n.wakefulness.NoteCheckIn(&active)
		if handler != nil { // its panic is logged and goes no further (FabricIcd.ts:244-252)
			observe.Contain(t.logger.With(slog.Uint64("node_id", uint64(id))), "icd.peer.checkin_handler_failed", "check_in",
				func() { handler(ReceivedCheckIn{PeerNodeID: id, Counter: counter, ActiveModeThreshold: threshold}) })
		}
		return true, nil
	}
	return false, nil
}

// decrypt tries the peer's key, then its pending key (FabricIcd.ts:259-272).
func (*PeerTable) decrypt(p Peer, payload []byte) (counter uint32, threshold uint16, key []byte, ok bool, err error) {
	for _, k := range [][]byte{p.Key, p.PendingKey} {
		if k == nil {
			continue
		}
		c, th, derr := checkin.DecodeICD(k, payload)
		if derr == nil {
			return c, th, k, true, nil
		}
		if !errors.Is(derr, checkin.ErrMalformed) {
			return 0, 0, nil, false, derr
		}
	}
	return 0, 0, nil, false, nil
}
