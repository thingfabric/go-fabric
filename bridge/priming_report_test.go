// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/im"
)

// primingReport is a priming report whole, drained from what the Subscribe
// streams chunk by chunk ([Bridge.newPrimingSource], [Bridge.primingEvents]),
// and how many existent paths it matched.
func (b *Bridge) primingReport(ctx context.Context, dispatcher im.Dispatcher, req im.SubscribeRequest) (report im.ReportData, matched int) {
	src := b.newPrimingSource(ctx, dispatcher, req)
	for rep, ok := src.next(); ok; rep, ok = src.next() {
		report.Reports = append(report.Reports, rep)
	}
	matched = src.matched
	if len(req.EventRequests) > 0 {
		matched += b.primingEventPaths(ctx, dispatcher, req)
		report.EventReports = b.primingEvents(ctx, dispatcher, req, false)
	}
	return report, matched
}
