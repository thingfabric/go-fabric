// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box tests for Bridge.subjectReadsNothing (subscribe.go), the
// decision that ends a subscription whose subject may read none of its
// paths (review II, R2-P3-admin-03, owner decision 53): it is reached on
// two consecutive observations of one unchanged ACL, a path that does not
// exist is no refusal, a failed read of the ACL decides nothing, and the
// walk over the paths runs only when the fabric's ACL or the served
// topology changed since the subscription last passed it (review II,
// R2-P3-dr-dev-01, -04, -05, -06).

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// readsNothingSubject is the CASE subject of the subscriptions below.
const readsNothingSubject uint64 = 0x1111

// countingOnOff is an OnOff server on the root endpoint that counts the
// reads of its OnOff attribute.
type countingOnOff struct{ reads atomic.Int64 }

func (c *countingOnOff) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != 0 {
		return nil, false
	}
	c.reads.Add(1)
	return false, true
}

// MatterDescribe implements [contract.ClusterServer].
func (c *countingOnOff) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006, []datatype.AttributeID{0}...)
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func (*countingOnOff) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*countingOnOff) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// switchableACL is an ACL source whose entries the test replaces and
// whose reads fail once failAfter reads were answered (0: never).
type switchableACL struct {
	mu        sync.Mutex
	entries   []contract.ACLEntry
	reads     int
	failAfter int
}

func (s *switchableACL) set(entries ...contract.ACLEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = entries
}

func (s *switchableACL) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.failAfter > 0 && s.reads > s.failAfter {
		return nil, errors.New("test: the ACL cannot be read")
	}
	var out []contract.ACLEntry
	for _, e := range s.entries {
		if e.FabricIndex == fabricIndex {
			out = append(out, e)
		}
	}
	return out, nil
}

// viewEntry grants the test's subject View on fabric 1, on targets.
func viewEntry(targets ...contract.ACLTarget) contract.ACLEntry {
	return contract.ACLEntry{
		FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{readsNothingSubject}, Targets: targets,
	}
}

// otherAdminEntry grants Administer on fabric 1 to another subject only.
func otherAdminEntry(subject uint64) contract.ACLEntry {
	return contract.ACLEntry{
		FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{subject},
	}
}

// readsNothingBridge is a started bridge serving srv on its root endpoint,
// its access checked against acl.
func readsNothingBridge(t *testing.T, acl *switchableACL, srv contract.ClusterServer) *Bridge {
	t.Helper()
	b := newStartedBridge(t)
	mustAttachRoot(t, b, []contract.ClusterServer{srv})
	b.AttachACLLister(acl)
	if err := b.Reassemble(t.Context()); err != nil {
		t.Fatalf("Reassemble: %v", err)
	}
	return b
}

// readsNothingSubscription is a CASE subscription of the test's subject on
// fabric 1 to paths.
func readsNothingSubscription(paths ...im.ConcreteAttributePath) (subTarget, *subscription.Subscription) {
	target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: datatype.NodeID(readsNothingSubject), FabricFiltered: true}}
	return target, &subscription.Subscription{ID: 7, FabricIndex: 1, AttributePaths: paths}
}

func rootOnOffPath() im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: 0, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0, HasAttribute: true}
}

// TestSubjectReadsNothingTakesTwoObservationsOfOneACL: a subject refused
// every path is found to read nothing only at the second consecutive
// observation of the same ACL; an ACL that changed between two refusing
// observations starts the count again.
func TestSubjectReadsNothingTakesTwoObservationsOfOneACL(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		acl := &switchableACL{}
		acl.set(otherAdminEntry(0xA0AD))
		b := readsNothingBridge(t, acl, &countingOnOff{})
		target, sub := readsNothingSubscription(rootOnOffPath())
		ctx := t.Context()

		if b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("the subject reads nothing after one observation of the ACL, want a second one first")
		}
		acl.set(otherAdminEntry(0xA0AE)) // changed, still refusing
		if b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("the subject reads nothing at an observation of an ACL that changed since the first, want the count started again")
		}
		if !b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("the subject refused every path at two observations of one ACL is not found to read nothing")
		}
	})
}

