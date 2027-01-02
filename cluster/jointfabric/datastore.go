// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jointfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// The datastore's capacities, connectedhomeip's
// (JointFabricDatastore.h:683-688, kMaxNodes to kMaxACLs at 043d5633). MaxACLs is one node's here,
// where connectedhomeip bounds the whole list with it: what one node lists
// leaves the others' places alone.
const (
	MaxNodes            = 256
	MaxAdminNodes       = 32
	MaxGroups           = MaxNodes / 16
	MaxGroupKeySet      = MaxGroups * 16
	MaxFriendlyNameSize = 32
	MaxACLs             = 64
	// maxNodeKeySets bounds NodeKeySetList, the module's own bound: as many
	// entries as the datastore holds key sets.
	maxNodeKeySets = MaxGroupKeySet
	// maxEndpointsPerNode bounds the endpoint list a refresh takes from a
	// node, the module's own bound.
	maxEndpointsPerNode = 256
	// maxMembershipsPerNode bounds a node's EndpointGroupIDList entries, the
	// module's own bound: as many as a node has endpoints.
	maxMembershipsPerNode = maxEndpointsPerNode
	// listIDCount is how many list ids there are: the bindings and the ACL
	// entries of all nodes share the values of one uint16
	// (JointFabricDatastore.cpp:2504-2525 at 043d5633).
	listIDCount = 1 << 16
	// maxBindingsPerNode bounds a node's EndpointBindingList entries, the
	// module's own bound: a node's equal share of the list ids, less those of
	// its ACL entries, so MaxNodes full nodes have an id for every entry.
	maxBindingsPerNode = listIDCount/MaxNodes - MaxACLs
	// maxDERCertLength bounds AnchorRootCA (Credentials::kMaxDERCertLength,
	// CHIPCert.h:57).
	maxDERCertLength = 600
	// epochKeySize is the length of an epoch key
	// (CHIP_CRYPTO_SYMMETRIC_KEY_LENGTH_BYTES).
	epochKeySize = 16
)

// The CATs a Joint Fabric reserves for its administrators and its anchor
// (CASEAuthTag.h:35-36); a group of either CAT is not the datastore's to
// change (JointFabricDatastore.cpp:66-70, :1999-2004, :2306-2310 at 043d5633).
const (
	AdminCATIdentifier  uint16 = 0xFFFF
	AnchorCATIdentifier uint16 = 0xFFFE
)

// Errors of the datastore that carry no IM status — connectedhomeip's plain
// CHIP_ERRORs, which a command answers FAILURE
// (ClusterStatusCode(CHIP_ERROR), src/protocols/interaction_model/StatusCode.cpp:41-63).
var (
	// ErrNoSync is an operation that pushes to a node without a
	// [dsdef.DatastoreSync] (CHIP_ERROR_INCORRECT_STATE).
	ErrNoSync = errors.New("jointfabric: the datastore has no DatastoreSync")
	// ErrRefreshBusy is a RefreshNode while one runs, for whatever node
	// (CHIP_ERROR_INCORRECT_STATE, JointFabricDatastore.cpp:549-550 at
	// 043d5633). A node that is taking or awaiting another sync answers
	// BUSY instead.
	ErrRefreshBusy = errors.New("jointfabric: a refresh is running")
	// ErrNoMemory is a table at its capacity (CHIP_ERROR_NO_MEMORY).
	ErrNoMemory = errors.New("jointfabric: the datastore table is full")
	// ErrNotFound is an entry the datastore does not hold
	// (CHIP_ERROR_NOT_FOUND).
	ErrNotFound = errors.New("jointfabric: no such datastore entry")
	// ErrInvalidArgument is a value over its bound
	// (CHIP_ERROR_INVALID_ARGUMENT).
	ErrInvalidArgument = errors.New("jointfabric: value out of bounds")
	// ErrSync wraps a DatastoreSync's error.
	ErrSync = errors.New("jointfabric: sync to the node failed")
	// ErrStore reports tables the store could not load or save.
	ErrStore = errors.New("jointfabric: store")
)

func constraintError(format string, args ...any) error {
	return spec.Errorf(contract.StatusConstraintError, "JointFabricDatastore: "+format, args...)
}

func notFoundStatus(format string, args ...any) error {
	return spec.Errorf(contract.StatusNotFound, "JointFabricDatastore: "+format, args...)
}

// DatastoreConfig carries the construction parameters of a [Datastore].
type DatastoreConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Sync carries the entries to the member nodes; without one the
	// operations that push answer FAILURE, as connectedhomeip without a
	// delegate does.
	Sync dsdef.DatastoreSync
	// Store persists the tables under Key; nil keeps them in memory.
	Store dsdef.DatastoreStore
	// Key names the persisted record (the device's StableKey).
	Key string
	// Clock is the clock a datastore outside a node takes a node entry's
	// UpdateTimestamp from; nil is [clock.System]. Within a node it is the
	// node's Matter time ([Datastore.AttachMatterTime]).
	Clock clock.Clock
}

