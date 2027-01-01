// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"sync"

	"thingfabric.dev/go-fabric/internal/udpserve"
	"thingfabric.dev/go-fabric/transport/udp"
)

// udpServing is the state of the operational socket's receive loop, a state
// component of the Bridge (ADR 0005, amendment of 2026-12-11). Its fields are
// touched only in this file.
type udpServing struct {
	// mu guards the fields below. It is a leaf lock.
	mu sync.Mutex
	// done closes once the run's loop has ended, nil without a run.
	done chan struct{}
	// failure is why nothing is received now, nil while the socket serves.
	failure error
}

// begin notes a run's loop and returns the channel it closes at its end.
func (u *udpServing) begin() chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.done, u.failure = make(chan struct{}), nil
	return u.done
}

// end takes the loop of the run that ends: what Stop waits for, nil without one.
func (u *udpServing) end() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	done := u.done
	u.done, u.failure = nil, nil
	return done
}

func (u *udpServing) setFailure(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.failure = err
}

func (u *udpServing) err() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.failure
}

// NetworkErr is why controllers do not reach the running bridge now, nil while
// nothing is known to be wrong: [udp.ErrReceiveStopped] while the operational socket
// is down — the bridge opens it again, so the error goes away by itself — and the
// advertiser's [mdns.Advertiser.Err]. Both are joined when both hold.
func (b *Bridge) NetworkErr() error {
	var advertised error
	if b.advertiser != nil {
		advertised = b.advertiser.Err()
	}
	return errors.Join(b.udpServe.err(), advertised)
}

// serveUDP receives on l until ctx ends, and done closes then. A socket that failed
// is replaced by a new one on the same address; the loop ends only with the run.
// Start calls it on a goroutine of its own once b.listener is l.
func (b *Bridge) serveUDP(ctx context.Context, l *udp.Listener, done chan<- struct{}) {
	defer close(done)
	udpserve.Loop{
		Clock: b.clk(), Logger: b.logger, Role: "operational", Handle: b.handleOrderedDatagram,
		Open:    udpserve.SameAddress(b.cfg.OpenListener, udp.Config{PreferIPv4: b.cfg.PreferIPv4, Logger: b.logger}),
		Down:    b.udpServe.setFailure,
		Replace: b.replaceListener,
	}.Run(ctx, l)
}

// replaceListener makes next the run's operational socket and has it join the
// groups; false when the run is over, which leaves next to the caller.
func (b *Bridge) replaceListener(failed, next *udp.Listener) bool {
	next.OnPanicRecovered(b.panicRecovered)
	b.mu.Lock()
	current := b.listener == failed
	if current {
		b.listener = next
	}
	b.mu.Unlock()
	if !current {
		return false
	}
	b.udpServe.setFailure(nil)
	b.stopGroupNetworking()
	b.startGroupNetworking(next)
	// A Stop that took next down meanwhile may have found the former
	// memberships, not these.
	b.mu.RLock()
	current = b.listener == next
	b.mu.RUnlock()
	if !current {
		b.stopGroupNetworking()
	}
	return current
}
