// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"thingfabric.dev/go-fabric/internal/portbind"
	"thingfabric.dev/go-fabric/internal/versiontest"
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
		cfg:    Config{Version: versiontest.Profile(), Listen: listen, TCP: TCPConfig{Incoming: true}},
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
	// More than three where the system refuses the port it gave the UDP
	// socket for TCP, as Windows does in an excluded block.
	if len(f.asked) < 3 {
		t.Fatalf("TCP binds %v, want 3 or more (two taken, one bound)", f.asked)
	}
	if got, want := tcpL.Addr().Port, udpL.LocalAddr().Port; got != want {
		t.Fatalf("TCP port %d, UDP port %d", got, want)
	}
	if last := f.asked[len(f.asked)-1]; last != "[::1]:"+strconv.Itoa(udpL.LocalAddr().Port) {
		t.Fatalf("last bind asked for %s", last)
	}
}

// TestOpenTransportsGivesUpOnATakenPair: the retries are bounded by
// maxPortAssignmentRetries, and an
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

// setRetryAddr replaces the bridge's retry address until the test ends
// and records the refusals it was asked about.
func setRetryAddr(t *testing.T, next func(call int) string) *[]error {
	t.Helper()
	var asked []error
	old := retryAddr
	retryAddr = func(_ string, err error) string {
		asked = append(asked, err)
		return next(len(asked))
	}
	t.Cleanup(func() { retryAddr = old })
	return &asked
}

// freePort is a port that binds for UDP and for TCP on the IPv6 loopback
// and that no socket of this test holds. Windows may give a UDP socket a port
// out of a block it refuses for TCP; the next try is then a port of the
// dynamic range by chance, not the neighbour the system would name.
func freePort(t *testing.T) int {
	t.Helper()
	port := 0
	var last error
	for range 50 {
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv6loopback, Port: port})
		if err == nil {
			got := u.LocalAddr().(*net.UDPAddr).Port
			var l *net.TCPListener
			l, err = net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv6loopback, Port: got})
			_ = u.Close()
			if err == nil {
				_ = l.Close()
				return got
			}
		}
		last, port = err, 49152+rand.IntN(65536-49152)
	}
	t.Fatalf("no port of the IPv6 loopback binds for UDP and TCP: %v", last)
	return 0
}

// TestOpenTransportsLeavesAnExcludedBlock: when the refusal moves the
// pair off the OS's port (portbind.RetryAddr, on Windows after
// WSAEACCES, #784), the next UDP socket binds the address RetryAddr
// names and the TCP listener its twin.
func TestOpenTransportsLeavesAnExcludedBlock(t *testing.T) {
	port := freePort(t)
	f := &failingTCPListen{fail: 1, err: syscall.EADDRINUSE}
	setTCPListen(t, f.listen)
	asked := setRetryAddr(t, func(int) string { return "[::1]:" + strconv.Itoa(port) })
	udpL, tcpL, err := transportsBridge("[::1]:0").openTransports()
	if err != nil {
		t.Fatalf("openTransports: %v", err)
	}
	defer func() { _ = tcpL.Close(); _ = udpL.Close() }()
	if got := udpL.LocalAddr().Port; got != port {
		t.Fatalf("UDP on port %d, want the retry address's %d", got, port)
	}
	if len(f.asked) != 2 || f.asked[1] != "[::1]:"+strconv.Itoa(port) {
		t.Fatalf("TCP binds %v, want the refused one and [::1]:%d", f.asked, port)
	}
	if len(*asked) != 1 || !errors.Is((*asked)[0], syscall.EADDRINUSE) {
		t.Fatalf("retry address asked about %v, want the one TCP refusal", *asked)
	}
}

// TestOpenTransportsCountsATakenRetryPort: a retry address whose port is
// taken for UDP is an attempt: the next one asks RetryAddr again, with the
// TCP refusal that moved the pair, and the attempts stay bounded by
// maxPortAssignmentRetries.
func TestOpenTransportsCountsATakenRetryPort(t *testing.T) {
	held, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Fatalf("binding on the IPv6 loopback: %v", err)
	}
	defer func() { _ = held.Close() }()
	heldAddr := held.LocalAddr().String()

	t.Run("taken once", func(t *testing.T) {
		port := freePort(t)
		f := &failingTCPListen{fail: 1, err: syscall.EADDRINUSE}
		setTCPListen(t, f.listen)
		asked := setRetryAddr(t, func(call int) string {
			if call == 1 {
				return heldAddr
			}
			return "[::1]:" + strconv.Itoa(port)
		})
		udpL, tcpL, err := transportsBridge("[::1]:0").openTransports()
		if err != nil {
			t.Fatalf("openTransports: %v", err)
		}
		defer func() { _ = tcpL.Close(); _ = udpL.Close() }()
		if got := udpL.LocalAddr().Port; got != port {
			t.Fatalf("UDP on port %d, want %d after the taken %s", got, port, heldAddr)
		}
		if len(*asked) != 2 || !errors.Is((*asked)[1], syscall.EADDRINUSE) {
			t.Fatalf("retry address asked about %v, want the TCP refusal twice", *asked)
		}
		if len(f.asked) != 2 {
			t.Fatalf("TCP binds %v, want 2: none beside the taken UDP port", f.asked)
		}
	})
	t.Run("always taken", func(t *testing.T) {
		f := &failingTCPListen{fail: 1, err: syscall.EADDRINUSE}
		setTCPListen(t, f.listen)
		asked := setRetryAddr(t, func(int) string { return heldAddr })
		udpL, tcpL, err := transportsBridge("[::1]:0").openTransports()
		if err == nil {
			_ = tcpL.Close()
			_ = udpL.Close()
			t.Fatal("openTransports succeeded")
		}
		if !portbind.Taken(err) {
			t.Fatalf("err %v, want the UDP bind's taken port", err)
		}
		if len(*asked) != maxPortAssignmentRetries-1 || len(f.asked) != 1 {
			t.Fatalf("retry addresses %d, TCP binds %d; want %d and 1", len(*asked), len(f.asked), maxPortAssignmentRetries-1)
		}
	})
}
