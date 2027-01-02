// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package netinfra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/thread"
)

// ThreadNetworkDirectory (0x0453) after connectedhomeip
// src/app/clusters/thread-network-directory-server/
// ThreadNetworkDirectoryCluster.cpp at 043d5633, cited below by line; the
// store after ThreadNetworkDirectoryStorage.h there.

// ExtendedPanIDLen is the size of a Thread Extended PAN ID
// (ThreadNetworkDirectoryStorage.h:43-46).
const ExtendedPanIDLen = 8

// maxDatasetLen is the largest operational dataset
// (ThreadNetworkDirectoryStorage.h:34, kMaxThreadDatasetLen; the AddNetwork
// field's constraint "max 254"), chip's kSizeOperationalDataset.
const maxDatasetLen = thread.MaxDatasetLen

// DefaultThreadNetworkCapacity is the capacity of the in-memory store:
// chip's default CHIP_CONFIG_MAX_THREAD_NETWORK_DIRECTORY_STORAGE_CAPACITY,
// twice CHIP_CONFIG_MAX_FABRICS (src/lib/core/CHIPConfig.h:1891, CHIPConfig.h:799).
const DefaultThreadNetworkCapacity = 32

// ErrStoreFull is the in-memory store refusing a new network beyond its
// capacity (DefaultThreadNetworkDirectoryStorage.cpp:92, NO_MEMORY).
var ErrStoreFull = errors.New("netinfra: the Thread network store is full")

// ErrInvalidThreadNetworks is a store whose datasets the server cannot
// serve: one that is not a dataset AddNetwork accepts, two of the same
// Extended PAN ID, or more than the capacity.
var ErrInvalidThreadNetworks = errors.New("netinfra: the Thread network store holds invalid datasets")

// MemoryThreadNetworkStore is a [tdir.ThreadNetworkStore] in memory, the
// server's default: networks in the order they were first added, an
// update keeping its place, and the preferred network.
type MemoryThreadNetworkStore struct {
	capacity uint8

	// mu guards datasets, by Extended PAN ID, preferred and hasPreferred.
	mu           sync.Mutex
	datasets     ordered.Map[string, []byte]
	preferred    []byte
	hasPreferred bool
}

// NewMemoryThreadNetworkStore returns an empty in-memory store of
// capacity networks; 0 is [DefaultThreadNetworkCapacity].
func NewMemoryThreadNetworkStore(capacity uint8) *MemoryThreadNetworkStore {
	if capacity == 0 {
		capacity = DefaultThreadNetworkCapacity
	}
	return &MemoryThreadNetworkStore{capacity: capacity}
}

// Capacity implements [tdir.ThreadNetworkStore].
func (m *MemoryThreadNetworkStore) Capacity() uint8 { return m.capacity }

// LoadNetworks implements [tdir.ThreadNetworkStore].
func (m *MemoryThreadNetworkStore) LoadNetworks(context.Context) ([][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, 0, m.datasets.Len())
	for ds := range m.datasets.Values() {
		out = append(out, slices.Clone(ds))
	}
	return out, nil
}

// SaveNetwork implements [tdir.ThreadNetworkStore]: [ErrStoreFull] for a new
// network beyond the capacity, as chip's default storage refuses one
// (DefaultThreadNetworkDirectoryStorage.cpp:90-92).
func (m *MemoryThreadNetworkStore) SaveNetwork(_ context.Context, extendedPanID, dataset []byte) error {
	if len(extendedPanID) != ExtendedPanIDLen || len(dataset) == 0 || len(dataset) > maxDatasetLen {
		return fmt.Errorf("netinfra: SaveNetwork: Extended PAN ID of %d bytes or dataset of %d bytes", len(extendedPanID), len(dataset))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	id := string(extendedPanID)
	if !m.datasets.Has(id) && m.datasets.Len() >= int(m.capacity) {
		return ErrStoreFull
	}
	m.datasets.Set(id, slices.Clone(dataset))
	return nil
}

// LoadPreferred implements [tdir.ThreadNetworkStore]: ok false until a
// SavePreferred.
func (m *MemoryThreadNetworkStore) LoadPreferred(context.Context) (extendedPanID []byte, ok bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.preferred), m.hasPreferred, nil
}

