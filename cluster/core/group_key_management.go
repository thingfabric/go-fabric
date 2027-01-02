// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/keysetrule"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// GroupKeyManagement implements the Matter GroupKeyManagement cluster
// (0x003F) per Matter Core Specification 1.6.1 §11.2 (cluster revision 4). Mandatory on
// the Root endpoint; fabric-scoped attributes (GroupKeyMap,
// GroupTable) are filtered to the requesting fabric by the IM layer
// before the cluster sees them.
//
// The cluster is a thin facade over [store.Store] — every read goes
// through the store, every write commits to it.
type GroupKeyManagement struct {
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements
	// description is [GroupKeyManagement.MatterDescribe]'s value, inst's with
	// the global attributes, which nothing changes.
	description contract.ClusterDescription

	store GroupStoreFacade

	// maxGroupsPerFabric and maxGroupKeysPerFabric are the limits, fixed at
	// construction.
	maxGroupsPerFabric    uint16
	maxGroupKeysPerFabric uint16

	// groups is the operational group state this cluster keeps current —
	// matter.js's GroupKeyManagementServer drives `fabric.groups` the same
	// way (setFromGroupKeySet, removeGroupKeySet, groupKeyIdMap). nil
	// leaves the cluster a pure store facade with an empty GroupTable.
	groups *groups.Manager

	// writeMu serialises a controller's GroupKeyMap writes: one write's
	// read of the fabric's bindings, its comparison and its store are one
	// step, so a write that answers unchanged has stored nothing, a
	// concurrent write's change is never undone under it, and two writes
	// never leave a mixture of both lists (matter.js holds the datasource
	// across a write's change and the commit's comparison,
	// packages/node/src/behavior/state/managed/Datasource.ts:1554-1559 and
	// :1662-1673 at 2fc8945be). Groupcast's binding changes take it too
	// (setGroupKeyMapping, removeGroupKeyMapping). It is taken before mu,
	// never under it, and the store is called under it.
	writeMu sync.Mutex
	// keySetMu makes a key set's budget check and its store one step —
	// KeySetWrite's and Groupcast's key creation alike — so concurrent
	// creations never exceed MaxGroupKeysPerFabric. It is taken before mu,
	// never under it, and the store is called under it.
	keySetMu sync.Mutex
	// mu guards the fields below.
	mu sync.RWMutex
	// staleGroups are the fabrics whose operational group state a reload
	// could not refresh after a stored change (syncGroups); the retry on
	// the clock and each later command or write of the server reload them
	// again. retryTimer is the armed retry (nil while none), retryDelay the
	// wait of the next one.
	staleGroups fabricMarks
	retryTimer  clock.Timer
	retryDelay  time.Duration
	clk         clock.Clock
	// retrySeq names the armed retry: a callback whose number is not the
	// armed one (stopped or superseded) does nothing. quiesceEpoch counts
	// MatterClose calls: a retry that was running when the server was
	// quiesced arms no next one.
	retrySeq     uint64
	quiesceEpoch uint64
	// mapHeld and tableHeld name each fabric whose GroupKeyMap rows, and
	// whose GroupTable entries, the server last saw non-empty in the store:
	// at construction, at a read, at a write or a group table change. The
	// store's fabric cascade removes a fabric's rows before the drop runs,
	// so the drop asks the store only for a fabric named here, and an empty
	// answer is the attribute shrinking.
	mapHeld, tableHeld fabricMarks
	// tableMarkMu makes a GroupTable mark's store read and its mark one
	// step (markTableHeld, and the drop's read and clear): of two group
	// table changes at once, the mark is the store's answer to the later
	// read, so a removal's stale empty answer never clears the mark of an
	// addition after it. It is taken after writeMu and before mu; the store
	// is called under it.
	tableMarkMu sync.Mutex
	// reloadMu serialises reloadGroups: a failed reload's forget never
	// lands after a concurrent reload that succeeded and found nothing
	// stale to re-announce. It is taken before mu, never under it.
	reloadMu sync.Mutex

	// logger receives the server's diagnostics (GroupKeyMgmtConfig.Logger).
	logger *slog.Logger

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped at construction (non-zero sentinel) and after every
	// successful GroupKeyMap / GroupKeySet mutation so DataVersionFilter
	// evaluation works correctly. Satisfies
	// [contract.ClusterDataVersion]. Mirrors matter.js behavior
	// layer auto-tracking and chip's ember dirty-marking in
	// src/app/clusters/group-key-mgmt-server/.
	dataVersion contract.DataVersionTracker
	// changes reports what moves outside a write of this cluster: a
	// fabric drop's removal of GroupKeyMap rows and GroupTable entries
	// ([GroupKeyManagement.OnAttributeChange]).
	changes cluster.AttributeChanges

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// fabricMarks is a set of fabrics; the zero value is empty and ready.
type fabricMarks map[datatype.FabricIndex]struct{}

func (m fabricMarks) has(fabric datatype.FabricIndex) bool {
	_, ok := m[fabric]
	return ok
}

// set marks fabric, or takes its mark.
func (m *fabricMarks) set(fabric datatype.FabricIndex, on bool) {
	switch {
	case !on:
		delete(*m, fabric)
	case *m == nil:
		*m = fabricMarks{fabric: {}}
	default:
		(*m)[fabric] = struct{}{}
	}
}

// GroupStoreFacade is the subset of [store.Store] this cluster uses.
// ListFabrics is what an unfiltered read of a fabric-scoped list covers.
type GroupStoreFacade interface {
	FabricSource
	UpsertGroupKeySet(ctx context.Context, rec store.GroupKeySet) error
	GetGroupKeySet(ctx context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) (store.GroupKeySet, error)
	ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.GroupKeySet, error)
	RemoveGroupKeySet(ctx context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) error
	SetGroupKeyMapping(ctx context.Context, m store.GroupKeyMapping) error
	RemoveGroupKeyMapping(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error
	// ReplaceGroupKeyMappings is a GroupKeyMap write's one store write: the
	// fabric's whole map, atomic.
	ReplaceGroupKeyMappings(ctx context.Context, fabricIndex datatype.FabricIndex, mappings []store.GroupKeyMapping) error
	ListGroupKeyMappings(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.GroupKeyMapping, error)
	// ListGroupTable is the fabric's GroupTable entries: whether the removal
	// of the fabric takes some with it, and so is reported.
	ListGroupTable(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.GroupTableEntry, error)
}

// The cluster's elements, from the generated definition.
const (
	groupKeyMgmtClusterID = gkmdef.ClusterID

	groupKeyMgmtAttrGroupKeyMap           = gkmdef.AttrGroupKeyMap
	groupKeyMgmtAttrGroupTable            = gkmdef.AttrGroupTable
	groupKeyMgmtAttrMaxGroupsPerFabric    = gkmdef.AttrMaxGroupsPerFabric
	groupKeyMgmtAttrMaxGroupKeysPerFabric = gkmdef.AttrMaxGroupKeysPerFabric
)

// groupKeyMgmtInst is the definition bound to what the server serves: no
// feature, the mandatory elements.
var groupKeyMgmtInst = derived(gkmdef.Definition, specserver.Selection{})

// Errors.
// errGroupKeyMgmtInvalidArg is returned for a payload of the wrong Go type
// and answers INVALID_COMMAND.
var errGroupKeyMgmtInvalidArg error = spec.Errorf(contract.StatusInvalidCommand, "core: GroupKeyManagement invalid argument")

// errGroupKeyMgmtInvalidValue is returned for an attribute write's value of
// the wrong Go type: INVALID_DATA_TYPE.
var errGroupKeyMgmtInvalidValue error = spec.Errorf(contract.StatusInvalidDataType, "core: GroupKeyManagement invalid value")

// GroupKeyMgmtConfig drives [NewGroupKeyManagement]. Defaults mirror
// matter.js GroupKeyManagementServer.ts:788-789 at 2fc8945be
// (maxGroupKeysPerFabric = 20, maxGroupsPerFabric = 22). Spec floors
// per Matter §11.2.4 are maxGroupKeysPerFabric ≥ 3 and
// maxGroupsPerFabric ≥ 4.
type GroupKeyMgmtConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Store is the group key store; required.
	Store GroupStoreFacade

	MaxGroupsPerFabric    uint16
	MaxGroupKeysPerFabric uint16
	// Groups is the node's operational group state. When set, every key
	// set and GroupKeyMap change is applied to it, its MaxGroupsPerFabric
	// cap follows this cluster's attribute, and GroupTable is read from
	// it. A node with a Groups server must set it — without it the group
	// table stays empty and no group message can be authenticated.
	Groups *groups.Manager
	// Logger receives the server's diagnostics; nil uses slog.Default().
	Logger *slog.Logger
	// Clock runs the retry of a group state whose reload failed
	// (staleRetryFirst, doubling up to staleRetryMax); nil is
	// [clock.System].
	Clock clock.Clock
}

