// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/clock"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/timekeeper"
	"thingfabric.dev/go-fabric/controller/timesync"
)

// TimeConfig is the host's statement that its clock is right, and what the
// controller does with it ([Config].Time). A controller without one gives
// no node the time, the one push to a camera that asks for it aside.
//
// Set it only on a host whose clock a reliable service sets: a node judges
// certificates and schedules by what it is given.
type TimeConfig struct {
	// Source is the clock and the time zone the nodes get. A nil Clock is
	// the controller's. Floor is raised to the start of the fabric root
	// certificate's validity: a clock before it is wrong.
	Source TimeSource
	// Service keeps the nodes' time current: a push to every connected node
	// some minutes after the start, then once a day and a minute after the
	// zone's offset changed; to a node that connects, at most once a day; and
	// to one that reports a time failure. It serves the nodes that have the
	// TimeSynchronization cluster and an automatic subscription.
	//
	// false gives the time at commissioning, and where the host asks for it
	// with [Time.Sync].
	Service bool
}

// Time gives the nodes the host's time ([Controller.Time]).
type Time struct {
	src    timesync.Source
	keeper *timekeeper.Keeper // nil without TimeConfig.Service
	stops  []func()           // the service's observers
}

// Time is how a host gives a node the time out of turn; nil without
// [Config].Time and once Close has begun.
func (c *Controller) Time() *Time {
	if _, ok := c.open(); !ok {
		return nil
	}
	return c.time
}

// Sync gives n the time now: UTC, and the time zone when the source has one
// and the node takes one. It waits for a sleeping node first, as its other
// interactions do ([client.Node.AwaitAwake]), so that the time is read when
// the node hears it.
//
// A node that keeps a time of its own answers with Declined, which is no
// error; a time zone that did not reach it is the result's Zone. A host whose
// clock was set anew calls it for its nodes: the service does not see the
// step, and its next push may be a day away. The error
// is timesync.ErrClock for a clock that cannot be right, else why the node
// did not take the time.
func (t *Time) Sync(ctx context.Context, n *client.Node) (TimeResult, error) {
	return t.syncAwake(ctx, n, func() timesync.Target { target, _ := timeTarget(n); return target })
}

// timeNode is a node as a push needs it: *client.Node.
type timeNode interface {
	timesync.Invoker
	AwaitAwake(ctx context.Context) error
}

func (t *Time) syncAwake(ctx context.Context, n timeNode, target func() timesync.Target) (TimeResult, error) {
	if err := n.AwaitAwake(ctx); err != nil {
		return TimeResult{}, err
	}
	return timesync.Push(ctx, n, target(), t.src)
}

// timeTarget is what n's image says of its TimeSynchronization; ok is
// whether it has the cluster.
func timeTarget(n *client.Node) (target timesync.Target, ok bool) {
	return timesync.TargetOf(n.Endpoint(0).Cluster(tsdef.ClusterID))
}

// timeSource is the source of the configuration over the controller's
// clock and fabric.
func (c *Controller) timeSource(src timesync.Source) timesync.Source {
	if src.Clock == nil {
		src.Clock = c.clock
	}
	if nb := c.fabric.NotBefore(); nb.After(src.Floor) {
		src.Floor = nb
	}
	return src
}

// openTime builds the time of cfg and, with the service, lets it follow
// the nodes of r.
func (c *Controller) openTime(cfg *TimeConfig, r *client.Registry, log *slog.Logger) {
	if cfg == nil {
		return
	}
	c.time = &Time{src: c.timeSource(cfg.Source)}
	if cfg.Service {
		c.time.serve(r, c.clock, log)
	}
}

func (t *Time) serve(r *client.Registry, clk clock.Clock, log *slog.Logger) {
	t.keeper = timekeeper.New(timekeeper.Config{
		Clock: clk, Logger: log,
		Sync: func(ctx context.Context, id string) (timesync.Result, error) {
			n := r.Get(id)
			if n == nil {
				return timesync.Result{}, client.ErrClosed
			}
			return t.Sync(ctx, n)
		},
		Connected: func(id string) bool { n := r.Get(id); return n != nil && upkept(n) },
		Deferred:  func(id string) bool { n := r.Get(id); return n != nil && n.Properties().LongIdleTimeOperating },
		Nodes: func() (count int) {
			for _, n := range r.Nodes() {
				if _, ok := n.PeerAddress(); ok {
					count++
				}
			}
			return count
		},
		NextChange: t.nextChange,
	})
	// A node's image may get the cluster while the node is connected, so its
	// structure counts beside its connection.
	changed := func(_ context.Context, n *client.Node) {
		if upkept(n) {
			_, ok := timeTarget(n)
			t.follow(n.ID(), ok)
		}
	}
	structure := func(ctx context.Context, n *client.Node, ep *client.Endpoint, c *client.Cluster) {
		if ep.Number() == 0 && c.ID() == tsdef.ClusterID {
			changed(ctx, n)
		}
	}
	left := func(_ context.Context, n *client.Node) { t.keeper.Unregister(n.ID()) }
	t.stops = []func(){
		r.OnNodeConnectionStateChanged(func(ctx context.Context, n *client.Node, _ client.ConnectionState) { changed(ctx, n) }),
		r.OnNodeClusterInstalled(structure),
		r.OnNodeClusterDeleted(structure),
		r.OnNodeEvent(func(_ context.Context, n *client.Node, e client.RecordedEvent) {
			if e.Path.Endpoint == 0 && e.Path.Cluster == tsdef.ClusterID && e.Path.Event == tsdef.EventTimeFailure {
				t.keeper.TimeFailure(n.ID())
			}
		}),
		r.OnNodeDecommissioned(left),
		r.OnNodeDeleted(left),
	}
}

// follow takes a connected node into the service, or out of it when it has
// no TimeSynchronization, or no longer.
func (t *Time) follow(id string, hasCluster bool) {
	if hasCluster {
		t.keeper.Register(id)
	} else {
		t.keeper.Unregister(id)
	}
}

// upkept is whether the controller keeps n up now: it is connected, by the
// subscription the controller holds on its own.
func upkept(n *client.Node) bool {
	return n.ConnectionState() == client.Connected && n.AutoSubscribe()
}

// nextChange is the time until the source's zone changes its offset.
func (t *Time) nextChange() (time.Duration, bool) {
	now, err := t.src.Now()
	if err != nil || t.src.Location == nil {
		return 0, false
	}
	next, ok := timesync.PlanOf(t.src.Location, now, timesync.Limits{}).NextChange(now)
	return next.Sub(now), ok
}

// close stops observing the nodes, ends the service and the pushes under way,
// and waits for them until ctx ends.
func (t *Time) close(ctx context.Context) error {
	if t == nil || t.keeper == nil {
		return nil
	}
	for _, stop := range t.stops {
		stop()
	}
	return t.keeper.Close(ctx)
}
