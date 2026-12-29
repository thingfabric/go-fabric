// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/keysetrule"
	"thingfabric.dev/go-fabric/store"
)

// The controller's group sender on its one identity. A group message is
// sealed with the fabric's operational group key and sent to the group's
// multicast address by a node of the fabric; matter.js's controller is
// such a node — a ServerNode with the ControllerBehavior
// (ControllerBehavior.ts:43-50 at 2fc8945be) that serves GroupKeyManagement
// and sends through its own interface. matterjs-server composes its
// controller so (packages/ws-controller/src/controller/ControllerNode.ts:33
// at 9df552b). Earlier the reference controller ran a second node for it
// (BD-chip-ControllerCLI-OwnNode); now the controller holds the key sets it
// writes to the members in its own database and sends as RootNodeID through
// its own socket.

// openGroups composes the manager and gives it the controller's socket,
// or [Config.GroupTransport].
func (c *Controller) openGroups(ctx context.Context, cfg Config, log *slog.Logger) error {
	// The own fabric row the key sets hang on is settled in New, before the
	// socket opens (ensureFabricRow).
	st := c.st
	m, err := groups.NewManager(st, log)
	if err != nil {
		return err
	}
	m.SetClock(c.clock)
	m.SetInteractionModelRevision(c.version.InteractionModelRevision())
	if cfg.GroupTransport != nil {
		m.SetTransport(cfg.GroupTransport)
	} else {
		m.SetTransport(c.udp)
	}
	if err := m.Load(ctx); err != nil {
		return err
	}
	c.groups = &Groups{c: c, mgr: m}
	return nil
}

// readyFabric keeps the controller's own fabric in its database
// ([Controller.ensureFabricRow]) and logs which one it is.
func (c *Controller) readyFabric(ctx context.Context, log *slog.Logger) error {
	if err := c.ensureFabricRow(ctx, c.st); err != nil {
		return err
	}
	log.DebugContext(ctx, "controller.fabric.ready", slog.Int("fabric_index", int(c.fabricIndex())),
		slog.Uint64("fabric_id", uint64(c.fabric.FabricID)), slog.Uint64("node_id", uint64(c.fabric.RootNodeID)))
	return nil
}

// ensureFabricRow keeps the controller's own fabric in the node tables of
// its database, at the commissioner's fabric index and with RootNodeID as
// the node id — the row the group key sets hang on. A row left by the
// former own node (the same fabric, that node's id) is taken over; a row
// of another fabric at that index is a configuration error.
func (c *Controller) ensureFabricRow(ctx context.Context, st *store.Store) error {
	idx := c.fabricIndex()
	rec, err := st.GetFabric(ctx, idx)
	switch {
	case errors.Is(err, store.ErrFabricNotFound):
		var compressed [8]byte
		if hf, ok := c.fabric.Lookup(c.fabric.AddressOf(c.fabric.RootNodeID)); ok && hf.Identity != nil {
			compressed = hf.Identity.CompressedFabricID
		}
		_, err = st.AddFabric(ctx, store.FabricRecord{
			FabricIndex: idx, FabricID: c.fabric.FabricID, NodeID: c.fabric.RootNodeID, RootPublicKey: c.fabric.RootPublicKey,
			RootCert: c.fabric.CA.RootCert(), VendorID: c.fabric.RootVendorID, Label: c.fabric.CurrentLabel(), CompressedID: compressed,
		})
		return err
	case err != nil:
		return err
	case rec.FabricID != c.fabric.FabricID:
		return fmt.Errorf("%w: the database holds another fabric at index %d", ErrConfiguration, idx)
	case rec.NodeID != c.fabric.RootNodeID:
		// The row's resumption records were made under the former own
		// node's id; the controller's CASE client reads this table
		// (handshake.StoreResumption), and a resumption with one of them
		// would hand the peer a session it takes for that node. They go
		// with the take-over, as a node deletes a fabric's records when its
		// identity on the fabric changes.
		if err := st.RemoveResumptionsByFabric(ctx, idx); err != nil {
			return err
		}
		return st.UpdateFabricNodeID(ctx, idx, c.fabric.RootNodeID)
	}
	return nil
}

// GroupAddressPolicy is the multicast address the members of a group listen
// on, and so the one the controller sends to. The zero value is the group's own
// address.
type GroupAddressPolicy uint8

