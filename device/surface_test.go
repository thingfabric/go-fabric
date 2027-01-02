// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/deviceseam"
	"thingfabric.dev/go-fabric/internal/idvalue"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/surface/surfacetest"
)

// onOffID is the OnOff cluster (on-off.element.ts, 0x0006).
const onOffID datatype.ClusterID = 0x0006

// assembleAll is [assemble] returning the assembler's error.
func assembleAll(devices []*Device) (*endpoint.Topology, error) {
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		return nil, err
	}
	cfg := endpointtest.AssemblerConfig()
	cfg.Groups = mgr
	a, err := endpoint.New(memstore.New(), cfg, nil)
	if err != nil {
		return nil, err
	}
	specs := make([]endpoint.Spec, 0, len(devices))
	for _, d := range devices {
		specs = append(specs, d.Spec())
	}
	return a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "test", Endpoints: specs}})
}

// wireUint reads an unsigned attribute value as the wire carries it.
func wireUint(t *testing.T, v any) uint32 {
	t.Helper()
	switch x := v.(type) {
	case uint8:
		return uint32(x)
	case uint16:
		return uint32(x)
	case uint32:
		return x
	case uint64:
		return uint32(x) //nolint:gosec // FeatureMap and ClusterRevision fit
	default:
		t.Fatalf("value %#v is no unsigned integer", v)
		return 0
	}
}

// wireRead is what a controller's wildcard read of endpoint id returns,
// cluster by cluster: ClusterRevision, FeatureMap and the three command
// and attribute lists, and the events the dispatcher accepts an event path
// for (EventList itself is not served, dispatcher.go synthesizeGlobalRead).
func wireRead(t *testing.T, topo *endpoint.Topology, id uint16) map[datatype.ClusterID]surface.Cluster {
	t.Helper()
	d := endpoint.NewTopologyDispatcher(topo)
	out := map[datatype.ClusterID]surface.Cluster{}
	for _, r := range d.Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{Endpoint: datatype.EndpointNumber(id), HasEndpoint: true}) {
		if r.Status != contract.StatusSuccess {
			continue
		}
		c := out[r.Path.Cluster]
		c.ID = r.Path.Cluster
		ids := func() []uint32 {
			l, ok := idvalue.Plain(r.Value.Value).([]uint32)
			if !ok {
				t.Fatalf("0x%04X/0x%04X reads %#v, no id list", r.Path.Cluster, r.Path.Attribute, r.Value.Value)
			}
			out := append(make([]uint32, 0, len(l)), l...)
			slices.Sort(out)
			return out
		}
		switch r.Path.Attribute {
		case spec.AttrAttributeList:
			c.Attributes = typed[datatype.AttributeID](ids())
		case spec.AttrAcceptedCommandList:
			c.Accepted = typed[datatype.CommandID](ids())
		case spec.AttrGeneratedCommandList:
			c.Generated = typed[datatype.CommandID](ids())
		case spec.AttrFeatureMap:
			c.FeatureMap = wireUint(t, r.Value.Value)
		case spec.AttrClusterRevision:
			c.Revision = uint16(wireUint(t, r.Value.Value)) //nolint:gosec // a ClusterRevision is a uint16
		}
		out[r.Path.Cluster] = c
	}
	for cid, c := range out {
		c.Events = []datatype.EventID{}
		const probe = 0x100
		for ev := range uint32(probe) {
			if d.EventPathStatus(im.ConcreteEventPath{Endpoint: datatype.EndpointNumber(id), HasEndpoint: true, Cluster: cid, HasCluster: true, Event: datatype.EventID(ev), HasEvent: true}) == contract.StatusSuccess {
				c.Events = append(c.Events, datatype.EventID(ev))
			}
		}
		if len(c.Events) == probe {
			// No event lister: the dispatcher accepts every event path
			// and the surface lists none.
			c.Events = []datatype.EventID{}
		}
		out[cid] = c
	}
	return out
}

