// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behavior/internal/MarkChangedTest.ts
// at 2fc8945be: a server reporting an attribute it computes on read, which
// change detection never sees change (ServerBehaviorBacking.ts:178-210
// markChanged).
//
// matter.js serves onOff from an accessor of the behavior's State
// (ComputedOnOffServer, MarkChangedTest.ts:22-42); the Go counterpart of a
// computed attribute is a specserver.Server whose specserver.Source answers the read
// ahead of the stored value, so a host's change of what the Source reads
// from moves no Set. markChanged is specserver.Server.MarkChanged (the typed
// route <cluster>def.Server.MarkChanged). matter.js's `reported` list is
// the protocol's attrsChanged (MarkChangedTest.ts:95-99); here it is the
// server's change
// listener, and the two cases that report run on a commissioned
// fabrictest pair, so a subscriber sees the report and the data version it
// carries. The servers are generic specserver.Servers over the committed
// definitions with their commands left unimplemented: OnOff for the
// computed light, GeneralDiagnostics (UpTime: changes omitted, "C") and
// Identify (IdentifyTime: quieter, "Q").
package node_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/identify"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// computedOnOff is the Source of ComputedOnOffServer's accessor
// (MarkChangedTest.ts:28-42): source is what onOff is computed from, and
// not an attribute.
type computedOnOff struct{ source atomic.Bool }

func (c *computedOnOff) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID == onoffdef.AttrOnOff {
		return c.source.Load(), true
	}
	return nil, false
}

// computedServer is computedNode's server (MarkChangedTest.ts:91-103)
// and the attribute ids its change listener saw.
type computedServer struct {
	srv      *specserver.Server
	computed *computedOnOff
	mu       sync.Mutex
	reported []datatype.AttributeID
}

func (c *computedServer) seen() []datatype.AttributeID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reported)
}

func newComputedServer(t *testing.T) *computedServer {
	t.Helper()
	c := &computedServer{computed: &computedOnOff{}}
	srv, err := specserver.New(onoffdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Source: c.computed, Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	c.srv = srv
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		c.mu.Lock()
		c.reported = append(c.reported, change.Attributes...)
		c.mu.Unlock()
	})
	return c
}

