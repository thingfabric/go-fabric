// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Binding implements the Matter Binding cluster (0x001E) per Matter
// Core Specification 1.5.1 §9.6, which is mandatory on bridged
// endpoints that support local actions referencing other Matter nodes
// (e.g. a Light switch endpoint binding to a target Light endpoint).
//
// The server keeps the fabric-scoped list and reports every committed
// change through [Binding.OnChange], diffed by [BindingKey] per
// fabric — what matter.js's BindingServer hands its BindingManager after
// each interaction (packages/node/src/behaviors/binding/BindingServer.ts:
// 120-158). The binding manager (package binding) resolves the entries
// into peers; the server itself originates no traffic.
type Binding struct {
	// writeMu serialises the list's changes with their persistence, so the
	// saves land in the order the changes commit; mu guards the list for
	// readers, which a save never blocks.
	writeMu sync.Mutex
	// mu guards bindings.
	mu       sync.RWMutex
	bindings []bindingdef.TargetStruct
	save     func(context.Context, []bindingdef.TargetStruct) error
	// saveOwed marks a list in memory the store does not hold: a removed
	// fabric's drop whose save failed. The next drop (of any index, also
	// one that finds nothing) and the next write that is not refused (also
	// one that changes nothing, R4-store-4001; R5-store-5008) store the
	// list, so a restart does not restore the removed fabric's entries
	// (R3-store-3052).
	// Guarded by writeMu.
	saveOwed bool
	// fabrics is BindingConfig.Fabrics or SetFabricSource's source, set
	// without writeMu (fabricSourceBox).
	fabrics atomic.Pointer[fabricSourceBox]

	// obsMu guards observers.
	obsMu     sync.Mutex
	observers []*bindingObserver

	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto
	// changes tells the host's listeners (device.Device.OnChanged) and the
	// bridge's of each change of the list, with its origin.
	changes cluster.AttributeChanges
}

// bindingObserver is one [Binding.OnChange] registration; its address
// identifies it for the stop function.
type bindingObserver struct {
	fn func(ctx context.Context, fabricIndex datatype.FabricIndex, added, removed []bindingdef.TargetStruct)
}

// BindingKey is the entry's stable identity: fabric index, node, group,
// endpoint and cluster joined by "/", an absent field empty. Mirrors matter.js
// BindingManager.entryKey (packages/node/src/behaviors/binding/
// BindingManager.ts:697-701 at db91886c), the key BindingServer diffs the list by and
// the manager tracks entries under.
func BindingKey(t bindingdef.TargetStruct) string {
	return strings.Join([]string{
		strconv.FormatUint(uint64(t.FabricIndex), 10),
		optionalKey(t.Node),
		optionalKey(t.Group),
		optionalKey(t.Endpoint),
		optionalKey(t.Cluster),
	}, "/")
}

// optionalKey is an optional field's part of [BindingKey]: empty when
// absent.
func optionalKey[T ~uint16 | ~uint32 | ~uint64](v *T) string {
	if v == nil {
		return ""
	}
	return strconv.FormatUint(uint64(*v), 10)
}

// sameTarget reports whether a and b are the same entry, field for field
// ([BindingKey] names every field).
func sameTarget(a, b bindingdef.TargetStruct) bool { return BindingKey(a) == BindingKey(b) }

// cloneTargets copies l with its optional fields, so a holder of the copy
// cannot reach the server's entries through a pointer; nil for nil.
func cloneTargets(l []bindingdef.TargetStruct) []bindingdef.TargetStruct {
	if l == nil {
		return nil
	}
	out := make([]bindingdef.TargetStruct, len(l))
	for i, t := range l {
		out[i] = bindingdef.TargetStruct{
			Node: clonePtr(t.Node), Group: clonePtr(t.Group), Endpoint: clonePtr(t.Endpoint),
			Cluster: clonePtr(t.Cluster), FabricIndex: t.FabricIndex,
		}
	}
	return out
}

