// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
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
		"NewLaundryWasherMode": {"modebase.Config", func() error { _, err := modebase.NewLaundryWasherMode(modebase.Config{}); return err }},
		"NewDishwasherMode":    {"modebase.Config", func() error { _, err := modebase.NewDishwasherMode(modebase.Config{}); return err }},
		"NewRvcRunMode":        {"modebase.Config", func() error { _, err := modebase.NewRvcRunMode(modebase.Config{}); return err }},
		"NewRvcCleanMode":      {"modebase.Config", func() error { _, err := modebase.NewRvcCleanMode(modebase.Config{}); return err }},
		"NewOvenMode":          {"modebase.Config", func() error { _, err := modebase.NewOvenMode(modebase.Config{}); return err }},
		"NewRefrigeratorAndTemperatureControlledCabinetMode": {"modebase.Config", func() error {
			_, err := modebase.NewRefrigeratorAndTemperatureControlledCabinetMode(modebase.Config{})
			return err
		}},
		"NewMicrowaveOvenMode":          {"modebase.Config", func() error { _, err := modebase.NewMicrowaveOvenMode(modebase.Config{}); return err }},
		"NewEnergyEvseMode":             {"modebase.Config", func() error { _, err := modebase.NewEnergyEvseMode(modebase.Config{}); return err }},
		"NewWaterHeaterMode":            {"modebase.Config", func() error { _, err := modebase.NewWaterHeaterMode(modebase.Config{}); return err }},
		"NewDeviceEnergyManagementMode": {"modebase.Config", func() error { _, err := modebase.NewDeviceEnergyManagementMode(modebase.Config{}); return err }},
		"NewThermostatMode":             {"modebase.Config", func() error { _, err := modebase.NewThermostatMode(modebase.Config{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
