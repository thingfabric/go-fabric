// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
