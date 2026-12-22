// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// ScenesManagement (0x0062) — a port of matter.js
// packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts.
//
// The scene table, the per-fabric scene info and the attribute capture and
// recall follow matter.js: SceneNames is the only feature, the table holds
// SceneTableSize (128) entries with a per-fabric capacity of
// min((SceneTableSize-1)/2, 253), a scene's group must be 0 or a group with
// a GroupKeyMap entry on the fabric, StoreScene captures the scene-able
// ("S" quality) attributes of the endpoint's other clusters, RecallScene
// applies them through those clusters' commands. The cluster servers are
// rebuilt per dispatch, so the table lives in a ScenesState the endpoint
// keeps.

// Cluster ID, revision, attributes and commands: the generated
// definition's (cluster/spec/scenesmanagement, ADR 0013, from matter.js
// scenes-management.element.ts). The attribute and command lists,
// FeatureMap, ClusterRevision, the invoke privileges and the statuses of a
// refused write come from it as well, and so do the requests; the scene
// table is this package's ScenesState.
const (
	scenesClusterRevision   = scenesdef.Revision
	scenesFeatureSceneNames = uint32(scenesdef.FeatureSceneNames)

	scenesAttrSceneTableSize  = scenesdef.AttrSceneTableSize
	scenesAttrFabricSceneInfo = scenesdef.AttrFabricSceneInfo

	scenesCmdAddScene           = scenesdef.CmdAddScene
	scenesCmdViewScene          = scenesdef.CmdViewScene
	scenesCmdRemoveScene        = scenesdef.CmdRemoveScene
	scenesCmdRemoveAllScenes    = scenesdef.CmdRemoveAllScenes
	scenesCmdStoreScene         = scenesdef.CmdStoreScene
	scenesCmdRecallScene        = scenesdef.CmdRecallScene
	scenesCmdGetSceneMembership = scenesdef.CmdGetSceneMembership
	scenesCmdCopyScene          = scenesdef.CmdCopyScene

	// scenesDefaultTableSize is matter.js's default SceneTableSize
	// (ScenesManagementServer.ts initialize).
	scenesDefaultTableSize uint16 = 128
	// scenesUndefinedSceneID / scenesUndefinedGroup mark "no current scene".
	scenesUndefinedSceneID uint8  = 0xFF
	scenesMaxSceneID       uint8  = 254
	scenesMaxTransition    uint32 = 60000000
	scenesMaxNameLength           = 16
)

// SceneAttributeValue is one stored scene-able attribute value. Null marks
// a nullable attribute's null; otherwise Unsigned or Signed carries it.
type SceneAttributeValue struct {
	AttributeID datatype.AttributeID `json:"a"`
	Null        bool                 `json:"n,omitempty"`
	Signed      bool                 `json:"s,omitempty"`
	Unsigned    uint64               `json:"u,omitempty"`
	Int         int64                `json:"i,omitempty"`
}

// SceneClusterValues is the stored values of one cluster.
type SceneClusterValues struct {
	ClusterID datatype.ClusterID    `json:"c"`
	Values    []SceneAttributeValue `json:"v"`
}

// SceneEntry is one scene table entry (matter.js ScenesTableEntry).
type SceneEntry struct {
	FabricIndex    datatype.FabricIndex `json:"f"`
	GroupID        datatype.GroupID     `json:"g"`
	SceneID        uint8                `json:"s"`
	Name           string               `json:"name,omitempty"`
	TransitionTime uint32               `json:"t"`
	Values         []SceneClusterValues `json:"values"`
}

// SceneInfoStruct is one entry of FabricSceneInfo (§1.4.7.2).
type SceneInfoStruct struct {
	SceneCount        uint8
	CurrentScene      uint8
	CurrentGroup      datatype.GroupID
	SceneValid        bool
	RemainingCapacity uint8
	FabricIndex       datatype.FabricIndex
}

// ScenesState is an endpoint's scene table and scene info: the server is
// rebuilt per dispatch, the state outlives it. A state built over a store
// ([ScenesStateConfig].Load and Save) loads the table from it and stores every
// change with the change: a change a controller's scene command makes is
// stored before it is served, and a refused store answers FAILURE with the
// previous table kept (store/doc.go, the store-error rule); a change that
// is the consequence of another — a group's or a fabric's removal, the
// global scene OffWithEffect stores — is kept and stored again with the
// next change. A table the store could not load stays unloaded: every
// scene command answers FAILURE and nothing is stored until a load
// succeeds, so a failed load never lets a save write over the stored
// table. [NewScenesState] and [LoadScenesState] build a state over a
// Persist callback that cannot refuse.
type ScenesState struct {
	// mu guards current, valid, table, loaded, dirty and pending.
	mu    sync.Mutex
	table []SceneEntry
	// current is the scene each fabric made current last; valid is the
	// fabric whose current scene still holds, 0 for none (matter.js
	// monitorSceneAttributesForFabric).
	current   map[datatype.FabricIndex]sceneRef
	valid     datatype.FabricIndex
	tableSize uint16
	// load reads the stored table, nil for a state built loaded; save
	// stores one, nil for none.
	load func(context.Context) ([]byte, error)
	save func(context.Context, []byte) error
	// loaded reports that the table is the stored one; dirty that a
	// consequence's store was refused and the next save owes it; pending
	// are the consequences that reached an unloaded table, applied after
	// its load.
	loaded  bool
	dirty   bool
	pending []scenesPending
	// changes carries FabricSceneInfo change reports: matter.js keeps
	// fabricSceneInfo as behavior state, so every change to a count, the
	// current scene or its validity reaches subscribers.
	changes cluster.AttributeChanges
	// log is ScenesStateConfig.Logger; nil logs to slog.Default().
	log *slog.Logger
}

// sceneRef names a scene of a fabric.
type sceneRef struct {
	group datatype.GroupID
	scene uint8
}

// is matches the entry of fabric's scene r.
func (r sceneRef) is(fabric datatype.FabricIndex) func(SceneEntry) bool {
	return func(e SceneEntry) bool {
		return e.FabricIndex == fabric && e.GroupID == r.group && e.SceneID == r.scene
	}
}

// update runs f under mu and reports FabricSceneInfo, once mu is released,
// when f changed what a read of it answers.
func (st *ScenesState) update(ctx context.Context, f func()) {
	changed := func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		entries, before := len(st.table), st.infos()
		f()
		// A fabric without an info of its own answers the free entries of
		// the table: its length counts as well.
		return len(st.table) != entries || !maps.Equal(st.infos(), before)
	}()
	if changed {
		st.changes.Notify(ctx, scenesAttrFabricSceneInfo)
	}
}

// infos is the FabricSceneInfo entry of every fabric that has a scene or a
// current one. Caller holds mu.
func (st *ScenesState) infos() map[datatype.FabricIndex]SceneInfoStruct {
	out := make(map[datatype.FabricIndex]SceneInfoStruct, len(st.current))
	for _, fabric := range st.fabrics() {
		out[fabric] = st.infoOf(fabric)
	}
	return out
}

