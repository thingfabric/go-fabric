// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors.
var (
	// ErrResourceExhausted is returned by [Manager.AddEndpointForGroup]
	// when the fabric already holds MaxGroupsPerFabric groups. Callers
	// answer it as IM ResourceExhausted.
	ErrResourceExhausted = errors.New("groups: too many groups for fabric")
	// ErrNoFabric is returned for a fabric index the store does not know.
	ErrNoFabric = errors.New("groups: fabric not found")
)

// DefaultMaxGroupsPerFabric mirrors matter.js
// GroupKeyManagementServer.State.maxGroupsPerFabric (22).
const DefaultMaxGroupsPerFabric = 22

// Store is the persistence the manager reads its state from and writes
// group membership to: the [store.Groups] area of the persistence port and
// the fabric and key-set reads. Every [store.Port] satisfies it.
type Store interface {
	store.Groups
	GetFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (store.FabricRecord, error)
	ListFabrics(ctx context.Context) ([]store.FabricRecord, error)
	ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.GroupKeySet, error)
	ListGroupKeyMappings(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.GroupKeyMapping, error)
}

// TableEntry is one group of a fabric with the local endpoints that are
// members of it — one GroupInfoMapStruct of GroupKeyManagement.GroupTable.
type TableEntry struct {
	GroupID datatype.GroupID
	// GroupName distinguishes no name, nil, from the name "". It comes from
	// the Groups cluster; a group made by Groupcast's JoinGroup has none
	// (matter.js GroupKeyManagementServer.ts:610-615 at 2fc8945be, groupName?:
	// string).
	GroupName *string
	Endpoints []datatype.EndpointNumber
}

// cloneName returns a copy of name, nil for nil, so an entry handed out
// shares no pointer with the table.
func cloneName(name *string) *string {
	if name == nil {
		return nil
	}
	n := *name
	return &n
}

// opKey is an operational group key as what finds the state kept for it.
type opKey [keySize]byte

// epochKey is one epoch of an operational key set: the operational group
// key, its privacy key, its group session id and the AES-CCM instance
// that opens messages under it.
type epochKey struct {
	key       opKey
	privacy   []byte
	sessionID datatype.SessionID
	ccm       *aesccm.CCM
	// start is the epoch's EpochStartTime in microseconds, which
	// selects the current key a sender uses (KeySets.currentKeyForId).
	start uint64
}

// keySet is the operational form of one group key set — matter.js
// OperationalKeySet (packages/protocol/src/groups/KeySets.ts).
type keySet struct {
	id     uint16
	epochs []epochKey
}

// fabricGroups is the operational view of one fabric's groups — matter.js
// FabricGroups (packages/protocol/src/groups/FabricGroups.ts): the key
// sets with their derived keys, the GroupKeyMap (group → key set), the
// group table (group → endpoints) and the message reception state.
type fabricGroups struct {
	index      datatype.FabricIndex
	fabricID   datatype.FabricID
	compressed [8]byte
	// nodeID is this node's operational node id on the fabric — the
	// source node id and the nonce node id of the group messages it
	// sends (matter.js GroupSession.nodeId, fabric.nodeId).
	nodeID datatype.NodeID

	keySets map[uint16]*keySet // by GroupKeySetID
	// ipk is key set 0, the Identity Protection Key set, held apart from
	// the operational key sets: never in the session index, the CASE
	// destination identifier's keys (ipk.go).
	ipk   *keySet
	idMap map[datatype.GroupID]uint16
	// bySession indexes the epoch keys of the key sets idMap maps a
	// group to by their group session id, each list ordered by key set
	// id: the receive path's candidates ([Manager.candidates]). Built
	// once by loadFabric from keySets and idMap, which nothing changes
	// afterwards — a change installs a newly loaded fabricGroups.
	bySession map[datatype.SessionID][]candidate
	table     map[datatype.GroupID]*TableEntry
	// props is the Groupcast cluster's per-group state (matter.js
	// GroupcastServer groupProperties): existence of a Groupcast
	// membership beyond the group table, its multicast address policy and
	// its auxiliary-ACL flag.
	props map[datatype.GroupID]GroupProperties
}

