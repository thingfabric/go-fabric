// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// Store persists a node's image: endpoint → cluster → attribute values and
// the cluster's DataVersion; and beside it, in a key space of its own, the
// node's own entries ([Store.LoadEntry]). It replaces matter.js's ClientNodeStore,
// ClientEndpointStore and LocalWriter (packages/node/src/storage/client/ at
// effbe2151), whose layout is nodes/<id>/endpoints/<ep>/<cluster>/<attr>
// with the version under "__version__". A value is the attribute's TLV
// encoding. Implementations must be safe for concurrent use.
type Store interface {
	// Load returns every stored endpoint of the node with every cluster's
	// values; an unknown node has none.
	Load(ctx context.Context, nodeID string) ([]StoredEndpoint, error)
	// Save stores values of one cluster: a nil value deletes its key
	// (EndpointStore.ts:58-131); version is the cluster's DataVersion, nil
	// for an unknown one.
	Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error
	// EraseCluster removes one cluster (DatasourceCache.erase,
	// LocalWriter.ts:38-40).
	EraseCluster(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID) error
	// EraseEndpoint removes an endpoint (ClientEndpointStore.erase).
	EraseEndpoint(ctx context.Context, nodeID string, ep datatype.EndpointNumber) error
	// EraseNode removes the node, its image and its entries
	// (ClientNodeStore.erase, ClientNodeStore.ts:88-107).
	EraseNode(ctx context.Context, nodeID string) error
	// LoadEntry returns the fields of one of the node's own entries (the
	// settings, the commissioning record, the ICD registration, the
	// onboarding code), empty when it has none. Entries are a key space of
	// their own beside the image: no Save of the image reaches one. The
	// stored entry is the truth: one stored as a secret read through a
	// [store.Setting] is [store.ErrSettingKind].
	LoadEntry(ctx context.Context, nodeID string, key store.SettingKey) (map[uint32][]byte, error)
	// SaveEntries stores fields of the node's entries in one write, all or
	// nothing: a nil value deletes its field. An entry whose key is a
	// [store.SecretSetting] is a secret — a store that seals, seals it
	// (sqlstore.NewSealed) — and an entry stored as a secret written
	// through a [store.Setting] is [store.ErrSettingKind].
	SaveEntries(ctx context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error
	// EraseEntries removes the node's entries under keys.
	EraseEntries(ctx context.Context, nodeID string, keys ...store.SettingKey) error
	// NodeIDs are the ids of the nodes the store holds, sorted — matter.js
	// ClientNodeStores.knownIds (storage/client/ClientNodeStores.ts:117-121),
	// the storage contexts restored at construction (:44-57). A [Registry]
	// restores one node per id.
	NodeIDs(ctx context.Context) ([]string, error)
}

// StoredEndpoint is one endpoint of a node as a [Store] holds it.
type StoredEndpoint struct {
	Number   datatype.EndpointNumber
	Clusters []StoredCluster
}

// StoredCluster is one cluster of an endpoint as a [Store] holds it.
type StoredCluster struct {
	ID      datatype.ClusterID
	Values  map[datatype.AttributeID][]byte
	Version *datatype.DataVersion
}

// MemoryStore is a [Store] in memory. The zero value is ready.
type MemoryStore struct {
	// mu guards nodes and entries.
	mu    sync.Mutex
	nodes map[string]map[uint16]map[uint32]*StoredCluster
	// entries are the nodes' own entries by node id and entry name.
	entries map[string]map[string]*memEntry
}

var _ Store = (*MemoryStore)(nil)

// Load implements [Store]: the endpoints in number order, their clusters in
// id order, copies.
func (m *MemoryStore) Load(_ context.Context, nodeID string) ([]StoredEndpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	eps := m.nodes[nodeID]
	out := make([]StoredEndpoint, 0, len(eps))
	for _, ep := range slices.Sorted(maps.Keys(eps)) {
		se := StoredEndpoint{Number: datatype.EndpointNumber(ep)}
		for _, id := range slices.Sorted(maps.Keys(eps[ep])) {
			c := eps[ep][id]
			sc := StoredCluster{ID: datatype.ClusterID(id), Values: make(map[datatype.AttributeID][]byte, len(c.Values))}
			for k, v := range c.Values {
				sc.Values[k] = slices.Clone(v)
			}
			if c.Version != nil {
				v := *c.Version
				sc.Version = &v
			}
			se.Clusters = append(se.Clusters, sc)
		}
		out = append(out, se)
	}
	return out, nil
}

// Save implements [Store].
func (m *MemoryStore) Save(_ context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nodes == nil {
		m.nodes = map[string]map[uint16]map[uint32]*StoredCluster{}
	}
	if m.nodes[nodeID] == nil {
		m.nodes[nodeID] = map[uint16]map[uint32]*StoredCluster{}
	}
	if m.nodes[nodeID][uint16(ep)] == nil {
		m.nodes[nodeID][uint16(ep)] = map[uint32]*StoredCluster{}
	}
	c := m.nodes[nodeID][uint16(ep)][uint32(cluster)]
	if c == nil {
		c = &StoredCluster{ID: cluster, Values: map[datatype.AttributeID][]byte{}}
		m.nodes[nodeID][uint16(ep)][uint32(cluster)] = c
	}
	for k, v := range values {
		if v == nil {
			delete(c.Values, k)
			continue
		}
		c.Values[k] = slices.Clone(v)
	}
	c.Version = nil
	if version != nil {
		v := *version
		c.Version = &v
	}
	return nil
}

// EraseCluster implements [Store].
func (m *MemoryStore) EraseCluster(_ context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes[nodeID][uint16(ep)], uint32(cluster))
	return nil
}

