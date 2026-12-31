// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
)

// TestStartWithoutTheFormerRecordsIsInitial: a lock whose records the
// AuthStore no longer holds when it is mounted — the host forgot its key —
// starts over from its initial records, whether it loaded the former ones at
// New or saved them itself. One whose records are still there keeps them, and
// so does one that is being served: a further MatterStart asks nothing.
func TestStartWithoutTheFormerRecordsIsInitial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := openStore(t)
	newLock := func() *lock.DoorLockServer {
		cfg := scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
		cfg.Auth, cfg.AuthKey = st, "lock:front"
		srv, err := lock.New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	pins := func(srv *lock.DoorLockServer) int {
		u, _ := srv.User(1)
		return len(u.Credentials)
	}
	first := newLock()
	if err := first.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	initial := pins(first)
	res, err := first.MatterInvoke(withPairFabric(), lockdef.CmdSetCredential, addPin(2, "4711", user1))
	if err != nil || res.(lockdef.SetCredentialResponse).Status != contract.StatusSuccess {
		t.Fatalf("SetCredential: %+v, %v", res, err)
	}
	second := newLock()
	if err := second.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pins(second); got != initial+1 {
		t.Fatalf("%d credentials after a restart, want the %d stored", got, initial+1)
	}
	third := newLock()
	if err := st.DeleteEndpointRecords(ctx, "lock:front"); err != nil {
		t.Fatal(err)
	}
	if err := first.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	for name, srv := range map[string]*lock.DoorLockServer{"saved by the server": first, "loaded at New": third} {
		if err := srv.MatterStart(ctx); err != nil {
			t.Fatal(err)
		}
		if got := pins(srv); got != initial {
			t.Errorf("%s: %d credentials after the records went, want the initial %d", name, got, initial)
		}
	}
	if err := second.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pins(second); got != initial+1 {
		t.Errorf("a served lock has %d credentials after a further start, want its %d", got, initial+1)
	}
}