// tables are the datastore's records: the anchor, the status and the lists.
// They are the persisted record.
type tables struct {
	AnchorRootCA      []byte               `json:"anchorRootCA,omitempty"`
	AnchorNodeID      datatype.NodeID      `json:"anchorNodeID,omitempty"`
	AnchorVendorID    datatype.VendorID    `json:"anchorVendorID,omitempty"`
	AnchorFabricIndex datatype.FabricIndex `json:"anchorFabricIndex,omitempty"`
	// AnchorRootPublicKey and AnchorFabricID are the anchor fabric's
	// identity as the node's fabric table holds it: an index alone names
	// whichever fabric holds it now.
	AnchorRootPublicKey []byte                                               `json:"anchorRootPublicKey,omitempty"`
	AnchorFabricID      datatype.FabricID                                    `json:"anchorFabricID,omitempty"`
	FriendlyName        string                                               `json:"friendlyName,omitempty"`
	Status              dsdef.DatastoreStatusEntryStruct                     `json:"status"`
	Nodes               []dsdef.DatastoreNodeInformationEntryStruct          `json:"nodes,omitempty"`
	GroupKeySets        []dsdef.DatastoreGroupKeySetStruct                   `json:"groupKeySets,omitempty"`
	Admins              []dsdef.DatastoreAdministratorInformationEntryStruct `json:"admins,omitempty"`
	Groups              []dsdef.DatastoreGroupInformationEntryStruct         `json:"groups,omitempty"`
	EndpointGroupIDs    []groupEntry                                         `json:"endpointGroupIDs,omitempty"`
	Bindings            []bindingEntry                                       `json:"bindings,omitempty"`
	NodeKeySets         []nodeKeySetEntry                                    `json:"nodeKeySets,omitempty"`
	ACLs                []aclEntry                                           `json:"acls,omitempty"`
	Endpoints           []dsdef.DatastoreEndpointEntryStruct                 `json:"endpoints,omitempty"`

	// The tombstones are removals the node refused for good. The refresh
	// drops such an entry, and the next one would take the node's copy for
	// an entry added there: found again, the value comes back as an entry
	// being removed. A tombstone ends when the node no longer has the value
	// or the value is added again.
	GroupTombstones      []groupEntry      `json:"groupTombstones,omitempty"`
	BindingTombstones    []bindingEntry    `json:"bindingTombstones,omitempty"`
	NodeKeySetTombstones []nodeKeySetEntry `json:"nodeKeySetTombstones,omitempty"`
	ACLTombstones        []aclEntry        `json:"aclTombstones,omitempty"`
}

// settingPrefix keys the persisted record, followed by the device's
// StableKey — the TLS servers' shape (cluster/tls/persist.go). The record
// carries the joint fabric's group key sets: its key is a
// [store.SecretSetting].
const settingPrefix = "jointfabric.datastore:"

// Datastore implements [contract.ClusterServer] for JointFabricDatastore:
// the Joint Fabric's registry of its nodes, administrators, groups, key
// sets, endpoints, bindings and ACLs, with each entry's pending/committed
// state; the commands change it and send it to the node concerned through
// the [dsdef.DatastoreSync]; RefreshNode reconciles a node's lists with what the
// node holds. The rules are connectedhomeip's JointFabricDatastore.cpp and
// joint-fabric-datastore-server.cpp at 043d5633; matter.js's
// JointFabricDatastoreServer is the generated behaviour
// (JointFabricDatastoreServer.ts:14 at 2fc8945be).
//
// The datastore is the anchor fabric's alone (ahead of connectedhomeip,
// whose joint-fabric-datastore-server.cpp asks no accessing fabric): the
// registry holds the Joint Fabric's epoch keys and its pushes act with the
// anchor's authority. A command of a request of any other fabric answers
// UNSUPPORTED_ACCESS; a read or a subscription of one sees every list empty
// and every other attribute at its zero value ([Datastore.MatterRead] — the
// contract has no way yet for a server to refuse a read with a status).
// While no anchor is recorded, every peer is refused so: a Datastore
// without an [Administrator], or one whose anchor fabric's NOC lacks the
// administrator and anchor CATs, serves a peer only after the host's
// [Datastore.SetAnchorFabricIndex]. The anchor is its fabric index and that
// fabric's identity (root public key, fabric id) in the node's fabric
// table, which the node attaches ([Datastore.AttachNode]); without a table
// no peer is admitted, and a reused index with another identity is not the
// anchor. A call of the host carries no request and is not fenced.
//
// A command answers when its change is in the tables; the sync to the node
// runs after the answer, as connectedhomeip's delegate completes
// asynchronously, and settles the entry when it returns: Committed, erased
// for a removal, or CommitFailed with the node's status as FailureCode. The
// host methods of the same name sync before they return; they wait while
// the node takes another operation's sync ([MaxQueuedNodeSyncs]), so a
// [dsdef.DatastoreSync] must not call them for the node it is syncing.
type Datastore struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	sync  dsdef.DatastoreSync
	store dsdef.DatastoreStore
	key   store.SecretSetting

	// mu guards the fields from here to refresh.
	mu    sync.Mutex
	t     tables
	dirty map[datatype.AttributeID]struct{}
	// saved is the record the store holds: an update saves only when the
	// tables differ from it.
	saved []byte
	// restore is what a refused save restores the tables to: the last
	// saved record, or the empty record once a wipe ran — whether or not
	// the wipe's own save went through — so a wipe stays a wipe across
	// every later refused save until the store takes the empty record.
	restore []byte
	// gen counts the wipes of the tables; a refresh or a push started
	// before one calls no port and commits nothing after it.
	gen uint64
	// fabrics is the node's fabric table ([Datastore.AttachNode]); the
	// anchor's identity is read from it. checked/admitted cache the last
	// comparison; every update and every AttachNode clears it.
	fabrics  FabricTable
	checked  bool
	admitted bool
	// version counts the updates and the AttachNode calls: a comparison
	// made outside mu is cached only when nothing moved meanwhile (the
	// table is an interface a host may implement with an uncomparable
	// type).
	version uint64
	// wiping marks the update that wipes: its attributes are reported even
	// when its save is refused (the tables are wiped either way).
	wiping bool
	// rev is the last revision an entry took ([syncState]).
	rev uint64
	// queues are the nodes with a sync or a refresh ([nodeQueue]).
	queues map[datatype.NodeID]*nodeQueue
	// refresh is the refresh running, nil for none.
	refresh *refresh

	clock clock.Clock
	// matterTime is the node's, once attached.
	matterTime atomic.Pointer[clock.MatterTime]

	// life owns the pushes and the refreshes the commands started: they
	// run under the server's own context, which MatterClose cancels before
	// it waits for them.
	life serverlife.Life
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Datastore)(nil)
	_ contract.ClusterDataVersion      = (*Datastore)(nil)
	_ contract.AttributeChangeNotifier = (*Datastore)(nil)
	_ contract.FabricScopedState       = (*Datastore)(nil)
	_ contract.Lifecycle               = (*Datastore)(nil)
	_ specserver.CommandRegistrar      = (*Datastore)(nil)
	_ dsdef.Host                       = (*Datastore)(nil)
)

