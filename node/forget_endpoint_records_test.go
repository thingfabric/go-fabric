// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

const (
	doorKey = "door:1"
	doorPIN = "4711"
)

// newDoor is a lock under doorKey that keeps its records in st.
func newDoor(t *testing.T, st lockdef.AuthStore) (*device.DoorLock, *lock.DoorLockServer) {
	t.Helper()
	d, err := device.NewDoorLock(context.Background(),
		device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(doorKey), Name: doorKey},
		lockdef.Declare{AuthStore: st, Features: lockdef.FeatureUser | lockdef.FeaturePinCredential, Initial: lockdef.Patch{
			NumberOfTotalUsersSupported: new(uint16(4)), NumberOfPinUsersSupported: new(uint16(4)), NumberOfCredentialsSupportedPerUser: new(uint8(1)),
			MaxPinCodeLength: new(uint8(8)), MinPinCodeLength: new(uint8(4)),
			WrongCodeEntryLimit: new(uint8(3)), UserCodeTemporaryDisableTime: new(uint8(30)),
		}})
	if err != nil {
		t.Fatal(err)
	}
	srv, ok := d.Server(lockdef.ClusterID).(*lock.DoorLockServer)
	if !ok {
		t.Fatalf("the DoorLock server is a %T", d.Server(lockdef.ClusterID))
	}
	return d, srv
}

// addDoorUser has an administrator add a user with doorPIN.
func addDoorUser(t *testing.T, srv *lock.DoorLockServer) {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x42})
	resp, err := srv.MatterInvoke(ctx, lockdef.CmdSetCredential, lockdef.SetCredentialRequest{
		OperationType:  lockdef.DataOperationTypeAdd,
		Credential:     lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypePin, CredentialIndex: 1},
		CredentialData: []byte(doorPIN),
		UserIndex:      spec.NullOf[uint16](),
		UserStatus:     spec.NullOf[lockdef.UserStatusEnum](),
		UserType:       spec.NullOf[lockdef.UserTypeEnum](),
	})
	if err != nil || resp.(lockdef.SetCredentialResponse).Status != contract.StatusSuccess {
		t.Fatalf("SetCredential: %+v, %v", resp, err)
	}
	if len(srv.Users()) != 1 {
		t.Fatalf("users %+v after SetCredential, want one", srv.Users())
	}
}

// wantNoDoorRecords: the store answers for doorKey as before any save.
func wantNoDoorRecords(t *testing.T, st store.Port) {
	t.Helper()
	if auth, saved, err := st.LoadDoorLockAuth(t.Context(), doorKey); err != nil || saved || len(auth.Users)+len(auth.Credentials) != 0 {
		t.Errorf("records of the forgotten lock: %+v, saved %v, %v; want none", auth, saved, err)
	}
}

