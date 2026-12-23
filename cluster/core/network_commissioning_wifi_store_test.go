// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// duringWrite runs hook inside every SetSetting, as a store that takes its
// time over the write does.
type duringWrite struct {
	store.Settings
	hook func()
	err  error
}

func (s *duringWrite) SetSetting(ctx context.Context, k store.SettingKey, v string) error {
	if s.hook != nil {
		s.hook()
	}
	if s.err != nil {
		return s.err
	}
	return s.Settings.SetSetting(ctx, k, v)
}

// storedSSIDs is the list the store holds, in order.
func storedSSIDs(t *testing.T, st store.Settings) []string {
	t.Helper()
	raw, ok, err := st.GetSetting(context.Background(), wifiNetworksKey)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	var list []storedWiFiNetwork
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range list {
		out = append(out, string(n.SSID))
	}
	return out
}

// TestWiFiStoreIsWrittenWithoutTheLock: while the host's store writes the
// network list, the cluster still answers. The probe decides at once, on the
// writing goroutine: the lock is free there exactly when the write runs
// without it.
func TestWiFiStoreIsWrittenWithoutTheLock(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := &duringWrite{Settings: memstore.New()}
	w := wifiOn(t, st, &simDriver{})
	if _, err := w.MatterInvoke(ctx, netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte("secret12")}); err != nil {
		t.Fatal(err)
	}
	writes, blocked := 0, 0
	st.hook = func() {
		writes++
		if !w.mu.TryLock() {
			blocked++
			return
		}
		w.mu.Unlock()
		if got := wifiNetworks(t, w); len(got) != 1 {
			t.Errorf("Networks during the write = %v", got)
		}
	}
	undo, err := w.PrepareCommit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	undo(ctx)
	w.OnCommissioningComplete(ctx, 1)
	if writes != 3 || blocked != 0 {
		t.Fatalf("%d of %d writes held the cluster's lock, want 0 of 3", blocked, writes)
	}
	if got := storedSSIDs(t, st); len(got) != 1 || got[0] != "lab" {
		t.Fatalf("stored = %v", got)
	}
}

// TestWiFiExpiryDuringTheStoreWrite: a fail-safe that expires while
// PrepareCommit writes reverts the list, and the list written ahead is not
// committed afterwards.
func TestWiFiExpiryDuringTheStoreWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := &duringWrite{Settings: memstore.New()}
	w := wifiOn(t, st, &simDriver{})
	if _, err := w.MatterInvoke(ctx, netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte("secret12")}); err != nil {
		t.Fatal(err)
	}
	st.hook = func() {
		st.hook = nil
		w.OnFailSafeExpired(ctx, 1)
	}
	if _, err := w.PrepareCommit(ctx); err != nil {
		t.Fatal(err)
	}
	w.OnCommissioningComplete(ctx, 1)
	if got := wifiNetworks(t, w); len(got) != 0 {
		t.Fatalf("Networks after the expiry = %v, want the reverted, empty list", got)
	}
	if got := storedSSIDs(t, st); len(got) != 0 {
		t.Fatalf("stored = %v, want none", got)
	}
}

// TestWiFiStagedDuringTheStoreWrite: a network staged while PrepareCommit
// writes is not part of the commit, in the store or in memory; the next
// revert drops it.
func TestWiFiStagedDuringTheStoreWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := &duringWrite{Settings: memstore.New()}
	w := wifiOn(t, st, &simDriver{})
	add := func(cred string) {
		if _, err := w.MatterInvoke(ctx, netcommdef.CmdAddOrUpdateWiFiNetwork, netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("lab"), Credentials: []byte(cred)}); err != nil {
			t.Error(err)
		}
	}
	add("secret12")
	st.hook = func() {
		st.hook = nil
		add("changed12")
	}
	if _, err := w.PrepareCommit(ctx); err != nil {
		t.Fatal(err)
	}
	w.OnCommissioningComplete(ctx, 1)
	if len(w.committed) != 1 || !bytes.Equal(w.committed[0].credentials, []byte("secret12")) {
		t.Fatalf("committed = %+v, want the list that was written", w.committed)
	}
}

// TestWiFiStoreRefusal: a store that refuses the list fails PrepareCommit and
// leaves nothing to commit from it.
func TestWiFiStoreRefusal(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	refused := errors.New("disk full")
	st := &duringWrite{Settings: memstore.New(), err: refused}
	w := wifiOn(t, st, &simDriver{})
	if undo, err := w.PrepareCommit(ctx); !errors.Is(err, refused) || undo != nil {
		t.Fatalf("PrepareCommit = %t, %v; want the store's error and no undo", undo != nil, err)
	}
	if w.stored != nil {
		t.Fatalf("stored = %v after a refusal", w.stored)
	}
}
