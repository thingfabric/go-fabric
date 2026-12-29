// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package client

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// TestLongIdleTimeOperatingParityMatterjsServer are the cases of
// matterjs-server's packages/ws-controller/test/LongIdleTimeTest.ts at
// 9df552b, by name, on Properties.LongIdleTimeOperating.
func TestLongIdleTimeOperatingParityMatterjsServer(t *testing.T) {
	t.Parallel()
	const v13, v14 = 0x0103_0000, 0x0104_0000
	lit := icddef.FeatureCheckInProtocolSupport | icddef.FeatureLongIdleTimeSupport | icddef.FeatureUserActiveModeTrigger
	mode := func(m icddef.OperatingModeEnum) *spec.Node { n := uintNode(uint64(m)); return &n }
	for _, c := range []struct {
		name     string
		version  uint64 // 0 is none
		icd      bool
		features icddef.Feature
		mode     *spec.Node
		want     bool
	}{
		{"detects a LIT-capable node reporting LIT operating mode", v14, true, lit, mode(icddef.OperatingModeLit), true},
		{"rejects a node reporting SIT operating mode", v14, true, lit, mode(icddef.OperatingModeSit), false},
		{"rejects a node without the LongIdleTimeSupport feature", v14, true, 3, mode(icddef.OperatingModeLit), false},
		{"rejects a node below the 1.4 specification version, which the controller reaches directly", v13, true, lit, mode(icddef.OperatingModeLit), false},
		{"rejects a node not reporting a specification version", 0, true, lit, mode(icddef.OperatingModeLit), false},
		{"rejects a node without the IcdManagement cluster", v14, false, 0, nil, false},
		{"rejects a null operating mode", v14, true, lit, &nullNode, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := litImage(t, c.version, c.icd, c.features)
			b := &report{}
			if c.mode != nil {
				b.cluster(0, icddef.ClusterID, uint64(c.features), map[datatype.AttributeID]spec.Node{icddef.AttrOperatingMode: *c.mode})
			}
			n.apply(wildcard, &b.r, true)
			if got := n.Properties().LongIdleTimeOperating; got != c.want {
				t.Errorf("long idle time %v, want %v", got, c.want)
			}
		})
	}
}
