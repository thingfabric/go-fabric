// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"time"
)

// DeliveryKind classifies a [Delivery].
type DeliveryKind uint8

// The kinds of [Delivery].
const (
	// DeliverNow: the request goes out at once to a node that is awake, as
	// far as the controller knows.
	DeliverNow DeliveryKind = iota + 1
	// DeliverHeld: the request waits for a registered LIT node that sleeps,
	// and goes out when it wakes.
	DeliverHeld
	// DeliverSleepy: the request goes out at once to a node that sleeps
	// between messages and gives the controller no sign of when it is
	// awake, so its answer may come late. It is an ICD, or a Thread sleepy
	// end device, that the controller holds no request for.
	DeliverSleepy
)

func (k DeliveryKind) String() string {
	switch k {
	case DeliverNow:
		return "now"
	case DeliverHeld:
		return "held"
	case DeliverSleepy:
		return "sleepy"
	}
	return "unknown"
}

// Delivery tells what would become of a request to a node ([Node.Delivery]).
type Delivery struct {
	Kind DeliveryKind
	// CheckIn is, for DeliverHeld, the time the node should report itself
	// awake by ([ICDClient.NextExpectedCheckIn]); the zero time when nothing
	// tells it, as under a subscription or once that time is past.
	CheckIn time.Time
	// Limit is, for DeliverHeld, how long the request is held at most before
	// it fails with [*ICDPeerAsleepError]. For the other kinds it is about
	// when a request the node does not answer at all is given up, computed
	// from the node's session parameters and the repetitions of both sides
	// (client/interaction PeerLimits.ResponseTime); when the node has no session,
	// what is left of the connection timeout comes on top. The time a
	// request waits for a slot of its network profile does not count. It is
	// 0 for a node without a peer.
	Limit time.Duration
}

// Delivery tells what would become of a read, write or invoke sent to the
// node under ctx now. It sends nothing.
//
// A node is DeliverHeld exactly when [Node.Read] would wait for it, and
// Limit is then that wait ([WithICDAwaitTimeout] on ctx, else
// NextCheckInWithin of its [ICDClient.Wakefulness]). A node that is no LIT
// peer of ours gives no wake signal: for it only the end of the attempt is
// known, not the time it wakes.
func (n *Node) Delivery(ctx context.Context) Delivery {
	awaited := false
	if n.icd != nil {
		if w := n.icd.Wakefulness(); w != nil && w.RequiresAwait() {
			awaited = true
			if limit, held := icdHold(ctx, w); held {
				due, _ := w.NextCheckInDue()
				return Delivery{Kind: DeliverHeld, CheckIn: due, Limit: limit}
			}
		}
	}
	d := Delivery{Kind: DeliverNow}
	if p := n.Properties(); !awaited && (p.IntermittentlyConnected || p.ThreadSleepyEndDevice) {
		d.Kind = DeliverSleepy
	}
	n.mu.RLock()
	ia, bound := n.ia, n.boundPeer
	n.mu.RUnlock()
	if ia == nil {
		return d
	}
	limits := ia.Provider().Limits()
	// The provider takes the node as active; the bound of one that sleeps is
	// that of its idle interval.
	limits.PeerActive = d.Kind == DeliverNow
	d.Limit = limits.ResponseTime(0, true)
	if bound != nil && !bound.HasSession() && n.owner != nil {
		d.Limit += max(0, n.owner.cfg.Peers.Timing().DefaultConnectionTimeout-bound.TimeOffline())
	}
	return d
}