// TestSurfaceEqualsTheWire is the zero-value guarantee: for every device
// type the device layer builds without a declaration, the effective
// surface Device.Surface reports is, cluster by cluster, what a wildcard
// read of the assembled endpoint returns. The assembled endpoint's other
// clusters are the assembler's own.
func TestSurfaceEqualsTheWire(t *testing.T) {
	var devices []*Device
	for _, typ := range Types(versiontest.Profile()) {
		d, err := New(context.Background(), typ, testOptions(typ.Name))
		if err != nil {
			continue
		}
		devices = append(devices, d)
	}
	// A device with a feature selection and an optional element declared.
	r, _ := OnOffLightType(versiontest.Profile()).Server(onOffID)
	base, bit := optionalFeature(t, r)
	cid, attr := optionalAttribute(t)
	declared, err := New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("declared"),
		withFeatures(onOffID, base|bit), withElements(cid, specserver.Selection{Attributes: []datatype.AttributeID{attr}}))
	if err != nil {
		t.Fatal(err)
	}
	devices = append(devices, declared)
	topo, err := assembleAll(devices)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]*endpoint.Endpoint{}
	for _, ep := range topo.Bridged() {
		byKey[endpoint.RenderSourceKey(ep.SourceKey)] = ep
	}
	compared := 0
	for _, d := range devices {
		rep := d.Surface()
		if rep.Policies != (surface.Policies{Version: surface.Matter16}).Digest() {
			t.Fatalf("%s: policies digest %x, want the zero value's", d.typ.Name, rep.Policies)
		}
		if len(rep.Effective.Endpoints) != 1 || len(rep.Effective.Root.Clusters) != 0 {
			t.Fatalf("%s: effective surface %+v, want one endpoint and an empty root", d.typ.Name, rep.Effective)
		}
		own := rep.Effective.Endpoints[0]
		ep := byKey[own.Key]
		if ep == nil {
			t.Fatalf("%s: key %q not assembled", d.typ.Name, own.Key)
		}
		if want := (surface.DeviceTypeRef{ID: d.typ.ID, Revision: d.typ.Revision}); !reflect.DeepEqual(own.DeviceTypes, []surface.DeviceTypeRef{want}) {
			t.Errorf("%s: device types %v", d.typ.Name, own.DeviceTypes)
		}
		wire := wireRead(t, topo, uint16(ep.ID))
		for _, c := range own.Clusters {
			if !reflect.DeepEqual(c, wire[c.ID]) {
				t.Errorf("%s cluster 0x%04X:\nsurface %+v\n   wire %+v", d.typ.Name, c.ID, c, wire[c.ID])
			}
			delete(wire, c.ID)
		}
		for id := range wire {
			if _, mounted := assemblerMounted[id]; !mounted && d.measured.ids[id] == false {
				t.Errorf("%s: the wire serves cluster 0x%04X the surface does not list", d.typ.Name, id)
			}
		}
		compared++
	}
	if !slices.Contains(clusterOf(declared.Surface(), cid).Attributes, attr) {
		t.Fatal("the declared device does not serve its declared attribute")
	}
	// The assembled surface — what node.Node.Surface reports once the
	// topology exists — is the wire with no exception: every cluster the
	// endpoint serves, the assembler's included, and the BridgedNode
	// device type beside the device's own.
	for _, ep := range topo.Bridged() {
		key := endpoint.RenderSourceKey(ep.SourceKey)
		assembled := endpoint.SurfaceEndpoint(ep.Version, key, endpoint.ClusterServers(ep))
		wire := wireRead(t, topo, uint16(ep.ID))
		if len(assembled.Clusters) != len(wire) {
			t.Errorf("%s: %d clusters assembled, %d on the wire", key, len(assembled.Clusters), len(wire))
		}
		for _, c := range assembled.Clusters {
			if !reflect.DeepEqual(c, wire[c.ID]) {
				t.Errorf("%s assembled cluster 0x%04X:\nsurface %+v\n   wire %+v", key, c.ID, c, wire[c.ID])
			}
		}
		if !slices.ContainsFunc(assembled.DeviceTypes, func(dt surface.DeviceTypeRef) bool { return dt.ID == BridgedNodeID }) {
			t.Errorf("%s: assembled device types %v lack BridgedNode", key, assembled.DeviceTypes)
		}
	}
	if compared < 50 {
		t.Fatalf("compared %d device types; the guard needs the generated set", compared)
	}
}

