// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// A datagram longer than the receive buffer, which Windows reports as a read
// error, says nothing about the socket: any number of them in a row neither
// ends the loop nor pauses it, and the datagram after them is handled. The
// run is on a clock that stands still, so a pause would hold it for good.
func TestServeDropsOversizedDatagrams(t *testing.T) {
	t.Parallel()
	const run = 3 * maxConsecutiveReadErrors
	reads := make([]scriptedRead, run, run+1)
	for i := range reads {
		reads[i] = scriptedRead{err: &net.OpError{Op: "read", Net: "udp", Err: os.NewSyscallError("wsarecvfrom", syscall.EMSGSIZE)}}
	}
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		l := NewFromConn(newScriptedConn(append(reads, scriptedRead{data: []byte{0x01, 0x02}})...))
		l.log = slog.New(slog.NewTextHandler(&buf, nil))
		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan int, 1)
		served := make(chan error, 1)
		start := time.Now()
		go func() {
			served <- l.Serve(ctx, func(b []byte, _ *net.UDPAddr) { got <- len(b) })
		}()
		select {
		case n := <-got:
			if n != 2 {
				t.Errorf("handled %d bytes, want the 2 of the datagram after the oversized ones", n)
			}
		case err := <-served:
			t.Fatalf("Serve returned %v after %d oversized datagrams", err, run)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("the loop paused %v over oversized datagrams, want no pause", d)
		}
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Serve after cancel = %v, want nil", err)
		}
		if n := strings.Count(buf.String(), "matter.udp.oversized"); n != 1 {
			t.Errorf("%d lines at the default level for %d oversized datagrams, want 1:\n%s", n, run, buf.String())
		}
	})
}

// The same on a kernel socket: where the system cuts the datagram it is
// delivered cut, where it reports an error (Windows) it is dropped, and the
// loop runs on in both.
func TestServeSurvivesOversizedDatagramsOnASocket(t *testing.T) {
	t.Parallel()
	got, dropped := make(chan int), make(chan struct{})
	l, err := New(Config{LocalAddr: "127.0.0.1:0", Logger: slog.New(slog.NewTextHandler(
		writerFunc(func(line []byte) (int, error) {
			if bytes.Contains(line, []byte("matter.udp.oversized")) {
				dropped <- struct{}{}
			}
			return len(line), nil
		}), &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- l.Serve(ctx, func(b []byte, _ *net.UDPAddr) {
			select {
			case got <- len(b):
			case <-ctx.Done():
			}
		})
	}()
	send, err := net.DialUDP("udp", nil, l.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = send.Close() }()
	// One at a time, so the socket's buffer never fills.
	long := make([]byte, MaxDatagramSize+65)
	for i := range maxConsecutiveReadErrors + 1 {
		if _, err := send.Write(long); err != nil {
			t.Fatalf("oversized datagram %d: %v", i, err)
		}
		select {
		case n := <-got:
			if n != MaxDatagramSize+64 {
				t.Fatalf("handled %d bytes, want the datagram cut to %d", n, MaxDatagramSize+64)
			}
		case <-dropped:
		case err := <-served:
			t.Fatalf("Serve returned %v at oversized datagram %d", err, i)
		}
	}
	if _, err := send.Write([]byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != 2 {
			t.Fatalf("handled %d bytes, want the 2 sent last", n)
		}
	case err := <-served:
		t.Fatalf("Serve returned %v", err)
	}
}

// writerFunc is an io.Writer of one function.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
