// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// AccessControl implements the Matter Access Control Cluster
// (0x001F) per Matter Core Specification 1.5.1 §9.10. Mandatory on
// the Root endpoint; the cluster's `acl` attribute is the controller's
// authoritative source for what each subject may read / write / invoke
// on every cluster of every endpoint.
//
// AddNOC installs a fabric's first entry, the default Administer entry of
// §11.18.6.8, as soon as the fabric is persisted; an administrator
// writes the Acl and Extension lists of its own fabric afterwards
// ([AccessControl.MatterWrite]), and both are persisted. Without an entry no
// request of the fabric passes the access check.
type AccessControl struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	store ACLStoreFacade
	// log is [AccessControlConfig].Logger; nil is slog.Default().
	log atomic.Pointer[slog.Logger]

	// writeMu serialises a controller's writes of Acl and Extension: one
	// write's read of the held list, its comparison and its store are one
	// step, so a write that answers unchanged has stored nothing and a
	// concurrent write's change is never undone under it (matter.js holds
	// the datasource across a write's change and the commit's comparison,
	// packages/node/src/behavior/state/managed/Datasource.ts:1554-1559 and
	// :1662-1673 at 2fc8945be). It is taken before mu, never under it, and
	// the store is called under it. No callback runs under it: a write's
	// events are queued in its hold ([AccessControl.stored]) and leave once it is
	// released, in the order of the writes, and a read
	// of Acl orders its mark against a drop by aclDropEpoch.
	writeMu sync.Mutex
	// mu guards the fields below: the cached ACL state the handlers
	// read, the held marks and the drop epochs; the store is not called
	// under it.
	mu sync.RWMutex

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped after every successful ACL replace so subscribers
	// can detect changes. Satisfies [contract.ClusterDataVersion].
	dataVersion contract.DataVersionTracker

	// fabrics is what the server keeps of each fabric ([AccessControl.fabric],
	// [AccessControl.heldOf]).
	fabrics map[datatype.FabricIndex]*aclFabric
	// aclDropEpoch counts each fabric's drops and cleared marks; dropFabric
	// and markACLHeld(false) advance it in the hold of mu that reads or
	// clears the fabric's mark. A read of Acl notes it
	// before it lists the fabric's rows and marks the fabric held only if
	// it did not move: a read that listed rows the fabric's removal took
	// does not mark the fabric again after its drop cleared the mark. An
	// auxiliary synchronisation notes it the same way with the changes it
	// takes, and a failed one owes only those of fabrics whose count did not
	// move (#619). It is the index's, not the fabric's: it outlives the
	// fabric's record and only grows.
	aclDropEpoch [256]uint64
	// changes reports what moves outside a write of this cluster: a
	// fabric drop's removal of Acl rows and of an Extension entry
	// ([AccessControl.OnAttributeChange]). The events of the stored writes leave
	// through its queue too.
	changes cluster.AttributeChanges

	// Event surface — wired by the bridge during topology assembly via
	// [SetMatterEventEmitter] + [SetEndpoint] so [MatterWrite] can fire
	// the spec-mandated AccessControlEntryChanged event (Matter §9.10.9.1,
	// event id 0x0, priority Info) on every ACL mutation. Mirrors matter.js
	// packages/node/src/behaviors/access-control/AccessControlServer.ts where
	// acl attribute writes trigger the entryChanged event.
	endpoint datatype.EndpointNumber
	emitter  contract.EventEmitter

	// auxSource supplies the auxiliary entries of the Auxiliary (AUX)
	// feature; nil keeps the feature off. What the attribute last served of
	// each fabric is in the fabric's record (auxFabric); auxBaseline tells
	// that a synchronisation put it there. Mirrors matter.js
	// AccessControlServer internal.auxiliaryAclProviders /
	// state.auxiliaryAcl.
	auxSource   AuxiliaryACLSource
	auxBaseline bool
	// auxBatch defers synchronisation while a command changes several
	// sources in a row, so it is evaluated once, as matter.js derives once
	// per command transaction.
	auxBatch int
	// auxOwed tells whether a failed read of the source owes a
	// synchronisation: the next read of the cluster or the next change runs
	// it (settleOwedAuxiliary).
	auxOwed auxDebt
	// auxSyncMu makes one synchronisation's read of the source and its
	// apply one step, so two never apply in the other order than they read.
	// It is taken before mu, never under it.
	auxSyncMu sync.Mutex

	// limits is what [AccessControlConfig.Limits] set; a zero field is the
	// constant.
	limits AccessControlLimits
}

// aclFabric is what the server keeps of one fabric beside the store's rows;
// it goes with the fabric ([AccessControl.MatterDropFabric]).
type aclFabric struct {
	// extension is the Extension list, one entry at most: loaded from the
	// store at construction and written through to it (loadExtension, the
	// Extension write). An entry is an opaque octstring of up to 128 bytes a
	// controller attaches to its fabric.
	extension []acldef.AccessControlExtensionStruct
	// extLoadErr is why the stored Extension could not be read
	// (loadExtension), nil otherwise; the fabric's Extension write reads it
	// again and is refused while it still fails.
	extLoadErr error
	// extOwedClear tells that memory dropped the Extension but a failed
	// clear left its setting behind (MatterDropFabric): the clear is retried
	// by the fabric's next drop, a new fabric's default admin entry at the
	// index and that fabric's Extension write, so a fabric on the reused
	// index does not load it as its own at the next start.
	extOwedClear bool
	// aclHeld tells that the server last saw Acl rows of the fabric in the
	// store: at construction, at a read or a write of the fabric's list, at
	// a new fabric's default admin entry and at an entry a local actor
	// appended (EnsureEntry). The store's fabric cascade removes a fabric's
	// rows before the drop runs, so the drop asks the store only for a
	// fabric marked here, and an empty answer is the Acl shrinking.
	aclHeld bool
	// aux is what the Auxiliary feature keeps of the fabric.
	aux auxFabric
}

// fabric is the record of the fabric at index, made on first use. The
// caller holds mu for writing.
func (a *AccessControl) fabric(index datatype.FabricIndex) *aclFabric {
	f, ok := a.fabrics[index]
	if !ok {
		if a.fabrics == nil {
			a.fabrics = map[datatype.FabricIndex]*aclFabric{}
		}
		f = &aclFabric{}
		a.fabrics[index] = f
	}
	return f
}

// heldOf is a copy of the record of the fabric at index, the zero one for a
// fabric without.
func (a *AccessControl) heldOf(index datatype.FabricIndex) aclFabric {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if f, ok := a.fabrics[index]; ok {
		return *f
	}
	return aclFabric{}
}

// AuxiliaryACLSource supplies the auxiliary access control entries of the
// AccessControl Auxiliary feature and signals their changes. *groups.Manager
// satisfies it; the Groupcast server registers it ([NewGroupcast]), as
// matter.js GroupcastServer calls AccessControlServer.registerAuxAclProvider.
type AuxiliaryACLSource interface {
	// AuxiliaryACL returns the entries of one fabric, or of every fabric
	// for fabricIndex 0.
	AuxiliaryACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error)
	// Fabrics lists the fabrics that exist.
	Fabrics(ctx context.Context) ([]datatype.FabricIndex, error)
	// OnGroupcastChanged registers fn for a change that may move the
	// entries; ctx is the context of the request behind the change.
	OnGroupcastChanged(fn func(ctx context.Context, fabricIndex datatype.FabricIndex))
}

// ACLStoreFacade is the subset of [store.Store] this cluster reads
// and writes. ReplaceACL is the write path Apple Home was observed to use after
// CommissioningComplete to add its HomePod / Apple TV controllers as Administer
// subjects (docs/matter-ecosystem-observations.md; Matter §9.10). ListFabrics
// is what a write is checked against before it is stored ([FabricSource]): a
// store that could not answer it would let a write of a removed fabric store
// under the index the next fabric gets. It keeps the Extension entries too,
// under one setting for each fabric, as matter.js persists the extension
// attribute like any other fabric-scoped state (TC-ACL-2.10 step 9 reboots the
// DUT and reads the extension back).
type ACLStoreFacade interface {
	FabricSource
	ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error)
	ReplaceACL(ctx context.Context, fabricIndex datatype.FabricIndex, entries []store.ACLEntry) error
	GetSetting(ctx context.Context, key store.SettingKey) (string, bool, error)
	SetSetting(ctx context.Context, key store.SettingKey, value string) error
}

// The default capacities: the specification's floor of 4 for each, as
// matter.js has them. A higher number would state a capacity the server
// does not enforce.
const (
	accessControlSubjectsPerEntry      uint16 = 4
	accessControlTargetsPerEntry       uint16 = 4
	accessControlEntriesPerFabricLimit uint16 = 4
)

// accessControlAuxiliaryACLMaxEntries is the most entries AuxiliaryAcl takes.
const accessControlAuxiliaryACLMaxEntries = 2000

// AccessControlConfig drives [NewAccessControl].
type AccessControlConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Store is the ACL store; required.
	Store ACLStoreFacade
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// Limits are the capacity attributes and the limits an ACL write is
	// held to; a zero field is its default. A field outside its range
	// ([AccessControlLimits]) is refused at construction: the attributes
	// are fixed, and a node does not advertise a capacity its own
	// constraint forbids.
	Limits AccessControlLimits
}

// NewAccessControl returns the AccessControl server on cfg.Store with
// cfg.Limits: the stored Extension entries are loaded and the fabrics
// holding Acl rows marked, under ctx. A config without a store, or with a
// limit outside its range, is refused with an error naming it.
func NewAccessControl(ctx context.Context, cfg AccessControlConfig) (*AccessControl, error) {
	if err := versiondef.Check(cfg.Version, "core.AccessControlConfig"); err != nil {
		return nil, err
	}
	if cfg.Store == nil {
		return nil, errors.New("core: AccessControl needs a store")
	}
	if err := cfg.Limits.check(); err != nil {
		return nil, err
	}
	a := &AccessControl{profile: cfg.Version, store: cfg.Store, limits: cfg.Limits}
	a.log.Store(cfg.Logger)
	a.loadExtensions(ctx)
	a.loadACLHeld(ctx)
	return a, nil
}

