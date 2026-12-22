// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// reentry arms a change observer that runs the next call it is given
// once, synchronously, from inside the change it is told of — the
// module's contract: an observer may call the server back
// (specserver.AroundStore, server.go).
type reentry struct {
	mu   sync.Mutex
	next func(ctx context.Context) error
	err  error
	ran  bool
}

func observe(srv contract.AttributeChangeNotifier) *reentry {
	r := &reentry{}
	srv.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
		r.mu.Lock()
		fn := r.next
		r.next = nil
		r.mu.Unlock()
		if fn == nil {
			return
		}
		err := fn(ctx)
		r.mu.Lock()
		r.err, r.ran = err, true
		r.mu.Unlock()
	})
	return r
}

// run arms back, runs call and fails when call does not return within
// go test's -timeout — a lock held across the telling deadlocks it — or when
// back did not run or failed.
func (r *reentry) run(t *testing.T, what string, back func(ctx context.Context) error, call func() error) {
	t.Helper()
	r.mu.Lock()
	r.next, r.err, r.ran = back, nil, false
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- call() }()
	// No wall-clock guard (clock.TestSleepRatchet): a deadlock leaves this
	// receive blocked until go test's -timeout, whose goroutine dump names
	// the lock held across the telling.
	if err := <-done; err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ran || r.err != nil {
		t.Fatalf("%s: the observer's call ran %v, err %v", what, r.ran, r.err)
	}
}

// TestTLSObserverCallsBack: an observer of a command's published list
// invokes a command that publishes again, from inside the change, on both
// servers.
func TestTLSObserverCallsBack(t *testing.T) {
	m, certs, roots := newClient(t)
	ctx := peer(datatype.FabricIndex(testFabric))
	root := func(n int64) func() error {
		cert := testCertificate(t, n)
		return func() error {
			_, err := certs.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate,
				tcmdef.ProvisionRootCertificateRequest{Certificate: cert, Caid: spec.NullOf[uint16]()})
			return err
		}
	}
	o := observe(certs)
	inner := root(4)
	o.run(t, "ProvisionRootCertificate", func(context.Context) error { return inner() }, root(3))
	endpoint := func(host string) func() error {
		req := provisionRequest(roots[0])
		req.Hostname = []byte(host)
		return func() error {
			_, err := m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, req)
			return err
		}
	}
	e := observe(m)
	inner = endpoint("two.example.com")
	e.run(t, "ProvisionEndpoint", func(context.Context) error { return inner() }, endpoint("one.example.com"))
}
