// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package interactionseam carries the one-way seam through which the tests
// of the controller look into the subscription registry of
// client/interaction, which shows a host only what a host needs.
//
// The seam is for tests only, though it ships in every binary that links
// client/interaction: that package installs the hooks from its init, and no
// production path calls them. It must not import client/interaction, so
// each hook is held as any and has its type in its comment.
package interactionseam

// PeerSubscription is func(*interaction.Subscriptions,
// exchange.PeerAddress, uint32) *interaction.Subscription: the peer
// subscription registered by peer and id, nil for none.
var PeerSubscription any

// Blocked is func(*interaction.Subscriptions) bool: whether the registry
// takes no new report.
var Blocked any
