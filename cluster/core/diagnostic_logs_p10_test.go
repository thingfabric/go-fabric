// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/bdx"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
)

// quiesceCollectorP10 has a log too large for the response; a collection
// it is asked to start fails.
type quiesceCollectorP10 struct{}

func (quiesceCollectorP10) GetSizeForIntent(context.Context, uint8) (uint64, error) {
	return 2 * MatterDiagnosticLogsInlineCap, nil
}

func (quiesceCollectorP10) GetLogForIntent(context.Context, uint8, int) ([]byte, LogTimestamps, error) {
	return nil, LogTimestamps{}, ErrNoLogs
}

func (quiesceCollectorP10) StartLogCollection(context.Context, uint8) (LogSession, LogTimestamps, error) {
	return nil, LogTimestamps{}, errors.New("no collection")
}

type quiesceOpenerP10 struct{}

func (quiesceOpenerP10) OpenSessionExchange(context.Context, datatype.SessionID) (bdx.Exchange, error) {
	return nil, errors.New("no exchange")
}

// TestDiagLogsRequestWhileQuiescingIsBusy (review II, P10-test-6802): a
// RetrieveLogsRequest for BDX that arrives while MatterClose waits — the
// transfer it cancelled has ended (the slot is free) but the quiesce has not
// returned — answers Busy and starts no transfer behind the quiesce's
// cancel (R4-conc-4155). The transfer's end is set without its signal, so
// the quiesce stays parked while the request is served.
func TestDiagLogsRequestWhileQuiescingIsBusy(t *testing.T) {
	t.Parallel()
	d := mustNew(NewDiagnosticLogs(DiagnosticLogsConfig{Collector: quiesceCollectorP10{}, Exchanges: quiesceOpenerP10{}}))
	_, end, free := d.claimTransfer(context.Background())
	if !free {
		t.Fatal("a new server's transfer slot is taken")
	}

	quiesced := make(chan struct{})
	go func() {
		defer close(quiesced)
		_ = d.MatterClose(context.Background())
	}()
	for {
		d.mu.Lock()
		waits := d.closing > 0
		if waits {
			d.transfer = nil // the transfer ended; its signal is withheld
		}
		d.mu.Unlock()
		if waits {
			break
		}
		runtime.Gosched()
	}

	designator := "logs.txt"
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), diaglogsdef.CmdRetrieveLogsRequest, diaglogsdef.RetrieveLogsRequestRequest{
		Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &designator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := resp.(diaglogsdef.RetrieveLogsResponse); !ok || r.Status != diaglogsdef.StatusBusy {
		t.Errorf("request while the quiesce waits = %+v, want Busy", resp)
	}
	end()
	<-quiesced
}
