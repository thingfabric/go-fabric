// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// rawBytesList encodes a list of octet strings.
type rawBytesList [][]byte

func (l rawBytesList) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) {
	e.StartArray(tag)
	for _, b := range l {
		e.PutOctets(tlv.AnonymousTag(), b)
	}
	_ = e.EndContainer()
}

// jfbDevice is a scripted device that administers JF-B: it reports the
// JCM read paths and signs SignVIDVerificationRequest over the session's
// attestation challenge (the flow's).
type jfbDevice struct {
	f         *jfbFabric
	challenge func() []byte
	noAdmin   bool
}

func (d *jfbDevice) handle(req imRequest) (opcode uint8, payload []byte, ok bool) {
	switch req.opcode {
	case im.OpcodeReadRequest:
		noc := opcredsdef.NOCStruct{Noc: d.f.noc, FabricIndex: datatype.FabricIndex(d.f.index)}
		noc.Icac.Value = d.f.icac
		type attr struct {
			ep      datatype.EndpointNumber
			cluster datatype.ClusterID
			attr    datatype.AttributeID
			v       spec.Encodable
		}
		attrs := []attr{
			{0, opCredsCluster, opcredsdef.AttrFabrics, spec.List[opcredsdef.FabricDescriptorStruct]{{RootPublicKey: d.f.rootPub, VendorId: d.f.vendorID, FabricId: d.f.fabricID, NodeId: d.f.nodeID, FabricIndex: datatype.FabricIndex(d.f.index)}}},
			{0, opCredsCluster, opcredsdef.AttrNocs, spec.List[opcredsdef.NOCStruct]{noc}},
			{0, opCredsCluster, opcredsdef.AttrTrustedRootCertificates, rawBytesList{d.f.rcac}},
		}
		if !d.noAdmin {
			attrs = append(attrs, attr{1, jfadef.ClusterID, jfadef.AttrAdministratorFabricIndex, uintValue(d.f.index)})
		}
		return im.OpcodeReportData, encodeTLV(func(e *tlv.Encoder) {
			e.StartStruct(tlv.AnonymousTag())
			e.StartArray(tlv.ContextTag(1))
			for _, a := range attrs {
				e.StartStruct(tlv.AnonymousTag())
				e.StartStruct(tlv.ContextTag(1))
				e.PutUint(tlv.ContextTag(0), 1)
				im.ConcreteAttributePath{Endpoint: a.ep, Cluster: a.cluster, Attribute: a.attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}.MarshalTLV(e, tlv.ContextTag(1))
				a.v.EncodeTLV(e, tlv.ContextTag(2))
				_ = e.EndContainer()
				_ = e.EndContainer()
			}
			_ = e.EndContainer()
			_ = e.EndContainer()
		}), true
	case im.OpcodeInvokeRequest:
		path, fields, err := decodeInvoke(req.payload)
		if err != nil {
			return 0, nil, false
		}
		r, err := spec.DecodeStruct[opcredsdef.SignVidVerificationRequestRequest](fields)
		if err != nil {
			return 0, nil, false
		}
		resp, _, err := jfbSigner{f: d.f, challenge: d.challenge()}.SignVIDVerification(context.Background(), r.FabricIndex, r.ClientChallenge)
		if err != nil {
			return 0, nil, false
		}
		path.Command = opcredsdef.CmdSignVidVerificationResponse
		return im.OpcodeInvokeResponse, invokeResponseOf(path, resp), true
	}
	return 0, nil, false
}

// TestJointFabricStep: the JCM step over a scripted device — the read,
// the parse, the vendor id verified over the session, the consent; a
// refused consent and a device without an administrator fail it with
// ErrJointFabric.
func TestJointFabricStep(t *testing.T) {
	t.Parallel()
	f := newJFBFabric(t)
	for _, c := range []struct {
		name    string
		consent bool
		noAdmin bool
		anchors jcm.TrustAnchorLookup
		want    jcm.Result
	}{
		{"consent", true, false, jcm.SelfAnchored, jcm.Success},
		{"refused", false, false, jcm.SelfAnchored, jcm.UserDeniedConsent},
		{"no administrator", true, true, jcm.SelfAnchored, 0xFFFF},
		// No trust anchors: the stage fails closed and the host is not
		// asked (review II, R2-P6-sec-1850, owner decision 190).
		{"no trust anchors", true, false, nil, jcm.VendorIDVerificationFailed},
	} {
		dev := &jfbDevice{f: f, noAdmin: c.noAdmin}
		fl, _ := newTestFlow(t, dev.handle)
		dev.challenge = func() []byte { return fl.challenge }
		var asked jcm.Info
		consented := false
		fl.opts.JointFabric = &JointFabricOptions{TrustAnchors: c.anchors, Consent: func(_ context.Context, info jcm.Info) (bool, error) {
			asked, consented = info, true
			return c.consent, nil
		}}
		_, err := fl.jointFabricTrustVerification(t.Context())
		switch c.want {
		case jcm.VendorIDVerificationFailed:
			var fail jcm.Failure
			if !errors.Is(err, ErrJointFabric) || !errors.As(err, &fail) || fail.Result != c.want || fail.Stage != jcm.StagePerformingVendorIDVerification ||
				!errors.Is(err, jcm.ErrNoTrustAnchor) || consented {
				t.Errorf("%s: %v (consent asked %v)", c.name, err, consented)
			}
		case jcm.Success:
			if err != nil || asked.AdminVendorID != f.vendorID {
				t.Errorf("%s: %v, asked %+v", c.name, err, asked)
			}
		case 0xFFFF:
			if !errors.Is(err, ErrJointFabric) || !errors.Is(err, errJCMParse) {
				t.Errorf("%s: %v", c.name, err)
			}
		default:
			var fail jcm.Failure
			if !errors.Is(err, ErrJointFabric) || !errors.As(err, &fail) || fail.Result != c.want || fail.Stage != jcm.StageAskingUserForConsent {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
	fl, _ := newTestFlow(t, (&jfbDevice{f: f}).handle)
	fl.opts.JointFabric = &JointFabricOptions{}
	fl.initializeSteps()
	fl.sortSteps()
	names := make([]string, 0, len(fl.steps))
	for _, s := range fl.steps {
		names = append(names, s.name)
	}
	for i, n := range names {
		if n == StepJointFabric && (names[i-1] != "OperationalCredentials.DeviceAttestation" || names[i+1] != "OperationalCredentials.Certificates") {
			t.Fatalf("steps %v", names)
		}
	}
}
