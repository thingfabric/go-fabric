// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// An AccessControl rejection carries the IM status matter.js answers
// with (spec.Errorf, prefixed "core: AccessControl: ").

// featureMap is EXTS, plus AUX once an auxiliary source is registered.
func (a *AccessControl) featureMap() uint32 {
	if a.auxiliaryEnabled() {
		return uint32(acldef.FeatureExtension) | uint32(acldef.FeatureAuxiliary)
	}
	return uint32(acldef.FeatureExtension)
}

// auxChange is a change of a fabric's auxiliary entries by a request of that
// fabric: what is kept of the request until the event that names its node.
type auxChange struct {
	// admin is the node behind the request, nil for a PASE session.
	admin *datatype.NodeID
	// epoch is the fabric's drop epoch (aclDropEpoch) the change was noted
	// at: once it moved, the fabric that made the change is gone (#619).
	epoch uint64
}

// auxChanges are the last known change of each fabric.
type auxChanges map[datatype.FabricIndex]auxChange

// over is c laid over older: where both know a change of a fabric, c's
// counts. It changes neither.
func (c auxChanges) over(older auxChanges) auxChanges {
	out := make(auxChanges, len(older)+len(c))
	maps.Copy(out, older)
	maps.Copy(out, c)
	return out
}

// auxFabric is what the Auxiliary feature keeps of one fabric.
type auxFabric struct {
	// applied are the fabric's entries the AuxiliaryAcl attribute last
	// served, so a change can be told from a recomputation. They outlive the
	// fabric until the next synchronisation, which reports them gone.
	applied []store.ACLEntry
	// deferred is the change a request of the fabric made while a batch is
	// open: the fabric's event names the node behind its own change, never
	// the node of the command that closes the batch (review II,
	// R2-P6-conc-1007).
	deferred *auxChange
	// owed is the change a synchronisation was for whose read of the source
	// failed: the event of the one that makes up for it names the node
	// behind it (review II, R4-err-4055).
	owed *auxChange
	// batchEpoch is the fabric's drop epoch (aclDropEpoch) at the begin of
	// the first open batch a request of the fabric opened, nil for none: a
	// change made in the batch is of the fabric as it was then, so one
	// dropped while the batch is open owes nothing after it (#619).
	batchEpoch *uint64
}

// auxDebt is what a synchronisation whose read of the source failed owes.
type auxDebt uint8

const (
	auxOwesNothing auxDebt = iota
	auxOwesQuietly         // a synchronisation that fires no event
	auxOwesEvents          // one that does
)

// takeChangesLocked empties a slot of every fabric's record and returns what
// was in it. The caller holds mu for writing.
func (a *AccessControl) takeChangesLocked(slot func(*auxFabric) **auxChange) auxChanges {
	out := auxChanges{}
	for index, f := range a.fabrics {
		if change := slot(&f.aux); *change != nil {
			out[index], *change = **change, nil
		}
	}
	return out
}

func deferredChange(f *auxFabric) **auxChange { return &f.deferred }
func owedChange(f *auxFabric) **auxChange     { return &f.owed }

// changesOfLocked are the changes the request behind ctx stands for: the one
// of its own fabric, and none without a request or a fabric. In a batch the
// fabric is the one that was there when the batch was opened for it. Called
// with mu held.
func (a *AccessControl) changesOfLocked(ctx context.Context) auxChanges {
	f, ok := requestFabricOf(ctx)
	if !ok {
		return nil
	}
	epoch := a.aclDropEpoch[f]
	if rec, ok := a.fabrics[f]; ok && rec.aux.batchEpoch != nil {
		epoch = *rec.aux.batchEpoch
	}
	return auxChanges{f: {admin: adminNodeIDOf(ctx), epoch: epoch}}
}

func (a *AccessControl) auxiliaryEnabled() bool { return a.auxiliarySource() != nil }

