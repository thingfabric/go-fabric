// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package pump_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/datatype"
)

// laterPump is a host that applies a write later: its state does not
// show the write when the setter returns. calls counts the setter calls.
type laterPump struct {
	mu    sync.Mutex
	st    pumpdef.State
	calls int
}

func (l *laterPump) PumpState(context.Context) pumpdef.State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

func (l *laterPump) call() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return nil
}

func (l *laterPump) SetOperationMode(context.Context, pumpdef.OperationModeEnum) error {
	return l.call()
}

func (l *laterPump) SetControlMode(context.Context, pumpdef.ControlModeEnum) error { return l.call() }

func (l *laterPump) SetLifetimeRunningHours(context.Context, *uint32) error { return l.call() }

func (l *laterPump) SetLifetimeEnergyConsumed(context.Context, *uint32) error { return l.call() }

// TestPumpWriteVerdictIsTheWrittenValueAgainstTheHeldOne pins that a
// write's verdict compares the written value with the one the host holds,
// before the host is called: a value equal to the held one reaches no
// setter and answers unchanged, a different one reaches the setter and
// answers changed — whatever the host's state reads when the setter
// returns. matter.js notes a change, and runs a reactor, only for a value
// that differs from the held one (#noteIfChanged,
// Datasource.ts:1692-1711 at 2fc8945be), and its
// PumpConfigurationAndControlServer adds no behaviour to a write (the
// empty subclass of PumpConfigurationAndControlBehavior,
// PumpConfigurationAndControlServer.ts:18).
func TestPumpWriteVerdictIsTheWrittenValueAgainstTheHeldOne(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	held := pumpdef.State{
		OperationMode: pumpdef.OperationModeNormal, ControlMode: pumpdef.ControlModeConstantSpeed,
		LifetimeRunningHours: u32(10), LifetimeEnergyConsumed: u32(10),
	}
	for _, tc := range []struct {
		name          string
		attr          datatype.AttributeID
		held, written any
	}{
		{"OperationMode", pumpdef.AttrOperationMode, uint64(pumpdef.OperationModeNormal), uint64(pumpdef.OperationModeMaximum)},
		{"ControlMode", pumpdef.AttrControlMode, uint64(pumpdef.ControlModeConstantSpeed), uint64(pumpdef.ControlModeConstantPressure)},
		{"LifetimeRunningHours", pumpdef.AttrLifetimeRunningHours, uint64(10), uint64(20)},
		{"LifetimeRunningHours null", pumpdef.AttrLifetimeRunningHours, uint64(10), nil},
		{"LifetimeEnergyConsumed", pumpdef.AttrLifetimeEnergyConsumed, uint64(10), uint64(20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := &laterPump{st: held}
			srv, err := pump.New(pump.Config{
				Version: versiontest.Profile(),
				Source:  host,
				Features: pumpdef.FeatureConstantPressure | pumpdef.FeatureConstantSpeed | pumpdef.FeatureAutomatic |
					pumpdef.FeatureLocalOperation,
				Attributes: everyOptional,
				Limits: pump.Limits{
					MaxPressure: i16(1000), MaxSpeed: u16(3000),
					MinConstPressure: i16(100), MaxConstPressure: i16(900),
					MinConstSpeed: u16(500), MaxConstSpeed: u16(0xFFFF),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			v0 := srv.MatterDataVersion()
			if changedIDs, err := srv.MatterWrite(ctx, tc.attr, tc.held); err != nil || (len(changedIDs) > 0) || host.calls != 0 || srv.MatterDataVersion() != v0 {
				t.Errorf("the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want unchanged, no call, no advance",
					tc.held, (len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
			}
			if changedIDs, err := srv.MatterWrite(ctx, tc.attr, tc.written); err != nil || len(changedIDs) == 0 || host.calls != 1 || srv.MatterDataVersion() != v0+1 {
				t.Errorf("%v over the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want changed, one call, one advance",
					tc.written, tc.held, (len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
			}
		})
	}
}
