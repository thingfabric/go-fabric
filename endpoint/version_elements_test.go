// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

const (
	vendorElement  = 0xFFF1_0001
	vendorFeatures = uint32(1)
)

// everything is a host's server that lists what a version lacks beside a
// vendor's elements, answers every read, takes every write and runs every
// command.
type everything struct {
	id      datatype.ClusterID
	foreign *schema.Foreign
	// own is set for a server that answers the global attributes itself.
	own    bool
	called *int
}

func (s everything) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:                s.id,
		Attributes:        append(slices.Clone(s.foreign.Attributes), vendorElement),
		Reportable:        append(slices.Clone(s.foreign.Attributes), vendorElement),
		AcceptedCommands:  append(slices.Clone(s.foreign.RequestCommands), vendorElement),
		GeneratedCommands: append(slices.Clone(s.foreign.ResponseCommands), vendorElement),
		Events:            append(slices.Clone(s.foreign.Events), vendorElement),
	}
}

func (s everything) MatterRead(_ context.Context, a datatype.AttributeID) (any, bool) {
	d := s.MatterDescribe()
	switch {
	case a == spec.AttrFeatureMap:
		return s.foreign.Features | vendorFeatures&^s.foreign.Features, true
	case a == spec.AttrClusterRevision:
		return uint16(1), true
	case isGlobalAttribute(a) && !s.own:
		return nil, false
	case a == spec.AttrAttributeList:
		return d.Attributes, true
	case a == spec.AttrAcceptedCommandList:
		return d.AcceptedCommands, true
	case a == spec.AttrGeneratedCommandList:
		return d.GeneratedCommands, true
	}
	*s.called++
	return uint8(1), true
}

func (s everything) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	*s.called++
	return nil, nil
}

func (s everything) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	*s.called++
	return nil, nil
}

// foreignClusters are the clusters p's version lacks something of.
func foreignClusters(t *testing.T, p *schema.VersionProfile) map[datatype.ClusterID]*schema.Foreign {
	t.Helper()
	out := map[datatype.ClusterID]*schema.Foreign{}
	for id := range datatype.ClusterID(0x1000) {
		if f := p.Foreign(id); f != nil {
			out[id] = f
		}
	}
	if len(out) == 0 {
		t.Fatalf("Matter %s lacks nothing: the test compares nothing", p.Line())
	}
	return out
}

// TestAForeignElementIsNotReachable: at each version, no attribute, command,
// event, feature or cluster that only another version has is reachable by a
// request, whatever the host's server lists and answers: the tables state no
// privilege for it. A vendor's elements of the same server are.
func TestAForeignElementIsNotReachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kinds := map[string]int{}
	for _, p := range []*schema.VersionProfile{versiontest.Profile(), versiontest.NextProfile()} {
		for id, f := range foreignClusters(t, p) {
			for _, own := range []bool{false, true} {
				called := 0
				srv := everything{id: id, foreign: f, own: own, called: &called}
				root, ep := &Endpoint{Version: p}, &Endpoint{Version: p, ID: 2, Source: hostSource{srv}}
				d := NewTopologyDispatcher(&Topology{Version: p, Endpoints: []*Endpoint{root, ep}})
				check := func(what string, el uint32, got, want contract.Status) {
					t.Helper()
					if f.Cluster {
						want = contract.StatusUnsupportedCluster
					}
					if got != want {
						t.Errorf("Matter %s, cluster 0x%04X, %s 0x%X: %v, want %v", p.Line(), id, what, el, got, want)
					}
				}
				subject := contract.InternalSubject()
				for _, a := range f.Attributes {
					kinds["attribute"]++
					path := concreteAttrPath(2, id, a)
					check("read", uint32(a), d.Read(ctx, subject, path)[0].Status, contract.StatusUnsupportedAttribute)
					value := im.AttributeValue{Value: uint8(1)}
					check("write", uint32(a), d.Write(ctx, subject, path, value)[0].Status, contract.StatusUnsupportedAttribute)
				}
				for _, c := range f.RequestCommands {
					kinds["command"]++
					path := concreteCmdPath(2, id, c)
					check("invoke", uint32(c), d.Invoke(ctx, subject, path, nil).Status, contract.StatusUnsupportedCommand)
					check("command path", uint32(c), d.CommandPathStatus(path), contract.StatusUnsupportedCommand)
					everywhere := im.WildcardCommandPath{Cluster: id, Command: c}
					if got := d.CommandTargets(everywhere, nil); len(got) != 0 {
						t.Errorf("Matter %s, cluster 0x%04X: the wildcard command 0x%X runs on %v", p.Line(), id, c, got)
					}
				}
				for _, e := range f.Events {
					kinds["event"]++
					path := im.ConcreteEventPath{Endpoint: 2, Cluster: id, Event: e, HasEvent: true}
					check("event", uint32(e), d.EventPathStatus(path), contract.StatusUnsupportedEvent)
				}
				if called != 0 {
					t.Errorf("Matter %s, cluster 0x%04X: the host's server was asked %d times", p.Line(), id, called)
				}
				if f.Cluster {
					kinds["cluster"]++
					for _, r := range d.Read(ctx, subject, im.ConcreteAttributePath{Endpoint: 2, HasEndpoint: true}) {
						if r.Path.Cluster == id {
							t.Errorf("Matter %s: a wildcard read reports cluster 0x%04X", p.Line(), id)
						}
					}
					for _, s := range ClusterServers(ep) {
						if s.MatterDescribe().ID == id {
							t.Errorf("Matter %s: cluster 0x%04X is mounted", p.Line(), id)
						}
					}
					continue
				}
				if f.Features != 0 {
					kinds["feature"]++
				}
				checkVendorServed(t, d, id, f)
			}
		}
	}
	for _, k := range []string{"attribute", "command", "event", "feature", "cluster"} {
		if kinds[k] == 0 {
			t.Errorf("no version lacks a %s: the test does not read that path", k)
		}
	}
}