// registerAuxiliaryProvider turns the Auxiliary feature on with src as the
// provider of its entries: the AuxiliaryAcl attribute and the
// AuxiliaryAccessUpdated event appear, and every change src signals is
// re-synchronised. The initial synchronisation emits no event. Mirrors
// matter.js AccessControlServer.registerAuxAclProvider
// ("Sync initial value without emitting events").
func (a *AccessControl) registerAuxiliaryProvider(ctx context.Context, src AuxiliaryACLSource) {
	a.mu.Lock()
	a.auxSource = src
	a.mu.Unlock()
	a.syncAuxiliary(ctx, false, nil, nil)
	src.OnGroupcastChanged(func(changeCtx context.Context, fabric datatype.FabricIndex) {
		a.mu.Lock()
		made := a.changesOfLocked(changeCtx)
		batched := a.auxBatch > 0
		// Only a change a request made names a node: a change without one
		// — GroupKeyManagement's retry of a stale group state, a forget —
		// neither records one nor displaces the one a request recorded
		// (review II, R2-P6-err-1701 R3-1). Nor does a request of
		// another fabric: GroupKeyManagement reloads every stale fabric
		// under the context of the command that runs the reload, and that
		// command's node is no administrator of the changed fabric (review
		// II, R2-P7-acl-01).
		var change auxChanges
		if own, ok := made[fabric]; ok {
			change = auxChanges{fabric: own}
			if batched {
				a.fabric(fabric).aux.deferred = &own
			}
		}
		a.mu.Unlock()
		if !batched {
			a.syncAuxiliary(changeCtx, true, change, made)
		}
	})
}

// beginAuxiliaryBatch defers the synchronisation of source changes until
// the matching endAuxiliaryBatch. It notes the drop epoch of the fabric of
// the request behind ctx, the first one per fabric while batches are open
// (auxFabric.batchEpoch).
func (a *AccessControl) beginAuxiliaryBatch(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.auxBatch++
	if f, ok := requestFabricOf(ctx); ok {
		if rec := a.fabric(f); rec.aux.batchEpoch == nil {
			epoch := a.aclDropEpoch[f]
			rec.aux.batchEpoch = &epoch
		}
	}
}

// endAuxiliaryBatch closes a batch and, once no batch is open,
// synchronises once: a change of the closing command's own fabric names
// the node of ctx, a change another request signalled meanwhile the node
// of its own (auxFabric.deferred).
func (a *AccessControl) endAuxiliaryBatch(ctx context.Context) {
	a.mu.Lock()
	if a.auxBatch > 0 {
		a.auxBatch--
	}
	if a.auxBatch > 0 {
		a.mu.Unlock()
		return
	}
	closer, deferred := a.changesOfLocked(ctx), a.takeChangesLocked(deferredChange)
	for _, f := range a.fabrics {
		f.aux.batchEpoch = nil
	}
	a.mu.Unlock()
	a.syncAuxiliary(ctx, true, deferred, closer)
}

// settleOwedAuxiliary runs the synchronisation a failed read of the source
// owes, before a read of the cluster serves its attributes
// (review II, R4-err-4055). The dispatcher takes a read's DataVersion
// before its value, so the read that settles reports the version from
// before the run with the value after it; the next read reports the
// version the run moved to. The reader made no change, so none of the run's
// events names it.
func (a *AccessControl) settleOwedAuxiliary(ctx context.Context) {
	a.mu.RLock()
	owed := a.auxOwed
	a.mu.RUnlock()
	if owed != auxOwesNothing {
		a.syncAuxiliary(ctx, owed == auxOwesEvents, nil, nil)
	}
}