// NewDatastore builds a JointFabricDatastore server; with a Store the
// persisted tables are loaded.
func NewDatastore(ctx context.Context, cfg DatastoreConfig) (*Datastore, error) {
	if err := versiondef.Check(cfg.Version, "jointfabric.DatastoreConfig"); err != nil {
		return nil, err
	}
	d := &Datastore{profile: cfg.Version, sync: cfg.Sync, store: cfg.Store, key: store.SecretSetting(settingPrefix + cfg.Key), dirty: map[datatype.AttributeID]struct{}{}, clock: cfg.Clock}
	if d.store != nil {
		v, ok, err := d.store.GetSetting(ctx, d.key)
		if err != nil {
			return nil, fmt.Errorf("%w: load %s: %w", ErrStore, d.key, err)
		}
		if ok && v != "" {
			if err := json.Unmarshal([]byte(v), &d.t); err != nil {
				return nil, fmt.Errorf("%w: decode %s: %w", ErrStore, d.key, err)
			}
		}
		if d.saved, err = json.Marshal(d.t); err != nil {
			return nil, fmt.Errorf("%w: encode %s: %w", ErrStore, d.key, err)
		}
		// The next change saves what the bounds left.
		d.shrink()
		if d.restore, err = json.Marshal(d.t); err != nil {
			return nil, fmt.Errorf("%w: encode %s: %w", ErrStore, d.key, err)
		}
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{}
	for id, h := range d.commands() {
		handlers[id] = h
	}
	srv, err := specserver.New(dsdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Handlers: handlers, Source: datastoreAttrs{d},
	})
	if err != nil {
		return nil, fmt.Errorf("jointfabric: %w", err)
	}
	d.srv, d.Elements, d.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	return d, nil
}

// markLocked records changed attributes; the caller holds d.mu.
func (d *Datastore) markLocked(attrIDs ...datatype.AttributeID) {
	for _, id := range attrIDs {
		d.dirty[id] = struct{}{}
	}
}

// takeDirtyLocked returns and clears the changed attributes.
func (d *Datastore) takeDirtyLocked() []datatype.AttributeID {
	if len(d.dirty) == 0 {
		return nil
	}
	ids := make([]datatype.AttributeID, 0, len(d.dirty))
	for id := range d.dirty {
		ids = append(ids, id)
	}
	clear(d.dirty)
	slices.Sort(ids)
	return ids
}

// update runs fn under the lock, saves the tables when they differ from
// the record the store holds and reports the attributes fn marked. A
// save that fails restores the tables the store holds and is the
// change's error (ErrStore), as the TLS servers answer a failed save
// (cluster/tls/certificates.go). The record is encoded once per change
// and written only when it moved; the write runs under the lock, so a store's
// latency is every reader's. connectedhomeip reports NodeList only
// (MarkNodeListChanged, joint-fabric-datastore-server.cpp:288-292 at 043d5633);
// here every attribute a change touches advances the data version and is
// reported.
//
// ctx is entered (internal/hostcall.Enter) like every host setter's: the
// save and the change's listeners see it without its cancellation and
// without a module request value — a context a host hands back from a
// request's observer takes no share in that request. A command handler
// that calls an operation stores the same way, as a specserver-backed
// server's command does (SetAttributesFrom enters). The pushes [Datastore.mutate]
// returns keep the caller's own context.
func (d *Datastore) update(ctx context.Context, fn func() error) error {
	return d.updateThen(ctx, fn, nil)
}

// updateThen is update with then run under the same lock once the change is
// saved; not for a change that failed.
func (d *Datastore) updateThen(ctx context.Context, fn func() error, then func()) error {
	ctx = hostcall.Enter(ctx)
	d.mu.Lock()
	err := fn()
	ids := d.takeDirtyLocked()
	if d.store != nil {
		if serr := d.persistLocked(ctx); serr != nil {
			if !d.wiping {
				ids = nil
			}
			if err == nil {
				err = serr
			}
		}
	}
	if err == nil && then != nil {
		then()
	}
	d.wiping = false
	d.checked = false
	d.version++
	d.mu.Unlock()
	if len(ids) > 0 && d.srv != nil {
		_ = d.srv.MarkChanged(ctx, ids...)
	}
	return err
}

