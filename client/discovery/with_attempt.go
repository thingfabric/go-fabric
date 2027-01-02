// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import "context"

// WithAttempt is ctx for work of the attempt that runs with attempt: with it
// [AttemptAnswered] tells that attempt's race. An attempt uses it for a context
// it does not derive from its own, such as its caller's, whose cancel is to
// reach the work at once. Nothing else is taken over, the end of attempt
// neither. Without an attempt's context it returns ctx.
func WithAttempt(ctx, attempt context.Context) context.Context {
	m, ok := attempt.Value(attemptKey{}).(*attemptMark)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, attemptKey{}, m)
}
