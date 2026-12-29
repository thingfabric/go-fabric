// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"

	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

// gatedSettings holds the first save, once written, until release
// closes, and signals the second save on second.
type gatedSettings struct {
	mu      sync.Mutex
	values  map[string]string
	calls   int
	first   chan struct{} // closed when the first save is entered
	second  chan struct{} // closed when the second save is entered
	release chan struct{}
}

func (g *gatedSettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	value, ok = g.values[key.Name()]
	return value, ok, nil
}

func (g *gatedSettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	g.mu.Lock()
	g.calls++
	n := g.calls
	g.values[key.Name()] = value
	g.mu.Unlock()
	switch n {
	case 1: // saved; the caller's store waits
		close(g.first)
		<-g.release
	case 2:
		close(g.second)
	}
	return nil
}

// TestThermostatUIKeypadLockoutSaveAndStoreAreOneStep: a controller's
// KeypadLockout write that lands while the host's Set is saving does not
// leave the Settings and the served value apart. Before the fix the host
// saved A, the controller saved and stored B, and the host stored A: the
// server served A while the Settings held B.
func TestThermostatUIKeypadLockoutSaveAndStoreAreOneStep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		settings := &gatedSettings{
			values: map[string]string{}, first: make(chan struct{}),
			second: make(chan struct{}), release: make(chan struct{}),
		}
		srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings})
		hostDone := make(chan error, 1)
		go func() {
			hostDone <- srv.Set(context.Background(), tsuic.AttrKeypadLockout, tsuic.KeypadLockoutLockout1)
		}()
		<-settings.first
		writeDone := make(chan error, 1)
		go func() {
			writeDone <- func() error {
				_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout, uint64(tsuic.KeypadLockoutLockout2))
				return err
			}()
		}()
		// Before the fix the controller's write saves (and stores) at once;
		// after it, it waits for the host's call to finish.
		var writeErr error
		written := false
		synctest.Wait() // the second call is through, or durably blocked behind the first
		select {
		case <-settings.second:
			writeErr, written = <-writeDone, true
		default:
		}
		close(settings.release)
		if err := <-hostDone; err != nil {
			t.Fatalf("host Set: %v", err)
		}
		if !written {
			writeErr = <-writeDone
		}
		if writeErr != nil {
			t.Fatalf("controller write: %v", writeErr)
		}
		v, _ := srv.Value(tsuic.AttrKeypadLockout)
		got, _, _ := settings.GetSetting(context.Background(), store.Setting(thermo.DefaultKeypadLockoutSetting))
		if fmt.Sprintf("%d", v) != got {
			t.Errorf("KeypadLockout serves %v while the Settings hold %q", v, got)
		}
	})
}