// loadACLHeld marks every fabric the store lists whose Acl rows are not
// empty (aclHeld). A list that fails marks nothing: such a fabric is marked
// at its next read or write.
func (a *AccessControl) loadACLHeld(ctx context.Context) {
	recs, err := a.store.ListFabrics(ctx)
	if err != nil {
		return
	}
	for i := range recs {
		f := recs[i].FabricIndex
		if rows, err := a.store.ListACL(ctx, f); err == nil {
			a.markACLHeld(f, len(rows) > 0)
		}
	}
}

// markACLHeld records whether the store holds Acl rows of fabric. Clearing
// the mark advances the fabric's drop epoch as a drop does: a read that
// listed the rows before they went does not mark the fabric again behind
// the clear.
func (a *AccessControl) markACLHeld(fabric datatype.FabricIndex, held bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fabric(fabric).aclHeld = held
	if !held {
		a.aclDropEpoch[fabric]++
	}
}

// aclExtensionSettingKey is the settings key of one fabric's Extension.
func aclExtensionSettingKey(fabric datatype.FabricIndex) store.Setting {
	return store.Setting("access_control.extension." + strconv.Itoa(int(fabric)))
}

// loadExtensions restores the persisted Extension entries, one per fabric
// at most (the attribute's per-fabric constraint). The failures are logged
// once, with their count and the first: a store failing at construction
// fails every index, and the per-fabric record is extLoadErr.
func (a *AccessControl) loadExtensions(ctx context.Context) {
	var (
		failed     int
		firstIndex int
		firstErr   error
	)
	for f := 1; f <= 254; f++ {
		if err := a.loadExtension(ctx, datatype.FabricIndex(f)); err != nil {
			if failed == 0 {
				firstIndex, firstErr = f, err
			}
			failed++
		}
	}
	if failed > 0 {
		a.logger().WarnContext(ctx, "matter.access_control.extension_load_failed",
			slog.Int("count", failed), slog.Int("fabric_index", firstIndex), slog.Any("err", firstErr))
	}
}

// loadExtension reads fabric's stored Extension into memory. A setting the
// store cannot read is recorded in extLoadErr and returned: the fabric's
// Extension write reads it again first, and is refused while it still
// cannot be read, so the stored value is never overwritten unseen. A read
// that succeeds clears the record.
func (a *AccessControl) loadExtension(ctx context.Context, fabric datatype.FabricIndex) error {
	v, found, err := a.store.GetSetting(ctx, aclExtensionSettingKey(fabric))
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.fabric(fabric).extLoadErr = err
		return err
	}
	if f, ok := a.fabrics[fabric]; ok {
		f.extLoadErr = nil
	}
	if !found || v == "" {
		return nil
	}
	data, err := hex.DecodeString(v)
	if err != nil {
		return nil //nolint:nilerr // a value that does not decode is no Extension, as before
	}
	a.fabric(fabric).extension = []acldef.AccessControlExtensionStruct{{Data: data, FabricIndex: fabric}}
	return nil
}

// persistExtension writes one fabric's Extension entries ("" clears them). A store that
// panics is one that failed: what it may still hold is owed the same way.
func (a *AccessControl) persistExtension(ctx context.Context, fabric datatype.FabricIndex, entries []acldef.AccessControlExtensionStruct) error {
	v := ""
	if len(entries) > 0 {
		v = hex.EncodeToString(entries[0].Data)
	}
	return observe.Caught(func() error { return a.store.SetSetting(ctx, aclExtensionSettingKey(fabric), v) })
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*AccessControl)(nil)
	_ contract.EventReceiver           = (*AccessControl)(nil)
	_ contract.ClusterDataVersion      = (*AccessControl)(nil)
	_ contract.FabricScopedState       = (*AccessControl)(nil)
	_ contract.AttributeChangeNotifier = (*AccessControl)(nil)
)

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// fabric's removal ([AccessControl.MatterDropFabric]) that takes the
// fabric's Acl rows or its Extension entry out of the attributes, and a write
// by the node itself ([AccessControl.MatterWrite]), advance the DataVersion
// once and tell the listeners of the attributes that moved, after the locks
// are released; no AccessControlEntryChanged or AccessControlExtensionChanged
// event is emitted for them. A controller's write is reported by the bridge
// itself.
//
// cb gets the context of the change: the drop's own (MatterDropFabric's
// ctx), without its cancellation.
func (a *AccessControl) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return a.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (a *AccessControl) SettleChanges(ctx context.Context) { a.changes.SettleChanges(ctx) }

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter bumped on every
// successful ACL replace. matter.js advances a cluster's version when a
// transaction changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673).
func (a *AccessControl) MatterDataVersion() datatype.DataVersion { return a.dataVersion.Current() }

// MatterDropFabric implements [contract.FabricScopedState]. It purges
// fabricIndex's entry from the in-memory Extension map (attribute 0x0001) and bumps DataVersion when an entry
// was actually present. Every fabric-scoped attribute must be purged
// when its fabric is removed (Matter §9.10.5; matter.js strips every
// fabric-scoped attribute entry of a deleted fabric generically,
// packages/node/src/behavior/cluster/FabricScopedDataHandler.ts:111
// limitNodeDataToAllowedFabrics, hooked to fabrics.events.deleting at
// packages/node/src/node/server/ServerEnvironment.ts:188-195, at 2fc8945be)
// — the ACL list is store-backed and
// already cleared by the store's FK CASCADE, but Extension is an
// in-memory map keyed by fabric index this cluster owns exclusively, so
// nothing else purges it. Without this, a fabric index reused by a later
// commissioning inherits the removed controller's Extension entry: fabric
// indices are reused (AddNOC allocates from the store's free indices),
// so the next controller assigned index N would read back index N's
// stale metadata as if it had written it itself.
//
// The node calls it when a fabric is removed, and for every stored entry
// of a fabric the table no longer holds before it serves a topology; it
// is the one way a fabric's Extension entry leaves the server.
//
// The fabric's Extension entry leaves memory and its setting; the error
// is the setting's.
// The ACL entries are the store's rows, which its fabric cascade removes.
// It holds writeMu, as a write of the Extension does: the entry's removal
// from memory and from its setting is one step against such a write, so
// none in flight leaves the removed fabric's entry behind in either.
//
// A drop that takes Acl rows (a fabric the server saw rows of, whose rows
// the store no longer holds), the Extension entry or the auxiliary entries
// last served out of the attributes advances the DataVersion once and reports
// the attributes that shrank ([AccessControl.OnAttributeChange]). An event of
// the fabric's writes that is still to be told does not hold the drop up: the
// event log takes none of a fabric that is gone ([im.EventLog.DropFabric]).
// A drop that removes nothing — the second drop of a fabric, the drop at a new
// fabric's index whose rows the store holds — moves and reports nothing.
func (a *AccessControl) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	moved, err := a.dropFabric(ctx, fabricIndex)
	if len(moved) > 0 {
		a.changes.NotifyUnstated(ctx, contract.OriginUnknown, moved...)
	}
	return err
}

// dropFabric is MatterDropFabric under writeMu; moved names the attributes
// that shrank, reported once the lock is released.
func (a *AccessControl) dropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (moved []datatype.AttributeID, err error) {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	a.mu.Lock()
	f := a.fabric(fabricIndex)
	aclHad := f.aclHeld
	a.aclDropEpoch[fabricIndex]++
	// A change of the fabric whose auxiliary synchronisation failed goes
	// with the fabric: an event of a later fabric at the index must not
	// name its administrator. So does one an open batch recorded (#619).
	f.aux.deferred, f.aux.owed = nil, nil
	// Its auxiliary entries leave the attribute here: the synchronisation
	// that would report them gone may be deferred or fail, and the next
	// fabric at the index would be compared with them.
	auxHad := len(f.aux.applied) > 0
	f.aux.applied = nil
	a.mu.Unlock()
	if aclHad {
		// The store is asked under writeMu, as a write asks it; a list that
		// fails keeps the mark, so a later drop asks again.
		if rows, lerr := a.store.ListACL(ctx, fabricIndex); lerr == nil && len(rows) == 0 {
			a.markACLHeld(fabricIndex, false)
			moved = append(moved, acldef.AttrAcl)
		}
	}
	// A setting that could not be read at construction is not in memory
	// but may still be stored: it is cleared as well, or the next
	// construction loads the dropped fabric's Extension again. Only an
	// entry memory held moves the DataVersion.
	a.mu.Lock()
	was := *f
	f.extension, f.extLoadErr = nil, nil
	a.mu.Unlock()
	if len(was.extension) > 0 {
		moved = append(moved, acldef.AttrExtension)
	}
	if auxHad {
		moved = append(moved, acldef.AttrAuxiliaryAcl)
	}
	if len(moved) > 0 {
		a.dataVersion.Bump()
	}
	if len(was.extension) == 0 && was.extLoadErr == nil && !was.extOwedClear {
		return moved, nil
	}
	err = a.persistExtension(ctx, fabricIndex, nil)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err == nil:
		f.extOwedClear = false
		return moved, nil
	case was.extLoadErr != nil:
		// The setting is still stored and still unread: keep the record,
		// so a later drop clears it again.
		f.extLoadErr = was.extLoadErr
	default:
		// Memory no longer names the fabric, the setting still does: the
		// clear is owed.
		f.extOwedClear = true
	}
	return moved, fmt.Errorf("core: AccessControl: clear the Extension of fabric %d: %w", fabricIndex, err)
}

// settleOwedClear retries the owed clear of fabric's stored Extension, if
// one is owed; the error is the clear's. Caller holds writeMu.
func (a *AccessControl) settleOwedClear(ctx context.Context, fabric datatype.FabricIndex) error {
	if !a.heldOf(fabric).extOwedClear {
		return nil
	}
	if err := a.persistExtension(ctx, fabric, nil); err != nil {
		return fmt.Errorf("core: AccessControl: the owed clear of fabric %d's Extension: %w", fabric, err)
	}
	a.mu.Lock()
	a.fabric(fabric).extOwedClear = false
	a.mu.Unlock()
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// with an Extension entry, which [AccessControl] restores from every
// stored setting at construction.
func (a *AccessControl) MatterHeldFabrics() []datatype.FabricIndex {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.extendedLocked()
}

// extendedLocked are the fabrics with an Extension entry, in index order.
// The caller holds mu.
func (a *AccessControl) extendedLocked() []datatype.FabricIndex {
	out := []datatype.FabricIndex{}
	for index, f := range a.fabrics {
		if len(f.extension) > 0 {
			out = append(out, index)
		}
	}
	slices.Sort(out)
	return out
}

// readPlain is MatterRead's read with no request behind it: Acl and
// Extension carry every fabric's entries whole, as a local read is
// served.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (a *AccessControl) readPlain(attrID datatype.AttributeID) (any, bool) {
	a.settleOwedAuxiliary(context.Background())
	return a.readSettled(attrID)
}

