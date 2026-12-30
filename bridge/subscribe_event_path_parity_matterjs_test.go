// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// eventPathDispatcher is a node whose endpoint 0 serves BasicInformation
// (0x0028) with the StartUp event (0x00) and no ReachableChanged (0x03),
// and whose endpoint 1 serves OnOff (0x0006), which has no event.
type eventPathDispatcher struct{ pathDispatcher }

// Version implements [im.Dispatcher].
func (eventPathDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (eventPathDispatcher) EventPathStatus(p im.ConcreteEventPath) contract.Status {
	switch {
	case p.Endpoint == 1 && p.Cluster == 0x0006:
		return contract.StatusUnsupportedEvent // with or without an event named
	case p.Endpoint != 0:
		return contract.StatusUnsupportedEndpoint
	case p.Cluster != 0x0028:
		return contract.StatusUnsupportedCluster
	case p.HasEvent && p.Event != 0x00:
		return contract.StatusUnsupportedEvent
	}
	return contract.StatusSuccess
}

// TestAllowedEventPathsCountsExistingEvents ports matter.js
// packages/node/test/node/EventReadResponseTest.ts:299-325 at 2fc8945be,
// "reads non-existent concrete event": an event the cluster does not have
// is no existent event path (counts.existent 0), so it does not establish
// a subscription on its own. Mirrors EventReadResponse.ts at 2fc8945be:
// #addConcrete answers UnsupportedEvent before it registers the path
// (:216-218, :235) and a wildcard endpoint registers an event only where
// its cluster has it (:286-291); ServerSubscription.ts:727-731 refuses a
// subscription with no existent attribute or event path.
func TestAllowedEventPathsCountsExistingEvents(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		revision := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Endpoint: ep, Cluster: 0x0028, Attribute: clusterRevisionAttributeID, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		}
		onOffRevision := im.ConcreteAttributePath{Endpoint: 1, Cluster: 0x0006, Attribute: clusterRevisionAttributeID, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		d := eventPathDispatcher{pathDispatcher{
			revision(0): {{Path: revision(0), Value: im.AttributeValue{Value: uint16(4)}, Status: contract.StatusSuccess}},
			{Cluster: 0x0028, Attribute: clusterRevisionAttributeID, HasCluster: true, HasAttribute: true}: {
				{Path: revision(0), Value: im.AttributeValue{Value: uint16(4)}, Status: contract.StatusSuccess},
			},
			onOffRevision: {{Path: onOffRevision, Value: im.AttributeValue{Value: uint16(6)}, Status: contract.StatusSuccess}},
			{Endpoint: 1, Attribute: clusterRevisionAttributeID, HasEndpoint: true, HasAttribute: true}: {
				{Path: onOffRevision, Value: im.AttributeValue{Value: uint16(6)}, Status: contract.StatusSuccess},
			},
		}}
		auth := im.EventReadAuthorizer{Version: versiontest.Profile(), Paths: d, Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}
		for _, tc := range []struct {
			name string
			path im.ConcreteEventPath
			want int
		}{
			{"concrete event", im.ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true}, 1},
			{"non-existent concrete event", im.ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, Event: 0x03, HasEndpoint: true, HasCluster: true, HasEvent: true}, 0},
			{"non-existent event, wildcard endpoint", im.ConcreteEventPath{Cluster: 0x0028, Event: 0x03, HasCluster: true, HasEvent: true}, 0},
			{"event, wildcard endpoint", im.ConcreteEventPath{Cluster: 0x0028, Event: 0x00, HasCluster: true, HasEvent: true}, 1},
			// The wildcard-event half: a cluster without events selects no event
			// (EventReadResponse.ts:277-284, `for (const event of
			// cluster.type.events)`).
			{"wildcard event, cluster with events", im.ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, HasEndpoint: true, HasCluster: true}, 1},
			{"wildcard event, cluster without events", im.ConcreteEventPath{Endpoint: 1, Cluster: 0x0006, HasEndpoint: true, HasCluster: true}, 0},
			{"wildcard cluster and event, endpoint without events", im.ConcreteEventPath{Endpoint: 1, HasEndpoint: true}, 0},
		} {
			if got := b.allowedEventPaths(context.Background(), d, auth, []im.ConcreteEventPath{tc.path}); got != tc.want {
				t.Errorf("%s: %d allowed event paths, want %d", tc.name, got, tc.want)
			}
		}
	})
}
