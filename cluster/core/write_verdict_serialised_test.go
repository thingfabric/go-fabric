// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// gateKey marks the context of the write whose first store read waits.
type gateKey struct{}

// storeGate holds the first store read of the write whose context carries
// gateKey until release is closed; listed is closed when that read has
// taken its snapshot.
type storeGate struct {
	once    sync.Once
	listed  chan struct{}
	release chan struct{}
}

func newStoreGate() *storeGate {
	return &storeGate{listed: make(chan struct{}), release: make(chan struct{})}
}

// hold blocks the gated write's read, once, after its snapshot.
func (g *storeGate) hold(ctx context.Context) {
	if ctx.Value(gateKey{}) == nil {
		return
	}
	g.once.Do(func() {
		close(g.listed)
		<-g.release
	})
}

// gatedACLStore is the fakeStore's ACL whose gated ListACL waits.
type gatedACLStore struct {
	*fakeStore
	gate *storeGate
}

func (s gatedACLStore) ListACL(ctx context.Context, fabric datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	out, err := s.fakeStore.ListACL(ctx, fabric)
	s.gate.hold(ctx)
	return out, err
}

// gatedGroupStore is the fakeStore's GroupKeyMap whose gated
// ListGroupKeyMappings waits.
type gatedGroupStore struct {
	*fakeStore
	gate *storeGate
}

func (s gatedGroupStore) ListGroupKeyMappings(ctx context.Context, fabric datatype.FabricIndex) ([]mstore.GroupKeyMapping, error) {
	out, err := s.fakeStore.ListGroupKeyMappings(ctx, fabric)
	s.gate.hold(ctx)
	return out, err
}

// verdict is one write's answer.
type verdict struct {
	changed bool
	err     error
}

// interleave runs held — whose first store read waits at the gate — and
// then other, each in its own goroutine, and lets held go on once other
// has finished or the bound below has passed (a write serialised behind
// held cannot finish before held does).
func interleave(t *testing.T, gate *storeGate, held, other func() (bool, error)) (heldV, otherV verdict) {
	t.Helper()
	heldDone := make(chan verdict, 1)
	otherDone := make(chan verdict, 1)
	go func() {
		c, err := held()
		heldDone <- verdict{c, err}
	}()
	<-gate.listed
	go func() {
		c, err := other()
		otherDone <- verdict{c, err}
	}()
	// How long other is given to reach the store while held sits between
	// its read and its store; a test-only bound, no protocol number.
	wait, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	select {
	case otherV = <-otherDone:
		close(gate.release)
		return <-heldDone, otherV
	case <-wait.Done():
	}
	close(gate.release)
	return <-heldDone, <-otherDone
}

// TestACLWriteVerdictIsTheWritesOwnUnderAConcurrentWrite pins that a
// write of the ACL the fabric holds stores nothing and answers unchanged,
// and that a concurrent write of another list is the one change the
// DataVersion records: whatever the store holds afterwards is what the
// last advance of the version was taken for. The read, the comparison and
// the store of one write are one step, as matter.js holds the datasource
// across the change and the commit's comparison
// (packages/node/src/behavior/state/managed/Datasource.ts:1554-1559,
// :1662-1673, :1692-1708 at 2fc8945be, #noteIfChanged).
func TestACLWriteVerdictIsTheWritesOwnUnderAConcurrentWrite(t *testing.T) {
	t.Parallel()
	a := []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{112233}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1}}
	b := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{112233}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
		{Privilege: 3, AuthMode: 2, Subjects: spec.ValueOf([]uint64{445566}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
	}
	fs := newFakeStore()
	if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 1}); err != nil {
		t.Fatal(err)
	}
	gate := newStoreGate()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: gatedACLStore{fakeStore: fs, gate: gate}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if _, err := ac.MatterWrite(ctx, 0, a); err != nil {
		t.Fatal(err)
	}
	v0 := ac.MatterDataVersion()

	heldV, otherV := interleave(t, gate,
		func() (bool, error) {
			ids, err := ac.MatterWrite(context.WithValue(ctx, gateKey{}, true), 0, a)
			return len(ids) > 0, err
		},
		func() (bool, error) {
			ids, err := ac.MatterWrite(ctx, 0, b)
			return len(ids) > 0, err
		})
	if heldV.err != nil || otherV.err != nil {
		t.Fatalf("writes: held %v, other %v", heldV.err, otherV.err)
	}
	final, _ := fs.ListACL(context.Background(), 1)
	v := ac.MatterDataVersion()
	if heldV.changed {
		t.Errorf("the write of the held ACL answered changed")
	}
	if !otherV.changed {
		t.Errorf("the write of another ACL answered unchanged")
	}
	if len(final) != len(b) || v != v0+1 {
		t.Errorf("after the two writes the store holds %d entries under DataVersion %d (start %d); want the %d entries of the one changing write under one advance",
			len(final), v, v0, len(b))
	}
}

