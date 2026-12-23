// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package node is the facade over the bridge's bring-up: one [Config], one
// [New], [Node.Start] / [Node.Stop] / [Node.Run], and an [Aggregator] the
// host adds its bridged endpoints to (ADR 0018 decision 5).
//
// It mirrors matter.js ServerNode (packages/node/src/node/ServerNode.ts:
// 108-128 create, :276-311 the root endpoint composition) and Node
// (Node.ts:114-132 start, :183-186 run, :193 stop): a node is configured
// by behaviour ids — `network`, `commissioning`, `productDescription`,
// `basicInformation` — and its root carries the system servers without
// the host composing them.
//
// What the facade performs is the reference daemon's bring-up
// (examples/reference-bridge/main.go:76-500 at b4ea1f96^), in the order
// bridge/bridge.go's package doc lists the ports, with every port wired:
//
//   - New: the stores (schemas applied on the StorePath or StoreDB database), the group
//     state, the endpoint assembler, bridge.New, the device-type
//     validation mode, AttachACLLister, AttachGroupMessaging,
//     AttachAuxiliaryACL, AttachDiagnosticEvents, the root servers
//     ([RootClusters]) and AttachRootClusters, the Aggregator servers and
//     AttachAggregatorClusters, then the security wiring —
//     AttachSessionLookup, AttachAckTracker, AttachSubscriptionManager,
//     AttachSessionRegistry, AttachCaseHandlerProvider,
//     AttachSubscriptionStore, AttachCaseInitiatorProvider — the commissioning window
//     (AttachCommissioningWindow, with the PASE provider attached while a
//     window is open), the fabric hooks and the event-number persistence;
//     with Config.OTAProvider the OTA provider and AttachBDXResponder;
//     with Config.CommissionerControl the CommissionerControl server on
//     the Aggregator.
//   - Start: bridge.Start, the DiagnosticLogs provider, StartUp and
//     BootReason, the operational-time keeper, both PartsList providers,
//     the stored fabrics' CASE identities, AttachOperationalResolver (a
//     DNS-SD cache, unless the host attached a resolver before Start),
//     ReestablishFormerSubscriptions,
//     the OTA requestor, AnnounceFabric for each fabric, and the node's
//     own commissioning window when no fabric exists; the OTA provider's
//     ACL entry once a fabric exists (and after each CommissioningComplete).
//
// The citations of examples/reference-bridge files and lines in this
// package name the daemon as it stood before it moved onto the facade
// (commit b4ea1f96^; brief R): the code they cite is the facade's now.
//
// A host that assembles its own topology — its own endpoint.Assembler
// over its own device model — hands the bridge its Snapshotter through
// Config.Snapshotter and gets no [Aggregator]; everything else stays the
// facade's, the group state included (Config.Groups, [Node.Groups]). Its
// operator surface reads [Node.SessionDiagnostics] (the read-only view;
// [Node.Sessions] and [Node.Subscriptions] are the advanced seams below
// it) and removes a fabric without a commissioner through
// [Node.RemoveFabric] (issue #87).
//
// Left to the configuration on purpose: a nil Network.MDNS is the
// node's own Zeroconf with the subtype responder (MDNSOff
// publishes nothing), a nil Config.OTA mounts no OTA requestor, a nil
// Config.OTAProvider no OTA provider, a nil Config.CommissionerControl no
// CommissionerControl server. Left to the host:
// GeneralDiagnostics' TestEventTrigger enable key, the PowerSource
// endpoints of PowerSourceConfiguration, and the bridge's observer hook
// SetOnReassembled — reachable through [Node.Root] and [Node.Bridge]; a
// fabric's installation reaches the host through Observers.OnFabricAdded. The fabric, commissioning-complete and window events reach
// the host through [Config].Observers, chained after the facade's own
// handlers. The events the facade itself observes (OperationalCredentials
// OnFabricRemoved / OnFabricUpdated, GeneralCommissioning
// OnCommissioningComplete, the window's OnTransition, reached through
// [Node.Root] and [Node.Bridge]) take any number of callbacks; the
// facade registers its own at construction, so a host's runs after it and
// cannot remove or replace it. The window itself is the facade's: [Node.OpenOwnWindow]
// opens the node's own window with the configured credentials,
// [Node.OpenBasicWindow] one with other credentials, [Node.CloseWindow]
// closes the open window whoever opened it, [Node.Window] reads it and
// [Node.SetCommissioningBlocked] refuses every new one.
package node