// SavePreferred implements [tdir.ThreadNetworkStore]; nil or empty is null.
func (m *MemoryThreadNetworkStore) SavePreferred(_ context.Context, extendedPanID []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.preferred, m.hasPreferred = nil, true
	if len(extendedPanID) > 0 {
		m.preferred = slices.Clone(extendedPanID)
	}
	return nil
}

// RemoveNetwork implements [tdir.ThreadNetworkStore]; a network not stored is
// no error.
func (m *MemoryThreadNetworkStore) RemoveNetwork(_ context.Context, extendedPanID []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.datasets.Delete(string(extendedPanID))
	return nil
}

// ThreadDirectoryConfig carries the ThreadNetworkDirectory server's
// construction parameters.
type ThreadDirectoryConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Store persists the datasets; a [MemoryThreadNetworkStore] of
	// [DefaultThreadNetworkCapacity] when nil.
	Store tdir.ThreadNetworkStore
	// PreferredExtendedPanID is the preferred network the server starts
	// with when the store has none saved (LoadPreferred ok false), nil for
	// none; it must name a stored network.
	PreferredExtendedPanID []byte
	// Logger receives the refusals chip logs (ChipLogError,
	// ThreadNetworkDirectoryCluster.cpp:274-333); slog.Default when nil. A
	// dataset is never logged.
	Logger *slog.Logger
}

// directoryEntry is one stored network: its dataset and what
// ThreadNetworks and the timestamp check read from it.
type directoryEntry struct {
	dataset   []byte
	network   tdir.ThreadNetworkStruct
	timestamp uint64
}

// threadNetworks are the stored networks by Extended PAN ID, in the store's
// order. A table a server holds is not changed: a change builds the next one
// ([ThreadDirectoryServer.checkedList]).
type threadNetworks = ordered.Map[string, directoryEntry]

// ThreadDirectoryServer implements [contract.ClusterServer] for
// ThreadNetworkDirectory: AddNetwork, RemoveNetwork and GetOperationalDataset
// with chip's checks and status codes, and the writable
// PreferredExtendedPanID, which must name a stored network
// (ThreadNetworkDirectoryCluster.cpp:139-151). ThreadNetworks and
// ThreadNetworkTableSize are the store's. The preferred network is persisted
// through the store (LoadPreferred, SavePreferred), as chip keeps it in
// attribute storage (:113, :150).
type ThreadDirectoryServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, write veto and
	// SetAttributes over srv.
	specserver.SelfHeld

	srv    *specserver.Server
	store  tdir.ThreadNetworkStore
	logger *slog.Logger
	// capacity is the store's, read once: ThreadNetworkTableSize is fixed.
	capacity uint8

	// mu guards networks and serialises the commands, the
	// preferred network's writes and the store's calls.
	//
	// reentry: a change made under mu is stored under it through a
	// [specserver.Tx] and told when the Tx commits, after mu is released
	// (deferred before mu's Unlock, so it runs after it): an observer that
	// calls the server back from its change callback — a Set, a reload —
	// takes mu itself (specserver.AroundStore's rule, server.go). The
	// store under mu keeps the stored value in mu's order, so two calls
	// cannot store out of order; only the telling may be, and a
	// [contract.Change] names attributes, not values.
	mu       sync.Mutex
	networks *threadNetworks
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*ThreadDirectoryServer)(nil)
	_ contract.ClusterDataVersion      = (*ThreadDirectoryServer)(nil)
	_ contract.AttributeChangeNotifier = (*ThreadDirectoryServer)(nil)
)

