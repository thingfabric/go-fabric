// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !windows

package portbind

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// TestTakenUnix: a taken port is EADDRINUSE, however deep the listen
// error wraps it; a refused permission or another error is not taken.
func TestTakenUnix(t *testing.T) {
	wrapped := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"EADDRINUSE", syscall.EADDRINUSE, true},
		{"wrapped EADDRINUSE", fmt.Errorf("tcp: %w", wrapped), true},
		{"EACCES", &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EACCES)}, false},
		{"other", errors.New("listen failed"), false},
		{"nil", nil, false},
	} {
		if got := Taken(tc.err); got != tc.want {
			t.Errorf("%s: Taken = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestTakenOnARealBind: binding a TCP port another socket holds fails
// with an error Taken classifies.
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

// TestExcludedUnix: no range is excluded outside Windows; a refused bind
// (EACCES) or a port in use is no exclusion.
func TestExcludedUnix(t *testing.T) {
	for _, err := range []error{syscall.EACCES, syscall.EADDRINUSE, nil} {
		if Excluded(err) {
			t.Errorf("Excluded(%v) = true", err)
		}
	}
}
