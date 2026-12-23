// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// What the attestation step does with each kind of failure under each
// decision of the host.
package commissioner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"errors"
	"regexp"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// attestationFailure is one kind of failed attestation; base is the text of
// the error a rejection has.
type attestationFailure struct {
	name string
	set  func(f *flow)
	base string
}

// attestationFailures are the kinds, the hard failures first.
func attestationFailures() []attestationFailure {
	return []attestationFailure{
		{"an untrusted root", func(f *flow) { f.c.cfg.Attestation = &attestation.StaticStore{} }, `^attestation: PaaNotTrusted: The trust store has no PAA`},
		{"a store that breaks", func(f *flow) { f.c.cfg.Attestation = panickingStore{attestation.TestStore()} }, `panicked`},
		{"another vendor id", func(f *flow) { f.data.vendorID = new(datatype.VendorID(0xFFF2)) }, `^commissioner: Device attestation rejected by policy: The CD is for vendor_id 0xFFF1, BasicInformation has VendorID 0xFFF2`},
		{"a test declaration", func(*flow) {}, `^commissioner: The attestation policy refused the device, findings: 1$`},
	}
}

func failingFlow(t *testing.T, k attestationFailure, policy attestation.Policy) *flow {
	t.Helper()
	f := attestingFlow(t, newAttestingDevice(t), policy)
	f.c.cfg.Attestation = attestation.TestStore()
	k.set(f)
	return f
}

// expectRejected runs the step of a device that failed as k says and wants it
// refused with the failure itself.
func expectRejected(t *testing.T, name string, k attestationFailure, policy attestation.Policy) {
	t.Helper()
	f := failingFlow(t, k, policy)
	_, err := f.deviceAttestation(t.Context())
	if !errors.Is(err, ErrAttestationRejected) || !regexp.MustCompile(k.base).MatchString(err.Error()) || f.attested != nil {
		t.Errorf("%s, %s: %v, attested %+v; want it rejected with %s", name, k.name, err, f.attested, k.base)
	}
}

// expectAccepted runs the step of a device that failed as k says and wants it
// to go on: the DAC's key is there for the CSR, the product is not attested.
func expectAccepted(t *testing.T, name string, k attestationFailure, policy attestation.Policy) {
	t.Helper()
	f := failingFlow(t, k, policy)
	r, err := f.deviceAttestation(t.Context())
	if r != stepSuccess || err != nil || f.dacKey == nil || f.attested != nil {
		t.Errorf("%s, %s: %v, %v, DAC key %v, attested %+v; want it to go on, unattested", name, k.name, r, err, f.dacKey != nil, f.attested)
	}
}

// TestCommissionerZeroPolicyRejects: Options without a policy refuse a device
// after any failure, the hard ones first.
func TestCommissionerZeroPolicyRejects(t *testing.T) {
	t.Parallel()
	for _, k := range attestationFailures() {
		expectRejected(t, "zero", k, Options{}.OnAttestationFailure)
	}
}

// TestRejectedErrorShape: Reject ends the step with the failure itself; a
// function's reason goes around it; a function's error is returned alone.
func TestRejectedErrorShape(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	answer := func(reason string, err error) attestation.Policy {
		return attestation.Policy{Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return false, reason, err }}
	}
	for _, k := range attestationFailures() {
		expectRejected(t, "Reject", k, attestation.Policy{On: attestation.Reject})
		expectRejected(t, "false", k, answer("", nil))
		_, err := failingFlow(t, k, answer("not this one", nil)).deviceAttestation(t.Context())
		if !errors.Is(err, ErrAttestationRejected) || !errors.Is(err, ErrCommissioning) || !regexp.MustCompile(`^commissioner: not this one: .+`).MatchString(err.Error()) {
			t.Errorf("a reason, %s: %v", k.name, err)
		}
		_, err = failingFlow(t, k, answer("unread", boom)).deviceAttestation(t.Context())
		if err != boom { //nolint:errorlint // returned as it is
			t.Errorf("an error, %s: %v", k.name, err)
		}
	}
}

// TestAcceptedFailureWithholdsAttestedPair: a failure the host accepts is
// commissioned on, and no product counts as attested.
func TestAcceptedFailureWithholdsAttestedPair(t *testing.T) {
	t.Parallel()
	for _, k := range attestationFailures() {
		expectAccepted(t, "Accept", k, attestation.Policy{On: attestation.Accept})
		expectAccepted(t, "AcceptUnjudged", k, attestation.Policy{On: attestation.AcceptUnjudged})
	}
}

