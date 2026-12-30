// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
)

// addNOCLabel commissions one fabric through cfg and returns the Label
// AddNOC stored for it.
func addNOCLabel(t *testing.T, cfg core.OpcredsConfig) string {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	store := newFakeStore()
	if cfg.FailSafe == nil {
		cfg.FailSafe = core.FixedFailSafe(0, false)
	}
	cfg.Store = store
	oc, err := core.NewOperationalCredentials(cfg)
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootRaw := buildCoreSignedCert(t, rootPriv, true, rootPriv)
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: rootRaw}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	nocRaw := buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue: nocRaw, IpkValue: make([]byte, 16), CaseAdminSubject: uint64(testDefaultNodeID), AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	noc, ok := nocAnswerOf(resp)
	if !ok || noc.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC = %#v, want OK", resp)
	}
	fabrics, err := store.ListFabrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fabrics {
		f := &fabrics[i]
		if f.FabricIndex == noc.FabricIndex {
			return f.Label
		}
	}
	t.Fatalf("fabric %d not stored", noc.FabricIndex)
	return ""
}

// TestAddNOC_FabricLabelStartsEmpty: a fabric AddNOC installs has the
// empty Label matter.js's FabricBuilder starts with (Fabric.ts
// `#label = ""`), which TC-OPCREDS-3.7 reads right after commissioning;
// a host-configured InitialFabricLabel replaces it.
func TestAddNOC_FabricLabelStartsEmpty(t *testing.T) {
	t.Parallel()
	if got := addNOCLabel(t, core.OpcredsConfig{Version: versiontest.Profile(), FailSafe: armedFailSafe(0)}); got != "" {
		t.Errorf("Label after AddNOC = %q, want \"\"", got)
	}
	if got := addNOCLabel(t, core.OpcredsConfig{Version: versiontest.Profile(), InitialFabricLabel: "home", FailSafe: armedFailSafe(0)}); got != "home" {
		t.Errorf("Label after AddNOC with InitialFabricLabel = %q, want \"home\"", got)
	}
}

// TestNewOperationalCredentials_RejectsALongInitialLabel: the Label
// constraint is 32 bytes.
func TestNewOperationalCredentials_RejectsALongInitialLabel(t *testing.T) {
	t.Parallel()
	if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), InitialFabricLabel: strings.Repeat("x", 33)}); err == nil {
		t.Fatal("a 33-byte InitialFabricLabel was accepted")
	}
}
