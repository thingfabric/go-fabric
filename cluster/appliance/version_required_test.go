// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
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
		"NewLaundryWasherControls": {"appliance.WasherConfig", func() error { _, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{}); return err }},
		"NewLaundryDryerControls":  {"appliance.DryerConfig", func() error { _, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{}); return err }},
		"NewMicrowaveOvenControl":  {"appliance.MicrowaveConfig", func() error { _, err := appliance.NewMicrowaveOvenControl(appliance.MicrowaveConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
