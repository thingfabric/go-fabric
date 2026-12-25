// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of the WildcardPathFlags cases of matter.js
// packages/node/test/endpoint/server/InteractionProtocolTest.ts at effbe2151:
// the wildcardTestCases table (:1049-1105) the "replies with attributes with
// ${testCase} wildcard Filter" case runs (:1262-1290), and the
// WildcardFilterConfigurationVersion cases (:1293-1322).
//
// matter.js reads through handleReadRequest on a mocked exchange; the port
// reads over the wire from a commissioned fabrictest pair, the paths carrying
// tag 6 and 7 of the AttributePathIB. The Go root's BasicInformation serves
// one attribute more than the matter.js node's 23 ([goBasicInformationExtra]);
// the Wi-Fi node mounts WiFiNetworkDiagnostics without features, as
// node.behaviors.require(WiFiNetworkDiagnosticsServer, …) does.
package node_test

import (
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
)

// goBasicInformationExtra is what the Go root's BasicInformation serves
// beyond the matter.js test node's: Reachable and SerialNumber
// (cluster/core/basic_information.go instanceOptions), where the matter.js
// node sets LocalConfigDisabled (InteractionProtocolTest.ts:1163-1182 at
// effbe2151); both default ProductLabel to the ProductName
// (BasicInformationServer.ts:67). Every count below that includes the
// three is one higher here; skipFixedAttributes keeps 4, ProductLabel and
// SerialNumber being fixed.
const goBasicInformationExtra = 1

func TestWildcardPathFlagsParityMatterJS(t *testing.T) { //nolint:tparallel // the subtests share the site this test holds; parallel ones would wait for a parallel slot that tests blocked on the site slot hold
	t.Parallel()

	m := newMockPair(t, mockOptions{configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Reporter: wifiLink{}}
	}})

	read := func(t *testing.T, path im.ConcreteAttributePath) int {
		t.Helper()
		r, err := fabrictest.ReadWith(parityCtx(t), m.pair, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{path}})
		if err != nil {
			t.Fatal(err)
		}
		return len(r.Attributes)
	}
	wildcardEndpoint := func(cluster datatype.ClusterID, flags im.WildcardPathFlags) im.ConcreteAttributePath {
		return im.ConcreteAttributePath{Cluster: cluster, HasCluster: true, WildcardPathFlags: flags}
	}

	// The table wildcardTestCases (InteractionProtocolTest.ts:1049-1105)
	// with its counts.
	cases := []struct {
		name    string
		cluster datatype.ClusterID
		flags   im.WildcardPathFlags
		count   int
	}{
		{"no", basicinfo.ClusterID, 0, 23 + goBasicInformationExtra},
		{"skipRootNode", basicinfo.ClusterID, im.WildcardSkipRootNode, 0},                                                            // BasicInformation is on the root alone
		{"skipGlobalAttributes", basicinfo.ClusterID, im.WildcardSkipGlobalAttributes, 20 + goBasicInformationExtra},                 // without the three global lists
		{"skipAttributeList", basicinfo.ClusterID, im.WildcardSkipAttributeList, 22 + goBasicInformationExtra},                       // without AttributeList
		{"skipCommandLists", basicinfo.ClusterID, im.WildcardSkipCommandLists, 21 + goBasicInformationExtra},                         // without the two command lists
		{"skipFixedAttributes", basicinfo.ClusterID, im.WildcardSkipFixedAttributes, 4},                                              // the four that are not fixed
		{"skipChangesOmittedAttributes", basicinfo.ClusterID, im.WildcardSkipChangesOmittedAttributes, 23 + goBasicInformationExtra}, // BasicInformation has no such attribute
		{"no for WiFiDiag", wifidiagdef.ClusterID, 0, 10},                                                                            // no flag
		{"skipChangesOmittedAttributes for WiFiDiag", wifidiagdef.ClusterID, im.WildcardSkipChangesOmittedAttributes, 9},             // without RSSI
		{"skipDiagnosticsClusters", wifidiagdef.ClusterID, im.WildcardSkipDiagnosticsClusters, 0},                                    // the whole cluster is diagnostics
	}
	for _, c := range cases {
		t.Run("replies with attributes with "+c.name+" wildcard Filter", func(t *testing.T) {
			if got := read(t, wildcardEndpoint(c.cluster, c.flags)); got != c.count {
				t.Fatalf("%d attributes, want %d", got, c.count)
			}
		})
	}

	// InteractionProtocolTest.ts:1293-1322. The version a fresh node has is
	// 1. With that in the path the flag leaves out what it always leaves
	// out, the global attributes, three of BasicInformation's here.
	withVersion := func(version uint32, has bool) im.ConcreteAttributePath {
		p := wildcardEndpoint(basicinfo.ClusterID, im.WildcardSkipGlobalAttributes)
		p.WildcardFilterConfigurationVersion, p.HasWildcardFilterConfigurationVersion = version, has
		return p
	}
	t.Run("applies WildcardPathFlags when the filter version is current", func(t *testing.T) {
		const want = 20 + goBasicInformationExtra
		if got := read(t, withVersion(0, false)); got != want { // no version in the path
			t.Fatalf("omitted filter version: %d attributes, want %d", got, want)
		}
		if got := read(t, withVersion(1, true)); got != want { // the node's own version
			t.Fatalf("current filter version: %d attributes, want %d", got, want)
		}
	})
	t.Run("ignores WildcardPathFlags when the configuration changed past the filter version", func(t *testing.T) {
		const want = 23 + goBasicInformationExtra
		if got := read(t, withVersion(0, true)); got != want { // older than the node's: the flags are ignored
			t.Fatalf("stale filter version: %d attributes, want %d", got, want)
		}
	})
}
