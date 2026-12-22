// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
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
		return accessControlFeatureExtension | accessControlFeatureAuxiliary
	}
	return accessControlFeatureExtension
}

func (a *AccessControl) auxiliaryEnabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.auxSource != nil
}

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
	a.syncAuxiliary(ctx, false)
	src.OnGroupcastChanged(func(changeCtx context.Context, fabric datatype.FabricIndex) {
		a.mu.Lock()
		batched := a.auxBatch > 0
		// Only a change a request made names a node: a change without one
		// — GroupKeyManagement's retry of a stale group state, a forget —
		// neither records a context nor displaces the one a request
		// recorded (review II, R2-P6-err-1701 R3-1). Nor does a request of
		// another fabric: GroupKeyManagement reloads every stale fabric
		// under the context of the command that runs the reload, and that
		// command's node is no administrator of the changed fabric (review
		// II, R2-P7-acl-01).
		if f, _, request := contract.SubjectOf(changeCtx).FabricView(); batched && request && f == fabric {
			if a.auxDeferred == nil {
				a.auxDeferred = make(map[datatype.FabricIndex]context.Context)
			}
			a.auxDeferred[fabric] = changeCtx
		}
		a.mu.Unlock()
		if !batched {
			a.syncAuxiliary(changeCtx, true)
		}
	})
}

// beginAuxiliaryBatch defers the synchronisation of source changes until
// the matching endAuxiliaryBatch. It notes the drop epoch of the fabric of
// the request behind ctx, the first one per fabric while batches are open:
// the request that closes the batch is the synchronisation's actor, and a
// drop of its fabric during the batch is seen there (#619).
func (a *AccessControl) beginAuxiliaryBatch(ctx context.Context) {
	a.mu.Lock()
	a.auxBatch++
	if f, ok := requestFabricOf(ctx); ok {
		if a.auxBatchEpochs == nil {
			a.auxBatchEpochs = make(map[datatype.FabricIndex]uint64)
		}
		if _, noted := a.auxBatchEpochs[f]; !noted {
			a.auxBatchEpochs[f] = a.aclDropEpoch[f]
		}
	}
	a.mu.Unlock()
}

// endAuxiliaryBatch closes a batch and, once no batch is open,
// synchronises once: a change of the closing command's own fabric names
// the node of ctx, a change another source signalled meanwhile the node
// of its own context (auxDeferred).
func (a *AccessControl) endAuxiliaryBatch(ctx context.Context) {
	a.mu.Lock()
	if a.auxBatch > 0 {
		a.auxBatch--
	}
	open := a.auxBatch > 0
	var (
		deferred map[datatype.FabricIndex]context.Context
		noted    map[datatype.FabricIndex]uint64
	)
	if !open {
		deferred, a.auxDeferred = a.auxDeferred, nil
		// The drop epochs of the taken contexts, noted in the hold that
		// takes them: a drop before the synchronisation's own take is
		// seen there too (#619).
		noted = a.dropEpochsLocked(deferred)
		// The epochs the batch's openers noted at its begin are older and
		// win: a drop during the batch is seen for the closer's own fabric
		// too, which the synchronisation notes only at its take.
		maps.Copy(noted, a.auxBatchEpochs)
		a.auxBatchEpochs = nil
	}
	a.mu.Unlock()
	if !open {
		a.syncAuxiliaryAs(ctx, ctx, true, deferred, noted)
	}
}

// syncAuxiliary recomputes the auxiliary entries and, for every fabric whose
// entries changed, bumps the DataVersion and — with emit — fires
// AuxiliaryAccessUpdated naming the administering node: the node of the
// change's own context a batch deferred (endAuxiliaryBatch, owed contexts),
// else the node of ctx when ctx is a
// request of that fabric, else none — a fabric's event never names a node
// of another fabric's request (review II, R2-P6-conc-1007). A fabric that
// no longer exists gets no event. Mirrors matter.js AccessControlServer
// #syncAuxAcl.
func (a *AccessControl) syncAuxiliary(ctx context.Context, emit bool) {
	a.syncAuxiliaryAs(ctx, ctx, emit, nil, nil)
}

