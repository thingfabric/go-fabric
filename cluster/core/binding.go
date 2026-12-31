// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements

	// writeMu serialises the list's changes with their persistence, so the
	// saves land in the order the changes commit; mu guards the list for
	// readers, which a save never blocks.
	writeMu sync.Mutex
	// mu guards bindings. A change holds writeMu too, so the holder of
	// writeMu reads the list without mu.
	mu       sync.RWMutex
	bindings []bindingdef.TargetStruct
	save     func(context.Context, []bindingdef.TargetStruct) error
	// saveOwed marks a list in memory the store does not hold: a removed
	// fabric's drop whose save failed. The next drop (of any index, also
	// one that finds nothing) and the next write that is not refused (also
	// one that changes nothing) store the list, so a restart does not
	// restore the removed fabric's entries. Guarded by writeMu.
	saveOwed bool
	// fabrics is BindingConfig.Fabrics or SetFabricSource's source, set
	// without writeMu (fabricSourceBox).
	fabrics atomic.Pointer[fabricSourceBox]

	// observers are the [Binding.OnChange] registrations.
	observers observe.ContextListeners[bindingDiff]

	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto
	// changes tells the host's listeners (device.Device.OnChanged) and the
	// bridge's of each change of the list, with its origin.
	changes cluster.AttributeChanges

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// BindingKey is the entry's stable identity: fabric index, node, group,
// endpoint and cluster joined by "/", an absent field empty. Mirrors matter.js
// BindingManager.entryKey (packages/node/src/behaviors/binding/
// BindingManager.ts:697-701 at 2fc8945be), the key BindingServer diffs the list by and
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

// bindingEntry is an entry by value: two entries are the same one when
// their bindingEntry are equal. [BindingKey] writes the same fields.
type bindingEntry struct {
	fabric   datatype.FabricIndex
	node     optional[datatype.NodeID]
	group    optional[datatype.GroupID]
	endpoint optional[datatype.EndpointNumber]
	cluster  optional[datatype.ClusterID]
}

// optional is what an optional field holds, by value.
type optional[T comparable] struct {
	value   T
	present bool
}

func optionalOf[T comparable](p *T) optional[T] {
	if p == nil {
		return optional[T]{}
	}
	return optional[T]{*p, true}
}

func bindingEntryOf(t bindingdef.TargetStruct) bindingEntry {
	return bindingEntry{t.FabricIndex, optionalOf(t.Node), optionalOf(t.Group), optionalOf(t.Endpoint), optionalOf(t.Cluster)}
}

// sameTargets reports whether a and b are the same entries in the same
// order.
func sameTargets(a, b []bindingdef.TargetStruct) bool {
	return slices.EqualFunc(a, b, func(x, y bindingdef.TargetStruct) bool { return bindingEntryOf(x) == bindingEntryOf(y) })
}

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
	bindingClusterID = bindingdef.ClusterID

	bindingAttrBinding = bindingdef.AttrBinding
)

// bindingMaxEntries bounds the Binding list of a server, every fabric's
// entries together: connectedhomeip's table size
// Binding::Table::kMaxBindingEntries, CHIP_CONFIG_MAX_BINDING_ENTRIES_PER_FABRIC
// (4) times CHIP_CONFIG_MAX_FABRICS (16)
// (src/app/clusters/bindings/binding-table.h:135-136,
// src/lib/core/CHIPConfig.h:1149 and CHIPConfig.h:799 at 043d5633). connectedhomeip's
// table is the node's; this bound is each endpoint's server's. The
// definition gives the list no maximum (constraint "desc", matter.js
// packages/model/src/standard/elements/binding.element.ts:23 at 2fc8945be).
const bindingMaxEntries = 4 * 16

// bindingMaxEntriesPerFabric bounds one fabric's share of the list, beside
// the total: a fabric's Manage subject that filled the whole table would
// leave every other fabric's write ResourceExhausted. Neither reference
// bounds a fabric's share — connectedhomeip checks the table's total
// alone (BindingCluster.cpp:101-102), matter.js has no bound — so this is
// ahead of both. A quarter of the table: four fabrics at their full share
// fill it.
const bindingMaxEntriesPerFabric = bindingMaxEntries / 4

// bindingInst is the definition (cluster/spec/binding, ADR 0013, from
// matter.js binding.element.ts): the attribute list and the status of a
// write to anything but Binding come from it, and every written list is
// checked against it.
var bindingInst = derived(bindingdef.Definition, specserver.Selection{})