// TestGroupKeyMapWritesAreSerialised pins that two concurrent writes of a
// fabric's GroupKeyMap leave one of the written lists, never a mixture of
// both, and that a write of the held list stores nothing and answers
// unchanged while a concurrent write of another list is the change the
// DataVersion records — the read, the comparison and the store of one
// write are one step (Datasource.ts:1662-1673, :1692-1708 at 2fc8945be).
func TestGroupKeyMapWritesAreSerialised(t *testing.T) {
	t.Parallel()
	held := []gkmdef.GroupKeyMapStruct{{GroupId: 0x0100, GroupKeySetId: 1}}
	for _, tc := range []struct {
		name        string
		first       []gkmdef.GroupKeyMapStruct
		heldChanged bool
	}{
		{"the held list", held, false},
		{"another list", []gkmdef.GroupKeyMapStruct{{GroupId: 0x0200, GroupKeySetId: 2}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFakeStore()
			gate := newStoreGate()
			gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: gatedGroupStore{fakeStore: fs, gate: gate}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
			if _, err := gkm.MatterWrite(ctx, 0, held); err != nil {
				t.Fatal(err)
			}
			v0 := gkm.MatterDataVersion()
			last := []gkmdef.GroupKeyMapStruct{{GroupId: 0x0300, GroupKeySetId: 3}}

			heldV, otherV := interleave(t, gate,
				func() (bool, error) {
					ids, err := gkm.MatterWrite(context.WithValue(ctx, gateKey{}, true), 0, tc.first)
					return len(ids) > 0, err
				},
				func() (bool, error) {
					ids, err := gkm.MatterWrite(ctx, 0, last)
					return len(ids) > 0, err
				})
			if heldV.err != nil || otherV.err != nil {
				t.Fatalf("writes: held %v, other %v", heldV.err, otherV.err)
			}
			if heldV.changed != tc.heldChanged || !otherV.changed {
				t.Errorf("verdicts: gated write %v (want %v), other write %v (want true)", heldV.changed, tc.heldChanged, otherV.changed)
			}
			got, _ := fs.ListGroupKeyMappings(context.Background(), 1)
			groups := make([]uint16, 0, len(got))
			for _, m := range got {
				groups = append(groups, uint16(m.GroupID))
			}
			slices.Sort(groups)
			if !slices.Equal(groups, []uint16{0x0300}) {
				t.Errorf("the store holds groups %#04x after the two writes; want the last write's [0x0300] alone", groups)
			}
			advances := uint32(1)
			if tc.heldChanged {
				advances = 2
			}
			if v := gkm.MatterDataVersion(); v != v0+datatype.DataVersion(advances) {
				t.Errorf("DataVersion %d → %d; want %d advances", v0, v, advances)
			}
		})
	}
}

// gatedOtaStore is a DefaultOTAProviders store whose gated
// ReplaceDefaultOTAProviders waits; replaces counts the calls.
type gatedOtaStore struct {
	mu       sync.Mutex
	rows     map[uint8][]mstore.OTAProviderLocation
	replaces int
	gate     *storeGate
}

func (s *gatedOtaStore) ListDefaultOTAProviders(context.Context) ([]mstore.OTAProviderLocation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []mstore.OTAProviderLocation
	for f := uint8(1); f < 255; f++ {
		out = append(out, s.rows[f]...)
	}
	return out, nil
}

func (s *gatedOtaStore) ReplaceDefaultOTAProviders(ctx context.Context, f datatype.FabricIndex, e []mstore.OTAProviderLocation) error {
	s.mu.Lock()
	s.rows[uint8(f)] = slices.Clone(e)
	s.replaces++
	s.mu.Unlock()
	s.gate.hold(ctx)
	return nil
}

func (s *gatedOtaStore) LoadOTARequestorState(context.Context) (state []byte, ok bool, err error) {
	return nil, false, nil
}

func (s *gatedOtaStore) SaveOTARequestorState(context.Context, []byte) error { return nil }

func (s *gatedOtaStore) replaced() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replaces
}

