// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// The requestor's departures from matter.js that a certification case
// checks: the BDX idle window (BD-Spec-OTARequestor-BDXIdleTimeOut,
// TC-SU-2.2), Failure after a failed query
// (BD-Spec-OTARequestor-QueryFailureReason, TC-SU-2.2) and no apply
// without Proceed (BD-Matter-OTARequestor-NoApplyWithoutProceed,
// TC-SU-2.5).

// errNoAck stands in for a transport that no longer reaches the provider:
// neither a BDX status nor a local storage failure.
var errNoAck = errors.New("mrp: message not acknowledged")

// runQuery runs one update query on its own goroutine and returns the
// channel closed when it ends.
func runQuery(h *otaHarness) chan struct{} {
	done := make(chan struct{})
	go func() {
		h.r.performUpdateQuery(context.Background())
		close(done)
	}()
	return done
}

// TestOTARequestor_BDXSilentProviderRetriedWithinIdleWindow: a transfer
// whose provider stops answering is not given up at once. The second
// attempt waits half of bdx.TransferIdleTimeout, the third the rest of it,
// the state staying Downloading; a provider back in time completes the
// update.
func TestOTARequestor_BDXSilentProviderRetriedWithinIdleWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.openErr = func(n int) error {
			if n < 2 {
				return errNoAck
			}
			return nil
		}
		done := runQuery(h)
		for i, want := range []time.Duration{bdx.TransferIdleTimeout / 2, bdx.TransferIdleTimeout / 2} {
			synctest.Wait()
			if got := h.clock.pending(); !slices.Contains(got, want) {
				t.Fatalf("wait %d: pending %v, want %v", i, got, want)
			}
			if h.state() != otadef.UpdateStateDownloading || h.provider.transfers != i+1 {
				t.Fatalf("wait %d: state %d after %d transfers", i, h.state(), h.provider.transfers)
			}
			h.clock.advance(want)
		}
		<-done
		if h.provider.transfers != 3 || len(h.applier.applied) != 1 || len(h.events.of(uint32(otadef.EventDownloadError))) != 0 {
			t.Fatalf("transfers %d applied %v", h.provider.transfers, h.applier.applied)
		}
	})
}

// TestOTARequestor_BDXIdleTimeOutReportsTimeOut: a provider silent for the
// whole idle window ends the download after three attempts, no earlier than
// bdx.TransferIdleTimeout after it was last heard from, with a
// DownloadError and Downloading → Idle for reason TimeOut (TC_SU_2_2.py:898,
// :957-964 at 043d5633).
func TestOTARequestor_BDXIdleTimeOutReportsTimeOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.openErr = func(int) error { return errNoAck }
		start := h.clock.Now()
		done := runQuery(h)
		for range 2 {
			synctest.Wait()
			h.clock.advance(bdx.TransferIdleTimeout / 2)
		}
		<-done
		if elapsed := h.clock.Now().Sub(start); elapsed < bdx.TransferIdleTimeout {
			t.Fatalf("given up after %v", elapsed)
		}
		if h.provider.transfers != otaBdxDownloadAttempts {
			t.Fatalf("%d attempts", h.provider.transfers)
		}
		if errs := h.events.of(uint32(otadef.EventDownloadError)); len(errs) != 1 {
			t.Fatalf("DownloadError %+v", errs)
		}
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.PreviousState != otadef.UpdateStateDownloading || l.NewState != otadef.UpdateStateIdle || l.Reason != otadef.ChangeReasonTimeOut {
			t.Fatalf("last %+v", l)
		}
	})
}

// TestOTARequestor_BDXIdleTimeOutCountsTheBytesReceived: the first attempt
// receives a block, then the provider falls silent. The window opens at that
// failure, the give-up comes no earlier than the window after it, and the
// DownloadError counts the bytes of the attempt that received the block
// (TC_SU_2_2.py:947 at 043d5633), not the 0 of the last attempt.
func TestOTARequestor_BDXIdleTimeOutCountsTheBytesReceived(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.cutAfter = func(n int) int {
			if n == 0 {
				return 2 // ReceiveAccept and the first block
			}
			return 0
		}
		h.provider.openErr = func(n int) error {
			if n > 0 {
				return errNoAck
			}
			return nil
		}
		start := h.clock.Now()
		done := runQuery(h)
		for range 2 {
			synctest.Wait()
			h.clock.advance(bdx.TransferIdleTimeout / 2)
		}
		<-done
		if elapsed := h.clock.Now().Sub(start); elapsed < bdx.TransferIdleTimeout {
			t.Fatalf("given up after %v", elapsed)
		}
		errs := h.events.of(uint32(otadef.EventDownloadError))
		if len(errs) != 1 {
			t.Fatalf("DownloadError %+v", errs)
		}
		if de := errs[0].(otadef.DownloadErrorEvent); de.BytesDownloaded != otaBdxMaxBlockSizeNonTCP { //nolint:forcetypeassert // test
			t.Fatalf("BytesDownloaded %d, want %d", de.BytesDownloaded, otaBdxMaxBlockSizeNonTCP)
		}
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.Reason != otadef.ChangeReasonTimeOut {
			t.Fatalf("last %+v", l)
		}
		// The bubble's virtual time, not the wall clock: the cut transfer's
		// provider goroutine ends on its own 5 s timeout (serveImage).
		time.Sleep(10 * time.Second)
	})
}

