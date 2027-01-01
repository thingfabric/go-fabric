// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/udp"
)

// An operational socket that failed is opened again after udpReopenFirst, then
// after twice the pause before, udpReopenMost at the longest. A socket that served
// for udpReopenMost begins the pauses anew.
const (
	udpReopenFirst = time.Second
	udpReopenMost  = time.Minute
)

// ErrUDPReceiveStopped says that the operational UDP socket no longer receives: its
// reads failed for good and it is not open again yet ([Bridge.NetworkErr]).
var ErrUDPReceiveStopped = errors.New("bridge: the operational UDP socket stopped receiving")

// errReopenedElsewhere is the failure of a reopening whose socket has another port
// than the one the node announces.
var errReopenedElsewhere = errors.New("bridge: the new operational UDP socket has another port than the first")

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
// nothing is known to be wrong: [ErrUDPReceiveStopped] while the operational socket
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
	// The handlers a failed socket had dispatched belong to the run too.
	var handlers sync.WaitGroup
	defer func() {
		handlers.Wait()
		close(done)
	}()
	var pause time.Duration
	for {
		began := b.clk().Now()
		err := l.ServeOrdered(ctx, message.SessionOrderKey, b.handleOrderedDatagram)
		// The listener's own close ends Serve with nil: the run is over.
		if err == nil || ctx.Err() != nil {
			return
		}
		if b.clk().Now().Sub(began) >= udpReopenMost {
			pause = 0
		}
		failed := l
		b.udpServe.setFailure(fmt.Errorf("%w: %w", ErrUDPReceiveStopped, err))
		pause = nextUDPPause(pause)
		b.logger.WarnContext(ctx, "matter.udp.serve.exit", slog.Any("err", err), slog.Duration("retry_in", pause))
		// Closed before the next is opened: it may still hold the address.
		_ = failed.Close()
		handlers.Go(func() { _ = failed.WaitIdle(context.WithoutCancel(ctx)) })
		if l, pause = b.reopenUDP(ctx, failed, pause); l == nil {
			return
		}
	}
}

// reopenUDP waits pause and puts a new socket in the place of failed, trying again
// after growing pauses. It returns the socket and the last pause, nil when the run
// ended first.
func (b *Bridge) reopenUDP(ctx context.Context, failed *udp.Listener, pause time.Duration) (*udp.Listener, time.Duration) {
	level := slog.LevelWarn
	for {
		if !clock.Sleep(b.clk(), pause, ctx.Done()) {
			return nil, 0
		}
		next, err := b.openUDPAgain(failed)
		if err == nil {
			if !b.replaceListener(failed, next) {
				_ = next.Close()
				return nil, 0
			}
			b.logger.InfoContext(ctx, "matter.udp.reopened", slog.String("listen", next.LocalAddr().String()))
			return next, pause
		}
		pause = nextUDPPause(pause)
		// The first failure of a streak is the news, its repeats are not.
		b.logger.Log(ctx, level, "matter.udp.reopen_failed", slog.Any("err", err), slog.Duration("retry_in", pause))
		level = slog.LevelDebug
	}
}

// nextUDPPause is the pause after one of d, 0 for none yet.
func nextUDPPause(d time.Duration) time.Duration {
	return min(max(2*d, udpReopenFirst), udpReopenMost)
}

// openUDPAgain opens the address of failed, which is closed: through the host's
// opener when it opened that one. The port stays what the DNS-SD records and the
// TCP listener have.
func (b *Bridge) openUDPAgain(failed *udp.Listener) (*udp.Listener, error) {
	was := failed.LocalAddr()
	open := b.cfg.OpenListener
	if open == nil {
		open = func() (*udp.Listener, error) {
			return udp.New(udp.Config{LocalAddr: was.String(), PreferIPv4: b.cfg.PreferIPv4, Logger: b.logger})
		}
	}
	next, err := open()
	if err != nil {
		return nil, err
	}
	if addr := next.LocalAddr(); addr == nil || was == nil || addr.Port != was.Port {
		_ = next.Close()
		return nil, fmt.Errorf("%w: %v, not %v", errReopenedElsewhere, addr, was)
	}
	return next, nil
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
