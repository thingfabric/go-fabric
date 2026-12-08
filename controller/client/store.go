// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
	"context"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// Store persists a node's image: endpoint → cluster → attribute values and
// the cluster's DataVersion. It replaces matter.js's ClientNodeStore,
// ClientEndpointStore and LocalWriter (packages/node/src/storage/client/ at
// 0ceb202d), whose layout is nodes/<id>/endpoints/<ep>/<cluster>/<attr>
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
	// EraseNode removes the node (ClientNodeStore.erase,
	// ClientNodeStore.ts:88-107).
	EraseNode(ctx context.Context, nodeID string) error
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
	// mu guards nodes.
	mu    sync.Mutex
	nodes map[string]map[uint16]map[uint32]*StoredCluster
}

var _ Store = (*MemoryStore)(nil)

// Load implements [Store]: the endpoints in number order, their clusters in
// id order, copies.
func (m *MemoryStore) Load(ctx context.Context, nodeID string) ([]StoredEndpoint, error) {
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
func (m *MemoryStore) Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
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
func (m *MemoryStore) EraseCluster(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes[nodeID][uint16(ep)], uint32(cluster))
	return nil
}

// EraseEndpoint implements [Store].
func (m *MemoryStore) EraseEndpoint(ctx context.Context, nodeID string, ep datatype.EndpointNumber) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes[nodeID], uint16(ep))
	return nil
}

// EraseNode implements [Store].
func (m *MemoryStore) EraseNode(ctx context.Context, nodeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, nodeID)
	return nil
}

// NodeIDs implements [Store]: every id saved for since its last
// EraseNode, sorted.
func (m *MemoryStore) NodeIDs(ctx context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.nodes)), nil
}

// ownStoreIO is the context of store I/O no caller's context reaches: a
// write the node makes on its own — a report's flush, a reaction to the
// peer, a save under the node's lock — which a context that ends would
// cut off from state the node already holds in memory, and the load of a
// node an id-only call (ForAddress) creates.
func ownStoreIO() context.Context { return context.Background() }
