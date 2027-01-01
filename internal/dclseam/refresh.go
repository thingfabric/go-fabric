// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam

import (
	"math/rand/v2"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// The pauses after a refresh that failed: the first, and the longest they double up
// to. The values are this module's judgement.
const (
	firstRefreshPause   = time.Minute
	longestRefreshPause = time.Hour
)

// retries is how soon a refresh that failed is made again: the ledger or the
// host's connection is back within minutes as a rule, and a pause that grows to
// an hour asks little of a ledger that is away for days. The random part keeps
// the controllers that lost the ledger together from returning together.
var retries = clock.RetrySchedule{InitialInterval: firstRefreshPause, BackoffFactor: 2, MaximumInterval: longestRefreshPause, JitterFactor: 0.25}

// Refresh says when a periodic refresh of ledger data is due: after its period,
// or sooner after one that may succeed when it is made again. Its owner locks it.
type Refresh struct {
	period  time.Duration
	retries *clock.RetryIntervals
}

// NewRefresh is the schedule of a refresh every period. random draws the jitter,
// a number in [0, 1); nil is math/rand/v2.Float64.
func NewRefresh(period time.Duration, random func() float64) *Refresh {
	if random == nil {
		random = rand.Float64
	}
	return &Refresh{period: period, retries: retries.Intervals(random)}
}

// Next is the pause before the next refresh, after one that ended: the period,
// or with again a pause that grows from a minute to an hour and never passes
// the period. One without again starts the pauses over.
func (r *Refresh) Next(again bool) time.Duration {
	if !again {
		r.retries.Reset()
		return r.period
	}
	pause, _ := r.retries.Next() // the schedule has no end
	return min(pause, r.period)
}