// persistLocked writes the tables to the store when they differ from the
// record it holds; a failed write restores the tables to restore — the
// last saved record, or the empty one after a wipe
// ([Datastore.MatterDropFabric]). A wipe therefore stays a wipe in memory
// across refused saves; the store keeps the stale record until a save
// goes through, and after a restart the reconcile wipes the stale record,
// whose anchor the fabric table no longer holds. The caller holds d.mu.
func (d *Datastore) persistLocked(ctx context.Context) error {
	b, err := json.Marshal(d.t)
	if err == nil && bytes.Equal(b, d.saved) {
		return nil
	}
	if err == nil {
		err = observe.Caught(func() error { return d.store.SetSetting(context.WithoutCancel(ctx), d.key, string(b)) })
		if err == nil {
			d.saved, d.restore = b, b
			return nil
		}
		err = fmt.Errorf("%w: save %s: %w", ErrStore, d.key, err)
	} else {
		err = fmt.Errorf("%w: encode %s: %w", ErrStore, d.key, err)
	}
	d.t = tables{}
	_ = json.Unmarshal(d.restore, &d.t)
	return err
}

// mutate runs fn under the lock, saves and reports what it changed, and
// takes the turns of the syncs it planned.
func (d *Datastore) mutate(ctx context.Context, fn func(p *syncPlan) error) ([]*turn, context.Context, error) {
	var plan syncPlan
	var turns []*turn
	var gen uint64
	err := d.updateThen(ctx, func() error { return fn(&plan) }, func() {
		gen, turns = d.gen, d.takeTurnsLocked(&plan)
	})
	if err != nil {
		return nil, ctx, err
	}
	return turns, context.WithValue(ctx, genKey{}, gen), nil
}

// genKey carries, in a push's or a refresh's context, the generation of
// the tables it started on ([Datastore.commit]).
type genKey struct{}

// ModuleRequestKey marks genKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (genKey) ModuleRequestKey() {}

// errWiped is a commit whose tables were wiped since its operation began.
var errWiped = fmt.Errorf("%w: the datastore was wiped", ErrNotFound)

// live refuses a push's port call or a refresh's step whose tables were
// wiped since its operation began ([genKey] in ctx): the push carries the
// removed Joint Fabric's entries, its key sets among them, to no node.
func (d *Datastore) live(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.liveLocked(ctx)
}

func (d *Datastore) liveLocked(ctx context.Context) error {
	if gen, scoped := ctx.Value(genKey{}).(uint64); scoped && gen != d.gen {
		return errWiped
	}
	return nil
}

// nextRevLocked is a revision no entry had.
func (d *Datastore) nextRevLocked() uint64 {
	d.rev++
	return d.rev
}

// do is a host method: the change, then its syncs.
func (d *Datastore) do(ctx context.Context, fn func(p *syncPlan) error) error {
	turns, sctx, err := d.mutate(ctx, fn)
	if err != nil {
		return err
	}
	return d.runTurns(sctx, turns)
}

// doAsync is a command: the change answers, its syncs run after.
func (d *Datastore) doAsync(ctx context.Context, fn func(p *syncPlan) error) error {
	turns, sctx, err := d.mutate(ctx, fn)
	if err != nil {
		return err
	}
	for _, t := range turns {
		bg, cancel := d.life.Detach(sctx)
		if err := d.life.Go(func() {
			defer cancel()
			_ = d.runTurn(bg, t)
		}); err != nil {
			// A server closed meanwhile (MatterClose) syncs nothing: the
			// change stands, its syncs end as Close would have ended them.
			cancel()
			d.leave(t)
		}
	}
	return nil
}

// commit applies fn to the tables once a push or a refresh step
// returned; its error is the store's. An operation whose tables were
// wiped since it began ([genKey] in ctx) commits nothing and ends with
// errWiped.
func (d *Datastore) commit(ctx context.Context, fn func()) error {
	return d.commitThen(ctx, fn, nil)
}

// commitThen is commit with then run as [Datastore.updateThen] runs it.
func (d *Datastore) commitThen(ctx context.Context, fn, then func()) error {
	return d.updateThen(ctx, func() error {
		if err := d.liveLocked(ctx); err != nil {
			return err
		}
		fn()
		return nil
	}, then)
}

// Wait waits for the pushes and the refreshes the commands started, until
// ctx is done; it returns ctx's error then. It ends none of them
// ([Datastore.MatterClose] does).
func (d *Datastore) Wait(ctx context.Context) error { return d.life.Wait(ctx) }

// MatterStart implements [contract.Lifecycle]: it arms the server's own
// context, which a command's pushes and refreshes run under once the
// command is answered.
func (d *Datastore) MatterStart(context.Context) error {
	d.life.Start()
	return nil
}

// AttachMatterTime hands the datastore the node's Matter time, which the
// node calls as the endpoint joins its topology; nil leaves it unchanged.
func (d *Datastore) AttachMatterTime(matterTime clock.MatterTime) {
	if matterTime != nil {
		d.matterTime.Store(&matterTime)
	}
}

// MatterTimeChanged does nothing: a node entry takes the time as its state
// changes.
func (d *Datastore) MatterTimeChanged() {}

// RequiresMatterTime is false: without a time a node entry keeps the
// UpdateTimestamp it had.
func (d *Datastore) RequiresMatterTime() bool { return false }

// epochS is the Matter time, false while there is none.
func (d *Datastore) epochS() (uint32, bool) {
	if t := d.matterTime.Load(); t != nil {
		return (*t)()
	}
	return clock.MatterTimeOf(d.clock)()
}

