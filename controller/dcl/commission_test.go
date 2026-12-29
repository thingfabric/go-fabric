// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

type silentMDNS struct{ out chan mdns.QueryResponse }

func (s *silentMDNS) Send([]byte) error                    { return nil }
func (s *silentMDNS) Responses() <-chan mdns.QueryResponse { return s.out }
func (s *silentMDNS) Close() error                         { return nil }

// harnessNode starts a node on loopback with chain (nil: the CSA test
// chain), as the controller/commissioner harness does, and returns its
// address. It is set by harness_node_test.go (package dcl_test): the node
// imports this package (node's DCL routes), so an internal test may not
// import the node back.
var harnessNode func(t *testing.T, chain *secattestation.Chain) *net.UDPAddr

// harnessCommissioner is the controller side with store as its trust
// store.
func harnessCommissioner(t *testing.T, store attestation.PAAStore) (*commissioner.Commissioner, *commissioner.Fabric) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile(), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(ctx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	names := discovery.NewNames(&silentMDNS{out: make(chan mdns.QueryResponse)}, log)
	authority, err := ca.New(context.Background(), ca.Config{Store: &ca.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := commissioner.NewFabric(context.Background(), authority, commissioner.FabricConfig{FabricID: 0xD1, RootNodeID: 112233, VendorID: 0xFFF1, Label: "dcl"})
	if err != nil {
		t.Fatal(err)
	}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: names, Fabrics: fabric.Lookup, Resumption: &handshake.MemoryResumptionStore{}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	com, err := commissioner.New(commissioner.Context{Exchanges: mgr, Peers: set, Attestation: store, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		com.Close()
		set.Close(context.Background())
		_ = mgr.Close(context.Background())
		cancel()
		<-served
		_ = names.Close()
	})
	return com, fabric
}

// commission runs the flow up to the operational connection, which
// FinalizeCommissioning replaces: attestation is behind it by then.
func commission(t *testing.T, com *commissioner.Commissioner, fabric *commissioner.Fabric, addr *net.UDPAddr, policy attestation.Policy) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err := com.Commission(ctx, commissioner.Options{
		Fabric: fabric, Passcode: 20202021, Addresses: []*net.UDPAddr{addr}, OnAttestationFailure: policy,
		FinalizeCommissioning: func(context.Context, exchange.PeerAddress, *discovery.Device, *sessionparams.Parameters) error {
			return nil
		},
	})
	return err
}

// cdSignerCert is a certificate for the CSA test CD signer key with its
// key identifier (secure/attestation TestCMSSigner*), as the ledger would
// serve it by that identifier.
func cdSignerCert(t *testing.T) testCert {
	t.Helper()
	paa := testCert{key: secattestation.TestPAANoVIDPrivateKey}
	var err error
	if paa.cert, err = x509.ParseCertificate(secattestation.TestPAANoVIDCert); err != nil {
		t.Fatal(err)
	}
	return mint(t, certSpec{cn: "Matter Test CD Signing Authority", usage: x509.KeyUsageDigitalSignature, key: secattestation.TestCMSSignerPrivateKey, skid: secattestation.TestCMSSignerSKID}, &paa)
}

// TestCommissionWithDCLStore: the module's commissioner attests the reference
// node against a CertificateStore fed by a ledger that holds the CSA test PAA
// and serves the test CD signer by key identifier — matter.js's
// DclCertificateService in DeviceAttestationValidator's place
// (ControllerCommissioner.ts:723-727 at 2fc8945be). The PAA is found and the
// CD's signature verifies; no finding is allowed but the test CD's type, a
// trust store time mismatch and the test CD signer's
// TrustedAsTestCertificate. A ledger without the PAA is PaaNotTrusted.
func TestCommissionWithDCLStore(t *testing.T) {
	f := newFakeDCL(t)
	paa := testCert{der: secattestation.TestPAANoVIDCert}
	var err error
	if paa.cert, err = x509.ParseCertificate(paa.der); err != nil {
		t.Fatal(err)
	}
	f.addRoot(paa)
	f.addBySKID(cdSignerCert(t))
	store := openStore(t, CertificateOptions{Client: f.client(), UpdateInterval: -1})
	com, fabric := harnessCommissioner(t, store)

	var findings []attestation.Finding
	err = commission(t, com, fabric, harnessNode(t, nil), attestation.Policy{Decide: func(_ context.Context, got []attestation.Finding) (bool, string, error) {
		findings = got
		return true, "", nil
	}})
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	// The Matter test CD signer, whose key signed the node's CD, is built in:
	// it is not fetched, and under the store's production-only policy it is a
	// recoverable TrustedAsTestCertificate
	// (DeviceAttestationValidator.ts:525-533 at 2fc8945be).
	for _, f := range findings {
		switch f.Check {
		case attestation.CertificationTypeTest, attestation.PaaTrustStoreTimeMismatch:
		case attestation.TrustedAsTestCertificate:
			if !strings.Contains(f.Message, "test signer's signature") {
				t.Errorf("finding %s: %s", f.Check, f.Message)
			}
		default:
			t.Errorf("finding %s: %s", f.Check, f.Message)
		}
	}
	if slices.ContainsFunc(store.Certificates(), func(m CertificateMetadata) bool { return m.Kind == KindCDSigner }) {
		t.Fatal("the built-in test CD signer was fetched and stored")
	}

	// Without the PAA in the ledger.
	empty := newFakeDCL(t)
	empty.json("/dcl/pki/root-certificates", 200, map[string]any{"approvedRootCertificates": map[string]any{"certs": []any{}, "schemaVersion": 0}})
	none := openStore(t, CertificateOptions{Client: empty.client(), UpdateInterval: -1})
	com2, fabric2 := harnessCommissioner(t, none)
	err = commission(t, com2, fabric2, harnessNode(t, nil), attestation.Policy{On: attestation.Reject})
	var ae *attestation.Error
	if !errors.As(err, &ae) || ae.Check != attestation.PaaNotTrusted {
		t.Fatalf("no PAA: %v", err)
	}
}

// TestCommissionRevokedDAC: the node's DAC is on its PAI's CRL, which the
// ledger names: the commissioning ends in CertificateRevoked
// (DeviceAttestationValidator.ts:478-490).
func TestCommissionRevokedDAC(t *testing.T) {
	paaCert, err := x509.ParseCertificate(secattestation.TestPAANoVIDCert)
	if err != nil {
		t.Fatal(err)
	}
	paa := testCert{der: secattestation.TestPAANoVIDCert, cert: paaCert, key: secattestation.TestPAANoVIDPrivateKey}
	pai := mint(t, certSpec{cn: "Matter Dev PAI 0xFFF1", vid: new(datatype.VendorID(0xFFF1)), ca: true, pathLen0: true, serial: 0x3003}, &paa)
	dacKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	dac := mint(t, certSpec{cn: "Matter Dev DAC 0xFFF1/0x8001", vid: new(datatype.VendorID(0xFFF1)), pid: u16(0x8001), usage: x509.KeyUsageDigitalSignature, serial: 0x4004, key: dacKey}, &pai)
	if dac.cert.NotBefore.After(time.Now()) {
		t.Fatal("DAC not yet valid")
	}

	f := newFakeDCL(t)
	f.addRoot(paa)
	f.addBySKID(cdSignerCert(t))
	crl := signCRL(t, pai, crlSpec{revoked: []*big.Int{dac.cert.SerialNumber}})
	f.bytes("/crl/pai", crl)
	f.publishPoints(pai, revocationPoint(pai, pai, nil, false, 0xFFF1, 0, f.url("/crl/pai"), crl))
	store := openStore(t, CertificateOptions{Client: f.client(), UpdateInterval: -1})
	com, fabric := harnessCommissioner(t, store)
	err = commission(t, com, fabric, harnessNode(t, &secattestation.Chain{DACSigner: dacKey, DAC: dac.der, PAI: pai.der}), attestation.Policy{On: attestation.Reject})
	var ae *attestation.Error
	if !errors.As(err, &ae) || ae.Check != attestation.CertificateRevoked {
		t.Fatalf("revoked DAC: %v", fmt.Sprint(err))
	}
}
