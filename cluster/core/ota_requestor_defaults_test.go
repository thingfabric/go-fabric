// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"slices"
	"testing"
	"time"

	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestOTARequestorConfigDefaults: a requestor whose configuration says nothing
// of it takes updates, and queries at a random second of ten minutes after an
// announcement of an update.
func TestOTARequestorConfigDefaults(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, func(c *OTARequestorConfig) { c.Rand = func(n int) int { return n / 2 } })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if v, _ := h.r.MatterRead(ctx, otadef.AttrUpdatePossible); v != true {
		t.Errorf("UpdatePossible %v, want true", v)
	}
	if _, err := h.r.MatterInvoke(fabricCtx(1), otadef.CmdAnnounceOtaProvider, otadef.AnnounceOtaProviderRequest{
		ProviderNodeId: datatype.NodeID(testProvider), VendorId: 0xFFF1, AnnouncementReason: otadef.AnnouncementReasonUpdateAvailable,
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.clock.pending(); !slices.Equal(got, []time.Duration{301 * time.Second}) {
		t.Errorf("the query is due in %v, want 301 s", got)
	}
}