// NewThreadDirectory builds a ThreadNetworkDirectory server over the store's
// networks: ThreadNetworkTableSize is its capacity
// (ThreadNetworkDirectoryCluster.cpp:83-84), ThreadNetworks its datasets
// (:153-183), FeatureMap 0 (:89-90). A store that fails to load or holds a
// dataset the server would not accept is [ErrInvalidThreadNetworks]. The
// preferred network is the store's saved one — cleared with a warning when it
// names no stored network, as the thermostat clears an unknown active handle
// — or, when the store saved none, the configuration's, which is refused when
// it names no stored network.
func NewThreadDirectory(ctx context.Context, cfg ThreadDirectoryConfig) (*ThreadDirectoryServer, error) {
	if err := versiondef.Check(cfg.Version, "netinfra.ThreadDirectoryConfig"); err != nil {
		return nil, err
	}
	s := &ThreadDirectoryServer{store: cfg.Store, logger: cfg.Logger}
	if s.store == nil {
		s.store = NewMemoryThreadNetworkStore(0)
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	s.capacity = s.store.Capacity()
	var err error
	if s.networks, err = s.load(ctx); err != nil {
		return nil, err
	}
	preferred, err := s.loadPreferred(ctx, cfg.PreferredExtendedPanID)
	if err != nil {
		return nil, err
	}
	srv, err := specserver.New(tdir.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Initial: map[datatype.AttributeID]any{
			tdir.AttrPreferredExtendedPanId: preferred,
			tdir.AttrThreadNetworkTableSize: s.capacity,
			tdir.AttrThreadNetworks:         listed(s.networks),
		},
		Handlers: map[datatype.CommandID]specserver.CommandHandler{
			tdir.CmdAddNetwork:            s.addNetwork,
			tdir.CmdRemoveNetwork:         s.removeNetwork,
			tdir.CmdGetOperationalDataset: s.getOperationalDataset,
		},
		AroundStore: s.aroundStore,
	})
	if err != nil {
		return nil, fmt.Errorf("netinfra: %w", err)
	}
	s.Elements, s.SelfHeld, s.srv = srv.Elements, specserver.NewSelfHeld(srv), srv
	return s, nil
}

// loadPreferred is the preferred network the server starts with: the
// store's saved one, or fallback when it saved none; nil for null.
func (s *ThreadDirectoryServer) loadPreferred(ctx context.Context, fallback []byte) (any, error) {
	saved, ok, err := s.store.LoadPreferred(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: the preferred network: %w", ErrInvalidThreadNetworks, err)
	}
	if !ok {
		if len(fallback) == 0 {
			return nil, nil
		}
		if !s.networks.Has(string(fallback)) {
			return nil, fmt.Errorf("netinfra: the preferred Extended PAN ID %X names no stored network", fallback)
		}
		return slices.Clone(fallback), nil
	}
	if len(saved) == 0 {
		return nil, nil
	}
	if !s.networks.Has(string(saved)) {
		s.logger.WarnContext(ctx, "netinfra.thread_directory.preferred.cleared", slog.String("reason", "the saved preferred network names no stored network"))
		if err := s.store.SavePreferred(ctx, nil); err != nil {
			return nil, fmt.Errorf("%w: the preferred network: %w", ErrInvalidThreadNetworks, err)
		}
		return nil, nil
	}
	return slices.Clone(saved), nil
}

// savePreferredLocked persists the preferred network about to be stored
// (nil for null) when it differs from the served one; the returned undo
// puts the store back when the change is not stored after all.
func (s *ThreadDirectoryServer) savePreferredLocked(ctx context.Context, next any) (undo func(), err error) {
	cur, _ := s.preferredLocked()
	nb, _ := next.([]byte)
	if bytes.Equal(cur, nb) {
		return func() {}, nil
	}
	if err := s.store.SavePreferred(ctx, nb); err != nil {
		s.logger.ErrorContext(ctx, "netinfra.thread_directory.preferred.store", slog.Any("err", err))
		return nil, spec.Errorf(contract.StatusFailure, "netinfra: PreferredExtendedPanID: %w", err)
	}
	return func() {
		if err := observe.Caught(func() error { return s.store.SavePreferred(ctx, cur) }); err != nil {
			s.logger.ErrorContext(ctx, "netinfra.thread_directory.preferred.store", slog.Any("err", err))
			observe.LogPanic(s.logger, "netinfra.thread_directory.panic", "preferred_back", err)
		}
	}, nil
}

