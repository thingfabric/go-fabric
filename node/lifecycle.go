// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/deviceseam"
	"thingfabric.dev/go-fabric/schema"
)

// The node's half of a device's lifecycle (ADR 0025 principle 2): the
// Aggregator binds a device.Device it adds to the node (its clock, its
// queue, its endpoint number, reachable and rename) through
// internal/deviceseam, and unbinds it when it removes or replaces it and
// when the node stops.

// nodeHost is the node as the host of the devices it holds
// ([deviceseam.Host]).
type nodeHost struct{ n *Node }

var _ deviceseam.Host = nodeHost{}

// Clock implements [deviceseam.Host].
func (h nodeHost) Clock() Clock { return h.n.cfg.Clock }

// Running implements [deviceseam.Host]: the node serves its devices —
// from before the bridge's start takes its snapshot until a failed start
// clears it (markDevicesLive). A stopped node has unbound its devices
// (Node.Stop), so a bound device's node is either not started yet or
// running.
func (h nodeHost) Running() bool { return h.n.devicesLive.Load() }

// markDevicesLive sets what [nodeHost.Running] answers, under
// deviceseam.Composing: an AddPart that moves a part of this node either
// completed before the flip — the bridge's first snapshot reads the
// moved tree — or sees the node running and is refused (R2-P6-fsm-2501,
// decision 225). Start sets it before the bridge's start and clears it
// when that fails.
func (n *Node) markDevicesLive(live bool) {
	flip := func() { n.devicesLive.Store(live) }
	if deviceseam.Composing == nil {
		flip()
		return
	}
	deviceseam.Composing(flip)
}

// AdmitParts implements [deviceseam.Host]: move runs under the
// Aggregator's lock, so no Add or Batch call takes a key between the
// check and the move; a key the set serves is [ErrDuplicateKey], as an Add
// of it is (decisions 580, 599), and so is a key checked twice in one
// move — the parts tree it adds holds the key twice, as an Add of such a
// tree is refused (review II, R4-api-4790, decision 617).
func (h nodeHost) AdmitParts(move func(check func(key device.SourceKey) error) error) error {
	a := h.n.agg
	a.mu.Lock()
	defer a.mu.Unlock()
	checked := map[string]bool{}
	return move(func(key device.SourceKey) error {
		k, ok := keyString(key)
		if !ok {
			return nil
		}
		if a.servesLocked(k) {
			return fmt.Errorf("%w: %s", ErrDuplicateKey, k)
		}
		if checked[k] {
			return fmt.Errorf("%w: %s twice in the parts added", ErrDuplicateKey, k)
		}
		checked[k] = true
		return nil
	})
}

// StructureMoved implements [deviceseam.Host]: the next lookup of the
// Aggregator's index of keys reads its devices' Specs again ([setIndex]).
// An atomic: a move out of a bound owner holds composeMu but not a.mu,
// and the lock order is a.mu before composeMu.
func (h nodeHost) StructureMoved() { h.n.agg.structure.Add(1) }

// EndpointNumber implements [deviceseam.Host].
func (h nodeHost) EndpointNumber(key device.SourceKey) (datatype.EndpointNumber, bool) {
	if ep := h.n.assembled(key); ep != nil {
		return ep.ID, true
	}
	return 0, false
}

// NotifyReachable implements [deviceseam.Host].
func (h nodeHost) NotifyReachable(_ context.Context, key device.SourceKey, reachable bool) {
	if ep := h.n.assembled(key); ep != nil && ep.SetReachable(reachable) {
		h.n.compRec.reachableChanged(ep.ID, reachable)
	}
}

// Rename implements [deviceseam.Host]: the label is stored first, as a
// controller's write of it is, and a refused store serves nothing and is
// returned to the host (R2-P5-apidev-16). An assembled endpoint stores
// and serves it in one locked step (bridge.Bridge.NotifyEndpointNodeLabel
// → endpoint.Endpoint.SetNodeLabel, the node's EndpointState as its
// Persistence) and reports it to the subscriptions — one store write per
// rename (decision 226). Before the node assembled the endpoint the label
// is only stored, and the assembly restores it (Aggregator.snapshot); an
// assembly that lands between that store and the second look serves it
// through the bridge as well.
func (h nodeHost) Rename(ctx context.Context, key device.SourceKey, name string) error {
	if ep := h.n.assembled(key); ep != nil {
		return h.renameAssembled(ctx, key, ep.ID, name)
	}
	if err := h.n.endpoints.SaveNodeLabel(ctx, key, name); err != nil {
		return err
	}
	if ep := h.n.assembled(key); ep != nil {
		return h.renameAssembled(ctx, key, ep.ID, name)
	}
	return nil
}

