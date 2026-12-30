// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
)

// The write of a fabric-scoped security list by the node itself: Acl,
// Extension and GroupKeyMap as the list of all fabrics.

// localStore is a store whose writes of a fabric's list can be made to fail:
// refuse is asked with the running number of the write, from 1, and its
// fabric.
type localStore struct {
	*fakeStore
	writes int
	refuse func(n int, fabric datatype.FabricIndex) error
}

func (s *localStore) refused(fabric datatype.FabricIndex) error {
	s.writes++
	if s.refuse == nil {
		return nil
	}
	return s.refuse(s.writes, fabric)
}

func (s *localStore) ReplaceACL(ctx context.Context, fabric datatype.FabricIndex, entries []mstore.ACLEntry) error {
	if err := s.refused(fabric); err != nil {
		return err
	}
	return s.fakeStore.ReplaceACL(ctx, fabric, entries)
}

func (s *localStore) ReplaceGroupKeyMappings(ctx context.Context, fabric datatype.FabricIndex, m []mstore.GroupKeyMapping) error {
	if err := s.refused(fabric); err != nil {
		return err
	}
	return s.fakeStore.ReplaceGroupKeyMappings(ctx, fabric, m)
}

func (s *localStore) SetSetting(ctx context.Context, key mstore.SettingKey, value string) error {
	if name, ok := strings.CutPrefix(key.Name(), "access_control.extension."); ok {
		if err := s.refused(datatype.FabricIndex(name[0] - '0')); err != nil {
			return err
		}
	}
	return s.fakeStore.SetSetting(ctx, key, value)
}

// localServer is one of the three lists as its write by the node sees it.
type localServer struct {
	srv interface {
		contract.ClusterServer
		contract.ClusterDataVersion
		contract.AttributeChangeNotifier
	}
	attr datatype.AttributeID
	// entry is an entry of fabric that differs by n; list makes the
	// attribute's value of entries.
	entry func(fabric datatype.FabricIndex, n int) any
	list  func(entries ...any) any
	// bad is an entry of fabric every write refuses, with its status.
	bad       func(fabric datatype.FabricIndex) any
	badStatus contract.Status
	// one: a fabric holds one entry at most.
	one    bool
	events *fakeEmitter
}

func listOf[E any](entries ...any) any {
	out := make([]E, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.(E))
	}
	return out
}

// localLists opens each of the three lists on a store with fabrics 1 and 2.
func localLists() map[string]func(t *testing.T) (*localStore, *localServer) {
	aclEntry := func(fabric datatype.FabricIndex, subject uint64) acldef.AccessControlEntryStruct {
		return acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{subject}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: fabric}
	}
	acl := func(t *testing.T, st *localStore) (*core.AccessControl, *fakeEmitter) {
		t.Helper()
		ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
		if err != nil {
			t.Fatal(err)
		}
		events := &fakeEmitter{}
		ac.SetMatterEventEmitter(events)
		return ac, events
	}
	lists := make(map[string]func(t *testing.T) (*localStore, *localServer))
	for name, open := range map[string]func(t *testing.T, st *localStore) *localServer{
		"Acl": func(t *testing.T, st *localStore) *localServer {
			t.Helper()
			ac, events := acl(t, st)
			return &localServer{
				srv: ac, attr: acldef.AttrAcl, events: events, list: listOf[acldef.AccessControlEntryStruct],
				entry: func(fabric datatype.FabricIndex, n int) any { return aclEntry(fabric, uint64(n)) }, //nolint:gosec // a small test number
				bad:   func(fabric datatype.FabricIndex) any { return aclEntry(fabric, 0) }, badStatus: contract.StatusConstraintError,
			}
		},
		"Extension": func(t *testing.T, st *localStore) *localServer {
			t.Helper()
			ac, events := acl(t, st)
			return &localServer{
				srv: ac, attr: acldef.AttrExtension, events: events, list: listOf[acldef.AccessControlExtensionStruct], one: true,
				// A TLV list of one unsigned integer, tag 1.
				entry: func(fabric datatype.FabricIndex, n int) any {
					return acldef.AccessControlExtensionStruct{Data: []byte{0x17, 0x24, 0x01, byte(n), 0x18}, FabricIndex: fabric} //nolint:gosec // a small test number
				},
				bad: func(fabric datatype.FabricIndex) any {
					return acldef.AccessControlExtensionStruct{Data: []byte{0x17}, FabricIndex: fabric}
				}, badStatus: contract.StatusConstraintError,
			}
		},
		"GroupKeyMap": func(t *testing.T, st *localStore) *localServer {
			t.Helper()
			mgr, err := groups.NewManager(st, nil)
			if err != nil {
				t.Fatal(err)
			}
			gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st, Groups: mgr})
			if err != nil {
				t.Fatal(err)
			}
			mapping := func(fabric datatype.FabricIndex, n int) any {
				return gkmdef.GroupKeyMapStruct{GroupId: datatype.GroupID(n), GroupKeySetId: 1, FabricIndex: fabric} //nolint:gosec // a small test number
			}
			return &localServer{
				srv: gkm, attr: gkmdef.AttrGroupKeyMap, list: listOf[gkmdef.GroupKeyMapStruct], entry: mapping,
				bad: func(fabric datatype.FabricIndex) any { return mapping(fabric, 0) }, badStatus: contract.StatusInvalidAction,
			}
		},
	} {
		lists[name] = func(t *testing.T) (*localStore, *localServer) {
			t.Helper()
			st := &localStore{fakeStore: newFakeStore()}
			for _, id := range []datatype.FabricID{1, 2} {
				if _, err := st.AddFabric(context.Background(), mstore.FabricRecord{FabricID: id}); err != nil {
					t.Fatal(err)
				}
			}
			return st, open(t, st)
		}
	}
	return lists
}