// readSettled is MatterRead after the owed synchronisation was settled:
// a read settles once, so readScoped, which settled already,
// serves its non-list attributes here (#621).
func (a *AccessControl) readSettled(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case acldef.AttrAcl, acldef.AttrExtension:
		// A read without an IM request behind it is a local one and
		// sees every fabric's entries whole (localListRead).
		return a.localListRead(context.Background(), attrID)
	case acldef.AttrSubjectsPerAccessControlEntry:
		return a.subjectsPerEntry(), true
	case acldef.AttrTargetsPerAccessControlEntry:
		return a.targetsPerEntry(), true
	case acldef.AttrAccessControlEntriesPerFabric:
		return a.entriesPerFabric(), true
	case spec.AttrFeatureMap:
		// FeatureMap = EXTS (Extension, bit 0). chip's MTRBaseClusters.h
		// declares MTRAccessControlFeatureExtension = 0x1 (iOS 18.4)
		// and matter.js's `AccessControlServer.with("Extension")` sets
		// the feature flag whenever the Extension list attribute is
		// served. We serve Extension (`acldef.AttrExtension`
		// returns an empty list above) → advertise the feature.
		// The Extension attribute is there only with the feature, so a served
		// list with FeatureMap = 0 would contradict the model.
		return a.featureMap(), true
	case spec.AttrClusterRevision:
		return acldef.Definition(a.profile).Revision, true
	case acldef.AttrAuxiliaryAcl:
		// A read without an IM request behind it is a local one and
		// sees every entry whole.
		return a.auxiliaryACLOfNode(context.Background())
	}
	return nil, false
}

// readScoped is MatterRead's read by its reader.
// AccessControl.ACL is a fabric-scoped attribute per Matter §9.10.6.3
// — every entry carries a FabricIndex and the wire must return only
// entries for the requesting fabric when FabricFiltered=true. A controller that
// reads the list without its own entries does not see the privilege it holds.
//
// A non-fabric-filtered read returns every fabric's entries whole (see
// unfilteredFabrics); the dispatcher withholds another fabric's
// fabric-sensitive fields from the request, as it scopes every
// fabric-scoped attribute of the model.
//
// A request from a session with no fabric yet — PASE before AddNOC,
// FabricIndex 0 — owns no entry: its fabric-filtered read is empty.
// A read by the node itself ([contract.InternalSubject] on ctx) is a
// local one: every fabric's entries, whole (localListRead); a read
// without a subject is read as a request. The two are not allowed to
// stand for one another, because the local read sees what a session
// without a fabric may not.
//
// Mirrors matter.js packages/node/src/behaviors/access-control/
// AccessControlServer.ts: every read of `acl` and `extension` consults
// the FabricFilter from the IM context. The non-fabric-scoped attributes
// (SubjectsPerAccessControlEntry, TargetsPerAccessControlEntry,
// AccessControlEntriesPerFabric, FeatureMap, ClusterRevision) fall
// through to MatterRead.
//
// The read settles an owed auxiliary synchronisation once, before it
// serves any attribute: the fall-through serves MatterRead's attributes
// without settling a second time.
func (a *AccessControl) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	a.settleOwedAuxiliary(ctx)
	if attrID == acldef.AttrAuxiliaryAcl {
		return a.auxiliaryACLFor(ctx, contract.SubjectOf(ctx))
	}
	if attrID != acldef.AttrAcl && attrID != acldef.AttrExtension {
		return a.readSettled(attrID) //nolint:contextcheck // MatterRead's body: the unfiltered cluster-interface read takes no ctx by the Matter cluster-server contract
	}
	subject := contract.SubjectOf(ctx)
	fabricIndex, filtered, request := subject.FabricView()
	if !request {
		// No Interaction Model request behind the read: a local caller.
		return a.localListRead(ctx, attrID)
	}
	var fabrics []datatype.FabricIndex
	switch {
	case filtered && fabricIndex == 0:
		// A session without a fabric owns no entry.
	case filtered:
		fabrics = []datatype.FabricIndex{fabricIndex}
	default:
		var err error
		if fabrics, err = a.unfilteredFabrics(ctx, fabricIndex); err != nil {
			return nil, false
		}
	}
	return a.listRead(ctx, attrID, fabrics)
}

// MatterRead implements [contract.ClusterServer]: the read of
// [AccessControl.readScoped] for a reader its value depends on, and
// [AccessControl.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (a *AccessControl) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := a.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, a.profile, a.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return a.readPlain(attrID)
}

// localListRead is the Acl or Extension read of a local actor — a read
// with no Interaction Model request behind it (the node facade's
// ReadAttribute, a host's MatterRead): every fabric's entries, each
// whole. Mirrors matter.js
// packages/protocol/src/action/server/AccessControl.ts:250-253 and
// :342-345 at 2fc8945be (mayRead grants a local actor every attribute and
// every fabric-sensitive field before any fabric check) and
// packages/node/src/behavior/state/managed/values/ListManager.ts:615-625
// (createProxy filters a fabric-scoped list only for a remote actor).
func (a *AccessControl) localListRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	fabrics, err := a.unfilteredFabrics(ctx, 0)
	if err != nil {
		return nil, false
	}
	return a.listRead(ctx, attrID, fabrics)
}

// listRead lists the Acl or Extension entries of fabrics in their order,
// each whole.
func (a *AccessControl) listRead(ctx context.Context, attrID datatype.AttributeID, fabrics []datatype.FabricIndex) (any, bool) {
	if attrID == acldef.AttrExtension {
		out := make([]acldef.AccessControlExtensionStruct, 0, len(fabrics)) // one a fabric at most
		for _, fabric := range fabrics {
			out = append(out, a.heldOf(fabric).extension...)
		}
		return out, true
	}
	out := []acldef.AccessControlEntryStruct{}
	for _, fabric := range fabrics {
		entries, err := a.listACLMarking(ctx, fabric)
		if err != nil {
			return nil, false
		}
		for _, e := range entries {
			out = append(out, aclEntryStruct(e))
		}
	}
	return out, true
}

// listACLMarking is a read's list of fabric's Acl rows, which marks the
// fabric held when they are not empty (aclHeld). It takes no writeMu, so a
// read never waits for a write's store; the mark is ordered against a drop by the fabric's drop epoch:
// noted before the list, the mark is set only if no drop ran meanwhile. A read that saw the rows of a
// fabric removed meanwhile does not mark it again after its drop cleared the mark.
func (a *AccessControl) listACLMarking(ctx context.Context, fabric datatype.FabricIndex) ([]store.ACLEntry, error) {
	a.mu.RLock()
	epoch := a.aclDropEpoch[fabric]
	a.mu.RUnlock()
	entries, err := a.store.ListACL(ctx, fabric)
	if err == nil && len(entries) > 0 {
		a.mu.Lock()
		if a.aclDropEpoch[fabric] == epoch {
			a.fabric(fabric).aclHeld = true
		}
		a.mu.Unlock()
	}
	return entries, err
}

// unfilteredFabrics lists the fabrics a non-fabric-filtered read of Acl or
// Extension covers: every fabric the store knows, in index order, the
// accessing one included. Acl and Extension are fabric-scoped ("F") but
// not fabric-sensitive lists, so matter.js ListManager createProxy filters
// them only for `session.fabricFiltered` — an unfiltered read sees every
// fabric's entries — whose fabric-sensitive fields ("S") the dispatcher
// withholds from a session whose fabric does not own the entry. A session
// without a fabric (accessing 0) adds none of its own.
func (a *AccessControl) unfilteredFabrics(ctx context.Context, accessing datatype.FabricIndex) ([]datatype.FabricIndex, error) {
	recs, err := a.store.ListFabrics(ctx)
	if err != nil {
		return nil, fmt.Errorf("core: AccessControl: list fabrics: %w", err)
	}
	out := make([]datatype.FabricIndex, 0, len(recs)+1)
	for i := range recs {
		r := &recs[i]
		out = append(out, r.FabricIndex)
	}
	a.mu.RLock()
	out = append(out, a.extendedLocked()...)
	a.mu.RUnlock()
	if accessing != 0 {
		out = append(out, accessing)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// fabricGone refuses a write of attr for a fabric the store no longer
// holds — one removed while the write was on its way, whose removal's
// clear has already run: without the check the write would store under a
// removed index. A pending row counts as held. A listing that fails
// refuses the write with FAILURE, as [fabricListed] does (fail closed):
// the Extension's setting has no tie to the fabric row that would refuse
// it instead. writeMu is held, as by MatterDropFabric.
func (a *AccessControl) fabricGone(ctx context.Context, fabric datatype.FabricIndex, attr string) error {
	listed, err := fabricListed(ctx, a.store, fabric)
	if err != nil {
		// A security-path server's refusal because its store failed is
		// FAILURE, whatever the store's error carries: storeFailure keeps
		// it for errors.Is and from the wire.
		return spec.Errorf(contract.StatusFailure, "core: AccessControl: %s write for fabric %d: list fabrics: %w", attr, fabric, storeFailure(err))
	}
	if listed {
		return nil
	}
	return spec.Errorf(contract.StatusUnsupportedAccess, "core: AccessControl: %s write for fabric %d, which no longer exists", attr, fabric)
}

// writeFabric is the accessing fabric of a request's write to the
// fabric-scoped ACL or Extension list, stamped by bridge/receive.go from the
// inbound session. A write without one — a PASE session before AddNOC, or a
// ctx nobody stated a subject on — is refused with UnsupportedAccess, and the
// entries' own FabricIndex is never consulted for it. Mirrors chip
// src/app/WriteHandler.cpp:804-810 at 043d5633 (UNSUPPORTED_ACCESS for a
// fabric-scoped list without an accessing fabric, Core §8.7.3.2) and matter.js
// packages/protocol/src/action/server/AccessControl.ts:363-365
// (authorizeWrite: "Permission denied: No accessing fabric",
// Status.UnsupportedAccess). A write by the node itself, which :359-361 of
// authorizeWrite lets through, does not come here ([AccessControl.writeLocal]).
func (a *AccessControl) writeFabric(ctx context.Context, attr string) (datatype.FabricIndex, error) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return 0, spec.Errorf(contract.StatusUnsupportedAccess, "core: AccessControl: %s", attr+" is fabric-scoped; the write has no accessing fabric")
	}
	return fabric, nil
}

