// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netinfra_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/netinfra"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	wdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// failingStore is a ThreadNetworkStore whose calls fail.
type failingStore struct {
	load, save, remove, loadPref, savePref error
	datasets                               [][]byte
	preferred                              []byte
	hasPreferred                           bool
}

func (f *failingStore) Capacity() uint8 { return 2 }

func (f *failingStore) LoadNetworks(context.Context) ([][]byte, error) { return f.datasets, f.load }

func (f *failingStore) SaveNetwork(context.Context, []byte, []byte) error { return f.save }

func (f *failingStore) RemoveNetwork(context.Context, []byte) error { return f.remove }

func (f *failingStore) LoadPreferred(context.Context) (id []byte, ok bool, err error) {
	return f.preferred, f.hasPreferred, f.loadPref
}

func (f *failingStore) SavePreferred(_ context.Context, id []byte) error {
	if f.savePref != nil {
		return f.savePref
	}
	f.preferred, f.hasPreferred = id, true
	return nil
}

// TestThreadDirectoryStoreRefusals: a store that fails to load, holds a
// dataset the server would not accept, holds one twice or more than its
// capacity refuses the server; a store's failing save or removal answers
// FAILURE and changes nothing; the in-memory store's own full refusal is
// RESOURCE_EXHAUSTED.
func TestThreadDirectoryStoreRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, store := range map[string]*failingStore{
		"load error":    {load: errors.New("disk")},
		"bad dataset":   {datasets: [][]byte{{0x01}}},
		"duplicate":     {datasets: [][]byte{dataset1, dataset1Updated}},
		"over capacity": {datasets: [][]byte{dataset1, dataset2, dataset3}},
	} {
		if _, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), Store: store}); !errors.Is(err, netinfra.ErrInvalidThreadNetworks) {
			t.Errorf("%s: %v, want ErrInvalidThreadNetworks", name, err)
		}
	}
	if _, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), PreferredExtendedPanID: exPanID1}); err == nil {
		t.Error("a preferred network outside the store was accepted")
	}

	store := &failingStore{datasets: [][]byte{dataset1}, save: errors.New("disk"), remove: errors.New("disk")}
	s, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), Store: store, PreferredExtendedPanID: exPanID1})
	mustT(t, err)
	if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: dataset2}); st != contract.StatusFailure {
		t.Errorf("failing save: %v, want FAILURE", st)
	}
	mustT(t, s.SetPreferredExtendedPanID(context.Background(), nil))
	if _, st := invoke(s, tdir.CmdRemoveNetwork, tdir.RemoveNetworkRequest{ExtendedPanId: exPanID1}); st != contract.StatusFailure {
		t.Errorf("failing removal: %v, want FAILURE", st)
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdir.AttrThreadNetworks); len(v.(spec.List[tdir.ThreadNetworkStruct])) != 1 {
		t.Errorf("ThreadNetworks %v after the failures, want the one network", v)
	}
	store.save = netinfra.ErrStoreFull
	if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: dataset2}); st != contract.StatusResourceExhausted {
		t.Errorf("store full: %v, want RESOURCE_EXHAUSTED", st)
	}
	for _, payload := range []any{nil, "x"} {
		for _, cmd := range []datatype.CommandID{tdir.CmdAddNetwork, tdir.CmdRemoveNetwork, tdir.CmdGetOperationalDataset} {
			if _, st := invoke(s, cmd, payload); st != contract.StatusInvalidCommand {
				t.Errorf("command 0x%02X with %v: %v, want INVALID_COMMAND", cmd, payload, st)
			}
		}
	}

	mem := netinfra.NewMemoryThreadNetworkStore(1)
	mustT(t, mem.SaveNetwork(ctx, exPanID1, dataset1))
	if err := mem.SaveNetwork(ctx, exPanID2, dataset2); !errors.Is(err, netinfra.ErrStoreFull) {
		t.Errorf("second network: %v, want ErrStoreFull", err)
	}
	if err := mem.SaveNetwork(ctx, []byte{1}, dataset2); err == nil {
		t.Error("a 1-byte Extended PAN ID was saved")
	}
	mustT(t, mem.RemoveNetwork(ctx, exPanID2))
}

// growingStore is a store whose capacity the host raised while the server
// runs.
type growingStore struct {
	*netinfra.MemoryThreadNetworkStore
	capacity uint8
}

func (g *growingStore) Capacity() uint8 { return g.capacity }

