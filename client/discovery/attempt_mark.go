// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import "context"

// attemptKey is the context key of a race attempt's [attemptMark].
type attemptKey struct{}

// ModuleRequestKey marks attemptKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (attemptKey) ModuleRequestKey() {}

// attemptMark is what [AttemptAnswered] finds in an attempt's context.
type attemptMark struct{ answered func() }

// AttemptAnswered tells the race whose attempt runs with ctx (or a
// context derived from it) that the attempt's device has answered — for a
// PASE attempt, that its PBKDFParamResponse has arrived. From then the race
// never ends the attempt to give its place to a candidate found later.
// With any other context it does nothing.
func AttemptAnswered(ctx context.Context) {
	if m, ok := ctx.Value(attemptKey{}).(*attemptMark); ok {
		m.answered()
	}
}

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
