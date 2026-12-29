// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package bridge

// White-box tests for Bridge.readAuthorizedResults (subscribe_events.go) — the
// subscription-path ACL gate that mirrors HandleReadRequest's per-result
// authorization on top of dispatcher.Read. Lives in package bridge to call
// the unexported method directly.
//
// Cases 1-3 mount a real cluster/core.AccessControl (0x001F) cluster
// server on the root endpoint of a real endpoint.TopologyDispatcher (via
// Bridge.AttachRootClusters + Bridge.AttachACLLister + Bridge.Reassemble)
// so the test exercises the exact MinReadPrivilege / CheckACL wiring
// production uses, following the pattern in
// endpoint/dispatcher_acl_test.go. Case 4 needs a
// dispatcher that does NOT implement im.ACLChecker; TopologyDispatcher
// always does, so a minimal fake im.Dispatcher stands in for that one case.

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	core "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/store"
)

// aclStoreFake backs both the AccessControl cluster server's
// ACLStoreFacade and the TopologyDispatcher's ACLLister with the same
// in-memory entry set, mirroring how a single store.Store
// instance serves both roles in production.
type aclStoreFake struct {
	noACLExtensions
	entries []store.ACLEntry
}

func (f *aclStoreFake) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error) {
	var out []store.ACLEntry
	for _, e := range f.entries {
		if e.FabricIndex == fabricIndex {
			out = append(out, e)
		}
	}
	return out, nil
}

// ReplaceACL satisfies core.ACLStoreFacade; readAuthorizedResults only
// ever reads, so this is never invoked by the tests below.
func (f *aclStoreFake) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []store.ACLEntry) error {
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*aclStoreFake) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}, {FabricIndex: 2}}, nil
}

// accessControlACLPath is the AccessControl.ACL attribute (endpoint 0,
// cluster 0x001F, attribute 0x0000) — the fabric-sensitive path
// readAuthorizedResults exists to protect (Matter §9.10.6: ACL/Extension
// require Administer).
func accessControlACLPath() im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: 0, HasEndpoint: true,
		Cluster: 0x001F, HasCluster: true,
		Attribute: 0x0000, HasAttribute: true,
	}
}

// newACLTestBridge builds a started Bridge with a real AccessControl
// cluster server mounted on the root endpoint and fake wired as both the
// cluster's store and the dispatcher's ACLLister, then reassembles so the
// live TopologyDispatcher picks up both.
func newACLTestBridge(t *testing.T, fake *aclStoreFake) *Bridge {
	t.Helper()
	b, _ := newACLTestBridgeNet(t, fake)
	return b
}

// newACLTestBridgeNet is [newACLTestBridge] and the bridge's network.
func newACLTestBridgeNet(t *testing.T, fake *aclStoreFake) (*Bridge, *memnet.Network) {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: fake})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	mustAttachRoot(t, b, []contract.ClusterServer{ac})
	b.AttachACLLister(core.StoredACL{Store: fake})
	if err := b.Reassemble(context.Background()); err != nil {
		t.Fatalf("Reassemble: %v", err)
	}
	return b, nw
}

// TestReadAuthorizedResults_UnauthorizedAttributeDropped verifies that a
// CASE subject holding only View on fabric 1 (no elevated grant at all)
// gets nothing back for AccessControl.ACL, which requires Administer.
func TestReadAuthorizedResults_UnauthorizedAttributeDropped(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
		}}
		b := newACLTestBridge(t, fake)

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x0000000000001111, FabricFiltered: true})

		got := b.readAuthorizedResults(ctx, b.Dispatcher(), accessControlACLPath())
		if len(got) != 0 {
			t.Fatalf("readAuthorizedResults: want 0 results (View is insufficient for AccessControl.ACL), got %d: %+v", len(got), got)
		}
	})
}

