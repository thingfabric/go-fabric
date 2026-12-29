// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Joint Commissioning: a port of connectedhomeip
// src/controller/tests/jcm/TestJCMCommissioner.cpp at 043d5633 (7 TEST_F), by
// meaning. Its attribute cache is a read report of a device that administers
// the fabric JF-B (a 3-tier fabric of controller/ca, its NOC with the
// administrator CAT, on endpoint 1), its data model for the signing jfbSigner,
// its delegate the Progress and Consent of JointFabricOptions with an anchor
// lookup that returns the fabric's root.
package commissioner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/tlv"
)

const jfbAdminCAT uint32 = 0xFFFF_0001

// jfbFabric is the device's JF-B fabric (SetupForJFTests).
type jfbFabric struct {
	index           uint8
	fabricID        datatype.FabricID
	nodeID          datatype.NodeID
	vendorID        datatype.VendorID
	rcac, icac, noc []byte
	rootPub         []byte
	key             *ecdsa.PrivateKey
}

func newJFBFabric(t *testing.T) *jfbFabric {
	t.Helper()
	c, err := ca.New(context.Background(), ca.Config{IntermediateCA: true})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	f := &jfbFabric{index: 2, fabricID: 0x0B0B, nodeID: 0x2222, vendorID: 0xFFF1, rcac: c.RootCert(), icac: c.ICACCert(), rootPub: c.RootPublicKey(), key: key}
	if f.noc, err = c.GenerateNOC(context.Background(), pub, f.fabricID, f.nodeID, []uint32{jfbAdminCAT}); err != nil {
		t.Fatal(err)
	}
	return f
}

func nodeOf(t *testing.T, fn func(e *tlv.Encoder)) spec.Node {
	t.Helper()
	e := tlv.NewEncoder()
	fn(e)
	b, err := e.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// report is what the device reports (TestJCMCommissioner.cpp:117-178).
func (f *jfbFabric) report(t *testing.T) *interaction.Report {
	t.Helper()
	anon := tlv.AnonymousTag()
	attr := func(ep datatype.EndpointNumber, cluster datatype.ClusterID, id uint32, n spec.Node) interaction.AttributeData {
		return interaction.AttributeData{Path: im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: datatype.AttributeID(id), HasEndpoint: true, HasCluster: true, HasAttribute: true}, Value: n}
	}
	noc := opcredsdef.NOCStruct{Noc: f.noc, FabricIndex: datatype.FabricIndex(f.index)}
	noc.Icac.Value = f.icac
	return &interaction.Report{Version: versiontest.Profile(), Attributes: []interaction.AttributeData{
		attr(1, jfadef.ClusterID, uint32(jfadef.AttrAdministratorFabricIndex), nodeOf(t, func(e *tlv.Encoder) { e.PutUint(anon, uint64(f.index)) })),
		attr(0, opCredsCluster, uint32(opcredsdef.AttrTrustedRootCertificates), nodeOf(t, func(e *tlv.Encoder) {
			e.StartArray(anon)
			e.PutOctets(anon, f.rcac)
			_ = e.EndContainer()
		})),
		attr(0, opCredsCluster, uint32(opcredsdef.AttrFabrics), nodeOf(t, func(e *tlv.Encoder) {
			spec.List[opcredsdef.FabricDescriptorStruct]{{RootPublicKey: f.rootPub, VendorId: f.vendorID, FabricId: f.fabricID, NodeId: f.nodeID, FabricIndex: datatype.FabricIndex(f.index)}}.EncodeTLV(e, anon)
		})),
		attr(0, opCredsCluster, uint32(opcredsdef.AttrNocs), nodeOf(t, func(e *tlv.Encoder) { spec.List[opcredsdef.NOCStruct]{noc}.EncodeTLV(e, anon) })),
	}}
}

// jfbSigner is the device's SignVIDVerificationRequest on JF-B
// (TestJCMCommissioner.cpp:275-325) over the commissioning session's challenge.
type jfbSigner struct {
	f         *jfbFabric
	challenge []byte
}

