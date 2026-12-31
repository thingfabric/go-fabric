// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"sync"
	"unsafe"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// DefaultEventHistory is the number of events a node keeps
// ([Node.EventHistory]) when [Config].EventHistory is 0.
const DefaultEventHistory = 100

// eventHistoryBytes is what the history may hold for each event it has room
// for: with room for 100 of them, all together at most 1.6 MiB. An event is
// charged as the node's image charges a value ([eventCharge]), so one of a
// hundred elements comes to some 12 KiB. The module's own judgement: a node's
// events are small, and one that fills a message with elements holds a hundred
// times what it sent.
const eventHistoryBytes = 16 << 10

// eventCharge is what an event is charged while it is held: its own struct,
// its value's elements ([imageElementBytes]) and the text and octets in them.
func eventCharge(e *EventData) int {
	charge := int(unsafe.Sizeof(emission{}))
	if e.HasValue {
		charge += nodeCharge(&e.Value)
	}
	return charge
}

func nodeCharge(n *spec.Node) int {
	charge := imageElementBytes + len(n.El.String) + len(n.El.Octets)
	for i := range n.Children {
		charge += nodeCharge(&n.Children[i])
	}
	return charge
}

// RecordedEvent is one event a node's history holds: the event as the peer
// reported it and Decoded, its payload decoded through the event's
// definition — what [Node.OnEvent] receives as value: the raw
// [spec.Node] when the cluster or event has no definition, nil without a
// payload.
type RecordedEvent struct {
	EventData
	Decoded any
	// live is whether the default subscription was active when the report
	// that carried the event arrived.
	live bool
}

// eventHistory is a node's bounded event history: a ring of the newest
// events it delivered, in delivery order, bounded by their number and by what
// they hold ([eventHistoryBytes]). It is memory only and has its
// own lock, so a reader never waits for the node's image.
//
// Ahead of matter.js (notes/parity/by_design.md
// BD-Matter-ClientNodeEventHistory): matter.js's ClientNode emits a peer's
// event to its observers and the ChangeNotificationService and keeps none
// (packages/node/src/node/client/ClientEventEmitter.ts:45-75 at
// 2fc8945be). matterjs-server keeps one global list of the last 25
// events of every node (packages/ws-controller/src/server/
// WebSocketControllerHandler.ts:116, :368-380 at 9df552b).
type eventHistory struct {
	mu   sync.Mutex
	ring []heldEvent
	// first is the slot of the oldest event, count how many there are and
	// bytes the sum of their charges.
	first, count, bytes int
}

// heldEvent is an event of the history with its charge.
type heldEvent struct {
	RecordedEvent
	charge int
}

// newEventHistory is a history of capacity events: 0 is
// DefaultEventHistory, a negative capacity keeps none.
func newEventHistory(capacity int) *eventHistory {
	switch {
	case capacity == 0:
		capacity = DefaultEventHistory
	case capacity < 0:
		capacity = 0
	}
	return &eventHistory{ring: make([]heldEvent, capacity)}
}

// record keeps e and drops the oldest events it has no room for beside it. An
// event larger than the whole history is not kept.
func (h *eventHistory) record(e RecordedEvent) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	charge, limit := eventCharge(&e.EventData), len(h.ring)*eventHistoryBytes
	if charge > limit {
		return
	}
	for h.count == len(h.ring) || h.bytes+charge > limit {
		h.bytes -= h.ring[h.first].charge
		h.ring[h.first] = heldEvent{}
		h.first = (h.first + 1) % len(h.ring)
		h.count--
	}
	h.ring[(h.first+h.count)%len(h.ring)] = heldEvent{RecordedEvent: e, charge: charge}
	h.count++
	h.bytes += charge
}

// clear forgets every event.
func (h *eventHistory) clear() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	clear(h.ring)
	h.first, h.count, h.bytes = 0, 0, 0
}

// query returns the events numbered since or later, oldest first; with
// limit > 0 only the newest limit of them.
func (h *eventHistory) query(since datatype.EventNumber, limit int) []RecordedEvent {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []RecordedEvent
	for i := range h.count {
		e := h.ring[(h.first+i)%len(h.ring)].RecordedEvent
		if e.Number >= since {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// EventHistory returns the events the node delivered to [Node.OnEvent] —
// the default subscription's, its bootstrap read's and the
// newly-commissioned read's — whose number is since or later, oldest
// first; with limit > 0 only the newest limit of them. The history holds
// the newest [Config].EventHistory events (DefaultEventHistory when 0, none
// when negative), fewer when they are large ([eventHistoryBytes] for each on
// average), in memory only: it starts empty when the registry
// builds the node and [Node.Erase] clears it. A host's own Read or
// Subscribe does not reach it. The result is a copy the caller may keep.
//
// matter.js's ClientNode keeps no event history (ClientEventEmitter.ts:45-75
// at 2fc8945be): this is the module's (by_design.md
// BD-Matter-ClientNodeEventHistory), so a UI's event log and a server's
// diagnostics read one source.
func (n *Node) EventHistory(since datatype.EventNumber, limit int) []RecordedEvent {
	return n.events.query(since, limit)
}