// Manager holds the group state of every fabric of this node: what the
// GroupKeyManagement and Groups clusters configure, in the form the
// receive path needs to authenticate a group message and route it. Group
// membership is stack state, as in matter.js — the host supplies no part
// of it.
//
// The persisted state lives in [Store]; the manager keeps the derived
// keys and the group table in memory, loading a fabric from the store the
// first time it is needed, and is told about every change by the cluster
// servers that make it. Safe for concurrent use.
type Manager struct {
	st     Store
	logger *slog.Logger

	// storeMu is the store queue: every load from and write to the store
	// of the group state (fabric loads, Reload, ForgetFabric and the
	// mutations) takes it first and holds it across the store call, so
	// they run one at a time and the cache cannot change between a
	// mutation's read and its write. Nothing else takes it.
	storeMu sync.Mutex
	// mu guards the fields below; it is never held across a store call
	// (ADR 0026 P6), so the receive path and the CASE identity lookups
	// read the cache without waiting for the disk.
	mu        sync.RWMutex
	maxGroups int
	fabrics   map[datatype.FabricIndex]*fabricGroups
	allLoaded bool
	// owed holds the fabrics ForgetFabric dropped whose reload from the
	// store is owed (reloadOwed): each is loaded again on its own, so a
	// store failure leaves only that fabric absent.
	owed map[datatype.FabricIndex]bool
	// owedRetryAt and owedBackoff pace reloadOwed on demand (owedDue):
	// a failing load is tried again owedBackoff later, on the send
	// clock's monotonic reading; Load does not wait. Until allLoaded
	// they pace the first load of a group datagram the same way
	// (firstLoadErr, loadForDatagram).
	owedRetryAt time.Duration
	owedBackoff time.Duration
	// firstLoadErr is the error of the last failed first load (the
	// store's ListFabrics, a caller's own context error excluded),
	// returned to a group datagram without a store call until
	// owedRetryAt; nil once one succeeded or none failed.
	firstLoadErr error

	// reception is matter.js MessagingState: the replay-protection
	// window per operational key and source node, at most
	// maxGroupSendersPerKey source nodes a key, none evicted
	// ([Manager.receptionWindow] says what that keeps and what it costs).
	// In memory only, as in matter.js.
	receptionMu sync.Mutex
	reception   map[opKey]*keyReception
	// parkedReception holds, per forgotten fabric, the replay windows
	// ForgetFabric dropped with it, by operational key, until the fabric
	// is loaded again (restoreParked): a key the load brings back under
	// the same key set id gets its windows back, every other is dropped.
	parkedReception map[datatype.FabricIndex]map[opKey]parkedKey

	// memberships, tables and groupcast are told a change of the state
	// ([Manager.OnMembershipChanged], [Manager.OnGroupTableChanged],
	// [Manager.OnGroupcastChanged]).
	memberships observe.Listeners[struct{}]
	tables      observe.Listeners[datatype.FabricIndex]
	groupcast   observe.ContextListeners[datatype.FabricIndex]

	// groupMessages are told the outcome of every group message
	// ([Manager.ReportGroupMessage]).
	groupMessages observe.Listeners[GroupMessageEvent]

	// counter is the group data counter (counter.go), created on the first
	// send; counterRandom is its random start. counterMu serialises its
	// creation, held across the store's counter read: a one-slot channel, so
	// that a waiter is durably blocked for a testing/synctest bubble.
	counterMu     chan struct{}
	counter       *dataCounter
	counterRandom func() (uint32, error)

	// The send side (sender.go): the outbound group sessions, the
	// socket they leave through and the exchange id counter. senderMu is
	// never held across a store call nor taken while mu is held.
	senderMu  sync.Mutex
	senders   map[senderKey]*Sender
	transport MulticastTransport
	// revision is what every group request states ([Manager.SetInteractionModelRevision]).
	revision       datatype.InteractionModelRevision
	exchangeID     datatype.ExchangeID
	exchangeSeeded bool
	// clock selects the current epoch key of a send and paces the owed
	// reload; clockMu guards it alone, so reading it waits for no send.
	clockMu sync.Mutex
	clock   clock.Clock
}

// SetClock sets the clock that selects the current epoch key of a group
// send and paces the retry of a fabric reload [Manager.ForgetFabric] left
// owed; nil is [clock.System]. Call it before the first send and before
// the first forget.
func (m *Manager) SetClock(c clock.Clock) {
	m.clockMu.Lock()
	defer m.clockMu.Unlock()
	m.clock = clock.Or(c)
}

// NewManager returns a manager over st. logger may be nil.
func NewManager(st Store, logger *slog.Logger) (*Manager, error) {
	if st == nil {
		return nil, errors.New("groups: store is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		st:        st,
		logger:    logger,
		maxGroups: DefaultMaxGroupsPerFabric,
		fabrics:   make(map[datatype.FabricIndex]*fabricGroups),
		reception: make(map[opKey]*keyReception),

		owed:            make(map[datatype.FabricIndex]bool),
		parkedReception: make(map[datatype.FabricIndex]map[opKey]parkedKey),

		counterMu:     make(chan struct{}, 1),
		counterRandom: randomCounterStart,
		senders:       make(map[senderKey]*Sender),
		clock:         clock.System{},
	}, nil
}

// SetMaxGroupsPerFabric sets the cap AddEndpointForGroup enforces. The
// GroupKeyManagement cluster owns the value (its MaxGroupsPerFabric
// attribute) and pushes it here. Values below 1 are ignored.
func (m *Manager) SetMaxGroupsPerFabric(n int) {
	if n < 1 {
		return
	}
	m.mu.Lock()
	m.maxGroups = n
	m.mu.Unlock()
}

// MaxGroupsPerFabric returns the cap AddEndpointForGroup enforces.
func (m *Manager) MaxGroupsPerFabric() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.maxGroups
}

// OnMembershipChanged registers fn to run after the set of groups with
// member endpoints changed on any fabric — the trigger for re-joining the
// multicast addresses. fn runs synchronously, outside the manager's locks.
// Mirrors the endpointMap observers matter.js ServerGroupNetworking
// registers (packages/node/src/behavior/system/network/
// ServerGroupNetworking.ts:#registerFabricGroupObserver).
func (m *Manager) OnMembershipChanged(fn func()) {
	if fn == nil {
		return
	}
	m.memberships.Add(func(struct{}) { fn() })
}

// OnGroupTableChanged registers fn to run after a fabric's group table
// changed — a group added or removed, an endpoint joining or leaving, a
// name changing. It is the change signal of GroupKeyManagement.GroupTable
// (matter.js reports the attribute from its reactive state). fn runs
// synchronously, outside the manager's locks.
func (m *Manager) OnGroupTableChanged(fn func(fabricIndex datatype.FabricIndex)) {
	m.tables.Add(fn)
}

// observerPanic is the log message of a panic of an observer, which stops
// neither the others nor the change it was told of.
const observerPanic = "groups.observer_panic"

func (m *Manager) notify() {
	m.memberships.Emit(m.logger, observerPanic, "memberships", struct{}{})
}

func (m *Manager) notifyTable(fabricIndex datatype.FabricIndex) {
	m.tables.Emit(m.logger, observerPanic, "group_table", fabricIndex)
}