// NewBinding returns a Binding cluster server: an empty list, or the one
// cfg.Load restores, kept through cfg.Save and checked against
// cfg.Fabrics ([Binding.Persist]); the zero config keeps the list in
// memory and has no fabric source yet.
func NewBinding(cfg BindingConfig) (*Binding, error) {
	if err := versiondef.Check(cfg.Version, "core.BindingConfig"); err != nil {
		return nil, err
	}
	inst, err := bindingInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	b := &Binding{profile: cfg.Version, inst: inst, bindings: []bindingdef.TargetStruct{}}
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
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	// closed, persisted or not. nil keeps a source
	// [Binding.SetFabricSource] gave.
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
	var told *cluster.Storing
	defer func() { endHold(told) }() // once writeMu is free
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	var stored []bindingdef.TargetStruct
	if cfg.Load != nil {
		var err error
		if stored, err = cfg.Load(ctx); err != nil {
			return fmt.Errorf("core: Binding restore: %w", err)
		}
	}
	b.save = cfg.Save
	if cfg.Fabrics != nil {
		b.fabrics.Store(&fabricSourceBox{cfg.Fabrics})
	}
	if stored != nil {
		told = b.setLocked(ctx, contract.OriginHostSet, cloneTargets(stored))
		b.saveOwed = false // memory is the store's list again
	}
	return nil
}

// SetFabricSource gives the server the node's fabric list a request's
// write is checked against ([BindingConfig.Fabrics] without Persist's
// restore and store): the endpoint assembler hands its
// [endpoint.Config.Fabrics] to every Binding it serves. A server without
// a source refuses every request write — fail closed.
func (b *Binding) SetFabricSource(src FabricSource) {
	b.fabrics.Store(&fabricSourceBox{src})
}

// fabricSourceBox holds a [FabricSource] for an atomic.Pointer: the
// assembler sets it on every ClusterServers call, and it must not wait
// behind a write's store call.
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

// SettleChanges implements [contract.ChangeSettler].
func (b *Binding) SettleChanges(ctx context.Context) { b.changes.SettleChanges(ctx) }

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
		return b.inst.ReadGlobal(attrID)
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
	return bindingWriter{fabric: fabric, request: true}.own(b.entries()), true
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Binding.readScoped] for a reader its value depends on, and
// [Binding.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (b *Binding) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := b.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, b.profile, b.MatterDescribe().ID, attrID) {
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
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673,
// :1695 at 2fc8945be); only a save a fabric's drop still owes is made.
func (b *Binding) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != bindingAttrBinding {
		_, err := b.inst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite(fmt.Errorf("core: Binding has no writable attribute 0x%04X", attrID), err)
	}
	// The accessing fabric is a peer's only: a subject that is neither a
	// peer nor the node itself has none (contract.Subject.FabricView).
	fabric, _, request := contract.SubjectOf(ctx).FabricView()
	if request && fabric == 0 {
		return false, spec.Errorf(contract.StatusUnsupportedAccess, "core: Binding is fabric-scoped; the session has no fabric")
	}
	w := bindingWriter{inst: b.inst, fabric: fabric, request: request}
	list, err := w.decode(value)
	if err != nil {
		return false, err
	}
	// The entries held already, written again, change nothing and reach no
	// veto: the host's veto hears a change only ([specserver.WriteVeto.Check]).
	if sameTargets(w.own(b.entries()), list) {
		// Nothing to commit, but a save a drop owes is made now, as in
		// replace's own equal branch: the saveOwed promise holds for every
		// write, the controller's unchanged one included.
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		_ = b.settleOwedLocked(ctx) // stays owed, and is not this write's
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
		return w.apply(before, list)
	})
}

// bindingWriter is who writes the list: a request of fabric, whose entries
// alone it reads and replaces, or, without a request, the node itself,
// whose list is the whole one.
type bindingWriter struct {
	inst    *specserver.Elements
	fabric  datatype.FabricIndex
	request bool
}

// owns reports whether t is one of the entries the writer replaces.
func (w bindingWriter) owns(t bindingdef.TargetStruct) bool {
	return !w.request || t.FabricIndex == w.fabric
}

// own is the writer's part of l, a new list.
func (w bindingWriter) own(l []bindingdef.TargetStruct) []bindingdef.TargetStruct {
	return slices.DeleteFunc(slices.Clone(l), func(t bindingdef.TargetStruct) bool { return !w.owns(t) })
}

