// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestNonVolatileSettingKeys holds the settings key of each kind of value to
// what earlier releases wrote: a database of theirs reads back.
func TestNonVolatileSettingKeys(t *testing.T) {
	t.Parallel()
	keyed := nvSlotOf(&endpoint.Endpoint{Version: versiontest.Profile(), ID: 7, SourceKey: endpoint.StringKey("lamp.ab")}, onoffdef.ClusterID)
	numbered := nvSlotOf(&endpoint.Endpoint{Version: versiontest.Profile(), ID: 7}, onoffdef.ClusterID)
	for want, id := range map[string]nvID{
		"nonvolatile.lamp.ab.0006.4003":   {keyed, onoffdef.AttrStartUpOnOff},
		"nonvolatile.@7.0006.4003":        {numbered, onoffdef.AttrStartUpOnOff},
		"nonvolatile.x.fff1fc00.fff10001": {nvSlot{"x", 0xFFF1FC00}, datatype.AttributeID(0xFFF10001)},
		"bridged_user_label.x":            bridgedLabelID("x"),
	} {
		if got := id.setting(); got != want {
			t.Errorf("%+v is kept under %q, want %q", id, got, want)
		}
	}
}