// The retry of a fabric's group state after a reload failed: the first
// after staleRetryFirst, each next one doubled up to staleRetryMax, while
// any fabric is marked stale.
const (
	staleRetryFirst = time.Second
	staleRetryMax   = time.Minute
)

// matter.js defaults — see GroupKeyManagementServer.ts:788-789 at 2fc8945be (the
// server overrides the schema minimums: maxGroupKeysPerFabric = 20,
// maxGroupsPerFabric = 22, "aligned with Groupcast quota=floor(44/2)").
const (
	defaultMaxGroupsPerFabric    uint16 = 22
	defaultMaxGroupKeysPerFabric uint16 = 20
)

// NewGroupKeyManagement constructs the cluster.
func NewGroupKeyManagement(cfg GroupKeyMgmtConfig) (*GroupKeyManagement, error) {
	if err := versiondef.Check(cfg.Version, "core.GroupKeyMgmtConfig"); err != nil {
		return nil, err
	}
	inst, err := groupKeyMgmtInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	s := cfg.Store
	if s == nil {
		return nil, errors.New("core: GroupKeyManagement store is required")
	}
	if cfg.MaxGroupsPerFabric == 0 {
		cfg.MaxGroupsPerFabric = defaultMaxGroupsPerFabric
	}
	if cfg.MaxGroupKeysPerFabric == 0 {
		cfg.MaxGroupKeysPerFabric = defaultMaxGroupKeysPerFabric
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	g := &GroupKeyManagement{
		profile:               cfg.Version,
		inst:                  inst,
		description:           describeWithGlobals(inst, groupKeyMgmtAttrGroupTable),
		store:                 s,
		groups:                cfg.Groups,
		maxGroupsPerFabric:    cfg.MaxGroupsPerFabric,
		maxGroupKeysPerFabric: cfg.MaxGroupKeysPerFabric,
		logger:                logger,
		clk:                   clock.Or(cfg.Clock),
	}
	// Seed DataVersion at a non-zero sentinel on construction so
	// DataVersionFilter=0 does not produce a false-positive cache hit on
	// the first read.
	g.dataVersion.Bump()
	if g.groups != nil {
		// The cap AddGroup enforces is this cluster's attribute
		// (matter.js addEndpointForGroup reads state.maxGroupsPerFabric),
		// and a membership change is a GroupTable change.
		g.groups.SetMaxGroupsPerFabric(int(cfg.MaxGroupsPerFabric))
		g.groups.OnGroupTableChanged(func(f datatype.FabricIndex) {
			g.dataVersion.Bump()
			g.markTableHeld(context.Background(), f)
		})
	}
	g.dropMappingsToKeySet0(contract.WithSubject(context.Background(), contract.InternalSubject()))
	g.loadHeld(context.Background())
	return g, nil
}

// loadHeld marks every fabric the store lists whose GroupKeyMap rows or
// GroupTable entries are not empty (mapHeld, tableHeld). A list that
// fails marks nothing: such a fabric is marked at its next read, write or
// group table change.
func (g *GroupKeyManagement) loadHeld(ctx context.Context) {
	recs, err := g.store.ListFabrics(ctx)
	if err != nil {
		return
	}
	for i := range recs {
		f := recs[i].FabricIndex
		if rows, err := g.store.ListGroupKeyMappings(ctx, f); err == nil {
			g.setMapHeld(f, len(rows) > 0)
		}
		g.markTableHeld(ctx, f)
	}
}

// markTableHeld records whether the store holds GroupTable entries of
// fabric; a store without the list, or a list that fails, leaves the mark.
// A server without a group state serves an empty GroupTable and marks
// nothing.
func (g *GroupKeyManagement) markTableHeld(ctx context.Context, fabric datatype.FabricIndex) {
	if g.groups == nil {
		return
	}
	g.tableMarkMu.Lock()
	defer g.tableMarkMu.Unlock()
	n, ok := g.tableRows(ctx, fabric)
	if ok {
		g.setTableHeld(fabric, n > 0)
	}
}

// tableRows is the number of fabric's GroupTable entries the store holds;
// false when the store fails.
func (g *GroupKeyManagement) tableRows(ctx context.Context, fabric datatype.FabricIndex) (int, bool) {
	rows, err := g.store.ListGroupTable(ctx, fabric)
	if err != nil {
		return 0, false
	}
	return len(rows), true
}

// setMapHeld records whether the store holds GroupKeyMap rows of fabric.
func (g *GroupKeyManagement) setMapHeld(fabric datatype.FabricIndex, on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mapHeld.set(fabric, on)
}

// setTableHeld records whether it holds GroupTable entries of fabric.
func (g *GroupKeyManagement) setTableHeld(fabric datatype.FabricIndex, on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tableHeld.set(fabric, on)
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// fabric's removal ([GroupKeyManagement.MatterDropFabric]) that takes the
// fabric's GroupKeyMap rows or GroupTable entries out of the attributes
// advances the DataVersion once and tells the listeners of the attributes
// that shrank, after its locks are released; a write by the node itself
// ([GroupKeyManagement.MatterWrite]) does the same for GroupKeyMap. A
// controller's write is reported by the bridge itself.
//
// cb gets the context of the change, without its cancellation.
func (g *GroupKeyManagement) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return g.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (g *GroupKeyManagement) SettleChanges(ctx context.Context) { g.changes.SettleChanges(ctx) }

// MatterDropFabric implements [contract.FabricScopedState]. The store's
// fabric cascade removes the fabric's key sets, GroupKeyMap rows and
// GroupTable entries, and the group state forgets the fabric
// ([groups.Manager.ForgetFabric]); the server keeps nothing of its own. A
// drop that takes GroupKeyMap rows or GroupTable entries out of the
// attributes — a fabric the server saw rows of, whose rows the store no
// longer holds — advances the DataVersion once and reports the attributes
// that shrank; a drop that removes nothing — the second drop of a fabric,
// the drop at an index whose rows the store holds — moves and reports
// nothing.
func (g *GroupKeyManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	moved := g.dropFabric(ctx, fabricIndex)
	if len(moved) > 0 {
		g.changes.NotifyUnstated(ctx, contract.OriginUnknown, moved...)
	}
	return nil
}

// dropFabric is [GroupKeyManagement.MatterDropFabric]'s change under writeMu: the
// attributes that shrank.
func (g *GroupKeyManagement) dropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (moved []datatype.AttributeID) {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.RLock()
	mapHad, tableHad := g.mapHeld.has(fabricIndex), g.tableHeld.has(fabricIndex)
	g.mu.RUnlock()
	if mapHad {
		// A list that fails keeps the mark, so a later drop asks again.
		if rows, err := g.store.ListGroupKeyMappings(ctx, fabricIndex); err == nil && len(rows) == 0 {
			g.setMapHeld(fabricIndex, false)
			moved = append(moved, groupKeyMgmtAttrGroupKeyMap)
		}
	}
	if tableHad {
		g.tableMarkMu.Lock()
		defer g.tableMarkMu.Unlock()
		if n, ok := g.tableRows(ctx, fabricIndex); ok && n == 0 {
			g.setTableHeld(fabricIndex, false)
			moved = append(moved, groupKeyMgmtAttrGroupTable)
		}
	}
	if len(moved) > 0 {
		g.dataVersion.Bump()
	}
	return moved
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// whose GroupKeyMap rows or GroupTable entries the server saw held.
func (g *GroupKeyManagement) MatterHeldFabrics() []datatype.FabricIndex {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]datatype.FabricIndex, 0, len(g.mapHeld)+len(g.tableHeld))
	for f := range g.mapHeld {
		out = append(out, f)
	}
	for f := range g.tableHeld {
		if !g.mapHeld.has(f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// dropMappingsToKeySet0 removes every stored GroupKeyMap entry that maps a
// group to key set 0, the fabric's IPK, and logs each one. The entry's
// GroupKeySetId is "1 to 65535" (checkMappedKeySet), and an earlier
// version of this module stored such an entry from a write it accepted. It
// is inert — key set 0 never authenticates a group message (groups/
// manager.go loadFabric keeps the IPK out of the key sets a group message
// is decoded with) — but it would
// be served, and every list append of its fabric, judged with the
// fabric's whole list, would fail on it. matter.js holds a behavior's
// stored state to the model as it initialises (packages/node/src/behavior/
// internal/ServerBehaviorBacking.ts:64-67 at 2fc8945be) and so never serves
// such an entry. The node removes a removed fabric's state at start the
// same way (node/fabric_state.go, reconcileFabricState). Best-effort: a
// store error is logged, and the entry stays for the next start.
//
// The removal covers the fabrics a request-free read covers (readFabrics):
// every fabric the store lists, or else every fabric the Groups manager
// holds. A store that cannot list fabrics, with no Groups manager set,
// covers none — nothing is scanned, removed or logged, and such an entry
// is served as before. Every [store.Port] lists fabrics.
func (g *GroupKeyManagement) dropMappingsToKeySet0(ctx context.Context) {
	fabrics, err := g.readFabrics(ctx)
	if err != nil {
		g.logger.WarnContext(ctx, "matter.group_key_management.keyset0_mapping_scan_failed", slog.Any("err", err))
		return
	}
	for _, fabric := range fabrics {
		mappings, err := g.store.ListGroupKeyMappings(ctx, fabric)
		if err != nil {
			g.logger.WarnContext(ctx, "matter.group_key_management.keyset0_mapping_scan_failed", slog.Int("fabric_index", int(fabric)), slog.Any("err", err))
			continue
		}
		dropped := false
		for _, m := range mappings {
			if checkMappedKeySet(m.GroupKeySetID) == nil {
				continue
			}
			if err := g.store.RemoveGroupKeyMapping(ctx, fabric, m.GroupID); err != nil {
				g.logger.WarnContext(ctx, "matter.group_key_management.keyset0_mapping_drop_failed",
					slog.Int("fabric_index", int(fabric)), slog.Int("group_id", int(m.GroupID)), slog.Any("err", err))
				continue
			}
			dropped = true
			g.logger.WarnContext(ctx, "matter.group_key_management.keyset0_mapping_dropped",
				slog.Int("fabric_index", int(fabric)), slog.Int("group_id", int(m.GroupID)),
				slog.String("hint", "a GroupKeyMap entry mapped the group to key set 0, the IPK; the group has no key set mapped now"))
		}
		if dropped {
			g.syncGroups(ctx, fabric)
		}
	}
}

// syncGroups applies a committed key set / GroupKeyMap change to the
// operational group state. Mirrors the fabric.groups calls of matter.js
// GroupKeyManagementServer (keySetWrite → setFromGroupKeySet,
// keySetRemove → removeGroupKeySet, #updateGroupKeyMap →
// groupKeyIdMap).
//
// The group state follows the committed state, as matter.js's does since
// 8f562cda9: it syncs the fabric's groups in a transaction conclusion
// hook, only for a transaction that did not roll back
// (GroupKeyManagementServer.ts:239-241, :309-320 at 2fc8945be). Here the
// store write is the commit: the state is reloaded from the store after
// the store took the write, so a write the store refused changes no group
// state. A reload that fails after the store took the write has no
// matter.js counterpart: the command succeeds and the stale group state
// is reloaded.
//
// A reload that fails is logged, the fabric marked stale and its group
// state dropped, failing closed (reloadGroups); the change answers success
// for what is stored, and the next command or write of this server
// reloads the fabric again (reloadStale).
func (g *GroupKeyManagement) syncGroups(ctx context.Context, fabric datatype.FabricIndex) {
	if g.groups == nil {
		return
	}
	g.reloadStale(ctx)
	g.reloadGroups(ctx, fabric, nil)
}

// reloadGroups reloads fabric's operational group state. A reload that
// fails leaves the fabric marked stale and fails closed: the fabric's
// group state leaves the manager at once (groups.Manager.ForgetFabric) —
// its keys, so a key set the store no longer holds stops authenticating
// group messages whether or not the next reload succeeds, and the
// reception state of every key of the fabric, the surviving key sets'
// too, so their senders re-synchronise on the first counter seen, as
// after a restart. The manager loads the fabric from the store again on
// its next use, and the retry on the clock (armRetryLocked) reloads it
// until a reload succeeds. The reload that succeeds after a stale mark
// re-announces the memberships the forget withdrew (groups.Manager.Load).
// A fabric the store no longer holds is unmarked and forgotten as well.
// Serialised by reloadMu.
//
// by is the retry that reloads, nil for a command or a write.
func (g *GroupKeyManagement) reloadGroups(ctx context.Context, fabric datatype.FabricIndex, by *staleRetry) {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	err := g.groups.Reload(ctx, fabric)
	g.mu.Lock()
	was := g.staleGroups.has(fabric)
	switch {
	case err == nil && was:
		// The memberships the forget withdrew are announced again; the
		// fabric is unmarked — and the retry stopped and its backoff reset
		// — only once that succeeded. A failed announcement keeps the mark
		// and the retry owed, its backoff going on.
		g.mu.Unlock()
		lerr := g.groups.Load(ctx)
		g.mu.Lock()
		defer g.mu.Unlock()
		if lerr != nil {
			g.logger.WarnContext(ctx, "matter.group_key_management.group_state_reannounce_failed",
				slog.Int("fabric_index", int(fabric)), slog.Any("err", lerr))
			g.markStaleLocked(fabric, by) //nolint:contextcheck // the retry it arms runs on its timer, under no request
			return
		}
		g.unmarkLocked(fabric)
		return
	case err == nil, errors.Is(err, groups.ErrNoFabric):
		g.unmarkLocked(fabric)
		g.mu.Unlock()
		if err != nil {
			g.groups.ForgetFabric(fabric) //nolint:contextcheck // ForgetFabric takes no context; it drops in-memory state only
		}
		return
	}
	g.markStaleLocked(fabric, by) //nolint:contextcheck // the retry it arms runs on its timer, under no request
	g.mu.Unlock()
	g.logger.WarnContext(ctx, "matter.group_key_management.group_state_stale",
		slog.Int("fabric_index", int(fabric)), slog.Any("err", err))
	g.groups.ForgetFabric(fabric) //nolint:contextcheck // ForgetFabric takes no context; it drops in-memory state only
}

// unmarkLocked unmarks fabric and, with no fabric stale any more, stops
// the retry and resets its backoff. g.mu is held.
func (g *GroupKeyManagement) unmarkLocked(fabric datatype.FabricIndex) {
	g.staleGroups.set(fabric, false)
	if len(g.staleGroups) == 0 {
		g.stopRetryLocked()
	}
}

// armRetryLocked arms the retry of the stale fabrics unless one is armed:
// after staleRetryFirst, then doubled per failed retry up to staleRetryMax.
// g.mu is held.
func (g *GroupKeyManagement) armRetryLocked() {
	if g.retryTimer != nil {
		return
	}
	if g.retryDelay == 0 {
		g.retryDelay = staleRetryFirst
	}
	g.retrySeq++
	seq := g.retrySeq
	g.retryTimer = g.clk.AfterFunc(g.retryDelay, observe.Contained(nil, "matter.groupkeys.panic", "reload", func() { g.retryStale(seq) }))
}

// stopRetryLocked disarms the retry and resets its backoff; a callback of
// the disarmed retry that already fired finds its number superseded. g.mu
// is held.
func (g *GroupKeyManagement) stopRetryLocked() {
	if g.retryTimer != nil {
		g.retryTimer.Stop()
		g.retryTimer = nil
	}
	g.retrySeq++
	g.retryDelay = 0
}

// staleRetry is a retry that runs: it carries the quiesce epoch it started
// in, so one that MatterClose overtook arms no next one.
type staleRetry struct{ epoch uint64 }

// retryStale is the retry seq on the clock: it reloads every stale fabric
// and, while one stays stale, the failed reload arms the next retry with
// the doubled wait. A callback that is not the armed retry — stopped,
// quiesced or superseded by a newer arm — does nothing, so it neither
// clears a newer timer nor starts a chain of its own.
func (g *GroupKeyManagement) retryStale(seq uint64) {
	g.mu.Lock()
	if seq != g.retrySeq || g.retryTimer == nil {
		g.mu.Unlock()
		return
	}
	g.retryTimer = nil
	// A reload that fails again arms the next retry with the doubled wait.
	g.retryDelay = min(2*g.retryDelay, staleRetryMax)
	by := &staleRetry{epoch: g.quiesceEpoch}
	g.mu.Unlock()
	g.reloadStaleBy(context.Background(), by)
}

// MatterClose implements [contract.Lifecycle]: the retry of a
// stale group state is disarmed, and a retry already running when it is
// called arms no next one. The stale marks stay; the server's next command
// or write reloads them and arms the retry again when that fails.
func (g *GroupKeyManagement) MatterClose(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.quiesceEpoch++
	g.stopRetryLocked()
	return nil
}

// MatterStart implements [contract.Lifecycle]: GroupKeyManagement arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*GroupKeyManagement) MatterStart(context.Context) error { return nil }

// markStaleLocked marks fabric stale and arms the retry, unless by is a retry
// MatterClose overtook. g.mu is held.
func (g *GroupKeyManagement) markStaleLocked(fabric datatype.FabricIndex, by *staleRetry) {
	g.staleGroups.set(fabric, true)
	if by != nil && by.epoch != g.quiesceEpoch {
		return
	}
	g.armRetryLocked()
}

// reloadStale reloads every fabric syncGroups marked stale, for a command or a
// write.
func (g *GroupKeyManagement) reloadStale(ctx context.Context) { g.reloadStaleBy(ctx, nil) }

// reloadStaleBy is reloadStale for by, as [GroupKeyManagement.reloadGroups]
// takes it.
func (g *GroupKeyManagement) reloadStaleBy(ctx context.Context, by *staleRetry) {
	if g.groups == nil {
		return
	}
	g.mu.RLock()
	stale := slices.Collect(maps.Keys(g.staleGroups))
	g.mu.RUnlock()
	for _, f := range stale {
		g.reloadGroups(ctx, f, by)
	}
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*GroupKeyManagement)(nil)
	_ contract.ClusterDataVersion      = (*GroupKeyManagement)(nil)
	_ contract.Lifecycle               = (*GroupKeyManagement)(nil)
	_ contract.FabricScopedState       = (*GroupKeyManagement)(nil)
	_ contract.AttributeChangeNotifier = (*GroupKeyManagement)(nil)
)

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the per-cluster monotonic counter seeded at construction and
// bumped on every GroupKeyMap / GroupKeySet mutation. Mirrors matter.js
// behavior layer auto-tracking and chip's ember dirty-marking in
// src/app/clusters/group-key-mgmt-server/.
func (g *GroupKeyManagement) MatterDataVersion() datatype.DataVersion {
	return g.dataVersion.Current()
}

// readPlain is MatterRead's read with no request behind it.
//
// A read without an IM request behind it is a local one: GroupKeyMap and
// GroupTable cover every fabric (see readFabrics).
// The read runs as the node's own (contract.InternalSubject) with ctx's
// other values (#814).
func (g *GroupKeyManagement) readPlain(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return g.read(contract.WithSubject(ctx, contract.InternalSubject()), attrID)
}

// MatterRead implements [contract.ClusterServer]: the read as its reader sees
// it, and [GroupKeyManagement.readPlain]'s where that has no answer — except
// on a request for a fabric-scoped attribute ([cluster.ScopedReadFailed]).
func (g *GroupKeyManagement) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := g.read(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, g.profile, g.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return g.readPlain(ctx, attrID)
}

// read is the read of ctx's reader: of the fabric-scoped GroupKeyMap and
// GroupTable, a fabric-filtered one sees the accessing fabric's entries, an
// unfiltered one every fabric's ([GroupKeyManagement.readFabrics]).
func (g *GroupKeyManagement) read(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case groupKeyMgmtAttrGroupKeyMap:
		fabrics, err := g.readFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := []gkmdef.GroupKeyMapStruct{}
		for _, fabric := range fabrics {
			mappings, err := g.store.ListGroupKeyMappings(ctx, fabric)
			if err != nil {
				return nil, false
			}
			if len(mappings) > 0 {
				g.setMapHeld(fabric, true)
			}
			for _, m := range mappings {
				out = append(out, gkmdef.GroupKeyMapStruct{
					GroupId:       m.GroupID,
					GroupKeySetId: m.GroupKeySetID,
					FabricIndex:   m.FabricIndex,
				})
			}
		}
		return out, true
	case groupKeyMgmtAttrGroupTable:
		// The group table the Groups servers maintain. Mirrors matter.js
		// GroupKeyManagementServer state `groupTable` (addEndpointForGroup
		// / removeEndpoint).
		if g.groups == nil {
			return []gkmdef.GroupInfoMapStruct{}, true
		}
		fabrics, err := g.readFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := []gkmdef.GroupInfoMapStruct{}
		for _, fabric := range fabrics {
			table, err := g.groups.GroupTable(ctx, fabric)
			if err != nil {
				return nil, false
			}
			for _, e := range table {
				out = append(out, gkmdef.GroupInfoMapStruct{GroupId: e.GroupID, Endpoints: e.Endpoints, GroupName: e.GroupName, FabricIndex: fabric})
			}
		}
		return out, true
	case groupKeyMgmtAttrMaxGroupsPerFabric:
		return g.maxGroupsPerFabric, true
	case groupKeyMgmtAttrMaxGroupKeysPerFabric:
		return g.maxGroupKeysPerFabric, true
	}
	return readGlobal(g.inst, g.description, attrID)
}

// readFabrics returns the fabrics whose entries a GroupKeyMap / GroupTable
// read covers. A fabric-filtered read covers the accessing fabric; an
// unfiltered read and a read with no request behind it cover every
// fabric. Neither list has a fabric-sensitive
// field (group-key-management.element.ts: GroupKeyMapStruct and
// GroupInfoMapStruct carry access "F" only), so the other fabrics' entries
// go out whole, as OperationalCredentials.Fabrics and NOCs are read here.
// Mirrors matter.js ListManager createProxy (ListManager.ts:615-625 at
// 2fc8945be), which filters a fabric-scoped list for a remote actor only when
// `session.fabricFiltered || (config.fabricSensitive && !session.command)`: a
// fabric-sensitive list is filtered for reads and writes, not for a command
// handler.
//
// A read with no request behind it — [GroupKeyManagement.readPlain], or
// the node facade's read through MatterRead — is a local actor's
// and covers every fabric. Mirrors matter.js
// packages/node/src/behavior/state/managed/values/ListManager.ts:615-625
// at 2fc8945be (createProxy filters a fabric-scoped list only for a remote
// actor). A fabric-filtered request from a session that has no fabric yet
// (PASE before AddNOC, FabricIndex 0) covers no fabric at all: matter.js
// ListManager's FabricFilteredListProxyHandler shows a fabric-filtered
// session only the entries of `session.fabric`, and such a session has
// none.
func (g *GroupKeyManagement) readFabrics(ctx context.Context) ([]datatype.FabricIndex, error) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, _ := subject.FabricView()
	if filtered {
		if fabric == 0 {
			return nil, nil
		}
		return []datatype.FabricIndex{fabric}, nil
	}
	recs, err := g.store.ListFabrics(ctx)
	if err != nil {
		return nil, fmt.Errorf("core: GroupKeyManagement: list fabrics: %w", err)
	}
	out := make([]datatype.FabricIndex, 0, len(recs))
	for i := range recs {
		out = append(out, recs[i].FabricIndex)
	}
	slices.Sort(out)
	return out, nil
}

// writeFabric is the fabric a GroupKeyMap write lands on: the accessing
// fabric of the request. An Interaction Model write without one — a PASE
// session before AddNOC — is refused with UnsupportedAccess, as
// [AccessControl] refuses its lists, and so is one on a ctx nobody stated a
// subject on; the entries' own FabricIndex is raw input and never a scope
// there. Mirrors chip src/app/WriteHandler.cpp:804-810 at
// 043d5633 (UNSUPPORTED_ACCESS for a fabric-scoped list without an accessing
// fabric, Core §8.7.3.2) and matter.js
// packages/protocol/src/action/server/AccessControl.ts:363-365 at 2fc8945be
// (authorizeWrite: "Permission denied: No accessing fabric",
// Status.UnsupportedAccess). A write by the node itself, which :359-361 of
// authorizeWrite lets through, does not come here
// ([GroupKeyManagement.writeLocalMap]).
func (g *GroupKeyManagement) writeFabric(ctx context.Context) (datatype.FabricIndex, error) {
	subject := contract.SubjectOf(ctx)
	fabric, _ := subject.AccessingFabric()
	if fabric == 0 {
		return 0, spec.Errorf(contract.StatusUnsupportedAccess, "core: GroupKeyManagement: GroupKeyMap is fabric-scoped; the write has no accessing fabric")
	}
	return fabric, nil
}

// MatterWrite handles GroupKeyMap as a writable attribute (Matter
// §11.2.6.1). The IM layer pre-filters the list to the requesting
// fabric.
//
// A write by the node itself, on a ctx with [contract.InternalSubject],
// takes the list as the node reads it, the entries of every fabric, and
// replaces each fabric's part by the entries under its FabricIndex; a fabric
// the list does not name loses its entries. The entries and their number
// per fabric are held to what a controller's are. Every fabric's part is
// checked before the first is stored, and a store that fails leaves every
// fabric what it held, unless it refuses the former list of one too: that
// fabric keeps the written list, and the error names it.
// [GroupKeyManagement.OnAttributeChange] reports a write by the node.
//
// It names the written attribute when it stored the
// list — the fabric's bindings differed from the written ones. Bindings
// equal to the held ones are not stored and leave the server's own
// version (matter.js Datasource.ts:1672-1673, :1692-1708 at 2fc8945be: an
// equal value is no change); the read, the comparison and the store hold
// writeMu. The written order counts: the same bindings in another order
// are a change (sameGroupKeyMap).
func (g *GroupKeyManagement) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	g.reloadStale(ctx)
	if attrID != groupKeyMgmtAttrGroupKeyMap {
		return nil, spec.Errorf(contract.StatusUnsupportedWrite, "core: GroupKeyManagement attribute 0x%04X is read-only", attrID)
	}
	list, ok := value.([]gkmdef.GroupKeyMapStruct)
	if !ok {
		return nil, fmt.Errorf("%w: GroupKeyMap write expected []gkmdef.GroupKeyMapStruct, got %T", errGroupKeyMgmtInvalidValue, value)
	}
	if contract.SubjectOf(ctx).IsInternal() {
		return g.writeLocalMap(ctx, list)
	}
	fabric, err := g.writeFabric(ctx)
	if err != nil {
		return nil, err
	}

	// Matter §11.2.6.1 semantics: writing GroupKeyMap REPLACES the
	// fabric's list. Entries the controller left out are unbound, so the
	// write has to delete them — keeping them would make a read
	// contradict the controller's own write it just acknowledged.
	//
	// The FabricIndex a client puts on an entry is raw input, not a
	// scope: every entry is stamped with the accessing fabric below, the
	// way AccessControl.MatterWrite stamps ACL entries. matter.js injects
	// the session's fabric into every fabric-scoped struct before the
	// behaviour sees it (packages/protocol/src/action/server/
	// AttributeWriteResponse.ts:477-483, overwriting via
	// packages/types/src/tlv/TlvObject.ts:309-313), and
	// GroupKeyManagementServer.ts:344-400 at 2fc8945be #validateGroupKeyMap never
	// compares an entry's fabricIndex with the session — so a controller
	// that omits the field (decoded as 0) or echoes a stale value gets
	// its write applied, not refused.
	if err := g.validateGroupKeyMap(list); err != nil {
		return nil, err
	}
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	existing, err := g.store.ListGroupKeyMappings(ctx, fabric)
	if err != nil {
		// FAILURE whatever the store's error carries: storeFailure keeps a
		// host status in it from the wire.
		return nil, spec.Errorf(contract.StatusFailure, "core: GroupKeyMap write: list current bindings: %w", storeFailure(err))
	}
	if sameGroupKeyMap(existing, list) {
		return nil, nil
	}
	// The whole map in one write (store.GroupKeys ReplaceGroupKeyMappings):
	// a refused write keeps the map held before it, under its DataVersion.
	mappings := groupKeyMappings(fabric, list)
	if err := g.store.ReplaceGroupKeyMappings(ctx, fabric, mappings); err != nil {
		// FAILURE whatever the store's error carries: chip returns a failed SetGroupKeyAt's error
		// (src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:202-203, GroupKeyManagementCluster.cpp:223
		// at 043d5633), and an error that is no IM status is FAILURE
		// (src/protocols/interaction_model/StatusCode.cpp:41-63).
		return nil, spec.Errorf(contract.StatusFailure, "core: GroupKeyMap write: %w", storeFailure(err))
	}
	g.setMapHeld(fabric, len(mappings) > 0)
	// A GroupKeyMap that changed advances DataVersion so DataVersionFilter
	// evaluation detects the cluster changed; one written as it was held
	// returned above.
	g.dataVersion.Bump()
	g.syncGroups(ctx, fabric)
	return []datatype.AttributeID{attrID}, nil
}