// fabrics are the fabrics that have a scene or a current one. Caller holds
// mu.
func (st *ScenesState) fabrics() []datatype.FabricIndex {
	out := fabricsOf(st.table, func(e SceneEntry) datatype.FabricIndex { return e.FabricIndex })
	for f := range st.current {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// logger is the state's logger: ScenesStateConfig.Logger, the process
// default when nil.
func (st *ScenesState) logger() *slog.Logger {
	if st.log != nil {
		return st.log
	}
	return slog.Default()
}

// scenesPending is a consequence waiting for the table to load. It replaces
// the earlier ones its key makes redundant ([scenesKey.replaces]), so
// repeated consequences while the load fails do not grow the list (review
// II, R2-P6-store-1202, R4-bound-4153).
type scenesPending struct {
	key   scenesKey
	apply func()
}

// scenesKey names a consequence: what it does to which scenes of a fabric.
type scenesKey struct {
	kind   scenesKind
	fabric datatype.FabricIndex
	group  datatype.GroupID // of scenesRemoveGroup
}

type scenesKind uint8

const (
	scenesStoreGlobal  scenesKind = iota // the fabric's global scene is stored
	scenesRemoveGroup                    // the scenes of one group are removed
	scenesRemoveFabric                   // all scenes of the fabric are removed
)

// replaces reports whether the consequence k makes old redundant: the same
// one, which it repeats — a global scene's store overwrites the scene whole —
// or any of a fabric whose scenes k removes.
func (k scenesKey) replaces(old scenesKey) bool {
	return k == old || k.kind == scenesRemoveFabric && k.fabric == old.fabric
}

// ScenesStateConfig is where a [ScenesState] keeps its table: Load and
// Save over a store, Persist as a callback that takes each change, or
// neither — the table in memory. Load and Persist exclude each other.
type ScenesStateConfig struct {
	// Load reads the stored table (nil for none), returning the store's
	// error. The table is loaded before the first scene command, read or
	// change needs it; one the store refuses to load is loaded again
	// before the next, and until a load succeeds the state is unloaded
	// (see [ScenesState]). A stored table that does not decode loads as
	// empty, and the next change replaces it.
	Load func(context.Context) ([]byte, error)
	// Save stores a table, returning the store's error.
	Save func(context.Context, []byte) error
	// Persist takes each changed table, for a state without a store to
	// load from ([LoadScenesState] restores one); it cannot fail. ctx is
	// the change's — a command's, a fabric removal's — without its
	// cancellation, as Save's.
	Persist func(ctx context.Context, table []byte)
	// Logger receives the state's diagnostics; nil logs to
	// slog.Default().
	Logger *slog.Logger
}

// NewScenesState returns an empty state kept as cfg says.
func NewScenesState(cfg ScenesStateConfig) (*ScenesState, error) {
	if cfg.Persist != nil && (cfg.Load != nil || cfg.Save != nil) {
		return nil, errors.New("core: ScenesState: Persist excludes Load and Save")
	}
	if cfg.Load != nil {
		return &ScenesState{current: map[datatype.FabricIndex]sceneRef{}, tableSize: scenesDefaultTableSize, load: cfg.Load, save: cfg.Save, log: cfg.Logger}, nil
	}
	st := &ScenesState{current: map[datatype.FabricIndex]sceneRef{}, tableSize: scenesDefaultTableSize, loaded: true, save: cfg.Save, log: cfg.Logger}
	if persist := cfg.Persist; persist != nil {
		st.save = func(ctx context.Context, data []byte) error {
			persist(ctx, data)
			return nil
		}
	}
	return st, nil
}

// LoadScenesState restores a state from data a Persist callback received,
// kept as cfg says: cfg.Persist takes the later tables and cfg.Logger the
// diagnostics, among them what the restore holds to the rules. data is the
// table, so a cfg with Load or Save is refused.
func LoadScenesState(data []byte, cfg ScenesStateConfig) (*ScenesState, error) {
	if cfg.Load != nil || cfg.Save != nil {
		return nil, errors.New("core: LoadScenesState: data is the table; Load and Save are NewScenesState's")
	}
	s, err := NewScenesState(cfg)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, &s.table); err != nil {
		return s, fmt.Errorf("core: ScenesManagement: restore scene table: %w", err)
	}
	s.table = s.validTable(s.table)
	return s, nil
}

// validTable holds a restored table to the rules a scene command is held
// to: an entry whose (fabric, group, scene) an earlier entry holds is
// dropped, the entries beyond SceneTableSize too, and a name longer than
// 16 bytes in UTF-8 is cut to it between two runes — a name stored while
// the bound counted UTF-16 units can be longer. What it drops or cuts is
// logged (review II, R2-P6-store-1212). The cut mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:124-163 at
// effbe2151 (shortenStoredStrings, Bytes.truncateUtf8 at load, #4995).
func (st *ScenesState) validTable(table []SceneEntry) []SceneEntry {
	type key struct {
		f datatype.FabricIndex
		g datatype.GroupID
		s uint8
	}
	seen := make(map[key]bool, len(table))
	out := table[:0]
	duplicates, beyond, cut := 0, 0, 0
	for _, e := range table {
		k := key{e.FabricIndex, e.GroupID, e.SceneID}
		switch {
		case seen[k]:
			duplicates++
			continue
		case len(out) >= int(st.tableSize):
			beyond++
			continue
		}
		seen[k] = true
		if name := truncateUTF8(e.Name, scenesMaxNameLength); name != e.Name {
			e.Name = name
			cut++
		}
		out = append(out, e)
	}
	if duplicates+beyond+cut > 0 {
		st.logger().Warn("core: ScenesManagement: stored scene table held to the rules",
			"duplicates_dropped", duplicates, "beyond_table_size_dropped", beyond, "names_cut", cut)
	}
	return out
}

// ensureLoaded loads the stored table when the state is not loaded; nil
// reports it loaded. A load the store refuses returns its cause wrapped
// in errScenesNotLoaded, logged once per failed load (review #115). A
// stored table that does not decode loads as empty, with a warning: the
// next change replaces it, and the loss is otherwise invisible. The
// consequences that reached the unloaded table are applied to the loaded
// one and stored; a store that refuses them is logged and owed (dirty).
// Caller holds mu.
func (st *ScenesState) ensureLoaded(ctx context.Context) error {
	if st.loaded {
		return nil
	}
	if st.load == nil {
		st.loaded = true
		return nil
	}
	data, err := st.load(context.WithoutCancel(ctx))
	if err != nil {
		st.logger().WarnContext(ctx, "core: ScenesManagement: the store did not load the scene table", "err", err)
		return fmt.Errorf("%w: %w", errScenesNotLoaded, err)
	}
	st.table = nil
	if len(data) > 0 {
		if err := json.Unmarshal(data, &st.table); err != nil {
			st.logger().WarnContext(ctx, "core: ScenesManagement: the stored scene table does not decode; it loads as empty and the next change replaces it",
				"err", err)
			st.table = nil
		}
	}
	st.table = st.validTable(st.table)
	st.loaded = true
	if len(st.pending) > 0 {
		for _, p := range st.pending {
			p.apply()
		}
		st.pending = nil
		if err := st.storeOwing(ctx); err != nil {
			st.logger().WarnContext(ctx, "core: ScenesManagement: the store refused the scene table changes that waited for its load; they are kept and stored with the next change",
				"err", err)
		}
	}
	return nil
}

// ready loads the table when it is not loaded; nil reports it loaded
// ([ScenesState.ensureLoaded]).
func (st *ScenesState) ready(ctx context.Context) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.ensureLoaded(ctx)
}