// load reads the store's networks.
func (s *ThreadDirectoryServer) load(ctx context.Context) (*threadNetworks, error) {
	datasets, err := s.store.LoadNetworks(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidThreadNetworks, err)
	}
	if len(datasets) > int(s.capacity) {
		return nil, fmt.Errorf("%w: %d networks, capacity %d", ErrInvalidThreadNetworks, len(datasets), s.capacity)
	}
	out := &threadNetworks{}
	for i, ds := range datasets {
		e, err := parseDataset(ds)
		if err != nil {
			return nil, fmt.Errorf("%w: dataset %d: %w", ErrInvalidThreadNetworks, i, err)
		}
		id := string(e.network.ExtendedPanId)
		if out.Has(id) {
			return nil, fmt.Errorf("%w: Extended PAN ID %X stored twice", ErrInvalidThreadNetworks, e.network.ExtendedPanId)
		}
		out.Set(id, e)
	}
	return out, nil
}

// checkedList is ThreadNetworks of next, held to the definition: a
// caller asks before it changes the store, so the attribute cannot refuse
// what the store already holds.
func (s *ThreadDirectoryServer) checkedList(next *threadNetworks) (spec.List[tdir.ThreadNetworkStruct], error) {
	list := listed(next)
	if _, err := s.CheckSet(tdir.AttrThreadNetworks, list, s.srv.Value); err != nil {
		return nil, err
	}
	return list, nil
}

// ReloadNetworks re-reads the store after the host changed it outside the
// cluster and reports ThreadNetworks when it moved. chip reads the storage on
// every read (ThreadNetworkDirectoryCluster.cpp:153-183); this server serves
// its table, so a host that writes the store directly calls this. A preferred
// network the store no longer holds is cleared, and the store saves the
// clearing; a save that fails refuses the reload and keeps the table the
// attribute lists.
//
// ctx is the host's: entered (internal/hostcall.Enter) — the store is
// read and saved, and the change's observers told, under it — and the
// call is not abortable.
func (s *ThreadDirectoryServer) ReloadNetworks(ctx context.Context) error {
	ctx = hostcall.Enter(ctx)
	// The change is stored under mu and told once mu is released
	// (reentry), so an observer may call the server back.
	tx := s.srv.Begin(ctx)
	defer tx.Commit()
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := s.load(ctx)
	if err != nil {
		return err
	}
	list, err := s.checkedList(next)
	if err != nil {
		return err
	}
	changes := map[datatype.AttributeID]any{}
	if cur, _ := s.srv.Value(tdir.AttrThreadNetworks); !sameNetworks(cur, list) {
		changes[tdir.AttrThreadNetworks] = list
	}
	if p, ok := s.preferredLocked(); ok && !next.Has(string(p)) {
		if err := s.store.SavePreferred(ctx, nil); err != nil {
			return fmt.Errorf("netinfra: clearing the preferred network: %w", err)
		}
		changes[tdir.AttrPreferredExtendedPanId] = nil
	}
	s.networks = next
	if len(changes) == 0 {
		return nil
	}
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values(changes))
}

// sameNetworks compares a stored ThreadNetworks value with a new list.
func sameNetworks(cur any, next spec.List[tdir.ThreadNetworkStruct]) bool {
	list, ok := cur.(spec.List[tdir.ThreadNetworkStruct])
	if !ok || len(list) != len(next) {
		return false
	}
	for i := range list {
		a, b := list[i], next[i]
		if !bytes.Equal(a.ExtendedPanId, b.ExtendedPanId) || a.NetworkName != b.NetworkName ||
			a.Channel != b.Channel || a.ActiveTimestamp != b.ActiveTimestamp {
			return false
		}
	}
	return true
}

