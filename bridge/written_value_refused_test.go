// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"reflect"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// writeValueOf decodes the attribute value build encodes, as the write
// path does.
func writeValueOf(t *testing.T, path im.ConcreteAttributePath, build func(enc *tlv.Encoder)) im.AttributeValue {
	t.Helper()
	enc := tlv.NewEncoder()
	build(enc)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dec := tlv.NewDecoder(b)
	el, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	av, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, el, dec)
	if err != nil {
		t.Fatalf("attributeValueReader: %v", err)
	}
	return av
}

func attrPath(cluster datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: 1, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// TestContainerWrittenToAScalarIsRefused: a structure or
// list written to a scalar attribute is not a null: it decodes to a value
// the definition refuses, for a nullable attribute as for another.
func TestContainerWrittenToAScalarIsRefused(t *testing.T) {
	t.Parallel()
	for _, attr := range []datatype.AttributeID{lvldef.AttrOnLevel, lvldef.AttrOptions} {
		for name, build := range map[string]func(*tlv.Encoder){
			"struct": func(enc *tlv.Encoder) {
				enc.StartStruct(tlv.AnonymousTag())
				enc.PutUint(tlv.ContextTag(0), 1)
				_ = enc.EndContainer()
			},
			"array": func(enc *tlv.Encoder) {
				enc.StartArray(tlv.AnonymousTag())
				enc.PutUint(tlv.AnonymousTag(), 1)
				_ = enc.EndContainer()
			},
		} {
			av := writeValueOf(t, attrPath(lvldef.ClusterID, attr), build)
			if av.IsNull || av.Value == nil {
				t.Errorf("attr 0x%04X, %s: decoded to a null (%+v)", attr, name, av)
				continue
			}
			if !im.IsUndecodable(av) {
				t.Errorf("attr 0x%04X, %s: decoded to %T, want an undecodable value", attr, name, av.Value)
			}
		}
	}
	// A list-append item of a primitive list that is a container is
	// refused the same way, not appended as a nil element.
	p := attrPath(0xFFF1FC07, 0)
	p.ListAppend = true
	av := writeValueOf(t, p, func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		_ = enc.EndContainer()
	})
	if !im.IsUndecodable(av) {
		t.Errorf("append item: decoded to %#v, want an undecodable value", av.Value)
	}
}

// TestAccessControlWritesDecodeThroughTheirDefinitions:
// AccessControl.ACL, .Extension and GroupKeyManagement.GroupKeyMap
// decode through their generated definitions: a well-formed list decodes
// to the cluster's types, each entry of no fabric until the dispatcher sets
// the writer's; an over-wide integer, a mistyped
// field and a list element that is not a struct are refused whole —
// never cut to width, read as 0 or dropped.
func TestAccessControlWritesDecodeThroughTheirDefinitions(t *testing.T) {
	t.Parallel()
	acl := attrPath(0x001F, 0x0000)
	entry := func(enc *tlv.Encoder, privilege uint64, subject, target func(*tlv.Encoder)) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(1), privilege)
		enc.PutUint(tlv.ContextTag(2), 2)
		enc.StartArray(tlv.ContextTag(3))
		subject(enc)
		_ = enc.EndContainer()
		enc.StartArray(tlv.ContextTag(4))
		target(enc)
		_ = enc.EndContainer()
		enc.PutUint(tlv.ContextTag(254), 3)
		_ = enc.EndContainer()
	}
	okSubject := func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 0x1122) }
	okTarget := func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(0), 6)
		enc.PutNull(tlv.ContextTag(1))
		enc.PutNull(tlv.ContextTag(2))
		_ = enc.EndContainer()
	}
	list := func(entries ...func(*tlv.Encoder)) func(*tlv.Encoder) {
		return func(enc *tlv.Encoder) {
			enc.StartArray(tlv.AnonymousTag())
			for _, e := range entries {
				e(enc)
			}
			_ = enc.EndContainer()
		}
	}

	good := writeValueOf(t, acl, list(func(enc *tlv.Encoder) { entry(enc, 5, okSubject, okTarget) }))
	cl := datatype.ClusterID(6)
	want := []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x1122}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{Cluster: spec.ValueOf(cl), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}})}}
	if !reflect.DeepEqual(good.Value, want) {
		t.Errorf("a well-formed ACL decoded to %#v, want %#v", good.Value, want)
	}

	refused := map[string]func(*tlv.Encoder){
		"privilege 0x0105": list(func(enc *tlv.Encoder) { entry(enc, 0x0105, okSubject, okTarget) }),
		"a string subject": list(func(enc *tlv.Encoder) {
			entry(enc, 5, func(enc *tlv.Encoder) { enc.PutUTF8(tlv.AnonymousTag(), "x") }, okTarget)
		}),
		"a string target cluster": list(func(enc *tlv.Encoder) {
			entry(enc, 5, okSubject, func(enc *tlv.Encoder) {
				enc.StartStruct(tlv.AnonymousTag())
				enc.PutUTF8(tlv.ContextTag(0), "x")
				enc.PutNull(tlv.ContextTag(1))
				enc.PutNull(tlv.ContextTag(2))
				_ = enc.EndContainer()
			})
		}),
		"an element that is not a struct": list(
			func(enc *tlv.Encoder) { entry(enc, 5, okSubject, okTarget) },
			func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 7) },
		),
	}
	// A wrong type is undecodable (the interaction ends with FAILURE); an
	// integer of the right type beyond its width is refused on the path.
	for name, build := range refused {
		av := writeValueOf(t, acl, build)
		_, constraint := av.Value.(undecodedValue)
		switch {
		case name == "privilege 0x0105" && !constraint:
			t.Errorf("ACL with %s: decoded to %#v, want it refused on the path", name, av.Value)
		case name != "privilege 0x0105" && !im.IsUndecodable(av):
			t.Errorf("ACL with %s: decoded to %#v, want it undecodable", name, av.Value)
		}
	}

	ext := writeValueOf(t, attrPath(0x001F, 0x0001), list(func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutOctets(tlv.ContextTag(1), []byte{1, 2})
		_ = enc.EndContainer()
	}, func(enc *tlv.Encoder) { enc.PutBool(tlv.AnonymousTag(), true) }))
	if !im.IsUndecodable(ext) {
		t.Errorf("Extension with a non-struct element: decoded to %#v", ext.Value)
	}
	gkm := writeValueOf(t, attrPath(0x003F, 0x0000), list(func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(1), 0x10001)
		enc.PutUint(tlv.ContextTag(2), 1)
		_ = enc.EndContainer()
	}))
	if _, undecoded := gkm.Value.(undecodedValue); !undecoded {
		t.Errorf("GroupKeyMap with GroupId 0x10001: decoded to %#v", gkm.Value)
	}
	gkmOK := writeValueOf(t, attrPath(0x003F, 0x0000), list(func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(1), 0x0101)
		enc.PutUint(tlv.ContextTag(2), 7)
		_ = enc.EndContainer()
	}))
	if want := []gkmdef.GroupKeyMapStruct{{GroupId: 0x0101, GroupKeySetId: 7}}; !reflect.DeepEqual(gkmOK.Value, want) {
		t.Errorf("a well-formed GroupKeyMap decoded to %#v, want %#v", gkmOK.Value, want)
	}
}