const (
	// GroupAddressPerGroup is the address derived from the fabric and the
	// group id: Groupcast's MulticastAddrPolicyEnum PerGroup, and the address
	// of every member that serves the Groups cluster only.
	GroupAddressPerGroup GroupAddressPolicy = iota
	// GroupAddressIANA is FF05::FA, the one address all such groups share:
	// Groupcast's IanaAddr, what a member that joined with that policy listens
	// on.
	GroupAddressIANA
)

// String names the policy.
func (p GroupAddressPolicy) String() string {
	switch p {
	case GroupAddressPerGroup:
		return "per group"
	case GroupAddressIANA:
		return "IANA"
	default:
		return fmt.Sprintf("GroupAddressPolicy(%d)", uint8(p))
	}
}

// Group is what the controller holds to send to a group of its fabric.
type Group struct {
	// ID is the group, not 0.
	ID datatype.GroupID
	// KeySet is the key set the group's messages are sealed with. The caller
	// writes the same one to the members (KeySetWrite, and the group's entry
	// in GroupKeyMap or a Groupcast JoinGroup). Its id is not 0, the IPK's.
	// Its FabricIndex is the controller's, whatever it says. A key set belongs
	// to the fabric: groups that name the same id share it, and the keys set
	// last count for all of them.
	KeySet GroupKeySet
	// AddressPolicy is the address the members listen on.
	AddressPolicy GroupAddressPolicy
}

// GroupRequestOptions configures [Groups.Invoke] and [Groups.Write]
// ([groups.RequestOptions]).
type GroupRequestOptions = groups.RequestOptions

// Errors of [Groups]. Nothing was sent when one is returned.
var (
	// ErrGroupNoKey: the controller holds no key set for the group.
	ErrGroupNoKey = groups.ErrNoKey
	// ErrGroupKeyNotStarted: every epoch of the group's key set is still to
	// come.
	ErrGroupKeyNotStarted = groups.ErrKeyNotStarted
	// ErrGroupInvalidOperation: a group cannot carry the request, a timed one
	// or a path that names an endpoint.
	ErrGroupInvalidOperation = groups.ErrInvalidGroupOperation
	// ErrGroupInvalidID: 0 is no group id.
	ErrGroupInvalidID = groups.ErrInvalidGroupID
	// ErrGroupKeySet: the group's key set has a key that is not 16 bytes, or
	// epochs that do not go together. Its members refuse it too.
	ErrGroupKeySet = errors.New("controller: invalid group key set")
	// ErrGroupNoInterface: the controller has no socket for the group's
	// multicast address.
	ErrGroupNoInterface = groups.ErrNoInterface
)

// Groups is the groups the controller sends to, [Controller.Groups]: their
// keys and addresses, kept in the controller's database, and the requests to
// them. It makes no node a member of a group; that is the caller's, on the
// nodes. Safe for concurrent use; after [Controller.Close] its methods answer
// [ErrClosed], as does a request or List that Close overtook and that failed.
//
// A request never sees half a change. Invoke, Write and List wait for the Set or
// Remove that runs and for one that waits its turn; Set and Remove wait for the
// change before them and for the requests in flight. Each wait ends with the
// context of the call that waits, with nothing sent or written. A change that
// has begun is not given up with its context, but the database has a bounded
// time to take it.
type Groups struct {
	c   *Controller
	mgr *groups.Manager
	// gate is held by a request and by a change. It is taken before closeMu
	// and never under it, so that nothing that waits at it holds Close.
	gate groupGate
}

// groupChangeTimeout bounds each of the two steps of a change of the groups:
// the change itself, and the clean-up after it with the reading back. It is
// longer than a write waits for a database another connection holds
// (busy_timeout, 5 s), which is no failure yet.
const groupChangeTimeout = 10 * time.Second

// groupStep is one step of a change on the store.
type groupStep func(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex) error

// Groups is the groups the controller sends to, never nil: once Close has begun,
// its methods answer [ErrClosed].
func (c *Controller) Groups() *Groups { return c.groups }