// loadReporting is ready for a request: what the load brought is reported.
func (st *ScenesState) loadReporting(ctx context.Context) (err error) {
	st.update(ctx, func() { err = st.ensureLoaded(ctx) })
	return err
}

// entry is fabric's scene r.
func (st *ScenesState) entry(fabric datatype.FabricIndex, r sceneRef) (e SceneEntry, ok bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if i := st.indexOf(fabric, r); i != -1 {
		return st.table[i], true
	}
	return SceneEntry{}, false
}

// isLoaded reports whether the table is loaded, without loading it: the
// read path's view, which does no store I/O (review #116).
func (st *ScenesState) isLoaded() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.loaded || st.load == nil
}

// fabricCapacity is matter.js #fabricSceneCapacity.
func (st *ScenesState) fabricCapacity() int {
	return min((int(st.tableSize)-1)/2, 253)
}

func (st *ScenesState) indexOf(fabric datatype.FabricIndex, r sceneRef) int {
	return slices.IndexFunc(st.table, r.is(fabric))
}

func (st *ScenesState) countFor(fabric datatype.FabricIndex) int {
	n := 0
	for _, e := range st.table {
		if e.FabricIndex == fabric {
			n++
		}
	}
	return n
}

// infoOf is the fabric's FabricSceneInfo entry. Caller holds mu.
func (st *ScenesState) infoOf(fabric datatype.FabricIndex) SceneInfoStruct {
	cur, ok := st.current[fabric]
	if !ok {
		cur = sceneRef{group: scenesUndefinedGroup, scene: scenesUndefinedSceneID}
	}
	count := st.countFor(fabric)
	return SceneInfoStruct{
		SceneCount:        uint8(min(count, 255)), //nolint:gosec // bounded
		CurrentScene:      cur.scene,
		CurrentGroup:      cur.group,
		SceneValid:        ok && st.valid == fabric,
		RemainingCapacity: uint8(st.remainingCapacity(count)), //nolint:gosec // bounded by 253
		FabricIndex:       fabric,
	}
}

// remainingCapacity is the number of scenes fabric may still add: its own
// quota left, bounded by the free entries of the endpoint's table, which
// the other fabrics share. Mirrors matter.js
// packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:1051-1059
// at effbe2151 (#remainingCapacityForFabric, #4963), which AddScene
// (ScenesManagementServer.ts:268-269, RESOURCE_EXHAUSTED at 0) and GetSceneMembership (ScenesManagementServer.ts:479) read
// as this does; chip FabricTableImpl::GetRemainingCapacity
// (src/app/storage/FabricTableImpl.ipp) reads the same, the value TC-S-2.6
// asserts. When one fabric adds or removes, the others' capacity moves
// (ScenesManagementServer.ts:1031-1041 #updateRemainingCapacities), which [ScenesState.update]
// reports. count is the fabric's own scene count.
func (st *ScenesState) remainingCapacity(count int) int {
	return max(min(st.fabricCapacity()-count, int(st.tableSize)-len(st.table)), 0)
}

// store stores the table and returns the store's refusal. Caller holds mu.
func (st *ScenesState) store(ctx context.Context) error {
	if st.save == nil {
		return nil
	}
	data, err := json.Marshal(st.table)
	if err != nil {
		return err
	}
	if err := st.save(context.WithoutCancel(ctx), data); err != nil {
		return err
	}
	st.dirty = false
	return nil
}

// storeOwing is store for a change that stands whether or not the store
// takes it: a refused one is owed (dirty) and stored with the next change.
// Caller holds mu.
func (st *ScenesState) storeOwing(ctx context.Context) error {
	err := st.store(ctx)
	st.dirty = err != nil
	return err
}

// command applies a command's change to the table and stores it when mutate
// reports a change (or a refused store is owed). mutate changes the table
// and whose current scene is valid, nothing else. A change the store
// refuses is undone — a removal that invalidated the current scene leaves
// it valid — and answers FAILURE. Mirrors matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:509-520
// at effbe2151: an error that is no status error answers FAILURE and is
// logged at error level (review #115). Caller holds mu.
func (st *ScenesState) command(ctx context.Context, fabric datatype.FabricIndex, mutate func() (status contract.Status, changed bool)) contract.Status {
	if err := st.ensureLoaded(ctx); err != nil {
		return contract.StatusFailure
	}
	table, valid := slices.Clone(st.table), st.valid
	status, changed := mutate()
	if status != contract.StatusSuccess || !changed && !st.dirty {
		return status
	}
	if err := st.store(ctx); err != nil {
		st.logger().ErrorContext(ctx, "core: ScenesManagement: the store refused the scene table; the command is undone and answers FAILURE",
			"fabric", fabric, "err", err)
		st.table, st.valid = table, valid
		return contract.StatusFailure
	}
	return contract.StatusSuccess
}

// consequence applies the change another change brings with it — a group's
// or a fabric's removal, the global scene OffWithEffect stores. mutate
// reports whether it changed the table. The change is kept when the store
// refuses it, and on a table that does not load it waits for the load, in
// place of the ones key makes redundant. The error says that the change did
// not reach the store: the load's (wrapping errScenesNotLoaded, logged by
// ensureLoaded) or the store's refusal, which the caller logs or returns.
// Caller holds mu.
func (st *ScenesState) consequence(ctx context.Context, key scenesKey, mutate func() (changed bool)) error {
	if err := st.ensureLoaded(ctx); err != nil {
		st.pending = slices.DeleteFunc(st.pending, func(p scenesPending) bool { return key.replaces(p.key) })
		st.pending = append(st.pending, scenesPending{key: key, apply: func() { mutate() }})
		return err
	}
	if !mutate() && !st.dirty {
		return nil
	}
	return st.storeOwing(ctx)
}

// logConsequence logs the error of a consequence's change no caller
// returns: a store refusal (the change is kept and owed). A load failure
// (errScenesNotLoaded) was logged by ensureLoaded and is not logged
// again.
func (st *ScenesState) logConsequence(what string, fabric datatype.FabricIndex, err error) {
	if err == nil || errors.Is(err, errScenesNotLoaded) {
		return
	}
	st.logger().Warn("core: ScenesManagement: the store refused "+what+"; it is kept and stored with the next change",
		"fabric", fabric, "err", err)
}

// addOrReplace is matter.js #addOrReplaceSceneEntry: e replaces the entry
// of its scene or joins the table while the fabric has capacity. Caller
// holds mu.
func (st *ScenesState) addOrReplace(ctx context.Context, e SceneEntry) contract.Status {
	return st.command(ctx, e.FabricIndex, func() (contract.Status, bool) {
		if !st.put(e) {
			return contract.StatusResourceExhausted, false
		}
		return contract.StatusSuccess, true
	})
}

