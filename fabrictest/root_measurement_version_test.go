// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/measurement"
	powersourcedef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	tempdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// hostReading is a host's reading that notifies its changes.
type hostReading struct {
	contract.FloatMeasurementSource // the rest of the interface; not called
	class                           contract.MeasurementClass

	mu        sync.Mutex
	value     float64
	listeners []func(context.Context)
}

func (r *hostReading) MatterMeasurementClass() contract.MeasurementClass { return r.class }

func (r *hostReading) MatterFloatValue(context.Context) (float64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.value, true
}

func (r *hostReading) OnMatterValueChanged(cb func(context.Context)) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listeners = append(r.listeners, cb)
	return func() {}
}

func (r *hostReading) set(v float64) {
	r.mu.Lock()
	r.value = v
	listeners := append([]func(context.Context){}, r.listeners...)
	r.mu.Unlock()
	for _, cb := range listeners {
		cb(context.Background())
	}
}

// TestMeasurementServerOffTheBridgedEndpoints: a measurement server on the
// root or the Aggregator (node.Config.RootServers, AggregatorServers) serves
// a DataVersion that moves with its source, so a controller that caches the
// value and reads with its version gets the new one; and a subscriber is
// told of it. The version stood still, and the read answered nothing for
// as long as the node ran.
func TestMeasurementServerOffTheBridgedEndpoints(t *testing.T) {
	t.Parallel()
	servers := map[string]struct {
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		build   func() (*hostReading, contract.ClusterServer, error)
	}{
		"PowerSource": {powersourcedef.ClusterID, powersourcedef.AttrBatPercentRemaining, func() (*hostReading, contract.ClusterServer, error) {
			r := &hostReading{value: 80}
			s, err := measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.BatteryPercentRemaining{Source: r}})
			return r, s, err
		}},
		"TemperatureMeasurement": {tempdef.ClusterID, tempdef.AttrMeasuredValue, func() (*hostReading, contract.ClusterServer, error) {
			r := &hostReading{value: 80}
			s, err := measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: r})
			return r, s, err
		}},
	}
	endpoints := map[string]struct {
		ep    datatype.EndpointNumber
		mount func(*node.Config, contract.ClusterServer)
	}{
		"root":       {0, func(c *node.Config, s contract.ClusterServer) { c.RootServers = append(c.RootServers, s) }},
		"aggregator": {1, func(c *node.Config, s contract.ClusterServer) { c.AggregatorServers = append(c.AggregatorServers, s) }},
	}
	for srvName, srv := range servers {
		for epName, at := range endpoints {
			t.Run(srvName+"/"+epName, func(t *testing.T) {
				t.Parallel()
				reading, server, err := srv.build()
				if err != nil {
					t.Fatal(err)
				}
				ctx := testContext(t)
				site := fabrictest.NewSite(t, fabrictest.Options{})
				p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) { at.mount(cfg, server) }}})
				path := client.AttributePath{Endpoint: at.ep, Cluster: srv.cluster, Attribute: srv.attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}

				reports := make(chan struct{}, 16)
				if _, err := fabrictest.Subscribe(ctx, p, client.SubscribeRequest{
					Attributes: []client.AttributePath{path}, MaxIntervalCeiling: client.Interval(time.Hour),
					Updated: func(_ context.Context, r *client.Report) error {
						if len(r.Attributes) > 0 {
							reports <- struct{}{}
						}
						return nil
					},
				}); err != nil {
					t.Fatalf("subscribe: %v", err)
				}
				for len(reports) > 0 {
					<-reports
				}
				before, err := fabrictest.Read(ctx, p, path)
				if err != nil {
					t.Fatalf("read: %v", err)
				}

				reading.set(20)
				got, err := fabrictest.ReadWith(ctx, p, client.ReadRequest{
					Attributes:         []client.AttributePath{path},
					DataVersionFilters: []client.DataVersionFilter{{Endpoint: at.ep, Cluster: srv.cluster, DataVersion: *before.DataVersion}},
				})
				if err != nil {
					t.Fatalf("read with the version before the change: %v", err)
				}
				if len(got.Attributes) != 1 || *got.Attributes[0].DataVersion == *before.DataVersion {
					t.Errorf("read with version %d after the change: %+v; want the new value under another version", *before.DataVersion, got.Attributes)
				}
				// The report waits for the subscription's floor and, for a
				// quieter attribute, its throttle, on the site's clock.
				start := site.Clock().Now()
				if err := site.Eventually(ctx, "the report of the change", func() bool { return len(reports) > 0 }); err != nil {
					t.Fatal(err)
				}
				if d := site.Clock().Now().Sub(start); d > 30*time.Second {
					t.Errorf("the subscriber was told after %s", d)
				}
			})
		}
	}
}
