// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package onoff_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestRestoreAppliesStartUpOnOffToTheRestoredOnOff: the values a store
// kept come back as New would have started with them as Initial —
// StartUpOnOff applied to the restored OnOff (OnOffServer.ts:34-50), to
// the OnOff New applied it to when none is kept, once however the values
// arrive — and not at all where New did not apply it (Bridged).
func TestRestoreAppliesStartUpOnOffToTheRestoredOnOff(t *testing.T) {
	t.Parallel()
	toggle, on, off := uint8(onoffdef.StartUpOnOffToggle), uint8(onoffdef.StartUpOnOffOn), uint8(onoffdef.StartUpOnOffOff)
	build := func(t *testing.T, bridged bool) *onoff.Server {
		t.Helper()
		s, err := onoff.New(onoff.Config{
			Version:  versiontest.Profile(),
			Features: onoffdef.FeatureLighting, Bridged: bridged,
			Initial: onoffdef.Patch{OnOff: new(false), StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffEnum(toggle)))},
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	cases := []struct {
		name    string
		bridged bool
		patches []specbase.Values
		want    bool
	}{
		{"the kept OnOff toggled", false, []specbase.Values{{onoffdef.AttrOnOff: true, onoffdef.AttrStartUpOnOff: toggle}}, false},
		{"a kept StartUpOnOff on the declared OnOff", false, []specbase.Values{{onoffdef.AttrStartUpOnOff: off}}, false},
		{"a kept On on the declared OnOff", false, []specbase.Values{{onoffdef.AttrStartUpOnOff: on}}, true},
		{"one value at a time", false, []specbase.Values{{onoffdef.AttrOnOff: true}, {onoffdef.AttrStartUpOnOff: toggle}}, false},
		{"bridged: the kept OnOff as it is", true, []specbase.Values{{onoffdef.AttrOnOff: true, onoffdef.AttrStartUpOnOff: toggle}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := build(t, c.bridged)
			for _, p := range c.patches {
				if err := s.RestoreAttributes(context.Background(), p); err != nil {
					t.Fatal(err)
				}
			}
			if got := s.OnOff(); got != c.want {
				t.Errorf("OnOff %v, want %v", got, c.want)
			}
			if err := s.RestoreAttributes(context.Background(), specbase.Values{onoffdef.AttrOnOff: "not a bool"}); err == nil {
				t.Error("a value of another type was restored")
			}
		})
	}
}