// put replaces the entry of e's scene or adds e; false when the fabric has
// no capacity left. Caller holds mu.
func (st *ScenesState) put(e SceneEntry) bool {
	if i := st.indexOf(e.FabricIndex, sceneRef{e.GroupID, e.SceneID}); i != -1 {
		st.table[i] = e
		return true
	}
	if st.remainingCapacity(st.countFor(e.FabricIndex)) == 0 {
		return false
	}
	st.table = append(st.table, e)
	return true
}

// remove deletes the entries gone matches and ends the validity of fabric's
// current scene when it is one of them; it reports whether the table
// changed. Caller holds mu.
func (st *ScenesState) remove(fabric datatype.FabricIndex, gone func(SceneEntry) bool) bool {
	if cur := st.current[fabric]; st.valid == fabric && gone(SceneEntry{FabricIndex: fabric, GroupID: cur.group, SceneID: cur.scene}) {
		st.valid = 0
	}
	before := len(st.table)
	st.table = slices.DeleteFunc(st.table, gone)
	return len(st.table) != before
}

// activate is matter.js #activateSceneInFabricSceneInfo: r is fabric's
// current scene, and every other fabric's is no longer valid. Caller holds
// mu.
func (st *ScenesState) activate(fabric datatype.FabricIndex, r sceneRef) {
	st.current[fabric], st.valid = r, fabric
}

// activateIfHeld activates the scene a recall applied, looked up again: a
// recall applies the values without mu, and a RemoveScene, RemoveAllScenes
// or fabric removal that landed meanwhile already invalidated the scene,
// which is not made current and valid again for a scene the table no
// longer holds (review II, R2-C2-conc-1205). Caller holds mu.
func (st *ScenesState) activateIfHeld(fabric datatype.FabricIndex, r sceneRef) {
	if st.indexOf(fabric, r) != -1 {
		st.activate(fabric, r)
	}
}

func ofFabric(fabric datatype.FabricIndex) func(SceneEntry) bool {
	return func(e SceneEntry) bool { return e.FabricIndex == fabric }
}

func ofGroup(fabric datatype.FabricIndex, group datatype.GroupID) func(SceneEntry) bool {
	return func(e SceneEntry) bool { return e.FabricIndex == fabric && e.GroupID == group }
}

// RemoveScenesForGroup drops a fabric's scenes of one group — matter.js
// removeScenesForGroupOnFabric, called by Groups.RemoveGroup — and
// invalidates the current scene if it was one of them.
// A refused store keeps the removal and stores it with the next change.
// No request bounds the store work of this consequence.
func (st *ScenesState) RemoveScenesForGroup(fabric datatype.FabricIndex, groupID datatype.GroupID) {
	st.removeScenesForGroup(context.Background(), fabric, groupID)
}

// removeScenesForGroup is RemoveScenesForGroup with ctx for the store.
func (st *ScenesState) removeScenesForGroup(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) {
	st.update(ctx, func() {
		err := st.consequence(ctx, scenesKey{kind: scenesRemoveGroup, fabric: fabric, group: groupID}, func() bool {
			return st.remove(fabric, ofGroup(fabric, groupID))
		})
		st.logConsequence("the removal of a group's scenes", fabric, err)
	})
}

// RemoveScenesForFabric drops all of a fabric's scenes — matter.js
// removeScenesForAllGroupsForFabric (Groups.RemoveAllGroups) and the fabric
// removal cleanup.
// A refused store keeps the removal and stores it with the next change;
// on a table not loaded yet it is applied once the load succeeds. No
// request bounds the store work of this consequence.
func (st *ScenesState) RemoveScenesForFabric(fabric datatype.FabricIndex) {
	st.removeScenesForFabric(context.Background(), fabric)
}

// removeScenesForFabric is RemoveScenesForFabric with ctx for the store.
func (st *ScenesState) removeScenesForFabric(ctx context.Context, fabric datatype.FabricIndex) {
	st.update(ctx, func() {
		err := st.consequence(ctx, scenesKey{kind: scenesRemoveFabric, fabric: fabric}, func() bool {
			return st.remove(fabric, ofFabric(fabric))
		})
		st.logConsequence("the removal of a fabric's scenes", fabric, err)
	})
}

// ForgetFabric drops everything the table holds for a removed fabric: its
// scenes ([ScenesState.RemoveScenesForFabric]) and its current scene, so a
// later fabric with the same index starts without one.
// The error reports that the removal did not reach the store: the store
// refused it (kept, and stored with the next change) or the table does
// not load (applied once it loads). The removal is made in memory either
// way.
func (st *ScenesState) ForgetFabric(fabric datatype.FabricIndex) error {
	return st.forgetFabric(context.Background(), fabric)
}

// forgetFabric is ForgetFabric with ctx for the store. The current scene
// goes at once, also while the scenes wait for the load: Fabrics lists the
// fabrics that have one (review II, R4-store-4154).
func (st *ScenesState) forgetFabric(ctx context.Context, fabric datatype.FabricIndex) (err error) {
	st.update(ctx, func() {
		err = st.consequence(ctx, scenesKey{kind: scenesRemoveFabric, fabric: fabric}, func() bool {
			return st.remove(fabric, ofFabric(fabric))
		})
		delete(st.current, fabric)
		if st.valid == fabric {
			st.valid = 0
		}
	})
	return err
}

// Fabrics lists the fabrics the table holds scenes or a current scene for,
// ascending.
//
// A table not loaded yet is loaded first, so the node's reconcile of a
// fabric removed while the endpoint was away sees the stored fabrics
// (review II, R2-P6-store-1212); while the store refuses the load, only
// the fabrics with a current scene are listed.
func (st *ScenesState) Fabrics() []datatype.FabricIndex {
	st.mu.Lock()
	defer st.mu.Unlock()
	_ = st.ensureLoaded(context.Background()) // a refused load is logged
	return st.fabrics()
}

// InvalidateCurrentScene is matter.js makeAllFabricSceneInfoEntriesInvalid:
// a command that changes a scene-able attribute ends the current scene's
// validity.
func (st *ScenesState) InvalidateCurrentScene() {
	// No request reaches here: the scenes port of the OnOff, LevelControl
	// and ColorControl servers is a module-to-module seam without a
	// context (concept v15 §C, B-int); the bridge's hook gives the host
	// the run's values for it (hostcall.NoRequest).
	ctx := hostcall.NoRequest()
	st.update(ctx, func() { st.valid = 0 })
}

// ScenesConfig wires a ScenesManagement server to its endpoint.
type ScenesConfig struct {
	// State is the endpoint's scene table; required.
	State *ScenesState
	// Siblings returns the endpoint's other cluster servers, whose
	// scene-able attributes a scene captures and recalls.
	Siblings func() []contract.ClusterServer
	// GroupKnown reports whether the fabric has a GroupKeyMap entry for
	// the group — matter.js #groupExistentInFabric. Nil accepts only group 0.
	GroupKnown func(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) bool
	// ListFabrics lists the node's fabrics, for FabricSceneInfo. An error
	// answers the FabricSceneInfo read FAILURE, as a scene table the store
	// cannot load does: a fabric list that cannot be read is not a node
	// without fabrics (R2-C2-err-0455, decision 527). Nil serves the
	// accessing fabric's entry alone.
	ListFabrics func(ctx context.Context) ([]datatype.FabricIndex, error)
}

