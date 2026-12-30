// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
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
		"NewAccountLogin":       {"media.AccountLoginConfig", func() error { _, err := media.NewAccountLogin(media.AccountLoginConfig{}); return err }},
		"NewAppBasic":           {"media.AppBasicConfig", func() error { _, err := media.NewAppBasic(media.AppBasicConfig{}); return err }},
		"NewAppLauncher":        {"media.AppLauncherConfig", func() error { _, err := media.NewAppLauncher(media.AppLauncherConfig{}); return err }},
		"NewOutputs":            {"media.OutputsConfig", func() error { _, err := media.NewOutputs(media.OutputsConfig{}); return err }},
		"NewChannels":           {"media.ChannelsConfig", func() error { _, err := media.NewChannels(media.ChannelsConfig{}); return err }},
		"NewContentAppObserver": {"media.ContentAppObserverConfig", func() error { _, err := media.NewContentAppObserver(media.ContentAppObserverConfig{}); return err }},
		"NewContentControl":     {"media.ContentControlConfig", func() error { _, err := media.NewContentControl(media.ContentControlConfig{}); return err }},
		"NewContentLauncher":    {"media.ContentLauncherConfig", func() error { _, err := media.NewContentLauncher(media.ContentLauncherConfig{}); return err }},
		"NewKeypad":             {"media.KeypadConfig", func() error { _, err := media.NewKeypad(media.KeypadConfig{}); return err }},
		"NewLowPower":           {"media.LowPowerConfig", func() error { _, err := media.NewLowPower(media.LowPowerConfig{}); return err }},
		"NewInputs":             {"media.InputsConfig", func() error { _, err := media.NewInputs(media.InputsConfig{}); return err }},
		"NewPlayback":           {"media.PlaybackConfig", func() error { _, err := media.NewPlayback(media.PlaybackConfig{}); return err }},
		"NewTargets":            {"media.TargetsConfig", func() error { _, err := media.NewTargets(media.TargetsConfig{}); return err }},
		"NewWakeOnLan":          {"media.WakeOnLanConfig", func() error { _, err := media.NewWakeOnLan(media.WakeOnLanConfig{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
