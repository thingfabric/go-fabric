// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

// A request's read of a fabric-scoped attribute that fails inside the
// server answers FAILURE; the server's request-free MatterRead — every
// fabric's entries, whole — never stands in for it. matter.js has no
// second read to fall back to: a read that throws ends the interaction in
// InteractionServerMessenger.handleRequest, whose catch answers
// Status.Failure for any error that is not a StatusResponseError
// (packages/protocol/src/interaction/InteractionMessenger.ts:439-473 at
// 2fc8945be).

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

var errReadFault = errors.New("store read fault")

// faultingReadStore fails its failAt-th read call (counted over every
// method below since the last reset), once: one transient store error.
type faultingReadStore struct {
	*store.Store
	failAt int
	calls  int
}

func (s *faultingReadStore) fault() error {
	s.calls++
	if s.calls == s.failAt {
		return errReadFault
	}
	return nil
}

func (s *faultingReadStore) ListFabrics(ctx context.Context) ([]store.FabricRecord, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListFabrics(ctx)
}

func (s *faultingReadStore) GetFabric(ctx context.Context, fabric datatype.FabricIndex) (store.FabricRecord, error) {
	if err := s.fault(); err != nil {
		return store.FabricRecord{}, err
	}
	return s.Store.GetFabric(ctx, fabric)
}

func (s *faultingReadStore) GetIdentity(ctx context.Context, fabric datatype.FabricIndex) (store.IdentityRecord, error) {
	if err := s.fault(); err != nil {
		return store.IdentityRecord{}, err
	}
	return s.Store.GetIdentity(ctx, fabric)
}

func (s *faultingReadStore) ListACL(ctx context.Context, fabric datatype.FabricIndex) ([]store.ACLEntry, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListACL(ctx, fabric)
}

func (s *faultingReadStore) ListGroupKeySets(ctx context.Context, fabric datatype.FabricIndex) ([]store.GroupKeySet, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListGroupKeySets(ctx, fabric)
}

func (s *faultingReadStore) ListGroupKeyMappings(ctx context.Context, fabric datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListGroupKeyMappings(ctx, fabric)
}

func (s *faultingReadStore) ListGroupTable(ctx context.Context, fabric datatype.FabricIndex) ([]store.GroupTableEntry, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListGroupTable(ctx, fabric)
}

func (s *faultingReadStore) ListGroupcastGroups(ctx context.Context, fabric datatype.FabricIndex) ([]store.GroupcastGroup, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.Store.ListGroupcastGroups(ctx, fabric)
}

// twoFabricStore is a store with two fabrics, each holding its operational
// identity, one ACL entry, one Extension entry, one GroupKeyMap entry and
// one group table entry.
func twoFabricStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "scoped.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	for _, id := range []uint64{0xA, 0xB} {
		root := make([]byte, 65)
		root[0] = 0x04
		root[1] = byte(id)
		f, err := st.AddFabric(ctx, store.FabricRecord{
			FabricID: datatype.FabricID(id), NodeID: 0x0B0B, RootPublicKey: root, VendorID: 0xFFF1,
			CompressedID: [8]byte{byte(id)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertIdentity(ctx, store.IdentityRecord{
			FabricIndex: f, NOC: []byte{0x15, byte(f), 0x18}, PrivateKey: make([]byte, 32), IPK: make([]byte, 16),
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceACL(ctx, f, []store.ACLEntry{{
			FabricIndex: f, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0xD0 + uint64(f)},
		}}); err != nil {
			t.Fatal(err)
		}
		// The setting AccessControl restores a fabric's Extension from
		// (aclExtensionSettingKey, cluster/core/access_control.go).
		if err := st.SetSetting(ctx, store.Setting(fmt.Sprintf("access_control.extension.%d", f)), hex.EncodeToString([]byte{0x15, 0x18})); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: f, GroupKeySetID: 7, EpochKey0: make([]byte, 16), EpochStart0: 1}); err != nil {
			t.Fatal(err)
		}
		if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: f, GroupID: datatype.GroupID(f), GroupKeySetID: 7}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: f, GroupID: datatype.GroupID(f), Endpoints: []datatype.EndpointNumber{1}}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// scopedReadDispatcher mounts AccessControl, GroupKeyManagement (with a
// group state not yet loaded) and OperationalCredentials over st on the
// root endpoint.
func scopedReadDispatcher(t *testing.T, st *faultingReadStore) *TopologyDispatcher {
	t.Helper()
	acl, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := groups.NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := mattercore.NewGroupKeyManagement(mattercore.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	opc, err := mattercore.NewOperationalCredentials(mattercore.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: failsafetest.Control(t)})
	if err != nil {
		t.Fatal(err)
	}
	return NewTopologyDispatcher(&Topology{
		Version:   versiontest.Profile(),
		Endpoints: []*Endpoint{rootEndpointWith(acl, gkm, opc), {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}},
		VendorID:  0xFFF1, ProductID: 0x8000,
	})
}

