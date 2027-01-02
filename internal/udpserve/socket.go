// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udpserve

import (
	"context"
	"log/slog"
	"net"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// Config is what a [Socket] is built with. Open and Role are required.
type Config struct {
	// Clock times the pauses; nil is the system clock.
	Clock clock.Clock
	// Logger receives the failures; nil is slog.Default().
	Logger *slog.Logger
	// Role says in the log whose socket it is.
	Role string
	// Open opens the next socket after one that failed.
	Open Opener
	// PanicRecovered, when set, is every listener's hook
	// ([udp.Listener.OnPanicRecovered]).
	PanicRecovered func()
}

// Socket is a role's UDP socket: it sends on the listener that is the current one,
// and [Socket.Serve] puts a new one in its place when that failed. Between the two
// a send fails as on a closed listener, and the protocol above sends again. It is
// safe for concurrent use.
type Socket struct {
	cfg Config

	// mu guards the fields below. It is a leaf lock.
	mu      sync.Mutex
	current *udp.Listener
	failure error
	closed  bool
}

// NewSocket returns the socket over l, which it owns from here on.
func NewSocket(l *udp.Listener, cfg Config) *Socket {
	cfg.Clock = clock.Or(cfg.Clock)
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.PanicRecovered != nil {
		l.OnPanicRecovered(cfg.PanicRecovered)
	}
	return &Socket{cfg: cfg, current: l}
}

// Serve hands the datagrams to handle until ctx ends ([Loop.Run]).
func (s *Socket) Serve(ctx context.Context, handle udp.OrderedHandler) {
	Loop{
		Clock: s.cfg.Clock, Logger: s.cfg.Logger, Role: s.cfg.Role,
		Handle: handle, Open: s.cfg.Open, Down: s.down, Replace: s.replace,
	}.Run(ctx, s.listener())
}

func (s *Socket) listener() *udp.Listener {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *Socket) down(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = err
}

// replace makes next the current listener, unless the socket is closed.
func (s *Socket) replace(_, next *udp.Listener) bool {
	if s.cfg.PanicRecovered != nil {
		next.OnPanicRecovered(s.cfg.PanicRecovered)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.current, s.failure = next, nil
	return true
}

// Err is why nothing is received now, nil while the socket serves. It goes away by
// itself once the socket is open again.
func (s *Socket) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure
}

// Send is [udp.Listener.Send] on the current listener.
func (s *Socket) Send(dst *net.UDPAddr, payload []byte) error { return s.listener().Send(dst, payload) }

// SendMulticast is [udp.Listener.SendMulticast] on the current listener.
func (s *Socket) SendMulticast(group net.IP, port int, payload []byte) error {
	return s.listener().SendMulticast(group, port, payload)
}

// LocalAddr is the address the socket is bound to, also while it is closed
// between two listeners.
func (s *Socket) LocalAddr() *net.UDPAddr { return s.listener().LocalAddr() }

// KernelSocket is [udp.Listener.KernelSocket].
func (s *Socket) KernelSocket() bool { return s.listener().KernelSocket() }

// Transport is [route.TransportUDP], as the listener's.
func (s *Socket) Transport() route.Transport { return route.TransportUDP }

// Close closes the current listener for good: no other takes its place.
func (s *Socket) Close() error {
	s.mu.Lock()
	s.closed = true
	l := s.current
	s.mu.Unlock()
	return l.Close()
}
