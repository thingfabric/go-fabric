// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// Composition is the body of a [KindComposition] report, recorded on the
// device side: the node's composition changes (each Reassemble that
// changed the endpoints, their device types or a PartsList), per fabric
// whether a change reached its controllers, whether a controller used a
// new endpoint, a removed one, and the identity changes of the bridged
// devices. What an ecosystem shows after a delivered change is its own
// decision: the node sees delivery and use, not display.
type Composition struct {
	// Trigger is why the report was cut: [TriggerOnDemand].
	Trigger string `json:"trigger" public:"keep"`
	// Endpoints is the composition at the cut, by endpoint number.
	Endpoints []CompEndpoint `json:"endpoints,omitempty"`
	// Changes are the recorded composition changes, oldest first: a
	// bounded ring ([Report].Truncated names what it dropped).
	Changes []CompChange `json:"changes,omitempty"`
	// Uses are the requests that named an endpoint a change added or
	// removed, per fabric.
	Uses []EndpointUse `json:"uses,omitempty"`
	// Events are the record's other observations, oldest first:
	// Reachable transitions, NodeLabel writes and host renames.
	Events []CompEvent `json:"events,omitempty"`
}

// CompEndpoint is one endpoint of a composition: its number, the host's
// key it was assembled from, its device types and its PartsList; for a
// bridged endpoint its identity — UniqueID, the served NodeLabel and
// whether it is reachable. The public variant hashes the key, the
// UniqueID and the NodeLabel.
type CompEndpoint struct {
	Endpoint    uint16   `json:"endpoint" public:"keep"`
	Key         string   `json:"key,omitempty" public:"key"`
	DeviceTypes []uint32 `json:"device_types,omitempty" public:"keep"`
	Parts       []uint16 `json:"parts,omitempty" public:"keep"`
	UniqueID    string   `json:"unique_id,omitempty" public:"uid"`
	NodeLabel   string   `json:"node_label,omitempty" public:"name"`
	Reachable   *bool    `json:"reachable,omitempty"`
}

// CompChange is one composition change: the endpoints it added, removed
// and kept with another surface, the composition before and after (of
// those endpoints and the root, whose PartsList lists every endpoint),
// the root's ConfigurationVersion before and after, the identity
// changes, and per fabric whether the change was delivered.
type CompChange struct {
	At      time.Time `json:"at"`
	Added   []uint16  `json:"added,omitempty" public:"keep"`
	Removed []uint16  `json:"removed,omitempty" public:"keep"`
	// Changed are endpoints that kept their number while their device
	// types or PartsList changed.
	Changed []uint16       `json:"changed,omitempty" public:"keep"`
	Before  []CompEndpoint `json:"before,omitempty"`
	After   []CompEndpoint `json:"after,omitempty"`
	// ConfigurationVersionBefore and ConfigurationVersionAfter are the
	// root BasicInformation's; this module raises it when a returning
	// endpoint's surface differs, not for an added or a removed endpoint
	// (ahead of matter.js, which leaves every raise to the application:
	// BasicInformationServer.ts:132-138 at 2fc8945be).
	ConfigurationVersionBefore uint32 `json:"configuration_version_before,omitempty" public:"keep"`
	ConfigurationVersionAfter  uint32 `json:"configuration_version_after,omitempty" public:"keep"`
	// Identity are the changes of a bridged device's identity the change
	// made: [IdentityUniqueID], [IdentityReused].
	Identity []IdentityChange `json:"identity,omitempty"`
	// Delivery is, per fabric the node held at the change, whether the
	// change reached it.
	Delivery []FabricDelivery `json:"delivery,omitempty"`
	// Restart reports a change found at the node's start against the
	// surfaces the run before persisted: the endpoints it added and
	// changed are listed; an endpoint removed meanwhile is not, and
	// neither is an identity change.
	Restart bool `json:"restart,omitempty"`
}

// The identity changes of [IdentityChange].
const (
	// IdentityUniqueID: the same host key serves a new UniqueID.
	IdentityUniqueID = "unique-id"
	// IdentityReused: an endpoint number now names another device than
	// its last holder (another host key).
	IdentityReused = "endpoint-reused"
)

// IdentityChange is one identity change of an endpoint. Before and After
// are the UniqueIDs ([IdentityUniqueID]) or the host keys
// ([IdentityReused]); the public variant hashes them.
type IdentityChange struct {
	Endpoint uint16 `json:"endpoint" public:"keep"`
	Kind     string `json:"kind" public:"keep"`
	Before   string `json:"before,omitempty" public:"identity"`
	After    string `json:"after,omitempty" public:"identity"`
}

// The delivery states of [FabricDelivery].
const (
	// DeliveryDelivered: a report read after the change and carrying a
	// PartsList the change moved was acknowledged on a subscription of the
	// fabric, or a subscription covering such a PartsList was established
	// after the change and primed it.
	DeliveryDelivered = "delivered"
	// DeliveryPending: a subscription of the fabric lives and has not
	// acknowledged such a report yet.
	DeliveryPending = "pending"
	// DeliveryNotDelivered: the fabric's subscriptions ended without
	// acknowledging such a report.
	DeliveryNotDelivered = "not-delivered"
	// DeliveryNoSubscription: the fabric had no subscription covering a
	// PartsList the change moved at the change, and none since: its
	// controller learns it at its next subscribe or read.
	DeliveryNoSubscription = "no-subscription"
)

// FabricDelivery is one fabric's delivery of a change.
type FabricDelivery struct {
	FabricIndex uint8 `json:"fabric_index" public:"keep"`
	// Subscriptions is how many subscriptions of the fabric lived at the
	// change and covered a PartsList it moved; Wildcard reports a
	// subscription of the fabric with an attribute path without an
	// endpoint — only such a subscription receives a new endpoint's data
	// by report.
	Subscriptions int    `json:"subscriptions" public:"keep"`
	Wildcard      bool   `json:"wildcard,omitempty"`
	State         string `json:"state" public:"keep"`
	// Via is "report" or "priming" for a delivered change.
	Via string    `json:"via,omitempty" public:"keep"`
	At  time.Time `json:"at,omitzero"`
}

// EndpointUse is the requests of one fabric that named an endpoint a
// change added (Removed false) or removed (Removed true, answered
// UNSUPPORTED_ENDPOINT).
type EndpointUse struct {
	Endpoint    uint16    `json:"endpoint" public:"keep"`
	FabricIndex uint8     `json:"fabric_index" public:"keep"`
	Removed     bool      `json:"removed,omitempty"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
	Count       int       `json:"count" public:"keep"`
	// Op is the last request's operation: "read", "subscribe", "write",
	// "invoke".
	Op string `json:"op,omitempty" public:"keep"`
}

// The event kinds of [CompEvent].
const (
	// CompReachable: a bridged endpoint's Reachable changed (OK the new
	// value).
	CompReachable = "reachable"
	// CompLabelWritten: a controller of FabricIndex wrote the endpoint's
	// NodeLabel (Text the label).
	CompLabelWritten = "label-written"
	// CompHostName: the host named the endpoint (Text the name, OK whether
	// it is served: a written label keeps winning).
	CompHostName = "host-name"
)

// CompEvent is one observation of a composition record. The public
// variant hashes Text, a name.
type CompEvent struct {
	At          time.Time `json:"at"`
	Kind        string    `json:"kind" public:"keep"`
	Endpoint    uint16    `json:"endpoint" public:"keep"`
	FabricIndex uint8     `json:"fabric_index,omitempty" public:"keep"`
	OK          bool      `json:"ok,omitempty"`
	Text        string    `json:"text,omitempty" public:"name"`
}
