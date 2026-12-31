// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/internal/attestcert"
	"thingfabric.dev/go-fabric/internal/dclcert"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// checkingModes are the trust modes that check a chain.
var checkingModes = []attestation.TrustMode{attestation.Development, attestation.Production}

// hostRoot mints a self-signed PAA with the key identifier id (nil is the
// key's own) under the subject buildChain's PAIs name as their issuer.
func hostRoot(t *testing.T, id []byte) (der, keyID []byte, key *ecdsa.PrivateKey) {
	t.Helper()
	csa, err := x509.ParseCertificate(secattestation.TestPAAFFF1Cert)
	if err != nil {
		t.Fatal(err)
	}
	key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		id = skid(&key.PublicKey)
	}
	return selfSignedPAA(t, csa.RawSubject, id, 7, key), id, key
}

// selfSignedPAA is a PAA certificate of key.
func selfSignedPAA(t *testing.T, subject, id []byte, serial int64, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), RawSubject: subject,
		NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: notAfterOr(time.Time{}),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true, MaxPathLen: 1,
		SubjectKeyId: id, SignatureAlgorithm: x509.ECDSAWithSHA256,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// hostFixture is an exchange whose PAI the host root of key signed, with a
// Certification Declaration by a signer the online store knows, so the root is
// all that can be a test one.
func hostFixture(t *testing.T, keyID []byte, key *ecdsa.PrivateKey) fixture {
	t.Helper()
	s := defaultSpec()
	s.paiAKID, s.paiSigner = keyID, key
	cd := defaultCD()
	cd.certType, cd.signer, cd.signerSKID = uint8(attestation.CertificationOfficial), storeKey, storeKeySKID
	return newFixture(t, s, cd)
}

func validateWith(f fixture, store attestation.PAAStore) (attestation.Result, error) {
	f.ctx.Store = store
	return attestation.Validate(context.Background(), f.ctx, f.data)
}

func wantCheck(t *testing.T, err error, check attestation.Check) {
	t.Helper()
	var refused *attestation.Error
	if !errors.As(err, &refused) || refused.Check != check {
		t.Fatalf("Validate = %v, want %s", err, check)
	}
}

func add(t *testing.T, s *attestation.TrustStore, der []byte, production bool, want attestation.PAAOutcome) {
	t.Helper()
	if got, err := s.AddPAA(context.Background(), der, production); err != nil || got != want {
		t.Fatalf("AddPAA(production %v) = %v, %v; want %v", production, got, err, want)
	}
}

// TestHostRootByMode: a chain under a root of the host is refused until the
// host adds the root. A test root is then trusted in Development and an error
// finding in Production; a production root is trusted in both. Whether the
// store accepts test certificates stays what the mode says.
func TestHostRootByMode(t *testing.T) {
	for _, mode := range checkingModes {
		for _, production := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v, production %v", mode, production), func(t *testing.T) {
				der, id, key := hostRoot(t, nil)
				store := mustTrust(t, mode, nil, vouched(false))
				accepts := store.AcceptsTestCertificates()
				_, err := validateWith(hostFixture(t, id, key), store)
				wantCheck(t, err, attestation.PaaNotTrusted)

				add(t, store, der, production, attestation.PAAAdded)
				res, err := validateWith(hostFixture(t, id, key), store)
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				if mode == attestation.Production && !production {
					want = []string{"error:TrustedAsTestCertificate"}
				}
				if got := checks(res.Findings); !slices.Equal(got, want) {
					t.Fatalf("findings %v, want %v", got, want)
				}
				if res.TestPAA == production {
					t.Fatalf("TestPAA = %v for a root added with production %v", res.TestPAA, production)
				}
				if store.AcceptsTestCertificates() != accepts || accepts != (mode == attestation.Development) {
					t.Fatalf("AcceptsTestCertificates = %v before the root, %v after it", accepts, store.AcceptsTestCertificates())
				}
			})
		}
	}
}

