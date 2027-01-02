// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tstat "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// echoing is a host's port of every kind here that sets its server from inside
// each call, on the calling goroutine.
type echoing struct {
	agreeing
	levelPort
	echo func(ctx context.Context)
}

func (e *echoing) SetOnOff(ctx context.Context, _ bool) error { e.echo(ctx); return nil }

func (e *echoing) SetSystemMode(ctx context.Context, _ tstat.SystemModeEnum) error {
	e.echo(ctx)
	return nil
}

func (e *echoing) SetTemperature(ctx context.Context, _ *int16, _ *uint8) error {
	e.echo(ctx)
	return nil
}

func (e *echoing) SetColor(ctx context.Context, _ ccdef.Color) error { e.echo(ctx); return nil }

func (e *echoing) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	defer e.echo(ctx)
	return e.levelPort.MoveToLevel(ctx, req)
}

func (e *echoing) SetCurrentLevel(ctx context.Context, _ uint8) error { e.echo(ctx); return nil }

func (e *echoing) ChangeToMode(ctx context.Context, _ uint8) (status modebase.Status, text string, err error) {
	e.echo(ctx)
	return 0, "", nil
}

func (e *echoing) SelectAreas(ctx context.Context, _ []uint32) (status sa.SelectAreasStatus, text string, err error) {
	e.echo(ctx)
	return 0, "", nil
}

// echoingMover is echoing as a covering's and a closure's.
type echoingMover struct{ *echoing }

func (e echoingMover) GoTo(ctx context.Context, _, _ *uint16) error { e.echo(ctx); return nil }

func (e echoingMover) MoveTo(ctx context.Context, _ closuredef.TargetPositionEnum) error {
	e.echo(ctx)
	return nil
}

func (e echoingMover) Stop(context.Context) error { return nil }

// portServer is a server whose listener is held to be free of its queues: command
// calls the host's port and changes something, set is what the port calls.
type portServer struct {
	srv interface {
		contract.AttributeChangeNotifier
		contract.ClusterServer
	}
	command func(ctx context.Context, n int) error
	set     func(ctx context.Context) error
}