// optionalFeature returns a feature bit of the requirement's cluster the
// selection base may add and drop again: both selections pass
// spec.CheckFeatures.
func optionalFeature(t *testing.T, r ClusterRequirement) (base, bit uint32) {
	t.Helper()
	def := r.Definition
	base = r.Features | clusterMandatedFeatures(def)
	for i := range def.Features {
		b := def.Features[i].Mask()
		if base&b == 0 && spec.CheckFeatures(def, base|b) == nil && spec.CheckFeatures(def, base) == nil {
			return base, b
		}
	}
	t.Fatalf("%s has no optional feature over 0x%X", r.Name, base)
	return 0, 0
}

// optionalAttribute returns an optional attribute of OnOffLight's
// clusters, found in the definition at the default selection.
func optionalAttribute(t *testing.T) (cid datatype.ClusterID, attr datatype.AttributeID) {
	t.Helper()
	for i := range OnOffLightType(versiontest.Profile()).Servers {
		r := OnOffLightType(versiontest.Profile()).Servers[i]
		if _, mounted := assemblerMounted[r.ID]; mounted || r.Definition == nil {
			continue
		}
		ctx := spec.Context(r.Definition, r.Features|clusterMandatedFeatures(r.Definition))
		for j := range r.Definition.Attributes {
			a := &r.Definition.Attributes[j]
			if a.Conformance.Applicability(ctx) == schema.ApplicabilityOptional && a.ID < 0xFFF0 {
				return r.ID, a.ID
			}
		}
	}
	t.Fatal("no optional attribute on OnOffLight's clusters")
	return 0, 0
}

func TestSurfaceRemoveFeature(t *testing.T) {
	r, ok := OnOffLightType(versiontest.Profile()).Server(onOffID)
	if !ok {
		t.Fatal("OnOffLight lists no OnOff")
	}
	base, bit := optionalFeature(t, r)
	opts := testOptions("light")
	// Without a policy the host's selection is served (the control).
	plain, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts, withFeatures(onOffID, base|bit))
	if err != nil {
		t.Fatal(err)
	}
	if fm := featureMapOf(t, plain); fm&bit == 0 {
		t.Fatalf("FeatureMap 0x%X lacks the selected 0x%X", fm, bit)
	}
	policies := surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{surfacetest.Remove(surface.KindFeature, surfacetest.Match{Cluster: onOffID, ID: bit})}}
	opts.Surface = policies
	d, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts, withFeatures(onOffID, base|bit))
	if err != nil {
		t.Fatal(err)
	}
	if fm := featureMapOf(t, d); fm != base {
		t.Fatalf("FeatureMap 0x%X, want 0x%X without 0x%X", fm, base, bit)
	}
	rep := d.Surface()
	if rep.Policies != policies.Digest() {
		t.Fatal("the report does not carry the device's policies")
	}
	if c := clusterOf(rep, onOffID); c.FeatureMap != base {
		t.Fatalf("effective FeatureMap 0x%X", c.FeatureMap)
	}
	found := false
	for _, dec := range rep.Decisions {
		if dec.Kind == surface.KindFeature && dec.Cluster == onOffID && dec.ID == bit {
			found = dec.Verdict == surface.Remove && dec.Provenance == surface.ProvenanceHostDeclared && !dec.Mandatory
		}
	}
	if !found {
		t.Fatalf("no Remove decision for feature 0x%X: %+v", bit, rep.Decisions)
	}
}