// MatterClose implements [contract.Lifecycle]: it cancels the context the
// pushes and the refreshes the commands started run under, and waits for
// them until ctx is done; the store's quieter attributes drop a held
// report ([specserver.Server.MatterClose]).
func (d *Datastore) MatterClose(ctx context.Context) error {
	return errors.Join(d.life.Close(ctx), d.srv.MatterClose(ctx))
}

// friendlyName bounds a node's friendly name to 32 bytes
// (GenericDatastoreNodeInformationEntry::Set, JointFabricDatastore.h:239-291
// at 043d5633).
func friendlyName(name string) string {
	if len(name) > MaxFriendlyNameSize {
		return name[:MaxFriendlyNameSize]
	}
	return name
}

// datastoreAttrs serves the 14 attributes from the tables
// (joint-fabric-datastore-server.cpp:74-286 at 043d5633).
type datastoreAttrs struct{ d *Datastore }

// MatterAttribute implements [specserver.Source].
func (a datastoreAttrs) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	d := a.d
	d.mu.Lock()
	defer d.mu.Unlock()
	t := &d.t
	switch attrID {
	case dsdef.AttrAnchorRootCa:
		return slices.Clone(t.AnchorRootCA), true
	case dsdef.AttrAnchorNodeId:
		return t.AnchorNodeID, true
	case dsdef.AttrAnchorVendorId:
		return t.AnchorVendorID, true
	case dsdef.AttrFriendlyName:
		return t.FriendlyName, true
	case dsdef.AttrGroupKeySetList:
		return spec.List[dsdef.DatastoreGroupKeySetStruct](deepcopy.Each(t.GroupKeySets)), true
	case dsdef.AttrGroupList:
		return spec.List[dsdef.DatastoreGroupInformationEntryStruct](slices.Clone(t.Groups)), true
	case dsdef.AttrNodeList:
		return spec.List[dsdef.DatastoreNodeInformationEntryStruct](slices.Clone(t.Nodes)), true
	case dsdef.AttrAdminList:
		return spec.List[dsdef.DatastoreAdministratorInformationEntryStruct](deepcopy.Each(t.Admins)), true
	case dsdef.AttrStatus:
		return t.Status, true
	case dsdef.AttrEndpointGroupIdList:
		return spec.List[dsdef.DatastoreEndpointGroupIDEntryStruct](groupList(t.EndpointGroupIDs)), true
	case dsdef.AttrEndpointBindingList:
		return spec.List[dsdef.DatastoreEndpointBindingEntryStruct](bindingList(t.Bindings)), true
	case dsdef.AttrNodeKeySetList:
		return spec.List[dsdef.DatastoreNodeKeySetEntryStruct](nodeKeySetList(t.NodeKeySets)), true
	case dsdef.AttrNodeAclList:
		return spec.List[dsdef.DatastoreACLEntryStruct](encodeACLs(t.ACLs)), true
	case dsdef.AttrNodeEndpointList:
		return spec.List[dsdef.DatastoreEndpointEntryStruct](slices.Clone(t.Endpoints)), true
	}
	return nil, false
}

// The host's reads of the tables, chip's getters
// (JointFabricDatastore.h:462-612 at 043d5633); each returns a copy.

// AnchorRootCA returns the anchor's root certificate.
func (d *Datastore) AnchorRootCA() []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.t.AnchorRootCA)
}

// AnchorNodeID returns the anchor's node id, 0 when unset.
func (d *Datastore) AnchorNodeID() datatype.NodeID {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.t.AnchorNodeID
}

// AnchorVendorID returns the anchor's vendor id, 0 when unset.
func (d *Datastore) AnchorVendorID() datatype.VendorID {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.t.AnchorVendorID
}

// AnchorFabricIndex returns the Joint Fabric's index on this node, 0 when
// unset.
func (d *Datastore) AnchorFabricIndex() datatype.FabricIndex {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.t.AnchorFabricIndex
}

// FriendlyName returns the datastore's friendly name.
func (d *Datastore) FriendlyName() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.t.FriendlyName
}

// Status returns the datastore's status.
func (d *Datastore) Status() dsdef.DatastoreStatusEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.t.Status
}

// NodeList returns the nodes.
func (d *Datastore) NodeList() []dsdef.DatastoreNodeInformationEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.t.Nodes)
}

// GroupKeySetList returns the group key sets.
func (d *Datastore) GroupKeySetList() []dsdef.DatastoreGroupKeySetStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return deepcopy.Each(d.t.GroupKeySets)
}

// AdminList returns the administrators.
func (d *Datastore) AdminList() []dsdef.DatastoreAdministratorInformationEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return deepcopy.Each(d.t.Admins)
}

// GroupList returns the groups.
func (d *Datastore) GroupList() []dsdef.DatastoreGroupInformationEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.t.Groups)
}

// EndpointGroupIDList returns the endpoints' group memberships.
func (d *Datastore) EndpointGroupIDList() []dsdef.DatastoreEndpointGroupIDEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return groupList(d.t.EndpointGroupIDs)
}

// EndpointBindingList returns the endpoints' bindings.
func (d *Datastore) EndpointBindingList() []dsdef.DatastoreEndpointBindingEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return bindingList(d.t.Bindings)
}

// NodeKeySetList returns the nodes' key sets.
func (d *Datastore) NodeKeySetList() []dsdef.DatastoreNodeKeySetEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return nodeKeySetList(d.t.NodeKeySets)
}

// NodeACLList returns the nodes' ACL entries.
func (d *Datastore) NodeACLList() []dsdef.DatastoreACLEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return encodeACLs(d.t.ACLs)
}

