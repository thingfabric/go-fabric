// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// The announcements: matter.js OtaAnnouncements
// (packages/node/src/behavior/system/software-update/OtaAnnouncements.ts at
// effbe2151) — the daily write of our provider as each node's default
// provider, one node at a time, and the AnnounceOTAProvider command of an
// update.

// announcementDelay is the pause before each node's announcement: at least
// 1 s, matter.js takes 10 s (OtaAnnouncements.ts:41-44 at effbe2151).
const announcementDelay = 10 * time.Second

const (
	announceSimple          = otareq.AnnouncementReasonSimpleAnnouncement
	announceUpdateAvailable = otareq.AnnouncementReasonUpdateAvailable
)

// announcements writes this controller as the default provider of its nodes: a
// round a day over the nodes that are online when it begins, one node at a time
// with a pause before each, so that a fabric of many nodes is not written at
// once. One timer drives it; each step arms the next one when it is done.
//
// The interval runs from one round's begin to the next's, as matter.js's timer
// does (OtaAnnouncements.ts:82-85, OtaAnnouncements.ts:92-103 at effbe2151). A
// round that takes longer than the interval delays the next one until it is
// done; matter.js adds the nodes of the next round to the queue it is working
// off.
type announcements struct {
	m     *Manager
	clock clock.Clock
	log   *slog.Logger

	// round are the nodes still to write, and began is when it began. Both are
	// the steps' own, as interval is after start: two never run at a time.
	interval time.Duration
	round    []exchange.PeerAddress
	began    time.Duration

	// mu guards timer, and orders a step's begin against close.
	mu    sync.Mutex
	timer clock.Timer
	work  sync.WaitGroup
	// life is the announcements' lifetime, under the manager's: an
	// announcement's write runs under it, and close cancels it before it
	// waits for the write (review #153).
	life context.Context
	stop context.CancelFunc
}

func newAnnouncements(m *Manager) *announcements {
	life, stop := context.WithCancel(m.life)
	return &announcements{m: m, clock: m.clock, log: m.log, life: life, stop: stop}
}

// start begins the rounds: the first after 10 to 15 minutes, then one every
// interval, which is at least a day and gets 60 to 180 s of jitter
// (OtaAnnouncements.ts:47-75 at effbe2151); none with an interval of 0 or less.
func (a *announcements) start(interval time.Duration) {
	if interval <= 0 {
		return
	}
	if interval < 24*time.Hour {
		a.log.Warn("ota.announcements.interval_too_short", slog.Duration("interval", interval))
		interval = 24 * time.Hour
	}
	a.interval = interval + time.Duration(math.Floor(a.m.rand()*120)+60)*time.Second
	a.after(10*time.Minute + time.Duration(math.Floor(a.m.rand()*300))*time.Second)
}

// after arms the next step, unless close began.
func (a *announcements) after(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.life.Err() == nil {
		a.timer = a.clock.AfterFunc(d, a.step)
	}
}

// step begins a round, or writes the next node of the one under way.
func (a *announcements) step() {
	a.mu.Lock()
	if a.life.Err() != nil {
		a.mu.Unlock()
		return
	}
	a.work.Add(1)
	a.mu.Unlock()
	defer a.work.Done()
	if len(a.round) == 0 {
		a.began, a.round = a.clock.Monotonic(), a.online()
	} else {
		p := a.round[0]
		a.round = a.round[1:]
		a.announceDefaultProvider(a.life, p)
	}
	if len(a.round) > 0 {
		a.after(announcementDelay)
		return
	}
	a.after(max(0, a.interval-(a.clock.Monotonic()-a.began)))
}

// online are the nodes a round writes: those with an active subscription.
func (a *announcements) online() []exchange.PeerAddress {
	var peers []exchange.PeerAddress
	for _, n := range a.m.cfg.Registry.Nodes() {
		if p, ok := n.PeerAddress(); ok && n.SubscriptionActive() {
			peers = append(peers, p)
		}
	}
	a.log.Debug("ota.announcements.round", slog.Int("nodes", len(peers)))
	return peers
}

