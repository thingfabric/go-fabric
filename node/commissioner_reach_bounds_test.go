// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"encoding/hex"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestCommissionerListsAreChecked: the Fabrics and the NOCs of a commissioner
// are taken only when every entry is of a fabric and has a root public key, or
// certificates, of the length one has.
func TestCommissionerListsAreChecked(t *testing.T) {
	t.Parallel()
	reported := func(v spec.Encodable) spec.Node {
		t.Helper()
		enc := tlv.NewEncoder()
		v.EncodeTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		return spec.Received(n, spec.InReport)
	}
	key, good := make([]byte, 65), opcreds.FabricDescriptorStruct{RootPublicKey: make([]byte, 65), FabricIndex: 1}
	for name, c := range map[string]struct {
		second opcreds.FabricDescriptorStruct
		ok     bool
	}{
		"whole":     {opcreds.FabricDescriptorStruct{RootPublicKey: key, FabricIndex: 254}, true},
		"index 255": {opcreds.FabricDescriptorStruct{RootPublicKey: key, FabricIndex: 255}, false},
		"short key": {opcreds.FabricDescriptorStruct{RootPublicKey: key[1:], FabricIndex: 2}, false},
	} {
		got, err := commissionerFabrics(reported(spec.List[opcreds.FabricDescriptorStruct]{good, c.second}))
		if (err == nil) != c.ok || c.ok && len(got) != 2 || !c.ok && got != nil {
			t.Errorf("Fabrics, %s: %d entries, %v", name, len(got), err)
		}
	}
	cert, long := make([]byte, 400), make([]byte, 401)
	for name, c := range map[string]struct {
		entry opcreds.NOCStruct
		ok    bool
	}{
		"whole":     {opcreds.NOCStruct{Noc: cert, Icac: spec.ValueOf(cert), FabricIndex: 1}, true},
		"no ICAC":   {opcreds.NOCStruct{Noc: cert, Icac: spec.NullOf[[]byte](), FabricIndex: 1}, true},
		"index 255": {opcreds.NOCStruct{Noc: cert, Icac: spec.ValueOf(cert), FabricIndex: 255}, false},
		"long NOC":  {opcreds.NOCStruct{Noc: long, Icac: spec.ValueOf(cert), FabricIndex: 1}, false},
		"long ICAC": {opcreds.NOCStruct{Noc: cert, Icac: spec.ValueOf(long), FabricIndex: 1}, false},
	} {
		got, err := commissionerNOCs(reported(spec.List[opcreds.NOCStruct]{c.entry}))
		if (err == nil) != c.ok || c.ok && len(got) != 1 || !c.ok && got != nil {
			t.Errorf("NOCs, %s: %d entries, %v", name, len(got), err)
		}
	}
	for name, n := range map[string]spec.Node{
		"no list":          {El: tlv.Element{Type: tlv.TypeNull}},
		"no index, a list": reported(spec.List[opcreds.NOCStruct]{{Noc: cert, Icac: spec.ValueOf(cert)}}),
	} {
		if name != "no list" {
			entry := &n.Children[0]
			entry.Children = entry.Children[:len(entry.Children)-1]
		}
		if got, err := commissionerNOCs(n); err == nil {
			t.Errorf("%s: %+v, want an error", name, got)
		}
		if got, err := commissionerFabrics(n); err == nil {
			t.Errorf("%s: %+v, want an error", name, got)
		}
	}
}

// TestStoredValueIsHeldToTheModel: a value a server stored is held to its
// attribute's constraints when it is restored, whatever came of the same bytes
// from a peer.
func TestStoredValueIsHeldToTheModel(t *testing.T) {
	t.Parallel()
	a := acldef.Definition(versiontest.Profile()).Attribute(acldef.AttrExtension)
	for length, ok := range map[int]bool{128: true, 129: false} {
		enc := tlv.NewEncoder()
		spec.List[acldef.AccessControlExtensionStruct]{{Data: make([]byte, length), FabricIndex: 1}}.EncodeTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		if v, _, err := decodeNonVolatile(a, hex.EncodeToString(b)); (err == nil) != ok {
			t.Errorf("%d bytes: %+v, %v", length, v, err)
		}
	}
}