// TestHostRootLeavesKnownRoots: a certificate with the key identifier of a
// root of the snapshot or the online store takes neither its place nor its
// mark, in any mode and whatever the host says of it.
func TestHostRootLeavesKnownRoots(t *testing.T) {
	for _, mode := range checkingModes {
		for _, held := range []bool{false, true} {
			for name, layers := range map[string][2]attestation.PAAStore{
				"snapshot": {roots(false, attestation.PAA{DER: secattestation.TestPAAFFF1Cert, Production: held}), nil},
				"online":   {nil, roots(false, attestation.PAA{DER: secattestation.TestPAAFFF1Cert, Production: held})},
			} {
				t.Run(fmt.Sprintf("%v, %s, production %v", mode, name, held), func(t *testing.T) {
					store := mustTrust(t, mode, layers[0], layers[1])
					impostor, _, key := hostRoot(t, secattestation.TestPAAFFF1SKID)
					for _, production := range []bool{false, true} {
						add(t, store, secattestation.TestPAAFFF1Cert, production, attestation.PAAKnown)
						wantKeyMismatch(t, store, impostor, production)
					}
					got, ok := store.PAA(context.Background(), secattestation.TestPAAFFF1SKID)
					if !ok || got.Production != held || !bytes.Equal(got.DER, secattestation.TestPAAFFF1Cert) {
						t.Fatalf("the known root answers %v, production %v", ok, got.Production)
					}
					_, err := validateWith(hostFixture(t, secattestation.TestPAAFFF1SKID, key), store)
					wantCheck(t, err, attestation.CertificateChainInvalid)
				})
			}
		}
	}
}

// TestHostRootUpgrade: a test root, the host's or a CSA one, becomes a root of
// production when the host adds it as one, and nothing makes it a test root
// again.
func TestHostRootUpgrade(t *testing.T) {
	own, ownID, _ := hostRoot(t, nil)
	for name, tc := range map[string]struct {
		mode    attestation.TrustMode
		der, id []byte
		first   attestation.PAAOutcome
	}{
		"the host's in Development": {attestation.Development, own, ownID, attestation.PAAAdded},
		"the host's in Production":  {attestation.Production, own, ownID, attestation.PAAAdded},
		"the CSA's in Development":  {attestation.Development, secattestation.TestPAANoVIDCert, secattestation.TestPAANoVIDSKID, attestation.PAAKnown},
		"the CSA's in Production":   {attestation.Production, secattestation.TestPAANoVIDCert, secattestation.TestPAANoVIDSKID, attestation.PAAAdded},
	} {
		t.Run(name, func(t *testing.T) {
			store := mustTrust(t, tc.mode, nil, nil)
			for _, step := range []struct {
				production bool
				want       attestation.PAAOutcome
				marked     bool
			}{
				{false, tc.first, false},
				{false, attestation.PAAKnown, false},
				{true, attestation.PAAUpgraded, true},
				{true, attestation.PAAKnown, true},
				{false, attestation.PAAKnown, true},
			} {
				add(t, store, tc.der, step.production, step.want)
				if p, ok := store.PAA(context.Background(), tc.id); !ok || p.Production != step.marked {
					t.Fatalf("after AddPAA(production %v): %v, production %v, want %v", step.production, ok, p.Production, step.marked)
				}
			}
		})
	}
}

func wantKeyMismatch(t *testing.T, s *attestation.TrustStore, der []byte, production bool) {
	t.Helper()
	if got, err := s.AddPAA(context.Background(), der, production); !errors.Is(err, attestation.ErrPAAKeyMismatch) || got != 0 {
		t.Fatalf("AddPAA(production %v) = %v, %v; want ErrPAAKeyMismatch", production, got, err)
	}
}

