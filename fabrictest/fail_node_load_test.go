// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/setup"
)

// TestFailNodeLoad (issue 639): a node paired by a controller on
// Site.ControllerConfig and then failed with FailNodeLoad loads, after a
// restart on the same configuration, unavailable with its stored address
// — GetByAddress finds it, it is not commissioned, its LoadError wraps
// client.ErrLoadFailed — and Forget drops it from the registry and the
// store. The sealed run holds the same with a Sealer on the configuration.
func TestFailNodeLoad(t *testing.T) {
	t.Parallel()
	t.Run("clear", func(t *testing.T) { t.Parallel(); failNodeLoad(t, false) })
	t.Run("sealed", func(t *testing.T) { t.Parallel(); failNodeLoad(t, true) })
}

func failNodeLoad(t *testing.T, sealed bool) {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	if sealed {
		s, err := controller.NewAESGCMSealer(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Sealer = s
	}
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
	if err != nil {
		t.Fatal(err)
	}
	var first *controller.Controller
	run(func(ctx context.Context) (err error) { first, err = controller.New(ctx, cfg); return err })
	var id string
	var addr client.PeerAddress
	run(func(ctx context.Context) error {
		n, err := first.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		if err != nil {
			return err
		}
		id = n.ID()
		var ok bool
		if addr, ok = n.PeerAddress(); !ok {
			t.Error("the paired node has no peer address")
		}
		return nil
	})
	run(first.Close)

	fabrictest.FailNodeLoad(t, cfg, id)

	var again *controller.Controller
	run(func(ctx context.Context) (err error) { again, err = controller.New(ctx, cfg); return err })
	defer run(again.Close)
	n := again.Registry().GetByAddress(addr)
	if n == nil {
		t.Fatalf("GetByAddress(%v) found no node after FailNodeLoad", addr)
	}
	if n.ID() != id {
		t.Fatalf("GetByAddress found %q, want %q", n.ID(), id)
	}
	if n.IsCommissioned() {
		t.Error("the node that failed to load is commissioned")
	}
	if err := n.LoadError(); !errors.Is(err, client.ErrLoadFailed) {
		t.Fatalf("LoadError = %v, want client.ErrLoadFailed", err)
	}
	run(func(ctx context.Context) error { return again.Registry().Forget(ctx, n) })
	if again.Registry().GetByAddress(addr) != nil {
		t.Error("the forgotten node is still found by its address")
	}
}

// fatalTB records a Fatal and ends the goroutine, as testing.T does.
type fatalTB struct {
	testing.TB
	mu  sync.Mutex
	msg string
}

func (f *fatalTB) Helper() {}

func (f *fatalTB) Fatal(args ...any) {
	f.mu.Lock()
	for _, a := range args {
		if s, ok := a.(string); ok {
			f.msg += s
		}
	}
	f.mu.Unlock()
	runtime.Goexit()
}

func (f *fatalTB) Fatalf(format string, args ...any) { f.Fatal(fmt.Sprintf(format, args...)) }

func (f *fatalTB) failed() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msg
}

// fails runs fn on its own goroutine with a fatalTB and returns what it
// failed with, "" for nothing.
func fails(t *testing.T, fn func(tb testing.TB)) string {
	t.Helper()
	tb := &fatalTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(tb)
	}()
	<-done
	return tb.failed()
}

// TestFailNodeLoadRefusesANodeThatIsNotStored: FailNodeLoad on an id the
// database of a controller that ran does not hold fails the test instead of creating a node
// without an address.
func TestFailNodeLoadRefusesANodeThatIsNotStored(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := site.Run(ctx, func(ctx context.Context) error {
		c, err := controller.New(ctx, cfg)
		if err != nil {
			return err
		}
		return c.Close(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	got := fails(t, func(tb testing.TB) { tb.Helper(); fabrictest.FailNodeLoad(tb, cfg, "peer9") })
	if !strings.Contains(got, "no stored node") {
		t.Fatalf("FailNodeLoad on an unknown node failed with %q, want \"no stored node\"", got)
	}
	got = fails(t, func(tb testing.TB) {
		tb.Helper()
		fabrictest.FailNodeLoad(tb, controller.Config{Version: controller.Matter16}, "peer0")
	})
	if !strings.Contains(got, "no DB") {
		t.Fatalf("FailNodeLoad without a DB failed with %q, want \"no DB\"", got)
	}
}

// TestControllerConfigRefusesRegistry: ControllerOptions.Registry, which a
// controller.Config cannot carry, fails Site.ControllerConfig instead of
// being dropped.
func TestControllerConfigRefusesRegistry(t *testing.T) {
	t.Parallel()
	got := fails(t, func(tb testing.TB) {
		tb.Helper()
		site := fabrictest.NewSite(tb, fabrictest.Options{})
		site.ControllerConfig(fabrictest.ControllerOptions{Registry: func(*client.RegistryConfig) {}})
	})
	if !strings.Contains(got, "ControllerOptions.Registry") {
		t.Fatalf("ControllerConfig with Registry failed with %q, want a message naming ControllerOptions.Registry", got)
	}
}
