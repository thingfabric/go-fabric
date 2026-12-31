// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/jointfabric"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// FailSafeParticipant is a cluster server whose commands run under the
// node's fail-safe: what they change is undone when it expires and kept when
// the commissioning completes. The node finds one on any endpoint of its
// topology by this interface, a host's own server among them; the root's
// Wi-Fi NetworkCommissioning is one too.
//
// connectedhomeip hands its cluster of this kind the state of the fail-safe
// at construction and both ends as platform events
// (ThreadBorderRouterManagementCluster.cpp:130-150, :368-379 at 043d5633).
type FailSafeParticipant interface {
	// AttachFailSafe hands the participant the fail-safe — armed, and for
	// which fabric ([core.GeneralCommissioning.FailSafeFabric]), so a command
	// can require the one of its accessing fabric ([core.FailSafeArmedFor])
	// — and the writer of the Breadcrumb. The node calls it before it serves
	// the endpoint, again with each topology the endpoint is part of.
	AttachFailSafe(failSafe func() (datatype.FabricIndex, bool), setBreadcrumb func(uint64))
	// OnFailSafeExpired and OnCommissioningComplete are the two ends of a
	// fail-safe; fabricIndex is the fabric it was for, 0 for one armed over
	// PASE that no AddNOC gave a fabric. An expiry comes after the node's
	// credentials are rolled back and before its PASE sessions close.
	OnFailSafeExpired(ctx context.Context, fabricIndex datatype.FabricIndex)
	OnCommissioningComplete(ctx context.Context, fabricIndex datatype.FabricIndex)
}

// FailSafeCommitPreparer is a [FailSafeParticipant] with something to store
// before the commissioning is committed. PrepareCommit runs inside
// CommissioningComplete, ahead of the commit of the fabric, which is its
// last write: an error fails the command with nothing committed and the
// fail-safe still armed, and undo takes the write back when a later one
// fails. The Wi-Fi server stores its networks here, so no fabric is
// committed on a node that lost its network.
//
// It runs while the node holds off every other command of the
// commissioning: it writes its store and calls nothing of the node. A panic
// of it fails the command as an error does; a nil undo has nothing to take
// back.
type FailSafeCommitPreparer interface {
	PrepareCommit(ctx context.Context) (undo func(ctx context.Context), err error)
}

// The module's participants: the node finds them by type assertion, which a
// changed signature would fail without a word.
var (
	_ FailSafeParticipant    = (*core.WiFiNetworkCommissioning)(nil)
	_ FailSafeCommitPreparer = (*core.WiFiNetworkCommissioning)(nil)
	_ FailSafeParticipant    = (*core.ThreadNetworkCommissioning)(nil)
	_ FailSafeParticipant    = (*threadbr.ManagementServer)(nil)
	_ FailSafeParticipant    = (*jointfabric.Administrator)(nil)
)

// failSafeParticipants are the node's: the root's own, fixed when the root
// is built, and the topology's, replaced with it. What a commissioning did
// is kept root first and undone root last.
type failSafeParticipants struct {
	// contain is the node's ([Node.contain]).
	contain func(event string, fn func())

	mu           sync.Mutex
	root         []FailSafeParticipant
	participants []FailSafeParticipant
}

// all is every participant in the order of a commit.
func (s *failSafeParticipants) all() []FailSafeParticipant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Concat(s.root, s.participants)
}

// attachRoot makes srv, a server of the root under construction, a
// participant of gc's fail-safe when it is one.
func (s *failSafeParticipants) attachRoot(ctx context.Context, gc *GeneralCommissioningServer, srv contract.ClusterServer) {
	p, ok := srv.(FailSafeParticipant)
	if !ok {
		return
	}
	attachFailSafeTo(ctx, gc, p)
	s.mu.Lock()
	s.root = append(s.root, p)
	s.mu.Unlock()
}

// attachTopology replaces the topology's participants by those of t; one of
// the root's own stays the root's.
func (s *failSafeParticipants) attachTopology(ctx context.Context, gc *GeneralCommissioningServer, t *endpoint.Topology) {
	s.mu.Lock()
	root := s.root
	s.mu.Unlock()
	var found []FailSafeParticipant
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			p, ok := srv.(FailSafeParticipant)
			if !ok || slices.Contains(root, p) {
				continue
			}
			attachFailSafeTo(ctx, gc, p)
			found = append(found, p)
		}
	}
	s.mu.Lock()
	s.participants = found
	s.mu.Unlock()
}

// attachFailSafeTo hands p the fail-safe of gc and the Breadcrumb a
// completed command writes.
func attachFailSafeTo(ctx context.Context, gc *GeneralCommissioningServer, p FailSafeParticipant) {
	p.AttachFailSafe(gc.FailSafeFabric, func(v uint64) {
		_, _ = gc.MatterWrite(context.WithoutCancel(ctx), gencommdef.AttrBreadcrumb, v)
	})
}

// prepareCommit has every participant store what it must before the fabric
// is committed. undo takes all of it back; an error has done so already.
// The credentials and the fail-safe are locked around it, so a panic of a
// participant — a host's code — is its error here, and one of an undo is
// logged and the next still runs.
func (s *failSafeParticipants) prepareCommit(ctx context.Context) (undo func(ctx context.Context), err error) {
	var undos []func(ctx context.Context)
	undo = func(ctx context.Context) {
		for _, u := range slices.Backward(undos) {
			s.contain("prepare_commit_undo", func() { u(ctx) })
		}
	}
	for _, p := range s.all() {
		c, ok := p.(FailSafeCommitPreparer)
		if !ok {
			continue
		}
		u, err := prepareOne(ctx, c)
		if err != nil {
			undo(context.WithoutCancel(ctx))
			return nil, err
		}
		if u != nil {
			undos = append(undos, u)
		}
	}
	return undo, nil
}

// prepareOne is c's PrepareCommit, a panic of it an error.
func prepareOne(ctx context.Context, c FailSafeCommitPreparer) (undo func(ctx context.Context), err error) {
	defer func() {
		if r := recover(); r != nil {
			undo, err = nil, fmt.Errorf("node: PrepareCommit of %T panicked: %v", c, r)
		}
	}()
	return c.PrepareCommit(ctx)
}

// completed commits every participant, the root's first. A panic of one — a
// host's code — is logged and the next still commits.
func (s *failSafeParticipants) completed(ctx context.Context, fabricIndex datatype.FabricIndex) {
	for _, p := range s.all() {
		s.contain("commissioning_complete", func() { p.OnCommissioningComplete(ctx, fabricIndex) })
	}
}

// expired reverts every participant, the topology's in its order and the
// root's after them. A panic of one is logged and the next is still
// reverted.
func (s *failSafeParticipants) expired(ctx context.Context, fabricIndex datatype.FabricIndex) {
	s.mu.Lock()
	ps := slices.Concat(s.participants, s.root)
	s.mu.Unlock()
	for _, p := range ps {
		s.contain("fail_safe_expired", func() { p.OnFailSafeExpired(ctx, fabricIndex) })
	}
}
