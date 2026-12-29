// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package refresh reads attributes again that a subscription does not keep
// current. Some a node never reports by design: the model gives them the
// changes-omitted quality, and a subscriber is not told of their changes. Some
// a product leaves out though it should not.
//
// A [Rule] names the attributes of a node and how often they are read;
// [New] runs rules over a controller. Nothing is read without one. What a
// read brings lands in the node's image, as a report does, and reaches the
// observers of the node.
//
//	svc := refresh.New(ctrl, refresh.Config{Rules: []refresh.Rule{refresh.ThreadTables()}})
//	defer svc.Close(context.Background())
//
// # A rule for a product
//
// The rules here rest on the standard data model. Which product needs what
// beyond it is knowledge of devices and the host's: it writes a Rule of its
// own, over the node's image and the definition of the vendor's cluster it
// brings. The one below reads the consumption of a plug that does not report
// it, and leaves the plug alone once its firmware has the standard cluster:
//
//	refresh.Rule{
//		Name: "example plug", Interval: time.Minute, First: 45 * time.Second,
//		Select: func(n *client.Node) (paths []client.AttributePath) {
//			root := n.Endpoint(0)
//			if info, _ := basicinformation.StateFrom(root.Cluster(basicinformation.ClusterID)); info.VendorId != vendorID {
//				return nil
//			}
//			for _, ep := range n.Endpoints() {
//				if ep.Cluster(electricalpowermeasurement.ClusterID) != nil {
//					return nil
//				}
//				if _, ok := ep.Cluster(plug.ClusterID).Value(plug.AttrWatt); ok {
//					paths = append(paths, client.AttributeAt(ep.Number(), plug.ClusterID, plug.AttrWatt))
//				}
//			}
//			return paths
//		},
//	}
//
// matter.js reads nothing periodically; the behaviour is matterjs-server's
// (packages/ws-controller/src/controller/CustomClusterPoller.ts and
// ThreadDetailsPoller.ts at 9df552b), and registered as ahead of matter.js in
// notes/parity/by_design.md.
package refresh

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/nodecycle"
)

// The shortest times of a rule, matterjs-server's at 9df552b
// (packages/ws-controller/src/controller/CustomClusterPoller.ts:41-63,
// MIN_POLL_INTERVAL and INITIAL_DELAY): every read costs a mesh its airtime
// and a battery its charge.
const (
	// MinInterval is the shortest [Rule].Interval.
	MinInterval = 60 * time.Second
	// MinFirst is the shortest [Rule].First.
	MinFirst = 30 * time.Second
)

// pathsPerRead is how many attributes one read asks for: the number of paths
// every node takes in one, matterjs-server's bound at 9df552b
// (packages/ws-controller/src/controller/ControllerCommandHandler.ts:1416-1432).
const pathsPerRead = 9

// Rule says what is read again, and how often.
type Rule struct {
	// Name names the rule in the log.
	Name string
	// Interval is the time between two rounds over the nodes; 0 is
	// [MinInterval], and so is any time below it, with a warning in the log.
	Interval time.Duration
	// First is the time from the first node to the first round; 0 is
	// [MinFirst], and so is any time below it, with a warning. Rules of several controllers that start
	// together spread out by different values.
	First time.Duration
	// Select returns the attributes to read of a node, by its image; none
	// leaves the node out. It is called as the node connects and as its
	// structure changes, and again before each read, so it must be quick
	// and free of side effects, and it may run on several goroutines. A
	// rule without one does not run, which the log says.
	Select func(n *client.Node) []client.AttributePath
}

// Config configures a [Service].
type Config struct {
	// Rules are the rules to run, each on its own schedule. None reads
	// nothing.
	Rules []Rule
	// Clock is the clock of the schedule; nil is the controller's.
	Clock clock.Clock
	// Logger is the service's logger; nil discards.
	Logger *slog.Logger
}

// Service runs the rules. [Service.Close] ends it; close it before the
// controller. A controller that closes first takes its nodes offline, and
// with the last of them the rules' timers stop.
type Service struct {
	rules []*runner
	stops []func()
}

// New runs cfg's rules over ctrl's nodes: those that are connected now and
// every one that connects later. It serves the nodes with an automatic
// subscription. Within a round one node is read after the other, two
// seconds apart; a long-idle-time node, which is read when it wakes, holds up
// none. Over a controller whose Close has begun it reads nothing.
func New(ctrl *controller.Controller, cfg Config) *Service {
	r := ctrl.Registry()
	if r == nil {
		return &Service{}
	}
	if cfg.Clock == nil {
		cfg.Clock = ctrl.Clock()
	}
	s := newService(cfg, func(id string) member {
		if n := r.Get(id); n != nil {
			return clientMember{n}
		}
		return nil
	})
	s.observe(r)
	for _, n := range r.Nodes() {
		s.update(clientMember{n})
	}
	return s
}

