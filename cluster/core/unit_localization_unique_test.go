// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestUnitLocalizationRefusesADuplicateUnit: SupportedTemperatureUnits holds
// each unit once, by the model's text (matter.js
// unit-localization.resource.ts:43-45 at 2fc8945be) — so a configuration with a
// duplicate is refused at construction.
func TestUnitLocalizationRefusesADuplicateUnit(t *testing.T) {
	t.Parallel()
	_, err := core.NewUnitLocalization(core.UnitLocalizationConfig{
		Version:                   versiontest.Profile(),
		SupportedTemperatureUnits: []unitdef.TempUnitEnum{unitdef.TempUnitCelsius, unitdef.TempUnitCelsius},
	})
	if !errors.Is(err, core.ErrLocalizationConfig) {
		t.Fatalf("err %v, want ErrLocalizationConfig", err)
	}
}
