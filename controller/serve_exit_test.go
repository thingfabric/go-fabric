// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/transport/udp"
)

// exitLog is a slog handler that signals the serve's exit record.
type exitLog struct{ exited chan struct{} }

func (h exitLog) Enabled(context.Context, slog.Level) bool { return true }

func (h exitLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "matter.udp.serve.exit" {
		select {
		case h.exited <- struct{}{}:
		default:
		}
	}
	return nil
}

func (h exitLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h exitLog) WithGroup(string) slog.Handler      { return h }

// TestServeExitIsLogged (R2-P6-test-2519 b): a socket whose serve ends
// before Close stopped it — closed under the controller here — is said
// (matter.udp.serve.exit, as the bridge says it), not seen only as the
// timeouts that follow.
func TestServeExitIsLogged(t *testing.T) {
	t.Parallel()
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	h := exitLog{exited: make(chan struct{}, 1)}
	cfg := config(openDB(t))
	cfg.Listener, cfg.Logger, cfg.ManualStart = l, slog.New(h), true
	c, err := controller.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	select {
	case <-h.exited:
	case <-ctx.Done():
		t.Fatal("the end of the socket serve was not reported")
	}
}