// NodeEndpointList returns the nodes' endpoints.
func (d *Datastore) NodeEndpointList() []dsdef.DatastoreEndpointEntryStruct {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.t.Endpoints)
}

// The host's setters (JointFabricDatastore.h:452-528 at 043d5633).

// SetAnchorRootCA sets the anchor's root certificate; one of 600 bytes or
// more is refused (JointFabricDatastore.h:452-461).
func (d *Datastore) SetAnchorRootCA(ctx context.Context, rcac []byte) error {
	if len(rcac) >= maxDERCertLength {
		return ErrInvalidArgument
	}
	return d.update(ctx, func() error {
		d.t.AnchorRootCA = slices.Clone(rcac)
		d.markLocked(dsdef.AttrAnchorRootCa)
		return nil
	})
}

// SetAnchorNodeID sets the anchor's node id (JointFabricDatastore.h:464-468).
func (d *Datastore) SetAnchorNodeID(ctx context.Context, nodeID datatype.NodeID) error {
	return d.update(ctx, func() error {
		d.t.AnchorNodeID = nodeID
		d.markLocked(dsdef.AttrAnchorNodeId)
		return nil
	})
}

// SetAnchorVendorID sets the anchor's vendor id (JointFabricDatastore.h:471-475).
func (d *Datastore) SetAnchorVendorID(ctx context.Context, vendorID datatype.VendorID) error {
	return d.update(ctx, func() error {
		d.t.AnchorVendorID = vendorID
		d.markLocked(dsdef.AttrAnchorVendorId)
		return nil
	})
}

// recordAnchor records an anchor in one change — its fabric index, root
// certificate (one of 600 bytes or more is left out, as
// SetAnchorRootCA refuses it), node id and vendor id — unless the
// datastore records one already: an anchored datastore is never
// re-pointed (it is wiped first). The error is the store's, or ErrInvalidArgument
// for an anchor recorded already.
func (d *Datastore) recordAnchor(ctx context.Context, f store.FabricRecord) error {
	return d.update(ctx, func() error {
		if d.t.AnchorFabricIndex != 0 {
			return fmt.Errorf("%w: the datastore's anchor is fabric %d", ErrInvalidArgument, d.t.AnchorFabricIndex)
		}
		d.t.AnchorFabricIndex = f.FabricIndex
		d.t.AnchorRootPublicKey, d.t.AnchorFabricID = slices.Clone(f.RootPublicKey), f.FabricID
		if len(f.RootCert) < maxDERCertLength {
			d.t.AnchorRootCA = slices.Clone(f.RootCert)
			d.markLocked(dsdef.AttrAnchorRootCa)
		}
		if f.NodeID != 0 {
			d.t.AnchorNodeID = f.NodeID
			d.markLocked(dsdef.AttrAnchorNodeId)
		}
		if f.VendorID != 0 {
			d.t.AnchorVendorID = f.VendorID
			d.markLocked(dsdef.AttrAnchorVendorId)
		}
		return nil
	})
}

// SetAnchorFabricIndex names the fabric this datastore is for, so
// that its removal wipes the datastore (JointFabricDatastore.h:481-482), and opens the
// datastore to that fabric's peers. The fabric's identity (root public
// key, fabric id) is taken from the fabric table — now, when one is
// attached, else at [Datastore.AttachNode]; until then no peer is
// admitted.
func (d *Datastore) SetAnchorFabricIndex(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	err := d.update(ctx, func() error {
		if d.t.AnchorFabricIndex != fabricIndex {
			// Who may read every attribute changed: each is reported, so
			// a subscriber of the admitted fabric gets the tables.
			d.markLocked(d.allAttrs()...)
			d.t.AnchorRootPublicKey, d.t.AnchorFabricID = nil, 0
		}
		d.t.AnchorFabricIndex = fabricIndex
		return nil
	})
	if err != nil {
		return err
	}
	d.mu.Lock()
	table := d.fabrics
	d.mu.Unlock()
	if table != nil {
		d.checkAnchor(ctx, table)
	}
	return nil
}

// AttachNode hands the datastore the node's fabric table, which the node
// calls as the endpoint joins the topology (a host that wires the
// datastore outside the node calls it itself; without a table no peer is
// admitted). It then checks the recorded anchor ([Datastore.checkAnchor]).
// The admission compares the accessing fabric with the table once and
// caches the verdict until the next change of the datastore: the node
// forwards every fabric removal and every install of an index to it
// ([Datastore.MatterDropFabric]), and a host that wires the datastore
// outside the node must forward them too, or a fabric that took the
// anchor's index after a removal it did not forward is held against the
// cached verdict.
func (d *Datastore) AttachNode(fabrics FabricTable, _ core.WindowController) {
	d.mu.Lock()
	d.fabrics, d.checked = fabrics, false
	d.version++
	d.mu.Unlock()
	if fabrics != nil {
		d.checkAnchor(context.Background(), fabrics)
	}
}

