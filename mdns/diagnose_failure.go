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

// CodeNotPublished is the code of the finding [DiagnoseNotPublished] reports: the
// advertiser refused a record, which its owner offers again. An Error.
const CodeNotPublished = "record_not_published"

// DiagnoseNotPublished reports [CodeNotPublished] for the record instance that the
// advertiser refused with err, and nothing for nil. [Diagnose] sees the records
// that are published alone.
func DiagnoseNotPublished(instance string, err error) []Finding {
	if err == nil {
		return nil
	}
	return []Finding{{
		Severity: SeverityError,
		Code:     CodeNotPublished,
		Message: "The mDNS advertiser refused the record (" + err.Error() + "); nothing finds this service " +
			"until the advertiser takes the record, which is offered again after growing pauses.",
		Service: instance,
	}}
}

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
