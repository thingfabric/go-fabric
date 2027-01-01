// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// TestCyclesLeaveNothingBehind repeats what an installation does for years, and
// counts before and after: goroutines, the timers of the clock, the rows of every
// table and the bytes of the settings. A cycle that leaves one of something behind
// shows as many as there were cycles. Not parallel: the goroutines counted are the
// process's.
func TestCyclesLeaveNothingBehind(t *testing.T) { //nolint:paralleltest // counts the process's goroutines
	const warmUp, cycles = 3, 10
	accepted := client.CommissionOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}}
	plug := func(t *testing.T, key string) *device.OnOffPlugInUnit {
		t.Helper()
		d, err := device.NewOnOffPlugInUnit(t.Context(), device.Options{Surface: surface.Policies{Version: versiontest.Current}, StableKey: device.StringKey(key), Name: key})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for name, start := range map[string]func(t *testing.T, s *Site) func(ctx context.Context, i int) error{
		"devices come and go": func(t *testing.T, s *Site) func(context.Context, int) error {
			t.Helper()
			p := s.CommissionedPair(PairOptions{})
			subscribeAll(t, p)
			return func(ctx context.Context, i int) error {
				d := plug(t, "plug:"+strconv.Itoa(i))
				agg := p.Device.Node().Aggregator()
				if err := agg.Add(ctx, d); err != nil {
					return err
				}
				if err := s.Advance(ctx, 2*time.Second); err != nil {
					return err
				}
				if err := agg.Remove(ctx, d.Spec().StableKey); err != nil {
					return err
				}
				return agg.Forget(ctx, d.Spec().StableKey)
			}
		},
		"a controller restarts": func(t *testing.T, s *Site) func(context.Context, int) error {
			t.Helper()
			p := s.UncommissionedPair(PairOptions{})
			if _, err := p.Controller.CommissionNode(t.Context(), p.Device, accepted); err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context, _ int) error {
				if err := p.Controller.Restart(ctx); err != nil {
					return err
				}
				nodes := p.Controller.Registry().Commissioned()
				if len(nodes) != 1 {
					return fmt.Errorf("%d nodes after the restart", len(nodes))
				}
				if err := nodes[0].SetAutoSubscribe(ctx, true); err != nil {
					return err
				}
				if err := s.Run(ctx, nodes[0].Start); err != nil {
					return err
				}
				return s.Eventually(ctx, "the subscription", nodes[0].SubscriptionActive)
			}
		},
		"the network goes and comes back": func(t *testing.T, s *Site) func(context.Context, int) error {
			t.Helper()
			p := s.UncommissionedPair(PairOptions{})
			n, err := p.Controller.CommissionNode(t.Context(), p.Device, accepted)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.SetAutoSubscribe(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context, _ int) error {
				if err := s.Eventually(ctx, "the subscription", n.SubscriptionActive); err != nil {
					return err
				}
				s.Net().Filter(func(Datagram) bool { return false })
				defer s.Net().Filter(nil)
				return s.Advance(ctx, 20*time.Minute)
			}
		},
		"fabrics and nodes come and go": func(t *testing.T, s *Site) func(context.Context, int) error {
			t.Helper()
			p := s.CommissionedPair(PairOptions{})
			second := s.AddController(ControllerOptions{FabricID: 0xB, NodeID: 0xB001, Label: "second"})
			return func(ctx context.Context, _ int) error {
				if err := p.Device.OpenWindow(ctx, 0); err != nil {
					return err
				}
				n, err := second.CommissionNode(ctx, p.Device, accepted)
				if err != nil {
					return err
				}
				return s.Run(ctx, func(ctx context.Context) error { return second.Registry().Decommission(ctx, n) })
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
			defer cancel()
			s := NewSite(t, Options{StoreOnDisk: true})
			cycle := start(t, s)
			run := func(from, to int) map[string]int {
				for i := from; i < to; i++ {
					if err := cycle(ctx, i); err != nil {
						t.Fatalf("cycle %d: %v", i, err)
					}
				}
				// Past what lingers: an exchange, a session that closes, a retry.
				if err := s.Advance(ctx, 10*time.Minute); err != nil {
					t.Fatal(err)
				}
				return s.counts(t)
			}
			before := run(0, warmUp)
			after := run(warmUp, warmUp+cycles)
			for what, n := range after {
				if n-before[what] >= cycles/2 {
					t.Errorf("%s: %d after %d cycles, %d after %d", what, before[what], warmUp, n, warmUp+cycles)
				}
			}
		})
	}
}

// subscribeAll subscribes the pair's controller to every attribute of the device.
func subscribeAll(t *testing.T, p *Pair) {
	t.Helper()
	if _, err := Subscribe(t.Context(), p, interaction.SubscribeRequest{
		Attributes: []im.ConcreteAttributePath{{}}, MaxIntervalCeiling: interaction.Interval(time.Minute),
		Updated: func(context.Context, *interaction.Report) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
}

// counts are what the site and its files hold now.
func (s *Site) counts(t *testing.T) map[string]int {
	t.Helper()
	n := map[string]int{"timers": s.fake.Pending(), "goroutines": runtime.NumGoroutine()}
	files, err := filepath.Glob(filepath.Join(s.dir, "*.db"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files: %v", err)
	}
	for _, file := range files {
		db, err := sql.Open("sqlite", "file:"+file+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		one := func(query string) (v int) {
			if err := db.QueryRowContext(t.Context(), query).Scan(&v); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return v
		}
		name := filepath.Base(file)
		// The diagnostic reports have a bound of their own, which so few cycles do
		// not reach.
		const settings = "FROM matter_settings WHERE key NOT LIKE '%.diagreport.%'"
		n[name+" bytes of settings"] = one("SELECT SUM(LENGTH(key) + LENGTH(value)) " + settings)
		for i := range one("SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table'") {
			var table string
			if err := db.QueryRowContext(t.Context(), "SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name LIMIT 1 OFFSET ?", i).Scan(&table); err != nil {
				t.Fatal(err)
			}
			n[name+" "+table] = one(fmt.Sprintf("SELECT COUNT(*) FROM %q", table))
			if table == "matter_settings" {
				n[name+" "+table] = one("SELECT COUNT(*) " + settings)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return n
}