// listed is ThreadNetworks of a table, in the store's order
// (ThreadNetworkDirectoryCluster.cpp:155-178: the Extended PAN ID, the
// network name, the channel and the active timestamp of each dataset).
func listed(networks *threadNetworks) spec.List[tdir.ThreadNetworkStruct] {
	out := make(spec.List[tdir.ThreadNetworkStruct], 0, networks.Len())
	for e := range networks.Values() {
		n := e.network
		n.ExtendedPanId = slices.Clone(n.ExtendedPanId)
		out = append(out, n)
	}
	return out
}

// preferredLocked is the stored PreferredExtendedPanID; false for null.
func (s *ThreadDirectoryServer) preferredLocked() ([]byte, bool) {
	v, _ := s.srv.Value(tdir.AttrPreferredExtendedPanId)
	b, ok := v.([]byte)
	return b, ok && len(b) > 0
}

// datasetError is a dataset AddNetwork refuses; the reason names the
// sub-TLV, never a value.
func datasetError(format string, args ...any) error {
	return fmt.Errorf("netinfra: operational dataset: "+format, args...)
}

// parseDataset holds an AddNetwork dataset to chip's checks
// (ThreadNetworkDirectoryCluster.cpp:231-245) through chip's dataset view
// ([thread.DatasetView], src/lib/support/ThreadOperationalDataset.cpp:
// 150-317): it frames as a dataset (IsValid, ThreadOperationalDataset.cpp:152-165) and carries the
// sub-TLVs of an active dataset — its timestamp, Channel and Channel Mask,
// PAN ID and Extended PAN ID, Network Name and Network Key, Mesh-Local
// Prefix, PKSc and Security Policy — in the sizes chip's getters demand (ThreadOperationalDataset.cpp:209-317), the first of
// each type (Locate, ThreadOperationalDataset.cpp:174-187). On top it refuses an empty Network Name,
// which the ThreadNetworkStruct's constraint "1 to 16" could not serve
// (chip's GetNetworkName checks the maximum only, ThreadOperationalDataset.cpp:273-281).
func parseDataset(blob []byte) (directoryEntry, error) {
	view, err := thread.NewDatasetView(blob)
	if err != nil {
		return directoryEntry{}, datasetError("not a framed dataset of at most %d bytes", maxDatasetLen)
	}
	extPANID, err := view.ExtPANID()
	if err != nil {
		return directoryEntry{}, datasetError("%w", err)
	}
	timestamp, err := view.ActiveTimestamp()
	if err != nil {
		return directoryEntry{}, datasetError("%w", err)
	}
	channel, err := view.Channel()
	if err != nil {
		return directoryEntry{}, datasetError("%w", err)
	}
	name, err := view.NetworkName()
	if err != nil {
		return directoryEntry{}, datasetError("%w", err)
	}
	if name == "" {
		return directoryEntry{}, datasetError("an empty Network Name")
	}
	for _, check := range []func() error{
		func() error { _, err := view.ChannelMask(); return err },
		func() error { _, err := view.NetworkKey(); return err },
		func() error { _, err := view.MeshLocalPrefix(); return err },
		func() error { _, err := view.PANID(); return err },
		func() error { _, err := view.PSKc(); return err },
		func() error { _, err := view.SecurityPolicy(); return err },
	} {
		if err := check(); err != nil {
			return directoryEntry{}, datasetError("%w", err)
		}
	}
	return directoryEntry{
		dataset:   slices.Clone(blob),
		timestamp: timestamp,
		network: tdir.ThreadNetworkStruct{
			ExtendedPanId:   slices.Clone(extPANID),
			NetworkName:     name,
			Channel:         channel,
			ActiveTimestamp: timestamp,
		},
	}, nil
}