func TestSurfaceMandatoryFeatureKept(t *testing.T) {
	r, _ := OnOffLightType(versiontest.Profile()).Server(onOffID)
	if r.Features == 0 {
		t.Fatal("OnOffLight mandates no OnOff feature; the test needs one")
	}
	bit := uint32(1) << bits.TrailingZeros32(r.Features)
	opts := testOptions("light")
	opts.Surface = surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{surfacetest.Remove(surface.KindFeature, surfacetest.Match{Cluster: onOffID})}}
	d, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts)
	if err != nil {
		t.Fatal(err)
	}
	if fm := featureMapOf(t, d); fm&bit == 0 {
		t.Fatalf("a type-mandated feature was removed: FeatureMap 0x%X", fm)
	}
	for _, dec := range d.Surface().Decisions {
		if dec.Kind != surface.KindFeature || dec.ID != bit {
			continue
		}
		if dec.Verdict != surface.Keep || dec.Provenance != surface.ProvenanceDeviceType || !dec.Mandatory ||
			!strings.HasPrefix(dec.Reason.String(), "kept: mandatory at pin (surfacetest.Remove") {
			t.Fatalf("decision %+v", dec)
		}
		return
	}
	t.Fatal("no decision for the mandated feature")
}

func TestSurfaceRemoveElementAndCluster(t *testing.T) {
	cid, attr := optionalAttribute(t)
	decl := withElements(cid, specserver.Selection{Attributes: []datatype.AttributeID{attr}})
	plain, err := New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("light"), decl)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(clusterOf(plain.Surface(), cid).Attributes, attr) {
		t.Fatalf("the declared attribute 0x%04X is not served (control)", attr)
	}
	opts := testOptions("light")
	opts.Surface = surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{surfacetest.Remove(surface.KindAttribute, surfacetest.Match{Cluster: cid, ID: uint32(attr)})}}
	d, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts, decl)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(clusterOf(d.Surface(), cid).Attributes, attr) {
		t.Fatalf("removed attribute 0x%04X still served", attr)
	}
	if slices.Contains(endpoint.GlobalList(versiontest.Profile(), d.Server(cid), spec.AttrAttributeList), uint32(attr)) {
		t.Fatal("the server still lists the removed attribute")
	}

	// An opted-in optional cluster is not built once removed; its
	// declaration's hooks go with it.
	var optional uint32
	for _, r := range OnOffLightType(versiontest.Profile()).Servers {
		if _, mounted := assemblerMounted[r.ID]; !mounted && !r.Mandatory && r.Definition != nil {
			if _, err := New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("probe"), withOptional(r.ID)); err == nil {
				optional = uint32(r.ID)
				break
			}
		}
	}
	if optional == 0 {
		// The fixture this test removes must exist.
		t.Fatal("OnOffLight has no buildable optional cluster")
	}
	opts.Surface = surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{surfacetest.Remove(surface.KindCluster, surfacetest.Match{ID: optional})}}
	d, err = New(context.Background(), OnOffLightType(versiontest.Profile()), opts, withOptional(datatype.ClusterID(optional)))
	if err != nil {
		t.Fatal(err)
	}
	if d.Server(datatype.ClusterID(optional)) != nil || clusterOf(d.Surface(), datatype.ClusterID(optional)).ID != 0 {
		t.Fatalf("removed cluster 0x%04X is built", optional)
	}
}