// ScenesManagement is the server.
type ScenesManagement struct {
	cfg ScenesConfig
}

// NewScenesManagement returns the server; cfg.State is required.
func NewScenesManagement(cfg ScenesConfig) (*ScenesManagement, error) {
	if cfg.State == nil {
		return nil, errors.New("core: ScenesManagement: state is required")
	}
	return &ScenesManagement{cfg: cfg}, nil
}

var (
	_ contract.ClusterServer           = (*ScenesManagement)(nil)
	_ contract.AttributeChangeNotifier = (*ScenesManagement)(nil)
	_ contract.FabricScopedState       = (*ScenesManagement)(nil)
	_ contract.Lifecycle               = (*ScenesManagement)(nil)
)

// The global scene: matter.js GLOBAL_SCENE_ID in UNDEFINED_GROUP
// (ScenesManagementServer.ts:85-89 at effbe2151), the scene OnOff's OffWithEffect
// stores and OnWithRecallGlobalScene recalls.
const (
	scenesUndefinedGroup  datatype.GroupID = 0
	scenesGlobalSceneName                  = "Global Scene"
)

var globalScene = sceneRef{group: scenesUndefinedGroup, scene: 0}

// MakeAllFabricSceneInfoEntriesInvalid mirrors matter.js
// ScenesManagementServer.makeAllFabricSceneInfoEntriesInvalid
// (ScenesManagementServer.ts:966-975), the call OnOffServer makes when a
// command changes OnOff (OnOffServer.ts:114-117): the current scene is no
// longer valid. One of the three operations of the OnOff server's scenes
// port (cluster/onoff Scenes).
func (s *ScenesManagement) MakeAllFabricSceneInfoEntriesInvalid() {
	s.cfg.State.InvalidateCurrentScene()
}

// StoreGlobalScene mirrors matter.js storeGlobalScene
// (ScenesManagementServer.ts:563-582), called by OnOffServer.offWithEffect
// while GlobalSceneControl is true (OnOffServer.ts:159-165): the endpoint's
// scene-able values are stored as the fabric's global scene — a new entry
// named "Global Scene" with transition time 0, or the existing entry with
// its values replaced. The current scene does not change.
func (s *ScenesManagement) StoreGlobalScene(ctx context.Context, fabricIndex datatype.FabricIndex) {
	st := s.cfg.State
	values := s.captureValues()
	// matter.js ignores the status of #addOrReplaceSceneEntry here: a
	// fabric at capacity stores no global scene. It is the consequence of
	// OffWithEffect, which a refused store does not fail: the scene is
	// kept and stored with the next change. The existing entry is looked
	// up when the change applies — on the loaded table, also when the
	// change waited for the load — never on a table not loaded yet, where
	// it would be missed and a second (fabric, 0, 0) entry appended
	// (review II, R2-P6-store-1202).
	st.update(ctx, func() {
		err := st.consequence(ctx, scenesKey{kind: scenesStoreGlobal, fabric: fabricIndex}, func() bool {
			entry := SceneEntry{FabricIndex: fabricIndex, GroupID: globalScene.group, SceneID: globalScene.scene, Name: scenesGlobalSceneName}
			if i := st.indexOf(fabricIndex, globalScene); i != -1 {
				entry = st.table[i]
			}
			entry.Values = values
			return st.put(entry)
		})
		st.logConsequence("the global scene", fabricIndex, err)
	})
}

// RecallGlobalScene mirrors matter.js recallGlobalScene
// (ScenesManagementServer.ts:552-561), called by
// OnOffServer.onWithRecallGlobalScene (OnOffServer.ts:175-184): the
// fabric's global scene, if stored, is applied with its transition time and
// becomes the fabric's current scene. ctx is passed on to the servers that
// apply the values.
func (s *ScenesManagement) RecallGlobalScene(ctx context.Context, fabricIndex datatype.FabricIndex) {
	st := s.cfg.State
	// The table is loaded first: on one nothing has loaded since start the
	// stored global scene would be missed (review II, R2-P6-store-1203).
	if err := st.loadReporting(ctx); err != nil {
		st.logger().WarnContext(ctx, "core: ScenesManagement: OnWithRecallGlobalScene recalls nothing: the scene table does not load",
			"fabric", fabricIndex, "err", err)
		return
	}
	s.recall(ctx, fabricIndex, globalScene, nil)
}

// recall applies fabric's scene r with its transition time, or the one
// given, and makes it the current scene; false when the table does not hold
// it.
func (s *ScenesManagement) recall(ctx context.Context, fabric datatype.FabricIndex, r sceneRef, transitionTime *uint32) bool {
	st := s.cfg.State
	e, ok := st.entry(fabric, r)
	if !ok {
		return false
	}
	if transitionTime == nil {
		transitionTime = &e.TransitionTime
	}
	s.applyValues(ctx, e.Values, *transitionTime)
	st.update(ctx, func() { st.activateIfHeld(fabric, r) })
	return true
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]:
// FabricSceneInfo reports whenever a scene count, the current scene or its
// validity changes (matter.js fabricSceneInfo is behavior state). The
// listeners live on the endpoint's [ScenesState], which outlives the server.
//
// cb gets the context of the change, without its cancellation.
func (s *ScenesManagement) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.cfg.State.changes.OnAttributeChange(cb)
}

// MatterDropFabric implements [contract.FabricScopedState]: the endpoint's
// table forgets the fabric ([ScenesState.ForgetFabric]); a removal the
// store refuses is kept and stored with the next change, and one that
// reaches a table not loaded yet is applied once it loads. Either returns
// the error (contract.FabricScopedState: the persistence was not
// updated); the fabric's removal goes on, its caller logs it and the next
// reconcile drops what a restart restored (review #115).
func (s *ScenesManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	return s.cfg.State.forgetFabric(ctx, fabricIndex)
}

// errScenesNotLoaded wraps the store's error for a table it did not load:
// MatterStart's error and a change's that waited for the load.
var errScenesNotLoaded = errors.New("core: ScenesManagement: the store did not load the scene table")

// MatterStart implements [contract.Lifecycle]: it loads the stored
// table, so a read answers from memory (review #116). A table the store
// refuses stays unloaded — a read fails, a command loads it again — and
// MatterStart returns the store's refusal wrapped in errScenesNotLoaded.
func (s *ScenesManagement) MatterStart(ctx context.Context) error {
	return s.cfg.State.ready(ctx)
}

// MatterClose implements [contract.Lifecycle]: the server holds no
// timer and no background work.
func (*ScenesManagement) MatterClose(context.Context) error { return nil }

// MatterHeldFabrics implements [contract.FabricScopedState]
// ([ScenesState.Fabrics]).
func (s *ScenesManagement) MatterHeldFabrics() []datatype.FabricIndex { return s.cfg.State.Fabrics() }