// renameAssembled is Rename's route for an assembled endpoint. An endpoint
// the bridge no longer serves (a reassembly dropped it between the look
// and the call) has its label stored directly, so the next assembly
// restores it.
func (h nodeHost) renameAssembled(ctx context.Context, key device.SourceKey, id datatype.EndpointNumber, name string) error {
	found, err := h.n.br.NotifyEndpointNodeLabel(id, name) //nolint:contextcheck // the host's rename outlives the call; the endpoint's save is not bound by it
	if err != nil || found {
		return err
	}
	return h.n.endpoints.SaveNodeLabel(ctx, key, name)
}

// HostName implements [deviceseam.Host]: the host's current name of the
// assembled endpoint (bridge.Bridge.NotifyEndpointHostName), persisted
// nowhere; before the node assembled it the assembly reads the name from
// the device's Spec.
func (h nodeHost) HostName(_ context.Context, key device.SourceKey, name string) {
	if ep := h.n.assembled(key); ep != nil {
		h.n.br.NotifyEndpointHostName(ep.ID, name)
		h.n.compRec.hostNamed(ep.ID, name, ep.NodeLabel() == name)
	}
}

// assembled returns the endpoint of the running topology with key — a
// bridged endpoint or a part — or nil.
func (n *Node) assembled(key device.SourceKey) *endpoint.Endpoint {
	if key == nil {
		return nil
	}
	topo := n.br.Topology()
	if topo == nil {
		return nil
	}
	want := key.String()
	for _, ep := range topo.Endpoints {
		if ep != nil && ep.SourceKey != nil && ep.SourceKey.String() == want {
			return ep
		}
	}
	return nil
}

// BridgeTopology is the host's view of the node's bridge: the Aggregator's
// endpoint number and the bridged devices under it, each with its endpoint
// number — what [Node.Topology] returns.
type BridgeTopology struct {
	// Aggregator is the Aggregator's endpoint number; 0 before the node
	// assembled its endpoints.
	Aggregator datatype.EndpointNumber
	// Devices are the bridged devices, by endpoint number.
	Devices []BridgedDevice
}

// BridgedDevice is one bridged device of a [BridgeTopology], or a part of
// one.
type BridgedDevice struct {
	// Key is the device's stable key ([device.Options].StableKey).
	Key device.SourceKey
	// Endpoint is its endpoint number.
	Endpoint datatype.EndpointNumber
	// DeviceType is its device type id, DeviceTypeRevision the revision
	// its Descriptor's DeviceTypeList serves for it (the generated
	// schema's, schema.DeviceTypeRevision; 0 for an id the schema does
	// not know).
	DeviceType         datatype.DeviceTypeID
	DeviceTypeRevision uint16
	// Clusters are the cluster servers mounted on the endpoint, in the
	// order its Descriptor's ServerList lists them — for every endpoint,
	// parts and the endpoints of a host's own [Snapshotter] included.
	Clusters []ClusterInfo
	// Name is the NodeLabel it serves: a controller's or the host's
	// rename, else its Name.
	Name string
	// Reachable is its Reachable as a controller reads it now.
	Reachable bool
	// Scope is the snapshot scope the endpoint was assembled from
	// (endpoint.Endpoint.Scope): the name of the Aggregator partition that
	// holds it — [Scope] for the default one, so [Aggregator.Partition]
	// takes it back — or the scope of a host's own [Snapshotter].
	Scope string
	// Tags are the semantic tags its Descriptor serves in TagList, as a
	// controller reads them; nil while the Descriptor serves no TagList —
	// the default, and today every bridged endpoint's case: the assembler
	// builds its Descriptor without the feature, which Apple's Matter
	// stack refuses (cluster/core Descriptor.MatterRead).
	Tags []SemanticTag
	// Labels are the entries of its FixedLabel LabelList, then of its
	// UserLabel LabelList, each when the endpoint serves the cluster.
	Labels []Label
	// Added is what the host added to the Aggregator under Key (a
	// device.Device, the generated type around one, or any [Endpoint]);
	// nil for a part and for an endpoint of a host's own [Snapshotter].
	Added Endpoint
	// Parts are its parts, by endpoint number.
	Parts []BridgedDevice
}

// Label is one entry of a FixedLabel or UserLabel LabelList a
// [BridgedDevice] serves.
type Label struct {
	Label, Value string
	// User marks an entry of UserLabel, which a controller may write;
	// FixedLabel's otherwise.
	User bool
}

// ClusterInfo names one cluster server a [BridgedDevice] serves.
type ClusterInfo struct {
	// ID is the cluster id.
	ID datatype.ClusterID
	// Name is the cluster's name in the generated schema
	// (schema.ClusterName: "OnOff", "LevelControl", …); empty for a
	// cluster the schema does not know (a manufacturer-specific one).
	Name string
	// Revision is the schema's ClusterRevision of the cluster
	// (schema.ClusterRevision); 0 for a cluster the schema does not know.
	Revision uint16
}

