// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"math/bits"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versionseam"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// dropForeign takes out of the declarations what the device's Matter version
// does not have and another one has ([schema.VersionProfile.Foreign]): a host
// declares a device once, and its operator chooses the version. Each element
// is one decision of the device's report ([surface.AbsentAtVersion]). A
// cluster the version's device type t does not list, and another version's
// does, is dropped alike. An element no version has stays, and is refused or
// served as without versions.
func (s *settings) dropForeign(t *Type, key string) []surface.Decision {
	var out []surface.Decision
	for _, id := range s.ids() {
		c := s.at(id)
		add := func(kind surface.Kind, el uint32) {
			e := surface.Element{Endpoint: key, Cluster: id, Kind: kind, ID: el, Provenance: surface.ProvenanceHostDeclared}
			e.Levels = surface.ElementLevels(e)
			out = append(out, surface.AbsentAtVersion(e, surface.Version(s.version.Line())))
		}
		f := s.version.Foreign(id)
		_, listed := t.Server(id)
		if c.states() && (f != nil && f.Cluster || !listed && c.server == nil && s.version.ForeignServer(t.ID, id)) {
			add(surface.KindCluster, uint32(id))
			delete(s.clusters, id)
			s.serverOrder = slices.DeleteFunc(s.serverOrder, func(o datatype.ClusterID) bool { return o == id })
			continue
		}
		if f == nil {
			continue
		}
		if c.server != nil {
			// A host's server lists its own elements; what it lists too much
			// the endpoint does not serve.
			out = append(out, endpoint.VersionDecisions(s.version, key, []contract.ClusterServer{c.server})...)
		}
		if c.features != nil && *c.features&f.Features != 0 {
			for x := *c.features & f.Features; x != 0; x &= x - 1 {
				add(surface.KindFeature, 1<<bits.TrailingZeros32(x))
			}
			kept := *c.features &^ f.Features
			c.features = &kept
		}
		named := func(sel specserver.Selection) specserver.Selection {
			sel.Attributes = dropped(sel.Attributes, f.Attributes, func(id datatype.AttributeID) { add(surface.KindAttribute, uint32(id)) })
			sel.Commands = dropped(sel.Commands, f.RequestCommands, func(id datatype.CommandID) { add(surface.KindCommand, uint32(id)) })
			sel.Events = dropped(sel.Events, f.Events, func(id datatype.EventID) { add(surface.KindEvent, uint32(id)) })
			return sel
		}
		c.elements, c.implied = named(c.elements), named(c.implied)
		for _, a := range f.Attributes {
			delete(c.initial, a)
		}
	}
	return out
}

// withheldFeatures is a decision on every declared feature the module does not
// serve in the device's Matter version ([spec.Cluster].Withheld), in the order
// of the clusters.
func (s *settings) withheldFeatures(key string) []surface.Decision {
	var out []surface.Decision
	for _, id := range s.ids() {
		c := s.at(id)
		def := spec.DefinitionsOf(s.version).Cluster(id)
		if c.features == nil || def == nil {
			continue
		}
		for _, w := range def.Withheld {
			if *c.features&w.Mask() == 0 {
				continue
			}
			el := surface.Element{Endpoint: key, Cluster: id, Kind: surface.KindFeature, ID: w.Mask(), Provenance: surface.ProvenanceHostDeclared}
			el.Levels = surface.ElementLevels(el)
			out = append(out, surface.WithheldAtVersion(el, w.Reason))
		}
	}
	return out
}

// dropped returns ids without the foreign ones, each handed to drop once.
func dropped[T comparable](ids, foreign []T, drop func(T)) []T {
	for _, id := range foreign {
		if slices.Contains(ids, id) {
			drop(id)
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id T) bool { return slices.Contains(foreign, id) })
}

// withoutForeign is err, a declaration's hooks the server refused, without the
// handlers of commands the version does not have: a declaration states the
// handlers of every version, and dropForeign has reported those.
func withoutForeign(err error, f *schema.Foreign) error {
	if err == nil || f == nil {
		return err
	}
	all := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok { //nolint:errorlint // the declaration's own join, not one below it
		all = joined.Unwrap()
	}
	return errors.Join(slices.DeleteFunc(slices.Clone(all), func(err error) bool {
		refused, ok := errors.AsType[*versionseam.CommandError](err)
		return ok && slices.Contains(f.RequestCommands, refused.Command)
	})...)
}