// MatterWrite handles writes to the cluster's writable attributes: ACL
// (0x0000) and Extension (0x0001), each a fabric-scoped list the write
// replaces for the accessing fabric (writeFabric), or as a whole when the
// node itself writes it, on a ctx with [contract.InternalSubject]
// (writeLocal); any other attribute is refused. Observed with Apple Home (docs/matter-ecosystem-observations.md):
// it writes the ACL after CommissioningComplete to add its HomePod / Apple TV
// controllers as Administer subjects; without a working write path the write
// timed out after 10 s and the fabric was removed with RemoveFabric. An
// Extension write is held to matter.js's checks — at most one entry for the
// fabric, its Data a well-formed TLV list (AccessControlServer.ts:343-361,
// :414-432 at 2fc8945be) — and to the model's 128 bytes of Data
// (access-control.element.ts:206).
//
// A write by the node itself takes the list as the node reads it, the
// entries of every fabric, and replaces each fabric's part by the entries
// under its FabricIndex; a fabric the list does not name loses its entries.
// Each entry meets the checks a controller's entry meets, but the number of
// ACL entries per fabric is not held against the node. Every fabric's part is
// checked before the first is stored, and a store that fails leaves every
// fabric what it held, unless it refuses the former list of one too: that
// fabric keeps the written list, and the error names it. An entry of a fabric
// the store no longer lists is refused; a read has the Extension of such a
// fabric until [AccessControl.MatterDropFabric] ran, so a list read in between
// is refused when it is written back. A write by the node emits no event, and
// [AccessControl.OnAttributeChange] reports it. A host that reads the list,
// changes it and writes it back undoes what a controller, or the AddNOC of
// a new fabric, wrote in between; to add an entry, [AccessControl.EnsureEntry]
// reads and stores in one step.
//
// It names the written attribute when it stored a list —
// the accessing fabric's ACL or Extension list differed from the one it
// held, or any fabric's for the node. A list equal to the held one is not stored, fires no change event
// and leaves the server's own version (matter.js Datasource.ts:1672-1673,
// :1692-1708 at 2fc8945be); the read, the comparison and the store hold
// writeMu, so a concurrent write is never undone under an unchanged verdict.
func (a *AccessControl) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	local := contract.SubjectOf(ctx).IsInternal()
	switch {
	case attrID == acldef.AttrAcl && local:
		return a.writeLocalACL(ctx, value)
	case attrID == acldef.AttrAcl:
		return a.writeACL(ctx, value)
	case attrID == acldef.AttrExtension && local:
		return a.writeLocalExtension(ctx, value)
	case attrID == acldef.AttrExtension:
		return a.writeExtension(ctx, value)
	}
	return nil, spec.Errorf(contract.StatusUnsupportedWrite, "core: AccessControl attribute 0x%04X is read-only", attrID)
}

// writeACL is a request's ACL (0x0000) write, in four steps: the written list is
// validated ([AccessControl.validateACLEntries]), staged under the
// accessing fabric ([stageACL]), committed to the store under writeMu
// ([AccessControl.commitACL]) and announced ([AccessControl.queueACLEvents]).
func (a *AccessControl) writeACL(ctx context.Context, value any) ([]datatype.AttributeID, error) {
	fabric, err := a.writeFabric(ctx, "ACL")
	if err != nil {
		return nil, err
	}
	entries, err := writtenACL(value)
	if err != nil {
		return nil, err
	}
	if err := a.validateACLEntries(entries); err != nil {
		return nil, err
	}
	out := stageACL(entries, fabric)
	// The read of the held list, the comparison and the store are one
	// step under writeMu: a write that answers unchanged has stored
	// nothing, so it cannot undo a change another write made.
	changed, err := a.stored(func(st *cluster.Storing) (bool, error) {
		oldEntries, changed, err := a.commitACL(ctx, fabric, out)
		if changed {
			a.queueACLEvents(ctx, st, fabric, oldEntries, out)
		}
		return changed, err
	})
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{acldef.AttrAcl}, nil
}

// writtenACL is the list an ACL write brings, each entry as the store keeps
// it, under the FabricIndex it carries.
func writtenACL(value any) ([]store.ACLEntry, error) {
	written, ok := value.([]acldef.AccessControlEntryStruct)
	if !ok {
		return nil, fmt.Errorf("%w: ACL write: value type %T not []acldef.AccessControlEntryStruct", errAccessControlInvalidValue, value)
	}
	// An auxiliary entry is synthesised, never written. Mirrors
	// matter.js AccessControlServer #validateAccessControlListChanges
	// (AccessControlServer.ts:149-152 at 2fc8945be). No status is laid
	// down for it. FAILURE is also what connectedhomeip comes to at 043d5633:
	// it hands the field to the entry's SetAuxiliaryType (AclStorage.cpp:284-289),
	// which its delegates do not implement (src/access/AccessControl.h:98).
	for i, e := range written {
		if e.AuxiliaryType != nil {
			return nil, spec.Errorf(contract.StatusFailure, "core: AccessControl: ACL[%d] must not include AuxiliaryType", i)
		}
	}
	// The checks read each written entry as the store keeps it
	// (aclRecord): a null or an empty subject or target list is nil —
	// both match every subject or target — and a target's null field a
	// nil pointer.
	entries := make([]store.ACLEntry, len(written))
	for i, e := range written {
		entries[i] = aclRecord(e)
	}
	return entries, nil
}

// validateACLEntries is the ACL write's validation of the written entries.
func (a *AccessControl) validateACLEntries(entries []store.ACLEntry) error {
	// Validation — Mirrors chip src/access/AccessControl.cpp:681-763 at 043d5633
	// Entry::IsValid() and matter.js packages/node/src/behaviors/
	// access-control/AccessControlServer.ts:165-265. Rules:
	//   1. AccessControlEntriesPerFabric (≤ 4 entries on this fabric).
	//   2. SubjectsPerAccessControlEntry (≤ 4 subjects per entry).
	//   3. TargetsPerAccessControlEntry (≤ 4 targets per entry).
	//   4. AuthMode != PASE on every entry — PASE auth is only valid
	//      during commissioning, never in the persisted ACL.
	//   5. Group-AuthMode entries must NOT carry Administer privilege.
	//   6. CASE-AuthMode: each non-zero subject must be a valid CASE
	//      NodeID (operational range) or CASE Auth Tag.
	//      Mirrors chip AccessControl.cpp:736 at 043d5633 IsValidCaseNodeId check.
	//   7. Group-AuthMode: each subject must be a group id
	//      (0x0001 .. 0xFFFF). Mirrors chip AccessControl.cpp:736 at
	//      043d5633, where IsValidGroupNodeId checks the id chip wraps
	//      into a group node id.
	//   8. Target ClusterId must be ≤ 0xFFFF_FFFF (Matter §7.19.2.30).
	//      Mirrors chip AccessControl.cpp:747 at 043d5633 IsValidClusterId.
	//   9. Target EndpointId must be ≤ 0xFFFE (0xFFFF is wildcard/invalid).
	//      Mirrors chip AccessControl.cpp:748 at 043d5633 IsValidEndpointId.
	//  10. Target DeviceTypeId must be ≤ 0xFFFF_FFFF.
	//      Mirrors chip AccessControl.cpp:749 at 043d5633 IsValidDeviceTypeId.
	//  11. DeviceType and Endpoint on the same Target are mutually exclusive.
	//  12. At least one of (Cluster, Endpoint, DeviceType) must be set on each Target.
	// Limit failures → ResourceExhausted; semantic failures →
	// ConstraintError (both typed, spec.Errorf).
	// Every entry in the list is persisted under the writer's fabric
	// (the stamp below), so every entry counts against the writer's
	// per-fabric limit — the FabricIndex a client puts on the wire is
	// raw input, not a scope. matter.js reaches the same count through
	// its fabric-scoped write machinery, which has already stamped the
	// accessing fabric before AccessControlServer.ts:178-181 at 2fc8945be
	// filters on it; counting the client's own value here instead would
	// let a list of entries tagged with a foreign index pass the limit and
	// then be stored, all of them, on the writer's fabric.
	if fabricACLs := len(entries); fabricACLs > int(a.entriesPerFabric()) {
		return spec.Errorf(contract.StatusResourceExhausted, "core: AccessControl.ACL write: resource exhausted: AccessControlEntriesPerFabric=%d > limit=%d", fabricACLs, a.entriesPerFabric())
	}
	for i, e := range entries {
		if err := a.validateACLEntry(i, e); err != nil {
			return err
		}
	}
	return nil
}