// Cluster ID + revision per Matter §9.6.
const (
	bindingClusterID       = bindingdef.ClusterID
	bindingClusterRevision = bindingdef.Revision

	bindingAttrBinding = bindingdef.AttrBinding
)

// bindingMaxEntries bounds the Binding list of a server, every fabric's
// entries together: connectedhomeip's table size
// Binding::Table::kMaxBindingEntries, CHIP_CONFIG_MAX_BINDING_ENTRIES_PER_FABRIC
// (4) times CHIP_CONFIG_MAX_FABRICS (16)
// (src/app/clusters/bindings/binding-table.h:134-135,
// src/lib/core/CHIPConfig.h:1149 and :799 at 6170af84). connectedhomeip's
// table is the node's; this bound is each endpoint's server's. The
// definition gives the list no maximum (constraint "desc", matter.js
// packages/model/src/standard/elements/binding.element.ts:23 at db91886c).
const bindingMaxEntries = 4 * 16

// bindingMaxEntriesPerFabric bounds one fabric's share of the list, beside
// the total: a fabric's Manage subject that filled the whole table would
// leave every other fabric's write ResourceExhausted. Neither reference
// bounds a fabric's share — connectedhomeip checks the table's total
// alone (BindingCluster.cpp:79-80), matter.js has no bound — so this is
// ahead of both (owner decision 134; review II, R2-P6-bound-1008). A
// quarter of the table: four fabrics at their full share fill it.
const bindingMaxEntriesPerFabric = bindingMaxEntries / 4

// bindingInst is the definition (cluster/spec/binding, ADR 0013, from
// matter.js binding.element.ts): the attribute list and the status of a
// write to anything but Binding come from it, and every written list is
// checked against it.
var bindingInst = mustInstance(bindingdef.Definition, specserver.Selection{})

