// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// Describe is the description of a test server of cluster id that serves
// every element the cluster's definition at [versiontest.Current] defines — its
// attributes (the globals excluded), its requests, their responses and its
// events — plus attrs. A cluster without a definition (a vendor
// cluster) serves attrs alone. A description's lists are authoritative
// ([contract.ClusterDescription]), so a test server that stands in for "a
// server of this cluster" states them whole; this is that statement.
func Describe(id datatype.ClusterID, attrs ...datatype.AttributeID) contract.ClusterDescription {
	d := contract.ClusterDescription{ID: id}
	if def := spec.DefinitionsOf(versiontest.Profile()).Cluster(id); def != nil {
		for i := range def.Attributes {
			if a := def.Attributes[i].ID; a < spec.AttrGeneratedCommandList {
				d.Attributes = append(d.Attributes, a)
			}
		}
		for i := range def.Commands {
			c := &def.Commands[i]
			if c.Direction == spec.Request {
				d.AcceptedCommands = append(d.AcceptedCommands, c.ID)
			} else {
				d.GeneratedCommands = append(d.GeneratedCommands, c.ID)
			}
		}
		for i := range def.Events {
			d.Events = append(d.Events, def.Events[i].ID)
		}
	}
	for _, a := range attrs {
		if !slices.Contains(d.Attributes, a) {
			d.Attributes = append(d.Attributes, a)
		}
	}
	slices.Sort(d.Attributes)
	return d
}