// TestHostRootOfAnotherKey: a certificate with the key identifier of a root the
// store holds and another key is refused, whatever either is marked as, and the
// root stays as it is. One of the same key, issued anew, upgrades a test root.
func TestHostRootOfAnotherKey(t *testing.T) {
	for _, mode := range checkingModes {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v, production %v", mode, held), func(t *testing.T) {
				store := mustTrust(t, mode, nil, nil)
				der, id, key := hostRoot(t, nil)
				add(t, store, der, held, attestation.PAAAdded)
				impostor, _, _ := hostRoot(t, id)
				for _, production := range []bool{false, true} {
					wantKeyMismatch(t, store, impostor, production)
				}
				if p, ok := store.PAA(context.Background(), id); !ok || p.Production != held || !bytes.Equal(p.DER, der) {
					t.Fatalf("the root answers %v, production %v", ok, p.Production)
				}
				if held {
					return
				}
				cert, err := x509.ParseCertificate(der)
				if err != nil {
					t.Fatal(err)
				}
				anew := selfSignedPAA(t, cert.RawSubject, id, 8, key)
				add(t, store, anew, true, attestation.PAAUpgraded)
				if p, _ := store.PAA(context.Background(), id); !p.Production || !bytes.Equal(p.DER, anew) {
					t.Fatalf("after the upgrade: production %v", p.Production)
				}
			})
		}
	}
	t.Run("a CSA test root", func(t *testing.T) {
		store := mustTrust(t, attestation.Development, nil, nil)
		impostor, _, _ := hostRoot(t, secattestation.TestPAAFFF1SKID)
		for _, production := range []bool{false, true} {
			wantKeyMismatch(t, store, impostor, production)
		}
		if p, ok := store.PAA(context.Background(), secattestation.TestPAAFFF1SKID); !ok || p.Production || !bytes.Equal(p.DER, secattestation.TestPAAFFF1Cert) {
			t.Fatalf("the CSA root answers %v, production %v", ok, p.Production)
		}
	})
}

// damagedRoot is a store whose root under one key identifier does not parse.
type damagedRoot struct {
	attestation.PAAStore

	id []byte
}

func (d damagedRoot) PAA(_ context.Context, skid []byte) (attestation.PAA, bool) {
	return attestation.PAA{DER: []byte("no certificate"), Production: true}, bytes.Equal(skid, d.id)
}

// TestHostRootBesideADamagedOne: a root of the snapshot or the online store that
// does not parse is what the refusal names, not a key nobody could read.
func TestHostRootBesideADamagedOne(t *testing.T) {
	der, id, _ := hostRoot(t, nil)
	store := mustTrust(t, attestation.Production, damagedRoot{roots(false), id}, nil)
	got, err := store.AddPAA(context.Background(), der, true)
	if err == nil || got != 0 || errors.Is(err, attestation.ErrPAAKeyMismatch) || !strings.Contains(err.Error(), "does not parse") {
		t.Fatalf("AddPAA = %v, %v; want an error that says the held root does not parse", got, err)
	}
}