// TestForgetErasesTheRecordsKeptByEndpointKey: Aggregator.Forget erases what
// the store keeps under the key in areas of its own — a lock's users and
// credentials, a thermostat's presets and suggestions — so a lock added under
// the key afterwards has no former user, whether the host built it after the
// Forget, before it, or adds the forgotten device itself again.
func TestForgetErasesTheRecordsKeptByEndpointKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// again forgets doorKey and serves the lock it returns.
		again func(t *testing.T, n *node.Node, st store.Port, old *device.DoorLock) *lock.DoorLockServer
	}{
		{"built after the Forget", func(t *testing.T, n *node.Node, st store.Port, _ *device.DoorLock) *lock.DoorLockServer {
			t.Helper()
			if err := n.Aggregator().Forget(t.Context(), endpoint.StringKey(doorKey)); err != nil {
				t.Fatal(err)
			}
			wantNoDoorRecords(t, st)
			d, srv := newDoor(t, st)
			if err := n.Aggregator().Add(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			return srv
		}},
		{"built before the Forget, in one batch", func(t *testing.T, n *node.Node, st store.Port, _ *device.DoorLock) *lock.DoorLockServer {
			t.Helper()
			d, srv := newDoor(t, st)
			if err := n.Aggregator().Batch(t.Context(), func(b *node.Batch) error {
				return errors.Join(b.Forget(endpoint.StringKey(doorKey)), b.Add(d))
			}); err != nil {
				t.Fatal(err)
			}
			return srv
		}},
		{"the forgotten device again", func(t *testing.T, n *node.Node, _ store.Port, old *device.DoorLock) *lock.DoorLockServer {
			t.Helper()
			if err := n.Aggregator().Forget(t.Context(), endpoint.StringKey(doorKey)); err != nil {
				t.Fatal(err)
			}
			if err := n.Aggregator().Add(t.Context(), old); err != nil {
				t.Fatal(err)
			}
			return old.Server(lockdef.ClusterID).(*lock.DoorLockServer)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := memstore.New()
			cfg := minimalConfig(nil)
			cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
			n := newNode(t, cfg)
			d, srv := newDoor(t, st)
			if err := n.Aggregator().Add(ctx, d); err != nil {
				t.Fatal(err)
			}
			if err := n.Start(ctx); err != nil {
				t.Fatal(err)
			}
			addDoorUser(t, srv)
			if err := st.SaveThermostatPresets(ctx, doorKey, []byte{0x16, 0x18}, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.NewThermostatSuggestionStore(st, doorKey).SaveSuggestions(ctx, []byte{0x16, 0x18}, nil); err != nil {
				t.Fatal(err)
			}
			got := tc.again(t, n, st, d)
			if users := got.Users(); len(users) != 0 {
				t.Errorf("users %+v of the lock added under the forgotten key, want none", users)
			}
			wantNoDoorRecords(t, st)
			if _, _, ok, err := st.LoadThermostatPresets(ctx, doorKey); err != nil || ok {
				t.Errorf("thermostat presets of the forgotten key: %v, %v; want none", ok, err)
			}
			if _, _, ok, err := store.NewThermostatSuggestionStore(st, doorKey).LoadSuggestions(ctx); err != nil || ok {
				t.Errorf("thermostat suggestions of the forgotten key: %v, %v; want none", ok, err)
			}
			// What the new lock is given stays through a Remove and an Add.
			addDoorUser(t, got)
			if err := n.Aggregator().Remove(ctx, endpoint.StringKey(doorKey)); err != nil {
				t.Fatal(err)
			}
			back, srv := newDoor(t, st)
			if err := n.Aggregator().Add(ctx, back); err != nil {
				t.Fatal(err)
			}
			if len(srv.Users()) != 1 {
				t.Errorf("users %+v after a Remove and an Add, want the one stored", srv.Users())
			}
		})
	}
}

// recordsRefuser refuses the erasure of the endpoint records on demand.
type recordsRefuser struct {
	store.Port
	refuse atomic.Bool
}

var errRecordsRefused = errors.New("records refused")

func (s *recordsRefuser) DeleteEndpointRecords(ctx context.Context, endpointKeys ...string) error {
	if s.refuse.Load() {
		return errRecordsRefused
	}
	return s.Port.DeleteEndpointRecords(ctx, endpointKeys...)
}

// TestForgetOfEndpointRecordsIsFinishedAtTheNextNew: a Forget whose erasure
// of the endpoint's records did not land stays recorded, and the next New
// finishes it before the host adds anything.
func TestForgetOfEndpointRecordsIsFinishedAtTheNextNew(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &recordsRefuser{Port: memstore.New()}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n := newNode(t, cfg)
	d, srv := newDoor(t, st)
	if err := n.Aggregator().Add(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	addDoorUser(t, srv)
	st.refuse.Store(true)
	if err := n.Aggregator().Forget(ctx, endpoint.StringKey(doorKey)); !errors.Is(err, errRecordsRefused) {
		t.Fatalf("Forget: %v, want %v", err, errRecordsRefused)
	}
	st.refuse.Store(false)
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, saved, _ := st.LoadDoorLockAuth(ctx, doorKey); !saved {
		t.Fatal("the refused Forget erased the records; nothing is left half done")
	}
	newNode(t, cfg)
	wantNoDoorRecords(t, st)
}