func newService(cfg Config, get func(id string) member) *Service {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Service{}
	for _, rule := range cfg.Rules {
		if rule.Select == nil {
			cfg.Logger.Warn("matter.controller.refresh.rule_without_select", slog.String("rule", rule.Name))
			continue
		}
		s.rules = append(s.rules, newRunner(rule, cfg, get))
	}
	return s
}

func (s *Service) observe(r *client.Registry) {
	changed := func(_ context.Context, n *client.Node) { s.update(clientMember{n}) }
	structure := func(ctx context.Context, n *client.Node, _ *client.Endpoint, _ *client.Cluster) { changed(ctx, n) }
	left := func(_ context.Context, n *client.Node) { s.remove(n.ID()) }
	s.stops = []func(){
		r.OnNodeConnectionStateChanged(func(ctx context.Context, n *client.Node, _ client.ConnectionState) { changed(ctx, n) }),
		r.OnNodeSeeded(changed),
		r.OnNodeClusterInstalled(structure),
		r.OnNodeClusterReplaced(structure),
		r.OnNodeClusterDeleted(structure),
		r.OnNodeDecommissioned(left),
		r.OnNodeDeleted(left),
	}
}

// Close stops the rules, ends the reads under way and returns once none runs,
// or with ctx's error when ctx ends first; a later Close waits again. It must
// not be called from a Select.
func (s *Service) Close(ctx context.Context) error {
	for _, stop := range s.stops {
		stop()
	}
	errs := make([]error, 0, len(s.rules))
	for _, r := range s.rules {
		errs = append(errs, r.cycle.Close(ctx))
	}
	return errors.Join(errs...)
}

// update takes a connected node into the rules that select something of it,
// and out of the others. A node that is away keeps its place, and the rounds
// pass over it; one that was stopped or disabled leaves them.
func (s *Service) update(m member) {
	if m.offline() {
		s.remove(m.id())
		return
	}
	if !m.connected() {
		return
	}
	for _, r := range s.rules {
		if len(m.selects(r.rule)) > 0 {
			r.cycle.Register(m.id())
		} else {
			r.cycle.Unregister(m.id())
		}
	}
}

func (s *Service) remove(id string) {
	for _, r := range s.rules {
		r.cycle.Unregister(id)
	}
}

// runner is one rule at work.
type runner struct {
	rule  Rule
	cycle *nodecycle.Cycle
	get   func(id string) member
	log   *slog.Logger
}

func newRunner(rule Rule, cfg Config, get func(id string) member) *runner {
	r := &runner{rule: rule, get: get, log: cfg.Logger.With(slog.String("rule", rule.Name))}
	first, interval := max(rule.First, MinFirst), max(rule.Interval, MinInterval)
	if rule.First != 0 && rule.First < first || rule.Interval != 0 && rule.Interval < interval {
		r.log.Warn("matter.controller.refresh.rule_slowed", slog.Duration("delay", first), slog.Duration("interval", interval))
	}
	r.cycle = nodecycle.New(nodecycle.Config{
		Clock: cfg.Clock, Logger: r.log, Interval: interval,
		First:    func() time.Duration { return first },
		Eligible: func(id string) bool { m := get(id); return m != nil && m.connected() },
		Deferred: func(id string) bool { m := get(id); return m != nil && m.deferred() },
		Process:  r.process,
	})
	return r
}

// process reads what the rule selects of a node now. A read that fails is
// logged and leaves the node to the next round.
func (r *runner) process(ctx context.Context, id string) {
	m := r.get(id)
	if m == nil {
		return
	}
	for paths := range slices.Chunk(m.selects(r.rule), pathsPerRead) {
		if err := m.read(ctx, paths); err != nil {
			if ctx.Err() == nil {
				r.log.Warn("matter.controller.refresh.read_failed", slog.String("node", id), slog.Any("err", err))
			}
			return
		}
	}
}

// member is a node as the rules need it: a client.Node, or a test's fake.
type member interface {
	id() string
	connected() bool
	// offline is stopped or disabled, not only out of reach.
	offline() bool
	deferred() bool
	selects(r Rule) []client.AttributePath
	read(ctx context.Context, paths []client.AttributePath) error
}

type clientMember struct{ n *client.Node }

func (m clientMember) id() string { return m.n.ID() }

func (m clientMember) connected() bool {
	return m.n.ConnectionState() == client.Connected && m.n.AutoSubscribe()
}

func (m clientMember) offline() bool { return m.n.ConnectionState() == client.Disconnected }

func (m clientMember) deferred() bool { return m.n.Properties().LongIdleTimeOperating }

func (m clientMember) selects(r Rule) []client.AttributePath { return r.Select(m.n) }

// read asks for the values whatever versions the image has: a node leaves a
// cluster out of the answer to a path without an endpoint while its version
// stands, and the version does not tell of a change that is not reported. The
// read is fabric-filtered, as the subscription is, or the image would not take
// it.
func (m clientMember) read(ctx context.Context, paths []client.AttributePath) error {
	_, err := m.n.Read(ctx, client.ReadRequest{Attributes: paths, IncludeKnownVersions: true})
	return err
}
