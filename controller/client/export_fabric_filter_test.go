// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/datatype"
)

// The seams of the cache's fabric filter ports (ClientSubscribeTest.ts
// "cache fabric filter" at 862ad75f).

// SettingsEntry and SettingCacheFabricFiltered locate the recorded fabric
// filter in a [Store]: matter.js's `nodes.<id>.cache` record.
const (
	SettingsEntry              = entrySettings
	SettingCacheFabricFiltered = settingCacheFabricFiltered
)

// RecordedCacheFabricFiltered is the recorded fabric filter of the cache,
// nil before one is recorded — ClientNodeStore.cacheFabricFiltered.
func RecordedCacheFabricFiltered(n *Node) *bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if f := n.s.recordedFabricFiltered; f != nil {
		v := *f
		return &v
	}
	return nil
}

// RecordCacheFabricFiltered records the cache's fabric filter as it is,
// forgetting nothing — ClientNodeStore.recordCacheFabricFiltered.
func RecordCacheFabricFiltered(n *Node, filtered bool) error {
	n.mu.Lock()
	w := n.recordCacheFabricFilteredLocked(filtered, nil)
	n.mu.Unlock()
	err := w.wait(context.Background())
	if err == nil {
		n.mu.Lock()
		n.s.recordedFabricFiltered = &filtered
		n.mu.Unlock()
	}
	return err
}

// AdoptFabricFilter is ClientStructure.adoptFabricFilter.
func AdoptFabricFilter(n *Node, filtered bool) error {
	_, err := n.adoptFabricFilter(context.Background(), filtered)
	return err
}

// InvalidateVersion forgets one cluster's version in memory only, the
// stored one kept — DatasourceCache.invalidateVersion.
func InvalidateVersion(n *Node, ep datatype.EndpointNumber, cluster datatype.ClusterID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e := n.s.endpoints[ep]; e != nil {
		if c := e.clusters[cluster]; c != nil && c.cache != nil {
			c.cache.invalidateVersion()
		}
	}
}

// InterceptSubscribe runs each subscription request of the node through f
// in place of the interaction's Subscribe, which subscribe performs —
// ClientSubscribeTest's interceptSubscribe; nil ends it.
func InterceptSubscribe(n *Node, f func(r SubscribeRequest, subscribe func() (*Subscription, error)) (*Subscription, error)) {
	setRequests(n, func(q *testRequests) { q.intercept = f })
}

// DefaultSubscriptionOf is the node's default subscription, nil without
// one — internalsOf(NetworkClient).activeSubscription.
func DefaultSubscriptionOf(n *Node) *Subscription {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.adoptedLocked()
}

// DefaultSubscriptionOwned reports whether a default subscription is held
// or being established — internalsOf(NetworkClient).subscriptionOwner.
func DefaultSubscriptionOwned(n *Node) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.defaultSub != nil
}

// apply is applyIn in the current epoch: the internal tests feed the image
// a report as matter.js's clientStructureOf(peer).mutate does.
func (n *Node) apply(sc scope, r *Report, emitEvents bool) {
	n.applyIn(context.Background(), sc, r, emitEvents, nil)
}

// KnownReadVersions are the version filters a read with req's paths and
// fabric filter sends: KnownVersions refreshing the clusters with a
// changes-omitted attribute (injectVersionFilters' refreshChangesOmitted).
func KnownReadVersions(n *Node, req interaction.ReadRequest) []DataVersionFilter {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.s.withKnownVersions(newScope(req.Attributes, req.NoFabricFilter), req.DataVersionFilters, true)
}

// ICDEntry and ICDKeysEntry locate the ICD client's stored registration in
// a [Store]: its counters and its keys.
const (
	ICDEntry     = entryICD
	ICDKeysEntry = entryICDKeys
)
