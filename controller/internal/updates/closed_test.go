// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// TestClosedManagerRefusesChangesAndChecks pins decision A9 at the
// manager: after Close, a consent change and an update check answer
// ErrClosed and store nothing.
func TestClosedManagerRefusesChangesAndChecks(t *testing.T) {
	r := newManagerRig(t, nil)
	r.m.Close()
	ctx := context.Background()
	target := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
	if _, err := r.m.AddUpdateConsent(ctx, testPeer, target); !errors.Is(err, ErrClosed) {
		t.Fatalf("AddUpdateConsent after Close = %v, want ErrClosed", err)
	}
	if err := r.m.ForceUpdate(ctx, testPeer, target); !errors.Is(err, ErrClosed) {
		t.Fatalf("ForceUpdate after Close = %v, want ErrClosed", err)
	}
	if err := r.m.RemoveConsent(testPeer, 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("RemoveConsent after Close = %v, want ErrClosed", err)
	}
	if _, err := r.m.QueryUpdates(ctx, nil, false); !errors.Is(err, ErrClosed) {
		t.Fatalf("QueryUpdates after Close = %v, want ErrClosed", err)
	}
	if err := r.m.CheckForUpdates(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("CheckForUpdates after Close = %v, want ErrClosed", err)
	}
	if r.m.HasConsent(testPeer, 0) {
		t.Fatal("a consent was stored after Close")
	}
}