// syncAuxiliary recomputes the auxiliary entries under ctx and, for every
// fabric whose entries changed, bumps the DataVersion and — with emit —
// fires AuxiliaryAccessUpdated. A fabric that no longer exists gets no
// event. It mirrors matter.js AccessControlServer #syncAuxAcl but for the
// node an event names: the one behind that fabric's own change, or none — a
// fabric's event never names a node of another fabric's request (review II,
// R2-P6-conc-1007).
//
// Of several changes of a fabric it names the latest: changes are the new
// ones, a later one in the place of an earlier, and they count before those
// an earlier, failed synchronisation owes. So does matter.js, where a later
// writer of a transaction takes the place of an earlier
// (packages/node/src/behaviors/groupcast/GroupcastServer.ts:632-634,
// :785-802 at effbe2151) and one run names one context
// (AccessControlServer.ts:524-526, :534). request is that of the command
// behind this run, which signalled no change of its own fabric: it is named
// only where nothing else is known, never for a change another left owed.
//
// A read of the source that fails applies nothing and owes the whole
// synchronisation (auxOwed), but for the changes of fabrics dropped
// meanwhile (review II, R4-err-4055). The failure is logged at Warn when
// nothing was owed before the run and at Debug when the run failed to settle
// a debt already owed (#621).
func (a *AccessControl) syncAuxiliary(ctx context.Context, emit bool, changes, request auxChanges) {
	src := a.auxiliarySource()
	if src == nil {
		return
	}
	a.auxSyncMu.Lock()
	a.mu.Lock()
	wasOwed := a.auxOwed != auxOwesNothing
	a.auxOwed = auxOwesNothing
	// What is owed was made by fabrics that are still there: a drop takes
	// theirs out. From here on it cannot, so the epoch tells.
	owed := a.takeChangesLocked(owedChange)
	for f, c := range owed {
		c.epoch = a.aclDropEpoch[f]
		owed[f] = c
	}
	changes = changes.over(owed.over(request))
	a.mu.Unlock()
	entries, err := auxiliaryEntries(ctx, src, everyFabric)
	// The fabrics the events go to are read before anything is applied: a
	// run that applied the entries and then failed to read them would leave
	// the next one nothing to report.
	var fabrics []datatype.FabricIndex
	if err == nil && emit {
		fabrics, err = src.Fabrics(ctx)
	}
	if err != nil {
		a.mu.Lock()
		a.auxOwed = auxOwesQuietly
		if emit {
			a.auxOwed = auxOwesEvents
		}
		for f, c := range changes {
			if a.aclDropEpoch[f] == c.epoch {
				a.fabric(f).aux.owed = &c
			}
		}
		a.mu.Unlock()
		a.auxSyncMu.Unlock()
		a.logger().Log(ctx, auxSyncFailLevel(wasOwed), "matter.access_control.auxiliary_sync", slog.Any("err", err))
		return
	}
	next := make(map[datatype.FabricIndex][]store.ACLEntry)
	for _, e := range entries {
		next[e.FabricIndex] = append(next[e.FabricIndex], e)
	}
	a.mu.Lock()
	first := !a.auxBaseline
	a.auxBaseline = true
	for fabric := range next {
		a.fabric(fabric)
	}
	var changed []datatype.FabricIndex
	for fabric, f := range a.fabrics {
		if !slices.EqualFunc(f.aux.applied, next[fabric], sameACLEntry) {
			changed = append(changed, fabric)
		}
		f.aux.applied = next[fabric]
	}
	emitter, endpoint := a.emitter, a.endpoint
	a.mu.Unlock()
	a.auxSyncMu.Unlock()
	if len(changed) == 0 {
		return
	}
	slices.Sort(changed)
	a.dataVersion.Bump()
	if !emit || emitter == nil {
		return
	}
	for _, fabric := range changed {
		if !slices.Contains(fabrics, fabric) {
			continue
		}
		change, made := changes[fabric]
		if !made && first {
			// No run has applied a baseline yet (the initial
			// synchronisation failed): a fabric without a known
			// change is taken as the registration's state — a change
			// without a request in this window is indistinguishable from
			// it — and emits no event (P10-err-6102). A fabric with one
			// emits its event even here, also when the change moved nothing
			// for it (the closer of a batch stands for its own fabric):
			// against no baseline it is one event whose entries are as
			// they were (P10S-err-7301, kept).
			continue
		}
		emitter.MatterEmitEvent(ctx, endpoint, acldef.ClusterID, acldef.EventAuxiliaryAccessUpdated,
			acldef.AuxiliaryAccessUpdatedEvent{AdminNodeId: nullableOf(change.admin), FabricIndex: fabric}, contract.EventPriorityInfo)
	}
}

