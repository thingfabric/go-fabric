// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Errors.
var (
	// ErrServiceNotFound is returned by Withdraw when the instance name
	// was never published.
	ErrServiceNotFound = errors.New("mdns: service not found")
	// ErrReceiveStopped wraps the read error that ended a receive loop of
	// the [Responder] for good ([Advertiser.Err]): queries on that address
	// family go unanswered until the advertiser is replaced.
	ErrReceiveStopped = errors.New("mdns: receive loop stopped")
)

// Advertiser is the runtime surface a bridge component holds onto.
// Implementations vary in how they push records onto the wire — the
// production [Responder] announces each service's records and answers
// for them on UDP/5353; [Noop] only records the services in memory and
// puts nothing on the network, which is what tests and the boot phase
// before the network stack is up want.
//
// The broadcast events are part of the contract: the node and the bridge
// call them on every advertiser, so a wrapper that forwards them keeps the
// broadcast schedule and one that does not states so in its own methods.
// An advertiser without a schedule implements them empty, as [Noop] does.
type Advertiser interface {
	// Publish announces (or re-announces) svc. Replaces an existing
	// record with the same InstanceName + ServiceType.
	Publish(ctx context.Context, svc Service) error
	// Withdraw retracts the record. Implementations send a
	// "goodbye" packet (TTL=0) before deleting their local copy
	// when the underlying transport supports it.
	Withdraw(ctx context.Context, instanceName, serviceType string) error
	// Active lists the currently published service records.
	Active() []Service
	// Enabled is true when the advertiser publishes on the network,
	// false for one that only keeps its records ([Noop]).
	Enabled() bool
	// TriggerReannounce announces every published service now, outside
	// the broadcast schedule: the host saw a link change.
	TriggerReannounce(ctx context.Context)
	// ServiceConnected says a client connected to the service: its
	// broadcast schedule ends; the service keeps answering queries.
	ServiceConnected(instanceName, serviceType string)
	// ServiceDisconnected says no client connection to the service is
	// left: its broadcast schedule runs again.
	ServiceDisconnected(instanceName, serviceType string)
	// ServiceRetransmission says a message to a client of the service was
	// retransmitted: the service broadcasts once unless it already does.
	ServiceRetransmission(instanceName, serviceType string)
	// Err is the failure that stopped the advertiser's network path for
	// good — a receive loop that gave up ([ErrReceiveStopped]) — and nil
	// while it serves. It does not clear: the owner reports it and
	// replaces the advertiser.
	Err() error
	// Close tears down the advertiser. Idempotent.
	Close() error
}

// Noop is an advertiser that just records published services in
// memory. Used by tests and by the daemon during the boot phase
// before the network stack is up.
type Noop struct {
	// mu guards items and order.
	mu    sync.RWMutex
	items map[string]Service
	// order is the publish order of items' keys; a re-published key keeps
	// its place. Active lists in this order, as [Responder.Active] does.
	order []string
}

// NewNoop returns an empty no-op advertiser.
func NewNoop() *Noop {
	return &Noop{items: make(map[string]Service)}
}

// Publish implements [Advertiser].
func (n *Noop) Publish(_ context.Context, svc Service) error {
	if err := svc.Validate(); err != nil {
		return err
	}
	key := noopKey(svc.InstanceName, svc.ServiceType)
	n.mu.Lock()
	if _, replacing := n.items[key]; !replacing {
		n.order = append(n.order, key)
	}
	n.items[key] = svc
	n.mu.Unlock()
	return nil
}

// Withdraw implements [Advertiser].
func (n *Noop) Withdraw(_ context.Context, instanceName, serviceType string) error {
	key := noopKey(instanceName, serviceType)
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.items[key]; !ok {
		return fmt.Errorf("%w: %s/%s", ErrServiceNotFound, instanceName, serviceType)
	}
	delete(n.items, key)
	n.order = slices.DeleteFunc(n.order, func(k string) bool { return k == key })
	return nil
}

// Active implements [Advertiser]. It lists in publish order, a
// re-published service in its first place, as [Responder.Active] does.
func (n *Noop) Active() []Service {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]Service, 0, len(n.order))
	for _, k := range n.order {
		out = append(out, n.items[k])
	}
	return out
}

// Enabled implements [Advertiser]: a Noop advertiser publishes nothing.
func (n *Noop) Enabled() bool { return false }

// TriggerReannounce implements [Advertiser]: nothing is on the network to
// announce.
func (n *Noop) TriggerReannounce(context.Context) {}

// ServiceConnected implements [Advertiser]: Noop runs no broadcast
// schedule.
func (n *Noop) ServiceConnected(string, string) {}

// ServiceDisconnected implements [Advertiser]: Noop runs no broadcast
// schedule.
func (n *Noop) ServiceDisconnected(string, string) {}

// ServiceRetransmission implements [Advertiser]: Noop runs no broadcast
// schedule.
func (n *Noop) ServiceRetransmission(string, string) {}

// Err implements [Advertiser]: Noop has no network path to fail.
func (n *Noop) Err() error { return nil }

// Close implements [Advertiser]. No-op for the no-op advertiser; the
// in-memory map drops out of scope with the receiver.
func (n *Noop) Close() error { return nil }

var _ Advertiser = (*Noop)(nil)

// noopKey builds the map key from instance + service type.
func noopKey(instance, serviceType string) string {
	return instance + "|" + serviceType
}

// IsEnabled reports whether a publishes on the network: a.Enabled(), false
// for nil.
func IsEnabled(a Advertiser) bool { return a != nil && a.Enabled() }