// NewBinding returns a Binding cluster server: an empty list, or the one
// cfg.Load restores, kept through cfg.Save and checked against
// cfg.Fabrics ([Binding.Persist]); the zero config keeps the list in
// memory and has no fabric source yet.
func NewBinding(cfg BindingConfig) (*Binding, error) {
	b := &Binding{bindings: []bindingdef.TargetStruct{}}
	if cfg.Load != nil || cfg.Save != nil || cfg.Fabrics != nil {
		// No request: the constructor restores at assembly time.
		if err := b.Persist(context.Background(), cfg); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// BindingConfig keeps a Binding server's list across restarts: the
// Binding attribute is nonvolatile (quality N, matter.js
// packages/model/src/standard/elements/binding.element.ts:21-25), and
// matter.js persists it as every nonvolatile behaviour state.
type BindingConfig struct {
	// Load returns the stored list: nil when none is stored (the server
	// keeps its list), a non-nil list — empty included — to restore. ctx
	// is the one [Binding.Persist] entered (none at [NewBinding]).
	Load func(ctx context.Context) ([]bindingdef.TargetStruct, error)
	// Save stores the list after a change; nil stores nothing. A write
	// whose Save fails is refused and changes nothing. ctx is the context
	// of the change — a controller's write, the host's call, a fabric's
	// removal — without its cancellation: a save is not cut short by the
	// request that made it.
	Save func(ctx context.Context, list []bindingdef.TargetStruct) error
	// Fabrics is the node's fabric list, the source AccessControl checks
	// a write's fabric against ([FabricSource]; the node passes its
	// store). The server takes a request's write only for a fabric it
	// lists, and refuses every request write without a source — fail
	// closed, persisted or not (review II, R2-P6-store-1010, decision
	// 158). nil keeps a source [Binding.SetFabricSource] gave.
	Fabrics FabricSource
}

// Persist restores the list cfg.Load returns and saves every later change
// — [NewBinding]'s restore for a server built before its store is known:
// the endpoint assembler builds the server, the node persists it once the
// endpoint's stable key is (late binding). It
// saves through cfg.Save — a write, and a removed fabric's entries
// ([Binding.MatterDropFabric]). Call it before the server's entries are
// registered with a binding manager: matter.js's BindingServer registers
// the entries its restored state holds when it initialises
// (packages/node/src/behaviors/binding/BindingServer.ts:120-126), so the
// manager sees the stored entries at start. A restore that changes the
// list tells the [Binding.OnChange] observers, as a write does. A failed
// Load returns its error and installs nothing.
//
// ctx is the caller's, entered as every host call that changes module
// state is (internal/hostcall.Enter): not abortable, no module request
// value; cfg.Load, the observers and the listeners see it.
func (b *Binding) Persist(ctx context.Context, cfg BindingConfig) error {
	ctx = hostcall.Enter(ctx)
	b.writeMu.Lock()
	var stored []bindingdef.TargetStruct
	if cfg.Load != nil {
		var err error
		if stored, err = cfg.Load(ctx); err != nil {
			b.writeMu.Unlock()
			return fmt.Errorf("core: Binding restore: %w", err)
		}
	}
	b.save = cfg.Save
	if cfg.Fabrics != nil {
		b.fabrics.Store(&fabricSourceBox{cfg.Fabrics})
	}
	b.mu.Lock()
	before := b.bindings
	if stored != nil {
		b.bindings = cloneTargets(stored)
		b.saveOwed = false // memory is the store's list again
	}
	after := b.bindings
	b.mu.Unlock()
	b.writeMu.Unlock()
	b.notify(ctx, contract.OriginHostSet, before, after)
	return nil
}

// SetFabricSource gives the server the node's fabric list a request's
// write is checked against ([BindingConfig.Fabrics] without Persist's
// restore and store): the endpoint assembler hands its
// [endpoint.Config.Fabrics] to every Binding it serves. A server without
// a source refuses every request write — fail closed (review II,
// R2-P6-store-1010, decision 158).
func (b *Binding) SetFabricSource(src FabricSource) {
	b.fabrics.Store(&fabricSourceBox{src})
}

// fabricSourceBox holds a [FabricSource] for an atomic.Pointer: the
// assembler sets it on every ClusterServers call, and it must not wait
// behind a write's store call (review II, R2-P6-store-1010 round 4).
type fabricSourceBox struct{ src FabricSource }

// fabricSource is the source the server checks writes against, nil for
// none.
func (b *Binding) fabricSource() FabricSource {
	if box := b.fabrics.Load(); box != nil {
		return box.src
	}
	return nil
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: fn
// learns of each committed change of the Binding list — a controller's
// write from [contract.OriginControllerWrite], the host's SetAttributes
// and a restore from [contract.OriginHostSet], a removed fabric's entries
// from [contract.OriginUnknown] — after the [Binding.OnChange] observers,
// outside the server's locks. fn gets the change's context without its
// cancellation.
func (b *Binding) OnAttributeChange(fn func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return b.changes.OnAttributeChange(fn)
}

// Compile-time assertions: Binding satisfies MatterClusterServer, the
// attribute-lister and the fabric-scoped-reader capabilities.
var (
	_ contract.ClusterServer           = (*Binding)(nil)
	_ contract.EventReceiver           = (*Binding)(nil)
	_ contract.AttributeChangeNotifier = (*Binding)(nil)
	_ contract.FabricScopedState       = (*Binding)(nil)
	_ specserver.AttributeSetter       = (*Binding)(nil)
	_ specserver.CommandRegistrar      = (*Binding)(nil)
	_ specserver.EventEmitting         = (*Binding)(nil)
	_ specserver.BeforeWriteSetter     = (*Binding)(nil)
)

// readPlain returns the bindings list under a copy: every fabric's
// entries, as a read without a request behind it sees them.
func (b *Binding) readPlain(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case bindingAttrBinding:
		return b.entries(), true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return bindingInst.ReadGlobal(attrID)
	}
	return nil, false
}

// readScoped is MatterRead's read by its reader: a
// fabric-filtered read lists the accessing fabric's entries only; an
// unfiltered one, and a read without a request, list every fabric's (the
// struct carries no fabric-sensitive field). Mirrors matter.js's
// fabric-filtered list view (ListManager.ts FabricFilteredListProxyHandler).
func (b *Binding) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, request := subject.FabricView()
	if attrID != bindingAttrBinding || !request || !filtered {
		return b.readPlain(attrID) //nolint:contextcheck // MatterRead is the cluster-interface read without a request; it takes no ctx by contract
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := []bindingdef.TargetStruct{}
	for _, t := range b.bindings {
		if t.FabricIndex == fabric {
			out = append(out, t)
		}
	}
	return cloneTargets(out), true
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Binding.readScoped] for a reader its value depends on, and
// [Binding.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (b *Binding) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := b.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, b.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return b.readPlain(attrID)
}

// Entries returns every fabric's entries, in list order, under a copy —
// what matter.js's BindingServer registers with its manager when it starts
// (BindingServer.ts:120-126). It is bindingdef.Host's.
func (b *Binding) Entries() []bindingdef.TargetStruct { return b.entries() }

// entries returns every fabric's entries, in list order, under a copy.
func (b *Binding) entries() []bindingdef.TargetStruct {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cloneTargets(b.bindings)
}

// writeChanged applies the write, unchanged when the written entries are
// the ones the accessing fabric holds, in their order (the whole list for
// a local writer) — then nothing is committed or told, as matter.js
// commits and stores nothing for an equal value
// (packages/node/src/behavior/state/managed/Datasource.ts:1446-1457,
// :1479 at db021da0); only a save a fabric's drop still owes is made
// (R4-store-4001).
func (b *Binding) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != bindingAttrBinding {
		_, err := bindingInst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite(fmt.Errorf("core: Binding has no writable attribute 0x%04X", attrID), err)
	}
	// The accessing fabric is a peer's only: a subject that is neither a
	// peer nor the node itself has none (contract.Subject.FabricView).
	fabric, _, request := contract.SubjectOf(ctx).FabricView()
	if request && fabric == 0 {
		return false, spec.Errorf(contract.StatusUnsupportedAccess, "core: Binding is fabric-scoped; the session has no fabric")
	}
	list, err := bindingWriteList(value, fabric, request)
	if err != nil {
		return false, err
	}
	if request {
		for i := range list {
			list[i].FabricIndex = fabric
		}
	}
	// The entries held already, written again, change nothing and reach no
	// veto: the host's veto hears a change only ([specserver.WriteVeto.Check]).
	// The comparison is the one replace makes below.
	held := b.entries()
	if request {
		held = slices.DeleteFunc(held, func(t bindingdef.TargetStruct) bool { return t.FabricIndex != fabric })
	}
	if slices.EqualFunc(held, list, sameTarget) {
		// Nothing to commit, but a save a drop owes is made now, as in
		// replace's own equal branch: the saveOwed promise holds for every
		// write, the controller's unchanged one included (R4-store-4001).
		b.settleOwed(ctx)
		return false, nil
	}
	// The veto sees the written entries as they would be stored, the
	// accessing fabric stamped.
	if err := b.veto.Check(ctx, bindingAttrBinding, slices.Clone(list)); err != nil {
		return false, err
	}
	origin := contract.OriginFrom(ctx)
	if origin == contract.OriginUnknown {
		origin = contract.OriginControllerWrite // a local writer writes as a controller does
	}
	return b.replace(ctx, origin, func(before []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		if request {
			if err := b.fabricGoneLocked(ctx, fabric); err != nil {
				return nil, err
			}
		}
		after := list
		if request {
			held := slices.DeleteFunc(slices.Clone(before), func(t bindingdef.TargetStruct) bool { return t.FabricIndex != fabric })
			if slices.EqualFunc(held, list, sameTarget) {
				return before, nil // the fabric's entries as they are
			}
			after = append(slices.DeleteFunc(slices.Clone(before), func(t bindingdef.TargetStruct) bool { return t.FabricIndex == fabric }), list...)
		}
		// The table's bound, checked as connectedhomeip checks a write: the
		// list less the accessing fabric's entries plus the written ones
		// (src/app/clusters/bindings/BindingCluster.cpp:79-80 at 6170af84;
		// a list ADD arrives here as the whole list). A write that does not
		// grow the list is taken, so a list the host set past the bound
		// still shrinks. Before, the list took any number of entries
		// (review II, R2-P3-admin-04).
		if len(after) > bindingMaxEntries && len(after) > len(before) {
			return nil, spec.Errorf(contract.StatusResourceExhausted, "core: Binding: %d entries exceed the table's %d", len(after), bindingMaxEntries)
		}
		// A request's write is held to its fabric's share as well, when it
		// grows that share (bindingMaxEntriesPerFabric).
		if request && len(list) > bindingMaxEntriesPerFabric {
			held := 0
			for _, t := range before {
				if t.FabricIndex == fabric {
					held++
				}
			}
			if len(list) > held {
				return nil, spec.Errorf(contract.StatusResourceExhausted, "core: Binding: %d entries exceed a fabric's %d", len(list), bindingMaxEntriesPerFabric)
			}
		}
		return after, nil
	})
}