// TestSubjectReadsNothingCountsNoPathThatIsGone: a concrete path whose
// endpoint the node no longer serves is no refusal, also for a subject
// whose grant names a device type the missing endpoint cannot match.
func TestSubjectReadsNothingCountsNoPathThatIsGone(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		deviceType := datatype.DeviceTypeID(0x0100)
		acl := &switchableACL{}
		acl.set(viewEntry(contract.ACLTarget{DeviceType: &deviceType}))
		b := readsNothingBridge(t, acl, &countingOnOff{})
		gone := rootOnOffPath()
		gone.Endpoint = 9
		target, sub := readsNothingSubscription(gone)
		for i := range 3 {
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatalf("observation %d: the subscription's only path names an endpoint the node does not serve, and that counts as a refusal", i+1)
			}
		}
	})
}

// TestSubjectReadsNothingCountsNoPathOfAnotherNode: a path that names a
// node other than this node's id on the subject's fabric is not this
// node's to answer — a concrete one reads UnsupportedNode, a wildcard one
// selects nothing — and is no refusal, even under an ACL that refuses the
// subject everything; the same path naming this node is one (W5 B7 L5).
func TestSubjectReadsNothingCountsNoPathOfAnotherNode(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const local, other = datatype.NodeID(0x1111), datatype.NodeID(0x9999)
		acl := &switchableACL{}
		acl.set(otherAdminEntry(0xA0AD))
		b := readsNothingBridge(t, acl, &countingOnOff{})
		concrete := rootOnOffPath()
		concrete.Node, concrete.HasNode = other, true
		wildcard := im.ConcreteAttributePath{Node: other, HasNode: true, Cluster: 0x0006, HasCluster: true}
		for name, path := range map[string]im.ConcreteAttributePath{"concrete": concrete, "wildcard": wildcard} {
			target, sub := readsNothingSubscription(path)
			target.subject.LocalNodeID = local
			for i := range 3 {
				if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
					t.Fatalf("%s, observation %d: a path of node %#x counts as a refusal of the subject on node %#x", name, i+1, other, local)
				}
			}
		}

		// The control: the path naming this node is refused, and two
		// observations of the ACL find the subject reading nothing.
		own := rootOnOffPath()
		own.Node, own.HasNode = local, true
		target, sub := readsNothingSubscription(own)
		target.subject.LocalNodeID = local
		sub.ID = 8
		b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub)
		if !b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
			t.Fatal("control: the subject refused the path of this node is not found to read nothing")
		}
	})
}

// TestSubjectReadsNothingIsNotDecidedOnAFailedACLRead: the walk is
// judged against the entries the decision listed, so an ACL source that
// fails after that listing does not turn the subject's grant into
// refusals.
func TestSubjectReadsNothingIsNotDecidedOnAFailedACLRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		acl := &switchableACL{failAfter: 1}
		acl.set(viewEntry())
		b := readsNothingBridge(t, acl, &countingOnOff{})
		target, sub := readsNothingSubscription(rootOnOffPath())
		for i := range 3 {
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatalf("observation %d: the subject granted View reads nothing once the ACL source fails", i+1)
			}
		}
	})
}

// TestSubjectReadsNothingWalksOnlyAfterAChange: the paths are read once
// for a subject that passed, and again only when the fabric's ACL or the
// served topology changed since.
func TestSubjectReadsNothingWalksOnlyAfterAChange(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		acl := &switchableACL{}
		acl.set(viewEntry())
		srv := &countingOnOff{}
		b := readsNothingBridge(t, acl, srv)
		target, sub := readsNothingSubscription(rootOnOffPath())
		observe := func(wantReads int64, what string) {
			t.Helper()
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatalf("%s: the subject granted View reads nothing", what)
			}
			if got := srv.reads.Load(); got != wantReads {
				t.Fatalf("%s: the paths were read %d times, want %d", what, got, wantReads)
			}
		}
		observe(1, "first observation")
		observe(1, "second observation of the unchanged ACL")
		observe(1, "third observation of the unchanged ACL")
		acl.set(viewEntry(), otherAdminEntry(0xA0AD))
		observe(2, "after an ACL change")
		observe(2, "after an ACL change, once more")
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		observe(3, "after a change of the served topology")
	})
}

