// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func originColorControl(tb testing.TB) contract.ClusterServer {
	tb.Helper()
	srv, err := light.New(light.Config{
		Version:   versiontest.Profile(),
		Features:  ccdef.FeatureColorTemperature,
		MinMireds: 153, MaxMireds: 370, InitialMireds: 250,
	})
	if err != nil {
		tb.Fatal(err)
	}
	return srv
}

// TestColorControlOrigins is the origin audit of the kit's ColorControl
// server: the host's Set, a command and a controller's write of each
// writable attribute reach the change listeners — the host's OnChanged
// — at once, with their origin and the attribute that moved
// (Datasource.ts:1702-1708 at 2fc8945be).
func TestColorControlOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, originColorControl,
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Attributes: []datatype.AttributeID{ccdef.AttrColorTemperatureMireds}, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			m := uint16(300)
			if err := wrapseam.Wrap[ccdef.Server](srv).Set(context.Background(), ccdef.Patch{ColorTemperatureMireds: &m}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Attributes: []datatype.AttributeID{ccdef.AttrColorTemperatureMireds}, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			ctx := contract.WithOrigin(context.Background(), contract.OriginCommand)
			if _, err := srv.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 200}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.Write(ccdef.AttrOptions, uint64(1)),
		spectest.Write(ccdef.AttrStartUpColorTemperatureMireds, uint64(200)),
	)
}

// TestColorControlHostSeesEveryChangeTheWireThrottles: the host's Sets of
// the quieter ColorTemperatureMireds inside one second reach the change
// listeners each at once, while the wire (contract.AttributeReportNotifier)
// reports the first at once and the last after the interval — matter.js's
// QuietEvent throttles only its `online` view
// (packages/node/src/behavior/Events.ts:269-296 at 2fc8945be).
func TestColorControlHostSeesEveryChangeTheWireThrottles(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, ok := originColorControl(t).(*light.ColorControlServer)
		if !ok {
			t.Fatal("not a ColorControlServer")
		}
		count := func(subscribe func(func(context.Context, contract.Change)) func()) *atomic.Int32 {
			n := new(atomic.Int32) // the quieter's deferred report runs on its timer's goroutine
			subscribe(func(_ context.Context, c contract.Change) {
				if slices.Contains(c.Attributes, ccdef.AttrColorTemperatureMireds) {
					n.Add(1)
				}
			})
			return n
		}
		host, onWire := count(srv.OnAttributeChange), count(srv.OnAttributeReport)
		for _, m := range []uint16{260, 270, 280} {
			if err := wrapseam.Wrap[ccdef.Server](srv).Set(context.Background(), ccdef.Patch{ColorTemperatureMireds: &m}); err != nil {
				t.Fatal(err)
			}
		}
		if host.Load() != 3 || onWire.Load() != 1 {
			t.Errorf("host %d, wire %d changes at once; want 3 and 1", host.Load(), onWire.Load())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if onWire.Load() != 2 {
			t.Errorf("wire %d reports after the interval, want 2", onWire.Load())
		}
	})
}
