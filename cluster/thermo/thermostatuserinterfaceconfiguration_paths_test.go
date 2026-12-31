// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"

	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// keypadStorePaths is every way a host or a controller stores
// KeypadLockout on a ThermostatUIServer, keyed by the exported method it
// goes through: "ThermostatUIServer.<name>" or "Tx.<name>" for a
// [specserver.Tx] the server's Begin opens. "Server.Set" reaches past the
// wrapper through its embedded field: the save is the specserver.Server's
// reaction ([specserver.Config.AroundStore]), not a method of the wrapper.
var keypadStorePaths = map[string]func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error{
	"ThermostatUIServer.Set": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.Set(context.Background(), tsuic.AttrKeypadLockout, v)
	},
	"ThermostatUIServer.SetAttributes": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.SetAttributes(context.Background(), specbase.Values{tsuic.AttrKeypadLockout: v})
	},
	"ThermostatUIServer.SetAttributesFrom": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.SetAttributesFrom(context.Background(), contract.OriginCommand, specbase.Values{tsuic.AttrKeypadLockout: v})
	},
	// A host Set with the controller-write origin is a Set all the same
	// (StorePath): it reaches no Sink, so it saves first.
	"ThermostatUIServer.SetAttributesFrom(OriginControllerWrite)": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.SetAttributesFrom(context.Background(), contract.OriginControllerWrite, specbase.Values{tsuic.AttrKeypadLockout: v})
	},
	"ThermostatUIServer.SetAttributesKept": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.SetAttributesKept(context.Background(), contract.OriginHostSet, specbase.Values{tsuic.AttrKeypadLockout: v}, func() {})
	},
	"ThermostatUIServer.MatterWrite": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout, uint64(v))
		return err
	},
	"Tx.SetAttributes": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		return tx.SetAttributes(contract.OriginHostSet, specbase.Values{tsuic.AttrKeypadLockout: v})
	},
	"Tx.SetAttributesKept": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		return tx.SetAttributesKept(contract.OriginHostSet, specbase.Values{tsuic.AttrKeypadLockout: v}, func() {})
	},
	"Server.Set": func(srv *thermo.ThermostatUIServer, v tsuic.KeypadLockoutEnum) error {
		return srv.Server.Set(context.Background(), tsuic.AttrKeypadLockout, v) //nolint:staticcheck // QF1008: the embedded field is the path under test
	},
}

// notStoring are the exported methods of *ThermostatUIServer and
// *specserver.Tx that store no attribute value themselves: reads, checks,
// registrations, the lifecycle, a change mark without a value, Begin (its
// Tx's methods are classified on their own) and MatterInvoke (a handler
// stores through a Set, which is classified).
var notStoring = []string{
	"ThermostatUIServer.Accepts", "ThermostatUIServer.Begin", "ThermostatUIServer.CheckConformance",
	"ThermostatUIServer.CheckRequest", "ThermostatUIServer.CheckSet", "ThermostatUIServer.CheckValue",
	"ThermostatUIServer.Context", "ThermostatUIServer.Definition", "ThermostatUIServer.EmitEvent",
	"ThermostatUIServer.CheckEvent", "ThermostatUIServer.Emits", "ThermostatUIServer.EnumSupported", "ThermostatUIServer.EventPriority",
	"ThermostatUIServer.FeatureMap", "ThermostatUIServer.Handle", "ThermostatUIServer.Handles",
	"ThermostatUIServer.HasFeature", "ThermostatUIServer.IsTimed", "ThermostatUIServer.MarkChanged",
	"ThermostatUIServer.MarkQuietChanged", "ThermostatUIServer.MatterClose", "ThermostatUIServer.MatterDataVersion",
	"ThermostatUIServer.MatterDescribe", "ThermostatUIServer.MatterInvoke", "ThermostatUIServer.MatterRead",
	"ThermostatUIServer.MatterStart", "ThermostatUIServer.OnAttributeChange", "ThermostatUIServer.OnAttributeReport", "ThermostatUIServer.SettleChanges",
	"ThermostatUIServer.PatchDefaults", "ThermostatUIServer.ReadGlobal", "ThermostatUIServer.Revision",
	"ThermostatUIServer.Serves", "ThermostatUIServer.SetBeforeWrite", "ThermostatUIServer.SetEndpoint",
	"ThermostatUIServer.SetMatterEventEmitter", "ThermostatUIServer.UnimplementedMandatoryCommands",
	"ThermostatUIServer.ValidateWrite", "ThermostatUIServer.Value",
	"Tx.Commit", "Tx.EmitEvent", "Tx.MarkChanged", "Tx.MarkQuietChanged",
}

