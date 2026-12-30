// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package eligibility

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestCompatDeviceTypesFromSchema: the device types Compat names are the
// schema snapshot's, not hand-kept ids.
func TestCompatDeviceTypesFromSchema(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]uint16{"WaterValve": uint16(deviceTypeWaterValve), "WaterLeakDetector": uint16(deviceTypeWaterLeakDetector)} {
		if got, ok := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(id)); !ok || got != name {
			t.Errorf("0x%04X is %q in the schema, want %s", id, got, name)
		}
	}
}