// checkAnchor holds the recorded anchor against the fabric table and
// returns the anchor's index while the table holds that fabric with the
// recorded identity, else 0:
//   - no anchor, or the table does not hold its index: 0 (a removed
//     anchor fabric's record is the reconcile's to wipe);
//   - an anchor recorded without its identity — a record of an earlier
//     build, or the host's SetAnchorFabricIndex before a table was
//     attached: the identity of the fabric the table holds at that index
//     is adopted. Re-deriving rather than treating the record as
//     unanchored keeps an earlier build's registry with its anchor; the
//     node's reconcile, which runs before the topology's AttachNode,
//     already wiped a record whose index the table no longer holds, so
//     what is adopted is the fabric that held the index when the record
//     was written, unless the index was handed out again while the
//     datastore's endpoint was absent — a window that exists only for a
//     record written before this build;
//   - the table holds the index with another identity: the anchor
//     fabric is gone and its index handed out again while the datastore
//     did not hear of it (an endpoint absent at the removal and at the
//     reuse) — the datastore is wiped, as the removal would have.
func (d *Datastore) checkAnchor(ctx context.Context, table FabricTable) datatype.FabricIndex {
	d.mu.Lock()
	anchor, rpk, fid := d.t.AnchorFabricIndex, slices.Clone(d.t.AnchorRootPublicKey), d.t.AnchorFabricID
	d.mu.Unlock()
	if anchor == 0 {
		return 0
	}
	f, err := table.GetFabric(ctx, anchor)
	if err != nil {
		return 0
	}
	switch {
	case len(rpk) == 0:
		adopted := false
		err := d.update(ctx, func() error {
			if d.t.AnchorFabricIndex == anchor && len(d.t.AnchorRootPublicKey) == 0 {
				d.t.AnchorRootPublicKey, d.t.AnchorFabricID = slices.Clone(f.RootPublicKey), f.FabricID
				// Who may read every attribute changed: each is reported.
				d.markLocked(d.allAttrs()...)
				adopted = true
			}
			return nil
		})
		if adopted && err == nil { // a refused save rolled the adoption back
			return anchor
		}
		return 0
	case bytes.Equal(rpk, f.RootPublicKey) && fid == f.FabricID:
		return anchor
	}
	_ = d.MatterDropFabric(ctx, anchor)
	return 0
}

// SetFriendlyName sets the datastore's friendly name; one of 32 bytes or
// more is refused (JointFabricDatastore.h:505-516).
func (d *Datastore) SetFriendlyName(ctx context.Context, name string) error {
	if len(name) >= MaxFriendlyNameSize {
		return ErrInvalidArgument
	}
	return d.update(ctx, func() error {
		d.t.FriendlyName = name
		d.markLocked(dsdef.AttrFriendlyName)
		return nil
	})
}

// SetStatus sets the datastore's status (JointFabricDatastore.h:523-528).
func (d *Datastore) SetStatus(ctx context.Context, state dsdef.DatastoreStateEnum, updateTimestamp uint32, failureCode contract.Status) error {
	return d.update(ctx, func() error {
		d.t.Status = dsdef.DatastoreStatusEntryStruct{State: state, UpdateTimestamp: updateTimestamp, FailureCode: failureCode}
		d.markLocked(dsdef.AttrStatus)
		return nil
	})
}

// MatterDropFabric implements [contract.FabricScopedState], the one way
// a removed fabric leaves the datastore: the anchor
// fabric's removal wipes the datastore and the anchor; any other fabric's
// leaves it. A refresh or a push in flight then calls no port and commits
// nothing more. A second call, from the administrator's forward or the
// reconcile, changes nothing. The error is the store's: the tables stay
// wiped in memory and the next change saves them ([Datastore.persistLocked]). Mirrors
// JointFabricDatastore.h:488-503 (OnFabricRemoved, ClearAllRecords
// :844-884); as a [contract.FabricScopedState] the node also wipes at its
// reconcile the record of an anchor fabric removed while the datastore
// did not hear of it.
func (d *Datastore) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	return d.update(ctx, func() error {
		if d.t.AnchorFabricIndex == 0 || fabricIndex != d.t.AnchorFabricIndex {
			return nil
		}
		d.t = tables{}
		d.gen++
		d.queues, d.refresh = nil, nil // what they still hold ends at its next step
		d.wiping = true
		d.restore, _ = json.Marshal(tables{})
		d.markLocked(d.allAttrs()...)
		return nil
	})
}

// allAttrs are the cluster's attributes, from the generated definition.
func (d *Datastore) allAttrs() []datatype.AttributeID {
	def := dsdef.Definition(d.profile)
	out := make([]datatype.AttributeID, 0, len(def.Attributes))
	for i := range def.Attributes {
		out = append(out, def.Attributes[i].ID)
	}
	return out
}

// admits reports whether a request of fabric reaches the datastore: the
// recorded anchor fabric's alone — its index and its identity (root
// public key, fabric id) as the attached fabric table holds that index —
// none while no anchor is recorded or no table is attached. The
// comparison is cached until the next update or AttachNode, the only
// ways the anchor or the table's view can change under the datastore
// (a fabric's removal or install of the index reaches it as
// MatterDropFabric, an update).
func (d *Datastore) admits(ctx context.Context, fabric datatype.FabricIndex) bool {
	d.mu.Lock()
	anchor, rpk, fid, table, version := d.t.AnchorFabricIndex, slices.Clone(d.t.AnchorRootPublicKey), d.t.AnchorFabricID, d.fabrics, d.version
	if anchor == 0 || fabric != anchor || table == nil || len(rpk) == 0 {
		d.mu.Unlock()
		return false
	}
	if d.checked {
		ok := d.admitted
		d.mu.Unlock()
		return ok
	}
	d.mu.Unlock()
	f, err := table.GetFabric(ctx, anchor)
	ok := err == nil && bytes.Equal(f.RootPublicKey, rpk) && f.FabricID == fid
	d.mu.Lock()
	// A table that answered an error decides nothing: the verdict is
	// cached only for an answer, so a busy store or a cancelled request
	// does not lock the anchor out until the next update.
	if d.version == version && err == nil {
		d.checked, d.admitted = true, ok
	}
	d.mu.Unlock()
	return ok
}