// MatterWrite replaces the bindings list. The value is the generated
// []bindingdef.TargetStruct the definition decodes, which is checked
// against the definition first (a refused value is
// CONSTRAINT_ERROR, as matter.js's schema decode answers it).
//
// The write is fabric-scoped. With a request behind it the accessing
// fabric arrives on ctx ([contract.SubjectOf]; the bridge stamps the
// session's subject on every write, bridge/receive_dispatch.go
// writeSubject): the write replaces that fabric's entries only, each
// stamped with the fabric index whatever it carried — matter.js injects
// the session's fabric into every written struct
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:461-467)
// — and a session without a fabric is refused with UNSUPPORTED_ACCESS
// (:246-249). Without a request (a local writer) the list is replaced as
// given.
//
// After the write commits, every [Binding.OnChange] observer is told the
// entries each fabric gained and lost, by [BindingKey]: a changed
// entry is one removed and one added (BindingServer.ts:127-157). A failed
// write tells nobody.
//
// It names the written attribute when [Binding.writeChanged] reports a change.
func (b *Binding) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := b.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// replace commits the list build makes of the current one: saved first,
// then stored, then told to the [Binding.OnChange] observers. An error of
// build is the write's, and changes nothing; so does a list equal to the
// current one, entry for entry, which is neither saved nor stored.
// changed reports whether the list was replaced.
func (b *Binding) replace(ctx context.Context, origin contract.Origin, build func(before []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error)) (changed bool, err error) {
	b.writeMu.Lock()
	b.mu.RLock()
	before := b.bindings
	b.mu.RUnlock()
	after, err := build(before)
	if err != nil {
		b.writeMu.Unlock()
		return false, err
	}
	if after == nil {
		after = []bindingdef.TargetStruct{}
	}
	if slices.EqualFunc(before, after, sameTarget) {
		// Nothing to commit; a save a drop owes is made now. Its failure
		// keeps it owed and is not this write's: the write changed
		// nothing (R3-store-3052).
		_ = b.settleOwedLocked(ctx, before)
		b.writeMu.Unlock()
		return false, nil
	}
	// The change is stored before it commits: a write the store refuses
	// changes nothing, as a matter.js transaction whose persistence fails
	// rolls back.
	if b.save != nil {
		if err := b.save(context.WithoutCancel(ctx), slices.Clone(after)); err != nil {
			b.writeMu.Unlock()
			return false, fmt.Errorf("core: Binding persist: %w", err)
		}
		b.saveOwed = false
	}
	b.mu.Lock()
	b.bindings = after
	b.mu.Unlock()
	b.writeMu.Unlock()
	b.notify(ctx, origin, before, after)
	return true, nil
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change
// of the Binding list — the only attribute the server holds — replacing
// every fabric's entries with the given ones (a []bindingdef.TargetStruct,
// checked against the definition),
// each keeping its FabricIndex, as a matter.js host sets the behavior's
// state (the list is the BindingBehavior's state; BindingServer.ts:120-158
// registers the entries it holds at initialize and diffs them at the end
// of each interaction). It is saved ([Binding.Persist]) and told
// to the [Binding.OnChange] observers like a write; there is no write
// veto. Any other attribute is refused ([specserver.ErrNotServed] or the
// definition's refusal).
//
// ctx is the host's, entered as [Binding.Persist] enters it; Save, the
// observers and the listeners see it.
func (b *Binding) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	var list []bindingdef.TargetStruct
	set := false
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if id != bindingAttrBinding {
			if _, err := bindingInst.CheckSet(id, values[id], nil); err != nil {
				return err
			}
			return fmt.Errorf("%w: matter: Binding attribute 0x%04X", specserver.ErrNotHeld, id)
		}
		l, err := bindingWriteList(values[id], 0, false)
		if err != nil {
			return fmt.Errorf("%w: %w", specserver.ErrInvalidValue, err)
		}
		list, set = l, true
	}
	if !set {
		return nil
	}
	_, err := b.replace(ctx, contract.OriginHostSet, func([]bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) { return list, nil })
	return err
}

