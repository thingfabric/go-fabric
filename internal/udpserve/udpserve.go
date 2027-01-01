// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package udpserve keeps a role's UDP socket receiving: a socket that failed for
// good is opened again after a pause, until the role ends. [Loop] is the receive
// loop, for the bridge, which keeps its socket itself; [Socket] is a socket that
// sends and receives through whichever listener is the current one, for the roles
// that hand theirs on.
package udpserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/udp"
)

// A socket that failed is opened again after ReopenFirst, then after twice the
// pause before, ReopenMost at the longest. One that served for ReopenMost begins
// the pauses anew.
const (
	ReopenFirst = time.Second
	ReopenMost  = time.Minute
)

// errOtherPort is the failure of a reopening whose socket has another port than
// the one the role announces.
var errOtherPort = errors.New("udpserve: the new UDP socket has another port than the first")

// Opener opens the socket that takes the place of failed, which is closed.
type Opener func(failed *udp.Listener) (*udp.Listener, error)

// Loop is the receive loop of one role. Every field is required.
type Loop struct {
	Clock  clock.Clock
	Logger *slog.Logger
	// Role says in the log whose socket it is.
	Role string
	// Handle takes the datagrams, those of one secure session in arrival order
	// ([message.SessionOrderKey]).
	Handle udp.OrderedHandler
	// Open opens the next socket; an error is tried again.
	Open Opener
	// Down is told why nothing is received, when a socket failed: an error that
	// wraps [udp.ErrReceiveStopped].
	Down func(err error)
	// Replace puts next in the place of failed; false when the role has ended,
	// which leaves next to the loop.
	Replace func(failed, next *udp.Listener) bool
}

// Run receives on l, and on the sockets that replace it, until ctx ends. A socket
// that is closed while ctx lives counts as failed, whoever closed it. Run returns
// once the handlers of the sockets that failed have returned; the last one's are
// the caller's to wait for.
func (r Loop) Run(ctx context.Context, l *udp.Listener) {
	var handlers sync.WaitGroup
	defer handlers.Wait()
	var pause time.Duration
	for {
		began := r.Clock.Now()
		err := l.ServeOrdered(ctx, message.SessionOrderKey, r.Handle)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = net.ErrClosed
		}
		if r.Clock.Now().Sub(began) >= ReopenMost {
			pause = 0
		}
		failed := l
		r.Down(fmt.Errorf("%w: %w", udp.ErrReceiveStopped, err))
		pause = nextPause(pause)
		r.Logger.WarnContext(ctx, "matter.udp.serve.exit",
			slog.String("role", r.Role), slog.Any("err", err), slog.Duration("retry_in", pause))
		// Closed before the next is opened: it may still hold the address.
		_ = failed.Close()
		handlers.Go(func() { _ = failed.WaitIdle(context.WithoutCancel(ctx)) })
		if l, pause = r.reopen(ctx, failed, pause); l == nil {
			return
		}
	}
}

// reopen waits pause and puts a new socket in the place of failed, trying again
// after growing pauses. It returns the socket and the last pause, nil when the role
// ended first.
func (r Loop) reopen(ctx context.Context, failed *udp.Listener, pause time.Duration) (*udp.Listener, time.Duration) {
	level := slog.LevelWarn
	for {
		if !clock.Sleep(r.Clock, pause, ctx.Done()) {
			return nil, 0
		}
		next, err := r.Open(failed)
		if err == nil {
			if !r.Replace(failed, next) {
				_ = next.Close()
				return nil, 0
			}
			r.Logger.InfoContext(ctx, "matter.udp.reopened",
				slog.String("role", r.Role), slog.String("listen", next.LocalAddr().String()))
			return next, pause
		}
		pause = nextPause(pause)
		// The first failure of a streak is the news, its repeats are not.
		r.Logger.Log(ctx, level, "matter.udp.reopen_failed",
			slog.String("role", r.Role), slog.Any("err", err), slog.Duration("retry_in", pause))
		level = slog.LevelDebug
	}
}

// nextPause is the pause after one of d, 0 for none yet.
func nextPause(d time.Duration) time.Duration {
	return min(max(2*d, ReopenFirst), ReopenMost)
}

// SameAddress opens the address of the failed socket: through the host's opener,
// when the host opened that one, else as a kernel socket of cfg, whose LocalAddr is
// not used. Only a socket on the same port is taken, as the DNS-SD record and the
// TCP listener have it.
func SameAddress(host func() (*udp.Listener, error), cfg udp.Config) Opener {
	return func(failed *udp.Listener) (*udp.Listener, error) {
		was := failed.LocalAddr()
		open := host
		if open == nil {
			open = func() (*udp.Listener, error) {
				cfg.LocalAddr = was.String()
				return udp.New(cfg)
			}
		}
		next, err := open()
		if err != nil {
			return nil, err
		}
		if addr := next.LocalAddr(); addr == nil || was == nil || addr.Port != was.Port {
			_ = next.Close()
			return nil, fmt.Errorf("%w: %v, not %v", errOtherPort, addr, was)
		}
		return next, nil
	}
}