// groupKeyMappings is list as the store keeps it for fabric.
func groupKeyMappings(fabric datatype.FabricIndex, list []gkmdef.GroupKeyMapStruct) []store.GroupKeyMapping {
	mappings := make([]store.GroupKeyMapping, 0, len(list))
	for _, m := range list {
		mappings = append(mappings, store.GroupKeyMapping{FabricIndex: fabric, GroupID: m.GroupId, GroupKeySetID: m.GroupKeySetId})
	}
	return mappings
}

// writeLocalMap is the node's own write of GroupKeyMap, the whole list of
// every fabric. matter.js lets a local actor write
// (packages/protocol/src/action/server/AccessControl.ts:359-361 at 2fc8945be,
// authorizeWrite) and checks its list with the rules of a remote actor's but the
// Groupcast refusal, which is for a remote actor alone
// (GroupKeyManagementServer.ts:344-400, #validateGroupKeyMap; the refusal's
// condition, hasRemoteActor(), :346).
func (g *GroupKeyManagement) writeLocalMap(ctx context.Context, list []gkmdef.GroupKeyMapStruct) ([]datatype.AttributeID, error) {
	const attr = "GroupKeyManagement.GroupKeyMap"
	written, err := localEntries(attr, list, func(m gkmdef.GroupKeyMapStruct) datatype.FabricIndex { return m.FabricIndex })
	if err != nil {
		return nil, err
	}
	byFabric := make(map[datatype.FabricIndex][]store.GroupKeyMapping, len(written))
	for _, fabric := range slices.Sorted(maps.Keys(written)) {
		if err := g.validateGroupKeyMap(written[fabric]); err != nil {
			return nil, err
		}
		byFabric[fabric] = groupKeyMappings(fabric, written[fabric])
	}
	stored, err := g.commitLocalMap(ctx, attr, byFabric)
	if stored {
		g.changes.NotifyUnstated(ctx, contract.OriginFrom(ctx), groupKeyMgmtAttrGroupKeyMap)
	}
	if err != nil || !stored {
		return nil, err
	}
	return []datatype.AttributeID{groupKeyMgmtAttrGroupKeyMap}, nil
}