// loadFabric reads one fabric's group state from the store. Called with
// m.storeMu held and m.mu not held.
func (m *Manager) loadFabric(ctx context.Context, idx datatype.FabricIndex) (*fabricGroups, error) {
	rec, err := m.st.GetFabric(ctx, idx)
	if errors.Is(err, store.ErrFabricNotFound) {
		return nil, fmt.Errorf("%w: %d", ErrNoFabric, idx)
	}
	if err != nil {
		return nil, fmt.Errorf("groups: load fabric %d: %w", idx, err)
	}
	f := &fabricGroups{
		index: idx, fabricID: rec.FabricID, compressed: rec.CompressedID, nodeID: rec.NodeID,
		keySets: make(map[uint16]*keySet), idMap: make(map[datatype.GroupID]uint16), table: make(map[datatype.GroupID]*TableEntry),
		props: make(map[datatype.GroupID]GroupProperties),
	}
	sets, err := m.st.ListGroupKeySets(ctx, idx)
	if err != nil {
		return nil, fmt.Errorf("groups: load key sets of fabric %d: %w", idx, err)
	}
	for _, s := range sets {
		ks, err := deriveKeySet(s, rec.CompressedID)
		if err != nil {
			m.logger.Warn("groups.keyset.derive_failed",
				slog.Int("fabric_index", int(idx)), slog.Int("key_set", int(s.GroupKeySetID)), slog.Any("err", err))
			continue
		}
		// Key set 0 is the IPK. matter.js keeps it in KeySets but never
		// in the session index (KeySets.ts:#updateSessions skips id 0),
		// so it cannot authenticate a group message; its keys are the
		// CASE destination identifier's (ipk.go).
		if s.GroupKeySetID == 0 {
			f.ipk = ks
			continue
		}
		f.keySets[s.GroupKeySetID] = ks
	}
	mappings, err := m.st.ListGroupKeyMappings(ctx, idx)
	if err != nil {
		return nil, fmt.Errorf("groups: load key map of fabric %d: %w", idx, err)
	}
	for _, mp := range mappings {
		f.idMap[mp.GroupID] = mp.GroupKeySetID
	}
	table, err := m.st.ListGroupTable(ctx, idx)
	if err != nil {
		return nil, fmt.Errorf("groups: load group table of fabric %d: %w", idx, err)
	}
	for _, e := range table {
		f.table[e.GroupID] = &TableEntry{GroupID: e.GroupID, GroupName: cloneName(e.GroupName), Endpoints: slices.Clone(e.Endpoints)}
	}
	props, err := m.st.ListGroupcastGroups(ctx, idx)
	if err != nil {
		return nil, fmt.Errorf("groups: load groupcast groups of fabric %d: %w", idx, err)
	}
	for _, g := range props {
		f.props[g.GroupID] = GroupProperties{McastAddrPolicy: groupcastdef.MulticastAddrPolicyEnum(g.McastAddrPolicy), HasAuxiliaryACL: g.HasAuxiliaryACL}
	}
	f.indexSessions()
	return f, nil
}