// countingLevel is countingOnOff served as LevelControl.
type countingLevel struct{ countingOnOff }

// MatterDescribe implements [contract.ClusterServer].
func (c *countingLevel) MatterDescribe() contract.ClusterDescription {
	d := c.countingOnOff.MatterDescribe()
	d.ID = 0x0008
	return d
}

// TestSubjectReadsNothingIsDecidedAcrossAnUnchangedReassembly: what the
// refusal is judged by is the fabric's ACL and which of the subscription's
// paths the node serves, not the count of reassemblies: a host that
// reassembles an unchanged topology between two observations does not keep
// a subject that reads nothing subscribed, and a reassembly that makes one
// more of the subscription's paths served starts the count again (review
// II, R2-P3-rr-dev-03).
func TestSubjectReadsNothingIsDecidedAcrossAnUnchangedReassembly(t *testing.T) {
	t.Parallel()
	t.Run("an unchanged topology", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			acl := &switchableACL{}
			acl.set(otherAdminEntry(0xA0AD))
			b := readsNothingBridge(t, acl, &countingOnOff{})
			target, sub := readsNothingSubscription(rootOnOffPath())
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatal("the subject reads nothing after one observation, want a second one first")
			}
			if err := b.Reassemble(t.Context()); err != nil {
				t.Fatalf("Reassemble: %v", err)
			}
			if !b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatal("the subject refused every path at two observations of one ACL and one served set of paths, a reassembly of the unchanged topology between them, is not found to read nothing")
			}
		})
	})
	t.Run("one more path served", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			acl := &switchableACL{}
			acl.set(otherAdminEntry(0xA0AD))
			b := readsNothingBridge(t, acl, &countingOnOff{})
			level := rootOnOffPath()
			level.Cluster = 0x0008
			target, sub := readsNothingSubscription(rootOnOffPath(), level)
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatal("the subject reads nothing after one observation, want a second one first")
			}
			mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}, &countingLevel{}})
			if err := b.Reassemble(t.Context()); err != nil {
				t.Fatalf("Reassemble: %v", err)
			}
			if b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatal("the subject reads nothing at the first observation after one more of its paths became served, want the count started again")
			}
			if !b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub) {
				t.Fatal("the subject refused every path at two observations of one ACL and one served set of paths is not found to read nothing")
			}
		})
	})
}

// closingACL is an ACL source whose listing closes a subscription first:
// the close lands between the reporter's look-up of its target and its
// subject-access entry.
type closingACL struct {
	switchableACL
	close func()
}

func (c *closingACL) ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if c.close != nil {
		c.close()
	}
	return c.switchableACL.ListACL(ctx, fabricIndex)
}

// TestSubjectReadsNothingLeavesNoEntryForAClosedSubscription (review II,
// R2-P6-conc-0512): a subscription closed while its subject's access is
// judged — after the close released its routing — keeps no subject-access
// entry, which would otherwise outlive it for the process lifetime.
func TestSubjectReadsNothingLeavesNoEntryForAClosedSubscription(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		acl := &closingACL{}
		acl.set(otherAdminEntry(0xA0AD))
		b := newStartedBridge(t)
		mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}})
		b.AttachACLLister(acl)
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		m := subscription.NewManager(subscription.Config{}, nil)
		b.AttachSubscriptionManager(m)
		sub, err := m.Subscribe(subscription.SubscribeArgs{
			FabricIndex: 1, PeerNodeID: datatype.NodeID(readsNothingSubject), SessionID: 0x20, MinIntervalFloor: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{rootOnOffPath()},
		})
		if err != nil {
			t.Fatal(err)
		}
		target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: datatype.NodeID(readsNothingSubject), FabricFiltered: true}}
		acl.close = func() { _ = m.Close(sub.ID) }
		_ = b.subjectReadsNothing(t.Context(), b.Dispatcher(), target, sub)
		if _, ok := b.reports.accessMap().Load(sub.ID); ok {
			t.Fatal("a closed subscription keeps its subject-access entry")
		}
	})
}
