// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"fmt"
	"net"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/internal/valueenc"
)

// TestMain fails the run when an encoder panicked and the panic was
// contained (internal/valueenc) without a test declaring it: a coding
// mistake in this module's own encoders must still fail a test (#625).
func TestMain(m *testing.M) {
	// Initialise the net package's resolver before any synctest bubble
	// runs: its semaphore channel is made once, under a sync.Once
	// (net/dnsclient_unix.go, resolverConfig.init). Made by a first lookup
	// inside a bubble — mDNS's host-name verdict on Start — the channel
	// belongs to that bubble, and the next lookup from outside it is a
	// fatal "send on synctest channel from outside bubble" (#715, coverage
	// floor, linux). The result is irrelevant; only the initialisation is.
	_, _ = net.ResolveUDPAddr("udp", "localhost:0")
	code := m.Run()
	if n, last := valueenc.UnexpectedPanics(); n != 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d contained encoder panic(s) or malformed element(s) no test declared (internal/valueenc tripwire); last:\n%s\n", n, last)
		code = 1
	}
	os.Exit(code)
}