// commitLocalMap is writeLocalMap's comparison and store under writeMu;
// stored reports that it stored a list, which moves the version and is
// reported ([storeLocalChanges]). The group state of every fabric the write was to
// change is loaded again, whatever became of its list.
func (g *GroupKeyManagement) commitLocalMap(ctx context.Context, attr string, byFabric map[datatype.FabricIndex][]store.GroupKeyMapping) (stored bool, err error) {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	parts, err := localParts(ctx, g.store, attr, byFabric)
	if err != nil {
		return false, err
	}
	held := func(f datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
		return g.store.ListGroupKeyMappings(ctx, f)
	}
	changes, err := localChanges(attr, parts, held, func(a, b store.GroupKeyMapping) bool {
		return a.GroupID == b.GroupID && a.GroupKeySetID == b.GroupKeySetID
	})
	if err != nil {
		return false, err
	}
	standing, stored, err := storeLocalChanges(ctx, attr, changes, g.store.ReplaceGroupKeyMappings)
	for _, c := range standing {
		g.setMapHeld(c.fabric, len(c.next) > 0)
	}
	if stored {
		g.dataVersion.Bump()
	}
	for _, c := range changes {
		g.syncGroups(context.WithoutCancel(ctx), c.fabric)
	}
	return stored, err
}

