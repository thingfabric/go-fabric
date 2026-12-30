// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

type (
	// ownedInner is a structure with a field 254 of its own inside an entry.
	ownedInner struct {
		V           uint8
		FabricIndex datatype.FabricIndex
	}
	ownedOuter struct {
		Inner       ownedInner
		FabricIndex datatype.FabricIndex
	}
)

func decodeOwnedOuter(n spec.Node) (ownedOuter, error) {
	var v ownedOuter
	inner := func(n spec.Node) (ownedInner, error) {
		var v ownedInner
		return v, spec.DecodeFields(n, "Inner", spec.Bind(0, "V", true, &v.V, spec.DecodeUint[uint8](8)), spec.BindFabricIndex(&v.FabricIndex))
	}
	err := spec.DecodeFields(n, "Outer", spec.Bind(0, "Inner", true, &v.Inner, inner), spec.BindFabricIndex(&v.FabricIndex))
	return v, err
}

// ownedCluster is a vendor cluster whose definition marks its lists as fabric-scoped,
// fabric-sensitive and not at all, by attribute id.
var ownedCluster = func() *spec.Cluster {
	c := &spec.Cluster{ID: 0xFFF1FC25, Name: "Owned", Revision: 1}
	for id, fabric := range []spec.FabricAccess{spec.FabricScoped, spec.FabricSensitive, spec.FabricUnaware} {
		c.Attributes = append(c.Attributes, spec.Attribute{
			ID: datatype.AttributeID(id), Name: fmt.Sprintf("List%d", id), //nolint:gosec // three ids
			Type:        spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Name: "Outer", Kind: spec.KindStruct}}},
			Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory},
			Access:      spec.Access{RW: spec.RWReadWrite, Fabric: fabric},
			Decode:      func(n spec.Node) (any, error) { return spec.DecodeList(decodeOwnedOuter)(n) },
		})
	}
	return c
}()

// ownedServer states the scope of its lists itself, the unmarked one's included.
type ownedServer struct{ *scopedRecorder }

func (s ownedServer) MatterDescribe() contract.ClusterDescription {
	d := s.scopedRecorder.MatterDescribe()
	d.FabricScopes = map[datatype.AttributeID]contract.FabricScope{s.attr: {}}
	return d
}

// TestWrittenFabricIndexIsNeverTheClients: the FabricIndex a client writes
// reaches no server, in a structure inside an entry either and whether the
// definition or only the server's description scopes the attribute. The
// dispatcher sets the entry's own; the one further in is of no fabric.
func TestWrittenFabricIndexIsNeverTheClients(t *testing.T) {
	t.Parallel()
	spec.Register(ownedCluster)
	for i := range ownedCluster.Attributes {
		a := &ownedCluster.Attributes[i]
		for _, add := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/append=%v", a.Name, add), func(t *testing.T) {
				t.Parallel()
				path := attrPath(ownedCluster.ID, a.ID)
				path.HasListIndex, path.ListAppend = add, add
				write := func(enc *tlv.Encoder) {
					if !add {
						enc.StartArray(tlv.AnonymousTag())
						defer func() { _ = enc.EndContainer() }()
					}
					enc.StartStruct(tlv.AnonymousTag())
					enc.StartStruct(tlv.ContextTag(0))
					enc.PutUint(tlv.ContextTag(0), 5)
					enc.PutUint(tlv.ContextTag(254), 1)
					_ = enc.EndContainer()
					enc.PutUint(tlv.ContextTag(254), 1)
					_ = enc.EndContainer()
				}
				srv := ownedServer{&scopedRecorder{scopedAttr: scopedAttr{ownedCluster.ID, a.ID}, empty: []ownedOuter{}}}
				if st := writeAs(onFabric2, srv, path, writeValueOf(t, path, write)); st != contract.StatusSuccess || len(srv.writes) != 1 {
					t.Fatalf("%s, %d writes", st, len(srv.writes))
				}
				got, ok := srv.writes[0].([]ownedOuter)
				if want := (ownedOuter{Inner: ownedInner{V: 5}, FabricIndex: 2}); !ok || len(got) != 1 || got[0] != want {
					t.Errorf("the server was handed %T %+v, want %+v", srv.writes[0], srv.writes[0], want)
				}

				if add {
					return // wire.AttributeValueReader reads a whole value only
				}
				enc := tlv.NewEncoder()
				write(enc)
				b, err := enc.Bytes()
				if err != nil {
					t.Fatal(err)
				}
				dec := tlv.NewDecoder(b)
				v, err := wire.AttributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, advanceToContent(t, dec), dec)
				if err != nil {
					t.Fatal(err)
				}
				if l, ok := v.Value.([]ownedOuter); !ok || len(l) != 1 || l[0] != (ownedOuter{Inner: ownedInner{V: 5}}) {
					t.Errorf("wire.AttributeValueReader read %T %+v, want no fabric in it", v.Value, v.Value)
				}
			})
		}
	}
}
