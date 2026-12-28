// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata" // the zone of the test, whatever the machine holds

	"thingfabric.dev/go-fabric/clock"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// zoneDevice is a device that takes a time zone.
var zoneDevice = fabrictest.Topology{Configure: func(cfg *node.Config) {
	cfg.TimeSynchronization = node.TimeSynchronizationFeatures{Features: tsdef.FeatureTimeZone}
	cfg.Surface = surface.Policies{Extensions: surface.NewExtensions("BD-chip-TimeSynchronization-Features")}
}}

// nodeTime is what a node says of its time, read from it.
func nodeTime(ctx context.Context, n *client.Node) (*tsdef.State, error) {
	paths := make([]client.AttributePath, 0, 5)
	for _, a := range tsdef.Definition.Attributes {
		if a.ID == tsdef.AttrTimeZone || a.ID == tsdef.AttrDstOffset || a.ID == tsdef.AttrGranularity || a.ID == tsdef.AttrUtcTime {
			paths = append(paths, client.AttributeAt(0, tsdef.ClusterID, a.ID))
		}
	}
	if _, err := n.Read(ctx, client.ReadRequest{Attributes: paths, IncludeKnownVersions: true}); err != nil {
		return nil, err
	}
	st, _ := tsdef.StateFrom(n.Endpoint(0).Cluster(tsdef.ClusterID))
	return &st, nil
}

func zoneName(st *tsdef.State) string {
	if st == nil || len(st.TimeZone) == 0 || st.TimeZone[0].Name == nil {
		return ""
	}
	return *st.TimeZone[0].Name
}

// TestTimeOnASite: a controller with Config.Time gives a device the time and
// the zone as it commissions it, gives them again on Sync, and its service
// gives them once more a while after the start, over what somebody else set
// in between.
func TestTimeOnASite(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	site, _, c, n := sitePair(t, zoneDevice, func(cfg *controller.Config) {
		cfg.Time = &controller.TimeConfig{Source: controller.TimeSource{Location: berlin}, Service: true}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	want := func(when, zone string) {
		t.Helper()
		var st *tsdef.State
		if err := site.Run(ctx, func(ctx context.Context) (err error) { st, err = nodeTime(ctx, n); return err }); err != nil {
			t.Fatal(err)
		}
		if zoneName(st) != zone || st.Granularity != tsdef.GranularityMillisecondsGranularity || len(st.DstOffset) == 0 {
			t.Errorf("%s: zone %q, want %q; granularity %v, DST %+v", when, zoneName(st), zone, st.Granularity, st.DstOffset)
		}
	}
	want("commissioned", "Europe/Berlin")

	other := func(ctx context.Context) error {
		name := "Etc/Other"
		_, err := n.Invoke(ctx, 0, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 0, Name: &name}}}, client.InvokeOptions{})
		return err
	}
	if err := site.Run(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := site.Run(ctx, func(ctx context.Context) error {
		res, err := c.Time().Sync(ctx, n)
		if res != (controller.TimeResult{}) {
			t.Errorf("Sync: %+v", res)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want("after Sync", "Europe/Berlin")

	if err := site.Run(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the service's first push", func() bool {
		st, _ := tsdef.StateFrom(n.Endpoint(0).Cluster(tsdef.ClusterID))
		return zoneName(&st) == "Europe/Berlin"
	}); err != nil {
		t.Fatal(err)
	}
}

// TestNoTimeOnASite: without Config.Time there is no Time, and the device
// has been given none.
func TestNoTimeOnASite(t *testing.T) {
	t.Parallel()
	site, _, c, n := sitePair(t, zoneDevice, nil)
	if c.Time() != nil {
		t.Error("a Time without Config.Time")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var st *tsdef.State
	if err := site.Run(ctx, func(ctx context.Context) (err error) { st, err = nodeTime(ctx, n); return err }); err != nil {
		t.Fatal(err)
	}
	if zoneName(st) != "" || len(st.DstOffset) != 0 {
		t.Errorf("the device was given a zone: %+v", st)
	}
}

// records collects the messages of a log.
type records struct {
	slog.Handler

	mu   sync.Mutex
	seen []string
}

func (r *records) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, rec.Message)
	return nil
}

func (r *records) Enabled(context.Context, slog.Level) bool { return true }

func (r *records) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *records) has(prefix string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.seen, func(m string) bool { return strings.HasPrefix(m, prefix) })
}

// TestTimeServiceNeedsTheCluster: the service leaves a device alone that has
// no TimeSynchronization, and serves one that has.
func TestTimeServiceNeedsTheCluster(t *testing.T) {
	t.Parallel()
	for name, topo := range map[string]fabrictest.Topology{"with": zoneDevice, "without": {Configure: func(cfg *node.Config) { cfg.TimeSynchronization = node.TimeSynchronizationOff{} }}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := &records{Handler: slog.DiscardHandler}
			site, _, c, _ := sitePair(t, topo, func(cfg *controller.Config) {
				cfg.Time, cfg.Logger = &controller.TimeConfig{Service: true}, slog.New(log)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := site.Run(ctx, func(ctx context.Context) error { clock.Sleep(c.Clock(), 5*time.Minute, ctx.Done()); return ctx.Err() }); err != nil {
				t.Fatal(err)
			}
			if got, want := log.has("matter.controller.time."), name == "with"; got != want {
				t.Errorf("the service pushed the time: %v, want %v", got, want)
			}
		})
	}
}