func TestSurfaceRefuse(t *testing.T) {
	opts := testOptions("light")
	opts.Surface = surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{surfacetest.Refuse(surface.KindCluster, surfacetest.Match{ID: uint32(onOffID)})}}
	_, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts)
	if !errors.Is(err, surface.ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
	for _, want := range []string{"OnOffLight", fmt.Sprintf("cluster 0x%04X", onOffID), `endpoint "test:light"`, "surfacetest.Refuse"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	opts.Surface = surface.Policies{Version: surface.Matter16, Custom: []surface.Policy{nil}}
	if _, err := New(context.Background(), OnOffLightType(versiontest.Profile()), opts); err == nil {
		t.Fatal("a nil policy composed")
	}
}

// TestSurfaceReportComplete: every candidate has a decision — the device
// type, every cluster the device layer builds, every FeatureMap bit of
// its default servers — and the zero value speaks once per candidate.
func TestSurfaceReportComplete(t *testing.T) {
	for _, typ := range Types(versiontest.Profile()) {
		d, err := New(context.Background(), typ, testOptions(typ.Name))
		if err != nil {
			continue
		}
		rep := d.Surface()
		seen := map[surface.Element]bool{}
		for _, dec := range rep.Decisions {
			if dec.Verdict != surface.Keep || dec.Policy != "" || seen[dec.Element] {
				t.Fatalf("%s: decision %+v under the zero value", typ.Name, dec)
			}
			seen[dec.Element] = true
		}
		has := func(kind surface.Kind, cid datatype.ClusterID, id uint32) bool {
			for e := range seen {
				if e.Kind == kind && e.Cluster == cid && e.ID == id {
					return true
				}
			}
			return false
		}
		if !has(surface.KindDeviceType, 0, uint32(typ.ID)) {
			t.Errorf("%s: no device type row", typ.Name)
		}
		for _, c := range rep.Effective.Endpoints[0].Clusters {
			if !has(surface.KindCluster, c.ID, uint32(c.ID)) {
				t.Errorf("%s: no row for cluster 0x%04X", typ.Name, c.ID)
			}
			if r, listed := typ.Server(c.ID); !listed || r.Definition == nil {
				continue
			}
			for x := c.FeatureMap; x != 0; x &= x - 1 {
				if bit := uint32(1) << bits.TrailingZeros32(x); !has(surface.KindFeature, c.ID, bit) {
					t.Errorf("%s: no row for feature 0x%X of 0x%04X", typ.Name, bit, c.ID)
				}
			}
		}
	}
}

// TestSurfaceNumberOnceAssembled: the report states no endpoint number
// before the device has one, the number once a node has it, and is a copy.
func TestSurfaceNumberOnceAssembled(t *testing.T) {
	d, err := New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("light"))
	if err != nil {
		t.Fatal(err)
	}
	r := d.Surface()
	if r.Effective.Endpoints[0].Number != 0 {
		t.Fatal("a number before assembly")
	}
	r.Effective.Endpoints[0].Clusters[0].Attributes[0] = 0xDEAD
	if d.Surface().Effective.Endpoints[0].Clusters[0].Attributes[0] == 0xDEAD {
		t.Fatal("Surface returns shared lists")
	}
	detach, _, err := deviceseam.Attach(d, newTestHost(map[string]uint16{"test:light": 7}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = detach(context.Background()).Wait(context.Background()) }()
	if n := d.Surface().Effective.Endpoints[0].Number; n != 7 {
		t.Fatalf("number %d on the node, want 7", n)
	}
}

func featureMapOf(t *testing.T, d *Device) uint32 {
	t.Helper()
	v, ok := d.Server(onOffID).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("no FeatureMap")
	}
	return wireUint(t, v)
}

func clusterOf(r surface.Report, id datatype.ClusterID) surface.Cluster {
	for _, c := range r.Effective.Endpoints[0].Clusters {
		if c.ID == id {
			return c
		}
	}
	return surface.Cluster{}
}

func TestConformanceOf(t *testing.T) {
	var def *spec.Cluster
	for _, typ := range Types(versiontest.Profile()) {
		for i := range typ.Servers {
			if d := typ.Servers[i].Definition; d != nil && len(d.Events) > 0 && len(d.Commands) > 0 {
				def = d
				break
			}
		}
		if def != nil {
			break
		}
	}
	if def == nil {
		t.Fatal("no cluster definition with events and commands")
	}
	if _, ok := conformanceOf(def, surface.KindEvent, uint32(def.Events[0].ID)); !ok {
		t.Errorf("event 0x%02X of %s has no conformance", def.Events[0].ID, def.Name)
	}
	for i := range def.Commands {
		if c := &def.Commands[i]; c.Direction == spec.Request {
			if _, ok := conformanceOf(def, surface.KindCommand, uint32(c.ID)); !ok {
				t.Errorf("command 0x%02X of %s has no conformance", c.ID, def.Name)
			}
			break
		}
	}
	for _, kind := range []surface.Kind{surface.KindAttribute, surface.KindCommand, surface.KindEvent, surface.KindCluster} {
		if _, ok := conformanceOf(def, kind, 0xFFFF_0000); ok {
			t.Errorf("an undefined %s has a conformance", kind)
		}
	}
}

