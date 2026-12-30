// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestAttributeValueReader_ContainerWithoutDecoder writes a container to
// every attribute of every registered cluster definition — the read-only
// lists among them have no generated decoder — and expects the reader to
// return, never panic: a write to a read-only list such as
// OperationalCredentials.TrustedRootCertificates (0x003E:4, list[octstr])
// is answered UNSUPPORTED_WRITE only when its value was read.
// connectedhomeip's TC-ACE-2.2 sends such writes, an empty list to every
// list attribute (_run_write_access_test_for_cluster_privilege,
// TC_AccessChecker.py:428-457 at 043d5633).
func TestAttributeValueReader_ContainerWithoutDecoder(t *testing.T) {
	t.Parallel()
	containers := map[string]func(*tlv.Encoder){
		"array":  func(enc *tlv.Encoder) { enc.StartArray(tlv.AnonymousTag()); _ = enc.EndContainer() },
		"struct": func(enc *tlv.Encoder) { enc.StartStruct(tlv.AnonymousTag()); _ = enc.EndContainer() },
	}
	read := func(t *testing.T, cluster datatype.ClusterID, attr datatype.AttributeID, body func(*tlv.Encoder)) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("cluster 0x%04X attribute 0x%04X: panic %v", cluster, attr, r)
			}
		}()
		enc := tlv.NewEncoder()
		body(enc)
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		dec := tlv.NewDecoder(b)
		path := im.ConcreteAttributePath{HasCluster: true, HasAttribute: true, Cluster: cluster, Attribute: attr}
		_, _ = attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, advanceToContent(t, dec), dec)
	}
	// The read-only list of octet strings first, by name.
	for _, body := range containers {
		read(t, opcredsdef.ClusterID, opcredsdef.AttrTrustedRootCertificates, body)
	}
	clusters, attrs := 0, 0
	for id := range uint32(0x2000) {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(datatype.ClusterID(id))
		if def == nil {
			continue
		}
		clusters++
		for _, a := range def.Attributes {
			attrs++
			for _, body := range containers {
				read(t, datatype.ClusterID(id), a.ID, body)
			}
		}
	}
	if clusters == 0 || attrs == 0 {
		t.Fatalf("no registered cluster definitions reached the test (%d clusters, %d attributes)", clusters, attrs)
	}
	t.Logf("%d clusters, %d attributes, no panic", clusters, attrs)
}