// readPlain is MatterRead's read with no request behind it, which sees
// every fabric's entry whole.
// The read runs as the node's own (contract.InternalSubject) with ctx's
// other values (#814).
func (s *ScenesManagement) readPlain(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.readScoped(contract.WithSubject(ctx, contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader:
// FabricSceneInfo is fabric-scoped ("R F V"). A fabric-filtered read lists
// the accessing fabric's entry; an unfiltered one every fabric's, each
// whole — the dispatcher withholds the fabric-sensitive fields of another
// fabric's entry from a request, as it scopes every fabric-scoped
// attribute of the model.
func (s *ScenesManagement) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	st := s.cfg.State
	switch attrID {
	case scenesAttrSceneTableSize:
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.tableSize, true
	case scenesAttrFabricSceneInfo:
		// The read does no store I/O (review #116): the table is loaded
		// when the server starts ([ScenesManagement.MatterStart]) and
		// before a command needs it. One the store still refuses fails
		// the read and stays unloaded — answered
		// FAILURE on a request (MatterRead's (nil, false) for a
		// fabric-scoped attribute), not SceneCount 0 with the whole capacity free, which
		// the commands' FAILURE would contradict. Mirrors connectedhomeip
		// src/app/clusters/scenes-server/ScenesManagementCluster.cpp:425-436
		// at 043d5633 (the FabricSceneInfo encoder returns the scene
		// table's GetRemainingCapacity error) and
		// src/app/storage/FabricTableImpl.ipp:578-581, FabricTableImpl.ipp:596-597 (a storage
		// error is returned; only NOT_FOUND reads as an empty fabric).
		// matter.js models no unloaded table.
		if !st.isLoaded() {
			return nil, false
		}
		subject := contract.SubjectOf(ctx)
		fabric, filtered, _ := subject.FabricView()
		// Every fabric of the node has an entry, also one that never
		// stored a scene. matter.js holds
		// one for each fabric known when the server initialises and adds
		// one only when a fabric's scene count is updated
		// (ScenesManagementServer.ts:984-1005 #initializeFabricSceneInfo,
		// :1009-1029 #updateFabricSceneInfoCountsForFabric at effbe2151;
		// a read creates none), so a fabric commissioned after start
		// reads an empty list until its first scene or a restart. This
		// module serves the entry from the start, on purpose (the
		// by_design entry for FabricSceneInfo). Without the fabric list
		// the accessing fabric still sees its own entry (W3-clucore-14). A
		// fabric list the port cannot read fails the read, as the unloaded
		// table above does (R2-C2-err-0455).
		var fabrics []datatype.FabricIndex
		switch {
		case s.cfg.ListFabrics != nil:
			f, err := s.cfg.ListFabrics(ctx)
			if err != nil {
				return nil, false
			}
			fabrics = f
		case fabric != 0:
			fabrics = []datatype.FabricIndex{fabric}
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		out := []SceneInfoStruct{}
		for _, f := range fabrics {
			if filtered && f != fabric {
				continue
			}
			out = append(out, st.infoOf(f))
		}
		return out, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return scenesInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterRead implements [contract.ClusterServer]: the read of
// [ScenesManagement.readScoped] for a reader its value depends on, and
// [ScenesManagement.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (s *ScenesManagement) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, s.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return s.readPlain(ctx, attrID)
}

// scenesInst is the definition bound to SN (scene names) and the optional
// CopyScene, as the default ScenesManagementServer serves them.
var scenesInst = mustInstance(scenesdef.Definition, specserver.Selection{
	Features: scenesFeatureSceneNames,
	Commands: []datatype.CommandID{scenesCmdCopyScene},
})

// MatterWrite implements [contract.ClusterServer]: nothing is writable.
func (s *ScenesManagement) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := scenesInst.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: ScenesManagement attribute 0x%04X is read-only", attrID), err)
}

// MatterDescribe implements [contract.ClusterServer].
func (s *ScenesManagement) MatterDescribe() contract.ClusterDescription {
	d := scenesInst.MatterDescribe()
	d.ID = scenesdef.ClusterID
	d.FilteredRead = true
	d.Reportable = []datatype.AttributeID{scenesAttrSceneTableSize, scenesAttrFabricSceneInfo}
	return d
}

// Command payloads (scenes-management.element.ts field ids).
type (
	// AttributeValuePair is one AttributeValuePairStruct: AttributeID plus
	// exactly one value field, named by its tag (1 ValueUnsigned8 … 8
	// ValueSigned64). Tag 0 means none was present.
	AttributeValuePair struct {
		AttributeID datatype.AttributeID
		Tag         uint8
		Unsigned    uint64
		Signed      int64
		Fields      int // value fields present; matter.js wants exactly one
	}
	// ExtensionFieldSet is one ExtensionFieldSetStruct.
	ExtensionFieldSet struct {
		ClusterID          datatype.ClusterID
		AttributeValueList []AttributeValuePair
	}
	// SceneStatusResponse is AddScene/RemoveScene/StoreScene response.
	SceneStatusResponse struct {
		Command datatype.CommandID
		Status  contract.Status
		GroupID datatype.GroupID
		SceneID uint8
	}
	// ViewSceneResponse is ViewSceneResponse (0x01).
	ViewSceneResponse struct {
		Status             contract.Status
		GroupID            datatype.GroupID
		SceneID            uint8
		TransitionTime     uint32
		SceneName          string
		ExtensionFieldSets []ExtensionFieldSet
	}
	// RemoveAllScenesResponse is RemoveAllScenesResponse (0x03).
	RemoveAllScenesResponse struct {
		Status  contract.Status
		GroupID datatype.GroupID
	}
	// GetSceneMembershipResponse is GetSceneMembershipResponse (0x06);
	// Capacity nil is null.
	GetSceneMembershipResponse struct {
		Status    contract.Status
		Capacity  *uint8
		GroupID   datatype.GroupID
		SceneList []uint8
		HasList   bool
	}
	// CopySceneResponse is CopySceneResponse (0x40).
	CopySceneResponse struct {
		Status    contract.Status
		GroupFrom datatype.GroupID
		SceneFrom uint8
	}
)

// MatterInvoke implements [contract.ClusterServer]. Every command is
// fabric-scoped.
func (s *ScenesManagement) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: ScenesManagement: command requires an accessing fabric")
	}
	cmd, err := s.command(ctx, fabric, cmdID, fields)
	if err != nil {
		return nil, err
	}
	// A scene command that arrived as a group message with a GroupID of 0
	// is refused. Mirrors matter.js
	// packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:238-243
	// at effbe2151 (#assertSceneCommandParameter, which every scene command
	// calls, CopyScene for both of its groups, :497-505). The check runs
	// before the command's own; matter.js runs some of those first
	// (AddScene's and RecallScene's range checks, :292-294, :444-449),
	// which a group message, answered by no response, cannot tell apart —
	// either way nothing changes.
	if contract.SubjectOf(ctx).IsGroup() && slices.Contains(cmd.groups, 0) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: ScenesManagement: a group message with GroupID 0")
	}
	// A table the store did not load answers every scene command with
	// FAILURE until a load succeeds: a command on the empty table would
	// answer NOT_FOUND for a stored scene, and its change would be stored
	// over the stored table.
	if err := s.cfg.State.loadReporting(ctx); err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "core: ScenesManagement: the scene table is not loaded from the store: %w", err)
	}
	return cmd.run()
}

// sceneCommand is a decoded scene command: the groups its request names and
// its execution.
type sceneCommand struct {
	groups []datatype.GroupID
	run    func() (any, error)
}

