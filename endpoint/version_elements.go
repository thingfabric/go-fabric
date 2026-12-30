// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// A host writes a server once and its operator chooses the Matter version, so
// a server can list an element the version does not have. The version's tables
// state nothing of it, and an element without a stated privilege is read and
// written at the default one. Such an element is therefore not served,
// whatever server lists it: the functions here take it out of what an endpoint
// mounts and of what a server's description and its global attributes answer
// ([schema.VersionProfile.Foreign]). A manufacturer's element is never one.

// versionServers returns servers without those of a cluster the endpoint's
// version does not have; servers itself when there is none. The first drop on
// an endpoint is logged at Warn.
func (e *Endpoint) versionServers(servers []contract.ClusterServer) []contract.ClusterServer {
	foreign := func(srv contract.ClusterServer) bool {
		f := foreignIn(e.Version, srv.MatterDescribe().ID)
		return f != nil && f.Cluster
	}
	i := slices.IndexFunc(servers, foreign)
	if i < 0 {
		return servers
	}
	if e.endpointState().foreignClusterLogged.CompareAndSwap(false, true) {
		e.logger().Warn("matter.endpoint.foreign_cluster",
			slog.Int("endpoint", int(e.ID)), slog.Uint64("cluster", uint64(servers[i].MatterDescribe().ID)),
			slog.String("version", e.Version.Line()))
	}
	return slices.DeleteFunc(slices.Clone(servers), foreign)
}

// foreignIn is [schema.VersionProfile.Foreign], nil without a version: an
// endpoint built by hand may state none, and the bridge refuses it.
func foreignIn(p *schema.VersionProfile, cluster datatype.ClusterID) *schema.Foreign {
	if p == nil {
		return nil
	}
	return p.Foreign(cluster)
}

// describe is srv's description without the elements p's version does not
// have.
func describe(p *schema.VersionProfile, srv contract.ClusterServer) contract.ClusterDescription {
	d := srv.MatterDescribe()
	if f := foreignIn(p, d.ID); f != nil {
		d.Attributes = without(d.Attributes, f.Attributes)
		d.Reportable = without(d.Reportable, f.Attributes)
		d.AcceptedCommands = without(d.AcceptedCommands, f.RequestCommands)
		d.GeneratedCommands = without(d.GeneratedCommands, f.ResponseCommands)
		d.Events = without(d.Events, f.Events)
	}
	return d
}

// globalValue is v, srv's own answer of the attribute, without the elements
// and the feature bits p's version does not have; v itself for another
// attribute and for a value in another form.
func globalValue(p *schema.VersionProfile, srv contract.ClusterServer, attrID datatype.AttributeID, v any) any {
	if !isGlobalAttribute(attrID) {
		return v
	}
	f := foreignIn(p, srv.MatterDescribe().ID)
	if f == nil {
		return v
	}
	switch x := v.(type) {
	case []datatype.AttributeID:
		if attrID == spec.AttrAttributeList {
			return without(x, f.Attributes)
		}
	case []datatype.CommandID:
		switch attrID {
		case spec.AttrAcceptedCommandList:
			return without(x, f.RequestCommands)
		case spec.AttrGeneratedCommandList:
			return without(x, f.ResponseCommands)
		}
	default:
		if attrID == spec.AttrFeatureMap && uintOf(v)&f.Features != 0 {
			return uintOf(v) &^ f.Features
		}
	}
	return v
}

// servedFeatureMap is [featureMapOf] as far as p's version has the features.
func servedFeatureMap(p *schema.VersionProfile, srv contract.ClusterServer) uint32 {
	return uintOf(globalValue(p, srv, spec.AttrFeatureMap, featureMapOf(srv)))
}

// without returns ids without foreign ones, ids itself when it has none.
func without[T comparable](ids, foreign []T) []T {
	is := func(id T) bool { return slices.Contains(foreign, id) }
	if len(foreign) == 0 || !slices.ContainsFunc(ids, is) {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), is)
}

// VersionDecisions is a decision on every cluster, feature, attribute, command
// and event the servers of the endpoint key list and version does not have
// ([surface.AbsentAtVersion]), nil when there is none: what
// [TopologyDispatcher] does not serve of them.
func VersionDecisions(version *schema.VersionProfile, key string, servers []contract.ClusterServer) []surface.Decision {
	var out []surface.Decision
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		d := srv.MatterDescribe()
		f := foreignIn(version, d.ID)
		if f == nil {
			continue
		}
		add := func(kind surface.Kind, id uint32) {
			el := surface.Element{Endpoint: key, Cluster: d.ID, Kind: kind, ID: id, Provenance: surface.ProvenanceHostDeclared}
			el.Levels = surface.ElementLevels(el)
			out = append(out, surface.AbsentAtVersion(el, surface.Version(version.Line())))
		}
		if f.Cluster {
			add(surface.KindCluster, uint32(d.ID))
			continue
		}
		for x := featureMapOf(srv) & f.Features; x != 0; x &= x - 1 {
			add(surface.KindFeature, x&-x)
		}
		addListed(surface.KindAttribute, d.Attributes, f.Attributes, add)
		addListed(surface.KindCommand, d.AcceptedCommands, f.RequestCommands, add)
		addListed(surface.KindEvent, d.Events, f.Events, add)
	}
	return out
}

// addListed hands add the foreign ids that are listed.
func addListed[T ~uint32](kind surface.Kind, listed, foreign []T, add func(surface.Kind, uint32)) {
	for _, id := range foreign {
		if slices.Contains(listed, id) {
			add(kind, uint32(id))
		}
	}
}
