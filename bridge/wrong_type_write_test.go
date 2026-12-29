// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestScalarOfAnotherTypeIsUndecodable: a scalar of another TLV type than
// the attribute's — a string, a boolean or a signed integer to an unsigned
// attribute — and an array element with a tag are undecodable, so the
// write interaction ends with FAILURE, as matter.js's TlvNumber /
// TlvString / TlvBoolean / TlvArray throw for them. A value of the right
// type, in or out of range, and a null to a nullable attribute stay on the
// path.
func TestScalarOfAnotherTypeIsUndecodable(t *testing.T) {
	t.Parallel()
	onLevel := attrPath(lvldef.ClusterID, lvldef.AttrOnLevel)
	for name, build := range map[string]func(*tlv.Encoder){
		"a string":         func(enc *tlv.Encoder) { enc.PutUTF8(tlv.AnonymousTag(), "x") },
		"a boolean":        func(enc *tlv.Encoder) { enc.PutBool(tlv.AnonymousTag(), true) },
		"a signed integer": func(enc *tlv.Encoder) { enc.PutInt(tlv.AnonymousTag(), 5) },
		"a float":          func(enc *tlv.Encoder) { enc.PutFloat32(tlv.AnonymousTag(), 5) },
	} {
		if av := writeValueOf(t, onLevel, build); !im.IsUndecodable(av) {
			t.Errorf("OnLevel written %s: decoded to %#v, want undecodable", name, av.Value)
		}
	}
	for name, build := range map[string]func(*tlv.Encoder){
		"5":    func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 5) },
		"300":  func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 300) },
		"null": func(enc *tlv.Encoder) { enc.PutNull(tlv.AnonymousTag()) },
	} {
		if av := writeValueOf(t, onLevel, build); im.IsUndecodable(av) {
			t.Errorf("OnLevel written %s: undecodable, want it on the path", name)
		}
	}
	// A null to a non-nullable scalar is undecodable too: matter.js decodes
	// a write with the attribute's TLV schema (#decodeWithSchema,
	// AttributeWriteResponse.ts:436 at 2fc8945be, and for a list entry
	// #decodeWithSchema, AttributeWriteResponse.ts:455), which is
	// nullable only when the attribute is (TlvNullable,
	// TlvOfModel.ts:242-244), and its TlvNumber throws on the null before
	// any validation (UnexpectedDataError, TlvNumber.ts:124-132), ending the
	// write interaction with FAILURE.
	offTransition := attrPath(lvldef.ClusterID, lvldef.AttrOnOffTransitionTime)
	if av := writeValueOf(t, offTransition, func(enc *tlv.Encoder) { enc.PutNull(tlv.AnonymousTag()) }); !im.IsUndecodable(av) {
		t.Errorf("OnOffTransitionTime (not nullable) written null: decoded to %#v, want undecodable", av.Value)
	}
	// An array whose one element, a structure, carries context tag 1 (the
	// encoder refuses to write it, so the bytes are spelled out).
	dec := tlv.NewDecoder([]byte{0x16, 0x35, 0x01, 0x18, 0x18})
	open, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	tagged, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(attrPath(bindingdef.ClusterID, bindingdef.AttrBinding), open, dec)
	if err != nil {
		t.Fatal(err)
	}
	if !im.IsUndecodable(tagged) {
		t.Errorf("Binding with a tagged array element: decoded to %#v, want undecodable", tagged.Value)
	}
}

// TestNoWrongTypeFromTheWireReachesACoreServer: a value of another TLV type than
// the attribute's does not reach the writable attributes whose cluster/core
// server tells a wrong Go type, so INVALID_DATA_TYPE is an answer to the host
// alone: written to a scalar it is undecodable, written to a list it is that or
// the definition's CONSTRAINT_ERROR, which the dispatcher answers before the
// server runs.
func TestNoWrongTypeFromTheWireReachesACoreServer(t *testing.T) {
	t.Parallel()
	builds := map[string]func(*tlv.Encoder){
		"unsigned": func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 5) },
		"signed":   func(enc *tlv.Encoder) { enc.PutInt(tlv.AnonymousTag(), 5) },
		"boolean":  func(enc *tlv.Encoder) { enc.PutBool(tlv.AnonymousTag(), true) },
		"float":    func(enc *tlv.Encoder) { enc.PutFloat32(tlv.AnonymousTag(), 5) },
		"string":   func(enc *tlv.Encoder) { enc.PutUTF8(tlv.AnonymousTag(), "x") },
		"octets":   func(enc *tlv.Encoder) { enc.PutOctets(tlv.AnonymousTag(), []byte{1}) },
		"null":     func(enc *tlv.Encoder) { enc.PutNull(tlv.AnonymousTag()) },
		"struct": func(enc *tlv.Encoder) {
			enc.StartStruct(tlv.AnonymousTag())
			_ = enc.EndContainer()
		},
		"array": func(enc *tlv.Encoder) {
			enc.StartArray(tlv.AnonymousTag())
			_ = enc.EndContainer()
		},
	}
	for name, a := range map[string]struct {
		path im.ConcreteAttributePath
		own  string
	}{
		"BasicInformation.NodeLabel":              {attrPath(basicdef.ClusterID, basicdef.AttrNodeLabel), "string"},
		"BasicInformation.Location":               {attrPath(basicdef.ClusterID, basicdef.AttrLocation), "string"},
		"BridgedDeviceBasicInformation.NodeLabel": {attrPath(bdbidef.ClusterID, bdbidef.AttrNodeLabel), "string"},
		"NetworkCommissioning.InterfaceEnabled":   {attrPath(netcommdef.ClusterID, netcommdef.AttrInterfaceEnabled), "boolean"},
		"GeneralCommissioning.Breadcrumb":         {attrPath(gencommdef.ClusterID, gencommdef.AttrBreadcrumb), "unsigned"},
		"Identify.IdentifyTime":                   {attrPath(identifydef.ClusterID, identifydef.AttrIdentifyTime), "unsigned"},
		"AccessControl.Acl":                       {attrPath(acldef.ClusterID, acldef.AttrAcl), "array"},
		"AccessControl.Extension":                 {attrPath(acldef.ClusterID, acldef.AttrExtension), "array"},
		"GroupKeyManagement.GroupKeyMap":          {attrPath(gkmdef.ClusterID, gkmdef.AttrGroupKeyMap), "array"},
		"Binding.Binding":                         {attrPath(bindingdef.ClusterID, bindingdef.AttrBinding), "array"},
	} {
		for kind, build := range builds {
			if kind == a.own {
				continue
			}
			av := writeValueOf(t, a.path, build)
			if im.IsUndecodable(av) {
				continue
			}
			v := av.Value
			if av.IsNull {
				v = nil
			}
			err := specserver.CheckWrite(spec.DefinitionsOf(versiontest.Profile()).Cluster(a.path.Cluster), 0, a.path.Attribute, v, nil)
			if a.own != "array" || specserver.StatusOf(err) != contract.StatusConstraintError {
				t.Errorf("%s written as %s: decoded to %#v, which the definition answers %v", name, kind, av.Value, err)
			}
		}
	}
}
