// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// TestPairHonoursAnInstalledRevocationSet: a set installed in the store of a
// running controller refuses the device whose DAC, or PAI, it lists, without
// an online ledger.
func TestPairHonoursAnInstalledRevocationSet(t *testing.T) {
	t.Parallel()
	for _, of := range []string{"DAC", "PAI"} {
		t.Run(of, func(t *testing.T) {
			t.Parallel()
			chain, err := secattestation.BuildTestChain(0xFFF1, 0x8001)
			if err != nil {
				t.Fatal(err)
			}
			trust, err := controller.Trust(attestation.Development, controller.TrustOptions{})
			if err != nil {
				t.Fatal(err)
			}
			site, dev, c := siteController(t,
				fabrictest.Topology{Configure: func(cfg *node.Config) { cfg.Attestation = node.AttestationMaterial{Chain: chain} }},
				func(cfg *controller.Config) { cfg.Attestation = trust })
			der := chain.DAC
			if of == "PAI" {
				der = chain.PAI
			}
			cert, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			set := fmt.Sprintf(`[{"issuer_subject_key_id": "%x", "revoked_serial_numbers": ["%X"]}]`, cert.AuthorityKeyId, cert.SerialNumber.Bytes())
			if got, err := trust.InstallRevocationSet([]byte(set)); err != nil || got.Added != 1 {
				t.Fatalf("InstallRevocationSet = %+v, %v", got, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			err = site.Run(ctx, func(ctx context.Context) error {
				_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{})
				return err
			})
			var refused *attestation.Error
			if !errors.As(err, &refused) || refused.Check != attestation.CertificateRevoked {
				t.Fatalf("Pair = %v, want %s", err, attestation.CertificateRevoked)
			}
		})
	}
}

// TestTrustLeavesTheSnapshotsRoots: a root of the embedded snapshot, added by
// the host as one for tests, is known and stays one of production.
func TestTrustLeavesTheSnapshotsRoots(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("dcl/snapshot/data/paa/*.der")
	if err != nil || len(files) == 0 {
		t.Fatalf("no root in the snapshot's files: %v", err)
	}
	der, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []controller.TrustMode{attestation.Development, attestation.Production} {
		trust, err := controller.Trust(mode, controller.TrustOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := trust.AddPAA(context.Background(), der, false); err != nil || got != attestation.PAAKnown {
			t.Fatalf("%v: AddPAA = %v, %v", mode, got, err)
		}
		if p, ok := trust.PAA(context.Background(), cert.SubjectKeyId); !ok || !p.Production {
			t.Fatalf("%v: the snapshot's root answers %v, production %v", mode, ok, p.Production)
		}
	}
}

// TestNilTrustStoreIsNone: the nil store Trust returns beside an error is no
// trust store of a controller.
func TestNilTrustStoreIsNone(t *testing.T) {
	t.Parallel()
	trust, err := controller.Trust(0, controller.TrustOptions{})
	if trust != nil || !errors.Is(err, controller.ErrConfiguration) {
		t.Fatalf("Trust(0) = %v, %v", trust, err)
	}
	db, err := controller.OpenDB(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := config(db)
	cfg.Attestation = trust
	if _, err := controller.New(context.Background(), cfg); !errors.Is(err, controller.ErrConfiguration) {
		t.Fatalf("New with a nil trust store: %v", err)
	}
}