// TestHostRootLogged: every root that becomes one of production is a warning
// with its key identifier and subject; a test root and a known one are none.
func TestHostRootLogged(t *testing.T) {
	var out bytes.Buffer
	opts := attestation.TrustOptions{Logger: slog.New(slog.NewTextHandler(&out, nil))}
	der, id, _ := hostRoot(t, nil)
	store, err := attestation.Trust(attestation.Production, nil, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	add(t, store, der, false, attestation.PAAAdded)
	if out.Len() != 0 {
		t.Fatalf("a test root logged %s", out.String())
	}
	add(t, store, der, true, attestation.PAAUpgraded)
	add(t, store, der, true, attestation.PAAKnown)
	line := out.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "level=WARN") ||
		!strings.Contains(line, "skid="+attestation.KeyIDOf(id).String()) || !strings.Contains(line, "Matter Test PAA") ||
		!strings.Contains(line, "csa_test_root=false") {
		t.Fatalf("logged %q", line)
	}
	for _, mode := range checkingModes {
		out.Reset()
		store, err := attestation.Trust(mode, nil, nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddPAA(t.Context(), secattestation.TestPAANoVIDCert, true); err != nil {
			t.Fatal(err)
		}
		if line := out.String(); !strings.Contains(line, "level=WARN") || !strings.Contains(line, "csa_test_root=true") || !strings.Contains(line, "its private key is public") {
			t.Fatalf("%v: a CSA test root logged %q", mode, line)
		}
	}
}

// TestHostRootRefused: a certificate that could be no root of a check is an
// error, and the store is as before; so is an ended context.
func TestHostRootRefused(t *testing.T) {
	der, id, key := hostRoot(t, nil)
	cdRoot, _ := cdRootCertificate(t)
	store := mustTrust(t, attestation.Development, nil, nil)
	for name, in := range map[string][]byte{
		"nothing": nil, "no certificate": {1, 2, 3}, "trailing bytes": append(bytes.Clone(der), 0),
		"an issuer with a malformed VendorID": vendorIssuerRoot(t),
		"the root of the CD signers":          cdRoot,
	} {
		if got, err := store.AddPAA(context.Background(), in, true); err == nil || got != 0 {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.AddPAA(ended, der, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context: %v", err)
	}
	if _, ok := store.PAA(context.Background(), id); ok {
		t.Fatal("a refused root is in the store")
	}
	_, err := validateWith(hostFixture(t, id, key), store)
	wantCheck(t, err, attestation.PaaNotTrusted)
}

// vendorIssuerRoot is a certificate the DCL trust store's reading takes and
// that of the attestation check does not: its issuer states a VendorID that is
// no four hex digits.
func vendorIssuerRoot(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := asn1.Marshal(pkix.Name{ExtraNames: []pkix.AttributeTypeAndValue{{Type: oidVID, Value: "xyz"}}}.ToRDNSequence())
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: name("PAA", 0, false, 0, false),
		NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: notAfterOr(time.Time{}),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true, MaxPathLen: 1,
		SubjectKeyId: skid(&key.PublicKey), SignatureAlgorithm: x509.ECDSAWithSHA256,
	}
	parent := *tmpl
	parent.RawSubject = issuer
	der, err := x509.CreateCertificate(rand.Reader, tmpl, &parent, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// TestPAAReadings: the DCL trust store's reading of a PAA (internal/dclcert)
// and that of a check (internal/attestcert) agree on the CSA test PAAs and on
// a certificate without a key usage; the first alone takes an issuer with a
// malformed VendorID, which is why AddPAA reads with the second.
func TestPAAReadings(t *testing.T) {
	c, err := x509.ParseCertificate(vendorIssuerRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), NotBefore: c.NotBefore, NotAfter: c.NotAfter, BasicConstraintsValid: true, IsCA: true, SubjectKeyId: skid(&key.PublicKey)}
	noUsage, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		der          []byte
		store, check bool
	}{
		"PAA FFF1":                        {secattestation.TestPAAFFF1Cert, true, true},
		"PAA NoVID":                       {secattestation.TestPAANoVIDCert, true, true},
		"no key usage":                    {noUsage, false, false},
		"a malformed VendorID, an issuer": {c.Raw, true, false},
	} {
		_, storeErr := dclcert.Parse(tc.der, true)
		_, checkErr := attestcert.Parse(tc.der, attestcert.KindPAA, false)
		if (storeErr == nil) != tc.store || (checkErr == nil) != tc.check {
			t.Errorf("%s: dclcert %v, attestcert %v; want accepted %v, %v", name, storeErr, checkErr, tc.store, tc.check)
		}
	}
}

// revocationSet is the set of one entry: the certificate der revoked by its
// issuer.
func revocationSet(t *testing.T, der []byte) string {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"type": "revocation_set", "issuer_subject_key_id": "%X", "issuer_name": %q, "revoked_serial_numbers": ["%X"]}`,
		c.AuthorityKeyId, base64.StdEncoding.EncodeToString(c.RawIssuer), c.SerialNumber.Bytes())
}

// TestInstalledSetRevokes: a set refuses the DAC it names and, on its own, the
// PAI it names, in both checking modes and without an online store. It takes
// effect in a store in use and no later set takes it back.
func TestInstalledSetRevokes(t *testing.T) {
	for _, mode := range checkingModes {
		for _, of := range []string{"DAC", "PAI"} {
			t.Run(fmt.Sprintf("%v, %s", mode, of), func(t *testing.T) {
				f := newFixture(t, defaultSpec(), defaultCD())
				store := mustTrust(t, mode, roots(false, attestation.PAA{DER: secattestation.TestPAAFFF1Cert, Production: true}), nil)
				if _, err := validateWith(f, store); err != nil {
					t.Fatalf("before the set: %v", err)
				}
				revoked := f.data.DAC
				if of == "PAI" {
					revoked = f.data.PAI
				}
				set := "[" + revocationSet(t, revoked) + "]"
				for _, want := range []attestation.RevocationSetReport{{Entries: 1, Serials: 1, Added: 1}, {Entries: 1, Serials: 1}} {
					if got, err := store.InstallRevocationSet([]byte(set)); err != nil || got != want {
						t.Fatalf("InstallRevocationSet = %+v, %v; want %+v", got, err, want)
					}
				}
				if got, err := store.InstallRevocationSet([]byte("[]")); err != nil || got != (attestation.RevocationSetReport{}) {
					t.Fatalf("an empty set: %+v, %v", got, err)
				}
				_, err := validateWith(f, store)
				wantCheck(t, err, attestation.CertificateRevoked)
				if !strings.Contains(err.Error(), of) {
					t.Fatalf("refused for another certificate: %v", err)
				}
			})
		}
	}
}

// TestInstallRevocationSetAllOrNone: a set with an entry that cannot be read
// names it and installs none of the others.
func TestInstallRevocationSetAllOrNone(t *testing.T) {
	f := newFixture(t, defaultSpec(), defaultCD())
	store := mustTrust(t, attestation.Development, nil, nil)
	for set, want := range map[string]string{
		"[" + revocationSet(t, f.data.DAC) + `, {"issuer_subject_key_id": "AB", "revoked_serial_numbers": ["0"]}]`: "entry 1",
		revocationSet(t, f.data.DAC): "no array",
		"":                           "not JSON",
	} {
		if got, err := store.InstallRevocationSet([]byte(set)); !errors.Is(err, attestation.ErrInvalidRevocationSet) || !strings.Contains(err.Error(), want) || got != (attestation.RevocationSetReport{}) {
			t.Errorf("%s: %+v, %v; want %q", set, got, err, want)
		}
	}
	if _, err := validateWith(f, store); err != nil {
		t.Fatalf("a refused set revoked the DAC: %v", err)
	}
}

// TestInstalledSetBesideAFailedLookup: what an installed set says stands when
// the online store cannot answer.
func TestInstalledSetBesideAFailedLookup(t *testing.T) {
	f := newFixture(t, defaultSpec(), defaultCD())
	store := mustTrust(t, attestation.Development, nil, &errRevoker{})
	if _, err := validateWith(f, store); !errors.Is(err, errLookup) {
		t.Fatalf("a failed lookup: %v", err)
	}
	if _, err := store.InstallRevocationSet([]byte("[" + revocationSet(t, f.data.DAC) + "]")); err != nil {
		t.Fatal(err)
	}
	_, err := validateWith(f, store)
	wantCheck(t, err, attestation.CertificateRevoked)
}

// TestUncheckedStoreRefusesAdditions: the store of None takes neither, and a
// check with it still says that no chain was checked. A TrustStore that is nil
// is no store, and a zero one trusts nothing.
func TestUncheckedStoreRefusesAdditions(t *testing.T) {
	f := newFixture(t, defaultSpec(), defaultCD())
	der, id, _ := hostRoot(t, nil)
	none := mustTrust(t, attestation.None, nil, nil)
	if got, err := none.AddPAA(context.Background(), der, true); !errors.Is(err, attestation.ErrUnchecked) || got != 0 {
		t.Fatalf("AddPAA = %v, %v", got, err)
	}
	if got, err := none.InstallRevocationSet([]byte("[" + revocationSet(t, f.data.DAC) + "]")); !errors.Is(err, attestation.ErrUnchecked) || got != (attestation.RevocationSetReport{}) {
		t.Fatalf("InstallRevocationSet = %+v, %v", got, err)
	}
	if _, ok := none.PAA(context.Background(), id); ok {
		t.Fatal("None holds a root")
	}
	res, err := validateWith(f, none)
	if err != nil || !slices.Equal(checks(res.Findings), []string{"warning:DclServiceUnavailable", "info:CertificationTypeTest"}) {
		t.Fatalf("Validate = %v, %v", checks(res.Findings), err)
	}
	if _, err := validateWith(f, (*attestation.TrustStore)(nil)); !errors.Is(err, attestation.ErrNoTrustStore) {
		t.Fatalf("a nil TrustStore: %v", err)
	}
	_, err = validateWith(f, new(attestation.TrustStore))
	wantCheck(t, err, attestation.PaaNotTrusted)
}

// TestTrustStoreConcurrentUse: roots and sets are added while chains are
// checked; every check answers for the store before or after an addition.
func TestTrustStoreConcurrentUse(t *testing.T) {
	store := mustTrust(t, attestation.Development, nil, vouched(false))
	var wg sync.WaitGroup
	for range 4 {
		der, id, key := hostRoot(t, nil)
		f := hostFixture(t, id, key)
		set := []byte("[" + revocationSet(t, f.data.DAC) + "]")
		added := make(chan struct{})
		check := func() attestation.Check {
			_, err := validateWith(f, store)
			var refused *attestation.Error
			if err != nil && !errors.As(err, &refused) {
				t.Errorf("Validate: %v", err)
			}
			if refused == nil {
				return ""
			}
			return refused.Check
		}
		wg.Go(func() {
			for {
				select {
				case <-added:
					if got := check(); got != attestation.CertificateRevoked {
						t.Errorf("after the additions: %q", got)
					}
					return
				default:
					if got := check(); got != "" && got != attestation.PaaNotTrusted && got != attestation.CertificateRevoked {
						t.Errorf("beside the additions: %q", got)
					}
				}
			}
		})
		wg.Go(func() {
			defer close(added)
			for _, production := range []bool{false, true} {
				if _, err := store.AddPAA(context.Background(), der, production); err != nil {
					t.Errorf("AddPAA: %v", err)
				}
			}
			if _, err := store.InstallRevocationSet(set); err != nil {
				t.Errorf("InstallRevocationSet: %v", err)
			}
		})
	}
	wg.Wait()
}

// TestWithdrawnRoot: a root the online store holds as withdrawn is no trust
// anchor in any layer — the snapshot's copy neither — and the refusal says so.
// The host's word stands above it, for the key the root has.
func TestWithdrawnRoot(t *testing.T) {
	t.Parallel()
	for _, mode := range checkingModes {
		t.Run(mode.String(), func(t *testing.T) {
			t.Parallel()
			der, id, key := hostRoot(t, nil)
			withdrawnAt := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
			snapshot := vouched(false, attestation.PAA{DER: der, Production: true})
			online := vouched(false, attestation.PAA{DER: der, Production: true, WithdrawnAt: withdrawnAt})
			trust := mustTrust(t, mode, snapshot, online)

			_, err := validateWith(hostFixture(t, id, key), trust)
			wantCheck(t, err, attestation.PaaNotTrusted)
			if !strings.Contains(err.Error(), "withdrawn") || !strings.Contains(err.Error(), "2026-05-01") {
				t.Errorf("the refusal %q does not tell of the withdrawal", err)
			}
			other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			wantKeyMismatch(t, trust, selfSignedPAA(t, nil, id, 7, other), true)

			add(t, trust, der, true, attestation.PAAAdded)
			if _, err := validateWith(hostFixture(t, id, key), trust); err != nil {
				t.Errorf("the root the host vouches for: %v", err)
			}
		})
	}
}