// EraseEndpoint implements [Store].
func (m *MemoryStore) EraseEndpoint(_ context.Context, nodeID string, ep datatype.EndpointNumber) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes[nodeID], uint16(ep))
	return nil
}

// EraseNode implements [Store].
func (m *MemoryStore) EraseNode(_ context.Context, nodeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, nodeID)
	delete(m.entries, nodeID)
	return nil
}

// NodeIDs implements [Store]: every id saved for, an image or an entry,
// since its last EraseNode, sorted.
func (m *MemoryStore) NodeIDs(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := slices.Collect(maps.Keys(m.nodes))
	for id := range m.entries {
		if m.nodes[id] == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// errNilEntryKey is a nil key given to an entry method.
var errNilEntryKey = errors.New("client: nil entry key")

// memEntry is one entry a [MemoryStore] holds: its fields and whether it
// was written through a [store.SecretSetting].
type memEntry struct {
	secret bool
	fields map[uint32][]byte
}

// LoadEntry implements [Store]: a copy of the entry's fields. The entry is
// the truth: one written through a [store.SecretSetting] read through a
// [store.Setting] is [store.ErrSettingKind].
func (m *MemoryStore) LoadEntry(_ context.Context, nodeID string, key store.SettingKey) (map[uint32][]byte, error) {
	if key == nil {
		return nil, errNilEntryKey
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[nodeID][key.Name()]
	if e == nil {
		return map[uint32][]byte{}, nil
	}
	if e.secret && !key.Secret() {
		return nil, store.ErrSettingKind
	}
	out := make(map[uint32][]byte, len(e.fields))
	for k, v := range e.fields {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

// SaveEntries implements [Store]: all or nothing. An entry held as a
// secret written through a [store.Setting], and one name given as both
// kinds, is [store.ErrSettingKind].
func (m *MemoryStore) SaveEntries(_ context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kinds := make(map[string]bool, len(entries))
	for k := range entries {
		if k == nil {
			return errNilEntryKey
		}
		if secret, ok := kinds[k.Name()]; ok && secret != k.Secret() {
			return store.ErrSettingKind
		}
		kinds[k.Name()] = k.Secret()
		if e := m.entries[nodeID][k.Name()]; e != nil && e.secret && !k.Secret() {
			return store.ErrSettingKind
		}
	}
	if m.entries == nil {
		m.entries = map[string]map[string]*memEntry{}
	}
	if m.entries[nodeID] == nil {
		m.entries[nodeID] = map[string]*memEntry{}
	}
	for k, fields := range entries {
		e := m.entries[nodeID][k.Name()]
		if e == nil {
			e = &memEntry{fields: map[uint32][]byte{}}
			m.entries[nodeID][k.Name()] = e
		}
		e.secret = e.secret || k.Secret()
		for id, v := range fields {
			if v == nil {
				delete(e.fields, id)
				continue
			}
			e.fields[id] = slices.Clone(v)
		}
	}
	return nil
}

// EraseEntries implements [Store].
func (m *MemoryStore) EraseEntries(_ context.Context, nodeID string, keys ...store.SettingKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		if k == nil {
			return errNilEntryKey
		}
		delete(m.entries[nodeID], k.Name())
	}
	return nil
}

// storeIO is the context of store I/O no caller's context reaches: a
// write the node makes on its own — a report's flush, a reaction to the
// peer, a save under the node's lock — which a context that ends would
// cut off from state the node already holds in memory. It carries the
// values of its registry's lifetime ([NewRegistry]'s context), never its
// end: the registry's Close waits for the final flush instead.
// context.Background() for a node no registry holds. A caller's path that
// reaches such a write carries //nolint:contextcheck naming it.
func (p *persister) storeIO() context.Context {
	if p == nil || p.io == nil {
		return context.Background()
	}
	return p.io
}

// storeIO is the context of the registry's own store I/O no caller's
// context reaches — the load of a node an id-only call (ForAddress)
// creates: the registry lifetime's values, never its end.
func (r *Registry) storeIO() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(r.ctx)
}