// Set keeps group in the controller's database, in place of what it held for
// the group before; a key set no group names any more goes. A request that is
// being sent leaves with the key and the address before, and Set waits for it;
// one made while Set runs waits for Set, and leaves with those set here, as
// does every later one. A group id 0, a key set id 0, an unknown
// address policy and a key set a member refuses are errors, and nothing is
// written. After another error, a database that did not answer in its time
// among them, requests go on with what the database holds, or with the former
// keys when it cannot be read, and Set may be called again.
//
// A key set is judged as KeySetWrite judges it, with [ErrGroupKeySet]: each key
// is 16 bytes, epoch 0 has a key and a start time above 0, and a further epoch
// has a key and a start time after that of the epoch before it, or neither. An
// epoch whose start time is the highest value is not in use and is not kept. A
// set that is in the database already is not judged: requests go on with it.
// BD-Matter-Controller-GroupKeySetJudged.
//
// The policy is kept as the Groupcast properties of the group on the
// controller's own fabric (notes/parity/by_design.md
// BD-Matter-Controller-GroupAddressPolicyPersisted).
func (g *Groups) Set(ctx context.Context, group Group) error {
	switch {
	case group.ID == 0:
		return ErrGroupInvalidID
	case group.KeySet.GroupKeySetID == 0:
		return fmt.Errorf("%w: key set 0 is the fabric's IPK and seals no group's messages", ErrConfiguration)
	case group.AddressPolicy > GroupAddressIANA:
		return fmt.Errorf("%w: unknown address policy %d of group %d", ErrConfiguration, group.AddressPolicy, group.ID)
	}
	keySet, err := keysetrule.Judge(group.KeySet)
	if err != nil {
		return fmt.Errorf("%w: key set %d of group %d: %w", ErrGroupKeySet, group.KeySet.GroupKeySetID, group.ID, err)
	}
	group.KeySet = keySet
	return g.change(ctx, func(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex) error {
		return g.store(ctx, st, fabricIndex, group)
	})
}

// store writes group: the key set first, which the store may refuse; the
// mapping, which puts it in force, after the address.
func (g *Groups) store(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex, group Group) error {
	group.KeySet.FabricIndex = fabricIndex
	if err := st.UpsertGroupKeySet(ctx, group.KeySet); err != nil {
		return err
	}
	if err := g.setAddressPolicy(ctx, fabricIndex, group.ID, group.AddressPolicy); err != nil {
		return err
	}
	return st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: fabricIndex, GroupID: group.ID, GroupKeySetID: group.KeySet.GroupKeySetID})
}

// Remove forgets what the controller holds for the group: its key set, unless
// another group names it, and its address policy. The members keep theirs. A
// group the controller does not hold is no error.
func (g *Groups) Remove(ctx context.Context, id datatype.GroupID) error {
	if id == 0 {
		return ErrGroupInvalidID
	}
	return g.change(ctx, func(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex) error {
		before, err := st.ListGroupKeyMappings(ctx, fabricIndex)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(before, func(m store.GroupKeyMapping) bool { return m.GroupID == id }) {
			if err := st.RemoveGroupKeyMapping(ctx, fabricIndex, id); err != nil {
				return err
			}
		}
		return g.mgr.RemoveGroupProperties(ctx, fabricIndex, id)
	})
}

// List is the groups the controller holds a key set for, by id, with the keys
// themselves.
func (g *Groups) List(ctx context.Context) ([]Group, error) {
	release, err := g.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	out, err := g.list(ctx)
	if err != nil {
		return nil, g.closedOr(err)
	}
	return out, nil
}