// serverOf is a generic server over def with its commands unimplemented.
func serverOf(t *testing.T, def *spec.Cluster) *specserver.Server {
	t.Helper()
	srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// computedPair commissions a device whose bridged light serves the
// computed OnOff server and subscribes to onOff; the reports arrive on
// the returned channel.
func computedPair(t *testing.T, c *computedServer) (site *fabrictest.Site, p *fabrictest.Pair, ep datatype.EndpointNumber, reports chan *interaction.Report) {
	t.Helper()
	site = quietSite(t)
	p = site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("computed:1", device.OnOffLightID, c.srv)},
	}})
	ep, ok := p.Device.EndpointOf("computed:1")
	if !ok {
		t.Fatal("the light has no endpoint")
	}
	reports = make(chan *interaction.Report, 16)
	sub, err := fabrictest.Subscribe(parityCtx(t), p, interaction.SubscribeRequest{
		Attributes: []client.AttributePath{client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnOff)},
		Updated:    func(_ context.Context, r *interaction.Report) error { reports <- r; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	return site, p, ep, reports
}

// awaitOnOff waits for a report of onOff = want and returns its entry.
func awaitOnOff(t *testing.T, site *fabrictest.Site, ep datatype.EndpointNumber, reports chan *interaction.Report, want bool) interaction.AttributeData {
	t.Helper()
	var got interaction.AttributeData
	err := site.Eventually(parityCtx(t), "the onOff report", func() bool {
		select {
		case r := <-reports:
			for i := range r.Attributes {
				if a := &r.Attributes[i]; a.Path.Endpoint == ep && a.Path.Cluster == onoffdef.ClusterID && a.Path.Attribute == onoffdef.AttrOnOff && a.Value.El.Bool == want {
					got = *a
					return true
				}
			}
		default:
		}
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMarkChangedParityMatterJS(t *testing.T) {
	t.Run("reports an attribute the behavior computes on read", func(t *testing.T) {
		c := newComputedServer(t)
		site, _, ep, reports := computedPair(t, c)
		c.computed.source.Store(true)
		if err := c.srv.MarkChanged(context.Background(), onoffdef.AttrOnOff); err != nil {
			t.Fatal(err)
		}
		if got := c.seen(); !slices.Equal(got, []datatype.AttributeID{onoffdef.AttrOnOff}) {
			t.Fatalf("reported %v, want [onOff]", got)
		}
		awaitOnOff(t, site, ep, reports, true)
	})

	t.Run("advances the data version, which nothing else does for a computed value", func(t *testing.T) {
		c := newComputedServer(t)
		site, p, ep, reports := computedPair(t, c)
		before := c.srv.MatterDataVersion()
		// A bridged endpoint's wire version is the endpoint's, advanced by
		// the change the server reports (endpoint.Endpoint.ClusterDataVersion).
		read, err := fabrictest.Read(parityCtx(t), p, client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnOff))
		if err != nil {
			t.Fatal(err)
		}
		c.computed.source.Store(true)
		if c.srv.MatterDataVersion() != before {
			t.Fatal("the source's change moved the data version")
		}
		// The typed route: onoffdef.Server.MarkChanged reaches the same.
		if err := wrapseam.Wrap[onoffdef.Server](c.srv).MarkChanged(context.Background(), onoffdef.AttrOnOff); err != nil {
			t.Fatal(err)
		}
		if got := c.srv.MatterDataVersion(); got != before+1 {
			t.Fatalf("data version %d, want %d", got, before+1)
		}
		if a := awaitOnOff(t, site, ep, reports, true); *a.DataVersion != *read.DataVersion+1 {
			t.Fatalf("the report carries data version %d, want %d", *a.DataVersion, *read.DataVersion+1)
		}
	})

	t.Run("refuses a report that names no attribute", func(t *testing.T) {
		c := newComputedServer(t)
		before := c.srv.MatterDataVersion()
		if err := c.srv.MarkChanged(context.Background()); !errors.Is(err, specserver.ErrNotReportable) || !refusedWith(err, "no attribute named") {
			t.Fatalf("MarkChanged() = %v, want ErrNotReportable without naming an attribute", err)
		}
		if c.srv.MatterDataVersion() != before {
			t.Fatal("a refused report moved the data version")
		}
	})

	t.Run("refuses an attribute the behavior does not support", func(t *testing.T) {
		c := newComputedServer(t)
		// OnTime is optional (LT) and not served without the Lighting feature.
		if err := c.srv.MarkChanged(context.Background(), onoffdef.AttrOnTime); !errors.Is(err, specserver.ErrNotServed) || !refusedWith(err, "does not serve attribute") {
			t.Fatalf("MarkChanged(OnTime) = %v, want ErrNotServed, not an attribute", err)
		}
	})

	t.Run("refuses a state field that is not an attribute", func(t *testing.T) {
		c := newComputedServer(t)
		// The Source's own state has no attribute id; an id OnOff does not
		// define is the nearest the Go surface can name.
		if err := c.srv.MarkChanged(context.Background(), 0x00F0); !errors.Is(err, specserver.ErrNotServed) || !refusedWith(err, "does not serve attribute") {
			t.Fatalf("MarkChanged(0x00F0) = %v, want ErrNotServed, not an attribute", err)
		}
		if got := c.seen(); len(got) != 0 {
			t.Fatalf("reported %v", got)
		}
	})

	t.Run("refuses a quieter attribute, which reports through its own throttled event", func(t *testing.T) {
		srv := serverOf(t, identify.Definition(versiontest.Profile()))
		if err := srv.MarkChanged(context.Background(), identify.AttrIdentifyTime); !errors.Is(err, specserver.ErrNotReportable) || !refusedWith(err, "so its throttle applies") {
			t.Fatalf("MarkChanged(IdentifyTime) = %v, want ErrNotReportable, so its throttle applies", err)
		}
	})

	t.Run("refuses an attribute the specification omits change reporting for", func(t *testing.T) {
		srv := serverOf(t, gendiagdef.Definition(versiontest.Profile()))
		if err := srv.MarkChanged(context.Background(), gendiagdef.AttrUpTime); !errors.Is(err, specserver.ErrNotReportable) || !refusedWith(err, "never reports a change") {
			t.Fatalf("MarkChanged(UpTime) = %v, want ErrNotReportable, omits change reporting", err)
		}
	})

	t.Run("carries an implementation that refuses, for backings that do not own their version", func(t *testing.T) {
		// A self-held server owns no specserver.Server's version: the typed route
		// refuses it, as BehaviorBacking.markChanged refuses a backing that
		// is not a server's (BehaviorBacking.ts:463-467 at 2fc8945be).
		self, err := onoff.New(onoff.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		if err := specserver.MarkChanged(context.Background(), self, onoffdef.AttrOnOff); !errors.Is(err, specserver.ErrNoMarkChanged) || !refusedWith(err, "only a server") {
			t.Fatalf("specserver.MarkChanged(self-held) = %v, want ErrNoMarkChanged, only a server", err)
		}
	})

	t.Run("advances the data version when a computed quieter attribute reports through its throttle", func(t *testing.T) {
		t.Skip("MarkChangedTest.ts:185: specserver.Server has no throttled report path for a quieter attribute served from a Source; the self-held servers bump the version at the change itself")
	})

	t.Run("serves the attribute from the accessor rather than a stored slot", func(t *testing.T) {
		c := newComputedServer(t)
		c.computed.source.Store(true)
		if v, ok := c.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnOff); !ok || v != true {
			t.Fatalf("onOff reads %v, %v; want true from the source", v, ok)
		}
		if v, _ := c.srv.Value(onoffdef.AttrOnOff); v == true {
			t.Fatalf("the stored slot holds %v; the source's change reached it", v)
		}
		if got := c.seen(); len(got) != 0 {
			t.Fatalf("reported %v, want nothing", got)
		}
	})
}

// refusedWith reports whether err carries s in its text.
func refusedWith(err error, s string) bool { return err != nil && strings.Contains(err.Error(), s) }
