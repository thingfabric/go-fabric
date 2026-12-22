// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/clock"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/node"
)

// inPlaceOTAApplier is the harness requestor's [node.OTAApplier]: it
// consents and applies an image in place — the image's version runs at
// once, and the requestor's start-up path (Restarted) follows once it is
// back in Idle, as after a product's restart. The reference bridge's
// --ota-harness applier does the same (examples/reference-bridge/ota.go).
type inPlaceOTAApplier struct {
	node atomic.Pointer[node.Node]
	life context.Context //nolint:containedctx // the applier's lifetime, ended by the test's cleanup
	stop context.CancelFunc
	work sync.WaitGroup
}

var _ node.OTAApplier = (*inPlaceOTAApplier)(nil)

func newInPlaceOTAApplier() *inPlaceOTAApplier {
	a := &inPlaceOTAApplier{}
	a.life, a.stop = context.WithCancel(context.Background())
	return a
}

// otaConfig is the harness's requestor: dir, this applier, consent
// declared, and a short wait after an announcement.
func (a *inPlaceOTAApplier) otaConfig(dir string) *node.OTAConfig {
	quick := 250 * time.Millisecond
	return &node.OTAConfig{Dir: dir, Applier: a, CanConsent: true, AnnouncedUpdateQueryDelay: &quick}
}

// bind hands the applier its node and ends its restart before the node
// stops (this cleanup runs before startHarness's).
func (a *inPlaceOTAApplier) bind(t *testing.T, n *node.Node) {
	t.Helper()
	a.node.Store(n)
	t.Cleanup(func() {
		a.stop()
		a.work.Wait()
	})
}

func (*inPlaceOTAApplier) RequestUserConsent(context.Context, uint32, string) (bool, error) {
	return true, nil
}

func (a *inPlaceOTAApplier) ApplyUpdate(ctx context.Context, version uint32, file string) error {
	defer func() { _ = os.Remove(file) }()
	n := a.node.Load()
	if n == nil {
		return errors.New("ota test applier: no node bound")
	}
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
		return fmt.Errorf("ota test applier: image is version %d, announced %d", h.SoftwareVersion, version)
	}
	if err := n.Root().BasicInformation.SetSoftwareVersion(ctx, version, h.SoftwareVersionString); err != nil {
		return err
	}
	a.work.Go(func() { a.restartedWhenIdle(n) })
	return nil
}

// restartedWhenIdle waits for the requestor to leave Applying, then runs
// its start-up path, unless the test ended.
func (a *inPlaceOTAApplier) restartedWhenIdle(n *node.Node) {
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
