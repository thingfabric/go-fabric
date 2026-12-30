// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package switchserver

import (
	"testing"

	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of one attribute is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*switchserver.Server", s, map[datatype.AttributeID]any{swdef.AttrCurrentPosition: uint8(1)})
}
