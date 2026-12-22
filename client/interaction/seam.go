// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import "thingfabric.dev/go-fabric/internal/interactionseam"

func init() {
	interactionseam.PeerSubscription = (*Subscriptions).getPeer
	interactionseam.Blocked = (*Subscriptions).isBlocked
}
