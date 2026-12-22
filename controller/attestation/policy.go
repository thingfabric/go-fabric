// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"context"
	"log/slog"
)

// Policy decides whether commissioning proceeds on attestation findings —
// matter.js DeviceAttestationValidator.OnAttestationFailure (DAV:252-266
// at effbe2151) as ControllerCommissioningFlow applies it
// (ControllerCommissioningFlow.ts:
// 129-151, #resolveAttestationFindings :1461-1488 at effbe2151). The
// commissioner applies it; [Validate] does not.
//
// The zero Policy is matter.js's undefined: every finding is accepted with
// a warning — the backward-compatible default matter.js marks for removal
// (:149, :1355).
type Policy struct {
	// OnFailure is the boolean form: true proceeds (each finding logged as
	// accepted), false rejects. Nil is undefined.
	OnFailure *bool
	// Decide is the function form; when set it alone decides (:1344-1350):
	// proceed true proceeds; otherwise a non-empty reason rejects with a
	// commissioning error of that message caused by the underlying error,
	// an empty one rejects with the underlying error; a non-nil err rejects
	// with err verbatim. ctx is the commissioning's, with its
	// cancellation: a provider whose answer the commissioning waits for
	// — a decision that asks a user or a service ends with the pairing.
	Decide func(ctx context.Context, findings []Finding) (proceed bool, reason string, err error)
}

// Accept is the policy `true`.
func Accept() Policy { t := true; return Policy{OnFailure: &t} }

// Reject is the policy `false`.
func Reject() Policy { f := false; return Policy{OnFailure: &f} }

// Resolve applies the policy to findings — matter.js
// ControllerCommissioningFlow.#resolveAttestationFindings
// (ControllerCommissioningFlow.ts:1461-1488 at effbe2151): the function form
// decides alone (:1464-1470); otherwise each finding is logged — a warning
// under the undefined policy, info under true and false — and the
// commissioning proceeds unless the policy is false (:1472-1487). err is
// the function's own error, to be returned verbatim. ctx is the
// commissioning's; Decide gets it.
func (p Policy) Resolve(ctx context.Context, findings []Finding, log *slog.Logger) (proceed bool, reason string, err error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if p.Decide != nil {
		return p.Decide(ctx, findings)
	}
	for _, f := range findings {
		attrs := []any{slog.String("check", string(f.Check)), slog.String("message", f.Message)}
		switch {
		case p.OnFailure == nil:
			log.WarnContext(ctx, "matter.controller.attestation.finding_accepted_for_backward_compatibility", attrs...)
		case *p.OnFailure:
			log.InfoContext(ctx, "matter.controller.attestation.finding_accepted_by_policy", attrs...)
		default:
			log.InfoContext(ctx, "matter.controller.attestation.finding_rejecting", attrs...)
		}
	}
	return p.OnFailure == nil || *p.OnFailure, "", nil
}