// Handle implements [specserver.CommandRegistrar]. Binding has no command, so
// every handler is refused with [specserver.ErrNotAccepted].
func (b *Binding) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return b.host.Register(bindingInst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. Binding defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (b *Binding) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return b.events.EmitEvent(ctx, bindingInst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (b *Binding) SetMatterEventEmitter(emitter contract.EventEmitter) { b.events.SetEmitter(emitter) }

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write of the Binding list after it was decoded and checked
// and before it is saved or stored, with the written entries as they
// would be stored ([]bindingdef.TargetStruct, the accessing fabric stamped).
func (b *Binding) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	b.veto.Set(fn)
}

// MatterDropFabric implements [contract.FabricScopedState]: it drops a
// removed fabric's entries and tells the
// [Binding.OnChange] observers — matter.js limitNodeDataToAllowedFabrics
// strips a departed fabric's fabric-scoped attribute entries from every
// endpoint (packages/node/src/behavior/cluster/FabricScopedDataHandler.ts:
// 41-73, the filter at :62-68, and :114-123).
//
// A persisted list ([Binding.Persist]) is saved; the fabric is gone
// whether or not the save succeeds, so a failed save still drops the
// entries here (the Save function reports its own failure) and the save
// stays owed: the next drop of any index, or the next write, stores the
// list (R3-store-3052). The error is that save's. It is the one way a
// fabric's entries leave the server.
func (b *Binding) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	b.writeMu.Lock()
	b.mu.Lock()
	before := b.bindings
	after := slices.DeleteFunc(slices.Clone(before), func(t bindingdef.TargetStruct) bool { return t.FabricIndex == fabricIndex })
	if len(after) == len(before) {
		b.mu.Unlock()
		// Nothing of the index in memory; a save an earlier drop owes is
		// made now — the node drops an index again when a fabric is
		// installed at it (R3-store-3052).
		err := b.settleOwedLocked(ctx, before)
		b.writeMu.Unlock()
		if err != nil {
			return fmt.Errorf("core: Binding: owed save at dropping fabric %d: %w", fabricIndex, err)
		}
		return nil
	}
	b.bindings = after
	b.mu.Unlock()
	var err error
	if b.save != nil {
		if serr := b.save(context.WithoutCancel(ctx), slices.Clone(after)); serr != nil {
			err = fmt.Errorf("core: Binding: save after dropping fabric %d: %w", fabricIndex, serr)
			b.saveOwed = true
		} else {
			b.saveOwed = false
		}
	}
	b.writeMu.Unlock()
	b.notify(ctx, contract.OriginUnknown, before, after)
	return err
}

