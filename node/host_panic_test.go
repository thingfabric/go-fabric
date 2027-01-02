// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	kit "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// brokenDimmer is a light whose level always panics.
type brokenDimmer struct{}

func (brokenDimmer) SetOnOff(context.Context, bool) error         { return nil }
func (brokenDimmer) SetCurrentLevel(context.Context, uint8) error { panic("the driver is broken") }

// panicMetrics counts the recovered panics.
type panicMetrics struct{ panics atomic.Int64 }

func (m *panicMetrics) Counter(_ context.Context, name string, delta int64, _ ...slog.Attr) {
	if name == contract.MetricPanicsRecovered {
		m.panics.Add(delta)
	}
}
func (*panicMetrics) Gauge(context.Context, string, int64, ...slog.Attr) {}

// TestAPanickingCommandOfABatchIsAnswered: of a batch whose first command panics in the
// host's code the controller gets FAILURE for that one and the other's answer.
func TestAPanickingCommandOfABatchIsAnswered(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	lights := make([]node.Endpoint, 2)
	for i, key := range []string{"broken", "sound"} {
		l, err := kit.NewDimmableLight(t.Context(), kit.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key},
			onoffdef.Declare{Sink: brokenDimmer{}}, lvldef.Declare{LevelWriter: brokenDimmer{}})
		if err != nil {
			t.Fatal(err)
		}
		lights[i] = l
	}
	m := &panicMetrics{}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: lights, Configure: func(cfg *node.Config) { cfg.Metrics = m }}})
	n, err := pair.Node()
	if err != nil {
		t.Fatal(err)
	}
	numbers := make([]datatype.EndpointNumber, 2)
	for i, l := range lights {
		numbers[i], _ = l.(interface {
			EndpointNumber() (datatype.EndpointNumber, bool)
		}).EndpointNumber()
	}
	var res []client.Result
	if err := site.Run(t.Context(), func(ctx context.Context) (err error) {
		res, err = n.InvokeBatch(ctx, []client.CommandRequest{
			{Endpoint: numbers[0], Request: lvldef.MoveToLevelWithOnOffRequest{Level: 50}},
			{Endpoint: numbers[1], Request: onoffdef.OnRequest{}},
		}, client.InvokeOptions{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Status != contract.StatusFailure || res[1].Status != contract.StatusSuccess {
		t.Errorf("answered %+v, want FAILURE and SUCCESS", res)
	}
	if got := m.panics.Load(); got != 1 {
		t.Errorf("%d panics counted, want 1", got)
	}
}
