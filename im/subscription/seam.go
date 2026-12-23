// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

// This file installs the module-internal seam the module's tests drive the
// engine tick through (internal/subscriptionseam). It declares no exported
// identifier on purpose: a tick a test drives by hand is test support, and
// test support on *Manager is production API every consumer sees (review
// #69).

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/internal/subscriptionseam"
)

func init() {
	//nolint:errcheck,forcetypeassert // a subject of another type is a build defect: the resolver panics, by design
	subscriptionseam.Of = func(m any) subscriptionseam.Manager { return seamManager{m.(*Manager)} }
}

// seamManager is the subscriptionseam view of a manager.
type seamManager struct{ m *Manager }

// Tick runs [Manager.tick] and waits for the reports it started.
func (s seamManager) Tick(ctx context.Context, now time.Time) {
	s.m.tick(ctx, now).Wait()
}