// TestSurfaceTypeMandatedElementDeclared: an element the host declares
// that the device type already mandates is one candidate, the type's.
func TestSurfaceTypeMandatedElementDeclared(t *testing.T) {
	for _, typ := range Types(versiontest.Profile()) {
		for i := range typ.Servers {
			r := &typ.Servers[i]
			if _, mounted := assemblerMounted[r.ID]; mounted || r.Definition == nil || !r.Mandatory {
				continue
			}
			for _, e := range r.Elements {
				if e.Presence != PresenceMandatory || e.Element != schema.RequirementAttribute {
					continue
				}
				d, err := New(context.Background(), typ, testOptions("dup"), withElements(r.ID, specserver.Selection{Attributes: []datatype.AttributeID{datatype.AttributeID(e.ID)}}))
				if err != nil {
					continue
				}
				n := 0
				for _, dec := range d.Surface().Decisions {
					if dec.Kind == surface.KindAttribute && dec.Cluster == r.ID && dec.ID == e.ID {
						n++
						if dec.Provenance != surface.ProvenanceDeviceType || !dec.Mandatory {
							t.Errorf("%s 0x%04X/0x%04X: %+v", typ.Name, r.ID, e.ID, dec)
						}
					}
				}
				if n != 1 {
					t.Errorf("%s 0x%04X/0x%04X: %d candidates", typ.Name, r.ID, e.ID, n)
				}
				return
			}
		}
	}
	t.Fatal("no device type mandates an attribute of a cluster")
}

// TestEveryKitServerListsItsCommandsAscending: on every endpoint the kit
// builds — each device type with its fixture, the assembler's own servers
// beside it — AcceptedCommandList and GeneratedCommandList read in
// ascending id order. Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:139-140 at
// 2fc8945be (acceptedIds.sort, [...generatedIds].sort, ascending).
func TestEveryKitServerListsItsCommandsAscending(t *testing.T) {
	t.Parallel()
	var devices []*Device
	for _, ty := range Types(versiontest.Profile()) {
		if _, refused := refusedDefaults[ty.Name]; refused {
			continue
		}
		if _, skip := noFixture[ty.Name]; skip {
			continue
		}
		devices = append(devices, build(t, ty))
	}
	topo := assemble(t, devices...)
	d := endpoint.NewTopologyDispatcher(topo)
	lists := 0
	for _, ep := range topo.Bridged() {
		for _, r := range d.Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{Endpoint: ep.ID, HasEndpoint: true}) {
			if r.Status != contract.StatusSuccess || (r.Path.Attribute != spec.AttrAcceptedCommandList && r.Path.Attribute != spec.AttrGeneratedCommandList) {
				continue
			}
			ids, ok := idvalue.Plain(r.Value.Value).([]uint32)
			if !ok {
				t.Fatalf("endpoint %d 0x%04X/0x%04X reads %#v, no id list", ep.ID, r.Path.Cluster, r.Path.Attribute, r.Value.Value)
			}
			lists++
			if !slices.IsSorted(ids) {
				t.Errorf("endpoint %d (%s) cluster 0x%04X attribute 0x%04X: %v, want ascending", ep.ID, endpoint.RenderSourceKey(ep.SourceKey), r.Path.Cluster, r.Path.Attribute, ids)
			}
		}
	}
	if lists == 0 {
		t.Fatal("no command list read")
	}
}

// typed is ids as identifiers of type T.
func typed[T ~uint32](ids []uint32) []T {
	out := make([]T, len(ids))
	for i, id := range ids {
		out[i] = T(id)
	}
	return out
}
