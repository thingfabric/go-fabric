// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// opPort is an OperationalState host port: every command succeeds.
type opPort struct{}

func (opPort) Pause(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{}, nil
}

func (opPort) Stop(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{}, nil
}

func (opPort) Start(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{}, nil
}

func (opPort) Resume(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{}, nil
}

// TestDeclaredCommandNeedsAHandler: a declaration that selects an
// optional command (Declare.Commands) for a cluster the generated default
// server serves, and gives it no Handle field, is refused by New with
// ErrConfiguration naming the command — the generated server would leave
// it out of AcceptedCommandList, so the declaration would have no effect.
// With its Handle field the command is accepted; a kit server, which
// carries the command out through its port, is not held to it. Before,
// New built the device and the command was silently unlisted.
func TestDeclaredCommandNeedsAHandler(t *testing.T) {
	t.Parallel()
	stopped := opdef.OperationalStateStopped
	build := func(d opdef.Declare) (*device.Device, error) {
		d.Initial.OperationalState = &stopped
		return device.New(context.Background(), device.LaundryWasherType(versiontest.Profile()), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("washer"), Name: "washer"}, d)
	}
	accepted := func(t *testing.T, d *device.Device) []datatype.CommandID {
		t.Helper()
		return d.Server(opdef.ClusterID).MatterDescribe().AcceptedCommands
	}

	_, err := build(opdef.Declare{Commands: opdef.Commands{Pause: true}})
	if !errors.Is(err, device.ErrConfiguration) || !strings.Contains(err.Error(), "Pause (0x00)") {
		t.Errorf("Pause declared without a handler = %v, want ErrConfiguration naming Pause (0x00)", err)
	}

	d, err := build(opdef.Declare{Commands: opdef.Commands{Pause: true}, HandlePause: func(context.Context, opdef.PauseRequest) (opdef.OperationalCommandResponse, error) {
		return opdef.OperationalCommandResponse{}, nil
	}})
	if err != nil {
		t.Fatalf("Pause declared with HandlePause: %v", err)
	}
	if got := accepted(t, d); !slices.Contains(got, opdef.CmdPause) {
		t.Errorf("AcceptedCommandList %v, want Pause in it", got)
	}

	// The kit's opstate server takes Pause with Resume, and a state list
	// with the error state.
	states := make([]opdef.OperationalStateStruct, 0, 4)
	for _, id := range []opdef.OperationalStateEnum{0, 1, 2, 3} {
		states = append(states, opdef.OperationalStateStruct{OperationalStateId: id})
	}
	d, err = build(opdef.Declare{
		Commands: opdef.Commands{Pause: true, Resume: true}, CommandHandler: opPort{},
		Initial: opdef.Patch{OperationalStateList: &states},
	})
	if err != nil {
		t.Fatalf("Pause declared on the kit server (through its port): %v", err)
	}
	if got := accepted(t, d); !slices.Contains(got, opdef.CmdPause) {
		t.Errorf("kit server's AcceptedCommandList %v, want Pause in it", got)
	}
}

// movingPort is an opPort whose Pause moves the device to Paused with the
// context it got, and reports a countdown of its own with another.
type movingPort struct {
	opPort
	washer *device.Device
}

func (p *movingPort) Pause(ctx context.Context) (opdef.ErrorStateStruct, error) {
	paused, left := opdef.OperationalStatePaused, spec.ValueOf(uint32(30))
	srv, _ := device.ServerOf[opdef.Server](p.washer)
	if err := srv.Set(ctx, opdef.Patch{OperationalState: &paused}); err != nil {
		return opdef.ErrorStateStruct{}, err
	}
	return opdef.ErrorStateStruct{}, srv.Set(context.Background(), opdef.Patch{CountdownTime: &left})
}

// TestACommandsChangeThroughTheTypedServer: the context a command's port
// gets makes the device's Set the command's through the device's typed
// server too; a Set with another context is the host's while the command
// runs.
func TestACommandsChangeThroughTheTypedServer(t *testing.T) {
	t.Parallel()
	port := &movingPort{}
	states := make([]opdef.OperationalStateStruct, 0, 4)
	for _, id := range []opdef.OperationalStateEnum{0, 1, 2, 3} {
		states = append(states, opdef.OperationalStateStruct{OperationalStateId: id})
	}
	running, left := opdef.OperationalStateRunning, spec.ValueOf(uint32(60))
	d, err := device.New(t.Context(), device.LaundryWasherType(versiontest.Profile()), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("washer"), Name: "washer"}, opdef.Declare{
		Commands: opdef.Commands{Pause: true, Resume: true}, CommandHandler: port,
		Initial: opdef.Patch{OperationalStateList: &states, OperationalState: &running, CountdownTime: &left},
	})
	if err != nil {
		t.Fatal(err)
	}
	port.washer = d
	srv := d.Server(opdef.ClusterID)
	got := map[datatype.AttributeID]contract.Origin{}
	defer srv.(contract.AttributeChangeNotifier).OnAttributeChange(func(_ context.Context, c contract.Change) {
		for _, id := range c.Attributes {
			got[id] = c.Origin
		}
	})()
	if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), opdef.CmdPause, nil); err != nil {
		t.Fatal(err)
	}
	if want := map[datatype.AttributeID]contract.Origin{opdef.AttrOperationalState: contract.OriginCommand, opdef.AttrCountdownTime: contract.OriginHostSet}; !maps.Equal(got, want) {
		t.Errorf("origins %v, want %v", got, want)
	}
}
