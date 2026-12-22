// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package subscription implements the Matter subscription state
// machine layered on top of the [im] message codecs.
//
// Matter Core Spec §8.5 governs subscriptions:
//
//   - A commissioner sends SubscribeRequest with a path list, a
//     MinIntervalFloor (lower-bound seconds between reports) and a
//     MaxIntervalCeiling (upper-bound; the bridge MUST report at
//     least this often as a keep-alive).
//   - The bridge accepts or rejects the subscription. On accept it
//     allocates a SubscriptionID and emits an initial ReportData
//     containing the current values for every requested path.
//   - Subsequent reports fire when an attribute changes (gated by
//     MinInterval) or after MaxInterval expires (keep-alive).
//   - An event is reported with the subscription's next report. It asks
//     for one itself — gated by MinInterval like an attribute change —
//     only when a path of the subscriber that covers it is marked urgent;
//     its priority does not matter. Events and attribute changes that are
//     due together leave in one ReportData.
//   - Each subscription is fabric-scoped and counts against the
//     per-fabric MaxSubscriptions quota; a request admitted at the quota
//     with [SubscribeArgs.EvictAtQuota] ends the fabric's oldest.
//
// A [Manager] holds the live subscriptions in memory; its tick
// goroutine ([Manager.Start]) drives every Subscription's MaxInterval
// timer and starts the reports that are due, and attribute changes
// flow in via [Manager.OnAttributeChanged], which the bridge calls for
// a changed attribute.
//
// Subscriptions survive a restart the way matter.js keeps them
// (docs/adr/0008): [Subscription.PeerSubscription] captures the persisted
// form, [Manager.Restore] re-creates a former subscription under its old
// id, and [Manager.SetOnSubscriptionTerminated] tells a subscription that
// ended for good apart from one that merely lost its session. The bridge
// drives the rest — the store, the CASE session to the controller, the
// priming report.
package subscription
