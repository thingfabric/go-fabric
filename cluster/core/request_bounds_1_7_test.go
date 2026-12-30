// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestBoundsOfAnAbsentFeaturesFields: the request fields Matter 1.7 adds for a
// feature this module does not serve keep their bounds, so a value outside is
// refused before the handler, whatever the handler does with the field
// (BD-Matter-Preview17-RequestBounds). A value inside passes, and at 1.6 none
// of the fields exists: an unknown field is no error.
func TestBoundsOfAnAbsentFeaturesFields(t *testing.T) {
	t.Parallel()
	wifi := func(set func(*netcommdef.AddOrUpdateWiFiNetworkRequest)) spec.Encodable {
		r := netcommdef.AddOrUpdateWiFiNetworkRequest{Ssid: []byte("net"), Credentials: []byte("passphrase")}
		set(&r)
		return r
	}
	chain := func(segment, size *uint16) spec.Encodable {
		return opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeDacCertificate, SegmentId: segment, MaxSegmentSize: size}
	}
	octets := func(n int) *[]byte { return new(make([]byte, n)) }
	for _, c := range []struct {
		name    string
		define  func(*schema.VersionProfile) *spec.Cluster
		cmd     datatype.CommandID
		req     spec.Encodable
		refused bool
	}{
		{"SegmentID 100", opcredsdef.Definition, opcredsdef.CmdCertificateChainRequest, chain(new(uint16(100)), nil), false},
		{"SegmentID 101", opcredsdef.Definition, opcredsdef.CmdCertificateChainRequest, chain(new(uint16(101)), nil), true},
		{"MaxSegmentSize 600", opcredsdef.Definition, opcredsdef.CmdCertificateChainRequest, chain(nil, new(uint16(600))), false},
		{"MaxSegmentSize 599", opcredsdef.Definition, opcredsdef.CmdCertificateChainRequest, chain(nil, new(uint16(599))), true},
		{"ClientIdentifier of 20", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.ClientIdentifier = octets(20) }), false},
		{"ClientIdentifier of 19", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.ClientIdentifier = octets(19) }), true},
		{"PossessionNonce of 32", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.PossessionNonce = octets(32) }), false},
		{"PossessionNonce of 33", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.PossessionNonce = octets(33) }), true},
		// Within its bound the handler refuses it with INVALID_COMMAND
		// (TestAddOrUpdateWiFiNetworkWithAnIdentity).
		{"NetworkIdentity of 140", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.NetworkIdentity = octets(140) }), false},
		{"NetworkIdentity of 141", netcommdef.Definition, netcommdef.CmdAddOrUpdateWiFiNetwork, wifi(func(r *netcommdef.AddOrUpdateWiFiNetworkRequest) { r.NetworkIdentity = octets(141) }), true},
	} {
		for _, line := range []string{versiontest.Current, "1.7"} {
			def := c.define(versiontest.Of(line))
			fields, err := def.Command(c.cmd, spec.Request).Decode(spectest.Decode(t, spectest.Encode(t, c.req)))
			if err == nil {
				err = specserver.CheckRequest(t.Context(), def, uint32(netcommdef.FeatureWiFiNetworkInterface), c.cmd, fields, nil)
			}
			want := contract.Status(contract.StatusSuccess)
			if c.refused && line == "1.7" {
				want = contract.StatusConstraintError
			}
			if got := im.StatusOf(err); (err != nil || want != contract.StatusSuccess) && got != want {
				t.Errorf("Matter %s, %s: %v (%v), want %v", line, c.name, got, err, want)
			}
		}
	}
}
