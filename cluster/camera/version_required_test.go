// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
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
		"NewAvSettings":    {"camera.AvSettingsConfig", func() error { _, err := camera.NewAvSettings(camera.AvSettingsConfig{}); return err }},
		"NewAvStream":      {"camera.AvStreamConfig", func() error { _, err := camera.NewAvStream(camera.AvStreamConfig{}); return err }},
		"NewChime":         {"camera.ChimeConfig", func() error { _, err := camera.NewChime(camera.ChimeConfig{}); return err }},
		"NewProvider":      {"camera.ProviderConfig", func() error { _, err := camera.NewProvider(camera.ProviderConfig{}); return err }},
		"NewPushTransport": {"camera.PushTransportConfig", func() error { _, err := camera.NewPushTransport(camera.PushTransportConfig{}); return err }},
		"NewRequestor":     {"camera.RequestorConfig", func() error { _, err := camera.NewRequestor(camera.RequestorConfig{}); return err }},
		"NewZones":         {"camera.ZonesConfig", func() error { _, err := camera.NewZones(camera.ZonesConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