// list reads the groups from the store, under the gate.
func (g *Groups) list(ctx context.Context) ([]Group, error) {
	st, fabricIndex := g.c.st, g.c.fabricIndex()
	mappings, err := st.ListGroupKeyMappings(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	keySets, err := st.ListGroupKeySets(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	properties, err := st.ListGroupcastGroups(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	var out []Group
	for _, m := range mappings {
		i := slices.IndexFunc(keySets, func(ks store.GroupKeySet) bool { return ks.GroupKeySetID == m.GroupKeySetID })
		if i < 0 {
			continue
		}
		group := Group{ID: m.GroupID, KeySet: keySets[i]}
		if slices.ContainsFunc(properties, func(p store.GroupcastGroup) bool {
			return p.GroupID == m.GroupID && p.McastAddrPolicy == uint8(groupcastdef.MulticastAddrPolicyIanaAddr)
		}) {
			group.AddressPolicy = GroupAddressIANA
		}
		out = append(out, group)
	}
	slices.SortFunc(out, func(a, b Group) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Invoke sends the command req names to the group, once. A nil error means that
// it left: no member acknowledges or answers a group command.
func (g *Groups) Invoke(ctx context.Context, id datatype.GroupID, req spec.RequestPayload, opts GroupRequestOptions) error {
	return g.send(ctx, id, func(s *groups.Sender) error { return s.Invoke(ctx, req, opts) })
}

// Write writes one attribute on the group, once; path names the cluster and the
// attribute and no endpoint. A nil error means that it left, as for [Groups.Invoke].
func (g *Groups) Write(ctx context.Context, id datatype.GroupID, path client.AttributePath, value spec.Encodable, opts GroupRequestOptions) error {
	return g.send(ctx, id, func(s *groups.Sender) error { return s.Write(ctx, path, value, opts) })
}

// send runs request on the group's sender under the gate, so no change ends the
// sender under it.
func (g *Groups) send(ctx context.Context, id datatype.GroupID, request func(*groups.Sender) error) error {
	release, err := g.enter(ctx)
	if err != nil {
		return err
	}
	defer release()
	s, err := g.mgr.Sender(ctx, g.c.fabricIndex(), id)
	if err == nil {
		err = request(s)
	}
	return g.closedOr(err)
}

// closedOr is err, or ErrClosed for one that came after Close had begun: Close
// does not wait for a request, and takes the socket and the host its database
// from under it.
func (g *Groups) closedOr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := g.c.open(); !ok {
		return ErrClosed
	}
	return err
}

// enter takes the gate for a request, on a controller that is open before the
// wait and after it.
func (g *Groups) enter(ctx context.Context) (release func(), err error) {
	if _, ok := g.c.open(); !ok {
		return nil, ErrClosed
	}
	if release, err = g.gate.request(ctx); err != nil {
		return nil, err
	}
	if _, ok := g.c.open(); !ok {
		release()
		return nil, ErrClosed
	}
	return release, nil
}

// change runs one change of the stored groups, alone and under the closed gate:
// Close waits for it, and after Close nothing is written. Once begun it is not
// given up with ctx, or it would leave a part. Whether fn failed or not, no
// unmapped key set stays and the manager holds what the store does; that has a
// time of its own, which a store that used up fn's has not taken.
func (g *Groups) change(ctx context.Context, fn groupStep) error {
	if _, ok := g.c.open(); !ok {
		return ErrClosed
	}
	release, err := g.gate.change(ctx)
	if err != nil {
		return err
	}
	defer release()
	g.c.closeMu.RLock()
	defer g.c.closeMu.RUnlock()
	if g.c.closed {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	bounded := func(fn groupStep) error {
		ctx, cancel := clock.WithTimeout(ctx, g.c.clock, groupChangeTimeout)
		defer cancel()
		return fn(ctx, g.c.st, g.c.fabricIndex())
	}
	return errors.Join(bounded(fn), bounded(func(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex) error {
		return errors.Join(dropUnmappedKeySets(ctx, st, fabricIndex), g.mgr.Reload(ctx, fabricIndex))
	}))
}

// setAddressPolicy keeps the policy of a group: a group without properties is
// on its own address.
func (g *Groups) setAddressPolicy(ctx context.Context, fabricIndex datatype.FabricIndex, id datatype.GroupID, policy GroupAddressPolicy) error {
	if policy == GroupAddressPerGroup {
		return g.mgr.RemoveGroupProperties(ctx, fabricIndex, id)
	}
	return g.mgr.UpdateGroupProperties(ctx, fabricIndex, id, func(p *groups.GroupProperties) {
		p.McastAddrPolicy = groupcastdef.MulticastAddrPolicyIanaAddr
	})
}

// dropUnmappedKeySets removes the key sets of the fabric no group is mapped to,
// one a failed [Groups.Set] left among them. Key set 0 is the fabric's and
// stays.
func dropUnmappedKeySets(ctx context.Context, st *store.Store, fabricIndex datatype.FabricIndex) error {
	mappings, err := st.ListGroupKeyMappings(ctx, fabricIndex)
	if err != nil {
		return err
	}
	keySets, err := st.ListGroupKeySets(ctx, fabricIndex)
	if err != nil {
		return err
	}
	for _, ks := range keySets {
		id := ks.GroupKeySetID
		if id == 0 || slices.ContainsFunc(mappings, func(m store.GroupKeyMapping) bool { return m.GroupKeySetID == id }) {
			continue
		}
		if err := st.RemoveGroupKeySet(ctx, fabricIndex, id); err != nil {
			return err
		}
	}
	return nil
}
