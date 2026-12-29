// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
)

// noDiagnostics reaches no border router.
type noDiagnostics struct{}

func (noDiagnostics) Open(context.Context, brdiscovery.Entry) (netdiag.Source, bool, error) {
	return nil, false, nil
}

// TestThreadDiagnostics: the controller has the service exactly when the host
// gives a transport and the border-router registry is on; Close ends it.
func TestThreadDiagnostics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct{ transport, disabled, want bool }{{true, false, true}, {false, false, false}, {true, true, false}} {
		cfg := config(openDB(t))
		cfg.BorderRouters.Disabled = tc.disabled
		if tc.transport {
			cfg.ThreadDiagnostics.Transports = []controller.ThreadDiagnosticsTransport{noDiagnostics{}}
		}
		c, err := controller.New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		service := c.ThreadDiagnostics()
		if (service != nil) != tc.want {
			t.Errorf("%+v: service %v", tc, service)
		}
		batch, ok, err := service.Fetch(ctx, "1122334455667788", false)
		if err != nil || ok != tc.want || ok && batch.Partial != netdiag.ReasonBorderRouterUnreachable {
			t.Errorf("%+v: batch %+v, %v, %v", tc, batch, ok, err)
		}
		if err := c.Close(context.WithoutCancel(ctx)); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := service.Fetch(ctx, "1122334455667788", false); ok || c.ThreadDiagnostics() != nil {
			t.Errorf("%+v: the service outlives the controller", tc)
		}
	}
}