// validateACLEntry validates the written entry i.
func (a *AccessControl) validateACLEntry(i int, e store.ACLEntry) error {
	if len(e.Subjects) > int(a.subjectsPerEntry()) {
		return spec.Errorf(contract.StatusResourceExhausted, "core: AccessControl.ACL[%d] write: resource exhausted: SubjectsPerAccessControlEntry=%d > limit=%d", i, len(e.Subjects), a.subjectsPerEntry())
	}
	if len(e.Targets) > int(a.targetsPerEntry()) {
		return spec.Errorf(contract.StatusResourceExhausted, "core: AccessControl.ACL[%d] write: resource exhausted: TargetsPerAccessControlEntry=%d > limit=%d", i, len(e.Targets), a.targetsPerEntry())
	}
	// Enum validity: reject out-of-range Privilege / AuthMode values
	// before the semantic checks below. matter.js enforces these via
	// schema supervision (AccessControlEntryPrivilegeEnum 1..5,
	// AuthModeEnum 1..3); an unchecked write would persist e.g.
	// Privilege=7 / AuthMode=9. Mirrors chip AccessControl.cpp
	// Entry::IsValid() privilege/authMode guards.
	if !e.Privilege.IsValid() {
		return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d] write: constraint error: Privilege=%d not in 1..5 (View..Administer)", i, e.Privilege)
	}
	if !e.AuthMode.IsEntry() {
		return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d] write: constraint error: AuthMode=%d not in 1..3 (PASE/CASE/Group)", i, e.AuthMode)
	}
	if e.AuthMode == datatype.AuthModePASE {
		return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d] write: constraint error: AuthMode=PASE is forbidden in ACL", i)
	}
	if e.AuthMode == datatype.AuthModeGroup && e.Privilege == datatype.PrivilegeAdminister {
		return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d] write: constraint error: Group authmode + Administer privilege rejected", i)
	}
	if err := validateACLSubjects(i, e); err != nil {
		return err
	}
	return validateACLTargets(i, e)
}

// validateACLSubjects validates the subjects of the written entry i.
func validateACLSubjects(i int, e store.ACLEntry) error {
	// Subject range validation per AuthMode.
	// Mirrors chip src/access/AccessControl.cpp:736 at 043d5633 IsValidCaseNodeId /
	// IsValidGroupNodeId per-subject checks inside Entry::IsValid().
	for j, subj := range e.Subjects {
		if subj == 0 {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Subjects[%d] write: constraint error: subject 0 is the undefined node ID", i, j)
		}
		if e.AuthMode == datatype.AuthModeCASE {
			// CASE subjects: operational node ID or CASE Auth Tag (CAT).
			if !aclIsValidCASESubject(subj) {
				return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Subjects[%d] write: constraint error: CASE subject 0x%016X is not a valid operational node ID or CASE auth tag", i, j, subj)
			}
		}
		if e.AuthMode == datatype.AuthModeGroup {
			// Group subjects: a Group ID, 0x0001 .. 0xFFFF.
			if !aclIsValidGroupSubject(subj) {
				return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Subjects[%d] write: constraint error: Group subject 0x%016X is not a group id", i, j, subj)
			}
		}
	}
	return nil
}

// validateACLTargets validates the targets of the written entry i.
func validateACLTargets(i int, e store.ACLEntry) error {
	// Target validation: matter.js requires DeviceType and
	// Endpoint mutually exclusive, and at least one of
	// (Cluster, Endpoint, DeviceType) must be present.
	// Additionally validate cluster/endpoint/device-type ID ranges.
	for j, t := range e.Targets {
		if t.DeviceType != nil && t.Endpoint != nil {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Targets[%d] write: constraint error: DeviceType and Endpoint mutually exclusive", i, j)
		}
		if t.Cluster == nil && t.Endpoint == nil && t.DeviceType == nil {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Targets[%d] write: constraint error: at least one of Cluster/Endpoint/DeviceType must be set", i, j)
		}
		// Cluster / Endpoint / DeviceType ID validity, in the same
		// order matter.js checks them. Mirrors matter.js
		// packages/node/src/behaviors/access-control/AccessControlServer.ts:254-265 at 2fc8945be
		// (ClusterId.isValid / EndpointNumber.isValid / DeviceTypeId.isValid,
		// each throwing ConstraintError). Cross-check chip
		// AccessControl.cpp:747-749 at 043d5633 IsValidClusterId / IsValidEndpointId /
		// IsValidDeviceTypeId guards in Entry::IsValid().
		if t.Cluster != nil && !aclIsValidClusterID(*t.Cluster) {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Targets[%d] write: constraint error: Cluster 0x%08X is not a valid ClusterId", i, j, *t.Cluster)
		}
		// EndpointNumber.isValid rejects 0xFFFF (the reserved wildcard);
		// a uint16 endpoint cannot exceed that, so 0xFFFF is the only
		// invalid value.
		if t.Endpoint != nil && *t.Endpoint == 0xFFFF {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Targets[%d] write: constraint error: EndpointId 0xFFFF is reserved", i, j)
		}
		if t.DeviceType != nil && !aclIsValidDeviceTypeID(*t.DeviceType) {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.ACL[%d].Targets[%d] write: constraint error: DeviceType 0x%08X is not a valid DeviceTypeId", i, j, *t.DeviceType)
		}
	}
	return nil
}

// stageACL is the list the ACL write stores: every entry under the
// accessing fabric, at its position in the written list.
func stageACL(entries []store.ACLEntry, fabric datatype.FabricIndex) []store.ACLEntry {
	// Per spec §9.10.5 every ACL entry is fabric-scoped — we must
	// stamp the caller's fabric on every entry before persisting.
	// The position has 16 bits: a request's list ends at
	// accessControlEntriesPerFabricLimit, and the node's own, which has no
	// limit, comes from its host's code and is far below.
	out := make([]store.ACLEntry, 0, len(entries))
	for i, e := range entries {
		rec := e
		rec.FabricIndex = fabric
		rec.Position = uint16(i) //nolint:gosec // see above: no list reaches 65536 entries for a fabric
		out = append(out, rec)
	}
	return out
}

// commitACL stores out as the fabric's ACL unless it equals the held
// list; changed reports a store, oldEntries the list read before it. The
// caller holds writeMu.
func (a *AccessControl) commitACL(ctx context.Context, fabric datatype.FabricIndex, out []store.ACLEntry) (oldEntries []store.ACLEntry, changed bool, err error) {
	if err := a.fabricGone(ctx, fabric, "Acl"); err != nil {
		return nil, false, err
	}
	// Snapshot old ACL before the replace so we can classify the
	// change type for the spec-mandated AccessControlEntryChanged event
	// (§9.10.9.1). We read before write; a store error here is
	// non-fatal for the write itself — we fall back to ChangeType=Changed
	// if the snapshot fails.
	oldEntries, listErr := a.store.ListACL(ctx, fabric)
	// A write of the list the fabric holds changes nothing: it is not
	// stored, advances no version and fires no event, as matter.js
	// notes no change and queues no $Changed for an equal value
	// (Datasource.ts:1692-1708 at 2fc8945be, #noteIfChanged). Without
	// the old list the write is stored and counts as a change.
	if listErr == nil && slices.EqualFunc(oldEntries, out, sameACLGrant) {
		return nil, false, nil
	}

	if err := a.store.ReplaceACL(ctx, fabric, out); err != nil {
		// FAILURE whatever the store's error carries: chip maps only INVALID_ARGUMENT / NOT_FOUND (ConstraintError) and NO_MEMORY
		// (ResourceExhausted) on this write and returns every other error unchanged
		// (src/app/clusters/access-control-server/access-control-cluster.cpp:376-401 at 043d5633, applied in WriteAttribute
		// access-control-cluster.cpp:529-535), and an error that is no IM status is FAILURE
		// (src/protocols/interaction_model/StatusCode.cpp:41-63).
		return nil, false, spec.Errorf(contract.StatusFailure, "core: AccessControl.ACL write: %w", storeFailure(err))
	}
	a.markACLHeld(fabric, len(out) > 0)
	// Bump DataVersion after a successful mutation so DataVersionFilter
	// evaluation correctly detects the cluster changed. Must happen
	// AFTER the store write succeeds per DataVersionTracker contract.
	a.dataVersion.Bump()
	return oldEntries, true, nil
}

// queueACLEvents queues the AccessControlEntryChanged events of a stored
// ACL write in the write's hold st.
func (a *AccessControl) queueACLEvents(ctx context.Context, st *cluster.Storing, fabric datatype.FabricIndex, oldEntries, out []store.ACLEntry) {
	// Emit AccessControlEntryChanged per Matter §9.10.9.1, one event per
	// entry of the writing fabric, the way matter.js
	// AccessControlServer.ts #handleAccessControlListChange does: each
	// position of the new list is Added (no old entry there) or Changed,
	// carrying the new entry; old entries past the new list's end are
	// Removed, last first, carrying the old entry. AdminNodeID /
	// AdminPasscodeID name the actor (#adminDataFromSession).
	// TC-ACL-2.5 / 2.6 / 2.9 read the events back.
	a.mu.RLock()
	emitter := a.emitter
	endpoint := a.endpoint
	a.mu.RUnlock()
	// matter.js reports an ACL change on acl$Changed, which a write of
	// the list it already holds does not fire — the replace-with-empty
	// a chunked list write opens with included (TC-ACL-2.5); that write
	// returned in commitACL. A list the store could not read is compared as
	// empty.
	if emitter != nil {
		nodeID, passcodeID := aclAdminFromContext(ctx)
		emit := func(changeType acldef.ChangeTypeEnum, latest store.ACLEntry) {
			ev := acldef.AccessControlEntryChangedEvent{
				AdminNodeId:     nodeID,
				AdminPasscodeId: passcodeID,
				ChangeType:      changeType,
				LatestValue:     spec.ValueOf(aclEntryStruct(latest)),
				FabricIndex:     fabric,
			}
			a.queueEvent(ctx, st, emitter, endpoint, acldef.EventAccessControlEntryChanged, ev)
		}
		i := 0
		if im.IsListAppendWrite(ctx) && len(out) > len(oldEntries) {
			// A list append (ListIndex=null) adds the trailing entry and
			// touches none before it: only that one is reported, as
			// chip's AccessControl list append (CreateEntry → Added)
			// reports it — a chunked ACL write (REPLACE-ALL then
			// appends) yields Removed for the replaced entries and
			// Added per appended one (TC-ACL-2.6). matter.js receives
			// the whole list and reports every position
			// (BD-Matter-ACLAppendEvents).
			i = len(oldEntries)
		}
		for ; i < len(out); i++ {
			changeType := acldef.ChangeTypeChanged
			if i >= len(oldEntries) {
				changeType = acldef.ChangeTypeAdded
			}
			emit(changeType, out[i])
		}
		for j := len(oldEntries) - 1; j >= i; j-- {
			emit(acldef.ChangeTypeRemoved, oldEntries[j])
		}
	}
}

