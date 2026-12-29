// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// Benchmarks for the report-data path — the work a bridge does most of once
// a controller is paired.
//
// The priming source is where a wildcard Subscribe lands: it runs
// every requested path through the dispatcher, authorizes each result,
// evaluates the DataVersion filters, sorts the report and formats one
// diagnostic line per attribute. A controller subscribes again after every lost
// session, so this is not a once-per-pairing cost, and it scales with the fleet rather than with the
// request: one wildcard path over a 30-endpoint bridge produces a report
// entry per attribute of every endpoint.
//
// It lives in package bridge because that is where the function lives; the
// fixture is the same populated topology the chunking tests use, so the
// benchmark and those tests measure the same shape.
//
// Everything expensive — the UDP listener, the assembly, the subscribe
// request — is built before the timer starts. The timed loop calls only
// Bridge.primingReport, the priming report drained whole, which sends
// nothing over the wire.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// Sinks. Package-level so the report cannot be optimised away.
var (
	benchReport      im.ReportData
	benchMatched     int
	benchReportBytes []byte
)

// newBenchBridge is newStartedBridge for a benchmark: same construction,
// but on testing.TB and with a discarding logger so log formatting never
// lands in the timed region. It is a separate helper rather than a widened
// signature on the test one so the tests keep their default logger.
func newBenchBridge(tb testing.TB, snap Snapshotter) *Bridge {
	tb.Helper()
	b, err := New(
		snap,
		nil,
		Config{
			Version: versiontest.Profile(),
			Listen:  "127.0.0.1:0",
		},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	skipRequiredPortCheck(b)
	if err := b.Start(ctx); err != nil {
		tb.Fatalf("Start: %v", err)
	}
	tb.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = b.Stop(stopCtx)
	})
	return b
}

// BenchmarkPrimingReportWildcard measures the Subscribe-Initial
// assembly for a single fully-wildcard
// attribute path, which expands to every attribute of every endpoint. That
// expansion is the reason the cost belongs to the fleet size and not to the
// request, and it is what a regression in the dispatcher, the authorization
// gate or the per-attribute diagnostic loop would show up in first.
func BenchmarkPrimingReportWildcard(b *testing.B) {
	br := newBenchBridge(b, manyTempSensorsSnapshotterForTest())
	dispatcher := br.Dispatcher()
	if dispatcher == nil {
		b.Fatal("dispatcher nil after Start — topology not assembled")
	}
	req := im.SubscribeRequest{
		AttributeRequests: []im.ConcreteAttributePath{{}}, // no Has* flag set = wildcard on every level
	}
	// A PASE subscriber: the commissioning channel's implicit Administer
	// reads every attribute; fabric 0 without PASE is denied, and the
	// benchmark measures assembly, not the ACL.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	// One warm-up outside the timed region: the first call populates the
	// per-endpoint DataVersion trackers the dispatcher lazily creates, and
	// a running bridge answers its second subscribe against warm ones.
	if _, matched := br.primingReport(ctx, dispatcher, req); matched == 0 {
		b.Fatal("wildcard subscribe matched no paths — fixture assembles no reportable attributes")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		report, matched := br.primingReport(ctx, dispatcher, req)
		benchReport, benchMatched = report, matched
	}
}

// BenchmarkEncodeReportData measures the other half of the report path: the
// TLV serialisation the bridge runs on every report it sends, through the
// production attribute-value writer rather than a stand-in. Assembly and
// encoding are separately regressible — one is dispatcher and authorization
// work, the other is codec and value-shape work — so they are measured
// apart, over the same report a wildcard Subscribe-Initial produces.
func BenchmarkEncodeReportData(b *testing.B) {
	br := newBenchBridge(b, manyTempSensorsSnapshotterForTest())
	dispatcher := br.Dispatcher()
	if dispatcher == nil {
		b.Fatal("dispatcher nil after Start — topology not assembled")
	}
	// A PASE subscriber, as BenchmarkPrimingReportWildcard.
	report, matched := br.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), dispatcher, im.SubscribeRequest{
		AttributeRequests: []im.ConcreteAttributePath{{}},
	})
	if matched == 0 {
		b.Fatal("wildcard subscribe matched no paths — fixture assembles no reportable attributes")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		buf, err := EncodeReportData(versiontest.IM(), report)
		if err != nil {
			b.Fatalf("EncodeReportData: %v", err)
		}
		benchReportBytes = buf
	}
}

// BenchmarkChunkInitialReportWildcard measures the path a wildcard
// Subscribe-Initial report goes out through, which neither benchmark above
// passes: the chunker admits every report (and with it resolves every
// value), fills the chunks at the UDP budget, and each chunk is encoded
// as the bridge sends it. It is the measure of the per-value cost the
// chunker carries (#625).
func BenchmarkChunkInitialReportWildcard(b *testing.B) {
	br := newBenchBridge(b, manyTempSensorsSnapshotterForTest())
	dispatcher := br.Dispatcher()
	if dispatcher == nil {
		b.Fatal("dispatcher nil after Start — topology not assembled")
	}
	// A PASE subscriber, as BenchmarkPrimingReportWildcard.
	report, matched := br.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), dispatcher, im.SubscribeRequest{
		AttributeRequests: []im.ConcreteAttributePath{{}},
	})
	if matched == 0 {
		b.Fatal("wildcard subscribe matched no paths — fixture assembles no reportable attributes")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c := newReportChunker(nil, im.ReportData{HasSubscription: true, SubscriptionID: 1}, reportChunkPayloadBudget, reportChunkHardCap, sliceAttributeReports(report.Reports), nil)
		for {
			chunk, ok, err := c.Next()
			if err != nil {
				b.Fatalf("chunker: %v", err)
			}
			if !ok {
				break
			}
			buf, err := EncodeReportData(versiontest.IM(), chunk)
			if err != nil {
				b.Fatalf("EncodeReportData: %v", err)
			}
			benchReportBytes = buf
		}
	}
}