// TestCoreListsDecodeAsTheirServersHoldThem: the lists the cluster/core servers
// keep as plain slices arrive as one, written whole and entry by entry — an
// append finds the server's own type; another cluster's list keeps the
// generated one.
func TestCoreListsDecodeAsTheirServersHoldThem(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		path im.ConcreteAttributePath
		want any
	}{
		"ACL":         {attrPath(acldef.ClusterID, acldef.AttrAcl), []acldef.AccessControlEntryStruct{}},
		"Extension":   {attrPath(acldef.ClusterID, acldef.AttrExtension), []acldef.AccessControlExtensionStruct{}},
		"GroupKeyMap": {attrPath(gkmdef.ClusterID, gkmdef.AttrGroupKeyMap), []gkmdef.GroupKeyMapStruct{}},
		"Binding":     {attrPath(bindingdef.ClusterID, bindingdef.AttrBinding), []bindingdef.TargetStruct{}},
		"LabelList":   {attrPath(userlabeldef.ClusterID, userlabeldef.AttrLabelList), spec.List[userlabeldef.LabelStruct]{}},
	} {
		whole := writeValueOf(t, c.path, func(enc *tlv.Encoder) { enc.StartArray(tlv.AnonymousTag()); _ = enc.EndContainer() })
		if reflect.TypeOf(whole.Value) != reflect.TypeOf(c.want) {
			t.Errorf("%s written whole: %T, want %T", name, whole.Value, c.want)
		}
	}
	c := attrPath(bindingdef.ClusterID, bindingdef.AttrBinding)
	c.ListAppend = true
	entry := writeValueOf(t, c, func(enc *tlv.Encoder) {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(1), 0x11)
		enc.PutUint(tlv.ContextTag(3), 1)
		_ = enc.EndContainer()
	})
	if l, ok := entry.Value.([]bindingdef.TargetStruct); !ok || len(l) != 1 {
		t.Errorf("one binding appended: %#v, want a plain list of it", entry.Value)
	}
}

// TestACLEmptyListsDecodeAsNull: an ACL entry's empty Subjects or Targets
// list decodes as the wire gave it — an empty list, or null — and the
// AccessControl server stores both as null, which matches every subject or
// target (cluster/core TestACLWriteEmptyListsStoreAsNull).
func TestACLEmptyListsDecodeAsNull(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{true, false} {
		av := writeValueOf(t, attrPath(acldef.ClusterID, acldef.AttrAcl), func(enc *tlv.Encoder) {
			enc.StartArray(tlv.AnonymousTag())
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUint(tlv.ContextTag(1), 5)
			enc.PutUint(tlv.ContextTag(2), 2)
			for _, tag := range []uint8{3, 4} {
				if empty {
					enc.StartArray(tlv.ContextTag(tag))
					_ = enc.EndContainer()
				} else {
					enc.PutNull(tlv.ContextTag(tag))
				}
			}
			enc.PutUint(tlv.ContextTag(254), 1)
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		})
		l, ok := av.Value.([]acldef.AccessControlEntryStruct)
		if !ok || len(l) != 1 {
			t.Fatalf("empty=%v: decoded to %#v", empty, av.Value)
		}
		if l[0].Subjects.Null == empty || len(l[0].Subjects.Value) != 0 || l[0].Targets.Null == empty || len(l[0].Targets.Value) != 0 {
			t.Errorf("empty=%v: Subjects %#v, Targets %#v; want both as the wire gave them", empty, l[0].Subjects, l[0].Targets)
		}
	}
}
