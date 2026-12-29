// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import (
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// Definitions are the cluster definitions of one Matter version: what the
// version's clusters are, and the vendor clusters, which belong to every
// version. A node, a device and a controller take the set of their version
// once ([DefinitionsOf]) and ask it, never a table of the process, what a
// cluster is.
//
// The set holds the clusters whose definition is linked into the program:
// a generated package states its cluster's by version when it is linked in
// ([RegisterVersions]), a host its vendor clusters' ([Register]).
type Definitions struct {
	version *schema.VersionProfile

	mu       sync.RWMutex
	clusters map[datatype.ClusterID]*Cluster
}

// sets are the version sets handed out, by profile.
var sets sync.Map // *schema.VersionProfile → *Definitions

// DefinitionsOf returns the definitions of the Matter version p. It panics
// without p: a definition was asked for without a version, a wiring fault
// no default hides.
func DefinitionsOf(p *schema.VersionProfile) *Definitions {
	if p == nil {
		panic("spec: DefinitionsOf(nil): the cluster definitions were asked for without a Matter version; a configuration without its Version hands on a nil *schema.VersionProfile")
	}
	if held, ok := sets.Load(p); ok {
		d, _ := held.(*Definitions)
		return d
	}
	held, _ := sets.LoadOrStore(p, &Definitions{version: p, clusters: map[datatype.ClusterID]*Cluster{}})
	d, _ := held.(*Definitions)
	return d
}

// Cluster returns the version's definition of the cluster id, nil for a
// cluster the version does not have or whose definition is not linked in. It
// panics on a nil set, the wiring fault of [DefinitionsOf].
func (d *Definitions) Cluster(id datatype.ClusterID) *Cluster {
	if d == nil {
		panic(fmt.Sprintf("spec: cluster 0x%04X was asked of no set of definitions; the caller was built without a Matter version", id))
	}
	d.mu.RLock()
	def := d.clusters[id]
	d.mu.RUnlock()
	if def != nil {
		return def
	}
	// Not kept when it is missing: a host may register its cluster later.
	registry.RLock()
	stated := registry.clusters[id]
	registry.RUnlock()
	if def = stated.at(d.version); def != nil {
		d.mu.Lock()
		d.clusters[id] = def
		d.mu.Unlock()
	}
	return def
}

// DecodeRequest decodes the fields of a request command of a cluster: open
// is the fields container's opening element, already read from dec, and the
// container is read through its EndContainer. It reports false — and reads
// nothing — for a cluster or command no definition of the set decodes,
// leaving the payload to the caller.
//
// A payload the request's schema rejects comes back as a [*FieldError]
// with the status matter.js answers it with; a malformed TLV stream as a
// plain error.
func (d *Definitions) DecodeRequest(clusterID datatype.ClusterID, cmdID datatype.CommandID, dec *tlv.Decoder, open tlv.Element) (fields any, ok bool, err error) {
	def := d.Cluster(clusterID)
	if def == nil {
		return nil, false, nil
	}
	cmd := def.Command(cmdID, Request)
	if cmd == nil || cmd.Decode == nil {
		return nil, false, nil
	}
	n, err := ReadContainer(dec, open)
	if err != nil {
		return nil, true, fmt.Errorf("%s.%s: %w", def.Name, cmd.Name, err)
	}
	fields, err = cmd.DecodeRequest(n)
	return fields, true, err
}

// stated is how a cluster's definition was stated to the process: a vendor
// cluster's one definition, or a function of the version.
type stated struct {
	vendor *Cluster
	define func(*schema.VersionProfile) *Cluster
}

// at is the definition in p's version.
func (s stated) at(p *schema.VersionProfile) *Cluster {
	if s.define != nil {
		return s.define(p)
	}
	return s.vendor
}

// registry holds what the linked packages and the host state, by cluster id;
// a [Definitions] reads it for its version. vendors are the values [Register]
// took, so that stating one again changes nothing.
var registry = struct {
	sync.RWMutex
	clusters map[datatype.ClusterID]stated
	vendors  map[*Cluster]bool
}{clusters: map[datatype.ClusterID]stated{}, vendors: map[*Cluster]bool{}}

// RegisterVersions states a cluster's definition by Matter version: define
// returns the version's, nil for a version without the cluster. A generated
// package of this module calls it when it is linked in (its init), so the
// bridge can decode the request payloads of every cluster a host serves
// through a generated definition without importing the cluster packages. A
// cluster id stated before is a programming error and panics.
func RegisterVersions(id datatype.ClusterID, define func(*schema.VersionProfile) *Cluster) {
	registry.Lock()
	defer registry.Unlock()
	if _, held := registry.clusters[id]; held {
		panic(fmt.Sprintf("spec: cluster 0x%04X registered twice", id))
	}
	registry.clusters[id] = stated{define: define}
}

// Register adds the definitions of vendor clusters, which belong to every
// Matter version. Registering the definition a
// cluster id already holds is a no-op; a different definition under an id
// already registered is a programming error and panics, as
// database/sql.Register does for a driver name — a definition replaced
// silently would change the request decoding of every server of that
// cluster in the process. Register a vendor cluster under its own
// (vendor-prefixed) id.
//
// A hand-written definition (a vendor cluster) is supported beside the
// generated ones. Its request commands' Decode turns a payload into its
// request type, holding the types and constraints its decoder is written
// to hold, as a generated decoder holds the ones the generator renders;
// the endpoint dispatcher then holds the decoded request to the definition
// before the server runs (specserver.CheckRequest):
// a command whose [RequestCheck] states a Refusal answers a request that
// does not fit with it, every other command refuses a value an enum does
// not define with CONSTRAINT_ERROR and logs any other failure and runs
// (specserver.CheckRequest).
func Register(defs ...*Cluster) {
	registry.Lock()
	defer registry.Unlock()
	for _, d := range defs {
		held, ok := registry.clusters[d.ID]
		switch {
		case !ok:
			registry.clusters[d.ID], registry.vendors[d] = stated{vendor: d}, true
		case held.define != nil:
			panic(fmt.Sprintf("spec: cluster 0x%04X (%s) registered as a vendor cluster: the Matter versions define it", d.ID, d.Name))
		case !registry.vendors[d]:
			panic(fmt.Sprintf("spec: cluster 0x%04X registered twice (%s, then %s)", d.ID, held.vendor.Name, d.Name))
		}
	}
}
