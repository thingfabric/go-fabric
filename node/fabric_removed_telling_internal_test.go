// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

// grantFabric gives fabric an ACL entry the root's server knows of.
func grantFabric(t *testing.T, n *Node, fabric datatype.FabricIndex) {
	t.Helper()
	entry := store.ACLEntry{FabricIndex: fabric, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{2}}
	if err := n.st.ReplaceACL(t.Context(), fabric, []store.ACLEntry{entry}); err != nil {
		t.Fatal(err)
	}
	n.root.AccessControl.MatterRead(contract.WithSubject(t.Context(), contract.InternalSubject()), acldef.AttrAcl)
}

// openCASE opens a CASE session of fabric.
func openCASE(t *testing.T, n *Node, fabric datatype.FabricIndex, peer datatype.NodeID) datatype.SessionID {
	t.Helper()
	stake, err := n.sec.sessions.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	e, err := n.sec.sessions.OpenFromSigmaAsInitiator(stake, operational.CASESession{
		FabricIndex: fabric, LocalNodeID: 2, PeerNodeID: peer, PeerSessionID: datatype.SessionID(peer),
		Keys: sigma.SessionKeys{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e.SessionID()
}

// sessionsOf lists the open CASE sessions of fabric.
func sessionsOf(n *Node, fabric datatype.FabricIndex) (out []datatype.SessionID) {
	for _, s := range n.sec.sessions.Sessions() {
		if !s.IsPASE && s.FabricIndex == fabric {
			out = append(out, s.SessionID)
		}
	}
	slices.Sort(out)
	return out
}

// onACLShrunk calls fn when the root's AccessControl tells that its list changed.
func onACLShrunk(n *Node, fn func()) {
	n.root.AccessControl.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, acldef.AttrAcl) {
			fn()
		}
	})
}

// TestRolledBackFabricsSessionsCloseBeforeTheServersTell: a listener of what a
// server dropped with a rolled-back fabric finds the fabric's sessions closed, so
// one that takes its time does not keep them open.
func TestRolledBackFabricsSessionsCloseBeforeTheServersTell(t *testing.T) {
	t.Parallel()
	n, admin, _ := failSafeOrderNode(t)
	pending := pendingFabric(t, n, admin)
	grantFabric(t, n, pending)
	openCASE(t, n, pending, 11)
	stays := openCASE(t, n, admin, 12)
	told := 0
	onACLShrunk(n, func() {
		told++
		if open := sessionsOf(n, pending); len(open) != 0 {
			t.Errorf("sessions %v of the rolled-back fabric are open while a listener runs", open)
		}
	})
	n.root.failSafe.ExpireFailSafe(context.Background())
	if told != 1 {
		t.Errorf("the listener was told %d times, want once", told)
	}
	if open := sessionsOf(n, admin); !slices.Equal(open, []datatype.SessionID{stays}) {
		t.Errorf("the other fabric's sessions are %v, want %v", open, stays)
	}
}

// TestRemovedFabricsInvokingSessionOutlivesTheTelling: over a session of the very
// fabric it removes, the command's listeners find every other session of the fabric
// closed and this one open, until the response is out.
func TestRemovedFabricsInvokingSessionOutlivesTheTelling(t *testing.T) {
	t.Parallel()
	n, admin, _ := failSafeOrderNode(t)
	pending := pendingFabric(t, n, admin)
	grantFabric(t, n, pending)
	openCASE(t, n, pending, 11)
	invoking := openCASE(t, n, pending, 12)
	told := 0
	onACLShrunk(n, func() {
		told++
		if open := sessionsOf(n, pending); !slices.Equal(open, []datatype.SessionID{invoking}) {
			t.Errorf("sessions %v are open while a listener runs, want the invoking one, %v", open, invoking)
		}
	})
	if err := n.st.RemoveFabric(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	after := &im.AfterResponse{}
	n.fabricRemoved(im.WithAfterResponse(core.WithInvokeSessionID(t.Context(), invoking), after), pending)
	if told != 1 {
		t.Errorf("the listener was told %d times, want once", told)
	}
	if open := sessionsOf(n, pending); !slices.Equal(open, []datatype.SessionID{invoking}) {
		t.Errorf("sessions %v are open before the response, want %v", open, invoking)
	}
	after.Run()
	if open := sessionsOf(n, pending); len(open) != 0 {
		t.Errorf("sessions %v are open after the response", open)
	}
}

// pendingFabric is the fabric other than admin the node holds.
func pendingFabric(t *testing.T, n *Node, admin datatype.FabricIndex) datatype.FabricIndex {
	t.Helper()
	rows, err := n.st.ListFabrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].FabricIndex != admin {
			return rows[i].FabricIndex
		}
	}
	t.Fatal("no pending fabric")
	return 0
}