// sameGroupKeyMap reports whether the written list is the held one entry
// for entry, in its order: the GroupKeyMap keeps its written order (the
// store keeps the order it was given), so a write that only reorders the
// entries is a change and is stored.
func sameGroupKeyMap(held []store.GroupKeyMapping, list []gkmdef.GroupKeyMapStruct) bool {
	if len(held) != len(list) {
		return false
	}
	for i, m := range list {
		if held[i].GroupID != m.GroupId || held[i].GroupKeySetID != m.GroupKeySetId {
			return false
		}
	}
	return true
}

// A GroupKeyManagement rejection carries the exact IM status matter.js
// answers with (a StatusResponseError there).

// isApplicationGroupID reports whether id lies in the Application Group ID
// range 0x0001..0xFEFF (Matter §2.5.4 Table 2). Mirrors matter.js
// packages/types/src/datatype/GroupId.ts:isApplicationGroupId.
func isApplicationGroupID(id datatype.GroupID) bool { return id >= 0x0001 && id <= 0xFEFF }

// checkMappedKeySet holds a GroupKeyMap entry's GroupKeySetId to its model
// constraint "1 to 65535": key set 0 is the fabric's IPK and is never
// mapped to a group.
func checkMappedKeySet(id uint16) error {
	if id == 0 {
		return spec.Errorf(contract.StatusConstraintError, "core: GroupKeyManagement: GroupKeyMap: GroupKeySetId 0 (the IPK) cannot be mapped to a group")
	}
	return nil
}

// checkMappedGroup holds a GroupKeyMap entry's GroupId to the application
// group ids.
func checkMappedGroup(id datatype.GroupID) error {
	if !isApplicationGroupID(id) {
		return spec.Errorf(contract.StatusInvalidAction, "core: GroupKeyManagement: GroupKeyMap: GroupId 0x%04X is not an operational group id", id)
	}
	return nil
}

// checkMapSize holds the number of groups a fabric maps to
// MaxGroupsPerFabric.
func (g *GroupKeyManagement) checkMapSize(mapped int) error {
	if mapped > int(g.maxGroupsPerFabric) {
		return spec.Errorf(contract.StatusResourceExhausted, "core: GroupKeyManagement: GroupKeyMap: a fabric maps at most %d groups", g.maxGroupsPerFabric)
	}
	return nil
}

