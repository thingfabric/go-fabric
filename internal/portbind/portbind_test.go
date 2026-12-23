// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package portbind

import (
	"errors"
	"syscall"
	"testing"
)

// TestRetryAddrKeepsListenWithoutAnExclusion: a refusal that is not an
// exclusion leaves the next pair to the OS, as matter.js does
// (ServerNetworkRuntime.ts:167-226): RetryAddr is listen itself.
func TestRetryAddrKeepsListenWithoutAnExclusion(t *testing.T) {
	for _, err := range []error{nil, syscall.EADDRINUSE, errors.New("listen failed")} {
		if got := RetryAddr("[::1]:0", err); got != "[::1]:0" {
			t.Errorf("RetryAddr after %v = %q, want [::1]:0", err, got)
		}
	}
}

// TestRandomPortIsDynamic: the port RetryAddr picks lies in the dynamic
// range (RFC 6335 §6).
func TestRandomPortIsDynamic(t *testing.T) {
	for range 1000 {
		if p := randomPort(); p < dynamicPortFirst || p > dynamicPortLast {
			t.Fatalf("randomPort = %d, outside %d-%d", p, dynamicPortFirst, dynamicPortLast)
		}
	}
}

// TestRetryAddrLeavesAnExcludedPort: after an exclusion RetryAddr names
// listen's host with the random port; a listen without a port stays as
// it is. The exclusion is stood in for, so the branch runs on every OS.
func TestRetryAddrLeavesAnExcludedPort(t *testing.T) {
	refusal := errors.New("excluded")
	oldExcluded, oldPort := excluded, randomPort
	excluded = func(err error) bool { return errors.Is(err, refusal) }
	randomPort = func() int { return 50000 }
	t.Cleanup(func() { excluded, randomPort = oldExcluded, oldPort })
	for listen, want := range map[string]string{
		"[::1]:0":     "[::1]:50000",
		"127.0.0.1:0": "127.0.0.1:50000",
		":0":          ":50000",
		"nohost":      "nohost",
	} {
		if got := RetryAddr(listen, refusal); got != want {
			t.Errorf("RetryAddr(%q) after an exclusion = %q, want %q", listen, got, want)
		}
	}
	if got := RetryAddr("[::1]:0", syscall.EADDRINUSE); got != "[::1]:0" {
		t.Errorf("RetryAddr after a port in use = %q, want [::1]:0", got)
	}
}