// The description's ReadAccess ([contract.ClusterDescription]): a request
// reads the cluster's attributes only from the fabric the datastore
// admits ([Datastore.admits]); the universal globals (0xFFF8-0xFFFD) are
// every request's. The endpoint dispatcher asks it before the read and
// every subscription report, and answers a refused concrete path
// UNSUPPORTED_ACCESS and leaves the attribute out of a wildcard. A read
// without a request — the host's — is admitted.
func (d *Datastore) readAllowed(ctx context.Context, attrID datatype.AttributeID) bool {
	subject := contract.SubjectOf(ctx)
	fabric, _, request := subject.FabricView()
	if !request || (attrID >= 0xFFF8 && attrID <= 0xFFFD) {
		return true
	}
	return d.admits(ctx, fabric)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ReadAccess ([contract.ClusterDescription]): a request
// reads the cluster's attributes only from the fabric the datastore
// admits ([Datastore.admits]); the universal globals (0xFFF8-0xFFFD) are
// every request's. The endpoint dispatcher asks it before the read and
// every subscription report, and answers a refused concrete path
// UNSUPPORTED_ACCESS and leaves the attribute out of a wildcard. A read
// without a request — the host's — is admitted.
func (d *Datastore) MatterDescribe() contract.ClusterDescription {
	desc := d.Elements.MatterDescribe()
	desc.ReadAccess = d.readAllowed
	desc.FilteredRead = true
	return desc
}

// readScoped is MatterRead's read by its reader: a request
// of a fabric the datastore does not admit ([Datastore.admits]) reads
// every list empty and every other attribute at its zero value. Behind the
// endpoint dispatcher such a request never gets here
// ([Datastore.MatterDescribe] refuses it first); the empty values are
// the fallback for a dispatcher that does not ask a
// [contract.ClusterDescription] — no attribute content leaves either way.
// No attribute of the cluster is nullable.
func (d *Datastore) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	s := contract.SubjectOf(ctx)
	if fabric, _ := s.AccessingFabric(); !s.IsInternal() && !d.admits(ctx, fabric) {
		if v, ok := withheld(attrID); ok {
			return v, true
		}
	}
	return d.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Datastore.readScoped] for a reader its value depends on, and
// [Datastore.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (d *Datastore) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := d.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, d.profile, d.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return d.readPlain(attrID)
}

// withheld is what a request the datastore does not admit reads of attrID:
// every attribute but the universal globals (0xFFF8-0xFFFD, the rule of
// im/read.go isGlobalAttributeID), so an attribute a later schema adds is
// withheld too — deny by default. A list reads empty, another attribute
// of today's definition its zero value; an attribute this switch does not
// know yet reads null.
func withheld(attrID datatype.AttributeID) (any, bool) {
	if attrID >= 0xFFF8 && attrID <= 0xFFFD {
		return nil, false
	}
	switch attrID {
	case dsdef.AttrAnchorRootCa:
		return []byte{}, true
	case dsdef.AttrAnchorNodeId:
		return uint64(0), true
	case dsdef.AttrAnchorVendorId:
		return uint16(0), true
	case dsdef.AttrFriendlyName:
		return "", true
	case dsdef.AttrStatus:
		return dsdef.DatastoreStatusEntryStruct{}, true
	case dsdef.AttrGroupKeySetList:
		return spec.List[dsdef.DatastoreGroupKeySetStruct]{}, true
	case dsdef.AttrGroupList:
		return spec.List[dsdef.DatastoreGroupInformationEntryStruct]{}, true
	case dsdef.AttrNodeList:
		return spec.List[dsdef.DatastoreNodeInformationEntryStruct]{}, true
	case dsdef.AttrAdminList:
		return spec.List[dsdef.DatastoreAdministratorInformationEntryStruct]{}, true
	case dsdef.AttrEndpointGroupIdList:
		return spec.List[dsdef.DatastoreEndpointGroupIDEntryStruct]{}, true
	case dsdef.AttrEndpointBindingList:
		return spec.List[dsdef.DatastoreEndpointBindingEntryStruct]{}, true
	case dsdef.AttrNodeKeySetList:
		return spec.List[dsdef.DatastoreNodeKeySetEntryStruct]{}, true
	case dsdef.AttrNodeAclList:
		return spec.List[dsdef.DatastoreACLEntryStruct]{}, true
	case dsdef.AttrNodeEndpointList:
		return spec.List[dsdef.DatastoreEndpointEntryStruct]{}, true
	}
	return nil, true
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the anchor
// fabric, when one is recorded — everything the datastore holds is the
// Joint Fabric's.
func (d *Datastore) MatterHeldFabrics() []datatype.FabricIndex {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.t.AnchorFabricIndex == 0 {
		return nil
	}
	return []datatype.FabricIndex{d.t.AnchorFabricIndex}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (d *Datastore) MatterDataVersion() datatype.DataVersion { return d.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier].
//
// cb gets the context of the change, without its cancellation.
func (d *Datastore) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return d.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (d *Datastore) SettleChanges(ctx context.Context) { d.srv.SettleChanges(ctx) }

// readPlain resolves an attribute.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (d *Datastore) readPlain(attrID datatype.AttributeID) (any, bool) {
	return d.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// MatterWrite refuses a write: every attribute is read-only.
//
// It names the attributes the generated server's write changed.
func (d *Datastore) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return d.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches the commands; a host's handler runs in its
// place ([specserver.SelfHeld.Handle]).
func (d *Datastore) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &d.SelfHeld, cmdID, fields)
}