// apply is before with the writer's entries replaced by list, behind the
// others; before itself when the writer holds exactly list.
func (w bindingWriter) apply(before, list []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
	own := w.own(before)
	if sameTargets(own, list) {
		return before, nil
	}
	after := append(slices.DeleteFunc(slices.Clone(before), w.owns), list...)
	// The table's bound, checked as connectedhomeip checks a write: the
	// list less the accessing fabric's entries plus the written ones
	// (src/app/clusters/bindings/BindingCluster.cpp:101-102 at 043d5633;
	// a list ADD arrives here as the whole list). A write that does not
	// grow the list is taken, so a list the host set past the bound
	// still shrinks. Before, the list took any number of entries.
	if len(after) > bindingMaxEntries && len(after) > len(before) {
		return nil, spec.Errorf(contract.StatusResourceExhausted, "core: Binding: %d entries exceed the table's %d", len(after), bindingMaxEntries)
	}
	// A request's write is held to its fabric's share as well, when it
	// grows that share (bindingMaxEntriesPerFabric).
	if w.request && len(list) > bindingMaxEntriesPerFabric && len(list) > len(own) {
		return nil, spec.Errorf(contract.StatusResourceExhausted, "core: Binding: %d entries exceed a fabric's %d", len(list), bindingMaxEntriesPerFabric)
	}
	return after, nil
}

// decode is a written value as the server's entries, each of the writer's
// fabric, checked against the definition.
func (w bindingWriter) decode(value any) ([]bindingdef.TargetStruct, error) {
	// The generated decoder hands the list as spec.List (decodeAttrBinding).
	if l, ok := value.(spec.List[bindingdef.TargetStruct]); ok {
		value = []bindingdef.TargetStruct(l)
	}
	list, ok := value.([]bindingdef.TargetStruct)
	if !ok {
		_, err := w.inst.ValidateWrite(bindingAttrBinding, value, nil)
		return nil, refusedWrite(fmt.Errorf("core: Binding write expected []bindingdef.TargetStruct, got %T", value), err)
	}
	list = cloneTargets(list)
	if w.request {
		// The accessing fabric is the entries' fabric before the
		// definition judges them (AttributeWriteResponse.ts:477-484).
		for i := range list {
			list[i].FabricIndex = w.fabric
		}
	}
	if _, err := w.inst.ValidateWrite(bindingAttrBinding, list, nil); err != nil {
		return nil, refusedWrite(errBindingWriteRefused, err)
	}
	return list, nil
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
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484)
// — and a session without a fabric is refused with UNSUPPORTED_ACCESS
// (:255-258). Without a request (a local writer) the list is replaced as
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
	st, err := b.store(ctx, origin, build)
	if st == nil {
		return false, err
	}
	st.Unlock()
	return true, nil
}

// store is replace's save and store; the hold it returns, whose locks are
// free, tells the change when it ends. nil when nothing changed.
func (b *Binding) store(ctx context.Context, origin contract.Origin, build func(before []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error)) (*cluster.Storing, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	before := b.bindings
	after, err := build(before)
	if err != nil {
		return nil, err
	}
	if after == nil {
		after = []bindingdef.TargetStruct{}
	}
	if sameTargets(before, after) {
		// Nothing to commit; a save a drop owes is made now. Its failure
		// keeps it owed and is not this write's: the write changed
		// nothing.
		_ = b.settleOwedLocked(ctx)
		return nil, nil
	}
	// The change is stored before it commits: a write the store refuses
	// changes nothing, as a matter.js transaction whose persistence fails
	// rolls back.
	if err := b.saveLocked(ctx, after); err != nil {
		return nil, fmt.Errorf("core: Binding persist: %w", err)
	}
	return b.setLocked(ctx, origin, after), nil
}

// setLocked makes l the list and queues the change from origin: the
// [Binding.OnChange] observers' differences, by key and fabric, then the
// attribute's; the entries held already, in their order, are none. The hold it
// returns, whose lock is free, tells it when it ends; the caller holds writeMu
// and ends it after.
func (b *Binding) setLocked(ctx context.Context, origin contract.Origin, l []bindingdef.TargetStruct) *cluster.Storing {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := b.bindings
	b.bindings = l
	st := b.changes.Locked(&b.mu)
	if sameTargets(before, l) {
		return st
	}
	if diffs := diffBindings(before, l); len(diffs) > 0 {
		st.Then(func() {
			for _, d := range diffs {
				b.observers.Emit(ctx, nil, observerPanic, "binding_changed", d)
			}
		})
	}
	st.NotifyValues(ctx, origin, []contract.AttributeValue{{ID: bindingAttrBinding, New: cloneTargets(l), Old: cloneTargets(before), HasOld: true}})
	return st
}

// saveLocked saves l, when the server saves at all; then no save is owed.
// The caller holds writeMu.
func (b *Binding) saveLocked(ctx context.Context, l []bindingdef.TargetStruct) error {
	if b.save == nil {
		return nil
	}
	if err := b.save(context.WithoutCancel(ctx), slices.Clone(l)); err != nil {
		return err
	}
	b.saveOwed = false
	return nil
}

