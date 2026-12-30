// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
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