// fabricsOfList lists the FabricIndex of every entry of a fabric-scoped
// list value.
func fabricsOfList(t *testing.T, v any) []uint8 {
	t.Helper()
	var out []uint8
	switch x := v.(type) {
	case []acldef.AccessControlEntryStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	case []acldef.AccessControlExtensionStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	case []gkmdef.GroupKeyMapStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	case []gkmdef.GroupInfoMapStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	case []opcredsdef.FabricDescriptorStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	case []opcredsdef.NOCStruct:
		for _, e := range x {
			out = append(out, uint8(e.FabricIndex))
		}
	default:
		t.Fatalf("value %T is not a fabric-scoped list this test knows", v)
	}
	return out
}

// TestFabricScopedReadFailureAnswersFailure fails, one at a time, every
// store call a request's read of Acl, Extension, GroupKeyMap, GroupTable,
// Fabrics and NOCs makes, fabric-filtered and not, from fabric 1: each
// answers FAILURE, and none answers the entries of the request-free read
// (the NOCs read's GetIdentity of each fabric included).
func TestFabricScopedReadFailureAnswersFailure(t *testing.T) {
	t.Parallel()
	st := twoFabricStore(t)
	for _, tc := range []struct {
		name      string
		cluster   datatype.ClusterID
		attribute datatype.AttributeID
	}{
		{"Acl", 0x001F, 0x0000},
		{"Extension", 0x001F, 0x0001},
		{"GroupKeyMap", 0x003F, 0x0000},
		{"GroupTable", 0x003F, 0x0001},
		{"Fabrics", 0x003E, 0x0001},
		{"NOCs", 0x003E, 0x0000},
	} {
		for _, filtered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s fabricFiltered=%v", tc.name, filtered), func(t *testing.T) {
				t.Parallel()
				path := im.ConcreteAttributePath{Endpoint: 0, Cluster: tc.cluster, Attribute: tc.attribute, HasEndpoint: true, HasCluster: true, HasAttribute: true}
				ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: filtered})
				read := func(failAt int) (im.ReadResult, int) {
					fs := &faultingReadStore{Store: st}
					d := scopedReadDispatcher(t, fs)
					fs.calls, fs.failAt = 0, failAt
					res := d.Read(ctx, contract.SubjectOf(ctx), path)
					if len(res) != 1 {
						t.Fatalf("read answered %d results, want 1", len(res))
					}
					return res[0], fs.calls
				}
				clean, calls := read(0)
				if clean.Status != contract.StatusSuccess {
					t.Fatalf("read without a store fault: status %v, want SUCCESS", clean.Status)
				}
				want := fabricsOfList(t, clean.Value.Value)
				if filtered && (len(want) != 1 || want[0] != 1) {
					t.Fatalf("fabric-filtered read without a store fault: fabrics %v, want [1]", want)
				}
				for n := 1; n <= calls; n++ {
					res, _ := read(n)
					if res.Status != contract.StatusFailure {
						var got any = res.Status
						if res.Status == contract.StatusSuccess {
							got = fmt.Sprintf("SUCCESS with fabrics %v", fabricsOfList(t, res.Value.Value))
						}
						t.Errorf("store call %d of %d failed: answered %v, want FAILURE", n, calls, got)
					}
				}
			})
		}
	}
}

// hostScopedReader is a host's own server on the OperationalCredentials
// cluster id: its read on a request for a fabric-scoped attribute fails
// (nil, false), and it answers every other read.
type hostScopedReader struct{}

func (hostScopedReader) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if cluster.ScopedReadFailed(ctx, versiontest.Profile(), 0x003E, attrID) {
		return nil, false
	}
	return []uint8{1, 2}, true
}

func (hostScopedReader) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (hostScopedReader) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes lists Fabrics (0x0001, fabric-scoped) and
// SupportedFabrics (0x0002), not NOCs (0x0000, fabric-scoped).
func (h hostScopedReader) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0x003E,
		Attributes: []datatype.AttributeID{0x0001, 0x0002},
		Reportable: nil,
	}
}

// TestFabricScopedReadNotOkOnARequest holds the rule for every server, a
// host's included: on a request, (nil, false) for a fabric-scoped
// attribute it serves answers FAILURE, for one it does not serve
// UNSUPPORTED_ATTRIBUTE, and for any other attribute — or with no request
// behind the read — MatterRead answers.
func TestFabricScopedReadNotOkOnARequest(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(&Topology{
		Version:   versiontest.Profile(),
		Endpoints: []*Endpoint{rootEndpointWith(hostScopedReader{}), {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}},
		VendorID:  0xFFF1, ProductID: 0x8000,
	})
	request := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		attribute datatype.AttributeID
		want      contract.Status
	}{
		{"served fabric-scoped attribute", request, 0x0001, contract.StatusFailure},
		{"unserved fabric-scoped attribute", request, 0x0000, contract.StatusUnsupportedAttribute},
		{"attribute that is not fabric-scoped", request, 0x0002, contract.StatusSuccess},
		{"fabric-scoped attribute read by the node itself", contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001, contract.StatusSuccess},
	} {
		path := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x003E, Attribute: tc.attribute, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		res := d.Read(tc.ctx, contract.SubjectOf(tc.ctx), path)
		if len(res) != 1 || res[0].Status != tc.want {
			t.Errorf("%s: read answered %+v, want status %v", tc.name, res, tc.want)
		}
	}
}