func byNode() context.Context {
	return contract.WithSubject(context.Background(), contract.InternalSubject())
}

func (l *localServer) write(ctx context.Context, entries ...any) (changed []datatype.AttributeID, err error) {
	return l.srv.MatterWrite(ctx, l.attr, l.list(entries...))
}

// held is the list the node reads.
func (l *localServer) held(t *testing.T) any {
	t.Helper()
	v, ok := l.srv.MatterRead(byNode(), l.attr)
	if !ok {
		t.Fatal("the node cannot read the list")
	}
	return v
}

// mustHold fails unless the node reads exactly entries.
func (l *localServer) mustHold(t *testing.T, when string, entries ...any) {
	t.Helper()
	if got, want := l.held(t), l.list(entries...); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the list is %+v, want %+v", when, got, want)
	}
}

func (l *localServer) mustWrite(t *testing.T, entries ...any) {
	t.Helper()
	if _, err := l.write(byNode(), entries...); err != nil {
		t.Fatalf("write of %+v: %v", entries, err)
	}
}

// TestLocalListWriteKeepsEveryEntryOnItsFabric: the node reads the list,
// appends an entry and writes it back, and each entry stays with its fabric;
// a fabric the list leaves out loses its entries, and the empty list takes
// every fabric's.
func TestLocalListWriteKeepsEveryEntryOnItsFabric(t *testing.T) {
	t.Parallel()
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, l := open(t)
			a, b, added := l.entry(1, 1), l.entry(2, 2), l.entry(2, 3)
			if _, err := l.write(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 1, FabricFiltered: true}), a); err != nil {
				t.Fatal(err)
			}
			want := []any{a, b, added}
			if l.one {
				want = []any{a, added}
			} else if _, err := l.write(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 1, FabricFiltered: true}), b); err != nil {
				t.Fatal(err)
			}
			read := reflect.ValueOf(l.held(t))
			if _, err := l.srv.MatterWrite(byNode(), l.attr, reflect.Append(read, reflect.ValueOf(added)).Interface()); err != nil {
				t.Fatal(err)
			}
			l.mustHold(t, "after read, append and write", want...)
			// The entries of a fabric keep their order; the fabrics' order in the
			// list does not count.
			l.mustWrite(t, added, a)
			l.mustHold(t, "after a list in another order", a, added)
			l.mustWrite(t, added)
			l.mustHold(t, "after a list without fabric 1", added)
			l.mustWrite(t)
			l.mustHold(t, "after the empty list")
		})
	}
}