// settleOwedLocked saves the list in memory when a drop owes its save. The
// caller holds writeMu.
func (b *Binding) settleOwedLocked(ctx context.Context) error {
	if !b.saveOwed {
		return nil
	}
	return b.saveLocked(ctx, b.bindings)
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
			if _, err := b.inst.CheckSet(id, values[id], nil); err != nil {
				return err
			}
			return fmt.Errorf("%w: matter: Binding attribute 0x%04X", specserver.ErrNotHeld, id)
		}
		l, err := bindingWriter{inst: b.inst}.decode(values[id])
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
	return b.host.Register(b.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. Binding defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (b *Binding) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return b.events.EmitEvent(ctx, b.inst, eventID, data)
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
// list. The error is that save's. It is the one way a fabric's entries
// leave the server.
func (b *Binding) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	st, err := b.drop(ctx, fabricIndex)
	endHold(st)
	return err
}

// drop is MatterDropFabric's change of the list and its save; the hold it
// returns, whose locks are free, tells the change, saved or not, when it
// ends. nil when the list held none of the fabric's.
func (b *Binding) drop(ctx context.Context, fabricIndex datatype.FabricIndex) (*cluster.Storing, error) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	before := b.bindings
	after := slices.DeleteFunc(slices.Clone(before), bindingWriter{fabric: fabricIndex, request: true}.owns)
	if len(after) == len(before) {
		// Nothing of the index in memory; a save an earlier drop owes is
		// made now — the node drops an index again when a fabric is
		// installed at it.
		if err := b.settleOwedLocked(ctx); err != nil {
			return nil, fmt.Errorf("core: Binding: owed save at dropping fabric %d: %w", fabricIndex, err)
		}
		return nil, nil
	}
	st := b.setLocked(ctx, contract.OriginUnknown, after)
	b.saveOwed = b.save != nil
	if err := b.saveLocked(ctx, after); err != nil {
		return st, fmt.Errorf("core: Binding: save after dropping fabric %d: %w", fabricIndex, err)
	}
	return st, nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the entries.
func (b *Binding) MatterHeldFabrics() []datatype.FabricIndex {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return fabricsOf(b.bindings, func(t bindingdef.TargetStruct) datatype.FabricIndex { return t.FabricIndex })
}

// errBindingWriteRefused is the sentinel of a written value the definition
// refused.
var errBindingWriteRefused = errors.New("core: Binding write refused")

// fabricGoneLocked refuses a request's write of fabric when the node's
// fabric list does not hold the fabric — removed while the write was on
// its way, its removal's clear already run — or when the list cannot be
// read (fail closed): the write would otherwise be kept under a removed
// index. A server without a source — neither [BindingConfig.Fabrics] nor
// [Binding.SetFabricSource] gave one — refuses every request write,
// persisted or not. writeMu is held.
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
	return b.observers.Add(func(ctx context.Context, d bindingDiff) {
		fn(ctx, d.fabric, cloneTargets(d.added), cloneTargets(d.removed))
	})
}

// bindingDiff is one fabric's change.
type bindingDiff struct {
	fabric         datatype.FabricIndex
	added, removed []bindingdef.TargetStruct
}

// diffBindings returns, per fabric in ascending order, the entries of
// after that before lacks and the entries of before that after lacks —
// BindingServer.ts:132-148.
func diffBindings(before, after []bindingdef.TargetStruct) []bindingDiff {
	diffs := map[datatype.FabricIndex]bindingDiff{}
	for _, t := range onlyIn(after, before) {
		d := diffs[t.FabricIndex]
		d.added = append(d.added, t)
		diffs[t.FabricIndex] = d
	}
	for _, t := range onlyIn(before, after) {
		d := diffs[t.FabricIndex]
		d.removed = append(d.removed, t)
		diffs[t.FabricIndex] = d
	}
	out := make([]bindingDiff, 0, len(diffs))
	for _, fabric := range slices.Sorted(maps.Keys(diffs)) {
		d := diffs[fabric]
		d.fabric = fabric
		out = append(out, d)
	}
	return out
}

// onlyIn is the entries of l that other lacks, each once, in l's order.
func onlyIn(l, other []bindingdef.TargetStruct) []bindingdef.TargetStruct {
	seen := make(map[bindingEntry]bool, len(l)+len(other))
	for _, t := range other {
		seen[bindingEntryOf(t)] = true
	}
	var out []bindingdef.TargetStruct
	for _, t := range l {
		if e := bindingEntryOf(t); !seen[e] {
			seen[e] = true
			out = append(out, t)
		}
	}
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
	d := b.inst.MatterDescribe()
	d.ID = bindingClusterID
	d.FilteredRead = true
	d.Reportable = []datatype.AttributeID{bindingAttrBinding}
	return d
}

// The host methods the typed server's Host returns.
var _ bindingdef.Host = (*Binding)(nil)
