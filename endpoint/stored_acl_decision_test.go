// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package endpoint

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// storedRows is a fabric's ACL in the stored form (store.ACLEntry, the
// wire auth mode), as a store returns it.
type storedRows []store.ACLEntry

func (r storedRows) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error) {
	var out []store.ACLEntry
	for _, e := range r {
		if e.FabricIndex == fabricIndex {
			out = append(out, e)
		}
	}
	return out, nil
}

// storedACLDecisions runs the access check over every single stored entry
// of a grid — each stored auth mode (PASE 1, CASE 2, Group 3), each
// privilege, with and without a subject, with no target, a matching and a
// non-matching cluster target — for a CASE subject that the entry lists,
// one it does not, a group subject the entry lists and one it does not,
// at every required privilege, and returns one line per decision.
func storedACLDecisions(t *testing.T) string {
	t.Helper()
	const (
		fabric  = datatype.FabricIndex(1)
		ep      = datatype.EndpointNumber(1)
		onOff   = datatype.ClusterID(0x0006)
		other   = datatype.ClusterID(0x0008)
		nodeA   = uint64(0x1B669)
		nodeB   = uint64(0x2CCCC)
		groupIn = uint64(7)
	)
	subjects := []struct {
		name string
		s    contract.Subject
	}{
		{"caseA", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: fabric, NodeID: datatype.NodeID(nodeA)}},
		{"caseB", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: fabric, NodeID: datatype.NodeID(nodeB)}},
		{"group7", contract.Subject{AuthMode: contract.AuthModeGroup, Fabric: fabric, Group: contract.GroupSubject{GroupID: 7, HasValidMapping: true}}},
		{"group8", contract.Subject{AuthMode: contract.AuthModeGroup, Fabric: fabric, Group: contract.GroupSubject{GroupID: 8, HasValidMapping: true}}},
	}
	onOffID, otherID := onOff, other
	targetSets := []struct {
		name    string
		targets []store.ACLTarget
	}{
		{"all", nil},
		{"onoff", []store.ACLTarget{{Cluster: &onOffID}}},
		{"other", []store.ACLTarget{{Cluster: &otherID}}},
	}
	var b strings.Builder
	for _, auth := range []store.AuthMode{store.AuthModePASE, store.AuthModeCASE, store.AuthModeGroup} {
		listed := nodeA
		if auth == store.AuthModeGroup {
			listed = groupIn
		}
		for priv := store.PrivilegeView; priv <= store.PrivilegeAdminister; priv++ {
			for _, subj := range [][]uint64{nil, {listed}} {
				for _, ts := range targetSets {
					row := storedRows{{FabricIndex: fabric, Privilege: priv, AuthMode: auth, Subjects: subj, Targets: ts.targets}}
					d := &TopologyDispatcher{topology: &Topology{}}
					d.SetACLLister(mattercore.StoredACL{Store: row})
					for _, s := range subjects {
						for req := uint8(1); req <= 5; req++ {
							got := d.CheckACL(context.Background(), s.s, ep, onOff, req)
							fmt.Fprintf(&b, "auth=%d priv=%d subjects=%v targets=%s subject=%s required=%d -> %v\n",
								auth, priv, subj, ts.name, s.name, req, got)
						}
					}
				}
			}
		}
	}
	return b.String()
}

// TestStoredACLDecisionsUnchanged (#713, a security path): the access
// check over the stored ACL, which the dispatcher now reads through
// core.StoredACL in the port form (contract.ACLEntry, contract.AuthMode),
// decides as it did when it read the stored form directly. The golden
// table was produced by the same grid at d50659a83, the commit before
// the ports moved, with the store attached as the lister; every one of
// its 1800 decisions must hold. A conversion of the auth mode by value
// instead of by name (store CASE 2 is contract PASE) turns it red.
func TestStoredACLDecisionsUnchanged(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("testdata/stored_acl_decisions_713.golden")
	if err != nil {
		t.Fatal(err)
	}
	got := storedACLDecisions(t)
	if got == string(want) {
		return
	}
	gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	if len(gl) != len(wl) {
		t.Fatalf("%d decisions, want %d", len(gl), len(wl))
	}
	n := 0
	for i := range gl {
		if gl[i] != wl[i] {
			if n < 10 {
				t.Errorf("decision changed:\n got  %s\n want %s", gl[i], wl[i])
			}
			n++
		}
	}
	t.Fatalf("%d of %d decisions changed", n, len(wl))
}