// addNetwork is HandleAddNetworkRequest
// (ThreadNetworkDirectoryCluster.cpp:214-276): a dataset chip's checks refuse
// is CONSTRAINT_ERROR, one whose Active Timestamp is not newer than the
// stored entry's INVALID_IN_STATE, a new network beyond the capacity
// RESOURCE_EXHAUSTED, a store's error FAILURE; a stored one reports
// ThreadNetworks.
func (s *ThreadDirectoryServer) addNetwork(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[tdir.AddNetworkRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "netinfra: AddNetwork payload")
	}
	e, err := parseDataset(req.OperationalDataset)
	if err != nil {
		s.logger.InfoContext(ctx, "netinfra.thread_directory.add_network.refused", slog.String("reason", err.Error()))
		return nil, spec.Errorf(contract.StatusConstraintError, "%w", err)
	}
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu's release: see reentry
	s.mu.Lock()
	defer s.mu.Unlock()
	id := string(e.network.ExtendedPanId)
	old, exists := s.networks.Get(id)
	if exists && e.timestamp <= old.timestamp {
		return nil, spec.Errorf(contract.StatusInvalidInState, "netinfra: AddNetwork: the Active Timestamp is not newer than the stored network's")
	}
	if !exists && s.networks.Len() >= int(s.capacity) {
		s.logger.InfoContext(ctx, "netinfra.thread_directory.add_network.refused", slog.String("reason", "table full"))
		return nil, spec.Errorf(contract.StatusResourceExhausted, "netinfra: AddNetwork: the Thread network table is full")
	}
	next := s.networks.Clone()
	next.Set(id, e)
	list, err := s.checkedList(next)
	if err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "netinfra: AddNetwork: %w", err)
	}
	if err := s.store.SaveNetwork(ctx, e.network.ExtendedPanId, e.dataset); err != nil {
		s.logger.ErrorContext(ctx, "netinfra.thread_directory.add_network.store", slog.Any("err", err))
		if errors.Is(err, ErrStoreFull) {
			return nil, spec.Errorf(contract.StatusResourceExhausted, "netinfra: AddNetwork: %w", err)
		}
		return nil, spec.Errorf(contract.StatusFailure, "netinfra: AddNetwork: %w", err)
	}
	s.networks = next
	return nil, tx.SetAttributes(contract.OriginCommand, specbase.Values{tdir.AttrThreadNetworks: list})
}

// removeNetwork is HandleRemoveNetworkRequest
// (ThreadNetworkDirectoryCluster.cpp:278-307): an Extended PAN ID of the
// wrong size is CONSTRAINT_ERROR, the preferred network CONSTRAINT_ERROR, one
// not stored NOT_FOUND, a store's error FAILURE; a removal reports
// ThreadNetworks.
func (s *ThreadDirectoryServer) removeNetwork(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[tdir.RemoveNetworkRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "netinfra: RemoveNetwork payload")
	}
	if len(req.ExtendedPanId) != ExtendedPanIDLen {
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: RemoveNetwork: Extended PAN ID of %d bytes", len(req.ExtendedPanId))
	}
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu's release: see reentry
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.preferredLocked(); ok && bytes.Equal(p, req.ExtendedPanId) {
		s.logger.InfoContext(ctx, "netinfra.thread_directory.remove_network.refused", slog.String("reason", "preferred network"))
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: RemoveNetwork: the preferred network cannot be removed")
	}
	next := s.networks.Clone()
	if _, ok := next.Delete(string(req.ExtendedPanId)); !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "netinfra: RemoveNetwork: no network of Extended PAN ID %X", req.ExtendedPanId)
	}
	list, err := s.checkedList(next)
	if err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "netinfra: RemoveNetwork: %w", err)
	}
	if err := s.store.RemoveNetwork(ctx, req.ExtendedPanId); err != nil {
		s.logger.ErrorContext(ctx, "netinfra.thread_directory.remove_network.store", slog.Any("err", err))
		return nil, spec.Errorf(contract.StatusFailure, "netinfra: RemoveNetwork: %w", err)
	}
	s.networks = next
	return nil, tx.SetAttributes(contract.OriginCommand, specbase.Values{tdir.AttrThreadNetworks: list})
}