func newGatedOtaRequestor(t *testing.T) (*core.OTASoftwareUpdateRequestor, *gatedOtaStore) {
	t.Helper()
	st := &gatedOtaStore{rows: map[uint8][]mstore.OTAProviderLocation{}, gate: newStoreGate()}
	r, err := core.NewOTASoftwareUpdateRequestor(core.OTARequestorConfig{
		Version:         versiontest.Profile(),
		NodeInformation: func() core.OTANodeInformation { return core.OTANodeInformation{VendorID: 0xFFF1, ProductID: 0x8001} },
		Store:           st,
		DownloadDir:     t.TempDir(),
		Logger:          slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	return r, st
}

// providers is a DefaultOTAProviders list of one provider.
func providers(node datatype.NodeID) spec.List[otadef.ProviderLocation] {
	return spec.List[otadef.ProviderLocation]{{ProviderNodeId: node}}
}

// TestOTADefaultProvidersWriteOfTheHeldEntriesStoresNothing pins that a
// fabric's write of the DefaultOTAProviders entries it holds stores
// nothing and answers unchanged, wherever its entries sit in the list:
// matter.js reacts to defaultOtaProviders$Changed
// (OtaSoftwareUpdateRequestorServer.ts:197), which a commit emits only for
// a changed value (Datasource.ts:1692-1711 at 2fc8945be, #noteIfChanged).
func TestOTADefaultProvidersWriteOfTheHeldEntriesStoresNothing(t *testing.T) {
	t.Parallel()
	r, st := newGatedOtaRequestor(t)
	attr := otadef.AttrDefaultOtaProviders
	for f, node := range map[uint8]uint64{1: 0xAA, 2: 0xBB} {
		if changedIDs, err := r.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(f), FabricFiltered: true}), attr, providers(datatype.NodeID(node))); err != nil || len(changedIDs) == 0 {
			t.Fatalf("fabric %d's first write: changed %v, %v", f, (len(changedIDs) > 0), err)
		}
	}
	v0, calls := r.MatterDataVersion(), st.replaced()
	for f, node := range map[uint8]uint64{1: 0xAA, 2: 0xBB} {
		changedIDs, err := r.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(f), FabricFiltered: true}), attr, providers(datatype.NodeID(node)))
		changed := len(changedIDs) > 0
		if err != nil || changed {
			t.Errorf("fabric %d's held entries again: changed %v, %v; want unchanged", f, changed, err)
		}
	}
	if r.MatterDataVersion() != v0 || st.replaced() != calls {
		t.Errorf("the held entries again: DataVersion %d → %d, store calls %d → %d; want neither moved",
			v0, r.MatterDataVersion(), calls, st.replaced())
	}
}

// TestOTADefaultProvidersWritesAreSerialised pins that two fabrics'
// concurrent DefaultOTAProviders writes both stand: each write's entries
// replace its own fabric's in the list as it is when the write commits,
// never in a copy taken before another write committed.
func TestOTADefaultProvidersWritesAreSerialised(t *testing.T) {
	t.Parallel()
	r, st := newGatedOtaRequestor(t)
	attr := otadef.AttrDefaultOtaProviders
	ctx1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
	heldV, otherV := interleave(t, st.gate,
		func() (bool, error) {
			ids, err := r.MatterWrite(context.WithValue(ctx1, gateKey{}, true), attr, providers(0xAA))
			return len(ids) > 0, err
		},
		func() (bool, error) {
			ids, err := r.MatterWrite(ctx2, attr, providers(0xBB))
			return len(ids) > 0, err
		})
	if heldV.err != nil || otherV.err != nil || !heldV.changed || !otherV.changed {
		t.Fatalf("writes: fabric 1 %+v, fabric 2 %+v; want both changed", heldV, otherV)
	}
	v, _ := r.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), attr)
	got, _ := v.(spec.List[otadef.ProviderLocation])
	nodes := make([]uint64, 0, len(got))
	for _, p := range got {
		nodes = append(nodes, uint64(p.ProviderNodeId))
	}
	slices.Sort(nodes)
	if !slices.Equal(nodes, []uint64{0xAA, 0xBB}) {
		t.Errorf("DefaultOTAProviders after both writes holds providers %#x; want both fabrics' [0xaa 0xbb]", nodes)
	}
}

// TestBridgedNodeLabelStoreHearsTheStoredChangesInOrder pins that
// SaveNodeLabel hears a controller's NodeLabel write only when the label
// differs from the one held (matter.js observes no equal field,
// Datasource.ts:1615-1616 and :1695 at 2fc8945be), and hears the labels in
// the order the server holds them: a write that stores after another
// reaches the store after it, so the host keeps the label the server holds.
func TestBridgedNodeLabelStoreHearsTheStoredChangesInOrder(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var mu sync.Mutex
	var heard []string
	gate := newStoreGate()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u-1", NodeLabel: "lamp", SaveNodeLabel: func(_ context.Context, label string) error {
		if label == "desk" {
			gate.hold(context.WithValue(ctx, gateKey{}, true))
		}
		mu.Lock()
		heard = append(heard, label)
		mu.Unlock()
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	const nodeLabel = 0x0005
	if changedIDs, err := b.MatterWrite(ctx, nodeLabel, "lamp"); (len(changedIDs) > 0) || err != nil || len(heard) != 0 {
		t.Errorf("the held label: changed %v, %v, hook heard %q; want unchanged and nothing heard", (len(changedIDs) > 0), err, heard)
	}
	interleave(t, gate,
		func() (bool, error) {
			ids, err := b.MatterWrite(ctx, nodeLabel, "desk")
			return len(ids) > 0, err
		},
		func() (bool, error) {
			ids, err := b.MatterWrite(ctx, nodeLabel, "hall")
			return len(ids) > 0, err
		},
	)
	held, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), nodeLabel)
	if want := []string{"desk", "hall"}; !slices.Equal(heard, want) || held != "hall" {
		t.Errorf("hook heard %q, the server holds %v; want %q and the last one held", heard, held, want)
	}
}
