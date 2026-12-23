// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/reportchunk"
)

// The tests' short forms of package reportchunk with the bridge's value writer.

// sliceAttributeReports is the source over reports already built.
func sliceAttributeReports(reports []im.AttributeReport) attributeReportSource {
	return reportchunk.Slice(reports)
}

// applyFabricScope applies rep's fabric scope to its value before the
// report is chunked ([reportchunk.ApplyFabricScope]).
func applyFabricScope(rep im.AttributeReport) im.AttributeReport {
	return reportchunk.ApplyFabricScope(rep, defaultAttributeValueWriter)
}

// splitListAttributeReport splits a list attribute whose report alone
// does not fit budget ([reportchunk.SplitList]).
func splitListAttributeReport(rd im.ReportData, rep im.AttributeReport, budget int) ([]im.AttributeReport, bool) {
	return reportchunk.SplitList(rd, rep, budget, defaultAttributeValueWriter)
}
