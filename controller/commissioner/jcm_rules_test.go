// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package commissioner

import (
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestJCMParseRefusals: the refusals of the parse (connectedhomeip
// jcm/DeviceCommissioner.cpp:87-328 at 043d5633) — a null
// AdministratorFabricIndex, a VID Verification Statement, a fabric
// without an ICAC, no matching root.
func TestJCMParseRefusals(t *testing.T) {
	anon := tlv.AnonymousTag()
	edit := func(f *jfbFabric, path uint32, n func(t *testing.T) spec.Node) func(t *testing.T) error {
		return func(t *testing.T) error {
			t.Helper()
			tr, _ := newTrust(t, &delegate{})
			r := f.report(t)
			for i := range r.Attributes {
				if r.Attributes[i].Path.Attribute == datatype.AttributeID(path) && (datatype.AttributeID(path) != jfadef.AttrAdministratorFabricIndex || r.Attributes[i].Path.Cluster == jfadef.ClusterID) {
					r.Attributes[i].Value = n(t)
				}
			}
			return tr.parse(r)
		}
	}
	f := newJFBFabric(t)
	cases := map[string]func(t *testing.T) error{
		"null AdministratorFabricIndex": edit(f, uint32(jfadef.AttrAdministratorFabricIndex), func(t *testing.T) spec.Node {
			t.Helper()
			return nodeOf(t, func(e *tlv.Encoder) { e.PutNull(anon) })
		}),
		"VID Verification Statement": edit(f, uint32(opcredsdef.AttrFabrics), func(t *testing.T) spec.Node {
			t.Helper()
			st := make([]byte, 85)
			return nodeOf(t, func(e *tlv.Encoder) {
				spec.List[opcredsdef.FabricDescriptorStruct]{{RootPublicKey: f.rootPub, VendorId: f.vendorID, FabricId: f.fabricID, FabricIndex: datatype.FabricIndex(f.index), VidVerificationStatement: &st}}.EncodeTLV(e, anon)
			})
		}),
		"no ICAC": edit(f, uint32(opcredsdef.AttrNocs), func(t *testing.T) spec.Node {
			t.Helper()
			n := opcredsdef.NOCStruct{Noc: f.noc, FabricIndex: datatype.FabricIndex(f.index)}
			n.Icac.Null = true
			return nodeOf(t, func(e *tlv.Encoder) { spec.List[opcredsdef.NOCStruct]{n}.EncodeTLV(e, anon) })
		}),
		"another root": edit(f, uint32(opcredsdef.AttrTrustedRootCertificates), func(t *testing.T) spec.Node {
			t.Helper()
			other := newJFBFabric(t)
			return nodeOf(t, func(e *tlv.Encoder) { e.StartArray(anon); e.PutOctets(anon, other.rcac); _ = e.EndContainer() })
		}),
	}
	for name, run := range cases {
		if err := run(t); !errors.Is(err, errJCMParse) {
			t.Errorf("%s: %v, want errJCMParse", name, err)
		}
	}
}

// TestJCMVerifyAdministratorInformation: the administrator CAT is
// required (DeviceCommissioner.cpp:383-390).
func TestJCMVerifyAdministratorInformation(t *testing.T) {
	tr, f := newTrust(t, &delegate{})
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	if r, _ := tr.verifyAdministratorInformation(t.Context()); r != jcm.Success {
		t.Fatalf("with the CAT: %s", r)
	}
	tr.info.AdminNOC = slices.Clone(tr.info.AdminICAC) // an ICAC carries no CAT
	if r, _ := tr.verifyAdministratorInformation(t.Context()); r != jcm.InvalidAdministratorCAT {
		t.Fatalf("without the CAT: %s", r)
	}
	tr.info.AdminEndpointID = jcm.InvalidEndpointID
	if r, _ := tr.verifyAdministratorInformation(t.Context()); r != jcm.InvalidAdministratorEndpointID {
		t.Fatalf("invalid endpoint: %s", r)
	}
	tr.opts.Consent = nil
	if r, _ := tr.askUserForConsent(t.Context()); r != jcm.TrustVerificationDelegateNotSet {
		t.Fatalf("no consent: %s", r)
	}
}