// getOperationalDataset is HandleOperationalDatasetRequest
// (ThreadNetworkDirectoryCluster.cpp:309-335): a session that is not CASE is
// UNSUPPORTED_ACCESS, an Extended PAN ID of the wrong size CONSTRAINT_ERROR,
// one not stored NOT_FOUND; the response carries the stored dataset as it was
// added.
func (s *ThreadDirectoryServer) getOperationalDataset(ctx context.Context, fields any) (any, error) {
	if !isCASE(ctx) {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "netinfra: GetOperationalDataset needs a CASE session")
	}
	req, ok := specserver.RequestOf[tdir.GetOperationalDatasetRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "netinfra: GetOperationalDataset payload")
	}
	if len(req.ExtendedPanId) != ExtendedPanIDLen {
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: GetOperationalDataset: Extended PAN ID of %d bytes", len(req.ExtendedPanId))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.networks.Get(string(req.ExtendedPanId))
	if !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "netinfra: GetOperationalDataset: no network of Extended PAN ID %X", req.ExtendedPanId)
	}
	return tdir.OperationalDatasetResponse{OperationalDataset: slices.Clone(e.dataset)}, nil
}

// checkPreferredLocked is WritePreferredExtendedPanId's rule
// (ThreadNetworkDirectoryCluster.cpp:139-151): a zero-length value is null,
// any other must be an Extended PAN ID of a stored network, CONSTRAINT_ERROR
// otherwise. It returns the value to store.
func (s *ThreadDirectoryServer) checkPreferredLocked(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	b, ok := value.([]byte)
	if !ok {
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: PreferredExtendedPanID is no octet string")
	}
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) != ExtendedPanIDLen {
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: PreferredExtendedPanID of %d bytes", len(b))
	}
	if !s.networks.Has(string(b)) {
		return nil, spec.Errorf(contract.StatusConstraintError, "netinfra: PreferredExtendedPanID %X names no stored network", b)
	}
	return slices.Clone(b), nil
}

// SetPreferredExtendedPanID sets the preferred network from the host,
// nil for none, under the write's rule; the store saves it. ctx is the
// host's, entered as [ThreadDirectoryServer.SetAttributes] enters it.
func (s *ThreadDirectoryServer) SetPreferredExtendedPanID(ctx context.Context, extendedPanID []byte) error {
	return s.SetAttributes(ctx, specbase.Values{tdir.AttrPreferredExtendedPanId: extendedPanID})
}

// SetAttributes implements [specserver.AttributeSetter]: PreferredExtendedPanID
// under the write's rule, saved through the store; ThreadNetworks and
// ThreadNetworkTableSize are the store's ([specserver.ErrNotHeld] for a value
// other than the one served).
//
// ctx is the host's: entered (internal/hostcall.Enter) — the store saves,
// and the change's observers are told, under it — and the call is not
// abortable.
func (s *ThreadDirectoryServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu's release: see reentry
	s.mu.Lock()
	defer s.mu.Unlock()
	set := map[datatype.AttributeID]any{}
	undo := func() {}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		switch v := values[id]; id {
		case tdir.AttrPreferredExtendedPanId:
			stored, err := s.checkPreferredLocked(v)
			if err != nil {
				return err
			}
			if undo, err = s.savePreferredLocked(ctx, stored); err != nil {
				return err
			}
			set[id] = stored
		case tdir.AttrThreadNetworks:
			if next, ok := v.(spec.List[tdir.ThreadNetworkStruct]); ok {
				cur, _ := s.srv.Value(id)
				if sameNetworks(cur, next) {
					continue
				}
			}
			undo()
			return fmt.Errorf("%w: netinfra: ThreadNetworks follows the store (ReloadNetworks)", specserver.ErrNotHeld)
		case tdir.AttrThreadNetworkTableSize:
			if c, ok := v.(uint8); ok && c == s.capacity {
				continue
			}
			undo()
			return fmt.Errorf("%w: netinfra: ThreadNetworkTableSize is the store's capacity", specserver.ErrNotHeld)
		default:
			set[id] = v
		}
	}
	if len(set) == 0 {
		return nil
	}
	if err := tx.SetAttributes(contract.OriginHostSet, specbase.Values(set)); err != nil {
		undo()
		return err
	}
	return nil
}