// TestLocalListWriteReports: a list that differs moves the version and is
// reported once, naming the attribute; an equal one does neither. No event
// tells of either.
func TestLocalListWriteReports(t *testing.T) {
	t.Parallel()
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, l := open(t)
			var told []contract.Change
			l.srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
			version := l.srv.MatterDataVersion()
			changed, err := l.write(byNode(), l.entry(1, 1), l.entry(2, 2))
			if err != nil || !slices.Equal(changed, []datatype.AttributeID{l.attr}) {
				t.Fatalf("write = %v, %v; want the attribute named", changed, err)
			}
			if l.srv.MatterDataVersion() == version {
				t.Error("the version did not move with a changed list")
			}
			if want := []contract.Change{{Attributes: []datatype.AttributeID{l.attr}, Origin: contract.OriginHostSet}}; !reflect.DeepEqual(told, want) {
				t.Errorf("reported %+v, want %+v", told, want)
			}
			version, writes := l.srv.MatterDataVersion(), st.writes
			changed, err = l.write(byNode(), l.entry(1, 1), l.entry(2, 2))
			if err != nil || len(changed) != 0 || l.srv.MatterDataVersion() != version || st.writes != writes || len(told) != 1 {
				t.Errorf("equal list: changed %v, err %v, version %d (was %d), %d writes (were %d), %d reports", changed, err, l.srv.MatterDataVersion(), version, st.writes, writes, len(told))
			}
			if l.events != nil && len(l.events.events) != 0 {
				t.Errorf("a write by the node emitted %d events", len(l.events.events))
			}
		})
	}
}

// TestLocalListWriteRefusals: what the node may not write stores nothing on
// any fabric, whichever entry is the refused one, and moves no version.
func TestLocalListWriteRefusals(t *testing.T) {
	t.Parallel()
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, l := open(t)
			a, b := l.entry(1, 1), l.entry(2, 2)
			l.mustWrite(t, a, b)
			version, writes := l.srv.MatterDataVersion(), st.writes
			good := l.entry(1, 9)
			type refusal struct {
				ctx  context.Context
				list []any
				want contract.Status
			}
			cases := map[string]refusal{
				"no subject":              {context.Background(), []any{good, b}, contract.StatusUnsupportedAccess},
				"no authentication":       {contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeNone, Fabric: 1}), []any{good, b}, contract.StatusUnsupportedAccess},
				"PASE without a fabric":   {contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), []any{good}, contract.StatusUnsupportedAccess},
				"an entry of fabric 0":    {byNode(), []any{good, l.entry(0, 3)}, contract.StatusConstraintError},
				"an entry of fabric 255":  {byNode(), []any{good, l.entry(255, 3)}, contract.StatusConstraintError},
				"an unknown fabric":       {byNode(), []any{good, l.entry(3, 3)}, contract.StatusUnsupportedAccess},
				"a refused entry, second": {byNode(), []any{good, l.bad(2)}, l.badStatus},
				"a refused entry, first":  {byNode(), []any{l.bad(1), l.entry(2, 9)}, l.badStatus},
			}
			if l.one {
				cases["two entries of one fabric"] = refusal{byNode(), []any{good, b, l.entry(2, 9)}, contract.StatusConstraintError}
			}
			if e, ok := good.(acldef.AccessControlEntryStruct); ok {
				e.AuxiliaryType = new(acldef.AccessControlAuxiliaryTypeSystem)
				cases["an entry with AuxiliaryType"] = refusal{byNode(), []any{b, e}, contract.StatusFailure}
			}
			if _, ok := good.(gkmdef.GroupKeyMapStruct); ok {
				cases["a group twice in one fabric"] = refusal{byNode(), []any{good, b, b}, contract.StatusConstraintError}
			}
			for name, tc := range cases {
				if changed, err := l.write(tc.ctx, tc.list...); statusOf(err) != tc.want || len(changed) != 0 {
					t.Errorf("%s: changed %v, err %v; want status %v", name, changed, err, tc.want)
				}
				l.mustHold(t, name, a, b)
			}
			if st.writes != writes || l.srv.MatterDataVersion() != version {
				t.Errorf("refused writes stored %d times and moved the version from %d to %d", st.writes-writes, version, l.srv.MatterDataVersion())
			}
		})
	}
}

// TestLocalListWritePastTheFabricsLimit: the number of ACL entries per fabric
// is not held against the node; the groups a fabric maps are.
func TestLocalListWritePastTheFabricsLimit(t *testing.T) {
	t.Parallel()
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, l := open(t)
			many := make([]any, 0, core.DefaultMaxGroupsPerFabric+1)
			for n := range core.DefaultMaxGroupsPerFabric + 1 {
				many = append(many, l.entry(1, int(n)+1))
			}
			_, err := l.write(byNode(), many...)
			switch {
			case l.attr == acldef.AttrAcl && l.events != nil && !l.one:
				if err != nil {
					t.Fatal(err)
				}
				l.mustHold(t, "past the limit", many...)
			case l.one:
				if statusOf(err) != contract.StatusConstraintError {
					t.Errorf("err %v, want ConstraintError", err)
				}
			default:
				if statusOf(err) != contract.StatusResourceExhausted {
					t.Errorf("err %v, want ResourceExhausted", err)
				}
				// The limit is each fabric's own.
				l.mustWrite(t, append(slices.Clone(many[1:]), l.entry(2, 1))...)
			}
		})
	}
}

