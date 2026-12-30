// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// TestConfigWithoutAVersionIsRefused: a constructor whose configuration names
// no Matter version says so, by the configuration's name, before anything else.
func TestConfigWithoutAVersionIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		build  func() error
	}{
		"NewCommodityMetering":        {"energy.CommodityMeteringConfig", func() error { _, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{}); return err }},
		"NewCommodityPrice":           {"energy.CommodityPriceConfig", func() error { _, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{}); return err }},
		"NewCommodityTariff":          {"energy.CommodityTariffConfig", func() error { _, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{}); return err }},
		"NewDeviceEnergyManagement":   {"energy.DeviceEnergyConfig", func() error { _, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{}); return err }},
		"NewEnergyEvse":               {"energy.EvseConfig", func() error { _, err := energy.NewEnergyEvse(energy.EvseConfig{}); return err }},
		"NewElectricalGridConditions": {"energy.GridConditionsConfig", func() error { _, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{}); return err }},
		"NewMeterIdentification":      {"energy.MeterConfig", func() error { _, err := energy.NewMeterIdentification(energy.MeterConfig{}); return err }},
		"NewEnergyPreference":         {"energy.PreferenceConfig", func() error { _, err := energy.NewEnergyPreference(energy.PreferenceConfig{}); return err }},
		"NewWaterHeaterManagement":    {"energy.WaterHeaterConfig", func() error { _, err := energy.NewWaterHeaterManagement(energy.WaterHeaterConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
