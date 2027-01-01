// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// radio is a Wi-Fi driver whose DisconnectNetwork is leave.
type radio struct {
	leave func(ctx context.Context) error
	calls int
}

func (*radio) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", nil
}

func (*radio) ConnectNetwork(context.Context, []byte, []byte) (status uint8, debugText string, errorValue int32) {
	return 0, "", 0
}

func (r *radio) DisconnectNetwork(ctx context.Context) error {
	r.calls++
	return r.leave(ctx)
}

const resetProbe = store.Setting("bs.probe")

// resetNode is a node on r, run to the state a case resets it in, with a setting
// in its store.
func resetNode(t *testing.T, r *radio, stopped bool, configure func(*node.Config)) (*node.Node, *memstore.Store) {
	t.Helper()
	creds := memstore.New()
	cfg := minimalConfig(openDB(t, t.TempDir()+"/node.db"))
	cfg.Store = withStore(cfg.Store, func(f *storeFields) { f.Credentials = creds })
	cfg.Network.WiFi = &node.WiFi{Driver: r}
	if configure != nil {
		configure(&cfg)
	}
	n := newNode(t, cfg)
	if err := creds.SetSetting(t.Context(), resetProbe, "kept"); err != nil {
		t.Fatal(err)
	}
	resetLifecycle(t, n, stopped)
	return n, creds
}

func erased(t *testing.T, creds *memstore.Store) bool {
	t.Helper()
	_, ok, err := creds.GetSetting(context.WithoutCancel(t.Context()), resetProbe)
	if err != nil {
		t.Error(err)
	}
	return !ok
}

// TestFactoryResetLeavesTheWiFiNetwork: the reset has the radio leave the network
// before the store is erased, with which the mark of an unfinished reset goes,
// whether the node runs or was stopped, and a stop alone does not.
func TestFactoryResetLeavesTheWiFiNetwork(t *testing.T) {
	t.Parallel()
	for name, stopped := range map[string]bool{"running": false, "stopped": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var creds *memstore.Store
			early := false
			r := &radio{leave: func(context.Context) error { early = erased(t, creds); return nil }}
			n, st := resetNode(t, r, stopped, nil)
			creds = st
			if r.calls != 0 {
				t.Fatalf("%d calls before the reset", r.calls)
			}
			if err := n.FactoryReset(t.Context()); err != nil {
				t.Fatal(err)
			}
			if r.calls != 1 || early {
				t.Errorf("%d calls, the store erased before: %v; want one, before the erase", r.calls, early)
			}
		})
	}
}

// TestFactoryResetWithARadioThatFails: the error names the radio, and the reset
// is complete all the same.
func TestFactoryResetWithARadioThatFails(t *testing.T) {
	t.Parallel()
	failure := errors.New("no supplicant")
	n, creds := resetNode(t, &radio{leave: func(context.Context) error { return failure }}, true, nil)
	if err := n.FactoryReset(t.Context()); !errors.Is(err, failure) || !errors.Is(err, node.ErrWiFiNotLeft) {
		t.Errorf("FactoryReset = %v, want the radio's error", err)
	}
	if !erased(t, creds) {
		t.Error("the store was not erased")
	}
	if _, ok, err := creds.GetSetting(t.Context(), store.SettingUniqueID); err != nil || !ok {
		t.Errorf("fresh UniqueID: %v %v", ok, err)
	}
}

// TestFactoryResetWithARadioThatHangs: a driver that does not even heed its
// context holds the reset for its limit only.
func TestFactoryResetWithARadioThatHangs(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	entered, end := make(chan struct{}), make(chan struct{})
	defer close(end)
	r := &radio{leave: func(context.Context) error { close(entered); <-end; return nil }}
	n, creds := resetNode(t, r, true, func(cfg *node.Config) { cfg.Clock = clk })
	done := make(chan error, 1)
	go func() { done <- n.FactoryReset(t.Context()) }()
	<-entered
	select {
	case err := <-done:
		t.Fatalf("returned before the limit: %v", err)
	default:
	}
	clk.Advance(node.WiFiLeaveTimeout)
	if err := <-done; !errors.Is(err, node.ErrWiFiNotLeft) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("FactoryReset = %v, want the radio's limit", err)
	}
	if !erased(t, creds) {
		t.Error("the store was not erased")
	}
}
