// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/node"

	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// otaApplier is the daemon's [node.OTAApplier].
//
// A product applies an image by installing it and restarting into it; the
// requestor then reports the update at the next start (matter.js
// OtaSoftwareUpdateRequestorServer.ts #handlePreviousUpdateOnStart). This
// example cannot flash itself, so it validates the image, keeps it under
// dir/applied/ for an operator, and keeps running the old version — which
// the requestor reports as a failed update after the next restart, as it
// must.
//
// In harness mode it instead reports the image's version as running at
// once, without a restart, and runs the requestor's start-up path in place
// (Restarted): VersionApplied, Applying → Idle, NotifyUpdateApplied. That
// is what the CHIP SU cases read afterwards (TC_SU_2_7 step 7 at the
// harness pin reads SoftwareVersion and the VersionApplied event). The
// matter.js cert requestor does the same through a real restart only when
// started with --rebootAfterApply (support/chip-testing/src/
// OtaRequestorTestInstance.ts:43-48, 151-164); without it, it leaves
// SoftwareVersion alone.
type otaApplier struct {
	vendorID  datatype.VendorID
	productID uint16
	basicInfo *node.BasicInformationServer
	dir       string
	harness   bool
	requestor func() *node.OTARequestorServer
	logger    *slog.Logger
	// clock paces restartedWhenIdle's wait for Idle; nil is clock.System.
	clock clock.Clock
	// life is the daemon's lifetime (compose's ctx, which ends before the
	// node stops): restartedWhenIdle gives up with it rather than emit on
	// a stopped node (R2-P6-conc-2612). Nil is a lifetime without end.
	life context.Context
}

var _ node.OTAApplier = (*otaApplier)(nil)

// RequestUserConsent implements [node.OTAApplier]. The daemon has no
// user to ask; it declares CanConsent only in harness mode, where it
// consents as the matter.js cert requestor does
// (OtaRequestorTestInstance.ts:166-168 at db91886c).
func (a *otaApplier) RequestUserConsent(context.Context, uint32, string) (bool, error) {
	return a.harness, nil
}

// ApplyUpdate implements [node.OTAApplier]: the image's payload digest
// and total size hold, its version is the one the provider offered, it
// carries a payload, and its vendor and product are this node's (a zero
// field applies to every vendor or product, OtaImageHeader.ts:26-41) —
// then it is moved out of the download location, as an applied or
// abandoned file must be (OtaSoftwareUpdateRequestorServer.ts:153-159).
//
// These checks are the image format's, not the image's authenticity:
// nothing here verifies who made it. matter.js's requestor says the same
// of its default validation — "The method SHALL be overridden to add
// additional checks like validating the signature of the file."
// (packages/node/src/behaviors/ota-software-update-requestor/
// OtaSoftwareUpdateRequestorServer.ts:1165 at effbe2151). A product
// verifies its vendor's signature over the payload before it installs the
// image (R2-P6-sec-2616).
func (a *otaApplier) ApplyUpdate(ctx context.Context, newSoftwareVersion uint32, file string) error {
	header, err := a.verify(newSoftwareVersion, file)
	if err != nil {
		_ = os.Remove(file)
		return err
	}
	appliedDir := filepath.Join(a.dir, "applied")
	if err := os.MkdirAll(appliedDir, 0o750); err != nil {
		// Out of the download location on this path too (R2-P6-err-2611).
		_ = os.Remove(file)
		return err
	}
	kept := filepath.Join(appliedDir, fmt.Sprintf("ota-%04x-%04x-v%d.ota", a.vendorID, a.productID, newSoftwareVersion))
	if err := os.Rename(file, kept); err != nil {
		_ = os.Remove(file)
		return err
	}
	if !a.harness {
		a.logger.Info("ota.image_stored",
			slog.Uint64("version", uint64(newSoftwareVersion)), slog.String("path", kept),
			slog.String("hint", "verify its vendor signature, install it and restart; this example does neither"))
		return nil
	}
	// A device that flashes its image stays in Applying until it reboots;
	// applied in place, the requestor would leave Applying a millisecond
	// after entering it, inside one subscription tick, and a subscriber
	// would only ever see the Idle that follows. TC-SU-2.2 step 5 waits
	// for Applying on its UpdateState subscription (TC_SU_2_2.py:1232-1262
	// at the harness pin) and timed out on exactly that (run 38154468426).
	if err := sleepCtx(ctx, otaHarnessApplyHold); err != nil {
		return err
	}
	if err := a.basicInfo.SetSoftwareVersion(ctx, newSoftwareVersion, header.SoftwareVersionString); err != nil {
		return err
	}
	a.logger.Info("ota.applied_in_place", slog.Uint64("version", uint64(newSoftwareVersion)))
	// The requestor returns to Idle once this returns; the start-up path
	// runs after that, as a restart would.
	go a.restartedWhenIdle(a.lifetime()) //nolint:contextcheck // the restart outlives the apply request and ends with the daemon (R2-P6-conc-2612)
	return nil
}

