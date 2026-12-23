// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"fmt"
	"log/slog"
	"net"
	"strconv"

	"thingfabric.dev/go-fabric/internal/portbind"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// TCPConfig selects the Matter TCP transport (ADR 0019). Incoming opens
// a TCP listener on the UDP socket's port; Outgoing declares that this
// node may open TCP connections itself. Both are advertised in the
// operational record's T key (bit 1 client, bit 2 server), which is
// absent when neither is set. The zero value is TCP off — matter.js NetworkServer.resolveTcpConfig with
// nothing configured (NetworkServer.ts:276-291 at effbe2151) — and leaves the bridge
// exactly as it was before TCP existed.
type TCPConfig struct {
	// Incoming accepts TCP connections (the "tcpServer" role).
	Incoming bool
	// Outgoing may open TCP connections (the "tcpClient" role).
	Outgoing bool
	// MaxInboundConnections is the most inbound connections the TCP
	// listener holds in all, whatever their source addresses; at the
	// bound a new connection takes the place of the held one idle longest
	// (no message received or sent for the longest time) among those that
	// carried no traffic within the secure session's idle timeout (5
	// minutes), or is closed when every held one did. Zero is the
	// device's default, tcp.MaxInboundConnections (4, connectedhomeip's
	// CHIP_CONFIG_MAX_ACTIVE_TCP_CONNECTIONS); a negative value is refused
	// by [New]. A bridge that several controllers reach over TCP may raise
	// it.
	MaxInboundConnections int
}

// maxInboundConnections is the listener's total bound t selects: the
// configured one, tcp.MaxInboundConnections for zero.
func (t TCPConfig) maxInboundConnections() int {
	if t.MaxInboundConnections == 0 {
		return tcp.MaxInboundConnections
	}
	return t.MaxInboundConnections
}

// maxPortAssignmentRetries bounds the attempts to find a port free for
// both UDP and TCP when the port is auto-assigned. Mirrors matter.js
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:54
// (MAX_PORT_ASSIGNMENT_RETRIES = 10), applied only to an auto-assigned
// port (:165), at effbe2151.
const maxPortAssignmentRetries = 10

// tcpListen is the TCP listener's constructor; a test replaces it to make
// a bind fail (as controller/tcp.go's tcpListen).
var tcpListen = tcp.Listen

// retryAddr is the UDP address of the next attempt after a TCP refusal
// (portbind.RetryAddr); a test replaces it to move the pair off the OS's
// port on every platform.
var retryAddr = portbind.RetryAddr

// openTransports binds the UDP socket and, with TCP incoming, the TCP
// listener on the same port. Mirrors matter.js
// ServerNetworkRuntime.ts:211-232: the TCP transport listens on the UDP
// interface's port; when that port is taken for TCP and the port was
// auto-assigned, both sockets are closed and the pair is tried again.
// "Taken" is portbind.Taken: the port in use, and on Windows also a port
// excluded for TCP (WSAEACCES), a divergence recorded in
// notes/parity/by_design.md (#732). After such an exclusion the next
// pair's UDP socket binds a random port of the dynamic range
// (portbind.RetryAddr), and a UDP bind that finds that port taken is an
// attempt too (#784).
func (b *Bridge) openTransports() (udpListener *udp.Listener, tcpListener *tcp.Listener, err error) {
	if open := b.cfg.OpenListener; open != nil {
		udpListener, err = open()
		return udpListener, nil, err
	}
	udpCfg := udp.Config{LocalAddr: b.cfg.Listen, PreferIPv4: b.cfg.PreferIPv4, Logger: b.logger}
	if !b.cfg.TCP.Incoming {
		udpListener, err = udp.New(udpCfg)
		return udpListener, nil, err
	}
	attempts := 1
	if autoAssignedPort(b.cfg.Listen) {
		attempts = maxPortAssignmentRetries
	}
	var refused error // the TCP refusal that moved the pair off the OS's port
	for attempt := 1; ; attempt++ {
		udpListener, err = udp.New(udpCfg)
		if err != nil {
			if refused == nil || !portbind.Taken(err) || attempt >= attempts {
				return nil, nil, err
			}
			b.logger.Info("matter.udp.port_in_use",
				slog.String("listen", udpCfg.LocalAddr),
				slog.Int("attempt", attempt),
				slog.Int("max_attempts", attempts),
				slog.Any("err", err))
			udpCfg.LocalAddr = retryAddr(b.cfg.Listen, refused)
			continue
		}
		port := udpListener.LocalAddr().Port
		tcpListener, err = tcpListen(tcp.Config{
			LocalAddr:  tcpBindAddr(b.cfg.Listen, b.cfg.PreferIPv4, port),
			PreferIPv4: b.cfg.PreferIPv4,
			Logger:     b.logger,
			Clock:      b.clk(),

			MaxInboundConnections: b.cfg.TCP.maxInboundConnections(),
		})
		if err == nil {
			return udpListener, tcpListener, nil
		}
		_ = udpListener.Close()
		if !portbind.Taken(err) || attempt >= attempts {
			return nil, nil, fmt.Errorf("tcp: %w", err)
		}
		b.logger.Info("matter.tcp.port_in_use",
			slog.Int("port", port),
			slog.Int("attempt", attempt),
			slog.Int("max_attempts", attempts),
			slog.Any("err", err))
		udpCfg.LocalAddr, refused = retryAddr(b.cfg.Listen, err), nil
		if udpCfg.LocalAddr != b.cfg.Listen {
			refused = err
		}
	}
}

// autoAssignedPort reports whether listen leaves the port to the OS.
func autoAssignedPort(listen string) bool {
	if listen == "" {
		return false
	}
	_, port, err := net.SplitHostPort(listen)
	return err == nil && port == "0"
}

// tcpBindAddr is the TCP bind address beside a UDP socket bound per
// listen: the same host, the UDP socket's port.
func tcpBindAddr(listen string, preferIPv4 bool, port int) string {
	host := ""
	if listen != "" {
		if h, _, err := net.SplitHostPort(listen); err == nil {
			host = h
		}
	}
	if host == "" {
		host = "::"
		if preferIPv4 {
			host = "0.0.0.0"
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}
