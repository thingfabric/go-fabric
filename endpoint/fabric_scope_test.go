// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// scopeServer serves one list attribute and declares the scope it is
// given, if any.
type scopeServer struct {
	cluster  datatype.ClusterID
	attr     datatype.AttributeID
	declared *contract.FabricScope
}

func (s scopeServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	if attr == s.attr {
		return []uint8{}, true
	}
	return nil, false
}

func (scopeServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (scopeServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s scopeServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         s.cluster,
		Attributes: []datatype.AttributeID{s.attr},
	}
}

// declaringServer is a scopeServer that is a contract.ClusterDescription.
type declaringServer struct{ scopeServer }

// MatterDescribe implements [contract.ClusterServer].
func (s declaringServer) MatterDescribe() contract.ClusterDescription {
	d := s.scopeServer.MatterDescribe()
	if s.declared != nil {
		d.FabricScopes = map[datatype.AttributeID]contract.FabricScope{s.attr: *s.declared}
	}
	return d
}

// TestReadOneAttachesTheScopeOnARequest: a request's read of a
// fabric-scoped attribute carries its scope — from the generated table for
// a cluster of the snapshot, whatever the server declares, and from the
// server's declaration for a cluster outside it — with the request's
// fabric and filter; a read with no request behind it, and an attribute
// that is not fabric-scoped, carry none.
func TestReadOneAttachesTheScopeOnARequest(t *testing.T) {
	t.Parallel()
	request := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	path := func(srv contract.ClusterServer, attr datatype.AttributeID) im.ConcreteAttributePath {
		return im.ConcreteAttributePath{Endpoint: 1, Cluster: srv.MatterDescribe().ID, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 1}
	vendor := contract.FabricScope{Sensitive: true, Fields: []uint32{4}}
	for _, c := range []struct {
		name string
		srv  contract.ClusterServer
		ctx  context.Context
		want *im.FabricScope
	}{
		{"standard cluster, host server", scopeServer{cluster: 0x0065, attr: 0x0000}, request, &im.FabricScope{Fabric: 3, Filtered: true, Fields: []uint32{2}}},
		{"standard cluster, a declaration that drops it", declaringServer{scopeServer{0x0065, 0x0000, nil}}, request, &im.FabricScope{Fabric: 3, Filtered: true, Fields: []uint32{2}}},
		{"standard cluster, a declaration that adds one", declaringServer{scopeServer{0x0006, 0x0000, &vendor}}, request, nil},
		{"standard cluster, a manufacturer-specific attribute, declared", declaringServer{scopeServer{0x0006, 0xFFF10000, &vendor}}, request, &im.FabricScope{Fabric: 3, Filtered: true, Sensitive: true, Fields: []uint32{4}}},
		{"standard cluster, a manufacturer-specific attribute, undeclared", scopeServer{cluster: 0x0006, attr: 0xFFF10000}, request, nil},
		{"vendor cluster, declared", declaringServer{scopeServer{0xFFF1FC01, 0x0001, &vendor}}, request, &im.FabricScope{Fabric: 3, Filtered: true, Sensitive: true, Fields: []uint32{4}}},
		{"vendor cluster, undeclared", scopeServer{cluster: 0xFFF1FC01, attr: 0x0001}, request, nil},
		{"the node's own read", scopeServer{cluster: 0x0065, attr: 0x0000}, contract.WithSubject(context.Background(), contract.InternalSubject()), nil},
	} {
		var a uint32
		switch s := c.srv.(type) {
		case scopeServer:
			a = uint32(s.attr)
		case declaringServer:
			a = uint32(s.attr)
		}
		res := NewTopologyDispatcher(makeTopology()).readOne(c.ctx, ep, c.srv, path(c.srv, datatype.AttributeID(a)))
		if res.Status != contract.StatusSuccess {
			t.Fatalf("%s: status %v", c.name, res.Status)
		}
		got := res.FabricScope
		if (got == nil) != (c.want == nil) || got != nil && (got.Fabric != c.want.Fabric || got.Filtered != c.want.Filtered || got.Sensitive != c.want.Sensitive || !slices.Equal(got.Fields, c.want.Fields)) {
			t.Errorf("%s: scope %+v, want %+v", c.name, got, c.want)
		}
	}
	// The scope is the result's own: editing it leaves the declaration as
	// it was.
	srv := declaringServer{scopeServer{0xFFF1FC01, 0x0001, &vendor}}
	NewTopologyDispatcher(makeTopology()).readOne(request, ep, srv, path(srv, 0x0001)).FabricScope.Fields[0] = 9
	if vendor.Fields[0] != 4 {
		t.Error("a result's scope shares the declaration's Fields")
	}
}

// TestSpecInstanceDeclaresItsDefinitionsScope: specserver.Elements declares the
// scope its definition states — an "S" list Sensitive, an "F" list with
// the entry's fabric-sensitive fields — and nothing for any other
// attribute. For a generated definition it is the generated table's
// (script/fabricscopecheck TestGeneratedDefinitionsDeclareTheTablesScope).
func TestSpecInstanceDeclaresItsDefinitionsScope(t *testing.T) {
	t.Parallel()
	entry := &spec.Struct{Name: "E", Fields: []spec.Field{
		{ID: 0, Name: "A", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}},
		{ID: 1, Name: "B", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}, FabricSensitive: true},
		{ID: 254, Name: "FabricIndex", Type: spec.Type{Name: "FabricIndex", Kind: spec.KindUint, Bits: 8}},
	}}
	list := spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Name: "entry", Type: spec.Type{Name: "E", Kind: spec.KindStruct, Struct: entry}}}
	def := &spec.Cluster{ID: 0xFFF1FC02, Name: "Vendor", Revision: 1, Attributes: []spec.Attribute{
		{ID: 0x0000, Name: "Scoped", Type: list, Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory}, Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView, Fabric: spec.FabricScoped}},
		{ID: 0x0001, Name: "Sensitive", Type: list, Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory}, Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView, Fabric: spec.FabricSensitive}},
		{ID: 0x0002, Name: "Plain", Type: list, Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory}, Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView}},
	}}
	inst, err := specserver.NewElements(def, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := inst.MatterDescribe().FabricScopes[0x0000]; !ok || s.Sensitive || !slices.Equal(s.Fields, []uint32{1}) {
		t.Errorf("Scoped: %+v %v", s, ok)
	}
	if s, ok := inst.MatterDescribe().FabricScopes[0x0001]; !ok || !s.Sensitive || !slices.Equal(s.Fields, []uint32{1}) {
		t.Errorf("Sensitive: %+v %v", s, ok)
	}
	for _, attr := range []uint32{0x0002, 0x0009} {
		if s, ok := inst.MatterDescribe().FabricScopes[datatype.AttributeID(attr)]; ok {
			t.Errorf("0x%04X: declared %+v", attr, s)
		}
	}
}
