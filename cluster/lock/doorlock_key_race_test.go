// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"
)

// keyGatedStore holds every answer to a read of the credential key until
// release closes, so that two servers starting together both have read it
// before either stores one.
type keyGatedStore struct {
	lockdef.AuthStore
	release chan struct{}
}

func (g keyGatedStore) GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error) {
	value, ok, err = g.AuthStore.GetSetting(ctx, key)
	if key == store.SettingDoorLockCredentialKey {
		<-g.release
	}
	return value, ok, err
}

// TestConcurrentLocksOnOneStoreShareOneCredentialKey (R3-store-3254, K5):
// two DoorLock servers that start together before any credential key
// exists — on one AuthStore, and on two stores over one database — end on
// one key, so the credentials each stores still match after a restart.
// Both read no key and generate one; the AuthStore's atomic CreateSetting
// lets one of them create it, and the other takes its records again under
// that key. No serialisation in the lock package is involved: before K5 a
// package map keyed by the store's value did it, and two store values over
// one database escaped it.
func TestConcurrentLocksOnOneStoreShareOneCredentialKey(t *testing.T) {
	t.Parallel()
	ctx := withPairFabric()
	newLock := func(as lockdef.AuthStore, key string) (*lock.DoorLockServer, error) {
		cfg := scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
		cfg.Auth, cfg.AuthKey = as, key
		return lock.New(context.Background(), cfg)
	}
	keys := []string{"lock:front", "lock:back"}
	for name, stores := range map[string]func(t *testing.T) []lockdef.AuthStore{
		"one store": func(t *testing.T) []lockdef.AuthStore {
			t.Helper()
			st, _ := openStore(t)
			return []lockdef.AuthStore{st, st}
		},
		"two stores over one database": func(t *testing.T) []lockdef.AuthStore {
			t.Helper()
			_, db := openStore(t)
			return []lockdef.AuthStore{store.New(db), store.New(db)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			auths := stores(t)
			servers := make([]*lock.DoorLockServer, len(keys))
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				errs := make(chan error, len(keys))
				for i, key := range keys {
					gated := keyGatedStore{AuthStore: auths[i], release: release}
					go func() {
						var err error
						servers[i], err = newLock(gated, key)
						errs <- err
					}()
				}
				synctest.Wait() // both read no key
				close(release)
				for range keys {
					if err := <-errs; err != nil {
						t.Fatal(err)
					}
				}
			})
			for i, srv := range servers {
				res, err := srv.MatterInvoke(ctx, lockdef.CmdSetCredential, addPin(2, "4711", user1))
				if err != nil || res.(lockdef.SetCredentialResponse).Status != contract.StatusSuccess {
					t.Fatalf("%s SetCredential: %+v, %v", keys[i], res, err)
				}
			}
			for i, key := range keys {
				restarted, err := newLock(auths[i], key)
				if err != nil {
					t.Fatal(err)
				}
				p := pin("4711")
				if _, err := restarted.MatterInvoke(ctx, lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: &p}); err != nil {
					t.Errorf("%s: unlock with the PIN it stored, after a restart: %v", key, err)
				}
			}
		})
	}
}