// --- plumbing -------------------------------------------------------------

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *ThreadDirectoryServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *ThreadDirectoryServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *ThreadDirectoryServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead implements [contract.ClusterServer].
func (s *ThreadDirectoryServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite implements [contract.ClusterServer]: PreferredExtendedPanID
// under chip's rule (ThreadNetworkDirectoryCluster.cpp:139-151), saved
// through the store as chip writes attribute storage — a store's error
// answers FAILURE — then the definition's checks and the host's veto, whose
// refusal puts the store back; every other attribute is read-only (:97-106).
// The rule and the save run in [ThreadDirectoryServer.aroundStore]; a
// zero-length value is null before it reaches it.
//
// It names the attributes the generated server's write changed on the value it stores.
func (s *ThreadDirectoryServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	if b, ok := value.([]byte); ok && attrID == tdir.AttrPreferredExtendedPanId && len(b) == 0 {
		value = nil
	}
	return s.srv.MatterWrite(ctx, attrID, value)
}

// aroundStore is the server's [specserver.AroundStore]: a controller's
// write of PreferredExtendedPanID is checked against the table and saved
// through the store under mu, and mu is held until the value is stored —
// released in the store's keep step — so no host set or reload stores or
// saves between the save and the store, and the attribute and the store
// agree. mu is not held while the write's listeners are told: they are
// told after keep, once the write left its commit window, so a listener
// may call the server back (reentry). A write that stores nothing
// (refused, or the held value) leaves keep unrun; mu is released, and a
// refusal puts the store back. The host's veto still runs under mu: a
// veto must not call this server. Every other store passes through.
func (s *ThreadDirectoryServer) aroundStore(ctx context.Context, call specserver.StoreCall, store func(keep func(stored specserver.Siblings)) error) error {
	value, ok := call.Values[tdir.AttrPreferredExtendedPanId]
	if call.Path != specserver.StoreWrite || !ok {
		return store(nil)
	}
	s.mu.Lock()
	held := true
	defer func() {
		if held {
			s.mu.Unlock()
		}
	}()
	stored, err := s.checkPreferredLocked(value)
	if err != nil {
		return err
	}
	undo, err := s.savePreferredLocked(ctx, stored)
	if err != nil {
		return err
	}
	err = store(func(specserver.Siblings) {
		held = false
		s.mu.Unlock()
	})
	if err != nil {
		if !held {
			s.mu.Lock()
			held = true
		}
		undo()
	}
	return err
}

// MatterInvoke implements [contract.ClusterServer]: a host's handler
// first ([specserver.SelfHeld.Handle]), then the server's own.
func (s *ThreadDirectoryServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// MatterDescribe implements [contract.ClusterServer].
func (s *ThreadDirectoryServer) MatterDescribe() contract.ClusterDescription {
	d := s.srv.MatterDescribe()
	return d
}

// The host methods the typed server's Host returns.
var _ tdir.Host = (*ThreadDirectoryServer)(nil)

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] ThreadDirectoryServer wraps, whose lifecycle a type assertion on ThreadDirectoryServer
// would not otherwise find.
func (s *ThreadDirectoryServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] ThreadDirectoryServer wraps, so its quieter attributes' timers end
// with the server.
func (s *ThreadDirectoryServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