// announceDefaultProvider is #announceOtaProvider (OtaAnnouncements.ts:146-200
// at effbe2151): an
// applicable node gets our DefaultOTAProviders record unless it holds the
// same one; a failed write waits for the next day. matter.js deliberately
// sends no Simple Announcement after it (OtaAnnouncements.ts:192-194 at
// effbe2151).
func (a *announcements) announceDefaultProvider(ctx context.Context, p exchange.PeerAddress) {
	n := a.m.nodeAt(p)
	if n == nil || !n.IsCommissioned() {
		return
	}
	ota, ok := peerApplicableForUpdate(n, a.log)
	if !ok {
		return
	}
	providerNodeID, providerEndpoint := a.m.provider()
	record := otareq.ProviderLocation{ProviderNodeId: providerNodeID, Endpoint: providerEndpoint, FabricIndex: a.m.cfg.FabricIndex}
	if held, ok := defaultProvider(n, ota.endpoint, record.FabricIndex); ok && held == record {
		return
	}
	// Fabric-scoped: the write replaces our entry (OtaAnnouncements.ts:171-184
	// at effbe2151).
	value := spec.List[otareq.ProviderLocation]{record}
	statuses, err := n.Write(ctx, []client.WriteRequest{{Path: client.AttributeAt(ota.endpoint, otareq.ClusterID, otareq.AttrDefaultOtaProviders), Value: value}}, client.WriteOptions{})
	if err == nil {
		err = statuses.Err()
	}
	if err != nil {
		a.log.InfoContext(ctx, "ota.announcements.default_provider_failed", slog.String("node", peerString(p)), slog.Any("err", err))
		return
	}
	a.log.DebugContext(ctx, "ota.announcements.default_provider_written", slog.String("node", peerString(p)), slog.Int("endpoint", int(ota.endpoint)))
}

// defaultProvider is the default provider the node's image has for a fabric;
// false for none.
func defaultProvider(n *client.Node, endpoint datatype.EndpointNumber, fabric datatype.FabricIndex) (otareq.ProviderLocation, bool) {
	ep := n.Endpoint(endpoint)
	if ep == nil {
		return otareq.ProviderLocation{}, false
	}
	c := ep.Cluster(otareq.ClusterID)
	if c == nil {
		return otareq.ProviderLocation{}, false
	}
	v, err := c.Decoded(otareq.AttrDefaultOtaProviders)
	list, ok := v.(spec.List[otareq.ProviderLocation])
	if err != nil || !ok {
		return otareq.ProviderLocation{}, false
	}
	i := slices.IndexFunc(list, func(l otareq.ProviderLocation) bool { return l.FabricIndex == fabric })
	if i < 0 {
		return otareq.ProviderLocation{}, false
	}
	return list[i], true
}

// announceOtaProvider invokes AnnounceOTAProvider on the node's requestor
// endpoint. It leaves the queue entry alone; its caller reads the error, which
// can be the network's, the node's or ctx's.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaAnnouncements.ts:252-272
// at effbe2151 (announceOtaProvider).
func (a *announcements) announceOtaProvider(ctx context.Context, n *client.Node, endpoint datatype.EndpointNumber, reason otareq.AnnouncementReasonEnum) error {
	providerNodeID, providerEndpoint := a.m.provider()
	req := otareq.AnnounceOtaProviderRequest{
		ProviderNodeId: providerNodeID, VendorId: a.m.cfg.VendorID, AnnouncementReason: reason, Endpoint: providerEndpoint,
	}
	_, err := n.Invoke(ctx, endpoint, req, client.InvokeOptions{})
	return err
}

// close cancels the lifetime, stops the timer and then waits for the step in
// flight, whose write the cancel ends.
func (a *announcements) close() {
	a.mu.Lock()
	a.stop()
	if a.timer != nil {
		a.timer.Stop()
	}
	a.mu.Unlock()
	a.work.Wait()
}

// otaTarget is peerApplicableForUpdate's result.
type otaTarget struct {
	endpoint datatype.EndpointNumber
	peer     exchange.PeerAddress
}

// peerApplicableForUpdate is peerApplicableForUpdate
// (OtaAnnouncements.ts:202-241 at effbe2151): a node
// with BasicInformation, commissioned, enabled and subscribed — so the
// manager works on current data — with an OTA requestor endpoint
// (#findOtaRequestorEndpointOn, OtaAnnouncements.ts:243-250 at effbe2151).
func peerApplicableForUpdate(n *client.Node, log *slog.Logger) (otaTarget, bool) {
	if _, ok := basicInformation(n); !ok {
		return otaTarget{}, false
	}
	p, ok := n.PeerAddress()
	if !ok || n.Disabled() || !n.SubscriptionActive() {
		log.Info("ota.manager.not_applicable", slog.String("node", n.ID()))
		return otaTarget{}, false
	}
	for _, ep := range n.Endpoints() {
		if c := ep.Cluster(otareq.ClusterID); c != nil && c.Ready() {
			return otaTarget{endpoint: ep.Number(), peer: p}, true
		}
	}
	log.Debug("ota.manager.no_requestor", slog.String("node", n.ID()))
	return otaTarget{}, false
}