// TestReadAuthorizedResults_AuthorizedAttributeKept verifies that a CASE
// subject holding an Administer grant on fabric 1 gets the
// AccessControl.ACL result back unfiltered.
func TestReadAuthorizedResults_AuthorizedAttributeKept(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
		}}
		b := newACLTestBridge(t, fake)

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x0000000000001111, FabricFiltered: true})

		got := b.readAuthorizedResults(ctx, b.Dispatcher(), accessControlACLPath())
		if len(got) != 1 {
			t.Fatalf("readAuthorizedResults: want 1 result (Administer grants AccessControl.ACL), got %d: %+v", len(got), got)
		}
		want := accessControlACLPath()
		if got[0].Path != want {
			t.Errorf("readAuthorizedResults: path = %+v, want %+v", got[0].Path, want)
		}
		if got[0].Status != contract.StatusSuccess {
			t.Errorf("readAuthorizedResults: status = %v, want StatusSuccess", got[0].Status)
		}
	})
}

// TestReadAuthorizedResults_PASEBypassesACL verifies that a PASE session
// returns the read result unchanged even when the ACL lister would deny
// every fabric-1 subject — ACL enforcement does not apply before AddNOC —
// and that fabric 0 without the PASE auth mode reads nothing (matter.js
// FabricAccessControl.ts:189-191).
func TestReadAuthorizedResults_PASEBypassesACL(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		// A restrictive lister: fabric 1 holds no grant at all, and the
		// request below carries fabricIndex 0 (PASE) so this must never be
		// consulted for the drop/keep decision.
		fake := &aclStoreFake{}
		b := newACLTestBridge(t, fake)

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
		if got := b.readAuthorizedResults(ctx, b.Dispatcher(), accessControlACLPath()); len(got) != 0 {
			t.Fatalf("readAuthorizedResults: fabric 0 without PASE read %d results, want none", len(got))
		}
		ctx = contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())

		got := b.readAuthorizedResults(ctx, b.Dispatcher(), accessControlACLPath())
		if len(got) != 1 {
			t.Fatalf("readAuthorizedResults: want 1 result under PASE bypass, got %d: %+v", len(got), got)
		}
		if got[0].Status != contract.StatusSuccess {
			t.Errorf("readAuthorizedResults: status = %v, want StatusSuccess", got[0].Status)
		}
	})
}

// fakeReadOnlyDispatcher implements im.Dispatcher but deliberately does
// NOT implement im.ACLChecker, exercising the denying branch of
// readAuthorizedResults for a dispatcher that never wired ACL
// enforcement. TopologyDispatcher (the production dispatcher) always
// implements im.ACLChecker, so this case cannot be reached with the real
// type — a minimal fake stands in.
type fakeReadOnlyDispatcher struct {
	paritytest.DispatcherCapabilities

	results []im.ReadResult
}

// Version implements [im.Dispatcher].
func (*fakeReadOnlyDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (f *fakeReadOnlyDispatcher) Read(_ context.Context, subject contract.Subject, _ im.ConcreteAttributePath) []im.ReadResult {
	return f.results
}

func (f *fakeReadOnlyDispatcher) Write(_ context.Context, subject contract.Subject, _ im.ConcreteAttributePath, _ im.AttributeValue) []im.WriteResult {
	return nil
}

func (f *fakeReadOnlyDispatcher) Invoke(_ context.Context, subject contract.Subject, _ im.ConcreteCommandPath, _ any) im.InvokeResult {
	return im.InvokeResult{}
}

var _ im.Dispatcher = (*fakeReadOnlyDispatcher)(nil)

// TestReadAuthorizedResults_NoACLChecker_Denies verifies that a
// dispatcher without an im.ACLChecker grants a CASE subject's subscription
// nothing — no attribute result, no server read under the stamp, no event —
// as such a dispatcher denies a Read. PASE keeps its grant.
func TestReadAuthorizedResults_NoACLChecker_Denies(t *testing.T) {
	t.Parallel()
	path := accessControlACLPath()
	fd := &fakeReadOnlyDispatcher{results: []im.ReadResult{{Path: path, Status: contract.StatusSuccess}}}

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x0000000000001111, FabricFiltered: true})

	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	if got := b.readAuthorizedResults(ctx, fd, path); len(got) != 0 {
		t.Errorf("readAuthorizedResults: want no result without an ACLChecker, got %+v", got)
	}
	if fn, ok := im.LookupAuthority(withReadAuthority(ctx, fd)); !ok || fn(0, 0x001F, 1).IsSuccess() {
		t.Errorf("withReadAuthority: stamped %v, want a check that refuses", ok)
	}
	if b.eventReadAuthorizer(fd, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}).Allows(ctx, 0, 0x001F) {
		t.Error("eventReadAuthorizer: allowed without an ACLChecker, want denied")
	}
	pase := contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())
	if got := b.readAuthorizedResults(pase, fd, path); len(got) != 1 {
		t.Errorf("PASE readAuthorizedResults: want the result, got %+v", got)
	}
	if _, ok := im.LookupAuthority(withReadAuthority(pase, fd)); ok {
		t.Error("PASE withReadAuthority: stamped, want no check")
	}
}

