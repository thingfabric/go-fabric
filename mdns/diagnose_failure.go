// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

// CodeAdvertiserFailed is the code of the finding [DiagnoseFailure]
// reports: the advertiser's network path stopped for good
// ([Advertiser.Err] — a [Responder] receive loop that gave up after
// repeated read errors, [ErrReceiveStopped]). Queries go unanswered on
// the stopped address family until the owner replaces the advertiser —
// for the module's own, a restart of the node. An Error; its Service is
// empty.
const CodeAdvertiserFailed = "advertiser_failed"

// DiagnoseFailure reports [CodeAdvertiserFailed] for err, the value of an
// [Advertiser.Err], and nothing for nil.
func DiagnoseFailure(err error) []Finding {
	if err == nil {
		return nil
	}
	return []Finding{{
		Severity: SeverityError,
		Code:     CodeAdvertiserFailed,
		Message: "The mDNS advertiser stopped answering queries (" + err.Error() + "); controllers will not " +
			"discover this node until the advertiser is replaced or the node restarts.",
	}}
}
