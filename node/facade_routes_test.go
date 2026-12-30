// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/bridge"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// The facade's re-exported errors are the bridge's own values.
func TestFacadeErrorsAreTheBridges(t *testing.T) {
	for _, c := range []struct {
		name         string
		facade, base error
	}{
		{"AdministratorWindowOpen", node.ErrAdministratorWindowOpen, bridge.ErrAdministratorWindowOpen},
		{"CommissioningBlocked", node.ErrCommissioningBlocked, bridge.ErrCommissioningBlocked},
		{"ScrubIncomplete", node.ErrScrubIncomplete, store.ErrScrubIncomplete},
		{"FabricNotFound", node.ErrFabricNotFound, store.ErrFabricNotFound},
		{"Unseal", node.ErrUnseal, store.ErrUnseal},
		{"NoSealer", node.ErrNoSealer, store.ErrNoSealer},
		{"OTAImageTooLarge", node.ErrOTAImageTooLarge, dcl.ErrOTAImageTooLarge},
	} {
		if c.facade == nil || !errors.Is(c.facade, c.base) || !errors.Is(c.base, c.facade) {
			t.Errorf("%s: node's %v is not bridge's %v", c.name, c.facade, c.base)
		}
	}
}

// node.NewAESGCMSealer is the store's sealer (#584): what it seals the
// store's own sealer opens, a key of the wrong size is refused, and a node
// store sealed through the facade route reopens with it and refuses
// another key with node.ErrUnseal.
func TestFacadeAESGCMSealerIsTheStores(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s, err := node.NewAESGCMSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	var _ store.Sealer = s
	base, err := store.NewAESGCMSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.Seal([]byte("secret"), []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := base.Open(sealed, []byte("aad")); err != nil || string(plain) != "secret" {
		t.Fatalf("store sealer opens the facade's value: %q, %v", plain, err)
	}
	if _, err := node.NewAESGCMSealer(key[:16]); err == nil {
		t.Fatal("a 16-byte key was accepted")
	}

	ctx := context.Background()
	db := openDB(t, filepath.Join(t.TempDir(), "sealed.db"))
	open := func(sealer store.Sealer) error {
		cfg := minimalConfig(db)
		cfg.Store = withStore(cfg.Store, func(f *storeFields) { f.Sealer = sealer })
		n, err := node.New(ctx, cfg)
		if err != nil {
			return err
		}
		return n.Stop(ctx)
	}
	if err := open(s); err != nil {
		t.Fatalf("New with the facade's sealer: %v", err)
	}
	if err := open(s); err != nil {
		t.Fatalf("New again under the same key: %v", err)
	}
	other, err := node.NewAESGCMSealer(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := open(other); !errors.Is(err, node.ErrUnseal) {
		t.Fatalf("New under another key: %v, want node.ErrUnseal", err)
	}
}

// The OTA download bound is the ledger client's.
func TestFacadeDCLBound(t *testing.T) {
	if node.DCLDefaultMaxImageSize != dcl.DefaultMaxImageSize {
		t.Fatalf("node.DCLDefaultMaxImageSize %d, want dcl's %d", node.DCLDefaultMaxImageSize, dcl.DefaultMaxImageSize)
	}
}

// The commissioning bounds come from secure/setup and secure/spake2.
func TestFacadeCommissioningBounds(t *testing.T) {
	if node.MaxDiscriminator != setup.MaxDiscriminator ||
		node.PBKDFIterationsMin != spake2.IterationsMin || node.PBKDFIterationsMax != spake2.IterationsMax ||
		node.PBKDFSaltMin != spake2.PBKDFMinSaltSize || node.PBKDFSaltMax != spake2.PBKDFMaxSaltSize {
		t.Fatal("a node commissioning bound differs from its source")
	}
	if node.RegulatoryIndoor != gencommdef.RegulatoryLocationTypeIndoor || node.RegulatoryOutdoor != gencommdef.RegulatoryLocationTypeOutdoor ||
		node.RegulatoryIndoorOutdoor != gencommdef.RegulatoryLocationTypeIndoorOutdoor {
		t.Fatal("a regulatory location differs from cluster/core's")
	}
	if got, want := node.SoftwareVersionFromString("v1.2.3"), mattercore.SoftwareVersionFromString("v1.2.3"); got != want {
		t.Fatalf("SoftwareVersionFromString %d, want %d", got, want)
	}
	for _, c := range []struct {
		pin uint32
		ok  bool
	}{
		{testPasscode, true},
		{1, true},
		{99999998, true},
		{0, false},
		{12345678, false},
		{11111111, false},
		{99999999, false},
		{100000000, false},
	} {
		err := node.ValidateSetupPIN(c.pin)
		if (err == nil) != c.ok {
			t.Errorf("ValidateSetupPIN(%d) = %v, want ok %v", c.pin, err, c.ok)
		}
		if err != nil && !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("ValidateSetupPIN(%d) = %v, not ErrInvalidConfig", c.pin, err)
		}
	}
}

// NewCommissioningCredentials draws a secret Config.Validate accepts, a
// fresh one each call, and PairingCodesFor encodes a window's credentials
// as PairingCodes encodes the configured ones.
func TestFacadeCommissioningCredentials(t *testing.T) {
	seen := map[uint32]bool{}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db")))
	for range 32 {
		cm, err := node.NewCommissioningCredentials()
		if err != nil {
			t.Fatal(err)
		}
		cfg := cfg
		cfg.Commissioning = cm
		if err := cfg.Validate(); err != nil {
			t.Fatalf("credentials %+v: %v", cm, err)
		}
		if cm.PBKDFIterations != node.PBKDFIterationsMin || len(cm.Salt) != node.PBKDFSaltMax {
			t.Fatalf("iterations %d, salt %d bytes", cm.PBKDFIterations, len(cm.Salt))
		}
		seen[cm.Passcode] = true
	}
	if len(seen) < 2 {
		t.Fatal("NewCommissioningCredentials drew one passcode only")
	}

	n := newNode(t, cfg)
	p, err := n.SetupPayload()
	qr, manual := p.QR, p.Manual
	if err != nil {
		t.Fatal(err)
	}
	cm := cfg.Commissioning
	qr2, manual2, err := n.PairingCodesFor(node.WindowCredentials{Discriminator: cm.Discriminator, Passcode: cm.Passcode})
	if err != nil || qr2 != qr || manual2 != manual {
		t.Fatalf("PairingCodesFor the configured secret = %q %q %v, want %q %q", qr2, manual2, err, qr, manual)
	}
	other := node.WindowCredentials{Discriminator: 0x123, Passcode: 34567890}
	qr3, manual3, err := n.PairingCodesFor(other)
	if err != nil {
		t.Fatal(err)
	}
	wantQR, err := setup.QRCode(setup.Payload{
		VendorID: cfg.ProductDescription.VendorID, ProductID: cfg.ProductDescription.ProductID,
		Discriminator: other.Discriminator, Passcode: other.Passcode, DiscoveryCaps: setup.DiscoveryOnIP,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantManual, err := setup.ManualCode(other.Discriminator, other.Passcode)
	if err != nil {
		t.Fatal(err)
	}
	if qr3 != wantQR || manual3 != wantManual {
		t.Fatalf("PairingCodesFor = %q %q, want %q %q", qr3, manual3, wantQR, wantManual)
	}

	// A fresh window secret opens a basic window as it is.
	fresh, err := node.NewCommissioningCredentials()
	if err != nil {
		t.Fatal(err)
	}
	w := fresh.WindowCredentials(time.Minute)
	if w.Passcode != fresh.Passcode || w.Discriminator != fresh.Discriminator || w.PBKDFIterations != fresh.PBKDFIterations ||
		!bytes.Equal(w.Salt, fresh.Salt) || w.Timeout != time.Minute {
		t.Fatalf("WindowCredentials = %+v from %+v", w, fresh)
	}
	ctx := context.Background()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.OpenBasicWindow(ctx, w); err != nil {
		t.Fatalf("OpenBasicWindow with fresh credentials: %v", err)
	}
	bad := node.Commissioning{Passcode: fresh.Passcode, PBKDFIterations: node.PBKDFIterationsMax + 1, Salt: fresh.Salt}
	if err := n.OpenBasicWindow(ctx, bad.WindowCredentials(0)); !errors.Is(err, node.ErrInvalidWindowCredentials) {
		t.Fatalf("iterations above the maximum: %v, want ErrInvalidWindowCredentials", err)
	}
}

// FabricInfos carries the store record's fields, Label and VendorID
// included; UniqueID is the value the node pinned in its store.
func TestFacadeFabricInfosAndUniqueID(t *testing.T) {
	ctx := context.Background()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db"))))
	rec := store.FabricRecord{
		FabricID: 0xFAB, NodeID: 0x1234, RootPublicKey: []byte{4, 1, 2, 3},
		VendorID: 0xFFF1, Label: "home", CompressedID: [8]byte{1, 2, 3, 4, 5, 6, 7, 8},
	}
	idx, err := n.Store().AddFabric(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := n.FabricInfos(ctx)
	if err != nil || len(infos) != 1 {
		t.Fatalf("FabricInfos = %+v, %v", infos, err)
	}
	want := node.FabricInfo{
		FabricIndex: idx, FabricID: rec.FabricID, NodeID: rec.NodeID, RootPublicKey: rec.RootPublicKey,
		CompressedFabricID: rec.CompressedID, VendorID: rec.VendorID, Label: rec.Label,
	}
	if got := infos[0]; got.FabricIndex != want.FabricIndex || got.FabricID != want.FabricID || got.NodeID != want.NodeID ||
		!bytes.Equal(got.RootPublicKey, want.RootPublicKey) || got.CompressedFabricID != want.CompressedFabricID ||
		got.VendorID != want.VendorID || got.Label != want.Label {
		t.Fatalf("FabricInfos()[0] = %+v, want %+v", got, want)
	}
	stored, found, err := n.Store().GetSetting(ctx, store.SettingUniqueID)
	if err != nil || !found || stored == "" || n.UniqueID() != stored {
		t.Fatalf("UniqueID %q, stored %q %v %v", n.UniqueID(), stored, found, err)
	}
}

// The aliases are the lower packages' types: the accessors' values and the
// Config fields pass to code written against the originals unconverted.
func TestFacadeAliases(t *testing.T) {
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db"))))
	if !bridgeWindow(n.Bridge().CommissioningWindow()) || !operationalManager(n.Sessions()) || !subscriptionManager(n.Subscriptions()) {
		t.Fatal("an accessor returned nil")
	}
	var snap bridge.Snapshotter
	cfg := node.Config{Surface: surface.Policies{Version: surface.Matter16}, Snapshotter: snap, Network: node.Network{TCP: bridge.TCPConfig{Incoming: true}}}
	if cfg.Snapshotter != nil || !cfg.Network.TCP.Incoming {
		t.Fatal("Config fields did not take the bridge's types")
	}
	if endpointTopology(&node.Topology{Version: versiontest.Profile()}) == nil || len(diagEvent(node.DiagnosticEvent{Message: "m"}).Message) != 1 {
		t.Fatal("Topology or DiagnosticEvent did not pass as the original")
	}
	opts := device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("plug")}
	if deviceKey(opts.StableKey).String() != "plug" {
		t.Fatal("device.Options did not take the endpoint types")
	}
}

func bridgeWindow(w *bridge.CommissioningWindow) bool          { return w != nil }
func operationalManager(m *operational.Manager) bool           { return m != nil }
func subscriptionManager(m *subscription.Manager) bool         { return m != nil }
func endpointTopology(t *endpoint.Topology) *endpoint.Topology { return t }
func diagEvent(e diagevent.Event) diagevent.Event              { return e }
func deviceKey(k device.SourceKey) endpoint.SourceKey          { return k }
