// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestAttributeValueReader_BindingAppend pins the list-append write of
// Binding (0x001E/0x0000): the appended entry decodes into the element type
// of the server's own fabric-filtered list, which the dispatcher appends it
// to (endpoint appendListValue), and the server takes the merged list — as
// matter.js applies a ListIndex-null write to the current value. A
// controller that writes a Binding list as a replace and appends (the Go
// controller does) sends each entry so; an entry decoded to the generated
// list type is not the server's type, and appendListValue answers it
// CONSTRAINT_ERROR.
func TestAttributeValueReader_BindingAppend(t *testing.T) {
	t.Parallel()
	item := im.ConcreteAttributePath{HasCluster: true, HasAttribute: true, Cluster: bindingdef.ClusterID, Attribute: bindingdef.AttrBinding, ListAppend: true}
	node, ep, cl := datatype.NodeID(0x1122334455667788), datatype.EndpointNumber(2), datatype.ClusterID(6)
	enc := tlv.NewEncoder()
	bindingdef.TargetStruct{Node: &node, Endpoint: &ep, Cluster: &cl}.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dec := tlv.NewDecoder(b)
	av, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(item, advanceToContent(t, dec), dec)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := av.Value.([]bindingdef.TargetStruct)
	if !ok || len(got) != 1 || *got[0].Node != node || *got[0].Endpoint != ep || *got[0].Cluster != cl {
		t.Fatalf("append item decoded %#v", av.Value)
	}
	srv := mustNew(mattercore.NewBinding(mattercore.BindingConfig{Version: versiontest.Profile()}))
	srv.SetFabricSource(endpointtest.EveryFabric)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	current, ok := srv.MatterRead(ctx, bindingdef.AttrBinding)
	if !ok || reflect.TypeOf(current) != reflect.TypeOf(av.Value) {
		t.Fatalf("the server's list is %T, the appended entry %T: the dispatcher cannot append it", current, av.Value)
	}
	if _, err := srv.MatterWrite(im.WithListAppendWrite(ctx), bindingdef.AttrBinding, got); err != nil {
		t.Fatalf("the server refused the appended entry: %v", err)
	}
	if e := srv.Entries(); len(e) != 1 || e[0].FabricIndex != 1 || *e[0].Node != node {
		t.Fatalf("entries after the append %+v", e)
	}
}
