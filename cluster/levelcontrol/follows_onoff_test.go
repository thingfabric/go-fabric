// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	kit "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// TestLevelFollowsEveryOnOffChange: LevelControl reacts to each change of
// OnOff as it was stored, however late it is told — here a slow listener of
// the OnOff server holds the telling up while more is stored: an Off ends the
// transition that ran when it was stored although the device is on again when
// it is told, not one started since, and the switch a level command makes
// itself applies no OnLevel.
func TestLevelFollowsEveryOnOffChange(t *testing.T) {
	t.Parallel()
	const slow = 10 // seconds of a transition from 100 to 200
	move := lvldef.MoveToLevelRequest{Level: 200, TransitionTime: spec.ValueOf(uint16(slow * 10)), OptionsMask: 1, OptionsOverride: 1}
	type step struct {
		cluster datatype.ClusterID
		cmd     datatype.CommandID
		req     any
	}
	on, off := step{onoffdef.ClusterID, onoffdef.CmdOn, nil}, step{onoffdef.ClusterID, onoffdef.CmdOff, nil}
	start := step{lvldef.ClusterID, lvldef.CmdMoveToLevel, move}
	for name, tc := range map[string]struct {
		startOn bool
		before  []step // run and told
		held    []step // stored while the telling is held up
		set     uint8  // the level the host sets after them, 0 for none
		want    uint8  // CurrentLevel after the transition's time
	}{
		"Off, then On":             {true, []step{start}, []step{off, on}, 0, 77},
		"On, then Off":             {false, []step{start}, []step{on, off}, 0, 77},
		"Off, then a transition":   {true, []step{start}, []step{off, start}, 0, 200},
		"a level command's own On": {false, nil, []step{{lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 150}}}, 0, 150},
		"On, OnLevel applies":      {false, nil, []step{on}, 0, 77},
		"On, then a level":         {false, nil, []step{on}, 180, 180},
		"On, then a transition":    {false, nil, []step{on, start}, 0, 200},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				light, err := kit.NewDimmableLight(t.Context(), kit.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light")},
					onoffdef.Declare{Initial: onoffdef.Patch{OnOff: &tc.startOn}},
					lvldef.Declare{Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Initial: lvldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(100)))}, Transitions: true})
				if err != nil {
					t.Fatal(err)
				}
				servers := map[datatype.ClusterID]contract.ClusterServer{}
				for _, srv := range light.Spec().Source.MatterClusterServers() {
					servers[srv.MatterDescribe().ID] = srv
				}
				run := func(steps []step) {
					for _, st := range steps {
						if _, err := servers[st.cluster].MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), st.cmd, st.req); err != nil {
							t.Errorf("command 0x%02X: %v", st.cmd, err)
						}
					}
				}
				if err := light.LevelControl().Set(t.Context(), lvldef.Patch{OnLevel: new(spec.ValueOf(uint8(77)))}); err != nil {
					t.Fatal(err)
				}
				run(tc.before)
				release := make(chan struct{})
				servers[onoffdef.ClusterID].(contract.AttributeChangeNotifier).OnAttributeChange(func(_ context.Context, c contract.Change) {
					if slices.Contains(c.Attributes, onoffdef.AttrStartUpOnOff) {
						<-release
					}
				})
				go func() {
					_ = light.OnOff().Set(t.Context(), onoffdef.Patch{StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffOn))})
				}()
				synctest.Wait()
				go func() {
					run(tc.held)
					if tc.set != 0 {
						if err := light.LevelControl().Set(t.Context(), lvldef.Patch{CurrentLevel: new(spec.ValueOf(tc.set))}); err != nil {
							t.Error(err)
						}
					}
				}()
				synctest.Wait()
				close(release)
				time.Sleep((slow + 1) * time.Second)
				synctest.Wait()
				got := light.LevelControl().Get(t.Context()).CurrentLevel
				if got == nil {
					t.Fatal("CurrentLevel is null")
				}
				if *got != tc.want {
					t.Errorf("CurrentLevel %d, want %d", *got, tc.want)
				}
			})
		})
	}
}
