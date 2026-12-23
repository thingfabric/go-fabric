// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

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

// inPlaceOTAApplier is the node tests' [node.OTAApplier]: it consents, and
// it applies an image in place — the image's version becomes the running
// one at once, and the requestor's start-up path (Restarted) runs once the
// requestor is back in Idle, as after the restart a product makes. The
// reference daemon's --ota-harness applier does the same
// (examples/reference-bridge/ota.go); the module carries no applier of its
// own (node.ErrOTAApplierRequired).
type inPlaceOTAApplier struct {
	mu   sync.Mutex
	node *node.Node
	life context.Context //nolint:containedctx // the applier's lifetime, ended by close
	stop context.CancelFunc
	work sync.WaitGroup
}

var _ node.OTAApplier = (*inPlaceOTAApplier)(nil)

func newInPlaceOTAApplier() *inPlaceOTAApplier {
	a := &inPlaceOTAApplier{}
	a.life, a.stop = context.WithCancel(context.Background())
	return a
}

// otaConfig is the requestor configuration the node tests use: dir, this
// applier, consent declared, and a short wait after an announcement.
func (a *inPlaceOTAApplier) otaConfig(dir string) *node.OTAConfig {
	quick := 250 * time.Millisecond
	return &node.OTAConfig{Dir: dir, Applier: a, CanConsent: true, AnnouncedUpdateQueryDelay: quick}
}

// bind hands the applier the node it applies on and ends its restart
// before the node stops (the cleanup runs before liveNode's).
func (a *inPlaceOTAApplier) bind(t *testing.T, n *node.Node) {
	t.Helper()
	a.mu.Lock()
	a.node = n
	a.mu.Unlock()
	t.Cleanup(func() {
		a.stop()
		a.work.Wait()
	})
}

func (*inPlaceOTAApplier) RequestUserConsent(context.Context, uint32, string) (bool, error) {
	return true, nil
}

func (a *inPlaceOTAApplier) ApplyUpdate(_ context.Context, version uint32, file string) error {
	defer func() { _ = os.Remove(file) }()
	a.mu.Lock()
	n := a.node
	a.mu.Unlock()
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
	if err := n.Root().BasicInformation.SetSoftwareVersion(context.Background(), version, h.SoftwareVersionString); err != nil {
		return err
	}
	a.work.Go(func() { a.restartedWhenIdle(n) })
	return nil
}

// restartedWhenIdle waits for the requestor to leave Applying, then runs
// its start-up path, unless the applier was closed.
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

// TestOTAWithoutApplierFailsNew: an OTA requestor without its Applier
// fails node.New with ErrOTAApplierRequired, inside ErrInvalidConfig — the
// module has no installing default, and matter.js has none either: its
// applyUpdate throws until a product overrides it
// (OtaSoftwareUpdateRequestorServer.ts:1337-1339).
func TestOTAWithoutApplierFailsNew(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.OTA = &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota")}
	n, err := node.New(context.Background(), cfg)
	if !errors.Is(err, node.ErrOTAApplierRequired) || !errors.Is(err, node.ErrInvalidConfig) {
		if n != nil {
			_ = n.Stop(context.Background())
		}
		t.Fatalf("New = %v, want ErrOTAApplierRequired inside ErrInvalidConfig", err)
	}
	cfg.OTA.Applier = newInPlaceOTAApplier()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("with an applier: %v", err)
	}
}