// TestASetFromInsideAPort: what a host port sets on its server from inside the
// command that called it never makes the command wait for itself, though a listener
// of it commands the server. With the context the port was handed it is a part of
// the command, told once the command let go of its queue and on its goroutine; with
// one of the host's own it is another act's, which does not wait for the port.
func TestASetFromInsideAPort(t *testing.T) {
	t.Parallel()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	version := versiontest.Profile()
	const always = lvldef.OptionsExecuteIfOff
	for name, build := range map[string]func(t *testing.T, port *echoing) portServer{
		"onoff.Server": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := onoff.New(onoff.Config{Version: version, Features: onoffdef.FeatureLighting, Sink: port})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, []datatype.CommandID{onoffdef.CmdOn, onoffdef.CmdOff}[n%2], nil)
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{onoffdef.AttrStartUpOnOff: uint8(1)})
			}}
		},
		"levelcontrol.Server": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := levelcontrol.New(levelcontrol.PortConfig{Version: version, Features: lvldef.FeatureLighting, Source: port, Transitions: &levelcontrol.Transitions{}})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: uint8(n%200 + 1), OptionsMask: always, OptionsOverride: always, TransitionTime: spec.NullOf[uint16]()})
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{lvldef.AttrStartUpCurrentLevel: uint8(7)})
			}}
		},
		"levelcontrol.Server, asking a writer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := levelcontrol.New(levelcontrol.HeldConfig{Version: version, Features: lvldef.FeatureLighting, LevelWriter: port})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: uint8(n%200 + 1), OptionsMask: always, OptionsOverride: always, TransitionTime: spec.NullOf[uint16]()})
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{lvldef.AttrStartUpCurrentLevel: uint8(7)})
			}}
		},
		"levelcontrol.Server, handing off": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := levelcontrol.New(levelcontrol.PortConfig{Version: version, Features: lvldef.FeatureLighting, Source: port})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: uint8(n%200 + 1), OptionsMask: always, OptionsOverride: always, TransitionTime: spec.NullOf[uint16]()})
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{lvldef.AttrStartUpCurrentLevel: uint8(7)})
			}}
		},
		"light.ColorControlServer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := light.New(light.Config{Version: version, MinMireds: 153, MaxMireds: 500, InitialMireds: 250, Features: ccdef.FeatureColorTemperature | ccdef.FeatureHueSaturation})
			must(t, err)
			srv.SetColorWriter(port)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: uint16(200 + n), OptionsMask: 1, OptionsOverride: 1})
				return err
			}, func(ctx context.Context) error {
				srv.Set(ctx, ccdef.Color{Mode: light.ColorModeHueSaturation, Hue: 9, Saturation: 9})
				return nil
			}}
		},
		"cover.WindowCoveringServer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv := chainCover(t, echoingMover{port})
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: uint16(100 + n)})
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{wcdef.AttrOperationalStatus: uint8(5)})
			}}
		},
		"thermo.ThermostatServer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := thermo.NewThermostat(thermo.ThermostatConfig{
				Version: version, Sink: port, Features: tstat.FeatureHeating | tstat.FeatureCooling,
				AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000, AbsMinCoolSetpointLimit: 1000, AbsMaxCoolSetpointLimit: 3500,
				InitialHeatingSetpoint: 2000, InitialCoolingSetpoint: 2600,
			})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterWrite(ctx, tstat.AttrSystemMode, []uint8{3, 4}[n%2])
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{tstat.AttrOccupiedHeatingSetpoint: int16(1950)})
			}}
		},
		"thermo.TemperatureControlServer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := thermo.NewTemperatureControl(thermo.TemperatureControlConfig{
				Version: version, Features: tcdef.FeatureTemperatureNumber, Setter: port, MinTemperature: 0, MaxTemperature: 30000,
			})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				target := int16(1000 + n)
				_, err := srv.MatterInvoke(ctx, tcdef.CmdSetTemperature, tcdef.SetTemperatureRequest{TargetTemperature: &target})
				return err
			}, func(ctx context.Context) error {
				return srv.SetAttributes(ctx, specbase.Values{tcdef.AttrTemperatureSetpoint: int16(7)})
			}}
		},
		"modebase.Server": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			modes := []modebase.ModeOption{
				{Label: "Idle", Mode: 0, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagIdle}}},
				{Label: "Clean", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagCleaning}}},
				{Label: "Map", Mode: 2, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagMapping}}},
			}
			srv, err := modebase.NewRvcRunMode(modebase.Config{Version: version, Changer: port, SupportedModes: modes})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, rvcrunmode.CmdChangeToMode, rvcrunmode.ChangeToModeRequest{NewMode: uint8((n + 1) % 2)})
				return err
			}, func(ctx context.Context) error {
				return srv.SetCurrentMode(ctx, 2)
			}}
		},
		"servicearea.Server": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			area := func(id uint32, name string) sa.AreaStruct {
				return sa.AreaStruct{AreaId: id, AreaInfo: sa.AreaInfoStruct{
					LocationInfo: spec.ValueOf(sa.Locationdesc{LocationName: name, FloorNumber: spec.NullOf[int16](), AreaType: spec.NullOf[uint8]()}),
					LandmarkInfo: spec.NullOf[sa.LandmarkInfoStruct](),
				}, MapId: spec.NullOf[uint32]()}
			}
			srv, err := servicearea.New(servicearea.Config{
				Version: version, Selector: port, SupportedAreas: []sa.AreaStruct{area(0, "Hall"), area(1, "Bath")}, CurrentArea: true, EstimatedEndTime: true,
			})
			must(t, err)
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{uint32(n % 2)}})
				return err
			}, func(ctx context.Context) error {
				return srv.SetCurrentArea(ctx, new(uint32))
			}}
		},
		"closure.ControlServer": func(t *testing.T, port *echoing) portServer {
			t.Helper()
			srv, err := closure.NewControl(closure.ControlConfig{Version: version, Mover: echoingMover{port}})
			must(t, err)
			must(t, srv.SetMainState(t.Context(), closuredef.MainStateStopped))
			return portServer{srv, func(ctx context.Context, n int) error {
				_, err := srv.MatterInvoke(ctx, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: new(closuredef.TargetPositionEnum(n % 2))})
				return err
			}, func(ctx context.Context) error {
				return srv.SetCurrentPosition(ctx, new(closuredef.CurrentPositionEnum))
			}}
		},
	} {
		for own, during := range map[string]func(ctx context.Context) context.Context{
			"the context it was handed": func(ctx context.Context) context.Context { return ctx },
			"a context of the host":     func(context.Context) context.Context { return context.Background() }, //nolint:contextcheck // the case
		} {
			t.Run(name+", "+own, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) { testSetFromInsideAPort(t, build, during) })
			})
		}
	}
}

func testSetFromInsideAPort(t *testing.T, build func(t *testing.T, port *echoing) portServer, with func(ctx context.Context) context.Context) {
	t.Helper()
	port := &echoing{}
	s := build(t, port)
	var mu sync.Mutex
	inPort, atEcho, told, calls := false, 0, 0, 0
	handed := false
	port.echo = func(ctx context.Context) {
		mu.Lock()
		calls++
		first := calls == 1
		inPort = first
		mu.Unlock()
		if !first {
			return
		}
		own := with(ctx)
		handed = own == ctx
		if err := s.set(own); err != nil {
			t.Errorf("the set: %v", err)
		}
		if handed {
			synctest.Wait() // whoever would tell it now has done so
		}
		mu.Lock()
		inPort = false
		mu.Unlock()
	}
	peer := contract.WithSubject(context.Background(), contract.InternalSubject())
	s.srv.OnAttributeChange(func(context.Context, contract.Change) {
		mu.Lock()
		if inPort {
			atEcho++
		}
		told++
		first := told == 1
		mu.Unlock()
		if first {
			if err := s.command(peer, 1); err != nil {
				t.Errorf("the listener's command: %v", err)
			}
		}
	})
	// A command that waits for a listener hangs here: the listener's command
	// waits for the one whose port made the change.
	if err := s.command(peer, 0); err != nil {
		t.Fatal(err)
	}
	if handed {
		mu.Lock()
		if atEcho != 0 || told < 2 || calls < 2 {
			t.Errorf("%d changes told inside the port, %d in all when the command returned, %d calls of the port; want none, both commands' and the set's", atEcho, told, calls)
		}
		mu.Unlock()
	}
	synctest.Wait()
	mu.Lock()
	defer mu.Unlock()
	if told < 2 || calls < 2 {
		t.Errorf("%d changes told in the end, %d calls of the port; want both commands' and the set's", told, calls)
	}
}
