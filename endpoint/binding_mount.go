// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"slices"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// bindingClusterID is the Binding cluster (binding.element.ts, 0x001E).
const bindingClusterID datatype.ClusterID = 0x001E

// baseMandatesBinding reports whether the Base device type mandates the
// Binding server on an endpoint whose DeviceTypeList lists deviceTypes and
// that declares clients — the facts of the endpoint as its Descriptor
// states them, as matter.js's #addBaseServers judges them
// (DeviceTypeConformanceService.ts:368-376 at 2fc8945be, a pass over
// ServerEndpointFacts, whose device types are the DeviceTypeList's). Base
// states Binding as "Simple & Client", and the Client condition holds for
// a declared client application cluster a binding may direct — matter.js
// ResolvedEndpoint.hasBindableApplicationClient
// (packages/model/src/logic/device-types/ResolvedEndpoint.ts:136-146),
// which ownStructuralConditionsOf turns into the condition
// (ConditionAssertions.ts:623-625). The conditions are those the
// endpoint's own device types and client declarations decide (Node, App,
// Simple, Dynamic, Client); Base's requirement is evaluated against them,
// not hand-coded. A device type the schema does not define decides
// nothing; an endpoint listing none it defines is not judged.
func baseMandatesBinding(version *schema.VersionProfile, deviceTypes []datatype.DeviceTypeID, clients []datatype.ClusterID) bool {
	l := deviceTypeLookups(version)
	conds := nameSet{}
	known := false
	for _, id := range deviceTypes {
		dt, ok := version.DeviceTypeDefinitionOf(id)
		if !ok {
			continue
		}
		known = true
		conds.add(classConditions(dt)...)
	}
	if !known {
		return false
	}
	for _, c := range clients {
		if l.m.classification(c) == schema.ClusterClassApplication && l.m.bindable(c) {
			conds.add(schema.ConditionClient)
		}
	}
	for _, base := range l.m.base {
		known := l.known(reqScope{dt: base})
		for i := range base.Requirements {
			r := &base.Requirements[i]
			if r.Element != schema.RequirementServerCluster || !r.Referent.Resolved || r.Referent.ID != uint32(bindingClusterID) {
				continue
			}
			if l.requirementApplicability(r, conds, known) == schema.ApplicabilityMandatory {
				return true
			}
		}
	}
	return false
}

// mountBinding places the endpoint's Binding server on an endpoint for
// which Base mandates Binding when the source supplied none: matter.js
// gives such an endpoint a BindingServer without its declaring one
// (packages/node/src/behaviors/binding/BindingServer.ts:54-56). The server
// is the endpoint identity's own ([endpointState.bindingServer]), so the
// list a controller wrote outlives the per-dispatch rebuild of the
// cluster set. A source that serves Binding itself (a device-layer device
// type that mandates it) keeps its own.
func mountBinding(ep *Endpoint, inner []contract.ClusterServer) []contract.ClusterServer {
	out := slices.Clone(inner)
	mounted := false
	for _, srv := range inner {
		if srv != nil && srv.MatterDescribe().ID == bindingClusterID {
			mounted = true
			break
		}
	}
	if !mounted && baseMandatesBinding(ep.Version, listedDeviceTypes(ep), ep.ClientClusters) {
		out = append(out, ep.endpointState().bindingServer(ep.Version))
	}
	// Every Binding server the endpoint serves — the stack's or one a
	// device supplies — checks a request's write against the node's
	// fabric list ([Config.Fabrics]).
	if ep.fabrics != nil {
		for _, srv := range out {
			if b, ok := srv.(*mattercore.Binding); ok {
				b.SetFabricSource(ep.fabrics)
			}
		}
	}
	return out
}

// bindingServer returns (lazily creating) the endpoint identity's Binding
// server, the one [mountBinding] mounts.
//
//nolint:contextcheck // assembly-time construction with the zero config: nothing is restored, no request is behind it
func (s *endpointState) bindingServer(version *schema.VersionProfile) *mattercore.Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.binding == nil {
		b, err := mattercore.NewBinding(mattercore.BindingConfig{Version: version})
		if err != nil {
			panic("endpoint: " + err.Error()) // unreachable: the zero config is valid
		}
		s.binding = b
	}
	return s.binding
}
