// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tariffdef "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	launcherdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	ncdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// versionedPayload is one payload the current and the next Matter version
// state with different fields.
type versionedPayload struct {
	// both has every field of the Go type, now and next those the version
	// states.
	both, now, next spec.Encodable
	// foreign is a field of both the other version alone states, by the version
	// that lacks it; empty where it lacks none.
	foreignNow, foreignNext string
}

func versionedPayloads() map[string]versionedPayload {
	one, two := uint16(1), uint16(2)
	text := new(spec.ValueOf("text"))
	octets := func(n int) []byte { return bytes.Repeat([]byte{7}, n) }

	search := launcherdef.ContentSearchStruct{ParameterList: []launcherdef.ParameterStruct{{Value: "film"}}}
	content := launcherdef.LaunchContentRequest{Search: search, Data: new("data")}
	contentNext := content
	contentNext.ContentAppVendorId, contentNext.ContentAppProductId = new(spec.ValueOf(one)), new(spec.ValueOf(two))
	url := launcherdef.LaunchUrlRequest{ContentUrl: "https://a.example"}
	urlNext := url
	urlNext.ContentType, urlNext.NextUrl, urlNext.OffsetMillisecs = text, text, new(spec.ValueOf(uint32(3)))
	urlNext.ContentHeaders, urlNext.QueueType = new(spec.ValueOf([]string{"a: b"})), new(spec.ValueOf(launcherdef.QueueTypeLast))

	component := tariffdef.TariffComponentStruct{TariffComponentId: 1}
	componentNext := component
	componentNext.ExternalId = new("outside")
	tariff := func(c tariffdef.TariffComponentStruct) spec.Encodable {
		return tariffdef.GetTariffComponentResponse{DayEntryIds: []uint32{1}, TariffComponent: c}
	}

	wifi := ncdef.AddOrUpdateWiFiNetworkRequest{Ssid: octets(4), Credentials: octets(8)}
	wifiNext := wifi
	wifiNext.NetworkIdentity, wifiNext.ClientIdentifier, wifiNext.PossessionNonce = new(octets(140)), new(octets(20)), new(octets(32))
	config := ncdef.NetworkConfigResponse{NetworkIndex: new(uint8(0))}
	configNext := config
	configNext.ClientIdentity, configNext.PossessionSignature = new(octets(140)), new(octets(64))

	chain := opcredsdef.CertificateChainResponse{Certificate: octets(9)}
	chainNext := chain
	chainNext.TotalDocumentSize, chainNext.NextSegmentId = &one, &two
	asked := opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeDacCertificate}
	askedNext := asked
	askedNext.SegmentId, askedNext.MaxSegmentSize = &one, new(uint16(600))

	keys := gkmdef.GroupKeySetStruct{
		GroupKeySetId: 1, EpochKey0: spec.ValueOf(octets(16)), EpochStartTime0: spec.ValueOf(uint64(1)),
		EpochKey1: spec.NullOf[[]byte](), EpochStartTime1: spec.NullOf[uint64](), EpochKey2: spec.NullOf[[]byte](), EpochStartTime2: spec.NullOf[uint64](),
	}
	keysNow := keys
	keysNow.GroupKeyMulticastPolicy = new(gkmdef.GroupKeyMulticastPolicyPerGroupId)

	return map[string]versionedPayload{
		"ContentLauncher.LaunchContent":                   {contentNext, content, contentNext, "ContentAppVendorId", ""},
		"ContentLauncher.LaunchUrl":                       {urlNext, url, urlNext, "ContentType", ""},
		"CommodityTariff.GetTariffComponentResponse":      {tariff(componentNext), tariff(component), tariff(componentNext), "ExternalId", ""},
		"NetworkCommissioning.AddOrUpdateWiFiNetwork":     {wifiNext, wifi, wifiNext, "NetworkIdentity", ""},
		"NetworkCommissioning.NetworkConfigResponse":      {configNext, config, configNext, "ClientIdentity", ""},
		"OperationalCredentials.CertificateChainRequest":  {askedNext, asked, askedNext, "SegmentId", ""},
		"OperationalCredentials.CertificateChainResponse": {chainNext, chain, chainNext, "TotalDocumentSize", ""},
		"GroupKeyManagement.KeySetWrite": {
			gkmdef.KeySetWriteRequest{GroupKeySet: keysNow},
			gkmdef.KeySetWriteRequest{GroupKeySet: keysNow},
			gkmdef.KeySetWriteRequest{GroupKeySet: keys},
			"", "GroupKeyMulticastPolicy",
		},
		"GroupKeyManagement.KeySetReadResponse": {
			gkmdef.KeySetReadResponse{GroupKeySet: keysNow},
			gkmdef.KeySetReadResponse{GroupKeySet: keysNow},
			gkmdef.KeySetReadResponse{GroupKeySet: keys},
			"", "GroupKeyMulticastPolicy",
		},
	}
}

// fieldPaths are the names of the fields, through structs and lists.
func fieldPaths(prefix string, fields []spec.Field) []string {
	var out []string
	for i := range fields {
		f := &fields[i]
		at := prefix + "." + f.Name
		out = append(out, at)
		ty := f.Type
		for ty.Entry != nil {
			ty = ty.Entry.Type
		}
		if ty.Struct != nil {
			out = append(out, fieldPaths(at, ty.Struct.Fields)...)
		}
	}
	return out
}

