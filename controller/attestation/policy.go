// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"context"
	"log/slog"
)

// OnFindings is what a [Policy] without a function decides about a device
// whose attestation has findings, whatever their level.
type OnFindings uint8

const (
	// Reject ends the commissioning. It is the zero value, so a policy left
	// unset never lets a device pass.
	Reject OnFindings = iota
	// Accept goes on: the host knows the findings do not matter to it.
	Accept
	// AcceptUnjudged goes on as well, with a warning for each finding: the
	// host did not judge them. It is what matter.js does when no
	// onAttestationFailure is set, a default its source marks for removal
	// (ControllerCommissioningFlow.ts:129-151 at effbe2151); here a host
	// states it.
	AcceptUnjudged
)

// Policy decides whether a commissioning proceeds when the attestation of the
// device has findings; a device without any is not asked about. The
// commissioner applies it ([Policy.Resolve]), [Validate] does not. The zero
// Policy rejects.
type Policy struct {
	// On is the decision for every finding, unread when Decide is set.
	On OnFindings
	// Decide, when set, decides alone. It gets every finding at once, the
	// failure that ended the validation last. proceed true goes on; false
	// rejects, with the failure as the error or, when reason is not empty,
	// with an error of that text around it. A non-nil err is the
	// commissioning's error as it is. ctx is the commissioning's, with its
	// cancellation: a provider whose answer the commissioning waits for
	// — a decision that asks a user or a service ends with the pairing.
	Decide func(ctx context.Context, findings []Finding) (proceed bool, reason string, err error)
}

// Resolve applies the policy to findings, of which there is at least one, and
// returns Decide's answer or On's with no reason. On's decision is logged once
// for each finding. Mirrors matter.js ControllerCommissioningFlow.ts:1461-1488
// at effbe2151 (#resolveAttestationFindings) but for the zero value
// (BD-Matter-AttestationPolicy-ZeroRejects).
func (p Policy) Resolve(ctx context.Context, findings []Finding, log *slog.Logger) (proceed bool, reason string, err error) {
	if p.Decide != nil {
		return p.Decide(ctx, findings)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	level, event := slog.LevelInfo, "matter.controller.attestation.finding_rejecting"
	switch p.On {
	case Accept:
		proceed, event = true, "matter.controller.attestation.finding_accepted_by_policy"
	case AcceptUnjudged:
		proceed, level, event = true, slog.LevelWarn, "matter.controller.attestation.finding_accepted_for_backward_compatibility"
	case Reject:
	}
	for _, f := range findings {
		log.Log(ctx, level, event, slog.String("check", string(f.Check)), slog.String("message", f.Message))
	}
	return proceed, "", nil
}