// command decodes fields, the generated request of cmdID by value or by
// pointer; any other payload is INVALID_COMMAND. AddScene reads through its
// definition too (review of PR A, R4): a value tag a pair carries twice
// decodes to its last value, one value, as matter.js and connectedhomeip
// accept it (notes/parity/by_design.md,
// BD-Matter-Commissioning-HandDecoders, closed).
func (s *ScenesManagement) command(ctx context.Context, fabric datatype.FabricIndex, cmdID datatype.CommandID, fields any) (sceneCommand, error) {
	answers := func(run func() any, groups ...datatype.GroupID) sceneCommand {
		return sceneCommand{groups, func() (any, error) { return run(), nil }}
	}
	var (
		cmd sceneCommand
		ok  bool
	)
	switch cmdID {
	case scenesCmdAddScene:
		r := sceneRequest[scenesdef.AddSceneRequest](fields, &ok)
		cmd = answers(func() any { return s.addScene(ctx, fabric, r) }, r.GroupId)
	case scenesCmdViewScene:
		r := sceneRequest[scenesdef.ViewSceneRequest](fields, &ok)
		cmd = answers(func() any { return s.viewScene(ctx, fabric, sceneRef{r.GroupId, r.SceneId}) }, r.GroupId)
	case scenesCmdRemoveScene:
		r := sceneRequest[scenesdef.RemoveSceneRequest](fields, &ok)
		cmd = answers(func() any { return s.removeScene(ctx, fabric, sceneRef{r.GroupId, r.SceneId}) }, r.GroupId)
	case scenesCmdRemoveAllScenes:
		r := sceneRequest[scenesdef.RemoveAllScenesRequest](fields, &ok)
		cmd = answers(func() any { return s.removeAllScenes(ctx, fabric, r.GroupId) }, r.GroupId)
	case scenesCmdStoreScene:
		r := sceneRequest[scenesdef.StoreSceneRequest](fields, &ok)
		cmd = answers(func() any { return s.storeScene(ctx, fabric, sceneRef{r.GroupId, r.SceneId}) }, r.GroupId)
	case scenesCmdRecallScene:
		r := sceneRequest[scenesdef.RecallSceneRequest](fields, &ok)
		cmd = sceneCommand{[]datatype.GroupID{r.GroupId}, func() (any, error) { return nil, s.recallScene(ctx, fabric, r) }}
	case scenesCmdGetSceneMembership:
		r := sceneRequest[scenesdef.GetSceneMembershipRequest](fields, &ok)
		cmd = answers(func() any { return s.getSceneMembership(ctx, fabric, r.GroupId) }, r.GroupId)
	case scenesCmdCopyScene:
		r := sceneRequest[scenesdef.CopySceneRequest](fields, &ok)
		cmd = answers(func() any { return s.copyScene(ctx, fabric, r) }, r.GroupIdentifierFrom, r.GroupIdentifierTo)
	default:
		return cmd, im.UnsupportedCommandf("core: ScenesManagement command 0x%02X not supported", cmdID)
	}
	if !ok {
		return cmd, spec.Errorf(contract.StatusInvalidCommand, "core: ScenesManagement: command 0x%02X: unexpected fields %T", cmdID, fields)
	}
	return cmd, nil
}

// sceneRequest is fields as the request R; ok says whether it is one.
func sceneRequest[R any](fields any, ok *bool) R {
	r, valid := specserver.RequestOf[R](fields)
	*ok = valid
	return r
}

// groupValid is matter.js #assertSceneCommandParameter's group check.
func (s *ScenesManagement) groupValid(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) bool {
	if groupID == 0 {
		return true
	}
	return s.cfg.GroupKnown != nil && s.cfg.GroupKnown(ctx, fabric, groupID)
}

// refValid checks a command's scene: a scene id in range, then the group.
func (s *ScenesManagement) refValid(ctx context.Context, fabric datatype.FabricIndex, r sceneRef) contract.Status {
	switch {
	case r.scene > scenesMaxSceneID:
		return contract.StatusConstraintError
	case !s.groupValid(ctx, fabric, r.group):
		return contract.StatusInvalidCommand
	}
	return contract.StatusSuccess
}

func (s *ScenesManagement) addScene(ctx context.Context, fabric datatype.FabricIndex, req scenesdef.AddSceneRequest) SceneStatusResponse {
	r := sceneRef{req.GroupId, req.SceneId}
	resp := SceneStatusResponse{Command: scenesCmdAddScene, GroupID: r.group, SceneID: r.scene}
	// A SceneName over 16 bytes in UTF-8 is refused with the SceneID and
	// TransitionTime bounds. Mirrors matter.js
	// packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:292
	// at effbe2151 (`Bytes.utf8Length(sceneName) > 16`, CONSTRAINT_ERROR with
	// the scene id, #4995), as connectedhomeip refuses it
	// (src/app/clusters/scenes-server/ScenesManagementCluster.cpp:535-541
	// at 043d5633); it used to be cut to 16 and stored with SUCCESS.
	if req.TransitionTime > scenesMaxTransition || spec.StringLength(req.SceneName) > scenesMaxNameLength {
		resp.Status = contract.StatusConstraintError
		return resp
	}
	if resp.Status = s.refValid(ctx, fabric, r); resp.Status != contract.StatusSuccess {
		return resp
	}
	values, ok := s.decodeExtensionFieldSets(extensionFieldSetsOf(req.ExtensionFieldSetStructs))
	if !ok {
		resp.Status = contract.StatusInvalidCommand
		return resp
	}
	s.cfg.State.update(ctx, func() {
		resp.Status = s.cfg.State.addOrReplace(ctx, SceneEntry{
			FabricIndex: fabric, GroupID: r.group, SceneID: r.scene, Name: req.SceneName,
			TransitionTime: req.TransitionTime, Values: values,
		})
	})
	return resp
}

func (s *ScenesManagement) viewScene(ctx context.Context, fabric datatype.FabricIndex, r sceneRef) ViewSceneResponse {
	resp := ViewSceneResponse{Status: s.refValid(ctx, fabric, r), GroupID: r.group, SceneID: r.scene}
	if resp.Status != contract.StatusSuccess {
		return resp
	}
	e, ok := s.cfg.State.entry(fabric, r)
	if !ok {
		resp.Status = contract.StatusNotFound
		return resp
	}
	resp.TransitionTime, resp.SceneName = e.TransitionTime, e.Name
	resp.ExtensionFieldSets = s.encodeExtensionFieldSets(e.Values)
	return resp
}

func (s *ScenesManagement) removeScene(ctx context.Context, fabric datatype.FabricIndex, r sceneRef) SceneStatusResponse {
	resp := SceneStatusResponse{Command: scenesCmdRemoveScene, Status: s.refValid(ctx, fabric, r), GroupID: r.group, SceneID: r.scene}
	if resp.Status != contract.StatusSuccess {
		return resp
	}
	st := s.cfg.State
	st.update(ctx, func() {
		resp.Status = st.command(ctx, fabric, func() (contract.Status, bool) {
			if !st.remove(fabric, r.is(fabric)) {
				return contract.StatusNotFound, false
			}
			return contract.StatusSuccess, true
		})
	})
	return resp
}

