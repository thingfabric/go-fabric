// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ca"
)

// storedFixture is a CA record as [ca.SettingStore] wrote it, in
// testdata/stored: the records of go-fabric 0.45, with test keys made for them.
func storedFixture(t *testing.T, name string) (settings *mapSettings, text string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "stored", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	text = strings.TrimSpace(string(b))
	return &mapSettings{m: map[string]string{ca.DefaultSettingKey.Name(): text}}, text
}

// TestStoredRecordLoadsUnchanged: a record an earlier release wrote loads to
// the certificates it holds, issues a NOC that verifies under them, and is
// written back with its certificate counter moved and nothing else.
func TestStoredRecordLoadsUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, icac := fixedKey(t, 1), fixedKey(t, 2)
	noc, err := fixedKey(t, 3).PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]ca.Config{
		"root":              {},
		"root-icac":         {IntermediateCA: true},
		"offline-root-icac": {IntermediateCA: true},
		"root-signer":       {RootSigner: root},
		"root-icac-signers": {IntermediateCA: true, RootSigner: root, ICACSigner: icac},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings, text := storedFixture(t, name)
			cfg.Store, cfg.Clock = ca.SettingStore{Settings: settings}, clocktest.New(issuedAt)
			rec, _, err := cfg.Store.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			c, err := ca.New(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got := settings.m[ca.DefaultSettingKey.Name()]; got != text {
				t.Fatalf("loading rewrote the record\n%s\nto\n%s", text, got)
			}
			var icacCert []byte
			if rec.ICAC != nil {
				icacCert = rec.ICAC.CertBytes
			}
			if !bytes.Equal(c.RootCert(), rec.RootCertBytes) || !bytes.Equal(c.ICACCert(), icacCert) {
				t.Fatalf("certificates %x and %x, want the stored ones", c.RootCert(), c.ICACCert())
			}
			issued, err := c.GenerateNOC(ctx, noc, 1, 2, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Verifier().Verify(issued, c.ICACCert()); err != nil {
				t.Fatal(err)
			}
			id := func(n uint64) string { return `"nextCertificateId":` + strconv.FormatUint(n, 10) + "," }
			want := strings.Replace(text, id(rec.NextCertificateID), id(rec.NextCertificateID+1), 1)
			if got := settings.m[ca.DefaultSettingKey.Name()]; got != want {
				t.Fatalf("the record after a NOC\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestStoredRecordRefusals: what a stored record is refused for, by name.
func TestStoredRecordRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	other := fixedKey(t, 9)
	bad := []byte{0x15, 0x00}
	for name, c := range map[string]struct {
		fixture string
		cfg     ca.Config
		damage  func(s *ca.Stored)
		want    string
	}{
		"a root key that is none":         {"root", ca.Config{}, func(s *ca.Stored) { s.RootKeyPair.PrivateKey = nil }, "stored root key: "},
		"an ICAC key that is none":        {"root-icac", ca.Config{IntermediateCA: true}, func(s *ca.Stored) { s.ICAC.KeyPair.PrivateKey = []byte{1} }, "stored ICAC key: "},
		"a root certificate that is none": {"root", ca.Config{}, func(s *ca.Stored) { s.RootCertBytes = bad }, "stored root certificate: "},
		"an ICAC that is none":            {"root-icac", ca.Config{IntermediateCA: true}, func(s *ca.Stored) { s.ICAC.CertBytes = bad }, "stored ICAC certificate: "},
		"an ICAC that is none, behind a signer": {
			"root-icac-signers",
			ca.Config{IntermediateCA: true, RootSigner: fixedKey(t, 1), ICACSigner: fixedKey(t, 2)},
			func(s *ca.Stored) { s.ICAC.CertBytes = bad }, "stored ICAC certificate: ",
		},
		"another root signer": {"root-signer", ca.Config{RootSigner: other}, nil, "the root signer's key is not the stored root certificate's"},
		"another ICAC signer": {
			"root-icac-signers",
			ca.Config{IntermediateCA: true, RootSigner: fixedKey(t, 1), ICACSigner: other},
			nil,
			"the ICAC signer's key is not the stored ICAC certificate's",
		},
		"no root signer":     {"root-signer", ca.Config{}, nil, `the root key "external" is not configured (Config.RootSigner)`},
		"no root key":        {"root", ca.Config{}, func(s *ca.Stored) { s.RootKeyPair = nil }, "a root key pair is required without an ICAC"},
		"no ICAC signer":     {"root-icac-signers", ca.Config{IntermediateCA: true, RootSigner: fixedKey(t, 1)}, nil, `the ICAC key "external" is not configured (Config.ICACSigner)`},
		"another root key":   {"root", ca.Config{}, func(s *ca.Stored) { s.RootKeyPair.PrivateKey, _ = other.Bytes() }, "the stored root key is not the stored root certificate's"},
		"another ICAC key":   {"root-icac", ca.Config{IntermediateCA: true}, func(s *ca.Stored) { s.ICAC.KeyPair.PrivateKey, _ = other.Bytes() }, "the stored ICAC key is not the stored ICAC certificate's"},
		"an ICAC not wanted": {"root-icac", ca.Config{}, nil, "the store has an ICAC: true, the configuration asks for one: false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings, _ := storedFixture(t, c.fixture)
			st := ca.SettingStore{Settings: settings}
			if c.damage != nil {
				rec, _, err := st.Load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				c.damage(&rec)
				if err := st.Save(ctx, rec); err != nil {
					t.Fatal(err)
				}
			}
			c.cfg.Store = st
			if _, err := ca.New(ctx, c.cfg); !errors.Is(err, ca.ErrConfig) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("New = %v, want ErrConfig: %s", err, c.want)
			}
		})
	}
}