// validateGroupKeyMap applies the checks matter.js runs before a
// GroupKeyMap write is accepted: every GroupId must be an Application
// Group ID (InvalidAction), a GroupId may appear once per fabric
// (ConstraintError), and no fabric may map more than MaxGroupsPerFabric
// groups (ResourceExhausted). list is one fabric's, the accessing one's or a
// part of the node's list (see MatterWrite), so the per-fabric count is its
// length. The
// mapped key set is deliberately not required to exist — matter.js leaves
// that check commented out because certification tests write it first.
// Mirrors GroupKeyManagementServer.ts:344-399 at 2fc8945be
// (#validateGroupKeyMap).
//
// Before those rules every entry meets its field constraint: GroupKeySetId
// is "1 to 65535", so key set 0 (the IPK) cannot be mapped
// (ConstraintError). Mirrors matter.js
// packages/model/src/standard/elements/group-key-management.element.ts:109
// at 2fc8945be, enforced per entry as the list accepts it
// (packages/node/src/behavior/state/managed/values/ListManager.ts:374-382,
// #acceptEntry), before the groupKeyMap$Changing reactor
// (GroupKeyManagementServer.ts:236); connectedhomeip refuses it the same
// way, src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:199-200
// and GroupKeyManagementCluster.cpp:213-214 at 043d5633.
func (g *GroupKeyManagement) validateGroupKeyMap(list []gkmdef.GroupKeyMapStruct) error {
	for _, m := range list {
		if err := checkMappedKeySet(m.GroupKeySetId); err != nil {
			return err
		}
	}
	seen := make(map[datatype.GroupID]struct{}, len(list))
	for _, m := range list {
		if err := checkMappedGroup(m.GroupId); err != nil {
			return err
		}
		if _, dup := seen[m.GroupId]; dup {
			return spec.Errorf(contract.StatusConstraintError, "core: GroupKeyManagement: GroupKeyMap: duplicate GroupId 0x%04X", m.GroupId)
		}
		seen[m.GroupId] = struct{}{}
	}
	return g.checkMapSize(len(list))
}

// epochSlot is one of the three epochs of a key set as a request brings it.
// An empty key counts as none; started tells a start time of 0 from null.
type epochSlot struct {
	key     []byte
	start   uint64
	started bool
}

func epochSlotOf(key spec.Nullable[[]byte], start spec.Nullable[uint64]) epochSlot {
	var s epochSlot
	if !key.Null && len(key.Value) > 0 {
		s.key = key.Value
	}
	if !start.Null {
		s.start, s.started = start.Value, true
	}
	return s
}

// keySetToStore judges the key set of a KeySetWrite and answers what the
// fabric stores of it. The length of each key comes first, on the request as
// it is (CONSTRAINT_ERROR). Then a slot whose start time is
// [keysetrule.StartDisabled] is disabled, and the rest, INVALID_COMMAND each, is read
// without it: the first slot has a key and a start time above
// that of the IPK, 0; a further one has both, with a start time after
// the slot's before it, which must be in use, or neither; the policy is
// TrustFirst. GroupKeyMulticastPolicy is taken whatever it is and not stored.
//
// matter.js: packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:431-500
// at 2fc8945be.
func keySetToStore(fabric datatype.FabricIndex, in gkmdef.GroupKeySetStruct) (store.GroupKeySet, error) {
	slots := [3]epochSlot{
		epochSlotOf(in.EpochKey0, in.EpochStartTime0),
		epochSlotOf(in.EpochKey1, in.EpochStartTime1),
		epochSlotOf(in.EpochKey2, in.EpochStartTime2),
	}
	invalid := func(format string, args ...any) (store.GroupKeySet, error) {
		return store.GroupKeySet{}, spec.Errorf(contract.StatusInvalidCommand, "core: KeySetWrite: invalid command argument: "+format, args...)
	}
	rec := store.GroupKeySet{
		FabricIndex: fabric, GroupKeySetID: in.GroupKeySetId, SecurityPolicy: store.SecurityPolicyTrustFirst,
		EpochKey0: slots[0].key, EpochStart0: slots[0].start,
		EpochKey1: slots[1].key, EpochStart1: slots[1].start,
		EpochKey2: slots[2].key, EpochStart2: slots[2].start,
	}
	if err := keysetrule.CheckKeySizes(rec); err != nil {
		return store.GroupKeySet{}, spec.Errorf(contract.StatusConstraintError, "core: KeySetWrite: constraint error: %w", err)
	}
	// A start time of 0 without a key, which a stored key set cannot tell
	// from none.
	for i := 1; i < len(slots); i++ {
		if slots[i].key == nil && slots[i].started && slots[i].start == 0 {
			return invalid("EpochKey%d must be set if EpochStartTime%d is set", i, i)
		}
	}
	rec, err := keysetrule.Judge(rec)
	if err != nil {
		return invalid("%w", err)
	}
	if in.GroupKeySecurityPolicy != gkmdef.GroupKeySecurityPolicyTrustFirst {
		return invalid("GroupKeySecurityPolicy must be TrustFirst")
	}
	return rec, nil
}

// keySetRead is a stored key set as KeySetRead answers it: the start times,
// null for a slot not in use, and no key, which never leaves the node. The
// first slot always is in use, with start time 0 the IPK's. The multicast
// policy is reported where the version's definition has the field (matter.js
// packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:540-550
// at 2fc8945be).
func (g *GroupKeyManagement) keySetRead(rec *store.GroupKeySet) gkmdef.GroupKeySetStruct {
	noKey := spec.NullOf[[]byte]()
	start := func(v uint64) spec.Nullable[uint64] {
		if v == 0 {
			return spec.NullOf[uint64]()
		}
		return spec.ValueOf(v)
	}
	out := gkmdef.GroupKeySetStruct{
		GroupKeySetId: rec.GroupKeySetID, GroupKeySecurityPolicy: gkmdef.GroupKeySecurityPolicyEnum(rec.SecurityPolicy),
		EpochKey0: noKey, EpochStartTime0: spec.ValueOf(rec.EpochStart0),
		EpochKey1: noKey, EpochStartTime1: start(rec.EpochStart1),
		EpochKey2: noKey, EpochStartTime2: start(rec.EpochStart2),
	}
	if statesField(g.inst.Definition().Command(gkmdef.CmdKeySetReadResponse, spec.Response).Fields, "GroupKeySet", "GroupKeyMulticastPolicy") {
		perGroup := gkmdef.GroupKeyMulticastPolicyPerGroupId
		out.GroupKeyMulticastPolicy = &perGroup
	}
	return out
}

// statesField reports whether fields have the one path names, through the
// structs on the way: a payload's Go type has the fields of every Matter
// version, its definition those of one.
func statesField(fields []spec.Field, path ...string) bool {
	i := slices.IndexFunc(fields, func(f spec.Field) bool { return f.Name == path[0] })
	if i < 0 || len(path) == 1 {
		return i >= 0
	}
	st := fields[i].Type.Struct
	return st != nil && statesField(st.Fields, path[1:]...)
}

// groupKeyMgmtCommands are the commands of the server. TestGKMCommandTable
// holds them to the ones it describes.
var groupKeyMgmtCommands = map[datatype.CommandID]func(g *GroupKeyManagement, ctx context.Context, fabric datatype.FabricIndex, fields any) (any, error){
	gkmdef.CmdKeySetWrite:          (*GroupKeyManagement).handleKeySetWrite,
	gkmdef.CmdKeySetRead:           (*GroupKeyManagement).handleKeySetRead,
	gkmdef.CmdKeySetRemove:         (*GroupKeyManagement).handleKeySetRemove,
	gkmdef.CmdKeySetReadAllIndices: (*GroupKeyManagement).handleKeySetReadAllIndices,
}

// MatterInvoke implements [contract.ClusterServer].
func (g *GroupKeyManagement) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	g.reloadStale(ctx)
	// The fabric is the request's accessing fabric
	// ([contract.Subject.AccessingFabric]), never a server-wide value: a command
	// without one is refused.
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		// A fabric-scoped operation without an accessing fabric is
		// UNSUPPORTED_ACCESS, matter.js's AccessDeniedError
		// (packages/protocol/src/interaction/FabricAccessControl.ts:59-63 at
		// 2fc8945be); the dispatcher's ACL gate refuses such a request
		// before the server sees it (endpoint/dispatcher.go CheckACL), so
		// this is the server's own answer on a direct call.
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: GroupKeyManagement command without active fabric")
	}

	handle, ok := groupKeyMgmtCommands[cmdID]
	if !ok {
		return nil, im.UnsupportedCommandf("core: GroupKeyManagement command 0x%02X not supported", cmdID)
	}
	return handle(g, ctx, fabric, fields)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes ([contract.ClusterDescription])
