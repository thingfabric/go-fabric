// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/thermostat-user-interface-configuration/ThermostatUserInterfaceConfgurationServerTest.ts
// at 2fc8945be: the server instantiates, KeypadLockout defaults to
// NoLockout, keeps a configured value and keeps a written one across a
// restart.
//
// matter.js runs the cases on MockServerNodes; the port runs fabrictest
// devices. The restart case adds the server to the running node with
// Settings on the node's own store (Aggregator.Add inside Device.Act),
// writes locally (`device.set` is the server's Set), restarts the device
// and adds a new server on the restarted node's store.
package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster"
	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// The device types of the cases (room-air-conditioner.element.ts,
// temperature-sensor.element.ts).
const (
	deviceTypeRoomAirConditioner = 0x0072
	deviceTypeTemperatureSensor  = 0x0302
)

// keypadLockoutOf reads KeypadLockout.
func keypadLockoutOf(t *testing.T, srv *thermo.ThermostatUIServer) tsuic.KeypadLockoutEnum {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout)
	if !ok {
		t.Fatal("KeypadLockout not served")
	}
	k, ok := cluster.AsUint8(v)
	if !ok {
		t.Fatalf("KeypadLockout reads %T", v)
	}
	return tsuic.KeypadLockoutEnum(k)
}

// uiSensor is ThermostatUserInterfaceConfgurationServerTest.ts:17-22: a
// temperature sensor with the server, KeypadLockout as configured.
func uiSensor(t *testing.T, keypadLockout *tsuic.KeypadLockoutEnum) *thermo.ThermostatUIServer {
	t.Helper()
	srv, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile(), KeypadLockout: keypadLockout})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{fabrictest.Endpoint("sensor", deviceTypeTemperatureSensor, srv)}})
	return srv
}

func TestParityMatterJS_ThermostatUserInterfaceConfigurationServerTest(t *testing.T) {
	t.Run("instantiates", func(t *testing.T) {
		srv, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		site := fabrictest.NewSite(t, fabrictest.Options{})
		site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{fabrictest.Endpoint("aircon", deviceTypeRoomAirConditioner, srv)}})
	})

	t.Run("defaults KeypadLockout to NoLockout", func(t *testing.T) {
		if got := keypadLockoutOf(t, uiSensor(t, nil)); got != tsuic.KeypadLockoutNoLockout {
			t.Errorf("keypadLockout %d, want NoLockout", got)
		}
	})

	t.Run("keeps a configured KeypadLockout", func(t *testing.T) {
		lockout2 := tsuic.KeypadLockoutLockout2
		if got := keypadLockoutOf(t, uiSensor(t, &lockout2)); got != tsuic.KeypadLockoutLockout2 {
			t.Errorf("keypadLockout %d, want Lockout2", got)
		}
	})

	t.Run("keeps a written KeypadLockout across a restart", func(t *testing.T) {
		site := fabrictest.NewSite(t, fabrictest.Options{})
		dev := site.AddDevice(fabrictest.Topology{})
		addSensor := func() *thermo.ThermostatUIServer {
			var srv *thermo.ThermostatUIServer
			if err := dev.Act(func(n *node.Node) error {
				var err error
				srv, err = thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: n.Store()})
				if err != nil {
					return err
				}
				return n.Aggregator().Add(context.Background(), fabrictest.Endpoint("sensor", deviceTypeTemperatureSensor, srv))
			}); err != nil {
				t.Fatal(err)
			}
			return srv
		}

		first := addSensor()
		if err := act(t, dev, func(context.Context) error {
			return first.Set(context.Background(), tsuic.AttrKeypadLockout, tsuic.KeypadLockoutLockout5)
		}); err != nil {
			t.Fatal(err)
		}
		if err := dev.Restart(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		if got := keypadLockoutOf(t, addSensor()); got != tsuic.KeypadLockoutLockout5 {
			t.Errorf("keypadLockout after the restart %d, want Lockout5", got)
		}
	})
}