// auxSyncFailLevel is the level of a failed synchronisation's log: a debt
// that starts failing is a Warn; the same debt failing again — at every
// read of the cluster while the source stays down — is Debug, so a
// wildcard read or a subscriber's report does not warn per attribute
// (#621). A run that succeeds settles the debt, and the next failure warns
// again.
func auxSyncFailLevel(wasOwed bool) slog.Level {
	if wasOwed {
		return slog.LevelDebug
	}
	return slog.LevelWarn
}

// requestFabricOf is the fabric of the request behind ctx; false for a
// context without a request and a session without a fabric.
func requestFabricOf(ctx context.Context) (datatype.FabricIndex, bool) {
	f, _, request := contract.SubjectOf(ctx).FabricView()
	return f, request && f != 0
}

// sameACLEntry reports whether a and b are the same entry in the same place:
// the same grant ([sameACLGrant]) under the same row id and position.
func sameACLEntry(a, b store.ACLEntry) bool {
	return a.ID == b.ID && a.Position == b.Position && sameACLGrant(a, b)
}

// sameOptional reports whether a and b hold the same value, or both none.
func sameOptional[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// adminNodeIDOf names the node behind a change: the CASE subject of the
// request, none for PASE or a change without a request. matter.js reports
// the accessing fabric's root node id (`#adminDataFromSession`), whoever
// sent the request; the subject of the CASE session is the node that acted
// (BD-Matter-AuxiliaryAccessAdminNode).
func adminNodeIDOf(ctx context.Context) *datatype.NodeID {
	if contract.SubjectOf(ctx).IsPASE() {
		return nil
	}
	nodeID := contract.SubjectOf(ctx).NodeID
	if nodeID == 0 {
		return nil
	}
	return &nodeID
}

// everyFabric is the fabric index [AuxiliaryACLSource].AuxiliaryACL answers
// every fabric's entries for.
const everyFabric datatype.FabricIndex = 0

// auxiliaryACLOfNode is the AuxiliaryAcl attribute as the node itself reads
// it: every fabric's entries, whole. No request is served by it.
func (a *AccessControl) auxiliaryACLOfNode(ctx context.Context) (any, bool) {
	src := a.auxiliarySource()
	if src == nil {
		return nil, false
	}
	return a.auxiliaryACLList(ctx, src, everyFabric)
}

// auxiliaryACLFor is the AuxiliaryAcl attribute as reader sees it: a
// fabric-filtered read its fabric's entries, and none without a fabric; an
// unfiltered one every fabric's, whole — the dispatcher withholds another
// fabric's fabric-sensitive fields from the request. A reader nobody stated,
// the zero subject, sees none ([contract.Subject.FabricView]).
func (a *AccessControl) auxiliaryACLFor(ctx context.Context, reader contract.Subject) (any, bool) {
	src := a.auxiliarySource()
	if src == nil {
		return nil, false
	}
	switch fabric, filtered, _ := reader.FabricView(); {
	case !filtered:
		return a.auxiliaryACLList(ctx, src, everyFabric)
	case fabric == 0:
		return []acldef.AccessControlEntryStruct{}, true
	default:
		return a.auxiliaryACLList(ctx, src, fabric)
	}
}

func (a *AccessControl) auxiliarySource() AuxiliaryACLSource {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.auxSource
}

// auxiliaryACLList is src's entries of fabric, or of [everyFabric], split to
// SubjectsPerAccessControlEntry and TargetsPerAccessControlEntry, each with
// AuxiliaryType Groupcast.
func (a *AccessControl) auxiliaryACLList(ctx context.Context, src AuxiliaryACLSource, fabric datatype.FabricIndex) (any, bool) {
	entries, err := auxiliaryEntries(ctx, src, fabric)
	if err != nil {
		return nil, false
	}
	// Split by the configured limits, the ones the capacity attributes
	// advertise. Mirrors matter.js effbe2151 packages/node/src/behaviors/
	// access-control/AccessControlServer.ts:67-70 (auxiliaryEntryLimits from
	// the state) and :669, :679-680 (#auxiliaryAclFor).
	maxSubjects, maxTargets := int(a.subjectsPerEntry()), int(a.targetsPerEntry())
	out := []acldef.AccessControlEntryStruct{}
	for _, e := range entries {
		for _, subjects := range chunked(e.Subjects, maxSubjects) {
			for _, targets := range chunked(e.Targets, maxTargets) {
				chunk := e
				chunk.Subjects, chunk.Targets = subjects, targets
				entry := aclEntryStruct(chunk)
				aux := acldef.AccessControlAuxiliaryTypeGroupcast
				entry.AuxiliaryType = &aux
				out = append(out, entry)
			}
		}
	}
	if len(out) > accessControlAuxiliaryACLMaxEntries {
		out = out[:accessControlAuxiliaryACLMaxEntries]
	}
	return out, true
}

// chunked splits list into pieces of at most size; an empty (wildcard)
// list stays one empty piece. Mirrors matter.js AccessControlServer chunked.
func chunked[T any](list []T, size int) [][]T {
	if len(list) <= size {
		return [][]T{list}
	}
	var out [][]T
	for i := 0; i < len(list); i += size {
		out = append(out, list[i:min(i+size, len(list))])
	}
	return out
}

// aclEntryStruct converts a stored entry to the generated wire struct: an
// empty subject or target list is null, as the entry matches every
// subject or target, and a target's absent field null.
func aclEntryStruct(e store.ACLEntry) acldef.AccessControlEntryStruct {
	ace := acldef.AccessControlEntryStruct{
		Privilege:   acldef.AccessControlEntryPrivilegeEnum(e.Privilege),
		AuthMode:    acldef.AccessControlEntryAuthModeEnum(e.AuthMode),
		Subjects:    spec.NullOf[[]uint64](),
		Targets:     spec.NullOf[[]acldef.AccessControlTargetStruct](),
		FabricIndex: e.FabricIndex,
	}
	if len(e.Subjects) > 0 {
		ace.Subjects = spec.ValueOf(slices.Clone(e.Subjects))
	}
	if len(e.Targets) > 0 {
		targets := make([]acldef.AccessControlTargetStruct, 0, len(e.Targets))
		for _, t := range e.Targets {
			targets = append(targets, acldef.AccessControlTargetStruct{
				Cluster: nullableOf(t.Cluster), Endpoint: nullableOf(t.Endpoint), DeviceType: nullableOf(t.DeviceType),
			})
		}
		ace.Targets = spec.ValueOf(targets)
	}
	return ace
}

// aclRecord is the written entry e as the store keeps it, before the
// server stamps its fabric and position: a null or an empty subject or
// target list is nil — both match every subject or target — and a
// target's null field a nil pointer; the AuxiliaryType a write may not
// carry is left out.
func aclRecord(e acldef.AccessControlEntryStruct) store.ACLEntry {
	rec := store.ACLEntry{
		FabricIndex: e.FabricIndex,
		Privilege:   datatype.Privilege(e.Privilege),
		AuthMode:    datatype.AuthMode(e.AuthMode),
	}
	if !e.Subjects.Null && len(e.Subjects.Value) > 0 {
		rec.Subjects = slices.Clone(e.Subjects.Value)
	}
	if !e.Targets.Null && len(e.Targets.Value) > 0 {
		rec.Targets = make([]store.ACLTarget, 0, len(e.Targets.Value))
		for _, t := range e.Targets.Value {
			rec.Targets = append(rec.Targets, store.ACLTarget{
				Cluster: pointerOf(t.Cluster), Endpoint: pointerOf(t.Endpoint), DeviceType: pointerOf(t.DeviceType),
			})
		}
	}
	return rec
}

// nullableOf is the nullable form of an optional value: null for nil.
func nullableOf[T any](p *T) spec.Nullable[T] {
	if p == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*p)
}

// pointerOf is the pointer form of a nullable value: nil for null.
func pointerOf[T any](n spec.Nullable[T]) *T {
	if n.Null {
		return nil
	}
	v := n.Value
	return &v
}