// stored runs commit, a write's comparison and store, under writeMu, in the hold
// that queues the events of the write, and tells them once the lock is released,
// unless another goroutine is telling, which then tells them too. The write does not
// wait for that one: for a peer's request the dispatcher does, for a bounded time
// ([AccessControl.SettleChanges]), so a hook that blocks delays the answer to a write
// and withholds none. After that time the answer may leave before the event of who
// changed the list. The events share their queue with the server's changes, so a
// listener of [AccessControl.OnAttributeChange] that blocks withholds them as well.
func (a *AccessControl) stored(commit func(st *cluster.Storing) (changed bool, err error)) (changed bool, err error) {
	st := a.changes.Lock(&a.writeMu)
	defer st.Unlock()
	return commit(st)
}

// queueEvent queues ev for emitter in the hold of its write.
func (a *AccessControl) queueEvent(ctx context.Context, st *cluster.Storing, emitter contract.EventEmitter, endpoint datatype.EndpointNumber, id datatype.EventID, ev contract.FabricEvent) {
	st.Then(func() {
		emitter.MatterEmitEvent(ctx, endpoint, acldef.ClusterID, id, ev, contract.EventPriorityInfo)
	})
}

// writeExtension is a request's Extension (0x0001) write, in the ACL write's four
// steps: validation ([validateExtensionEntries]), staging under the
// accessing fabric ([stageExtension]), the commit under writeMu
// ([AccessControl.commitExtension]) and the event
// ([AccessControl.queueExtensionEvent]).
func (a *AccessControl) writeExtension(ctx context.Context, value any) ([]datatype.AttributeID, error) {
	// Extension (0x0001) write path: replace the per-fabric extension
	// list. The list carries vendor-opaque octstrings (max 128 bytes
	// each) that some controllers attach to ACL fabrics.
	// Mirrors matter.js AccessControlServer.ts in-memory extension state.
	entries, ok := value.([]acldef.AccessControlExtensionStruct)
	if !ok {
		return nil, fmt.Errorf("%w: Extension write: value type %T not []acldef.AccessControlExtensionStruct", errAccessControlInvalidValue, value)
	}
	fabric, err := a.writeFabric(ctx, "Extension")
	if err != nil {
		return nil, err
	}
	if err := validateExtensionEntries(entries); err != nil {
		return nil, err
	}
	stamped := stageExtension(entries, fabric)
	// The read of the held entries, the comparison and the store are
	// one step under writeMu, as for the ACL in commitACL: entries equal to the
	// held ones are neither persisted nor stored, advance no version
	// and fire no event (Datasource.ts:1692-1708 at 2fc8945be).
	changed, err := a.stored(func(st *cluster.Storing) (bool, error) {
		c, changed, err := a.commitExtension(ctx, fabric, stamped)
		if changed {
			a.queueExtensionEvent(ctx, st, fabric, c, stamped)
		}
		return changed, err
	})
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{acldef.AttrExtension}, nil
}

// validateExtensionEntries is the Extension write's validation of the
// entries written for one fabric.
func validateExtensionEntries(entries []acldef.AccessControlExtensionStruct) error {
	// entries are one fabric's: every entry a request's write stores is
	// re-stamped to the writer's own fabric, and the node's list is
	// validated fabric by fabric. Mirrors matter.js
	// AccessControlServer.ts:343-361 at 2fc8945be
	// (#validateAccessControlExtensionChanges): a fabric may hold at
	// most one AccessControlExtensionStruct.
	if len(entries) > 1 {
		return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.Extension write: constraint error: a fabric may hold at most one entry, got %d", len(entries))
	}
	for i, e := range entries {
		if len(e.Data) > 128 {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.Extension[%d] write: constraint error: Data length %d exceeds max 128", i, len(e.Data))
		}
		// Data must itself decode as a well-formed TLV List — mirrors
		// matter.js AccessControlServer.ts:414-432 at 2fc8945be
		// (extensionEntryValidator's default implementation). A blob
		// that fails this is rejected rather than stored, so a
		// garbage write cannot wedge a later fabric-scoped read.
		if err := validateAccessControlExtensionData(e.Data); err != nil {
			return spec.Errorf(contract.StatusConstraintError, "core: AccessControl.Extension[%d] write: constraint error: %w", i, err)
		}
	}
	return nil
}

// stageExtension is the list the Extension write stores: copies of the
// written entries under the accessing fabric.
func stageExtension(entries []acldef.AccessControlExtensionStruct, fabric datatype.FabricIndex) []acldef.AccessControlExtensionStruct {
	stamped := make([]acldef.AccessControlExtensionStruct, len(entries))
	for i, e := range entries {
		stamped[i] = acldef.AccessControlExtensionStruct{
			Data:        append([]byte(nil), e.Data...),
			FabricIndex: fabric,
		}
	}
	return stamped
}

// extensionCommit is what a stored Extension write hands its event: the
// entries held before it and the emitter and endpoint read with the store.
type extensionCommit struct {
	oldExtensions []acldef.AccessControlExtensionStruct
	emitter       contract.EventEmitter
	endpoint      datatype.EndpointNumber
}

// commitExtension stores stamped as the fabric's Extension unless it
// equals the held entries; changed reports a store. The caller holds
// writeMu.
func (a *AccessControl) commitExtension(ctx context.Context, fabric datatype.FabricIndex, stamped []acldef.AccessControlExtensionStruct) (c extensionCommit, changed bool, err error) {
	if err := a.fabricGone(ctx, fabric, "Extension"); err != nil {
		return c, false, err
	}
	oldExtensions, err := a.heldExtension(ctx, fabric)
	if err != nil {
		// FAILURE is the write's status, whatever the store's
		// error carries: storeFailure keeps a host status in it
		// from the wire on this security path.
		return c, false, spec.Errorf(contract.StatusFailure, "core: AccessControl.Extension write: fabric %d: %w", fabric, storeFailure(err))
	}
	if slices.EqualFunc(oldExtensions, stamped, sameExtension) {
		return c, false, nil
	}
	if err := a.persistExtension(ctx, fabric, stamped); err != nil {
		// FAILURE, as for the ACL write (chip access-control-cluster.cpp:376-401).
		return c, false, spec.Errorf(contract.StatusFailure, "core: AccessControl.Extension write: persist: %w", storeFailure(err))
	}
	a.mu.Lock()
	a.fabric(fabric).extension = stamped
	emitter := a.emitter
	endpoint := a.endpoint
	a.mu.Unlock()
	a.dataVersion.Bump()
	return extensionCommit{oldExtensions: oldExtensions, emitter: emitter, endpoint: endpoint}, true, nil
}

// heldExtension is the Extension fabric holds, which a write compares with
// its own. The caller holds writeMu.
func (a *AccessControl) heldExtension(ctx context.Context, fabric datatype.FabricIndex) ([]acldef.AccessControlExtensionStruct, error) {
	if a.heldOf(fabric).extLoadErr != nil {
		// The stored Extension of the fabric could not be read: it is
		// read again now, and a write that would replace a value nobody
		// saw is refused.
		if err := a.loadExtension(ctx, fabric); err != nil {
			return nil, fmt.Errorf("the stored Extension could not be read: %w", err)
		}
	}
	// A removed fabric's setting still stored at this index is cleared
	// before the write compares with memory: an equal (empty) write
	// stores nothing, and would leave it to the next start.
	if err := a.settleOwedClear(ctx, fabric); err != nil {
		return nil, err
	}
	return a.heldOf(fabric).extension, nil
}

// queueExtensionEvent queues the AccessControlExtensionChanged event of
// a stored Extension write in the write's hold st.
func (a *AccessControl) queueExtensionEvent(ctx context.Context, st *cluster.Storing, fabric datatype.FabricIndex, c extensionCommit, stamped []acldef.AccessControlExtensionStruct) {
	emitter, endpoint, oldExtensions := c.emitter, c.endpoint, c.oldExtensions
	// Emit AccessControlExtensionChanged per Matter §9.10.9.2, the
	// same way queueACLEvents emits AccessControlEntryChanged:
	// one event per write, ChangeType derived from the per-fabric
	// list-length delta, LatestValue=nil for a bulk-replace (spec
	// quality X — permitted to omit) unless exactly one entry is
	// involved on either side of the change.
	if emitter != nil {
		changeType := acldef.ChangeTypeChanged
		switch {
		case len(stamped) > len(oldExtensions):
			changeType = acldef.ChangeTypeAdded
		case len(stamped) < len(oldExtensions):
			changeType = acldef.ChangeTypeRemoved
		}
		extNodeID, extPasscodeID := aclAdminFromContext(ctx)
		latest := spec.NullOf[acldef.AccessControlExtensionStruct]()
		switch {
		case changeType == acldef.ChangeTypeRemoved && len(oldExtensions) > 0:
			latest = spec.ValueOf(oldExtensions[0])
		case changeType != acldef.ChangeTypeRemoved && len(stamped) > 0:
			latest = spec.ValueOf(stamped[0])
		}
		ev := acldef.AccessControlExtensionChangedEvent{
			AdminNodeId:     extNodeID,
			AdminPasscodeId: extPasscodeID,
			ChangeType:      changeType,
			LatestValue:     latest,
			FabricIndex:     fabric,
		}
		a.queueEvent(ctx, st, emitter, endpoint, acldef.EventAccessControlExtensionChanged, ev)
	}
}

// errAccessControlInvalidValue is returned for an Acl or Extension write's
// value of the wrong Go type, as the other security-path servers answer it:
// INVALID_DATA_TYPE for the path, the status matter.js's write validation
// answers a value of the wrong datatype with (ValidateError,
// packages/protocol/src/action/errors.ts:55-57 at 2fc8945be). A command's
// payload of the wrong Go type stays INVALID_COMMAND.
var errAccessControlInvalidValue error = spec.Errorf(contract.StatusInvalidDataType, "core: AccessControl invalid value")

// MatterInvoke — no commands; AccessControl in 1.5.1 is attribute-only.
func (a *AccessControl) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: AccessControl has no command 0x%X", cmdID)
}

// The description's Attributes ([contract.ClusterDescription])
// so wildcard reads expand correctly. Returns the full attribute set
// EXCLUDING the universal globals (FeatureMap, ClusterRevision) —
// the dispatcher merges those automatically.
func describeAccessControlAttributes(auxiliary bool) []datatype.AttributeID {
	attrs := []datatype.AttributeID{
		acldef.AttrAcl,
		acldef.AttrExtension,
		acldef.AttrSubjectsPerAccessControlEntry,
		acldef.AttrTargetsPerAccessControlEntry,
		acldef.AttrAccessControlEntriesPerFabric,
	}
	if auxiliary {
		attrs = append(attrs, acldef.AttrAuxiliaryAcl)
	}
	return slices.Clip(attrs)
}

