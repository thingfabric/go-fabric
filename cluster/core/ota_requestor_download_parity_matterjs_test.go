// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"net/http"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// The download bound of the requestor: matter.js
// packages/node/test/behaviors/ota/OtaTest.ts "download attempts" (at
// effbe2151), ported by meaning onto the requestor harness. Its BDX
// provider announces the image's length, so a too-large image is refused
// at the transfer's negotiation.

// downloadError is the one DownloadError the harness recorded.
func (h *otaHarness) downloadError(t *testing.T) otadef.DownloadErrorEvent {
	t.Helper()
	errs := h.events.of(uint32(otadef.EventDownloadError))
	if len(errs) != 1 {
		t.Fatalf("DownloadError %+v, want one", errs)
	}
	return errs[0].(otadef.DownloadErrorEvent) //nolint:forcetypeassert // test
}

// "ends a BDX download over maxDownloadSize without a retry": this node's
// own LengthTooLarge ends the attempts at once, the DownloadError carries
// it, nothing is applied and no partial file is left.
func TestOTARequestor_BDXDownloadOverMaxDownloadSizeEndsWithoutRetry(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, func(c *OTARequestorConfig) { c.MaxDownloadSize = 1000 }) // the harness's image is some 2.5 KB
	h.addActive(t)
	h.r.performUpdateQuery(context.Background())
	if h.provider.transfers != 1 || len(h.applier.applied) != 0 {
		t.Fatalf("%d transfers, applied %v; want one refused transfer", h.provider.transfers, h.applier.applied)
	}
	if de := h.downloadError(t); de.PlatformCode.Null || de.PlatformCode.Value != int64(bdx.StatusLengthTooLarge) || de.BytesDownloaded != 0 {
		t.Fatalf("DownloadError %+v, want platform code LengthTooLarge before any byte", de)
	}
	h.noDownloadLeft(t)
}

// "downloads a BDX image of exactly maxDownloadSize".
func TestOTARequestor_BDXDownloadOfExactlyMaxDownloadSize(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	h.r.cfg.MaxDownloadSize = int64(len(h.provider.image))
	h.addActive(t)
	h.r.performUpdateQuery(context.Background())
	if h.provider.transfers != 1 || len(h.applier.applied) != 1 {
		t.Fatalf("%d transfers, applied %v; want one download applied", h.provider.transfers, h.applier.applied)
	}
}

// "retries a BDX download that the provider ends, also with
// LENGTH_TOO_LARGE": the provider's status is no reason to stop early; the
// DownloadError carries the provider's code after the third attempt.
func TestOTARequestor_BDXDownloadProviderLengthTooLargeIsRetried(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	h.addActive(t)
	h.provider.bdxFail = bdx.StatusLengthTooLarge
	h.r.performUpdateQuery(context.Background())
	if h.provider.transfers != otaBdxDownloadAttempts {
		t.Fatalf("%d attempts, want %d", h.provider.transfers, otaBdxDownloadAttempts)
	}
	if de := h.downloadError(t); de.PlatformCode.Null || de.PlatformCode.Value != int64(bdx.StatusLengthTooLarge) {
		t.Fatalf("DownloadError %+v, want the provider's LengthTooLarge", de)
	}
}

// "refuses to start with a maxDownloadSize of ...": a negative value fails
// the constructor. matter.js refuses a maxDownloadSize of 0 too (OtaTest.ts:2747-2775); here 0
// is the unset field and selects the default, matter.js's 102,400,000
// bytes. Its NaN and infinity have no int64.
func TestOTARequestor_MaxDownloadSizeValidated(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	cfg := h.r.cfg
	cfg.MaxDownloadSize = -1
	if _, err := NewOTASoftwareUpdateRequestor(cfg); err == nil {
		t.Fatal("a negative MaxDownloadSize was accepted")
	}
	cfg.MaxDownloadSize = 0
	r, err := NewOTASoftwareUpdateRequestor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.cfg.MaxDownloadSize != 102_400_000 {
		t.Fatalf("default MaxDownloadSize %d, want 102400000", r.cfg.MaxDownloadSize)
	}
}

// "downloads an HTTPS image of exactly maxDownloadSize", with and without
// Content-Length.
func TestOTARequestorHTTPS_ImageOfExactlyMaxDownloadSize(t *testing.T) {
	t.Parallel()
	for _, contentLength := range []bool{true, false} {
		var img []byte
		s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) { imageHandler(img, contentLength)(w, r) })
		h := newHTTPSHarness(t, s, nil)
		img = h.image(2)
		h.r.cfg.MaxDownloadSize = int64(len(img))
		h.r.performUpdateQuery(context.Background())
		if len(h.applier.applied) != 1 || len(h.downloadErrors()) != 0 {
			t.Fatalf("Content-Length %v: applied %v, DownloadError %+v", contentLength, h.applier.applied, h.downloadErrors())
		}
	}
}
