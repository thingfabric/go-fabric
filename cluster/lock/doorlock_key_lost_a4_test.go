// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"
)

// TestRefusedStartStoresNoCredentialKey (R4-store-4201): with the
// credential key setting lost and the records kept, New refuses with
// ErrConfig (decision 569) and leaves no credential key in the store — a
// key stored by a refused start would be the key the next start loads,
// under which the kept credentials never decrypt.
func TestRefusedStartStoresNoCredentialKey(t *testing.T) {
	t.Parallel()
	st, _ := openStore(t)
	ctx := withPairFabric()
	newLock := func() (*lock.DoorLockServer, error) {
		cfg := scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
		cfg.Auth, cfg.AuthKey = st, "lock:front"
		return lock.New(context.Background(), cfg)
	}
	srv, err := newLock()
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.MatterInvoke(ctx, lockdef.CmdSetCredential, addPin(2, "4711", user1))
	if err != nil || res.(lockdef.SetCredentialResponse).Status != contract.StatusSuccess {
		t.Fatalf("SetCredential: %+v, %v", res, err)
	}
	// The key setting is lost, the records are kept.
	if err := st.DeleteSettings(context.Background(), store.SettingDoorLockCredentialKey); err != nil {
		t.Fatal(err)
	}
	if _, err := newLock(); !errors.Is(err, lock.ErrConfig) {
		t.Fatalf("New with saved credentials and no credential key: %v, want ErrConfig", err)
	}
	if _, ok, err := st.GetSetting(context.Background(), store.SettingDoorLockCredentialKey); err != nil || ok {
		t.Fatalf("credential key after the refused start: stored %v, %v; want none", ok, err)
	}
}

// keyWriteFailingStoreA4 refuses every write of the credential key.
type keyWriteFailingStoreA4 struct{ lockdef.AuthStore }

var errKeyWriteA4 = errors.New("key write refused")

func (f keyWriteFailingStoreA4) CreateSetting(ctx context.Context, key store.SettingKey, value string) (stored string, created bool, err error) {
	if key.Name() == store.SettingDoorLockCredentialKey.Name() {
		return "", false, errKeyWriteA4
	}
	return f.AuthStore.CreateSetting(ctx, key, value)
}

// TestStartFailsClosedWhenTheKeyCannotBeStored (R4-store-4201): a
// generated key the AuthStore refuses to store fails New with the store's
// error — no server runs on a key no restart loads — and the store holds
// no key afterwards.
func TestStartFailsClosedWhenTheKeyCannotBeStored(t *testing.T) {
	t.Parallel()
	st, _ := openStore(t)
	cfg := scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
	cfg.Auth, cfg.AuthKey = keyWriteFailingStoreA4{AuthStore: st}, "lock:front"
	srv, err := lock.New(context.Background(), cfg)
	if !errors.Is(err, errKeyWriteA4) || srv != nil {
		t.Fatalf("New with a store refusing the key: %v, %v; want the store's error and no server", srv, err)
	}
	if _, ok, err := st.GetSetting(context.Background(), store.SettingDoorLockCredentialKey); err != nil || ok {
		t.Fatalf("credential key after the failed start: stored %v, %v; want none", ok, err)
	}
}