// The description's Events ([contract.ClusterDescription]) so the
// dispatcher synthesises the global EventList (0xFFFA) attribute
// correctly for this cluster. Includes AccessControlExtensionChanged
// (0x0001) per matter.js
// packages/model/src/standard/elements/access-control.element.ts:87-103 at 2fc8945be
// and chip's AccessControl cluster server (spec §9.10.9.2). The Extension
// write emits it ([AccessControl.MatterWrite]).
func describeAccessControlEvents(auxiliary bool) []datatype.EventID {
	events := []datatype.EventID{acldef.EventAccessControlEntryChanged, acldef.EventAccessControlExtensionChanged}
	if auxiliary {
		events = append(events, acldef.EventAuxiliaryAccessUpdated)
	}
	return slices.Clip(events)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes ([contract.ClusterDescription])
// so wildcard reads expand correctly. Returns the full attribute set
// EXCLUDING the universal globals (FeatureMap, ClusterRevision) —
// the dispatcher merges those automatically.
//
// The description's Events ([contract.ClusterDescription]) so the
// dispatcher synthesises the global EventList (0xFFFA) attribute
// correctly for this cluster. Includes AccessControlExtensionChanged
// (0x0001) per matter.js
// packages/model/src/standard/elements/access-control.element.ts:87-103 at 2fc8945be
// and chip's AccessControl cluster server (spec §9.10.9.2). The Extension
// write emits it ([AccessControl.MatterWrite]).
//
// The description's Reportable returns the attributes that emit reports on
// change. The ACL list and Extension list are reportable per
// §9.10.4 so subscribers see entries appearing immediately after
// AddNOC.
//
// ReadPrivilege: ACL (0x0000), Extension (0x0001) and AuxiliaryACL
// require Administer (5) per Matter §9.10.6. Mirrors chip
// zzz_generated/app-common/clusters/AccessControl/Metadata.h:24-33 at
// 043d5633 (kMetadataEntry of Acl and Extension; AuxiliaryACL Metadata.h:66-69), and
// matter.js packages/model/src/standard/elements/access-control.element.ts:31,35,66
// at 2fc8945be (access "RW F A", "R F A").
//
// WritePrivilege: ACL (0x0000) and Extension (0x0001) require Administer (5) per Matter
// §9.10.6 (access "RW … A"). Mirrors matter.js
// packages/model/src/standard/elements/access-control.element.ts:31,35 at 2fc8945be.
func (a *AccessControl) MatterDescribe() contract.ClusterDescription {
	if a.auxiliaryEnabled() {
		return accessControlDescriptions[1]
	}
	return accessControlDescriptions[0]
}

// accessControlDescriptions are [AccessControl.MatterDescribe]'s two
// values, built once: [0] without the auxiliary ACL, [1] with it
// (AccessControl.auxiliaryEnabled).
var accessControlDescriptions = [2]contract.ClusterDescription{describeAccessControl(false), describeAccessControl(true)}

// describeAccessControl builds one of [accessControlDescriptions].
func describeAccessControl(auxiliary bool) contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:           acldef.ClusterID,
		FilteredRead: true,
		Attributes:   describeAccessControlAttributes(auxiliary),
		Events:       describeAccessControlEvents(auxiliary),
		Reportable:   []datatype.AttributeID{acldef.AttrAcl, acldef.AttrExtension},
		ReadPrivilege: map[datatype.AttributeID]datatype.Privilege{
			acldef.AttrAcl:          datatype.PrivilegeAdminister,
			acldef.AttrExtension:    datatype.PrivilegeAdminister,
			acldef.AttrAuxiliaryAcl: datatype.PrivilegeAdminister,
		},
		WritePrivilege: map[datatype.AttributeID]datatype.Privilege{
			acldef.AttrAcl:       datatype.PrivilegeAdminister,
			acldef.AttrExtension: datatype.PrivilegeAdminister,
		},
	}
}

// SetMatterEventEmitter implements [contract.EventReceiver].
// Called by the bridge during topology assembly so [MatterWrite] can
// fire the §9.10.9.1 AccessControlEntryChanged event without the
// cluster holding a direct reference to the bridge. Idempotent.
func (a *AccessControl) SetMatterEventEmitter(emitter contract.EventEmitter) {
	a.mu.Lock()
	a.emitter = emitter
	a.mu.Unlock()
}

// SetEndpoint stamps the endpoint id this AccessControl server is
// mounted on. Matter events carry the (endpoint, cluster, event)
// triple so the commissioner can fan them out to the right
// subscription path. The root endpoint is always 0 in standard
// topologies, but the bridge injects the real value here so the
// cluster does not hard-code it.
func (a *AccessControl) SetEndpoint(endpoint datatype.EndpointNumber) {
	a.mu.Lock()
	a.endpoint = endpoint
	a.mu.Unlock()
}

// aclIsValidCASESubject reports whether id is valid as a CASE-AuthMode ACL subject.
// Valid: operational node ID (0x0001..0xFFFF_FFEF_FFFF_FFFF) or CASE Auth Tag
// (upper 32 bits == 0xFFFF_FFFD). The upper operational bound must be
// 0xFFFF_FFEF_FFFF_FFFF: anything above it is a reserved Node ID subrange
// (CAT 0xFFFF_FFFD.., Temporary-Local 0xFFFF_FFFE.., Group
// 0xFFFF_FFFF_FFFF_FF00..) and is not a plain operational node. A
// byte-transposed bound of 0xFFFF_FFFF_FFFF_FFEF would accept the whole
// reserved range as a CASE subject. Mirrors matter.js
// packages/types/src/datatype/NodeId.ts:27-28 (OPERATIONAL_NODE_MIN/MAX) and
// :57-59 (isOperationalNodeId). Cross-check chip
// src/lib/core/NodeId.h:59 kMaxOperationalNodeId = 0xFFFF'FFEF'FFFF'FFFF.
func aclIsValidCASESubject(id uint64) bool {
	// Operational node ID range.
	if id >= 0x0000_0000_0000_0001 && id <= 0xFFFF_FFEF_FFFF_FFFF {
		return true
	}
	// CASE Auth Tag: upper 32 bits == 0xFFFF_FFFD. The low 16 bits carry
	// the CAT version, which must not be 0 — a version-0 CAT is rejected
	// with ConstraintError. Mirrors matter.js
	// packages/node/src/behaviors/access-control/AccessControlServer.ts:205-212 at 2fc8945be
	// (CaseAuthenticatedTag.getVersion(cat) === 0 → ConstraintError) and
	// packages/types/src/datatype/CaseAuthenticatedTag.ts:76
	// (getVersion = tag & 0xffff). Matter §6.6.2.1.2.
	return (id>>32) == 0xFFFF_FFFD && (id&0xFFFF) != 0
}

// aclIsValidClusterID reports whether id is a well-formed Matter ClusterId.
// Mirrors matter.js packages/types/src/datatype/ClusterId.ts:22-41 (the
// ClusterId constructor validation via Mei.fromMei): a standard cluster has a
// zero vendor prefix (upper 16 bits) and a type suffix (low 16 bits) in
// 0x0000..0x7FFF; a manufacturer-specific cluster has a non-zero vendor prefix
// (≤ 0xFFF4) and a type suffix in 0xFC00..0xFFFE. Everything else is invalid.
// Matter §7.21.2.2.
func aclIsValidClusterID(id datatype.ClusterID) bool {
	vendorPrefix := id >> 16
	typeSuffix := id & 0xFFFF
	// Mei.fromMei rejects a vendor prefix above 0xFFF4 or a type suffix of
	// 0xFFFF outright (ManufacturerExtensibleIdentifier.ts:28-51).
	if vendorPrefix > 0xFFF4 || typeSuffix > 0xFFFE {
		return false
	}
	if vendorPrefix == 0 && typeSuffix <= 0x7FFF {
		return true // standard cluster
	}
	return vendorPrefix != 0 && typeSuffix >= 0xFC00 && typeSuffix <= 0xFFFE
}

// aclIsValidDeviceTypeID reports whether id is a well-formed Matter
// DeviceTypeId. Mirrors matter.js packages/types/src/datatype/DeviceTypeId.ts:20-28
// (the DeviceTypeId constructor validation via Mei.fromMei): the vendor prefix
// (upper 16 bits) must be ≤ 0xFFF4 and the type suffix (low 16 bits) must be in
// 0x0000..0xBFFF. Matter §7.19.2.29.
func aclIsValidDeviceTypeID(id datatype.DeviceTypeID) bool {
	vendorPrefix := id >> 16
	typeSuffix := id & 0xFFFF
	return vendorPrefix <= 0xFFF4 && typeSuffix <= 0xBFFF
}

// aclIsValidGroupSubject reports whether id is valid as a Group-AuthMode ACL
// subject: a Group ID, 0x0001..0xFFFF. The subject of a Group entry is the
// group id the message is addressed to (Matter §9.10.5.7), which is also
// what a group message's Incoming Subject Descriptor carries. Mirrors
// matter.js AccessControlServer.ts (#validateAccessControlListChanges:
// `GroupId(Number(subject)) === GroupId.NO_GROUP_ID` → ConstraintError,
// and GroupId() refuses a value beyond 0xFFFF) and
// FabricAccessControl #getIsdFromMessage (`isd.subjects.push(subject.id)`
// for a group subject).
func aclIsValidGroupSubject(id uint64) bool {
	return id >= 0x0001 && id <= 0xFFFF
}

