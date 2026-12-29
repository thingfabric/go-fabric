// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestConstructorsRefuseAnUndefinedSelection: every media server whose
// configuration selects features, attributes or events refuses a selection
// its definition does not define, with the definition's error, before it
// builds any state.
func TestConstructorsRefuseAnUndefinedSelection(t *testing.T) {
	t.Parallel()
	const bit = 1 << 30
	unknown := []datatype.EventID{0xFFF0}
	unknownAttrs := []datatype.AttributeID{0xFFF0}
	for name, c := range map[string]struct {
		build func() error
		want  error
	}{
		"AccountLogin": {func() error {
			_, err := media.NewAccountLogin(media.AccountLoginConfig{Version: versiontest.Profile(), Port: &login{}, Events: unknown})
			return err
		}, specserver.ErrUnknownElement},
		"AppBasic": {func() error {
			_, err := media.NewAppBasic(media.AppBasicConfig{Version: versiontest.Profile(), Attributes: unknownAttrs})
			return err
		}, specserver.ErrUnknownElement},
		"AppLauncher": {func() error {
			_, err := media.NewAppLauncher(media.AppLauncherConfig{Version: versiontest.Profile(), Port: &platform{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Channels": {func() error {
			_, err := media.NewChannels(media.ChannelsConfig{Version: versiontest.Profile(), Port: &basicTuner{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"ContentControl": {func() error {
			_, err := media.NewContentControl(media.ContentControlConfig{Version: versiontest.Profile(), Port: &parental{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"ContentLauncher": {func() error {
			_, err := media.NewContentLauncher(media.ContentLauncherConfig{Version: versiontest.Profile(), Port: &launcher{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Inputs": {func() error {
			_, err := media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &inputs{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Keypad": {func() error {
			_, err := media.NewKeypad(media.KeypadConfig{Version: versiontest.Profile(), Port: &keypad{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Outputs": {func() error {
			_, err := media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: &outputs{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Playback": {func() error {
			_, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: &basicTransport{}, Features: bit})
			return err
		}, spec.ErrUnknownFeature},
		"Targets": {func() error {
			_, err := media.NewTargets(media.TargetsConfig{Version: versiontest.Profile(), Port: targets{}, Attributes: unknownAttrs})
			return err
		}, specserver.ErrUnknownElement},
		"WakeOnLan": {func() error {
			_, err := media.NewWakeOnLan(media.WakeOnLanConfig{Version: versiontest.Profile(), Attributes: unknownAttrs})
			return err
		}, specserver.ErrUnknownElement},
	} {
		if err := c.build(); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
}
