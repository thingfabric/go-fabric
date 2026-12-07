// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// overPASE is ctx as a commissioner's PASE session sends it: a ctx whose
// subject is not a peer gets a PASE subject (no fabric yet), a peer's
// subject stays. The fail-safe commands count only a PASE subject as the
// session without a fabric (FailSafeArmedFor, Fable W7 C6 A60-R).
func overPASE(ctx context.Context) context.Context {
	if contract.SubjectOf(ctx).IsPeer() {
		return ctx
	}
	return contract.WithSubject(ctx, contract.Subject{AuthMode: contract.AuthModePASE})
}