// validateAccessControlExtensionData reports whether data decodes as a
// well-formed TLV List — a single top-level, untagged element whose
// type byte is TlvType.List (0x17) and whose final byte is the
// EndOfContainer marker (0x18), with everything in between parsing as
// balanced TLV. Mirrors matter.js
// packages/node/src/behaviors/access-control/AccessControlServer.ts:414-432 at 2fc8945be
// (extensionEntryValidator, the default implementation): a controller
// may attach arbitrary vendor metadata to a fabric's Extension entry,
// but the octet-string must itself be decodable TLV, or a later
// fabric-scoped read of it can wedge a strict controller's decoder.
func validateAccessControlExtensionData(data []byte) error {
	if len(data) < 2 || data[0] != byte(tlv.TypeList) || data[len(data)-1] != byte(tlv.TypeEndContainer) {
		return errors.New("core: the extension data is not one TLV list")
	}
	if err := tlv.Validate(data); err != nil {
		return fmt.Errorf("core: the extension data does not decode: %w", err)
	}
	// The list decodes as a tagged list (TlvTaggedList(…, true)): each of
	// its members carries a context or profile tag, never an anonymous
	// one ("Structure element tags should have an id", TlvObject.ts). The
	// test plan's D_BAD_ELEM holds an anonymous octet string (TC-ACL-2.3).
	// The element stream was validated above; the walk ends at its end.
	dec := tlv.NewDecoder(data)
	depth := 0
	for el, err := dec.Next(); err == nil; el, err = dec.Next() {
		if el.Type == tlv.TypeEndContainer {
			depth--
			continue
		}
		if depth == 1 && el.Tag.Kind == tlv.TagKindAnonymous {
			return errors.New("core: the extension data has a list member without a tag")
		}
		if el.Type == tlv.TypeStructure || el.Type == tlv.TypeArray || el.Type == tlv.TypeList {
			depth++
		}
	}
	return nil
}

// aclAdminFromContext names the actor of an ACL or Extension change for the
// change events: a CASE session's subject node id, or passcode id 0 for a
// PASE session (or a change without a session). The PASE half mirrors
// matter.js AccessControlServer.ts #adminDataFromSession; for a CASE session
// matter.js names the fabric's root node, whoever sent the request, where
// this module and connectedhomeip name the node that did
// (BD-Matter-AuxiliaryAccessAdminNode).
func aclAdminFromContext(ctx context.Context) (adminNode spec.Nullable[datatype.NodeID], adminPasscodeID spec.Nullable[uint16]) {
	node := contract.SubjectOf(ctx).NodeID
	if contract.SubjectOf(ctx).IsPASE() || node == 0 {
		return spec.NullOf[datatype.NodeID](), spec.ValueOf(uint16(0))
	}
	return spec.ValueOf(node), spec.NullOf[uint16]()
}

// NotifyAdminEntryInstalled reports the default Administer entry AddNOC
// installed for a new fabric: the ACL changed, so the DataVersion moves and
// an AccessControlEntryChanged event (Added, AdminPasscodeID 0 — AddNOC
// always runs over PASE) is emitted. Mirrors matter.js
// AccessControlServer.ts, which emits the event itself for the entry it
// adds on fabric creation. TC-ACL-2.5/2.6/2.9 read it back.
//
// The entry's auth mode is written to the event as its wire value; an
// auth mode that names no entry (datatype.AuthModeNone,
// datatype.AuthModeInternal) has none and is reported as 0. AddNOC
// reports AuthModeCASE.
//
// A clear of the index's stored Extension that a removed fabric's drop
// owes is retried first: the new fabric must not load it as its own at
// the next start. A setting the store could not read at construction
// (extLoadErr) is owed the same clear: a new fabric at the index owns
// nothing stored there. A clear that fails again stays owed and is
// logged.
func (a *AccessControl) NotifyAdminEntryInstalled(entry contract.ACLEntry) {
	a.writeMu.Lock()
	a.mu.Lock()
	if f := a.fabric(entry.FabricIndex); f.extLoadErr != nil {
		f.extLoadErr, f.extOwedClear = nil, true
	}
	a.mu.Unlock()
	err := a.settleOwedClear(context.Background(), entry.FabricIndex)
	a.writeMu.Unlock()
	if err != nil {
		a.logger().Warn("matter.access_control.extension_owed_clear_failed",
			slog.Int("fabric_index", int(entry.FabricIndex)), slog.Any("err", err))
		observe.LogPanic(a.logger(), "matter.access_control.panic", "extension_owed_clear", err)
	}
	a.markACLHeld(entry.FabricIndex, true)
	a.dataVersion.Bump()
	a.mu.RLock()
	emitter := a.emitter
	endpoint := a.endpoint
	a.mu.RUnlock()
	if emitter == nil {
		return
	}
	// No request reaches here: contract.AdminEntryReporter is a
	// module-to-module seam without a context; the bridge's hook gives the
	// host the run's values for it (hostcall.NoRequest).
	emitter.MatterEmitEvent(hostcall.NoRequest(), endpoint, acldef.ClusterID, acldef.EventAccessControlEntryChanged,
		acldef.AccessControlEntryChangedEvent{
			AdminNodeId:     spec.NullOf[datatype.NodeID](),
			AdminPasscodeId: spec.ValueOf(uint16(0)),
			ChangeType:      acldef.ChangeTypeAdded,
			LatestValue:     spec.ValueOf(aclEntryStruct(storeACLEntry(entry))),
			FabricIndex:     entry.FabricIndex,
		}, contract.EventPriorityInfo)
}

// EnsureEntry appends entry to the ACL of its fabric (entry.FabricIndex)
// unless the fabric's list already holds an equal entry, and reports
// whether it stored one. It is the local actor's write — the node's own
// Operate entries for a served WebRtcTransportRequestor and OTA provider —
// as matter.js WebRtcTransportRequestorServer.ts #nodeOnline reads the
// fabric's acl, checks it with .some(…) and appends through
// node.setStateOf(AccessControlServer, { acl })
// (packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:153-166,
// :177 at 2fc8945be).
//
// The read of the fabric record, the read of the list, the comparison and
// the store are one step under the server's write lock (writeMu), the lock
// a controller's write of Acl holds across the same steps, so neither
// undoes the other. Nothing is stored for a fabric the store does not list
// when the lock is taken, nor for one an AddNOC has not committed
// (store.FabricPendingAdd): its ACL is AddNOC's until the commit; both
// answer (false, nil). A fabric list that fails is an error and nothing is
// stored (fail closed). An entry without a valid fabric index, or one a
// write of Acl refuses by itself (privilege, auth mode — PASE included —,
// subjects, targets and their number), is refused before the lock, and
// nothing is stored: a controller could not write back a list holding it.
// Only the number of entries per fabric is not held against the local
// actor, whose entry may be the one past the limit. matter.js checks none
// of this for a local write (BD-Matter-ACL-EnsureEntryValidates). Equal is
// equal as a written list compares entries (privilege, auth mode, subjects,
// targets; position and id ignored).
//
// A stored entry moves the cluster's DataVersion and marks the fabric as
// holding Acl rows, so its removal is reported as the Acl shrinking
// ([AccessControl.MatterDropFabric]). It emits no AccessControlEntryChanged event, because
// matter.js emits none for a change without a remote actor
// (packages/node/src/behaviors/access-control/AccessControlServer.ts:
// 286-301 at 2fc8945be, #handleAccessControlListChange returns when the
// change has no remote actor's fabric). No callback runs while the lock is held: the version
// moves after its release.
func (a *AccessControl) EnsureEntry(ctx context.Context, entry contract.ACLEntry) (added bool, err error) {
	fabric := entry.FabricIndex
	if !fabric.IsValid() {
		return false, fmt.Errorf("core: AccessControl.EnsureEntry: fabric index %d is not valid", fabric)
	}
	stored := storeACLEntry(entry)
	if err := a.validateACLEntry(0, stored); err != nil {
		return false, fmt.Errorf("core: AccessControl.EnsureEntry: %w", err)
	}
	added, err = a.ensureEntryLocked(ctx, stored)
	if added {
		a.dataVersion.Bump()
	}
	return added, err
}

// ensureEntryLocked is EnsureEntry's read-compare-store, run under
// writeMu; it marks the fabric held when it stored the entry.
func (a *AccessControl) ensureEntryLocked(ctx context.Context, entry store.ACLEntry) (bool, error) {
	fabric := entry.FabricIndex
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	fabrics, err := a.store.ListFabrics(ctx)
	if err != nil {
		return false, fmt.Errorf("core: AccessControl.EnsureEntry: list fabrics: %w", err)
	}
	i := slices.IndexFunc(fabrics, func(r store.FabricRecord) bool { return r.FabricIndex == fabric })
	if i < 0 || fabrics[i].Pending == store.FabricPendingAdd {
		return false, nil
	}
	acl, err := a.store.ListACL(ctx, fabric)
	if err != nil {
		return false, fmt.Errorf("core: AccessControl.EnsureEntry: list the ACL of fabric %d: %w", fabric, err)
	}
	if slices.ContainsFunc(acl, func(e store.ACLEntry) bool { return sameACLGrant(e, entry) }) {
		return false, nil
	}
	entry.ID, entry.Position = 0, 0
	if err := a.store.ReplaceACL(ctx, fabric, append(slices.Clip(acl), entry)); err != nil {
		return false, fmt.Errorf("core: AccessControl.EnsureEntry: store the ACL of fabric %d: %w", fabric, err)
	}
	a.markACLHeld(fabric, true)
	return true, nil
}

// sameACLGrant reports whether two stored entries grant the same: position
// and row id do not count, and a nil list is an empty one.
func sameACLGrant(a, b store.ACLEntry) bool {
	return a.FabricIndex == b.FabricIndex && a.Privilege == b.Privilege && a.AuthMode == b.AuthMode &&
		slices.Equal(a.Subjects, b.Subjects) && slices.EqualFunc(a.Targets, b.Targets, sameACLTarget)
}

func sameACLTarget(a, b store.ACLTarget) bool {
	return sameOptional(a.Cluster, b.Cluster) && sameOptional(a.Endpoint, b.Endpoint) && sameOptional(a.DeviceType, b.DeviceType)
}

// sameExtension reports whether two Extension entries are the same.
func sameExtension(a, b acldef.AccessControlExtensionStruct) bool {
	return bytes.Equal(a.Data, b.Data) && a.FabricIndex == b.FabricIndex
}

// logger is the server's logger; a value without SetLogger logs through
// slog.Default().
func (a *AccessControl) logger() *slog.Logger {
	if l := a.log.Load(); l != nil {
		return l
	}
	return slog.Default()
}
