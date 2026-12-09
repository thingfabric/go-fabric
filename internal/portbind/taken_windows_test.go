// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build windows

package portbind

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// TestTakenWindows: a taken port (WSAEADDRINUSE, 10048) and a port
// excluded for TCP (WSAEACCES, 10013, #732) are taken, however deep the
// listen error wraps them; Go's invented EADDRINUSE is accepted, another
// Winsock error is not.
func TestTakenWindows(t *testing.T) {
	bind := func(errno syscall.Errno) error {
		return fmt.Errorf("tcp: %w", &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", errno)})
	}
	if wsaeaddrinuse != 10048 || syscall.WSAEACCES != 10013 {
		t.Fatalf("WSAEADDRINUSE = %d, WSAEACCES = %d", wsaeaddrinuse, syscall.WSAEACCES)
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"WSAEADDRINUSE", bind(wsaeaddrinuse), true},
		{"WSAEACCES", bind(syscall.WSAEACCES), true},
		{"invented EADDRINUSE", syscall.EADDRINUSE, true},
		{"WSAECONNRESET", bind(syscall.WSAECONNRESET), false},
		{"ERROR_ACCESS_DENIED", bind(syscall.ERROR_ACCESS_DENIED), false},
		{"other", errors.New("listen failed"), false},
		{"nil", nil, false},
	} {
		if got := Taken(tc.err); got != tc.want {
			t.Errorf("%s: Taken = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestTakenOnARealBind: binding a TCP port another listener holds fails
// with an error Taken classifies — the case the invented EADDRINUSE
// never matched.
func TestTakenOnARealBind(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on the loopback: %v", err)
	}
	defer func() { _ = held.Close() }()
	second, err := net.Listen("tcp", held.Addr().String())
	if err == nil {
		_ = second.Close()
		t.Fatal("second bind on a held port succeeded")
	}
	if !Taken(err) {
		t.Fatalf("Taken(%v) = false", err)
	}
}
