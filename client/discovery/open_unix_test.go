// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build unix

package discovery_test

import (
	"errors"
	"syscall"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestOpenFails: when the mDNS groups cannot be joined — here because the
// process may open no socket — Open returns the reason and no cache. Not
// parallel: the limit is the process's.
func TestOpenFails(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatalf("read the limit on open files: %v", err)
	}
	none := limit
	none.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &none); err != nil {
		t.Fatalf("lower the limit on open files: %v", err)
	}
	names, err := discovery.Open(nil)
	if rerr := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); rerr != nil {
		t.Fatalf("restore the limit on open files: %v", rerr)
	}
	if names != nil {
		_ = names.Close()
	}
	if names != nil || !errors.Is(err, syscall.EMFILE) {
		t.Fatalf("Open without a socket = %v, %v; want no cache and EMFILE", names != nil, err)
	}
}