// settleOwed is settleOwedLocked for a caller that does not hold writeMu,
// against the list held now. Its failure keeps the save owed and is not the
// caller's: the write it runs for changed nothing.
func (b *Binding) settleOwed(ctx context.Context) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.RLock()
	list := b.bindings
	b.mu.RUnlock()
	_ = b.settleOwedLocked(ctx, list)
}

// settleOwedLocked stores list, the list in memory, when a drop owes its
// save, and clears the mark when the store took it. Caller holds writeMu.
func (b *Binding) settleOwedLocked(ctx context.Context, list []bindingdef.TargetStruct) error {
	if !b.saveOwed || b.save == nil {
		return nil
	}
	if err := b.save(context.WithoutCancel(ctx), slices.Clone(list)); err != nil {
		return err
	}
	b.saveOwed = false
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the entries.
func (b *Binding) MatterHeldFabrics() []datatype.FabricIndex {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return fabricsOf(b.bindings, func(t bindingdef.TargetStruct) datatype.FabricIndex { return t.FabricIndex })
}

// bindingWriteList converts a written value into the server's entries.
func bindingWriteList(value any, fabric datatype.FabricIndex, request bool) ([]bindingdef.TargetStruct, error) {
	// The generated decoder hands the list as spec.List (decodeAttrBinding);
	// the bridge's write path delivers it that way.
	if l, ok := value.(spec.List[bindingdef.TargetStruct]); ok {
		value = []bindingdef.TargetStruct(l)
	}
	switch v := value.(type) {
	case []bindingdef.TargetStruct:
		v = cloneTargets(v)
		if request {
			// The accessing fabric is the entries' fabric before the
			// definition judges them (AttributeWriteResponse.ts:461-467).
			for i := range v {
				v[i].FabricIndex = fabric
			}
		}
		if _, err := bindingInst.ValidateWrite(bindingAttrBinding, v, nil); err != nil {
			return nil, refusedWrite(errBindingWriteRefused, err)
		}
		return v, nil
	default:
		_, err := bindingInst.ValidateWrite(bindingAttrBinding, value, nil)
		return nil, refusedWrite(fmt.Errorf("core: Binding write expected []bindingdef.TargetStruct, got %T", value), err)
	}
}

// errBindingWriteRefused is the sentinel of a written value the definition
// refused.
var errBindingWriteRefused = errors.New("core: Binding write refused")

// fabricGoneLocked refuses a request's write of fabric when the node's
// fabric list does not hold the fabric — removed while the write was on
// its way, its removal's clear already run — or when the list cannot be
// read (fail closed): the write would otherwise be kept under a removed
// index (review II, R2-P6-store-1010, decision 158). A server without a
// source — neither [BindingConfig.Fabrics] nor [Binding.SetFabricSource]
// gave one — refuses every request write, persisted or not. writeMu is
// held.
func (b *Binding) fabricGoneLocked(ctx context.Context, fabric datatype.FabricIndex) error {
	src := b.fabricSource()
	if src == nil {
		return spec.Errorf(contract.StatusUnsupportedAccess, "core: Binding: no fabric source to check the write's fabric against")
	}
	listed, err := fabricListed(ctx, src, fabric)
	if err != nil {
		return spec.Errorf(contract.StatusFailure, "core: Binding: list fabrics: %w", err)
	}
	if !listed {
		return spec.Errorf(contract.StatusUnsupportedAccess, "core: Binding write for fabric %d, which no longer exists", fabric)
	}
	return nil
}

// A Binding refusal carries the IM status matter.js answers.

// OnChange registers fn to learn, after each committed write, the entries
// one fabric gained (added) and lost (removed) — called once per fabric
// whose entries changed, in ascending fabric order, outside the server's
// locks. It returns the function that removes the registration. Mirrors
// the interactionEnd reaction of matter.js's BindingServer, which diffs
// the list by BindingManager.entryKey and registers the added entries and
// unregisters the removed ones (BindingServer.ts:127-157). The entries
// are in the generated form; it is bindingdef.Host's. fn gets the
// change's context without its cancellation.
func (b *Binding) OnChange(fn func(ctx context.Context, fabricIndex datatype.FabricIndex, added, removed []bindingdef.TargetStruct)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	o := &bindingObserver{fn: fn}
	b.obsMu.Lock()
	b.observers = append(b.observers, o)
	b.obsMu.Unlock()
	return func() {
		b.obsMu.Lock()
		defer b.obsMu.Unlock()
		b.observers = slices.DeleteFunc(b.observers, func(x *bindingObserver) bool { return x == o })
	}
}

// notify diffs before and after by key per fabric and tells the
// observers, then the attribute listeners of a list that changed, from
// origin.
func (b *Binding) notify(ctx context.Context, origin contract.Origin, before, after []bindingdef.TargetStruct) {
	ctx = context.WithoutCancel(ctx) // the change is committed (concept v15, invariant I)
	b.obsMu.Lock()
	obs := slices.Clone(b.observers)
	b.obsMu.Unlock()
	diffs := diffBindings(before, after)
	for _, d := range diffs {
		for _, o := range obs {
			o.fn(ctx, d.fabric, cloneTargets(d.added), cloneTargets(d.removed))
		}
	}
	if len(diffs) > 0 {
		b.changes.NotifyFrom(ctx, origin, bindingAttrBinding)
	}
}

// bindingDiff is one fabric's change.
type bindingDiff struct {
	fabric         datatype.FabricIndex
	added, removed []bindingdef.TargetStruct
}

// diffBindings returns, per fabric in ascending order, the entries of
// after whose key before lacks and the entries of before whose key after
// lacks — BindingServer.ts:132-148.
func diffBindings(before, after []bindingdef.TargetStruct) []bindingDiff {
	keys := func(l []bindingdef.TargetStruct) map[string]bool {
		m := make(map[string]bool, len(l))
		for _, t := range l {
			m[BindingKey(t)] = true
		}
		return m
	}
	oldKeys, newKeys := keys(before), keys(after)
	byFabric := map[datatype.FabricIndex]*bindingDiff{}
	at := func(f datatype.FabricIndex) *bindingDiff {
		d := byFabric[f]
		if d == nil {
			d = &bindingDiff{fabric: f}
			byFabric[f] = d
		}
		return d
	}
	seen := map[string]bool{}
	for _, t := range after {
		k := BindingKey(t)
		if !oldKeys[k] && !seen[k] {
			seen[k] = true
			d := at(t.FabricIndex)
			d.added = append(d.added, t)
		}
	}
	for _, t := range before {
		k := BindingKey(t)
		if !newKeys[k] && !seen[k] {
			seen[k] = true
			d := at(t.FabricIndex)
			d.removed = append(d.removed, t)
		}
	}
	out := make([]bindingDiff, 0, len(byFabric))
	for _, d := range byFabric {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b bindingDiff) int { return int(a.fabric) - int(b.fabric) })
	return out
}

// MatterInvoke always rejects — Binding has no commands.
func (b *Binding) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: Binding has no commands (got 0x%02X)", cmdID)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the subscribe-able attributes.
func (b *Binding) MatterDescribe() contract.ClusterDescription {
	d := bindingInst.MatterDescribe()
	d.ID = bindingClusterID
	d.FilteredRead = true
	d.Reportable = []datatype.AttributeID{bindingAttrBinding}
	return d
}

// The host methods the typed server's Host returns (brief CK-2).
var _ bindingdef.Host = (*Binding)(nil)
