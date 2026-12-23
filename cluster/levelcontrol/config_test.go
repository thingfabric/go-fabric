// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
)

// TestNewRefusesWhatItDoesNotServe: FQ is refused with ErrFeatures in
// either variant; a Config of neither variant — nil, or a pointer to one
// — with ErrConfig naming its type.
func TestNewRefusesWhatItDoesNotServe(t *testing.T) {
	t.Parallel()
	fq := lvldef.FeatureOnOff | lvldef.FeatureFrequency
	for name, cfg := range map[string]levelcontrol.Config{
		"HeldConfig with FQ": levelcontrol.HeldConfig{Features: fq},
		"PortConfig with FQ": levelcontrol.PortConfig{Source: &fakeHost{}, Features: fq},
	} {
		if _, err := levelcontrol.New(cfg); !errors.Is(err, levelcontrol.ErrFeatures) {
			t.Errorf("%s: %v, want ErrFeatures", name, err)
		}
	}
	for name, tc := range map[string]struct {
		cfg  levelcontrol.Config
		want string
	}{
		"nil":                     {nil, "<nil>"},
		"pointer to a HeldConfig": {&levelcontrol.HeldConfig{}, "*levelcontrol.HeldConfig"},
		"pointer to a PortConfig": {&levelcontrol.PortConfig{}, "*levelcontrol.PortConfig"},
	} {
		_, err := levelcontrol.New(tc.cfg)
		if !errors.Is(err, levelcontrol.ErrConfig) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrConfig naming %s", name, err, tc.want)
		}
	}
}

// TestZeroFeaturesSelectNoneInEitherVariant: a zero Features is the empty
// selection for a HeldConfig and a PortConfig alike — matter.js's
// LevelControlServer, .with() — and a selection is served as given in
// both.
func TestZeroFeaturesSelectNoneInEitherVariant(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, features := range []lvldef.Feature{0, lvldef.FeatureOnOff, lvldef.FeatureOnOff | lvldef.FeatureLighting} {
		for name, cfg := range map[string]levelcontrol.Config{
			"held": levelcontrol.HeldConfig{Features: features},
			"port": levelcontrol.PortConfig{Source: &fakeHost{}, Features: features},
		} {
			srv := mustServer(levelcontrol.New(cfg))
			if fm, _ := srv.MatterRead(ctx, spec.AttrFeatureMap); fm != uint32(features) {
				t.Errorf("%s, Features 0x%X: FeatureMap %v", name, uint32(features), fm)
			}
		}
	}
}
