// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netinfra_test

import (
	"bytes"
	"context"
	"sync"
	"testing"

	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	"thingfabric.dev/go-fabric/contract"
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

// TestThreadDirectoryObserverCallsBack: an observer of every change path
// that stores under the server's mutex — AddNetwork, RemoveNetwork,
// ReloadNetworks, the host's SetAttributes — calls a host setter of the
// same server from inside the change, and both complete.
func TestThreadDirectoryObserverCallsBack(t *testing.T) {
	t.Parallel()
	s, store := newDirectory(t, 0)
	r := observe(s)
	ctx := context.Background()
	preferred := func(want []byte) {
		t.Helper()
		v, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), tdir.AttrPreferredExtendedPanId)
		if !bytes.Equal(asBytes(v), want) {
			t.Fatalf("PreferredExtendedPanID %X, want %X", v, want)
		}
	}
	r.run(t, "AddNetwork", func(ctx context.Context) error {
		return s.SetPreferredExtendedPanID(ctx, exPanID1)
	}, func() error {
		_, err := s.MatterInvoke(caseCtx(), tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: dataset1})
		return err
	})
	preferred(exPanID1)
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	r.run(t, "ReloadNetworks", func(ctx context.Context) error {
		return s.SetPreferredExtendedPanID(ctx, exPanID2)
	}, func() error { return s.ReloadNetworks(ctx) })
	preferred(exPanID2)
	r.run(t, "SetPreferredExtendedPanID", func(ctx context.Context) error {
		return s.ReloadNetworks(ctx)
	}, func() error { return s.SetPreferredExtendedPanID(ctx, exPanID1) })
	preferred(exPanID1)
	r.run(t, "RemoveNetwork", func(ctx context.Context) error {
		return s.SetPreferredExtendedPanID(ctx, nil)
	}, func() error {
		_, err := s.MatterInvoke(caseCtx(), tdir.CmdRemoveNetwork, tdir.RemoveNetworkRequest{ExtendedPanId: exPanID2})
		return err
	})
	preferred(nil)
}

// TestWiFiCredentialObserverChangesThem: an observer of a credential
// change changes the credentials again from inside it, and both calls
// complete.
func TestWiFiCredentialObserverChangesThem(t *testing.T) {
	t.Parallel()
	s := newWiFi(t)
	r := observe(s)
	ctx := context.Background()
	r.run(t, "SetNetworkCredentials", func(ctx context.Context) error {
		return s.ClearNetworkCredentials(ctx)
	}, func() error { return s.SetNetworkCredentials(ctx, []byte("home"), []byte("passphrase-1")) })
	if s.HasNetworkCredentials() {
		t.Fatal("the observer's clear did not hold")
	}
	mustT(t, s.SetNetworkCredentials(ctx, []byte("home"), []byte("passphrase-1")))
	r.run(t, "ClearNetworkCredentials", func(ctx context.Context) error {
		return s.SetNetworkCredentials(ctx, []byte("work"), []byte("passphrase-2"))
	}, func() error { return s.ClearNetworkCredentials(ctx) })
	if !bytes.Equal(s.SSID(), []byte("work")) {
		t.Fatalf("SSID %q, want the observer's", s.SSID())
	}
}

// TestThreadDirectoryWriteObserverCallsBack: an observer of a controller's
// PreferredExtendedPanID write — checked and saved under the server's
// mutex — calls a host setter that takes the mutex, from inside the change.
func TestThreadDirectoryWriteObserverCallsBack(t *testing.T) {
	t.Parallel()
	s, store := newDirectory(t, 0)
	ctx := context.Background()
	mustT(t, store.SaveNetwork(ctx, exPanID1, dataset1))
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	mustT(t, s.ReloadNetworks(ctx))
	r := observe(s)
	r.run(t, "MatterWrite", func(ctx context.Context) error {
		return s.SetPreferredExtendedPanID(ctx, exPanID2)
	}, func() error {
		_, err := s.MatterWrite(caseCtx(), tdir.AttrPreferredExtendedPanId, exPanID1)
		return err
	})
	v, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), tdir.AttrPreferredExtendedPanId)
	saved, _, err := store.LoadPreferred(ctx)
	mustT(t, err)
	if !bytes.Equal(asBytes(v), exPanID2) || !bytes.Equal(saved, exPanID2) {
		t.Fatalf("PreferredExtendedPanID %X, saved %X, want the observer's %X", v, saved, exPanID2)
	}
}

// TestThreadDirectoryWriteAndSetAgree: concurrent controller writes and
// host sets of PreferredExtendedPanID leave the attribute and the store's
// saved network the same — the save and the store of each are one step.
func TestThreadDirectoryWriteAndSetAgree(t *testing.T) {
	t.Parallel()
	s, store := newDirectory(t, 0)
	ctx := context.Background()
	mustT(t, store.SaveNetwork(ctx, exPanID1, dataset1))
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	mustT(t, s.ReloadNetworks(ctx))
	for round := range 200 {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = s.MatterWrite(caseCtx(), tdir.AttrPreferredExtendedPanId, exPanID1)
		}()
		go func() {
			defer wg.Done()
			_ = s.SetPreferredExtendedPanID(ctx, exPanID2)
		}()
		wg.Wait()
		v, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), tdir.AttrPreferredExtendedPanId)
		saved, _, err := store.LoadPreferred(ctx)
		mustT(t, err)
		if !bytes.Equal(asBytes(v), saved) {
			t.Fatalf("round %d: PreferredExtendedPanID %X, saved %X", round, v, saved)
		}
		mustT(t, s.SetPreferredExtendedPanID(ctx, nil))
	}
}
