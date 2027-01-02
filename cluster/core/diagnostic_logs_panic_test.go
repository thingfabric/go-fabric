// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingCollector panics when a collection starts.
type panickingCollector struct{ quiesceCollectorP10 }

func (panickingCollector) StartLogCollection(context.Context, diaglogsdef.IntentEnum) (LogSession, LogTimestamps, error) {
	panic("the log store is broken")
}

// TestACollectorThatPanicsFreesTheTransfer: the next request is not Busy, and a close
// waits for no transfer.
func TestACollectorThatPanicsFreesTheTransfer(t *testing.T) {
	t.Parallel()
	d := mustNew(NewDiagnosticLogs(DiagnosticLogsConfig{Version: versiontest.Profile(), Collector: panickingCollector{}, BDX: true}))
	ctx := WithInvokeBDX(contract.WithSubject(t.Context(), contract.InternalSubject()), func(context.Context) (bdx.Exchange, error) { return nil, errors.New("no exchange") })
	designator := "logs.txt"
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the collector's panic does not reach the caller")
			}
		}()
		_, _ = d.MatterInvoke(ctx, diaglogsdef.CmdRetrieveLogsRequest, diaglogsdef.RetrieveLogsRequestRequest{
			Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &designator,
		})
	}()
	_, end, free := d.claimTransfer(t.Context())
	if !free {
		t.Fatal("the transfer that never began holds the server's one slot")
	}
	end()
}