func (s *ScenesManagement) removeAllScenes(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) RemoveAllScenesResponse {
	resp := RemoveAllScenesResponse{Status: contract.StatusInvalidCommand, GroupID: groupID}
	if !s.groupValid(ctx, fabric, groupID) {
		return resp
	}
	st := s.cfg.State
	st.update(ctx, func() {
		resp.Status = st.command(ctx, fabric, func() (contract.Status, bool) {
			return contract.StatusSuccess, st.remove(fabric, ofGroup(fabric, groupID))
		})
	})
	return resp
}

func (s *ScenesManagement) storeScene(ctx context.Context, fabric datatype.FabricIndex, r sceneRef) SceneStatusResponse {
	resp := SceneStatusResponse{Command: scenesCmdStoreScene, Status: s.refValid(ctx, fabric, r), GroupID: r.group, SceneID: r.scene}
	if resp.Status != contract.StatusSuccess {
		return resp
	}
	values := s.captureValues()
	st := s.cfg.State
	st.update(ctx, func() {
		// An existing scene keeps its name and transition time; only its
		// values are replaced.
		entry := SceneEntry{FabricIndex: fabric, GroupID: r.group, SceneID: r.scene}
		if i := st.indexOf(fabric, r); i != -1 {
			entry = st.table[i]
		}
		entry.Values = values
		if resp.Status = st.addOrReplace(ctx, entry); resp.Status == contract.StatusSuccess {
			st.activate(fabric, r)
		}
	})
	return resp
}

func (s *ScenesManagement) recallScene(ctx context.Context, fabric datatype.FabricIndex, req scenesdef.RecallSceneRequest) error {
	var transitionTime *uint32 // the scene's own for an absent or null one
	if t := req.TransitionTime; t != nil && !t.Null {
		transitionTime = &t.Value
	}
	if req.SceneId > scenesMaxSceneID || (transitionTime != nil && *transitionTime > scenesMaxTransition) {
		return spec.Errorf(contract.StatusConstraintError, "core: ScenesManagement: RecallScene out of range")
	}
	if !s.groupValid(ctx, fabric, req.GroupId) {
		return spec.Errorf(contract.StatusInvalidCommand, "core: ScenesManagement: invalid group %d", req.GroupId)
	}
	if !s.recall(ctx, fabric, sceneRef{req.GroupId, req.SceneId}, transitionTime) {
		return spec.Errorf(contract.StatusNotFound, "core: ScenesManagement: scene %d in group %d not found", req.SceneId, req.GroupId)
	}
	return nil
}

func (s *ScenesManagement) getSceneMembership(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) GetSceneMembershipResponse {
	if !s.groupValid(ctx, fabric, groupID) {
		return GetSceneMembershipResponse{Status: contract.StatusInvalidCommand, GroupID: groupID}
	}
	st := s.cfg.State
	st.mu.Lock()
	defer st.mu.Unlock()
	capacity := uint8(min(st.remainingCapacity(st.countFor(fabric)), 0xFE)) //nolint:gosec // bounded
	list := []uint8{}
	for _, e := range st.table {
		if e.FabricIndex == fabric && e.GroupID == groupID {
			list = append(list, e.SceneID)
		}
	}
	return GetSceneMembershipResponse{Status: contract.StatusSuccess, Capacity: &capacity, GroupID: groupID, SceneList: list, HasList: true}
}

func (s *ScenesManagement) copyScene(ctx context.Context, fabric datatype.FabricIndex, req scenesdef.CopySceneRequest) CopySceneResponse {
	from := sceneRef{req.GroupIdentifierFrom, req.SceneIdentifierFrom}
	resp := CopySceneResponse{GroupFrom: from.group, SceneFrom: from.scene}
	all := req.Mode&1 != 0
	// The groups come before the scene ids, which a copy of all scenes does
	// not have (ScenesManagementServer.ts:497-505).
	switch {
	case !s.groupValid(ctx, fabric, from.group), !s.groupValid(ctx, fabric, req.GroupIdentifierTo):
		resp.Status = contract.StatusInvalidCommand
		return resp
	case !all && (req.SceneIdentifierTo > scenesMaxSceneID || from.scene > scenesMaxSceneID):
		resp.Status = contract.StatusConstraintError
		return resp
	}
	source := from.is(fabric)
	if all {
		source = ofGroup(fabric, from.group)
	}
	st := s.cfg.State
	st.update(ctx, func() {
		found := slices.DeleteFunc(slices.Clone(st.table), func(e SceneEntry) bool { return !source(e) })
		if len(found) == 0 && !all {
			resp.Status = contract.StatusNotFound
			return
		}
		for _, e := range found {
			e.GroupID = req.GroupIdentifierTo
			if !all {
				e.SceneID = req.SceneIdentifierTo
			}
			if resp.Status = st.addOrReplace(ctx, e); resp.Status != contract.StatusSuccess {
				return
			}
		}
	})
	return resp
}

// extensionFieldSetsOf is AddScene's ExtensionFieldSetStructs in the form
// the server reads: each pair with the tag of its value field, the count
// of value fields present (the server takes exactly one, [ScenesManagement]
// decodeExtensionFieldSets) and the value — an unsigned one as it is, a
// signed one sign-extended, its raw bits as Unsigned, as the bridge's hand
// reader read it. Nil for an empty list.
func extensionFieldSetsOf(sets []scenesdef.ExtensionFieldSetStruct) []ExtensionFieldSet {
	var out []ExtensionFieldSet //nolint:prealloc // nil for an empty list, as the hand reader read it
	for _, set := range sets {
		es := ExtensionFieldSet{ClusterID: set.ClusterId}
		for _, p := range set.AttributeValueList {
			pair := AttributeValuePair{AttributeID: p.AttributeId}
			unsigned := func(tag uint8, v uint64) {
				pair.Fields++
				pair.Tag, pair.Unsigned, pair.Signed = tag, v, 0
			}
			signed := func(tag uint8, v int64) {
				pair.Fields++
				pair.Tag, pair.Unsigned, pair.Signed = tag, uint64(v), v //nolint:gosec // the raw bits
			}
			if p.ValueUnsigned8 != nil {
				unsigned(1, uint64(*p.ValueUnsigned8))
			}
			if p.ValueSigned8 != nil {
				signed(2, int64(*p.ValueSigned8))
			}
			if p.ValueUnsigned16 != nil {
				unsigned(3, uint64(*p.ValueUnsigned16))
			}
			if p.ValueSigned16 != nil {
				signed(4, int64(*p.ValueSigned16))
			}
			if p.ValueUnsigned32 != nil {
				unsigned(5, uint64(*p.ValueUnsigned32))
			}
			if p.ValueSigned32 != nil {
				signed(6, int64(*p.ValueSigned32))
			}
			if p.ValueUnsigned64 != nil {
				unsigned(7, *p.ValueUnsigned64)
			}
			if p.ValueSigned64 != nil {
				signed(8, *p.ValueSigned64)
			}
			es.AttributeValueList = append(es.AttributeValueList, pair)
		}
		out = append(out, es)
	}
	return out
}