// TestThermostatUIEveryStorePathSavesKeypadLockout is the standing guard
// of the class: every exported method of *ThermostatUIServer and of the
// *specserver.Tx its Begin opens is classified — a new one fails here
// until it is — and every one that stores leaves the Settings at the
// served KeypadLockout; a device-side store whose save fails is refused
// and stores nothing. Before A78 the promoted Begin's Tx stored without
// the save.
func TestThermostatUIEveryStorePathSavesKeypadLockout(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{reflect.TypeFor[*thermo.ThermostatUIServer](), reflect.TypeFor[*specserver.Tx]()} {
		for i := range typ.NumMethod() {
			name := typ.Elem().Name() + "." + typ.Method(i).Name
			if _, ok := keypadStorePaths[name]; !ok && !slices.Contains(notStoring, name) {
				t.Errorf("%s is not classified: does it store KeypadLockout, and with the save?", name)
			}
		}
	}
	for name, store := range keypadStorePaths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := &flakySettings{values: map[string]string{}}
			srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings})
			if err := store(srv, tsuic.KeypadLockoutLockout1); err != nil {
				t.Fatal(err)
			}
			v, _ := srv.Value(tsuic.AttrKeypadLockout)
			if got, want := settings.values[thermo.DefaultKeypadLockoutSetting], fmt.Sprintf("%d", v); got != want {
				t.Errorf("served KeypadLockout %s, Settings hold %q", want, got)
			}
			// A failed save refuses the store: the device's own (here) and
			// a controller's write (persistingSink) alike.
			settings.fail = true
			if err := store(srv, tsuic.KeypadLockoutLockout2); err == nil {
				t.Error("a store whose save failed succeeded")
			}
			if after, _ := srv.Value(tsuic.AttrKeypadLockout); after != v {
				t.Errorf("KeypadLockout %v after a failed save, want the saved %v", after, v)
			}
		})
	}
}

// TestThermostatUIKeypadListenerSetsAgain: a change listener that, told
// of a KeypadLockout change on the caller's goroutine, sets KeypadLockout
// again returns, and the Settings end at the served value. Before the fix
// the host's Set held the save slot while the store told its listeners,
// so the listener's Set waited for the slot its own caller held. Every
// store path is the outer call.
func TestThermostatUIKeypadListenerSetsAgain(t *testing.T) {
	t.Parallel()
	for outer := range keypadStorePaths {
		t.Run(outer, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				settings := &flakySettings{values: map[string]string{}}
				srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings})
				again := true
				srv.OnAttributeChange(func(context.Context, contract.Change) {
					if again {
						again = false
						_ = srv.Set(context.Background(), tsuic.AttrKeypadLockout, tsuic.KeypadLockoutLockout2)
					}
				})
				done := make(chan error, 1)
				go func() { done <- keypadStorePaths[outer](srv, tsuic.KeypadLockoutLockout1) }()
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("the call is durably blocked: its listener's Set waits for the slot the call holds")
				}
				v, _ := srv.Value(tsuic.AttrKeypadLockout)
				if got, want := settings.values[thermo.DefaultKeypadLockoutSetting], fmt.Sprintf("%d", v); got != want || want != fmt.Sprintf("%d", tsuic.KeypadLockoutLockout2) {
					t.Errorf("served KeypadLockout %v, Settings hold %q; want both Lockout2", v, got)
				}
			})
		})
	}
}
