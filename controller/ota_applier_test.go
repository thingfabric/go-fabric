// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/clock"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/node"
)

// rigOTAApplier is the OTA rig device's [node.OTAApplier]; the module
// carries none of its own (node.ErrOTAApplierRequired). It checks the
// image's version and removes the download. In place it also consents and
// runs the image's version at once, then the requestor's start-up path
// (Restarted) once the requestor is back in Idle — what a product's
// restart into the image does, and what the reference daemon's
// --ota-harness applier does (examples/reference-bridge/ota.go).
// Otherwise it declines consent and keeps the running version, as a node
// that stores the image for an operator.
type rigOTAApplier struct {
	inPlace bool
	node    func() *node.Node

	life context.Context //nolint:containedctx // the applier's lifetime, ended by the test's cleanup
	stop context.CancelFunc
	work sync.WaitGroup
}

var _ node.OTAApplier = (*rigOTAApplier)(nil)

// newRigOTAApplier returns the applier; its restart ends before the test's
// earlier cleanups (the site's) run.
func newRigOTAApplier(t *testing.T, inPlace bool, n func() *node.Node) *rigOTAApplier {
	t.Helper()
	a := &rigOTAApplier{inPlace: inPlace, node: n}
	a.life, a.stop = context.WithCancel(context.Background())
	t.Cleanup(func() {
		a.stop()
		a.work.Wait()
	})
	return a
}

func (a *rigOTAApplier) RequestUserConsent(context.Context, uint32, string) (bool, error) {
	return a.inPlace, nil
}

func (a *rigOTAApplier) ApplyUpdate(_ context.Context, version uint32, file string) error {
	defer func() { _ = os.Remove(file) }()
	f, err := os.Open(filepath.Clean(file))
	if err != nil {
		return err
	}
	h, err := otaimage.ExtractPayload(f, io.Discard, nil)
	_ = f.Close()
	if err != nil {
		return err
	}
	if h.SoftwareVersion != version {
		return fmt.Errorf("rig applier: image is version %d, announced %d", h.SoftwareVersion, version)
	}
	if !a.inPlace {
		return nil
	}
	n := a.node()
	if n == nil {
		return errors.New("rig applier: no node")
	}
	if err := n.Root().BasicInformation.SetSoftwareVersion(context.Background(), version, h.SoftwareVersionString); err != nil {
		return err
	}
	a.work.Go(func() { a.restartedWhenIdle(n) })
	return nil
}

// restartedWhenIdle waits for the requestor to leave Applying, then runs
// its start-up path, unless the test ended.
func (a *rigOTAApplier) restartedWhenIdle(n *node.Node) {
	r := n.Root().OTARequestor
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := r.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), otadef.AttrUpdateState); v == uint8(otadef.UpdateStateIdle) {
			break
		}
		if !clock.Sleep(clock.System{}, 10*time.Millisecond, a.life.Done()) {
			return
		}
	}
	if a.life.Err() != nil {
		return
	}
	r.Restarted(a.life)
}