// lifetime is life, or a context without end.
func (a *otaApplier) lifetime() context.Context {
	if a.life != nil {
		return a.life
	}
	return context.Background()
}

// otaHarnessApplyHold is how long the in-place apply of --ota-harness stays
// in Applying: eight ticks of the subscription engine (250 ms,
// im/subscription/manager.go:185), so the state is reported before the
// requestor returns to Idle.
const otaHarnessApplyHold = 2 * time.Second

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *otaApplier) verify(version uint32, file string) (node.OTAImageHeader, error) {
	f, err := os.Open(filepath.Clean(file)) //nolint:gosec // the requestor names its own download location
	if err != nil {
		return node.OTAImageHeader{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return node.OTAImageHeader{}, err
	}
	size := uint64(fi.Size()) //nolint:gosec // a file size is not negative
	h, err := node.ReadOTAImage(f, io.Discard, &size)
	if err != nil {
		return node.OTAImageHeader{}, err
	}
	switch {
	case h.SoftwareVersion != version:
		return h, fmt.Errorf("ota: image is version %d but the provider announced %d", h.SoftwareVersion, version)
	case h.PayloadSize == 0:
		return h, errors.New("ota: image carries no payload")
	case h.VendorID != 0 && h.VendorID != a.vendorID:
		return h, fmt.Errorf("ota: image is for vendor 0x%04x, this node is 0x%04x", h.VendorID, a.vendorID)
	case h.ProductID != 0 && h.ProductID != a.productID:
		return h, fmt.Errorf("ota: image is for product 0x%04x, this node is 0x%04x", h.ProductID, a.productID)
	}
	return h, nil
}

// restartedWhenIdle waits for the requestor to leave Applying, then runs
// the start-up path a restart into the new version runs: BasicInformation
// StartUp with the version now running — the event a node emits on every
// start (node.Node.Start), which the matter.js cert requestor's restart
// into its applied image emits too and TC-SU-2.5 waits for
// (support/chip-testing/test/cert/TC-SU-2.5.test.ts:89-107 at effbe2151) —
// then the requestor's own. It gives up, emitting nothing, once ctx — the
// daemon's lifetime — ends.
func (a *otaApplier) restartedWhenIdle(ctx context.Context) {
	r := a.requestor()
	if r == nil {
		return
	}
	clk := clock.Or(a.clock)
	deadline := clk.Now().Add(10 * time.Second)
	for clk.Now().Before(deadline) {
		if v, _ := r.MatterRead(ctx, otadef.AttrUpdateState); v == uint8(otadef.UpdateStateIdle) {
			break
		}
		clock.Sleep(clk, 10*time.Millisecond, ctx.Done())
		if ctx.Err() != nil {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if a.basicInfo != nil {
		a.basicInfo.EmitStartUp(ctx)
	}
	r.Restarted(ctx)
}
