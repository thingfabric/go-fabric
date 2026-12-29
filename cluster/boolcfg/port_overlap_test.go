// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/im"
)

// clearingDelegate stands for a device whose alarm clears while it takes
// a controller's change: the named port call clears every alarm through
// the host's setter before it returns.
type clearingDelegate struct {
	srv *boolcfg.Server
	on  string
}

func (clearingDelegate) CurrentSensitivityLevelChanged(context.Context, uint8) error { return nil }

func (d clearingDelegate) AlarmsEnabledChanged(context.Context, def.AlarmModeBitmap) error {
	return d.clear("enabled")
}

func (d clearingDelegate) AlarmsActiveChanged(context.Context, def.AlarmModeBitmap) error {
	return d.clear("active")
}

func (d clearingDelegate) AlarmsSuppressedChanged(context.Context, def.AlarmModeBitmap) error {
	return d.clear("suppressed")
}

func (d clearingDelegate) clear(port string) error {
	if port == d.on {
		return d.srv.SetAlarmsActive(context.Background(), 0)
	}
	return nil
}

func overlapServer(t *testing.T, on string) *boolcfg.Server {
	t.Helper()
	d := &clearingDelegate{on: on}
	srv, err := boolcfg.New(boolcfg.Config{
		Version:         versiontest.Profile(),
		Features:        def.FeatureVisual | def.FeatureAudible | def.FeatureAlarmSuppress,
		AlarmsSupported: def.AlarmModeVisual | def.AlarmModeAudible,
		AlarmsEnabled:   def.AlarmModeVisual | def.AlarmModeAudible,
		Delegate:        d,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.srv = srv
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual|def.AlarmModeAudible); err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestACommandKeepsAHostChangeMadeWhileItsPortRan: a command stores its
// change on the state as it is after the port call, not on the snapshot
// it took before — an alarm the host cleared meanwhile stays cleared,
// and one that is no longer active is not suppressed.
func TestACommandKeepsAHostChangeMadeWhileItsPortRan(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	t.Run("EnableDisableAlarm", func(t *testing.T) {
		t.Parallel()
		srv := overlapServer(t, "enabled")
		if _, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, def.EnableDisableAlarmRequest{AlarmsToEnableDisable: def.AlarmModeVisual}); err != nil {
			t.Fatal(err)
		}
		if got := srv.State().AlarmsActive; got != 0 {
			t.Errorf("AlarmsActive 0x%02X: the alarm the host cleared during the command came back", got)
		}
	})

	t.Run("SuppressAlarm", func(t *testing.T) {
		t.Parallel()
		srv := overlapServer(t, "suppressed")
		_, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{AlarmsToSuppress: def.AlarmModeVisual})
		var sc im.StatusCodeError
		if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusInvalidInState {
			t.Errorf("SuppressAlarm of an alarm cleared meanwhile: %v, want INVALID_IN_STATE", err)
		}
		if got := srv.State().AlarmsSuppressed; got != 0 {
			t.Errorf("AlarmsSuppressed 0x%02X names an alarm that is no longer active", got)
		}
	})
}
