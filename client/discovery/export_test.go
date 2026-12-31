// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"log/slog"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

// The race's bounds, for the race tests of package discovery_test.
const (
	RaceStaggerCeiling        = raceStaggerCeiling
	MaxRaceAttempts           = maxRaceAttempts
	MaxRaceWaiting            = maxRaceWaiting
	MaxRaceUnwinding          = maxRaceUnwinding
	MaxRaceErrors             = maxRaceErrors
	MaxConcurrentPreparations = maxConcurrentPreparations
)

// RaceWaiting is how many candidates of the race s wait, found and not
// yet released.
func RaceWaiting[W any](s *Session[W]) int {
	k, ok := s.kind.(*raceKind[W])
	if !ok {
		return -1
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.waiting)
}

// NewNamesOn is [NewNames] with the module's test clock and a fixed
// source of retry jitter, for the tests of package discovery_test that
// see the cache only through its exported methods. A nil logger discards.
func NewNamesOn(conn mdns.QueryConn, logger *slog.Logger, clk fabricclock.Clock, random func() uint32) *Names {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return newNames(conn, logger, namesConfig{clock: clk, random: random})
}