// TestThreadDirectoryKeepsTableAndAttributeTogether: ThreadNetworkTableSize
// is fixed, so a store that holds more networks afterwards is refused whole:
// no network is served that ThreadNetworks does not list, and none is stored
// that the attribute would refuse.
func TestThreadDirectoryKeepsTableAndAttributeTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &growingStore{netinfra.NewMemoryThreadNetworkStore(4), 1}
	s, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), Store: store})
	mustT(t, err)
	if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: dataset1}); st != contract.StatusSuccess {
		t.Fatal(st)
	}
	store.capacity = 4
	if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: dataset2}); st != contract.StatusResourceExhausted {
		t.Errorf("AddNetwork beyond ThreadNetworkTableSize: %v, want RESOURCE_EXHAUSTED", st)
	}
	if held, _ := store.LoadNetworks(ctx); len(held) != 1 {
		t.Errorf("the store holds %d networks after the refusal, want 1", len(held))
	}
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	if err := s.ReloadNetworks(ctx); err == nil {
		t.Error("a store beyond ThreadNetworkTableSize was taken")
	}
	if _, st := invoke(s, tdir.CmdGetOperationalDataset, tdir.GetOperationalDatasetRequest{ExtendedPanId: exPanID2}); st != contract.StatusNotFound {
		t.Errorf("GetOperationalDataset of a network ThreadNetworks does not list: %v, want NOT_FOUND", st)
	}
}

// TestThreadDirectoryReloadAndSet: ReloadNetworks reports a changed
// store and clears a preferred network the store dropped; the typed Set
// takes the preferred network under the write's rule and refuses the
// store's attributes.
func TestThreadDirectoryReloadAndSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, store := newDirectory(t, 0)
	dirty := watch(s)
	mustT(t, s.ReloadNetworks(ctx))
	if !dirty.empty() {
		t.Error("an unchanged store reported a change")
	}
	storeDirectly(t, s, store, exPanID1, dataset1)
	storeDirectly(t, s, store, exPanID2, dataset2)
	mustT(t, s.SetPreferredExtendedPanID(context.Background(), exPanID1))
	if err := s.SetPreferredExtendedPanID(context.Background(), exPanID3); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("unknown preferred: %v, want CONSTRAINT_ERROR", err)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{tdir.AttrPreferredExtendedPanId: 7}); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("non-octet preferred: %v, want CONSTRAINT_ERROR", err)
	}
	mustT(t, s.SetAttributes(context.Background(), specbase.Values{tdir.AttrThreadNetworkTableSize: uint8(netinfra.DefaultThreadNetworkCapacity)}))
	if err := s.SetAttributes(context.Background(), specbase.Values{tdir.AttrThreadNetworkTableSize: uint8(1)}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("TableSize: %v, want ErrNotHeld", err)
	}
	cur, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdir.AttrThreadNetworks)
	mustT(t, s.SetAttributes(context.Background(), specbase.Values{tdir.AttrThreadNetworks: cur}))
	if err := s.SetAttributes(context.Background(), specbase.Values{tdir.AttrThreadNetworks: spec.List[tdir.ThreadNetworkStruct]{}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("ThreadNetworks: %v, want ErrNotHeld", err)
	}
	mustT(t, s.SetAttributes(context.Background(), specbase.Values{}))
	if _, err := s.MatterWrite(caseCtx(), tdir.AttrThreadNetworks, nil); specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("ThreadNetworks write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
	before := s.MatterDataVersion()
	mustT(t, store.RemoveNetwork(ctx, exPanID1))
	dirty.clear()
	mustT(t, s.ReloadNetworks(ctx))
	if !dirty.has(uint32(tdir.AttrThreadNetworks)) || !dirty.has(uint32(tdir.AttrPreferredExtendedPanId)) || s.MatterDataVersion() == before {
		t.Error("the reload reported no change")
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdir.AttrPreferredExtendedPanId); v != nil {
		t.Errorf("PreferredExtendedPanID %X after its network left the store, want null", v)
	}
	// A dataset that does not frame: a TLV past the end, the extended
	// length, more than 254 bytes.
	for _, ds := range [][]byte{{0x00, 0x05, 0x01}, {0x00, 0xff, 0x00, 0x01, 0x00}, bytes.Repeat([]byte{0x7f, 0x00}, 128), {0x00}} {
		if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: ds}); st != contract.StatusConstraintError {
			t.Errorf("dataset % X: %v, want CONSTRAINT_ERROR", ds, st)
		}
	}
	// A Channel on page 1.
	page1 := bytes.Clone(dataset1)
	page1[12] = 1
	if _, st := invoke(s, tdir.CmdAddNetwork, tdir.AddNetworkRequest{OperationalDataset: page1}); st != contract.StatusConstraintError {
		t.Errorf("Channel page 1: %v, want CONSTRAINT_ERROR", st)
	}
}

// TestWiFiManagementPlumbing: the attributes are read-only to a
// controller, and the data version moves with the credentials.
func TestWiFiManagementPlumbing(t *testing.T) {
	t.Parallel()
	s := newWiFi(t)
	before := s.MatterDataVersion()
	mustT(t, s.SetNetworkCredentials(context.Background(), testSSID, testPassphrase))
	if s.MatterDataVersion() == before {
		t.Error("the data version did not move")
	}
	if _, err := s.MatterWrite(caseCtx(), wdef.AttrSsid, []byte("x")); err == nil {
		t.Error("Ssid was written")
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{wdef.AttrSsid: testSSID}); err != nil {
		t.Errorf("the served Ssid again: %v", err)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{wdef.AttrPassphraseSurrogate: []byte("x")}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("PassphraseSurrogate as bytes: %v, want ErrNotHeld", err)
	}
}