// TestOTARequestor_BDXSilentLastAttemptWaitsOutTheWindow: two attempts end
// on a provider status, at once; the third ends silent. The requestor does
// not give up at once with Failure but holds Downloading for the whole
// window, which that failure opened, and then reports TimeOut.
func TestOTARequestor_BDXSilentLastAttemptWaitsOutTheWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.statusAt = func(n int) bdx.StatusCode {
			if n < 2 {
				return bdx.StatusTransferFailedUnknownError
			}
			return 0
		}
		h.provider.openErr = func(n int) error {
			if n == 2 {
				return errNoAck
			}
			return nil
		}
		done := runQuery(h)
		synctest.Wait()
		if got := h.clock.pending(); !slices.Contains(got, bdx.TransferIdleTimeout) || h.state() != otadef.UpdateStateDownloading || h.provider.transfers != 3 {
			t.Fatalf("pending %v, state %d, %d transfers", got, h.state(), h.provider.transfers)
		}
		h.clock.advance(bdx.TransferIdleTimeout)
		<-done
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.PreviousState != otadef.UpdateStateDownloading || l.Reason != otadef.ChangeReasonTimeOut {
			t.Fatalf("last %+v", l)
		}
	})
}

// TestOTARequestor_BDXProviderStatusClosesTheIdleWindow: the first attempt
// ends silent (the window opens), the second on a provider status — the
// provider spoke, so the window closes — and the third silent again: it
// opens a new window and waits all of it, not what was left of the first.
func TestOTARequestor_BDXProviderStatusClosesTheIdleWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.statusAt = func(n int) bdx.StatusCode {
			if n == 1 {
				return bdx.StatusTransferFailedUnknownError
			}
			return 0
		}
		h.provider.openErr = func(n int) error {
			if n != 1 {
				return errNoAck
			}
			return nil
		}
		done := runQuery(h)
		synctest.Wait()
		if got := h.clock.pending(); !slices.Contains(got, bdx.TransferIdleTimeout/2) || h.provider.transfers != 1 {
			t.Fatalf("after the first silence: pending %v, %d transfers", got, h.provider.transfers)
		}
		h.clock.advance(bdx.TransferIdleTimeout / 2)
		synctest.Wait()
		if got := h.clock.pending(); !slices.Contains(got, bdx.TransferIdleTimeout) || h.provider.transfers != 3 || h.state() != otadef.UpdateStateDownloading {
			t.Fatalf("after status then silence: pending %v, %d transfers, state %d; want a fresh whole window", got, h.provider.transfers, h.state())
		}
		h.clock.advance(bdx.TransferIdleTimeout)
		<-done
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.Reason != otadef.ChangeReasonTimeOut {
			t.Fatalf("last %+v", l)
		}
	})
}

// TestOTARequestor_BDXIdleWindowOnTheMonotonicClock: a wall-clock step
// during the window neither shortens nor stretches it; the waits follow the
// clock's monotonic reading.
func TestOTARequestor_BDXIdleWindowOnTheMonotonicClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.openErr = func(int) error { return errNoAck }
		done := runQuery(h)
		synctest.Wait()
		h.clock.StepWall(10 * time.Minute)
		h.clock.advance(bdx.TransferIdleTimeout / 2)
		synctest.Wait()
		if got := h.clock.pending(); !slices.Contains(got, bdx.TransferIdleTimeout/2) || h.provider.transfers != 2 {
			t.Fatalf("after a wall step: pending %v, %d transfers", got, h.provider.transfers)
		}
		h.clock.advance(bdx.TransferIdleTimeout / 2)
		<-done
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.Reason != otadef.ChangeReasonTimeOut || h.provider.transfers != 3 {
			t.Fatalf("last %+v after %d transfers", l, h.provider.transfers)
		}
	})
}

