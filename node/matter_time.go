// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
)

// matterTimeParticipant is a cluster server of an endpoint that reads the
// node's Matter time: the Valve with TimeSync (TS, cluster/valve),
// ResourceMonitoring's LastChangedTime (cluster/filter) and the energy
// servers — DeviceEnergyManagement, CommodityTariff, EnergyEVSE
// (cluster/energy, issue 445). The Thermostat's suggestions are none: they
// read the host clock or the host's own source, as matter.js's
// (thermo.ThermostatConfig.SuggestionTime). The root's readers take the UTC directly:
// the event log's EpochTimestamp (im.EventLog.SetUTCClock),
// GeneralDiagnostics' TimeSnapshot and DiagnosticLogs' UTCTimeStamp
// (SetUTCClock). The node hands each participant the root
// TimeSynchronization's UTC in epoch seconds
// (core.TimeSynchronization.MatterEpochSeconds) as its endpoint joins the
// topology, and tells each whenever the node adopts a time — SetUTCTime,
// the trusted time source, the NTP fallback — so a controller reads one time from
// the node, as connectedhomeip's servers read the one system clock
// SetUTCTime sets (SystemClock.cpp:284-306, TimeSynchronizationCluster.cpp:
// 858-875 at 043d5633). A node without the root cluster
// ([TimeSynchronization].Off) has no UTC: it hands none, and refuses a
// participant that requires it ([matterTimeParticipant.RequiresMatterTime]).
type matterTimeParticipant interface {
	// AttachMatterTime hands the server the node's Matter time.
	AttachMatterTime(matterTime clock.MatterTime)
	// MatterTimeChanged tells the server the node adopted a time: the Valve sets
	// AutoCloseTime anew from RemainingDuration.
	MatterTimeChanged()
	// RequiresMatterTime reports whether the server cannot be served
	// without the node's time: the Valve with TS, which connectedhomeip's
	// Startup refuses without a time tracker
	// (ValveConfigurationAndControlCluster.cpp:46-50 at 043d5633). The node
	// refuses such a server when TimeSynchronization is off.
	RequiresMatterTime() bool
}

// matterTimeSync is the topology's Matter time participants, the ones
// told of a change of the root's UTC.
type matterTimeSync struct {
	mu           sync.Mutex
	participants []matterTimeParticipant
	// unwatch ends the watch of the root's UTC (watchMatterTime); nil
	// when nothing is watched.
	unwatch func()
}

// errNoMatterTime is a topology server that needs the node's Matter time
// on a node without the root TimeSynchronization.
var errNoMatterTime = errors.New("node: the server needs the node's Matter time, and TimeSynchronization is off")

// checkMatterTime refuses ep when it, or one of its parts, serves a
// participant that requires the node's Matter time on a node without the
// root TimeSynchronization — before the endpoint joins the Aggregator's
// set, as [Node.checkSurface] refuses, so one such device neither stays
// in the set nor fails every later change. The error names the endpoint's
// stable key (its number is assigned at the reassembly) and the cluster.
func (n *Node) checkMatterTime(ep Endpoint) error {
	if n.root.TimeSynchronization != nil {
		return nil
	}
	entries := surfaceEntries(ep)
	for i := range entries {
		e := &entries[i]
		if e.spec.Source == nil {
			continue
		}
		for _, srv := range e.spec.Source.MatterClusterServers() {
			if p, ok := srv.(matterTimeParticipant); ok && p.RequiresMatterTime() {
				return fmt.Errorf("%w: endpoint %q, cluster 0x%04X", errNoMatterTime, e.key, srv.MatterDescribe().ID)
			}
		}
	}
	return nil
}

// attachMatterTime hands the topology's Matter time participants the
// root TimeSynchronization's UTC and records them. On a node without the
// root cluster a participant that requires the time fails the topology,
// naming its endpoint and cluster — the backstop behind
// [Node.checkMatterTime], which refuses it at the Aggregator's Add and
// Replace; the node's fail-closed form of
// connectedhomeip's Startup refusal (ValveConfigurationAndControlCluster.cpp:
// 46-50 at 043d5633).
func (n *Node) attachMatterTime(t *endpoint.Topology) error {
	ts := n.root.TimeSynchronization
	var ps []matterTimeParticipant
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			p, ok := srv.(matterTimeParticipant)
			switch {
			case !ok:
				continue
			case ts == nil && p.RequiresMatterTime():
				return fmt.Errorf("%w: endpoint %d, cluster 0x%04X", errNoMatterTime, ep.ID, srv.MatterDescribe().ID)
			case ts == nil:
				continue
			}
			p.AttachMatterTime(ts.MatterEpochSeconds)
			ps = append(ps, p)
		}
	}
	n.matterTime.mu.Lock()
	n.matterTime.participants = ps
	n.matterTime.mu.Unlock()
	return nil
}

// watchMatterTime tells the participants whenever the node adopts a time:
// each adoption (core.TimeSynchronization's adoptLocked — SetUTCTime, the
// trusted time source, the NTP fallback) reports UTCTime. A move of the
// host clock or of the PlatformTime source is no adoption and tells
// nobody. Mirrors connectedhomeip's SetUTCTime, which reports UTCTime and
// calls the delegate's UTCTimeAvailabilityChanged
// (TimeSynchronizationCluster.cpp:858-875, the call :868 at 043d5633) —
// for SetUTCTime (:1132) and the trusted source's time (:481) — and which
// the reference application hands to the valve
// (examples/all-clusters-app/linux/ValveControlDelegate.cpp:70-73). chip's
// NTP fallback sets the time through its delegate without the call
// (TimeSynchronizationCluster.cpp:512-525); the node tells its participants
// of that adoption too, since it moves the one time they read.
func (n *Node) watchMatterTime() {
	ts := n.root.TimeSynchronization
	if ts == nil {
		return
	}
	unwatch := ts.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if !slices.Contains(c.Attributes, tsdef.AttrUtcTime) {
			return
		}
		n.matterTime.mu.Lock()
		ps := slices.Clone(n.matterTime.participants)
		n.matterTime.mu.Unlock()
		for _, p := range ps {
			p.MatterTimeChanged()
		}
	})
	n.matterTime.mu.Lock()
	n.matterTime.unwatch = unwatch
	n.matterTime.mu.Unlock()
}

// unwatchMatterTime ends the watch: an adoption after it returned — a late
// NTP answer after [Node.Stop] began — reaches no participant. An adoption
// whose callback already runs is not waited for; it may reach the
// participants once more while Stop goes on (review II, R2-P6-conc-2420).
func (n *Node) unwatchMatterTime() {
	n.matterTime.mu.Lock()
	unwatch := n.matterTime.unwatch
	n.matterTime.unwatch = nil
	n.matterTime.mu.Unlock()
	if unwatch != nil {
		unwatch()
	}
}
