// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// panickingApplier is an applier that panics when it applies.
type panickingApplier struct{ *fakeApplier }

func (panickingApplier) ApplyUpdate(context.Context, uint32, string) error {
	panic("the installer is broken")
}

// TestAnApplierThatPanicsDoesNotApply: the requestor is idle again and no update is in
// progress, as after an applier that refuses; left Applying it would query no more.
func TestAnApplierThatPanicsDoesNotApply(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, func(c *OTARequestorConfig) { c.Applier = panickingApplier{&fakeApplier{}} })
	h.addActive(t)
	h.r.prepareApplyUpdate(t.Context(), 2, h.r.downloadPath(), nil, []byte("token-12345678"))
	h.r.mu.Lock()
	prepared := h.r.state == otadef.UpdateStateApplying
	h.r.mu.Unlock()
	if !prepared {
		t.Fatal("the update is not prepared")
	}
	func() {
		defer func() { _ = recover() }()
		h.r.applyPreparedUpdate(t.Context(), pendingApply{version: 2, file: h.r.downloadPath()})
	}()
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	if h.r.state != otadef.UpdateStateIdle || h.r.inProgress != nil {
		t.Errorf("state %v with %+v in progress, want Idle with nothing", h.r.state, h.r.inProgress)
	}
}