// so wildcard subscribe enumerates the full cluster surface.
//
// The globals are included so Apple's initial subscribe sweep can cache
// GeneratedCommandList, AcceptedCommandList and AttributeList for cluster
// 0x3F. EventList (0xFFFA) is not: matter.js marks it deprecated
// (event-list.element.ts conformance "D") and the dispatcher leaves it out
// of every synthesised AttributeList (endpoint/dispatcher.go
// synthesizeGlobalRead), so listing it here made this one cluster disagree
// with every other — the chip-tool data-model sweep is what noticed.
//
// The description's AcceptedCommands ([contract.ClusterDescription]).
// Lists the command IDs the server handles via MatterInvoke.
// Mirrors matter.js packages/model/src/standard/elements/
// group-key-management.element.ts accepted commands.
//
// The description's GeneratedCommands ([contract.ClusterDescription]).
// Lists the response command IDs this server may emit.
// Mirrors matter.js packages/model/src/standard/elements/
// group-key-management.element.ts generated commands.
//
// The description's Reportable lists subscribe-able attributes.
//
// GroupKeyMap is absent: since cluster revision 4 (Matter 1.6.1) it
// carries quality "N C" (group-key-management.element.ts GroupKeyMap),
// and "C" (changesOmitted) means a change to it is never reported to a
// subscriber. Mirrors matter.js packages/node/src/behavior/internal/
// ServerBehaviorBacking.ts:#configureEventSuppression, which suppresses
// change broadcasts for every changesOmitted attribute, and
// packages/node/src/node/integration/ProtocolService.ts:addCluster, which
// leaves such attributes out of the attrsChanged set. The attribute stays
// readable; a controller sees a new value on its next read.
//
// WritePrivilege: GroupKeyMap (0x0000) requires Manage (4) per Matter §11.2.6.1 (access
// "RW F VM"). Mirrors matter.js packages/model/src/standard/elements/
// group-key-management.element.ts:27-33.
//
// InvokePrivilege: every GroupKeyManagement command requires Administer (5) per Matter
// §11.2.7 (access "F A"). Mirrors matter.js
// packages/model/src/standard/elements/group-key-management.element.ts:58,64,75,81.
func (g *GroupKeyManagement) MatterDescribe() contract.ClusterDescription {
	return g.description
}

// handleKeySetWrite stores a key set the fabric may have ([keySetToStore]) and
// brings the operational keys along, also for a set that was held as it is: an
// earlier change may not have reached them.
func (g *GroupKeyManagement) handleKeySetWrite(ctx context.Context, fabric datatype.FabricIndex, fields any) (any, error) {
	req, ok := specserver.RequestOf[gkmdef.KeySetWriteRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: KeySetWriteRequest expected, got %T", errGroupKeyMgmtInvalidArg, fields)
	}
	rec, err := keySetToStore(fabric, req.GroupKeySet)
	if err != nil {
		return nil, err
	}
	return nil, g.putKeySet(ctx, rec)
}

// putKeySet stores rec, advances the DataVersion when that changed something,
// and syncs the operational keys.
func (g *GroupKeyManagement) putKeySet(ctx context.Context, rec store.GroupKeySet) error {
	changed, err := g.storeKeySet(ctx, rec)
	if err != nil {
		return err
	}
	if changed {
		g.dataVersion.Bump()
	}
	g.syncGroups(ctx, rec.FabricIndex)
	return nil
}

// storeKeySet writes rec, within the budget, unless the fabric holds the key
// set as it is, and reports whether it wrote. A store that refuses is
// FAILURE, whatever status its error carries.
func (g *GroupKeyManagement) storeKeySet(ctx context.Context, rec store.GroupKeySet) (changed bool, err error) {
	g.keySetMu.Lock()
	defer g.keySetMu.Unlock()
	held, err := g.enforceKeySetBudget(ctx, rec.FabricIndex, rec.GroupKeySetID)
	if err != nil {
		return false, err
	}
	if held != nil && sameKeySet(held, &rec) {
		return false, nil
	}
	if err := g.store.UpsertGroupKeySet(ctx, rec); err != nil {
		return false, spec.Errorf(contract.StatusFailure, "core: GroupKeyManagement: store key set %d: %w", rec.GroupKeySetID, storeFailure(err))
	}
	return true, nil
}

// sameKeySet reports two key sets of one id with the same policy, keys and
// start times.
func sameKeySet(a, b *store.GroupKeySet) bool {
	return a.SecurityPolicy == b.SecurityPolicy &&
		a.EpochStart0 == b.EpochStart0 && a.EpochStart1 == b.EpochStart1 && a.EpochStart2 == b.EpochStart2 &&
		bytes.Equal(a.EpochKey0, b.EpochKey0) && bytes.Equal(a.EpochKey1, b.EpochKey1) && bytes.Equal(a.EpochKey2, b.EpochKey2)
}

// enforceKeySetBudget rejects ADDING a new key-set id once the
// fabric's MaxGroupKeysPerFabric budget is reached — updating an
// existing key set is always allowed. Mirrors matter.js
// GroupKeyManagementServer.ts:keySetWrite, which counts the fabric's
// written key sets plus one for the implicit IPK key set 0 and rejects
// with ResourceExhausted when that count reaches the cap. Key set 0 is
// counted once whether or not the store holds a row for it (AddNOC
// installs one; a store that predates that does not).
func (g *GroupKeyManagement) enforceKeySetBudget(ctx context.Context, fabric datatype.FabricIndex, id uint16) (held *store.GroupKeySet, err error) {
	existing, err := g.store.ListGroupKeySets(ctx, fabric)
	if err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "core: KeySetWrite: %w", storeFailure(err))
	}
	written := 0
	for i := range existing {
		ks := &existing[i]
		if ks.GroupKeySetID == id {
			return ks, nil
		}
		if ks.GroupKeySetID != 0 {
			written++
		}
	}
	limit := g.maxGroupKeysPerFabric
	if written+1 >= int(limit) {
		// A KeySetWrite that would exceed the fabric's
		// MaxGroupKeysPerFabric budget answers IM ResourceExhausted
		// (0x89), matching matter.js GroupKeyManagementServer.ts:512-519.
		return nil, spec.Errorf(contract.StatusResourceExhausted, "core: GroupKeyManagement key sets exhausted: max=%d per fabric", limit)
	}
	return nil, nil
}

func (g *GroupKeyManagement) handleKeySetRead(ctx context.Context, fabric datatype.FabricIndex, fields any) (any, error) {
	req, ok := specserver.RequestOf[gkmdef.KeySetReadRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: KeySetReadRequest expected, got %T", errGroupKeyMgmtInvalidArg, fields)
	}
	rec, err := g.store.GetGroupKeySet(ctx, fabric, req.GroupKeySetId)
	if req.GroupKeySetId == 0 && errors.Is(err, store.ErrGroupKeySetNotFound) {
		// Key set 0 is the fabric's IPK and exists with the fabric. AddNOC
		// writes a row for it; a fabric from before it did has none, and
		// KeySetReadAllIndices lists the key set all the same. matter.js
		// answers it from the fabric
		// (GroupKeyManagementServer.ts:531-537 at 2fc8945be).
		rec, err = store.GroupKeySet{FabricIndex: fabric, SecurityPolicy: store.SecurityPolicyTrustFirst}, nil
	}
	if errors.Is(err, store.ErrGroupKeySetNotFound) {
		// A KeySetRead / KeySetRemove that targets a group key set that
		// does not exist on the fabric answers IM NotFound (0x8b), matching
		// matter.js GroupKeyManagementServer.ts (Status.NotFound) rather
		// than a generic failure.
		return nil, spec.Errorf(contract.StatusNotFound, "core: GroupKeyManagement key set not found: id=%d", req.GroupKeySetId)
	}
	if err != nil {
		// A store failure answers FAILURE, not NotFound. chip answers NotFound for every error
		// of GetKeySet (GroupKeyManagementCluster.cpp:492-496 at 043d5633); matter.js reads the
		// key set from memory and answers NotFound only for one it does not hold
		// (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:524-538
		// at 2fc8945be).
		return nil, spec.Errorf(contract.StatusFailure, "core: KeySetRead: %w", storeFailure(err))
	}
	return gkmdef.KeySetReadResponse{GroupKeySet: g.keySetRead(&rec)}, nil
}

