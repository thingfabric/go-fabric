// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetest

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// failures counts what Repeat reports; fatal ends it, as a test's does.
type failures struct {
	testing.TB
	n int
}

type fatal struct{}

func (*failures) Helper()                 {}
func (f *failures) Errorf(string, ...any) { f.n++ }
func (f *failures) Fatalf(string, ...any) { f.n++; panic(fatal{}) }

// server is one value; loose reports and counts every set.
type server struct {
	cluster.AttributeChanges
	version contract.DataVersionTracker
	v       int
	loose   bool
}

func (s *server) MatterDataVersion() datatype.DataVersion { return s.version.Current() }

func (s *server) set(v int) {
	if s.v == v && !s.loose {
		return
	}
	s.v = v
	s.version.Bump()
	s.NotifyUnstated(context.Background(), contract.OriginUnknown, 1)
}

func TestRepeat(t *testing.T) {
	t.Parallel()
	run := func(srv any, op func()) int {
		f := &failures{TB: t}
		func() {
			defer func() {
				if r := recover(); r != nil && r != (fatal{}) {
					panic(r)
				}
			}()
			Repeat(f, srv, op)
		}()
		return f.n
	}
	strict, loose := &server{}, &server{loose: true}
	if n := run(strict, func() { strict.set(1) }); n != 0 {
		t.Errorf("a server that compares: %d failures", n)
	}
	if n := run(loose, func() { loose.set(1) }); n != 2 {
		t.Errorf("a server that does not compare: %d failures, want the report and the DataVersion", n)
	}
	if n := run(1, func() {}); n != 1 {
		t.Errorf("a value that is no server: %d failures, want 1", n)
	}
}