// TestAcceptedFailureUsesTheDACKeyOrFails: an accepted failure needs the key
// of the DAC, though the DAC was not verified; without one the step fails.
func TestAcceptedFailureUsesTheDACKeyOrFails(t *testing.T) {
	t.Parallel()
	d := newAttestingDevice(t)
	f := attestingFlow(t, d, attestation.Policy{On: attestation.Accept})
	f.c.cfg.Attestation = &attestation.StaticStore{}
	if _, err := f.deviceAttestation(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.dacKey == nil || !f.dacKey.Equal(d.chain.DACSigner.Public()) {
		t.Error("the key kept is not the DAC's")
	}
	d = newAttestingDevice(t)
	d.chain.DAC = []byte{0x30, 0x00}
	if _, err := attestingFlow(t, d, attestation.Policy{On: attestation.Accept}).deviceAttestation(t.Context()); !errors.Is(err, ErrCommissioning) || !regexp.MustCompile(`the DAC does not parse`).MatchString(err.Error()) {
		t.Errorf("a DAC that does not parse: %v", err)
	}
}

// cancelingStore ends the commissioning while its root is looked up.
type cancelingStore struct {
	*attestation.StaticStore
	cancel context.CancelFunc
}

func (s cancelingStore) PAA(ctx context.Context, skid []byte) (attestation.PAA, bool) {
	s.cancel()
	return s.StaticStore.PAA(ctx, skid)
}

// TestPolicyNotAskedWhenContextEnded: a commissioning that ended during the
// validation fails with that, and no policy can accept it.
func TestPolicyNotAskedWhenContextEnded(t *testing.T) {
	t.Parallel()
	asked := false
	for name, policy := range map[string]attestation.Policy{
		"Accept": {On: attestation.Accept},
		"a function": {Decide: func(context.Context, []attestation.Finding) (bool, string, error) {
			asked = true
			return true, "", nil
		}},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		f := attestingFlow(t, newAttestingDevice(t), policy)
		f.c.cfg.Attestation = cancelingStore{&attestation.StaticStore{}, cancel}
		if _, err := f.deviceAttestation(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, ErrAttestationRejected) || asked {
			t.Errorf("%s: %v, asked %v; want the cancel", name, err, asked)
		}
		cancel()
	}
}

// productionStore holds the test roots as production roots and vouches for
// one CD signer, under any key identifier.
type productionStore struct {
	*attestation.StaticStore
	signer *ecdsa.PublicKey
}

func (s productionStore) PAA(ctx context.Context, skid []byte) (attestation.PAA, bool) {
	p, ok := s.StaticStore.PAA(ctx, skid)
	p.Production = true
	return p, ok
}

func (s productionStore) CDSigner(context.Context, []byte) (*ecdsa.PublicKey, bool) {
	return s.signer, true
}

// TestPolicyNotAskedWithoutFindings: a device whose attestation holds is
// commissioned whatever the policy, and its product is attested.
func TestPolicyNotAskedWithoutFindings(t *testing.T) {
	t.Parallel()
	cd, signer := officialDeclaration(t)
	for name, policy := range map[string]attestation.Policy{
		"zero": {}, "Reject": {On: attestation.Reject}, "Accept": {On: attestation.Accept},
		"a function": {Decide: func(context.Context, []attestation.Finding) (bool, string, error) {
			t.Error("the policy was asked")
			return false, "", nil
		}},
	} {
		d := newAttestingDevice(t)
		d.cd = cd
		f := attestingFlow(t, d, policy)
		f.c.cfg.Attestation = productionStore{attestation.TestStore(), signer}
		if r, err := f.deviceAttestation(t.Context()); r != stepSuccess || err != nil || f.attested == nil || f.attested.productID != 0x8000 {
			t.Errorf("%s: %v, %v, attested %+v", name, r, err, f.attested)
		}
	}
}

// officialDeclaration is a Certification Declaration of type official for
// 0xFFF1/0x8000 and the key that signed it.
func officialDeclaration(t *testing.T) (cd []byte, signer *ecdsa.PublicKey) {
	t.Helper()
	anon, field := tlv.AnonymousTag(), tlv.ContextTag
	content := encodeTLV(func(e *tlv.Encoder) {
		e.StartStruct(anon)
		e.PutUint(field(0), 1)
		e.PutUint(field(1), 0xFFF1)
		e.StartArray(field(2))
		e.PutUint(anon, 0x8000)
		_ = e.EndContainer()
		e.PutUint(field(3), 22)
		e.PutUTF8(field(4), "CSA00000SWC00000-00")
		e.PutUint(field(5), 0)
		e.PutUint(field(6), 0)
		e.PutUint(field(7), 1)
		e.PutUint(field(8), uint64(attestation.CertificationOfficial))
		_ = e.EndContainer()
	})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signedData(t, content, signature), &key.PublicKey
}

// signedData is the CMS SignedData of content with signature, by a signer of
// an unknown key identifier.
func signedData(t *testing.T, content, signature []byte) []byte {
	t.Helper()
	type algorithm struct{ ID asn1.ObjectIdentifier }
	type signerInfo struct {
		Version           int
		SignerID          asn1.RawValue
		Digest, Algorithm algorithm
		Signature         []byte
	}
	type encapsulated struct {
		Type    asn1.ObjectIdentifier
		Content []byte `asn1:"explicit,tag:0"`
	}
	type body struct {
		Version int
		Digests []algorithm `asn1:"set"`
		Content encapsulated
		Signers []signerInfo `asn1:"set"`
	}
	sha := algorithm{asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}}
	der, err := asn1.Marshal(struct {
		Type asn1.ObjectIdentifier
		Body body `asn1:"explicit,tag:0"`
	}{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}, body{
		Version: 3, Digests: []algorithm{sha}, Content: encapsulated{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}, content},
		Signers: []signerInfo{{
			Version: 3, SignerID: asn1.RawValue{Class: asn1.ClassContextSpecific, Bytes: make([]byte, 20)},
			Digest: sha, Algorithm: algorithm{asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}}, Signature: signature,
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return der
}
