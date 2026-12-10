// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"thingfabric.dev/go-fabric/transport/tcp"
)

// failingTCPListen makes the first fail TCP binds return err and records
// the addresses every bind asked for; the rest bind for real.
type failingTCPListen struct {
	fail  int
	err   error
	mu    sync.Mutex
	asked []string
}

func (f *failingTCPListen) listen(cfg tcp.Config) (*tcp.Listener, error) {
	f.mu.Lock()
	f.asked = append(f.asked, cfg.LocalAddr)
	n := len(f.asked)
	f.mu.Unlock()
	if n <= f.fail {
		return nil, fmt.Errorf("tcp: listen %s: %w", cfg.LocalAddr, f.err)
	}
	return tcp.Listen(cfg)
}

// setTCPListen replaces the bridge's TCP constructor until the test ends;
// a test that calls it does not run in parallel.
func setTCPListen(t *testing.T, fn func(tcp.Config) (*tcp.Listener, error)) {
	t.Helper()
	old := tcpListen
	tcpListen = fn
	t.Cleanup(func() { tcpListen = old })
}

func transportsBridge(listen string) *Bridge {
	return &Bridge{
		cfg:    Config{Listen: listen, TCP: TCPConfig{Incoming: true}},
		logger: slog.New(slog.DiscardHandler),
	}
}

// TestOpenTransportsRetriesATakenPair: with an auto-assigned port, a TCP
// bind that fails as taken (portbind.Taken — EADDRINUSE here, on Windows
// also WSAEADDRINUSE and WSAEACCES, #732) closes the UDP socket and binds
// the pair again, up to maxPortAssignmentRetries times
// (ServerNetworkRuntime.ts:165, :220); the pair that binds shares one
// port.
func TestOpenTransportsRetriesATakenPair(t *testing.T) {
	f := &failingTCPListen{fail: 2, err: syscall.EADDRINUSE}
	setTCPListen(t, f.listen)
	udpL, tcpL, err := transportsBridge("[::1]:0").openTransports()
	if err != nil {
		t.Fatalf("binding on the IPv6 loopback: %v", err)
	}
	defer func() { _ = tcpL.Close(); _ = udpL.Close() }()
	if len(f.asked) != 3 {
		t.Fatalf("TCP binds %v, want 3 (two taken, one bound)", f.asked)
	}
	if got, want := tcpL.Addr().Port, udpL.LocalAddr().Port; got != want {
		t.Fatalf("TCP port %d, UDP port %d", got, want)
	}
	if f.asked[2] != "[::1]:"+strconv.Itoa(udpL.LocalAddr().Port) {
		t.Fatalf("last bind asked for %s", f.asked[2])
	}
}

// TestOpenTransportsGivesUpOnATakenPair: the retries are bounded by
// maxPortAssignmentRetries, a configured port is not retried, and an
// error that is not "taken" is returned at once — each wrapped, so the
// cause stays visible.
func TestOpenTransportsGivesUpOnATakenPair(t *testing.T) {
	for _, tc := range []struct {
		name, listen string
		err          error
		wantBinds    int
	}{
		{"auto-assigned, always taken", "[::1]:0", syscall.EADDRINUSE, maxPortAssignmentRetries},
		{"auto-assigned, not taken", "[::1]:0", errors.New("listen failed"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &failingTCPListen{fail: 1 << 30, err: tc.err}
			setTCPListen(t, f.listen)
			udpL, tcpL, err := transportsBridge(tc.listen).openTransports()
			if err == nil {
				_ = tcpL.Close()
				_ = udpL.Close()
				t.Fatal("openTransports succeeded")
			}
			if len(f.asked) == 0 {
				t.Fatalf("binding on the IPv6 loopback: %v", err)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("err %v, want it to wrap %v", err, tc.err)
			}
			if len(f.asked) != tc.wantBinds {
				t.Fatalf("TCP binds %d, want %d", len(f.asked), tc.wantBinds)
			}
		})
	}
}

// TestOpenTransportsKeepsAConfiguredPort: a configured port is the host's
// choice; a taken TCP twin fails the start without a second pair
// (ServerNetworkRuntime.ts:165, maxPortRetries 1 for a given port).
func TestOpenTransportsKeepsAConfiguredPort(t *testing.T) {
	probe := transportsBridge("[::1]:0")
	probe.cfg.TCP.Incoming = false
	udpL, _, err := probe.openTransports()
	if err != nil {
		t.Fatalf("binding on the IPv6 loopback: %v", err)
	}
	port := udpL.LocalAddr().Port
	if err := udpL.Close(); err != nil {
		t.Fatal(err)
	}
	f := &failingTCPListen{fail: 1 << 30, err: syscall.EADDRINUSE}
	setTCPListen(t, f.listen)
	if u, tl, err := transportsBridge("[::1]:" + strconv.Itoa(port)).openTransports(); err == nil {
		_ = tl.Close()
		_ = u.Close()
		t.Fatal("openTransports succeeded")
	} else if len(f.asked) > 1 {
		t.Fatalf("TCP binds %d on a configured port, want at most 1 (%v)", len(f.asked), err)
	}
}
