// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarmbase_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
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
		"NewDishwasherAlarm": {"alarmbase.DishwasherAlarmConfig", func() error { _, err := alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{}); return err }},
		"NewRefrigeratorAlarm": {"alarmbase.RefrigeratorAlarmConfig", func() error {
			_, err := alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{})
			return err
		}},
		"NewTemperatureAlarm": {"alarmbase.TemperatureAlarmConfig", func() error { _, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