// indexSessions builds f.bySession from f.keySets and f.idMap.
func (f *fabricGroups) indexSessions() {
	inMap := make(map[uint16]bool, len(f.idMap))
	for _, ks := range f.idMap {
		inMap[ks] = true
	}
	ids := make([]uint16, 0, len(f.keySets))
	for id := range f.keySets {
		if inMap[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	f.bySession = make(map[datatype.SessionID][]candidate)
	for _, id := range ids {
		for _, e := range f.keySets[id].epochs {
			f.bySession[e.sessionID] = append(f.bySession[e.sessionID], candidate{fabric: f, keySetID: id, epoch: e})
		}
	}
}

// deriveKeySet computes the operational form of a stored key set.
// Mirrors matter.js FabricGroups.setFromGroupKeySet.
func deriveKeySet(s store.GroupKeySet, compressed [8]byte) (*keySet, error) {
	ks := &keySet{id: s.GroupKeySetID}
	starts := [3]uint64{s.EpochStart0, s.EpochStart1, s.EpochStart2}
	for slot, ek := range [][]byte{s.EpochKey0, s.EpochKey1, s.EpochKey2} {
		if len(ek) == 0 {
			continue
		}
		op, err := OperationalKey(ek, compressed)
		if err != nil {
			return nil, err
		}
		sid, err := SessionID(op)
		if err != nil {
			return nil, err
		}
		priv, err := PrivacyKey(op)
		if err != nil {
			return nil, err
		}
		ccm, err := aesccm.New(op)
		if err != nil {
			return nil, err
		}
		ks.epochs = append(ks.epochs, epochKey{key: opKey(op), privacy: priv, sessionID: sid, ccm: ccm, start: starts[slot]})
	}
	if len(ks.epochs) == 0 {
		return nil, fmt.Errorf("groups: key set %d has no epoch key", s.GroupKeySetID)
	}
	return ks, nil
}

// fabricStore returns the loaded fabric, loading it on first use. Called
// with m.storeMu held and m.mu not held: the store is read without mu,
// the loaded fabric installed under it.
func (m *Manager) fabricStore(ctx context.Context, idx datatype.FabricIndex) (*fabricGroups, error) {
	m.mu.RLock()
	f, ok := m.fabrics[idx]
	m.mu.RUnlock()
	if ok {
		return f, nil
	}
	f, err := m.loadFabric(ctx, idx)
	if err != nil {
		return nil, err
	}
	m.installLocked(f)
	return f, nil
}

// change runs fn, a mutation of the fabric idx, as one step of the store
// queue. fn computes the change from the loaded state under mu, writes it to
// the store without mu, and applies it under mu again; what it returns, change
// returns. The queue is free once change returned: the caller tells the
// observers then.
func (m *Manager) change(ctx context.Context, idx datatype.FabricIndex, fn func(f *fabricGroups) error) error {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	f, err := m.fabricStore(ctx, idx)
	if err != nil {
		return err
	}
	return fn(f)
}

// installLocked publishes the fabric f just loaded: its parked replay
// windows are restored first (restoreParked), so no decode can pick the
// fabric's keys before their windows are back. m.storeMu is held.
func (m *Manager) installLocked(f *fabricGroups) {
	m.restoreParked(f)
	m.mu.Lock()
	m.fabrics[f.index] = f
	delete(m.owed, f.index)
	m.mu.Unlock()
}

// reloadOwed loads again every fabric ForgetFabric left owed, each on its
// own: one the store no longer holds is no longer owed and its parked
// windows go; one whose load fails stays owed and absent, its error in the
// result; the others are not touched.
func (m *Manager) reloadOwed(ctx context.Context) error {
	m.mu.RLock()
	n := len(m.owed)
	m.mu.RUnlock()
	if n == 0 {
		return nil
	}
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	m.mu.Lock()
	idxs := make([]datatype.FabricIndex, 0, len(m.owed))
	for idx := range m.owed {
		idxs = append(idxs, idx)
	}
	slices.Sort(idxs)
	for _, idx := range idxs {
		if _, loaded := m.fabrics[idx]; loaded { // a lazy load came first
			delete(m.owed, idx)
		}
	}
	m.mu.Unlock()
	var errs []error
	for _, idx := range idxs {
		m.mu.RLock()
		still := m.owed[idx]
		m.mu.RUnlock()
		if !still {
			continue
		}
		f, err := m.loadFabric(ctx, idx)
		switch {
		case errors.Is(err, ErrNoFabric):
			m.mu.Lock()
			delete(m.owed, idx)
			m.mu.Unlock()
			m.dropParked(idx)
		case err != nil:
			errs = append(errs, err)
		default:
			m.installLocked(f)
		}
	}
	return errors.Join(errs...)
}

// view runs fn on the loaded fabric with m.mu held for reading; what fn
// returns, view returns. A fabric not loaded yet is loaded first under
// m.storeMu, without mu (fabricStore).
func (m *Manager) view(ctx context.Context, idx datatype.FabricIndex, fn func(f *fabricGroups) error) error {
	for range 3 { // a ForgetFabric between the load and the read loads it again
		if seen, err := m.viewLoaded(idx, fn); seen {
			return err
		}
		if err := m.change(ctx, idx, func(*fabricGroups) error { return nil }); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: %d", ErrNoFabric, idx)
}

// viewLoaded is [Manager.view] of a fabric that is loaded; seen is false,
// and fn did not run, for any other.
func (m *Manager) viewLoaded(idx datatype.FabricIndex, fn func(f *fabricGroups) error) (seen bool, err error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	f, ok := m.fabrics[idx]
	if !ok {
		return false, nil
	}
	return true, fn(f)
}

// loadMode is who asks [Manager.ensureAllLoaded] for every fabric.
type loadMode int

const (
	// loadForLoad is [Manager.Load]: the first load is tried at once and
	// an owed reload is left to Load, which runs it itself, once.
	loadForLoad loadMode = iota
	// loadOnDemand is an authenticated caller (an attribute read, the ACL
	// check, the auxiliary ACL sync, the membership list): the first load
	// is tried at once, an owed reload at most once per interval.
	loadOnDemand
	// loadForDatagram is a group datagram, unauthenticated: the first
	// load and an owed reload are each tried at most once per interval,
	// so a group sender cannot drive a store read per datagram while the
	// store fails.
	loadForDatagram
)

// ensureAllLoaded loads every fabric the store knows the first time a
// caller needs them all; mode says who asks. Mirrors
// GroupKeyManagementServer #online, which restores the key sets, the key
// map and the group endpoint map of every fabric at startup ("fd65e989:
// restore group endpoint mappings").
func (m *Manager) ensureAllLoaded(ctx context.Context, mode loadMode) error {
	m.mu.RLock()
	done := m.allLoaded
	m.mu.RUnlock()
	if done && mode == loadForLoad {
		return nil
	}
	if done {
		// A fabric ForgetFabric left owed is tried on its own; its failure
		// leaves it absent and does not fail the call for the others
		// ([Manager.Load] returns it). It is tried at most once per
		// interval, so a group sender cannot drive a store read per
		// datagram while the store fails.
		if m.owedDue() {
			m.noteOwedResult(m.reloadOwed(ctx))
		}
		return nil
	}
	// A group datagram's first load is paced the same way: after a failed
	// ListFabrics it gets that error, fail-closed, without a store call
	// until the interval passed. An authenticated caller and
	// [Manager.Load] try the store at once; their failure moves the
	// datagrams' deadline too, their success ends the pacing.
	if err := m.firstLoadPaced(mode); err != nil {
		return err
	}
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	m.mu.RLock()
	done = m.allLoaded
	m.mu.RUnlock()
	if done {
		return nil
	}
	if err := m.firstLoadPaced(mode); err != nil { // one failed meanwhile
		return err
	}
	recs, err := m.st.ListFabrics(ctx)
	if err != nil {
		err = fmt.Errorf("groups: list fabrics: %w", err)
		if ctx.Err() != nil {
			// The caller's own context ended: the store did not fail, and
			// its error is not handed to the next datagram.
			return err
		}
		// A datagram's attempt is always due (firstLoadPaced). An
		// authenticated caller's or Load's is not paced, so it moves the
		// backoff only when the datagrams' attempt was due — a burst of
		// reads inside one interval is one step, not one per read.
		if mode == loadForDatagram || m.firstLoadDue() {
			m.noteOwedResult(err)
		}
		m.mu.Lock()
		m.firstLoadErr = err
		m.mu.Unlock()
		return err
	}
	// The list succeeded: the pacing starts afresh for the owed reloads.
	m.noteOwedResult(nil)
	m.mu.Lock()
	m.firstLoadErr = nil
	m.mu.Unlock()
	listed := make(map[datatype.FabricIndex]bool, len(recs))
	var failed []error
	for i := range recs {
		idx := recs[i].FabricIndex
		listed[idx] = true
		if _, err := m.fabricStore(ctx, idx); err != nil {
			// The fabric the store cannot read stays absent and owed —
			// tried again on its own, paced, as a fabric ForgetFabric
			// dropped is — and the others load and serve.
			m.logger.Warn("groups.load_failed",
				slog.Int("fabric_index", int(idx)),
				slog.Any("err", err))
			m.mu.Lock()
			m.owed[idx] = true
			m.mu.Unlock()
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		m.noteOwedResult(errors.Join(failed...))
	}
	m.mu.Lock()
	m.allLoaded = true
	for idx := range m.owed {
		if !listed[idx] {
			delete(m.owed, idx)
		}
	}
	m.mu.Unlock()
	// The parked windows of a fabric the store no longer lists go.
	m.receptionMu.Lock()
	for idx := range m.parkedReception {
		if !listed[idx] {
			delete(m.parkedReception, idx)
		}
	}
	m.receptionMu.Unlock()
	return nil
}

// Load restores every fabric's group state from the store. Optional: the
// manager loads on demand; a host calls Load at start-up so the multicast
// memberships of persisted groups are joined before the first group
// message is due.
//
// A fabric [Manager.ForgetFabric] dropped while the store still holds it
// is loaded again here, at once — or by a receive once the retry interval
// has passed (1 s after a failure, doubling to 60 s). Load returns the
// error of one that fails, which stays absent while the others serve.
// Only Load announces the multicast memberships again; a receive-path
// reload restores the keys, not the memberships.
func (m *Manager) Load(ctx context.Context) error {
	if err := m.ensureAllLoaded(ctx, loadForLoad); err != nil {
		return err
	}
	err := m.reloadOwed(ctx)
	m.noteOwedResult(err)
	m.notify()
	return err
}

// firstLoadPaced returns the last first-load error while a group datagram
// (loadForDatagram) is not due to try the store again; nil when it is,
// when none failed, and for every other mode.
func (m *Manager) firstLoadPaced(mode loadMode) error {
	if mode != loadForDatagram || m.firstLoadDue() {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.firstLoadErr
}

// firstLoadDue reports whether a group datagram's first load would try the
// store now: none failed yet, or the interval passed.
func (m *Manager) firstLoadDue() bool {
	m.mu.RLock()
	err, at := m.firstLoadErr, m.owedRetryAt
	m.mu.RUnlock()
	return err == nil || m.monotonic() >= at
}

// Pacing of an owed reload that keeps failing: the first retry after
// owedRetryFirst, doubling up to owedRetryMax.
const (
	owedRetryFirst = time.Second
	owedRetryMax   = time.Minute
)

// owedDue reports whether an owed reload is due on demand and, when it
// is, claims the attempt: concurrent callers do not try it twice.
func (m *Manager) owedDue() bool {
	m.mu.RLock()
	n := len(m.owed)
	m.mu.RUnlock()
	if n == 0 {
		return false
	}
	now := m.monotonic()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.owed) == 0 || now < m.owedRetryAt {
		return false
	}
	m.owedRetryAt = now + max(m.owedBackoff, owedRetryFirst)
	return true
}

// noteOwedResult sets the next on-demand attempt after one ended with
// err: none owed after a success, owedRetryFirst doubling up to
// owedRetryMax after a failure.
func (m *Manager) noteOwedResult(err error) {
	now := m.monotonic()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		m.owedBackoff, m.owedRetryAt = 0, 0
		return
	}
	switch {
	case m.owedBackoff == 0:
		m.owedBackoff = owedRetryFirst
	case m.owedBackoff < owedRetryMax:
		m.owedBackoff = min(2*m.owedBackoff, owedRetryMax)
	}
	m.owedRetryAt = now + m.owedBackoff
}

// monotonic is the send clock's monotonic reading.
func (m *Manager) monotonic() time.Duration {
	m.clockMu.Lock()
	defer m.clockMu.Unlock()
	return clock.MonotonicOf(m.clock)
}

// Reload re-reads one fabric's key sets and GroupKeyMap from the store
// after GroupKeyManagement changed them (KeySetWrite, KeySetRemove, a
// GroupKeyMap write). The reception state of an operational key that no
// key set derives any more is forgotten, so a later key set reusing that
// epoch key re-synchronises on its first message instead of being taken
// for a replay. A [Sender] whose key is no longer its group's ends: once
// Reload returned it sends nothing more ([ErrSenderEnded]). Mirrors
// matter.js FabricGroups.setFromGroupKeySet /
// removeGroupKeySet with #forgetUnreferencedReceptionState, and
// Groups.idMap's setter.
func (m *Manager) Reload(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	ended, err := m.reload(ctx, fabricIndex)
	if err != nil {
		return err
	}
	endSenders(ended, ErrSenderEnded)
	// A GroupKeyMap change moves Membership's KeySetId. Mirrors
	// GroupcastServer's groupKeyMap$Changed reactor (#deriveNow).
	m.notifyGroupcast(ctx, fabricIndex)
	return nil
}

// reload is the part of [Manager.Reload] that runs as one step of the store
// queue: it installs the fabric as the store holds it and returns the senders
// whose key its group lost, for the caller to end without a lock.
func (m *Manager) reload(ctx context.Context, fabricIndex datatype.FabricIndex) ([]*Sender, error) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	f, err := m.loadFabric(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if prev := m.fabrics[fabricIndex]; prev != nil {
		// The group table and the Groupcast properties are owned by this
		// manager; keep the in-memory copies (no mutation ran while
		// storeMu was held).
		f.table = prev.table
		f.props = prev.props
	}
	m.mu.Unlock()
	m.installLocked(f)
	ended := m.takeSenders(fabricIndex, func(s *Sender) bool { return !f.hasKey(s.groupID, s.key) })
	// Under storeMu: its live-key snapshot and its drop cannot straddle
	// another fabric's install, whose restored windows it would drop.
	m.forgetUnreferenced()
	return ended, nil
}

// ReloadNodeID re-reads this node's operational node id on one fabric from
// the store after an UpdateNOC, whose new NOC may carry another node id
// (and a rollback the old one): the source node id of the group messages
// the manager sends and the local node id of those it receives. Nothing
// else of the fabric is re-read and no observer runs — no key set,
// GroupKeyMap or membership moved. A fabric the manager has not loaded is
// left to its first load. Mirrors matter.js GroupSession, whose nodeId
// is read from the fabric the manager resolves on every access
// (packages/protocol/src/session/GroupSession.ts:235-237, :251-253 at
// 2fc8945be).
func (m *Manager) ReloadNodeID(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	rec, err := m.st.GetFabric(ctx, fabricIndex)
	if errors.Is(err, store.ErrFabricNotFound) {
		return fmt.Errorf("%w: %d", ErrNoFabric, fabricIndex)
	}
	if err != nil {
		return fmt.Errorf("groups: read node id of fabric %d: %w", fabricIndex, err)
	}
	m.mu.Lock()
	if f, ok := m.fabrics[fabricIndex]; ok {
		f.nodeID = rec.NodeID
	}
	m.mu.Unlock()
	return nil
}

// ForgetFabric drops a removed fabric's group state, its reception state
// and its multicast memberships. The store's cascade has already removed
// the rows. Mirrors the FabricManager `deleting` handling of matter.js
// ServerGroupNetworking and the fabric's own disposal.
//
// The fabric's Groupcast properties go with it, as matter.js
// GroupcastServer #handleFabricDeleted drops the departed fabric's
// groupProperties.
//
// The replay windows the fabric's keys held are parked, not discarded:
// a fail-closed path forgets a fabric and loads it again from the store,
// and an unprimed window takes the first counter it sees, so a recorded
// datagram would be admitted once after the reload. The next load of the
// fabric index gives a key it brings back under the same key set id its
// windows again and drops the rest (restoreParked).
//
// The fabric's reload from the store is owed (reloadOwed): the next
// [Manager.Load] loads it again on its own at once, a receive once the
// retry interval has passed (the first receive after the forget, then 1 s
// after a failure, doubling to 60 s). For a removed fabric that finds no
// row, and its parked windows go; a fabric the store still holds comes
// back — its keys on either path, its multicast memberships only through
// Load. While its load fails it stays absent and the other fabrics serve
// from memory. ForgetFabric waits for a store read in progress (storeMu),
// as every mutation does.
func (m *Manager) ForgetFabric(fabricIndex datatype.FabricIndex) {
	m.storeMu.Lock() // no load or mutation installs the fabric again meanwhile
	m.mu.Lock()
	f, had := m.fabrics[fabricIndex]
	delete(m.fabrics, fabricIndex)
	// Its reload is owed: the next Load or receive loads this fabric again
	// on its own (reloadOwed) — a fabric the store still holds (a
	// fail-closed path forgets it and loads it again) comes back, a
	// removed one does not, and a store failure leaves only it absent.
	if len(m.owed) == 0 {
		// A new debt starts unpaced: a deadline left by a debt another
		// route cleared (Reload, a lazy load) does not hold it back. A
		// repeated forget of an owed fabric keeps the pacing.
		m.owedRetryAt, m.owedBackoff = 0, 0
	}
	m.owed[fabricIndex] = true
	m.mu.Unlock()
	// Under storeMu: no load can restore the fabric before its windows
	// are parked.
	m.park(fabricIndex, f, m.forgetUnreferenced())
	m.storeMu.Unlock()
	m.closeSenders(fabricIndex)
	if had {
		m.notify()
		m.notifyGroupcast(context.Background(), fabricIndex)
	}
}

// forgetUnreferenced drops reception state for operational keys no
// loaded key set derives and returns what it dropped, by key.
func (m *Manager) forgetUnreferenced() map[opKey]*keyReception {
	live := make(map[opKey]struct{})
	m.mu.RLock()
	for _, f := range m.fabrics {
		for _, ks := range f.keySets {
			for _, e := range ks.epochs {
				live[e.key] = struct{}{}
			}
		}
	}
	m.mu.RUnlock()
	m.receptionMu.Lock()
	dropped := map[opKey]*keyReception{}
	for k, r := range m.reception {
		if _, ok := live[k]; !ok {
			dropped[k] = r
			delete(m.reception, k)
		}
	}
	m.receptionMu.Unlock()
	return dropped
}

// dropParked discards what ForgetFabric parked for idx.
func (m *Manager) dropParked(idx datatype.FabricIndex) {
	m.receptionMu.Lock()
	delete(m.parkedReception, idx)
	m.receptionMu.Unlock()
}

// keyReception is what the manager keeps of the messages received under one
// operational key.
type keyReception struct {
	// windows are the replay windows by source node id.
	windows map[uint64]*mrp.Window
	// full tells that the key refused a sender at maxGroupSendersPerKey;
	// the refusal is logged once.
	full bool
}

// parkedKey is one operational key's replay windows, parked by
// ForgetFabric, and the ids of the fabric's key sets that derived it.
type parkedKey struct {
	keySets []uint16
	windows map[uint64]*mrp.Window
}

// park keeps the windows of dropped that f's key sets derived, for the
// next load of fabric idx; whatever an earlier forget parked for idx is
// replaced. f nil (a fabric that was not loaded) parks nothing and keeps
// what an earlier forget parked.
func (m *Manager) park(idx datatype.FabricIndex, f *fabricGroups, dropped map[opKey]*keyReception) {
	if f == nil {
		// Not loaded since an earlier forget (its load failed): what that
		// forget parked stays for the load that succeeds.
		return
	}
	m.receptionMu.Lock()
	defer m.receptionMu.Unlock()
	delete(m.parkedReception, idx)
	if len(dropped) == 0 {
		return
	}
	parked := map[opKey]parkedKey{}
	for id, ks := range f.keySets {
		for _, e := range ks.epochs {
			r, ok := dropped[e.key]
			if !ok {
				continue
			}
			pk := parked[e.key]
			pk.windows = r.windows
			pk.keySets = append(pk.keySets, id)
			parked[e.key] = pk
		}
	}
	if len(parked) > 0 {
		m.parkedReception[idx] = parked
	}
}

// restoreParked gives the fabric f just loaded the windows ForgetFabric
// parked for its index: a key one of its key sets derives under the same
// key set id gets them back — merged into a window set created after the
// forget, the parked window winning per source node; every other parked
// window is dropped. A decode in flight across the forget no longer
// creates one (it is dropped); the merge stays for a window another
// fabric deriving the same key created.
func (m *Manager) restoreParked(f *fabricGroups) {
	m.receptionMu.Lock()
	defer m.receptionMu.Unlock()
	parked, ok := m.parkedReception[f.index]
	if !ok {
		return
	}
	delete(m.parkedReception, f.index)
	for id, ks := range f.keySets {
		for _, e := range ks.epochs {
			pk, ok := parked[e.key]
			if !ok || !slices.Contains(pk.keySets, id) {
				continue
			}
			cur, held := m.reception[e.key]
			if !held {
				m.reception[e.key] = &keyReception{windows: pk.windows}
				continue
			}
			maps.Copy(cur.windows, pk.windows)
		}
	}
}

// Fabrics returns the index of every fabric the store knows, ascending,
// loading each one's group state first.
func (m *Manager) Fabrics(ctx context.Context) ([]datatype.FabricIndex, error) {
	if err := m.ensureAllLoaded(ctx, loadOnDemand); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fabricIndexesLocked(), nil
}

// StoredFabrics returns the index of every fabric the store holds right
// now, ascending — unlike Fabrics, which lists those the manager has
// loaded, it includes a fabric added since.
func (m *Manager) StoredFabrics(ctx context.Context) ([]datatype.FabricIndex, error) {
	recs, err := m.st.ListFabrics(ctx)
	if err != nil {
		return nil, fmt.Errorf("groups: list fabrics: %w", err)
	}
	out := make([]datatype.FabricIndex, 0, len(recs))
	for i := range recs {
		out = append(out, recs[i].FabricIndex)
	}
	slices.Sort(out)
	return out, nil
}

// fabricIndexesLocked returns the loaded fabric indexes ascending. Called
// with m.mu held.
func (m *Manager) fabricIndexesLocked() []datatype.FabricIndex {
	return slices.Sorted(maps.Keys(m.fabrics))
}

// HasKeyMapping reports whether the fabric's GroupKeyMap maps groupID to
// a key set. matter.js GroupsServer.addGroup answers UnsupportedAccess for
// a group without one (`fabric.groups.groupKeyIdMap.has(groupId)`).
func (m *Manager) HasKeyMapping(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (bool, error) {
	var mapped bool
	err := m.view(ctx, fabricIndex, func(f *fabricGroups) error {
		_, mapped = f.idMap[groupID]
		return nil
	})
	return mapped, err
}

// HasUsableKey tells whether a message to the group could be sealed:
// GroupKeyMap may name a key set that was never written or is gone (matter.js
// BindingManager #holdsGroupKey, BindingManager.ts:466-474 at 2fc8945be).
func (m *Manager) HasUsableKey(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) (bool, error) {
	var held bool
	err := m.view(ctx, fabricIndex, func(f *fabricGroups) error {
		if ksID, ok := f.idMap[groupID]; ok {
			_, held = f.keySets[ksID]
		}
		return nil
	})
	return held, err
}

// GroupTable returns the fabric's group table ordered by group id.
func (m *Manager) GroupTable(ctx context.Context, fabricIndex datatype.FabricIndex) ([]TableEntry, error) {
	var out []TableEntry
	err := m.view(ctx, fabricIndex, func(f *fabricGroups) error {
		out = make([]TableEntry, 0, len(f.table))
		for _, id := range slices.Sorted(maps.Keys(f.table)) {
			e := f.table[id]
			out = append(out, TableEntry{GroupID: e.GroupID, GroupName: cloneName(e.GroupName), Endpoints: slices.Clone(e.Endpoints)})
		}
		return nil
	})
	return out, err
}

// AddEndpointForGroup makes endpoint a member of groupID on the fabric and
// sets the group's name; a nil name leaves the entry without one. A new
// group beyond MaxGroupsPerFabric is refused with [ErrResourceExhausted].
// Mirrors matter.js GroupKeyManagementServer.addEndpointForGroup
// (GroupKeyManagementServer.ts:615-644 at 2fc8945be): an existing group
// gains the endpoint (once) and always takes the new name, nil included.
func (m *Manager) AddEndpointForGroup(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID, endpoint datatype.EndpointNumber, name *string) error {
	name = cloneName(name)
	var exists bool
	if err := m.change(ctx, fabricIndex, func(f *fabricGroups) error {
		m.mu.RLock()
		e, held := f.table[groupID]
		full, maxGroups := len(f.table) >= m.maxGroups, m.maxGroups
		next := TableEntry{GroupID: groupID, GroupName: name}
		if held {
			next.Endpoints = slices.Clone(e.Endpoints)
		}
		m.mu.RUnlock()
		if !held && full {
			return fmt.Errorf("%w: maximum is %d", ErrResourceExhausted, maxGroups)
		}
		if !slices.Contains(next.Endpoints, endpoint) {
			next.Endpoints = append(next.Endpoints, endpoint)
		}
		if err := m.st.UpsertGroupTableEntry(ctx, store.GroupTableEntry{
			FabricIndex: fabricIndex, GroupID: groupID, GroupName: name, Endpoints: next.Endpoints,
		}); err != nil {
			return fmt.Errorf("groups: persist group %d: %w", groupID, err)
		}
		m.mu.Lock()
		f.table[groupID] = &next
		m.mu.Unlock()
		exists = held
		return nil
	}); err != nil {
		return err
	}
	attrs := []any{
		slog.Int("fabric_index", int(fabricIndex)), slog.Int("group_id", int(groupID)),
		slog.Int("endpoint", int(endpoint)),
	}
	if name != nil {
		attrs = append(attrs, slog.String("name", *name))
	}
	m.logger.Info("groups.endpoint_added", attrs...)
	m.notifyTable(fabricIndex)
	m.notifyGroupcast(ctx, fabricIndex)
	if !exists {
		m.notify()
	}
	return nil
}

// RemoveEndpoint removes endpoint from groupID — or, with all set, from
// every group of the fabric — and reports whether it was a member of any.
// A group whose last endpoint leaves is removed. Mirrors matter.js
// GroupKeyManagementServer.removeEndpoint.
func (m *Manager) RemoveEndpoint(ctx context.Context, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, groupID datatype.GroupID, all bool) (bool, error) {
	return m.removeEndpoint(ctx, fabricIndex, endpoint, groupID, all, false)
}

// RemoveEndpointRetainingSender removes endpoint from groupID as
// [Manager.RemoveEndpoint] does, except that a group losing its last
// endpoint keeps its Groupcast properties and so stays a sender-only
// member of the Groupcast Membership list — the Sender feature's
// kKeepGroupIfEmpty. The Groupcast server uses it where matter.js
// GroupcastServer marks a group retainedSenderOnly (GroupcastServer.ts:341 for
// a join, GroupcastServer.ts:366 for a leave, at 2fc8945be), a mark its prune
// consumes instead of deleting the group (GroupcastServer.ts:699-714). Here the
// prune runs inside the removal, so this call is the mark.
func (m *Manager) RemoveEndpointRetainingSender(ctx context.Context, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, groupID datatype.GroupID) (bool, error) {
	return m.removeEndpoint(ctx, fabricIndex, endpoint, groupID, false, true)
}

func (m *Manager) removeEndpoint(ctx context.Context, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, groupID datatype.GroupID, all, retainSender bool) (bool, error) {
	// A store error ends the walk; what was removed before it is announced
	// all the same, or the multicast memberships and the GroupTable
	// subscribers would stay on the state before until the next change.
	var (
		existing bool // the endpoint was in one of the groups
		applied  bool // the table changed
		removed  bool // a group lost its last endpoint
	)
	err := m.change(ctx, fabricIndex, func(f *fabricGroups) error {
		m.mu.RLock()
		ids := make([]datatype.GroupID, 0, len(f.table))
		for id := range f.table {
			ids = append(ids, id)
		}
		m.mu.RUnlock()
		slices.Sort(ids)
		for _, id := range ids {
			if !all && id != groupID {
				continue
			}
			m.mu.RLock()
			e := *f.table[id]
			_, hasProps := f.props[id]
			m.mu.RUnlock()
			if !slices.Contains(e.Endpoints, endpoint) {
				continue
			}
			existing = true
			rest := slices.DeleteFunc(slices.Clone(e.Endpoints), func(ep datatype.EndpointNumber) bool { return ep == endpoint })
			if len(rest) == 0 {
				if err := m.st.RemoveGroupTableEntry(ctx, fabricIndex, id); err != nil {
					return fmt.Errorf("groups: remove group %d: %w", id, err)
				}
				m.mu.Lock()
				delete(f.table, id)
				m.mu.Unlock()
				applied, removed = true, true
				// A group that lost its last endpoint is deleted, not kept as
				// a Groupcast member without endpoints: matter.js
				// GroupcastServer #handleGroupTableChanged /
				// #applyPendingAndDerive prune the groupProperties of a group
				// that left the group table (CHIP kDeleteGroupIfEmpty) unless
				// a Groupcast command kept it sender-only (retainSender, the
				// retainedSenderOnly mark).
				if hasProps && !retainSender {
					if err := m.st.RemoveGroupcastGroup(ctx, fabricIndex, id); err != nil {
						return fmt.Errorf("groups: remove groupcast group %d: %w", id, err)
					}
					m.mu.Lock()
					delete(f.props, id)
					m.mu.Unlock()
				}
				continue
			}
			if err := m.st.UpsertGroupTableEntry(ctx, store.GroupTableEntry{
				FabricIndex: fabricIndex, GroupID: id, GroupName: e.GroupName, Endpoints: rest,
			}); err != nil {
				return fmt.Errorf("groups: persist group %d: %w", id, err)
			}
			m.mu.Lock()
			f.table[id] = &TableEntry{GroupID: id, GroupName: e.GroupName, Endpoints: rest}
			m.mu.Unlock()
			applied = true
		}
		return nil
	})
	if removed {
		m.endMovedSenders(fabricIndex) // the group's properties may be gone with it
	}
	if applied {
		m.notifyTable(fabricIndex)
		m.notifyGroupcast(ctx, fabricIndex)
	}
	if removed {
		m.notify()
	}
	return existing, err
}

// Membership is one joined group of a fabric: the multicast address the
// node must listen on for it.
type Membership struct {
	FabricIndex datatype.FabricIndex
	GroupID     datatype.GroupID
	Address     net.IP
}

// Memberships returns, for every loaded fabric, each group that has a
// member endpoint, with its multicast address — the addresses the node's
// socket must have joined. Membership follows group existence, not key
// availability, as in matter.js ServerGroupNetworking. The address follows
// the group's multicast policy ([Manager.MulticastAddressFor]): every
// group a Groupcast JoinGroup put on IanaAddr shares [IANAGroupcastAddress],
// so callers deduplicate by address. Loads every fabric first.
func (m *Manager) Memberships(ctx context.Context) ([]Membership, error) {
	if err := m.ensureAllLoaded(ctx, loadOnDemand); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Membership
	for _, idx := range m.fabricIndexesLocked() {
		f := m.fabrics[idx]
		ids := make([]datatype.GroupID, 0, len(f.table))
		for id, e := range f.table {
			if len(e.Endpoints) > 0 {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			out = append(out, Membership{FabricIndex: idx, GroupID: id, Address: f.multicastAddress(id)})
		}
	}
	return out, nil
}

// sendClock is the time that selects a send's epoch key.
func (m *Manager) sendClock() time.Time {
	m.clockMu.Lock()
	defer m.clockMu.Unlock()
	return m.clock.Now()
}
