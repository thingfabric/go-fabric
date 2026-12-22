// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"log/slog"
	"strconv"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// managerTracer is the tracer port of client/exchange's manager
// (internal/exchangeseam, form V), asserted once here: the commissioner
// traces on the tracer of [Context].Exchanges, the client stack's one
// wiring point (concept v16 §D), so it has no tracer field of its own.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var managerTracer = exchangeseam.ManagerTracer.(func(*exchange.Manager) tracing.Port)

// startStep begins the matter.commissioning.step span of step number.sub
// named name (matter.js's CommissioningStep name) under ctx, the
// commissioning's context; the step runs under the context it returns,
// so the spans of its requests are the step's children (concept v16 §E).
func startStep(ctx context.Context, trace tracing.Port, number, sub int, name string) (context.Context, tracing.Span) {
	ctx, sp := trace.Start(ctx, contract.SpanCommissioningStep, contract.SpanInternal)
	if sp.Recording() {
		sp.SetAttributes(
			slog.String(contract.TraceStep, strconv.Itoa(number)+"."+strconv.Itoa(sub)),
			slog.String(contract.TraceName, name),
		)
	}
	return ctx, sp
}

// endStep ends a step's span with the phase it ended in — succeeded,
// skipped or failed, as [StepPhase.String] names them — failed with err
// for every failed step, the recoverable one the flow continues after
// included (concept v16 §E). It clears *span, so the
// [tracing.EndOnPanic] deferred for it ends nothing more.
func endStep(span *tracing.Span, phase StepPhase, err error) {
	sp := *span
	*span = tracing.Span{}
	if sp.Recording() {
		sp.SetAttributes(slog.String(contract.TraceResult, phase.String()))
	}
	if phase == StepFailed {
		sp.Fail(err)
	}
	sp.End()
}