// TestOTARequestor_BDXProviderStatusRetriedAtOnce: a provider that answers
// with a BDX failure status is alive; its attempts follow matter.js — no
// wait, Failure after the third (OtaSoftwareUpdateRequestorServer.ts:1007-1027 at 2fc8945be).
func TestOTARequestor_BDXProviderStatusRetriedAtOnce(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	h.addActive(t)
	h.provider.bdxFail = bdx.StatusTransferFailedUnknownError
	start := h.clock.Now()
	h.r.performUpdateQuery(context.Background())
	if h.provider.transfers != otaBdxDownloadAttempts || h.clock.Now() != start {
		t.Fatalf("%d attempts, %v waited", h.provider.transfers, h.clock.Now().Sub(start))
	}
	tr := h.events.transitions()
	if l := tr[len(tr)-1]; l.Reason != otadef.ChangeReasonFailure {
		t.Fatalf("last %+v", l)
	}
}

// TestOTARequestor_FailedQueryReportsFailure follows TC-SU-2.2 step 6
// (TC_SU_2_2.py:1236-1252 at 043d5633): the provider does not answer the
// QueryImage, and the one transition back is Querying → Idle for reason
// Failure. matter.js reports Success (OtaSoftwareUpdateRequestorServer.ts:
// 641-650 at 2fc8945be). The control is a provider that answers
// NotAvailable: that query succeeded.
func TestOTARequestor_FailedQueryReportsFailure(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer func(int) (provdef.QueryImageResponse, error)
		want   string
	}{
		"no answer": {func(int) (provdef.QueryImageResponse, error) { return provdef.QueryImageResponse{}, errNoAck }, "2>1/2"},
		"control: not available": {func(int) (provdef.QueryImageResponse, error) {
			return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, nil
		}, "2>1/1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newOtaHarness(t, nil)
			loc := h.addActive(t)
			h.provider.answer = c.answer
			h.r.performUpdateQuery(context.Background())
			if want, got := []string{"1>2/1", c.want}, states(h.events.transitions()); !slices.Equal(got, want) {
				t.Errorf("transitions %v, want %v", got, want)
			}
			if h.r.active[h.r.activeIndexLocked(loc)].PreviousQueryTimestamp == nil {
				t.Error("provider not marked as without update")
			}
		})
	}
}

// TestOTARequestor_FailedApplyRequestDropsTheImage follows TC-SU-2.5
// step 2: AwaitNextAction, then an ApplyUpdateRequest that fails. The
// downloaded image is dropped and never applied; the next query asks the
// provider and downloads again, and only its Proceed applies the image.
// matter.js keeps the file and applies it at the next query
// (OtaSoftwareUpdateRequestorServer.ts:600-618, OtaSoftwareUpdateRequestorServer.ts:795-798 at 2fc8945be).
func TestOTARequestor_FailedApplyRequestDropsTheImage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.apply = func(n int) provdef.ApplyUpdateResponse {
			if n == 0 {
				return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionAwaitNextAction, DelayedActionTime: 5}
			}
			return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed}
		}
		h.provider.applyErr = func(n int) error {
			if n == 1 {
				return errNoAck
			}
			return nil
		}
		done := runQuery(h)
		synctest.Wait()
		h.clock.advance(2 * time.Minute) // max(5 s, minimumApplyDelay)
		<-done
		if _, err := os.Stat(h.r.downloadPath()); !os.IsNotExist(err) {
			t.Fatalf("image kept: %v", err)
		}
		if len(h.applier.applied) != 0 {
			t.Fatalf("applied %v without Proceed", h.applier.applied)
		}
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.PreviousState != otadef.UpdateStateApplying || l.Reason != otadef.ChangeReasonFailure {
			t.Fatalf("last %+v", l)
		}

		h.r.performUpdateQuery(context.Background())
		if len(h.provider.queries) != 2 || h.provider.transfers != 2 || len(h.provider.applies) != 3 {
			t.Fatalf("queries %d transfers %d applies %d", len(h.provider.queries), h.provider.transfers, len(h.provider.applies))
		}
		if len(h.applier.applied) != 1 || h.applier.applied[0] != 2 {
			t.Fatalf("applied %v", h.applier.applied)
		}
	})
}

// TestOTARequestor_UpdateTokenOfAnotherLengthIsRefused: an offer whose update
// token the provider's own commands would not take back is refused before
// anything is downloaded. The decoder takes it, as it takes any length in a
// response.
func TestOTARequestor_UpdateTokenOfAnotherLengthIsRefused(t *testing.T) {
	t.Parallel()
	for length, taken := range map[int]bool{7: false, 8: true, 32: true, 33: false} {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.image = h.image(2)
		h.provider.answer = func(int) (provdef.QueryImageResponse, error) {
			r := h.available(2)
			token := make([]byte, length)
			r.UpdateToken = &token
			return r, nil
		}
		h.r.performUpdateQuery(context.Background())
		if got := len(h.provider.applies) != 0; got != taken {
			t.Errorf("a token of %d bytes: applied %t, want %t", length, got, taken)
		}
	}
}
