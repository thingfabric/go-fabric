// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udperr

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// The portable spelling is an oversized datagram on every system, however
// deep the read error wraps it; another socket error is not.
func TestOversized(t *testing.T) {
	t.Parallel()
	read := func(errno syscall.Errno) error {
		return fmt.Errorf("udp: %w", &net.OpError{Op: "read", Net: "udp", Err: os.NewSyscallError("recvfrom", errno)})
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"EMSGSIZE", read(syscall.EMSGSIZE), true},
		{"ENOBUFS", read(syscall.ENOBUFS), false},
		{"closed", net.ErrClosed, false},
		{"other", errors.New("read failed"), false},
		{"nil", nil, false},
	} {
		if got := Oversized(tc.err); got != tc.want {
			t.Errorf("%s: Oversized = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A datagram longer than the buffer either is cut without an error or
// fails the read with an error Oversized names, and the socket delivers the
// datagram after it.
func TestOversizedOnARealRead(t *testing.T) {
	t.Parallel()
	recv, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen on the loopback: %v", err)
	}
	defer func() { _ = recv.Close() }()
	send, err := net.DialUDP("udp", nil, recv.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("dial the loopback: %v", err)
	}
	defer func() { _ = send.Close() }()
	for _, b := range [][]byte{make([]byte, 32), {1, 2}} {
		if _, err := send.Write(b); err != nil {
			t.Fatalf("send %d bytes: %v", len(b), err)
		}
	}
	buf := make([]byte, 16)
	if n, _, err := recv.ReadFromUDP(buf); err != nil && !Oversized(err) {
		t.Fatalf("read of the long datagram = %d, %v; want it cut or Oversized", n, err)
	}
	n, _, err := recv.ReadFromUDP(buf)
	if err != nil || n != 2 {
		t.Fatalf("read after the long datagram = %d, %v; want the 2 bytes sent after it", n, err)
	}
}

func TestGone(t *testing.T) {
	t.Parallel()
	write := func(errno syscall.Errno) error {
		return fmt.Errorf("udp: %w", &net.OpError{Op: "write", Net: "udp", Err: os.NewSyscallError("sendto", errno)})
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"EBADF", write(syscall.EBADF), true},
		{"ENOTSOCK", write(syscall.ENOTSOCK), true},
		{"closed", fmt.Errorf("udp: %w", net.ErrClosed), true},
		{"ENETUNREACH", write(syscall.ENETUNREACH), false},
		{"ENOBUFS", write(syscall.ENOBUFS), false},
		{"nil", nil, false},
	} {
		if got := Gone(tc.err); got != tc.want {
			t.Errorf("%s: Gone = %v, want %v", tc.name, got, tc.want)
		}
	}
}
