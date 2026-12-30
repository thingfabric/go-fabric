// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"net/http"
	"testing"
	"time"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// TestOTARequestor_PayloadDigest: an image whose payload does not have the
// digest its header states is not handed to the applier: the download fails and
// the file is gone.
func TestOTARequestor_PayloadDigest(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	h.addActive(t)
	img := h.image(2)
	img[len(img)-1] ^= 1
	h.provider.image = img
	h.r.performUpdateQuery(context.Background())
	if len(h.applier.applied) != 0 || len(h.provider.applies) != 0 {
		t.Fatalf("applied %v after %d ApplyUpdateRequests, want neither", h.applier.applied, len(h.provider.applies))
	}
	if errs := h.downloadErrors(); len(errs) != 1 || errs[0].BytesDownloaded != uint64(len(img)) {
		t.Fatalf("DownloadError %+v, want one after %d bytes", errs, len(img))
	}
	h.noDownloadLeft(t)
}

// TestOTARequestor_DownloadEndsAfterADay: a download that keeps moving is given
// 24 hours in all, over BDX and over HTTPS; then it fails with TimeOut, the
// file is gone and the provider counts as asked.
func TestOTARequestor_DownloadEndsAfterADay(t *testing.T) {
	t.Parallel()
	ended := func(t *testing.T, h *otaHarness, start time.Time) {
		t.Helper()
		if took := h.clock.Now().Sub(start); took < 24*time.Hour || took > 25*time.Hour {
			t.Errorf("the download ended after %s, want 24 hours", took)
		}
		if errs := h.downloadErrors(); len(errs) != 1 || errs[0].BytesDownloaded == 0 {
			t.Errorf("DownloadError %+v, want one with the bytes received", errs)
		}
		tr := h.events.transitions()
		if l := tr[len(tr)-1]; l.NewState != otadef.UpdateStateIdle || l.Reason != otadef.ChangeReasonTimeOut {
			t.Errorf("last transition %+v, want Idle with TimeOut", l)
		}
		if len(h.applier.applied) != 0 {
			t.Error("the image was applied")
		}
		if a := h.r.active[0].PreviousQueryTimestamp; a == nil || *a < start.Add(24*time.Hour).UnixMilli() {
			t.Errorf("the provider was last asked at %v, want when the download ended", a)
		}
		h.noDownloadLeft(t)
	}

	t.Run("BDX", func(t *testing.T) {
		t.Parallel()
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.provider.image = make([]byte, 1<<20) // more blocks than a day has steps
		copy(h.provider.image, h.image(2))
		start := h.clock.Now()
		h.provider.beforeSend = func() { h.clock.advance(4 * time.Minute) }
		h.r.performUpdateQuery(context.Background())
		ended(t, h, start)
		if h.provider.transfers != 1 {
			t.Errorf("%d transfers, want one", h.provider.transfers)
		}
	})

	t.Run("HTTPS", func(t *testing.T) {
		t.Parallel()
		body := &slowBody{step: 4 * time.Hour}
		h := newOtaHarness(t, func(c *OTARequestorConfig) {
			c.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps}
			c.HTTPSIdleTimeout = 2 * body.step
			c.HTTPClient = body
		})
		body.clock = h.clock
		h.provider.answer = func(int) (provdef.QueryImageResponse, error) {
			return h.offering("https://images.example/image.ota", 2), nil
		}
		h.addActive(t)
		start := h.clock.Now()
		h.r.performUpdateQuery(context.Background())
		ended(t, h, start)
	})
}

// slowBody answers a GET with a body that delivers a byte every step of the
// clock, without an end.
type slowBody struct {
	clock *fakeClock
	step  time.Duration
	ctx   context.Context //nolint:containedctx // the request's
}

func (b *slowBody) Do(req *http.Request) (*http.Response, error) {
	b.ctx = req.Context()
	return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: b}, nil
}

func (b *slowBody) Read(p []byte) (int, error) {
	b.clock.advance(b.step)
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	p[0] = 0
	return 1, nil
}

func (b *slowBody) Close() error { return nil }
