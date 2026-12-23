// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// sendReportChunks is [Bridge.sendReportChunksNotify] without the final
// wait, for the tests that drive a report's chunks themselves. It has no
// caller outside the tests (review II, R2-P6-doc-0515).
func (b *Bridge) sendReportChunks(target reportSend, report im.ReportData) ([]datatype.MessageCounter, error) {
	counters, _, err := b.sendReportChunksNotify(target, report, false)
	return counters, err
}

// sendInitiatedReport is [Bridge.sendInitiatedReportArmed] without the
// final wait, for the tests that send a report on a fresh exchange
// (review II, R2-P6-doc-0515).
func (b *Bridge) sendInitiatedReport(target reportSend, report im.ReportData) (counters []datatype.MessageCounter, exchangeID datatype.ExchangeID, err error) {
	counters, exchangeID, _, err = b.sendInitiatedReportArmed(target, report, false)
	return counters, exchangeID, err
}