// TestAPayloadOfTwoVersions: a payload whose fields the two versions state
// differently decodes at each version to that version's fields, whatever else
// the peer sent; its version's own value comes back whole; and a value with a
// field the version lacks is refused where a node of it would send or run it.
// Every command two versions state with different fields has its row.
func TestAPayloadOfTwoVersions(t *testing.T) {
	t.Parallel()
	rows := versionedPayloads()
	now, next := versiontest.Profile(), versiontest.NextProfile()
	seen := 0
	for id, cluster := range now.Clusters() {
		a, b := spec.DefinitionsOf(now).Cluster(id), spec.DefinitionsOf(next).Cluster(id)
		if a == nil || b == nil || a == b {
			continue
		}
		for i := range a.Commands {
			ca := &a.Commands[i]
			cb := b.Command(ca.ID, ca.Direction)
			if cb == nil || slices.Equal(fieldPaths("", ca.Fields), fieldPaths("", cb.Fields)) {
				continue
			}
			name := cluster + "." + ca.Name
			row, ok := rows[name]
			if !ok {
				t.Errorf("%s differs between the versions and has no row", name)
				continue
			}
			seen++
			checkVersionedPayload(t, name, now, a, ca, row.both, row.now, row.foreignNow)
			checkVersionedPayload(t, name, next, b, cb, row.both, row.next, row.foreignNext)
		}
	}
	if seen != len(rows) {
		t.Errorf("%d commands differ, %d rows", seen, len(rows))
	}
}

func checkVersionedPayload(t *testing.T, name string, p *schema.VersionProfile, def *spec.Cluster, cmd *spec.Command, both, own spec.Encodable, foreign string) {
	t.Helper()
	for what, sent := range map[string]spec.Encodable{"every field": both, "its own": own} {
		got, err := cmd.Decode(spectest.Decode(t, spectest.Encode(t, sent)))
		if err != nil || !reflect.DeepEqual(got, any(own)) {
			t.Errorf("%s at Matter %s, sent with %s: %+v, %v; want %+v", name, p.Line(), what, got, err, own)
		}
	}
	held := func(v any) error {
		if cmd.Direction == spec.Request {
			features := uint32(0)
			if spec.CheckFeatures(def, 0) != nil {
				features = 1 // of these clusters only NetworkCommissioning demands one, and takes the first
			}
			inst, err := specserver.NewElements(def, specserver.Selection{Features: features})
			if err != nil {
				t.Fatal(err)
			}
			return inst.CheckRequest(cmd.ID, v, nil)
		}
		i := slices.IndexFunc(def.Commands, func(c spec.Command) bool { return c.Direction == spec.Request && c.Response == cmd.Name })
		return specserver.CheckResponse(t.Context(), def, def.FeatureMask(), def.Commands[i].ID, nil, v, nil)
	}
	if err := held(own); err != nil {
		t.Errorf("%s at Matter %s, its own fields: %v", name, p.Line(), err)
	}
	if err := held(both); (err != nil) != (foreign != "") || err != nil && !strings.Contains(err.Error(), foreign) {
		t.Errorf("%s at Matter %s, every field: %v, want a refusal that names %q", name, p.Line(), err, foreign)
	}
}

// TestABoundOfOneVersion: LaunchContent's Data is bounded in the next version
// alone, and each version's decoder holds its own bound.
func TestABoundOfOneVersion(t *testing.T) {
	t.Parallel()
	long := launcherdef.LaunchContentRequest{Search: launcherdef.ContentSearchStruct{ParameterList: []launcherdef.ParameterStruct{}}, Data: new(strings.Repeat("x", 1025))}
	n := spectest.Decode(t, spectest.Encode(t, long))
	decode := func(p *schema.VersionProfile) error {
		_, err := launcherdef.Definition(p).Command(launcherdef.CmdLaunchContent, spec.Request).Decode(n)
		return err
	}
	if err := decode(versiontest.Profile()); err != nil {
		t.Errorf("Matter %s: %v", versiontest.Current, err)
	}
	if err := decode(versiontest.NextProfile()); err == nil || !strings.Contains(err.Error(), "Data") {
		t.Errorf("Matter %s: %v, want a refusal that names Data", versiontest.Next, err)
	}
}

// TestNetworksOfTwoVersions: the Networks attribute's entries decode to the
// version's fields.
func TestNetworksOfTwoVersions(t *testing.T) {
	t.Parallel()
	own := ncdef.NetworkInfoStruct{NetworkId: []byte{1}, Connected: true}
	both := own
	both.NetworkIdentifier = new(spec.ValueOf(bytes.Repeat([]byte{7}, 20)))
	n := spectest.Decode(t, spectest.Encode(t, spec.List[ncdef.NetworkInfoStruct]{both}))
	for p, want := range map[*schema.VersionProfile]ncdef.NetworkInfoStruct{versiontest.Profile(): own, versiontest.NextProfile(): both} {
		got, err := ncdef.Definition(p).Attribute(ncdef.AttrNetworks).Decode(n)
		if err != nil || !reflect.DeepEqual(got, any(spec.List[ncdef.NetworkInfoStruct]{want})) {
			t.Errorf("Matter %s: %T %+v, %v", p.Line(), got, got, err)
		}
	}
}