// checkVendorServed: what the endpoint reports of the cluster is the vendor's
// elements alone, and each is served.
func checkVendorServed(t *testing.T, d *TopologyDispatcher, id datatype.ClusterID, f *schema.Foreign) {
	t.Helper()
	ctx, subject, line := context.Background(), contract.InternalSubject(), d.Version().Line()
	read := map[datatype.AttributeID]any{}
	for _, r := range d.Read(ctx, subject, im.ConcreteAttributePath{Endpoint: 2, HasEndpoint: true, Cluster: id, HasCluster: true}) {
		if slices.Contains(f.Attributes, r.Path.Attribute) {
			t.Errorf("Matter %s, cluster 0x%04X: a wildcard read reports 0x%X", line, id, r.Path.Attribute)
		}
		read[r.Path.Attribute] = r.Value.Value
	}
	if read[vendorElement] != uint8(1) {
		t.Errorf("Matter %s, cluster 0x%04X: the vendor's attribute reads %v", line, id, read[vendorElement])
	}
	if got := read[spec.AttrFeatureMap].(uint32); got&f.Features != 0 || got != vendorFeatures&^f.Features {
		t.Errorf("Matter %s, cluster 0x%04X: FeatureMap 0x%X", line, id, got)
	}
	attributes := read[spec.AttrAttributeList].([]datatype.AttributeID)
	accepted := read[spec.AttrAcceptedCommandList].([]datatype.CommandID)
	generated := read[spec.AttrGeneratedCommandList].([]datatype.CommandID)
	overlap := func(got, foreign any, both bool) {
		if both {
			t.Errorf("Matter %s, cluster 0x%04X: a global list %v holds one of %v", line, id, got, foreign)
		}
	}
	overlap(attributes, f.Attributes, slices.ContainsFunc(attributes, func(a datatype.AttributeID) bool { return slices.Contains(f.Attributes, a) }))
	overlap(accepted, f.RequestCommands, len(accepted) != 1 || accepted[0] != vendorElement)
	overlap(generated, f.ResponseCommands, len(generated) != 1 || generated[0] != vendorElement)
	if !slices.Contains(attributes, vendorElement) {
		t.Errorf("Matter %s, cluster 0x%04X: AttributeList %v lacks the vendor's", line, id, attributes)
	}
	if s := d.Write(ctx, subject, concreteAttrPath(2, id, vendorElement), im.AttributeValue{Value: uint8(1)})[0].Status; s != contract.StatusSuccess {
		t.Errorf("Matter %s, cluster 0x%04X: the write of the vendor's attribute: %v", line, id, s)
	}
	if s := d.Invoke(ctx, subject, concreteCmdPath(2, id, vendorElement), nil).Status; s != contract.StatusSuccess {
		t.Errorf("Matter %s, cluster 0x%04X: the vendor's command: %v", line, id, s)
	}
	event := im.ConcreteEventPath{Endpoint: 2, Cluster: id, Event: vendorElement, HasEvent: true}
	if s := d.EventPathStatus(event); s != contract.StatusSuccess {
		t.Errorf("Matter %s, cluster 0x%04X: the vendor's event: %v", line, id, s)
	}
}

// hostSource is an endpoint source of these servers.
type hostSource []contract.ClusterServer

func (hostSource) MatterDeviceType() datatype.DeviceTypeID          { return 0x0100 }
func (s hostSource) MatterClusterServers() []contract.ClusterServer { return s }

// TestVersionDecisions: each element a version lacks and a server lists is one
// decision that names it, the policy and the version; an element of the
// version and a vendor's are none, and no version decides nothing.
func TestVersionDecisions(t *testing.T) {
	t.Parallel()
	for _, p := range []*schema.VersionProfile{versiontest.Profile(), versiontest.NextProfile()} {
		for id, f := range foreignClusters(t, p) {
			called := 0
			servers := []contract.ClusterServer{nil, everything{id: id, foreign: f, called: &called}}
			got := map[surface.Kind][]uint32{}
			for _, d := range VersionDecisions(p, "lamp", servers) {
				got[d.Kind] = append(got[d.Kind], d.ID)
				if d.Endpoint != "lamp" || d.Cluster != id || d.Verdict != surface.Remove || d.Reason.Code != surface.ReasonAbsentAtVersion || d.Reason.Detail != p.Line() {
					t.Errorf("Matter %s: the decision %+v", p.Line(), d)
				}
			}
			want := map[surface.Kind][]uint32{}
			if f.Cluster {
				want[surface.KindCluster] = []uint32{uint32(id)}
			} else {
				for bit := range 32 {
					if x := uint32(1) << bit; f.Features&x != 0 {
						want[surface.KindFeature] = append(want[surface.KindFeature], x)
					}
				}
				want[surface.KindAttribute] = plainIDs(f.Attributes)
				want[surface.KindCommand] = plainIDs(f.RequestCommands)
				want[surface.KindEvent] = plainIDs(f.Events)
			}
			for _, k := range []surface.Kind{surface.KindCluster, surface.KindFeature, surface.KindAttribute, surface.KindCommand, surface.KindEvent} {
				if !slices.Equal(got[k], want[k]) {
					t.Errorf("Matter %s, cluster 0x%04X, %v: %X, want %X", p.Line(), id, k, got[k], want[k])
				}
			}
			if none := VersionDecisions(nil, "lamp", servers); none != nil {
				t.Errorf("without a version: %v", none)
			}
		}
	}
}