// grantingDispatcher is a dispatcher whose access-control source grants
// whatever it is asked — one that does not know the index of a session
// whose fabric could not be resolved — and records the fabric indexes it
// was asked about.
type grantingDispatcher struct {
	fakeReadOnlyDispatcher
	asked []uint8
}

// Version implements [im.Dispatcher].
func (*grantingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *grantingDispatcher) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	fabricIndex := subject.Fabric
	d.asked = append(d.asked, uint8(fabricIndex))
	return contract.StatusSuccess
}

var _ im.ACLChecker = (*grantingDispatcher)(nil)

// TestReadAuthorizedResults_UnresolvableFabricIsNoAccessingFabric: the
// subscription's report filter reads a fabric index it cannot resolve
// (endpoint.FabricIndexUnresolvable, 255) as no accessing fabric, as every
// gate of im does ([im.HasAccessingFabric]) — before the access-control
// source is asked, so the answer does not rest on that source refusing the
// index. A filter that tested index 0 only would hand 255 to the
// checker (the module's own checker refuses it, another may not).
func TestReadAuthorizedResults_UnresolvableFabricIsNoAccessingFabric(t *testing.T) {
	t.Parallel()
	path := accessControlACLPath()
	for _, tc := range []struct {
		fabricIndex datatype.FabricIndex
		want        int
		wantAsked   bool
	}{
		{fabricIndex: 0, want: 0},
		{fabricIndex: endpointpkg.FabricIndexUnresolvable, want: 0},
		{fabricIndex: 1, want: 1, wantAsked: true},
		{fabricIndex: 254, want: 1, wantAsked: true},
	} {
		d := &grantingDispatcher{fakeReadOnlyDispatcher: fakeReadOnlyDispatcher{results: []im.ReadResult{{Path: path, Status: contract.StatusSuccess}}}}
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: tc.fabricIndex, NodeID: 0x0000000000001111, FabricFiltered: true})
		got := (&Bridge{cfg: Config{Version: versiontest.Profile()}}).readAuthorizedResults(ctx, d, path)
		if len(got) != tc.want {
			t.Errorf("fabric index %d: %d results, want %d", tc.fabricIndex, len(got), tc.want)
		}
		if asked := len(d.asked) > 0; asked != tc.wantAsked {
			t.Errorf("fabric index %d: the access-control source was asked about %v, want asked = %v", tc.fabricIndex, d.asked, tc.wantAsked)
		}
	}
}

// noACLExtensions is the settings side of an ACL store of a test that keeps
// no Extension entry.
type noACLExtensions struct{}

func (noACLExtensions) GetSetting(context.Context, store.SettingKey) (value string, ok bool, err error) {
	return "", false, nil
}

func (noACLExtensions) SetSetting(context.Context, store.SettingKey, string) error { return nil }