// Topology returns the host's view of the bridge as the node serves it
// now: empty before [Node.Start]. It is the facade's route to what the
// assembled endpoint tree (Node.Bridge().Topology()) holds — the endpoint
// numbers matter.js's node assigns its endpoints
// (packages/node/src/node/server/ServerEndpointInitializer.ts:34-42).
func (n *Node) Topology() BridgeTopology {
	topo := n.br.Topology()
	if topo == nil {
		return BridgeTopology{}
	}
	out := BridgeTopology{}
	if agg := topo.Aggregator(); agg != nil {
		out.Aggregator = agg.ID
	}
	added := map[string]Endpoint{}
	if n.agg != nil {
		for _, ep := range n.agg.allEndpoints() {
			if key, err := keyOf(ep.Spec()); err == nil {
				added[key] = ep
			}
		}
	}
	for _, ep := range topo.Bridged() {
		d := bridgedDevice(topo, ep)
		if ep.SourceKey != nil {
			d.Added = added[ep.SourceKey.String()]
		}
		out.Devices = append(out.Devices, d)
	}
	return out
}

// mountedClusters are the cluster servers the assembled endpoint serves
// (endpoint.ClusterServers: the set its Descriptor's ServerList is derived
// from), each once, with the generated schema's name and revision.
// Walking the mounted servers rather than the declaration
// (Added.Spec().Source) covers parts and a host Snapshotter's endpoints,
// and the servers the assembler adds itself (Descriptor,
// BridgedDeviceBasicInformation, Identify, Groups, …). matter.js reads
// the same from the endpoint's behaviors — DescriptorServer's serverList
// is the endpoint's supported cluster behaviors
// (packages/node/src/behaviors/descriptor/DescriptorServer.ts:275
// #serverList at db91886c).
func mountedClusters(ep *endpoint.Endpoint) []ClusterInfo {
	servers := endpoint.ClusterServers(ep)
	out := make([]ClusterInfo, 0, len(servers))
	seen := make(map[datatype.ClusterID]bool, len(servers))
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		id := srv.MatterDescribe().ID
		if seen[id] {
			continue
		}
		seen[id] = true
		info := ClusterInfo{ID: id}
		info.Name, _ = schema.ClusterName(id)
		info.Revision, _ = schema.ClusterRevision(id)
		out = append(out, info)
	}
	return out
}

// tagsAndLabels are the TagList the endpoint's Descriptor serves (none
// while the feature is off: MatterRead answers no value) and the
// LabelLists of its FixedLabel and UserLabel servers, read as a
// controller would.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func tagsAndLabels(ep *endpoint.Endpoint) (tags []SemanticTag, labels []Label) {
	var fixed, user []Label
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv == nil {
			continue
		}
		switch srv.MatterDescribe().ID {
		case descdef.ClusterID:
			if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descdef.AttrTagList); ok {
				spec.Assign(&tags, v)
			}
		case fixedlabeldef.ClusterID:
			var st fixedlabeldef.State
			st.FromAttributeValues(specserver.LocalRead(srv))
			for _, l := range st.LabelList {
				fixed = append(fixed, Label{Label: l.Label, Value: l.Value})
			}
		case userlabeldef.ClusterID:
			var st userlabeldef.State
			st.FromAttributeValues(specserver.LocalRead(srv))
			for _, l := range st.LabelList {
				user = append(user, Label{Label: l.Label, Value: l.Value, User: true})
			}
		}
	}
	if len(fixed)+len(user) > 0 {
		labels = slices.Concat(fixed, user)
	}
	return tags, labels
}

// bridgedDevice is ep with its parts, recursively.
func bridgedDevice(topo *endpoint.Topology, ep *endpoint.Endpoint) BridgedDevice {
	d := BridgedDevice{
		Key: ep.SourceKey, Endpoint: ep.ID, DeviceType: ep.DeviceType,
		Name: ep.NodeLabel(), Reachable: ep.Availability == nil || ep.Availability(),
		Scope: ep.Scope, Clusters: mountedClusters(ep),
	}
	d.Tags, d.Labels = tagsAndLabels(ep)
	d.DeviceTypeRevision, _ = schema.DeviceTypeRevision(ep.DeviceType)
	// Its parts are the endpoints whose parent it is (the PartsList of a
	// bridged node lists every descendant).
	for _, part := range topo.Endpoints {
		if part != nil && part.Part && part.HasParentEndpointID && part.ParentEndpointID == ep.ID {
			d.Parts = append(d.Parts, bridgedDevice(topo, part))
		}
	}
	return d
}