// TestLocalListWriteStoreFails: when the store refuses the second fabric's
// list, the first fabric gets back what it held, also when the context ended;
// one the store does not take back keeps the written list. Whenever a list was
// stored, also one that was put back, the version moves and the attribute is
// reported: a subscription may have been primed with it.
func TestLocalListWriteStoreFails(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the store refuses")
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, l := open(t)
			a, b, newA, newB := l.entry(1, 1), l.entry(2, 2), l.entry(1, 8), l.entry(2, 9)
			l.mustWrite(t, a, b)
			var told int
			l.srv.OnAttributeChange(func(context.Context, contract.Change) { told++ })

			st.refuse = func(_ int, fabric datatype.FabricIndex) error {
				if fabric == 1 {
					return refusal
				}
				return nil
			}
			version := l.srv.MatterDataVersion()
			if changed, err := l.write(byNode(), newA, newB); statusOf(err) != contract.StatusFailure || !errors.Is(err, refusal) || len(changed) != 0 {
				t.Errorf("first store refused: changed %v, err %v; want FAILURE", changed, err)
			}
			l.mustHold(t, "first store refused", a, b)
			if told != 0 || l.srv.MatterDataVersion() != version {
				t.Errorf("nothing was stored: %d reports, version %d (was %d)", told, l.srv.MatterDataVersion(), version)
			}

			ctx, cancel := context.WithCancel(byNode())
			defer cancel()
			st.refuse = func(_ int, fabric datatype.FabricIndex) error {
				if fabric == 2 {
					cancel()
					return refusal
				}
				return nil
			}
			if changed, err := l.write(ctx, newA, newB); statusOf(err) != contract.StatusFailure || !errors.Is(err, refusal) || len(changed) != 0 {
				t.Errorf("second store refused: changed %v, err %v; want FAILURE", changed, err)
			}
			l.mustHold(t, "second store refused", a, b)
			if told != 1 || l.srv.MatterDataVersion() == version {
				t.Errorf("the first fabric's list was stored and put back: %d reports, version %d (was %d); want one and another", told, l.srv.MatterDataVersion(), version)
			}

			st.writes, told = 0, 0
			st.refuse = func(n int, _ datatype.FabricIndex) error {
				if n > 1 {
					return refusal
				}
				return nil
			}
			version = l.srv.MatterDataVersion()
			_, err := l.write(byNode(), newA, newB)
			if statusOf(err) != contract.StatusFailure || !strings.Contains(err.Error(), "fabric 1 keeps the written list") {
				t.Errorf("putting back refused: %v; want FAILURE naming fabric 1", err)
			}
			l.mustHold(t, "putting back refused", newA, b)
			if told != 1 || l.srv.MatterDataVersion() == version {
				t.Errorf("a list that stands: %d reports, version %d (was %d)", told, l.srv.MatterDataVersion(), version)
			}
		})
	}
}

// TestLocalListWriteLeavesAPendingFabric: the entries of a fabric whose AddNOC
// is not committed stay when the node's list leaves the fabric out, and the
// node cannot change them.
func TestLocalListWriteLeavesAPendingFabric(t *testing.T) {
	t.Parallel()
	for name, open := range localLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, l := open(t)
			idx, err := st.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 3, Pending: mstore.FabricPendingAdd})
			if err != nil {
				t.Fatal(err)
			}
			theirs, a := l.entry(idx, 5), l.entry(1, 1)
			if _, err := l.write(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, NodeID: 1, FabricFiltered: true}), theirs); err != nil {
				t.Fatal(err)
			}
			l.mustWrite(t, a)
			l.mustHold(t, "a list without the pending fabric", a, theirs)
			l.mustWrite(t, l.entry(1, 2), theirs)
			l.mustHold(t, "a list with the pending fabric's own entries", l.entry(1, 2), theirs)
			if _, err := l.write(byNode(), a, l.entry(idx, 6)); statusOf(err) != contract.StatusUnsupportedAccess {
				t.Errorf("other entries for the pending fabric: %v, want UnsupportedAccess", err)
			}
			l.mustHold(t, "a refused list", l.entry(1, 2), theirs)
		})
	}
}
