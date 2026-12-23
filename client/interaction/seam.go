// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import "thingfabric.dev/go-fabric/internal/interactionseam"

func init() {
	interactionseam.PeerSubscription = (*Subscriptions).getPeer
	interactionseam.Blocked = (*Subscriptions).isBlocked
	interactionseam.SustainForNode = func(o *SustainOptions, node interactionseam.SustainNode) { o.node = node }
}