func (s jfbSigner) SignVIDVerification(_ context.Context, fabricIndex datatype.FabricIndex, client []byte) (opcredsdef.SignVidVerificationResponse, []byte, error) {
	rcac, err := mattercert.Decode(s.f.rcac)
	if err != nil {
		return opcredsdef.SignVidVerificationResponse{}, nil, err
	}
	tbs, err := attestation.VendorBinding{RootPublicKey: rcac.PublicKey, FabricID: s.f.fabricID, VendorID: s.f.vendorID}.ToBeSigned(client, s.challenge, fabricIndex, nil)
	if err != nil {
		return opcredsdef.SignVidVerificationResponse{}, nil, err
	}
	d := sha256.Sum256(tbs)
	r, ss, err := ecdsa.Sign(rand.Reader, s.f.key, d[:])
	if err != nil {
		return opcredsdef.SignVidVerificationResponse{}, nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	return opcredsdef.SignVidVerificationResponse{FabricIndex: fabricIndex, FabricBindingVersion: 1, Signature: sig}, s.challenge, nil
}

// delegate is the host (TestJCMCommissioner.cpp:67-104).
type delegate struct {
	progress     int
	lastStage    jcm.Stage
	lastResult   jcm.Result
	asked        bool
	lookedUp     bool
	consent      bool
	lastVendorID datatype.VendorID
}

func (d *delegate) options() *JointFabricOptions {
	return &JointFabricOptions{
		Progress: func(_ context.Context, s jcm.Stage, r jcm.Result) { d.progress++; d.lastStage, d.lastResult = s, r },
		Consent: func(_ context.Context, info jcm.Info) (bool, error) {
			d.asked, d.lastVendorID = true, info.AdminVendorID
			return d.consent, nil
		},
		TrustAnchors: func(context.Context, datatype.VendorID, []byte) ([]byte, error) {
			d.lookedUp = true
			return nil, errLookup
		},
	}
}

var errLookup = jcm.ErrNoTrustAnchor

// newTrust is the fixture of TestJCMCommissioner.cpp:383-412: a commissioner trust verification
// over the JF-B device, the anchor lookup answering the fabric's root.
func newTrust(t *testing.T, d *delegate) (*jcmTrust, *jfbFabric) {
	t.Helper()
	f := newJFBFabric(t)
	challenge := make([]byte, 16)
	_, _ = rand.Read(challenge)
	opts := d.options()
	opts.TrustAnchors = func(context.Context, datatype.VendorID, []byte) ([]byte, error) {
		d.lookedUp = true
		return f.rcac, nil
	}
	return &jcmTrust{opts: opts, info: jcm.NewInfo(), signer: jfbSigner{f: f, challenge: challenge}}, f
}

// TestTrustVerificationStageFinishedProgressesThroughStages is
// TestJCMCommissioner.cpp:444-468.
func TestTrustVerificationStageFinishedProgressesThroughStages(t *testing.T) {
	d := &delegate{consent: true}
	tr, f := newTrust(t, d)
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	if err := tr.run(t.Context()); err != nil {
		t.Fatalf("the verification: %v", err)
	}
	if d.progress != 5 || d.lastStage != jcm.StageComplete || d.lastResult != jcm.Success || !d.asked || !d.lookedUp || d.lastVendorID != 0xFFF1 {
		t.Fatalf("delegate %+v", d)
	}
}

// TestTrustVerificationStageFinishedHandlesUserConsent is
// TestJCMCommissioner.cpp:470-487 (mShouldConsent = false), run from the
// first stage: four progress updates where connectedhomeip's, entered at
// the finished vendor id verification, counts two.
func TestTrustVerificationStageFinishedHandlesUserConsent(t *testing.T) {
	d := &delegate{consent: false}
	tr, f := newTrust(t, d)
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	if err := tr.run(t.Context()); err == nil {
		t.Fatal("a refused consent verified")
	}
	if !d.asked || d.progress != 4 || d.lastStage != jcm.StageAskingUserForConsent || d.lastResult != jcm.UserDeniedConsent {
		t.Fatalf("delegate %+v", d)
	}
}

// TestTrustVerificationStageFinishedHandlesError is
// TestJCMCommissioner.cpp:489-506 (mVerifyVendorIdError), run from the
// first stage — three progress updates for connectedhomeip's two — with the
// failure made by a fabric without its root, not by the delegate.
func TestTrustVerificationStageFinishedHandlesError(t *testing.T) {
	d := &delegate{consent: true}
	tr, f := newTrust(t, d)
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	tr.info.AdminRCAC = nil
	if err := tr.run(t.Context()); err == nil {
		t.Fatal("a fabric without a root verified")
	}
	if d.asked || d.progress != 3 || d.lastStage != jcm.StagePerformingVendorIDVerification || d.lastResult != jcm.VendorIDVerificationFailed {
		t.Fatalf("delegate %+v", d)
	}
}

// TestParseAdminFabricIndexAndEndpointId is
// TestJCMCommissioner.cpp:508-517.
func TestParseAdminFabricIndexAndEndpointId(t *testing.T) {
	tr, f := newTrust(t, &delegate{})
	if err := tr.parseAdminFabricIndexAndEndpointID(f.report(t)); err != nil {
		t.Fatal(err)
	}
	if tr.info.AdminFabricIndex != datatype.FabricIndex(f.index) || tr.info.AdminEndpointID != 1 {
		t.Fatalf("info %+v", tr.info)
	}
}

// TestParseOperationalCredentials is
// TestJCMCommissioner.cpp:519-540.
func TestParseOperationalCredentials(t *testing.T) {
	tr, f := newTrust(t, &delegate{})
	r := f.report(t)
	if err := tr.parseAdminFabricIndexAndEndpointID(r); err != nil {
		t.Fatal(err)
	}
	if err := tr.parseOperationalCredentials(r); err != nil {
		t.Fatal(err)
	}
	if len(tr.info.RootPublicKey) != 65 || tr.info.AdminVendorID != f.vendorID || tr.info.AdminFabricID != f.fabricID ||
		len(tr.info.AdminNOC) != len(f.noc) || len(tr.info.AdminICAC) != len(f.icac) {
		t.Fatalf("info %+v", tr.info)
	}
}

// TestParseTrustedRoot is TestJCMCommissioner.cpp:542-568.
func TestParseTrustedRoot(t *testing.T) {
	tr, f := newTrust(t, &delegate{})
	r := f.report(t)
	if err := tr.parseAdminFabricIndexAndEndpointID(r); err != nil {
		t.Fatal(err)
	}
	if err := tr.parseOperationalCredentials(r); err != nil {
		t.Fatal(err)
	}
	if err := tr.parseTrustedRoot(r); err != nil {
		t.Fatal(err)
	}
	if len(tr.info.AdminRCAC) != len(f.rcac) {
		t.Fatalf("RCAC of %d bytes", len(tr.info.AdminRCAC))
	}
}

// TestParseExtraCommissioningInfo is
// TestJCMCommissioner.cpp:570-590.
func TestParseExtraCommissioningInfo(t *testing.T) {
	tr, f := newTrust(t, &delegate{})
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	if tr.info.AdminFabricIndex != datatype.FabricIndex(f.index) || tr.info.AdminEndpointID != 1 || len(tr.info.RootPublicKey) != 65 ||
		tr.info.AdminVendorID != f.vendorID || tr.info.AdminFabricID != f.fabricID || len(tr.info.AdminNOC) != len(f.noc) ||
		len(tr.info.AdminICAC) != len(f.icac) || len(tr.info.AdminRCAC) != len(f.rcac) {
		t.Fatalf("info %+v", tr.info)
	}
}