// settleOwedAuxiliary runs the synchronisation a failed read of the source
// owes (auxOwed), before a read of the cluster serves its attributes
// (review II, R4-err-4055). The dispatcher takes a read's DataVersion
// before its value, so the read that settles reports the version from
// before the run with the value after it; the next read reports the
// version the run moved to. The reader made no change, so the run has no
// actor: each event names the node of its own failed change (auxOwedCtx)
// or none, never the reader's.
func (a *AccessControl) settleOwedAuxiliary(ctx context.Context) {
	a.mu.RLock()
	owed, emit := a.auxOwed, a.auxOwedEmit
	a.mu.RUnlock()
	if owed {
		a.syncAuxiliaryAs(ctx, nil, emit, nil, nil)
	}
}

// syncAuxiliaryAs is syncAuxiliary whose source reads run under ctx and
// whose events name the node of actor (nil: no actor). It first takes the
// synchronisation a failed read owes, with its contexts — a context in
// deferred is newer and wins; an owed context wins over actor for its
// fabric, so a later change by another administrator of that fabric is
// reported with the earlier failed change's node — and a read of the
// source that fails owes
// the whole synchronisation again, its contexts and actor's own fabric's
// kept, rather than dropping them (review II, R4-err-4055). noted is the
// drop epoch of each context in deferred as the caller took it (#619);
// it overrides the epoch noted at this run's own take. The failure is
// logged at Warn when nothing was owed before the run and at Debug when
// the run failed to settle a debt already owed (#621).
func (a *AccessControl) syncAuxiliaryAs(ctx, actor context.Context, emit bool, deferred map[datatype.FabricIndex]context.Context, noted map[datatype.FabricIndex]uint64) { //nolint:funlen // one sequence: take the owed contexts, read, apply, emit per changed fabric
	a.mu.RLock()
	src := a.auxSource
	a.mu.RUnlock()
	if src == nil {
		return
	}
	a.auxSyncMu.Lock()
	a.mu.Lock()
	wasOwed := a.auxOwed
	deferred = mergeAuxContexts(a.auxOwedCtx, deferred)
	a.auxOwed, a.auxOwedEmit, a.auxOwedCtx = false, false, nil
	// The drop epoch of each fabric whose context the run holds, noted in
	// the hold of mu that takes the contexts: a fabric dropped while the
	// source is read gets no context back from a failure (#619).
	epochs := a.auxEpochsLocked(actor, deferred)
	maps.Copy(epochs, noted)
	a.mu.Unlock()
	entries, err := auxiliaryEntries(ctx, src, 0)
	// The fabrics the events go to are read before anything is applied: a
	// run that applied the entries and then failed to read them would leave
	// the next one nothing to report.
	var known []datatype.FabricIndex
	if err == nil && emit {
		known, err = src.Fabrics(ctx)
	}
	if err != nil {
		if f, ok := requestFabricOf(actor); ok {
			deferred = mergeAuxContexts(map[datatype.FabricIndex]context.Context{f: actor}, deferred)
		}
		a.mu.Lock()
		a.auxOwed = true
		a.auxOwedEmit = a.auxOwedEmit || emit
		a.auxOwedCtx = mergeAuxContexts(a.undroppedLocked(deferred, epochs), a.auxOwedCtx)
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
	prev := a.auxApplied
	a.auxApplied = next
	emitter, endpoint := a.emitter, a.endpoint
	a.mu.Unlock()
	a.auxSyncMu.Unlock()

	var changed []datatype.FabricIndex
	for fabric := range unionKeys(prev, next) {
		if !reflect.DeepEqual(prev[fabric], next[fabric]) {
			changed = append(changed, fabric)
		}
	}
	if len(changed) == 0 {
		return
	}
	slices.Sort(changed)
	a.dataVersion.Bump()
	if !emit || emitter == nil {
		return
	}
	var accessing datatype.FabricIndex
	if actor != nil {
		accessing, _, _ = contract.SubjectOf(actor).FabricView()
	}
	for _, fabric := range changed {
		if !slices.Contains(known, fabric) {
			continue
		}
		var admin *datatype.NodeID
		switch own, ok := deferred[fabric]; {
		case ok:
			admin = adminNodeIDOf(own) //nolint:contextcheck // own is the deferred change's request context, read for its subject only
		case accessing == fabric:
			admin = adminNodeIDOf(actor)
		case prev == nil:
			// A nil prev is the baseline no run has applied yet (the
			// initial synchronisation failed): a fabric no context names
			// is taken as the registration's state — a change without a
			// request context in this window is indistinguishable from
			// it — and emits no event (P10-err-6102). A fabric a context
			// names takes the two cases above even here, also when that
			// context changed nothing for it (the closer of an auxiliary
			// batch is the actor for its own fabric): against the nil
			// baseline it emits one event whose entries are as they were
			// (P10S-err-7301, kept).
			continue
		}
		emitter.MatterEmitEvent(ctx, endpoint, accessControlClusterID, accessControlEventAuxiliaryAccessUpd,
			AuxiliaryAccessUpdatedEvent{AdminNodeID: admin, FabricIndex: fabric}, contract.EventPriorityInfo)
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

// requestFabricOf is the fabric of the request behind actor; false for a
// nil actor, a context without a request and a session without a fabric.
func requestFabricOf(actor context.Context) (datatype.FabricIndex, bool) {
	if actor == nil {
		return 0, false
	}
	f, _, request := contract.SubjectOf(actor).FabricView()
	return f, request && f != 0
}

// auxEpochsLocked notes the drop epoch (aclDropEpoch) of every fabric
// deferred names and of actor's own fabric. Called with mu held.
func (a *AccessControl) auxEpochsLocked(actor context.Context, deferred map[datatype.FabricIndex]context.Context) map[datatype.FabricIndex]uint64 {
	out := a.dropEpochsLocked(deferred)
	if f, ok := requestFabricOf(actor); ok {
		out[f] = a.aclDropEpoch[f]
	}
	return out
}

// dropEpochsLocked notes the drop epoch (aclDropEpoch) of every fabric
// ctxs names. Called with mu held.
func (a *AccessControl) dropEpochsLocked(ctxs map[datatype.FabricIndex]context.Context) map[datatype.FabricIndex]uint64 {
	out := make(map[datatype.FabricIndex]uint64, len(ctxs)+1)
	for f := range ctxs {
		out[f] = a.aclDropEpoch[f]
	}
	return out
}

// undroppedLocked is ctxs without the fabrics whose drop epoch moved since
// epochs was noted: a context of a fabric dropped meanwhile goes with the
// fabric, as dropFabric deletes it from auxOwedCtx. A fabric epochs does
// not name is dropped too. Called with mu held.
func (a *AccessControl) undroppedLocked(ctxs map[datatype.FabricIndex]context.Context, epochs map[datatype.FabricIndex]uint64) map[datatype.FabricIndex]context.Context {
	var out map[datatype.FabricIndex]context.Context
	for f, c := range ctxs {
		if e, ok := epochs[f]; !ok || a.aclDropEpoch[f] != e {
			continue
		}
		if out == nil {
			out = make(map[datatype.FabricIndex]context.Context, len(ctxs))
		}
		out[f] = c
	}
	return out
}

// mergeAuxContexts is older with newer laid over it: a fabric newer names
// keeps newer's context. Nil when both are empty.
func mergeAuxContexts(older, newer map[datatype.FabricIndex]context.Context) map[datatype.FabricIndex]context.Context {
	if len(older) == 0 {
		return newer
	}
	out := make(map[datatype.FabricIndex]context.Context, len(older)+len(newer))
	maps.Copy(out, older)
	maps.Copy(out, newer)
	return out
}

func unionKeys(a, b map[datatype.FabricIndex][]store.ACLEntry) map[datatype.FabricIndex]struct{} {
	out := make(map[datatype.FabricIndex]struct{}, len(a)+len(b))
	for k := range a {
		out[k] = struct{}{}
	}
	for k := range b {
		out[k] = struct{}{}
	}
	return out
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

// auxiliaryACLRead serves the AuxiliaryAcl attribute: the auxiliary
// entries split to SubjectsPerAccessControlEntry and
// TargetsPerAccessControlEntry, each with AuxiliaryType Groupcast. A
// fabric-filtered read sees the accessing fabric's entries; an unfiltered
// one every fabric's, whole — the dispatcher withholds another fabric's
// fabric-sensitive fields from the request. local marks a read without an
// IM request behind it, which sees everything. Mirrors matter.js
// AccessControlServer #auxiliaryAclFor and the fabric-sensitive handling of
// a fabric-scoped list.
func (a *AccessControl) auxiliaryACLRead(ctx context.Context, filtered bool, fabricIndex datatype.FabricIndex, local bool) (any, bool) {
	a.mu.RLock()
	src := a.auxSource
	a.mu.RUnlock()
	if src == nil {
		return nil, false
	}
	if filtered && fabricIndex == 0 && !local {
		return []acldef.AccessControlEntryStruct{}, true
	}
	scope := datatype.FabricIndex(0)
	if filtered && !local {
		scope = fabricIndex
	}
	entries, err := auxiliaryEntries(ctx, src, scope)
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