func (g *GroupKeyManagement) handleKeySetRemove(ctx context.Context, fabric datatype.FabricIndex, fields any) (any, error) {
	req, ok := specserver.RequestOf[gkmdef.KeySetRemoveRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: KeySetRemoveRequest expected, got %T", errGroupKeyMgmtInvalidArg, fields)
	}
	// Mirrors matter.js packages/node/src/behaviors/group-key-management/
	// GroupKeyManagementServer.ts:565-568 at 2fc8945be — GroupKeySet 0 is the IPK
	// (Identity Protection Key) that the bridge needs for CASE; the
	// spec forbids deleting it via KeySetRemove. matter.js throws a
	// StatusResponseError with InvalidCommand; we surface the same
	// status as a typed spec.Errorf.
	if req.GroupKeySetId == 0 {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: KeySetRemove: invalid command argument: GroupKeySet 0 (IPK) cannot be removed")
	}
	// Removing a non-existent key set must return NotFound, not silent
	// success. matter.js GroupKeyManagementServer.ts throws Status.NotFound
	// (the bridge's store RemoveGroupKeySet is idempotent, so an existence
	// check is needed to surface the correct status).
	if _, err := g.store.GetGroupKeySet(ctx, fabric, req.GroupKeySetId); errors.Is(err, store.ErrGroupKeySetNotFound) {
		return nil, spec.Errorf(contract.StatusNotFound, "core: GroupKeyManagement key set not found: id=%d", req.GroupKeySetId)
	} else if err != nil {
		// FAILURE whatever the store's error carries.
		return nil, spec.Errorf(contract.StatusFailure, "core: KeySetRemove: %w", storeFailure(err))
	}
	if err := g.store.RemoveGroupKeySet(ctx, fabric, req.GroupKeySetId); err != nil {
		// chip answers NotFound for CHIP_ERROR_NOT_FOUND /
		// CHIP_ERROR_KEY_NOT_FOUND and FAILURE for every other error of
		// RemoveKeySet (GroupKeyManagementCluster.cpp:558-568 at 043d5633);
		// a host status in the store's error does not reach the wire.
		return nil, spec.Errorf(contract.StatusFailure, "core: KeySetRemove: %w", storeFailure(err))
	}
	// Bump DataVersion after a successful KeySetRemove. The store has
	// dropped the fabric's GroupKeyMap entries that referred to the key
	// set in the same transaction (core§11.2.7.4; matter.js keySetRemove
	// filters them out of groupKeyMap).
	g.dataVersion.Bump()
	g.syncGroups(ctx, fabric)
	return nil, nil
}

func (g *GroupKeyManagement) handleKeySetReadAllIndices(ctx context.Context, fabric datatype.FabricIndex, _ any) (any, error) {
	sets, err := g.store.ListGroupKeySets(ctx, fabric)
	if err != nil {
		// chip answers FAILURE when the key set iterator cannot be had
		// (GroupKeyManagementCluster.cpp:578-582 at 043d5633).
		return nil, spec.Errorf(contract.StatusFailure, "core: KeySetReadAllIndices: %w", storeFailure(err))
	}
	// Key set 0 (the IPK) is always listed, first, whether or not the
	// store holds a row for it. Mirrors matter.js
	// GroupKeyManagementServer.ts:keySetReadAllIndices
	// (`groupKeySetIds.unshift(0)` over the fabric's written key sets).
	ids := make([]uint16, 0, len(sets)+1)
	ids = append(ids, 0)
	for _, s := range sets {
		if s.GroupKeySetID == 0 {
			continue
		}
		ids = append(ids, s.GroupKeySetID)
	}
	return gkmdef.KeySetReadAllIndicesResponse{GroupKeySetIds: ids}, nil
}

// groupcastKeyEpochStartTime is EpochStartTime0 of a key set Groupcast
// creates: 1 µs after the Matter epoch, as core§11.27.7.1.4 requires.
// Mirrors matter.js GroupKeyManagementServer GROUPCAST_KEY_EPOCH_START_TIME
// (MATTER_EPOCH_OFFSET_US + 1 internally, 1 on the wire).
const groupcastKeyEpochStartTime uint64 = 1

// validateKeySetID reports whether the fabric holds key set id; key set 0,
// the IPK, always exists. Mirrors matter.js
// GroupKeyManagementServer.validateKeySetId.
func (g *GroupKeyManagement) validateKeySetID(ctx context.Context, fabric datatype.FabricIndex, id uint16) (bool, error) {
	if id == 0 {
		return true, nil
	}
	_, err := g.store.GetGroupKeySet(ctx, fabric, id)
	if errors.Is(err, store.ErrGroupKeySetNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("core: GroupKeyManagement: %w", err)
	}
	return true, nil
}

// createKeySetForGroupcast writes a key set for a Groupcast JoinGroup or
// UpdateGroupKey that carried a key, bypassing KeySetWrite's validation:
// TrustFirst, the key as EpochKey0 with EpochStartTime0 1, and the
// MaxGroupKeysPerFabric budget. Mirrors matter.js
// GroupKeyManagementServer.createKeySetForGroupcast.
func (g *GroupKeyManagement) createKeySetForGroupcast(ctx context.Context, fabric datatype.FabricIndex, id uint16, key []byte) error {
	return g.putKeySet(ctx, store.GroupKeySet{
		FabricIndex: fabric, GroupKeySetID: id, SecurityPolicy: store.SecurityPolicyTrustFirst,
		EpochKey0: slices.Clone(key), EpochStart0: groupcastKeyEpochStartTime,
	})
}

// checkGroupKeyMapping applies the GroupKeyMap validation a Groupcast
// binding of groupID to keySetID passes through before it is written: a
// key set other than 0 (ConstraintError, the entry's field constraint), an
// application group id (InvalidAction) and no more than MaxGroupsPerFabric
// bindings on the fabric (ResourceExhausted). Mirrors matter.js
// GroupcastServer #setGroupKeyMapping, whose groupKeyMap write validates
// the entry and runs GroupKeyManagementServer #validateGroupKeyMap.
func (g *GroupKeyManagement) checkGroupKeyMapping(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID, keySetID uint16) error {
	if err := checkMappedKeySet(keySetID); err != nil {
		return err
	}
	if err := checkMappedGroup(groupID); err != nil {
		return err
	}
	existing, err := g.store.ListGroupKeyMappings(ctx, fabric)
	if err != nil {
		return fmt.Errorf("core: GroupKeyManagement: %w", err)
	}
	n := len(existing)
	if !slices.ContainsFunc(existing, func(m store.GroupKeyMapping) bool { return m.GroupID == groupID }) {
		n++
	}
	return g.checkMapSize(n)
}

// setGroupKeyMapping binds groupID to key set keySetID on the fabric,
// replacing an earlier binding, and brings the operational key map along.
// Mirrors matter.js GroupcastServer #setGroupKeyMapping, whose change
// GroupKeyManagementServer syncs into the fabric's groups after the commit
// (GroupKeyManagementServer.ts:240, :302-320 at 2fc8945be).
//
// It writes the GroupKeyMap under writeMu, as a controller's write of the
// attribute does: matter.js's Groupcast helpers assign the GroupKeyMap
// state (packages/node/src/behaviors/groupcast/GroupcastServer.ts:826-840
// at 2fc8945be), and a managed write adds that state's datasource to its
// transaction as a resource
// (packages/node/src/behavior/state/managed/Datasource.ts:1554-1559), the
// same resource a controller's write of the attribute takes: one writer
// of the map at a time, whichever cluster the write comes through. The
// check is repeated under the lock, where it binds; the caller's earlier
// one only answers before anything moved. Lock order: Groupcast.cmdMu,
// then writeMu.
func (g *GroupKeyManagement) setGroupKeyMapping(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID, keySetID uint16) error {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	if err := g.checkGroupKeyMapping(ctx, fabric, groupID, keySetID); err != nil {
		return err
	}
	held, listErr := g.store.ListGroupKeyMappings(ctx, fabric)
	if err := g.store.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: fabric, GroupID: groupID, GroupKeySetID: keySetID}); err != nil {
		return fmt.Errorf("core: GroupKeyManagement: %w", err)
	}
	g.setMapHeld(fabric, true)
	if listErr != nil || !slices.ContainsFunc(held, func(m store.GroupKeyMapping) bool { return m.GroupID == groupID && m.GroupKeySetID == keySetID }) {
		g.dataVersion.Bump()
	}
	g.syncGroups(ctx, fabric)
	return nil
}

// removeGroupKeyMapping drops the fabric's binding of groupID. Mirrors
// matter.js GroupcastServer #removeGroupKeyMappings. Under writeMu, as
// [GroupKeyManagement.setGroupKeyMapping].
func (g *GroupKeyManagement) removeGroupKeyMapping(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) error {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	held, listErr := g.store.ListGroupKeyMappings(ctx, fabric)
	if err := g.store.RemoveGroupKeyMapping(ctx, fabric, groupID); err != nil {
		return fmt.Errorf("core: GroupKeyManagement: %w", err)
	}
	// The removal may have emptied the fabric's GroupKeyMap: the mark
	// follows the store, so the fabric's drop reports no shrinking the
	// removal already made. A list that fails keeps the mark, and the drop
	// asks the store again.
	if rows, err := g.store.ListGroupKeyMappings(ctx, fabric); err == nil {
		g.setMapHeld(fabric, len(rows) > 0)
	}
	if listErr != nil || slices.ContainsFunc(held, func(m store.GroupKeyMapping) bool { return m.GroupID == groupID }) {
		g.dataVersion.Bump()
	}
	g.syncGroups(ctx, fabric)
	return nil
}
