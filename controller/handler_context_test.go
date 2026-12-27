// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
)

// controller.Config.HandlerContext (issue 814, the controller's twin of
// node's, issue 810): the host's values on the context the controller's
// handlers run under, and New's values on every report the controller
// cuts on its own.

// surfaceKey is the request-scoped value a host stamps.
type surfaceKey struct{}

// surfaceOf is the value ctx carries under surfaceKey, "" for none.
func surfaceOf(ctx context.Context) string {
	v, _ := ctx.Value(surfaceKey{}).(string)
	return v
}

// stamped is a HandlerContext hook that adds surfaceKey = "matter".
func stamped(ctx context.Context) context.Context {
	return context.WithValue(ctx, surfaceKey{}, "matter")
}

// surfaceLog records the surface of each log record's context by message,
// and hands the record on to next (nil drops it).
type surfaceLog struct {
	next slog.Handler
	mu   *sync.Mutex
	seen map[string][]string
}

func newSurfaceLog(next *slog.Logger) *surfaceLog {
	h := &surfaceLog{mu: &sync.Mutex{}, seen: map[string][]string{}}
	if next != nil {
		h.next = next.Handler()
	}
	return h
}

func (h *surfaceLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *surfaceLog) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	h.seen[r.Message] = append(h.seen[r.Message], surfaceOf(ctx))
	h.mu.Unlock()
	if h.next != nil && h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *surfaceLog) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	if h.next != nil {
		c.next = h.next.WithAttrs(as)
	}
	return &c
}

func (h *surfaceLog) WithGroup(name string) slog.Handler {
	c := *h
	if h.next != nil {
		c.next = h.next.WithGroup(name)
	}
	return &c
}

// surfaces is what the records of msg carried.
func (h *surfaceLog) surfaces(msg string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen[msg]...)
}

// TestControllerHandlerContextNilFailsNew: a hook that returns nil is a
// programming error New reports before it opens anything.
func TestControllerHandlerContextNilFailsNew(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	cfg.HandlerContext = func(context.Context) context.Context { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var c *controller.Controller
	err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, cfg)
		return err
	})
	if !errors.Is(err, controller.ErrConfiguration) {
		if c != nil {
			_ = site.Run(ctx, c.Close)
		}
		t.Fatalf("New under a nil handler context: %v, want ErrConfiguration", err)
	}
}

// TestControllerReachabilityAutoCutUnderLifetime: the section source of
// the offline report the controller cuts on its own, with no caller, sees
// controller.New's values.
func TestControllerReachabilityAutoCutUnderLifetime(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(context.WithValue(ctx, surfaceKey{}, "daemon"), cfg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = site.Run(context.WithoutCancel(ctx), c.Close) }()
	var n *client.Node
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		n, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	defer c.AddDiagnosticSection(diagreport.KindReachability, func(ctx context.Context, _ *diagreport.Report) []diagreport.Section {
		mu.Lock()
		seen = append(seen, surfaceOf(ctx))
		mu.Unlock()
		return nil
	})()
	if err := dev.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the offline report", func() bool {
		for _, s := range c.DiagnosticReports(diagreport.KindReachability) {
			if r, ok := c.DiagnosticReport(s.ID); ok && r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerOffline {
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the section source did not run")
	}
	for _, s := range seen {
		if s != "daemon" {
			t.Fatalf("section source surfaces %q, want controller.New's %q", seen, "daemon")
		}
	}
}
