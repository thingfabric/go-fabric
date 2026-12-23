// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/asn1"
	"errors"
	"io"
	"math/big"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// nocVerifier is a test verifier whose NOCs are bare public keys and whose
// node / fabric ids and CATs come from a table keyed by NOC — enough to
// drive the peer-identity checks [NewPeerInitiator] adds.
type nocVerifier struct {
	nodes   map[string]uint64
	fabrics map[string]uint64
	cats    map[string][]uint32
}

func (v nocVerifier) Verify(noc, _ []byte) (PeerIdentity, error) {
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), noc)
	if err != nil {
		return PeerIdentity{}, err
	}
	node, ok := v.nodes[string(noc)]
	if !ok {
		return PeerIdentity{}, errors.New("unknown noc")
	}
	fabric, ok := v.fabrics[string(noc)]
	if !ok {
		return PeerIdentity{}, errors.New("unknown noc")
	}
	return PeerIdentity{PublicKey: pub, NodeID: datatype.NodeID(node), FabricID: datatype.FabricID(fabric), CATs: v.cats[string(noc)]}, nil
}

// singleFabricResolver resolves a Sigma1 destination the way a real
// multi-fabric host does: by recomputing the destination id.
type singleFabricResolver struct {
	id       *Identity
	verifier PeerVerifier
	root     []byte
}

func (r singleFabricResolver) ResolveSigma1Destination(dest [32]byte, random [RandomSize]byte) (*Identity, PeerVerifier, bool) {
	if ComputeDestinationID(r.id.IPK, random, r.root, r.id.FabricID, r.id.NodeID) == dest {
		return r.id, r.verifier, true
	}
	return nil, nil, false
}

func (singleFabricResolver) CommitResolution() {}

func (r singleFabricResolver) ResolveFabricIndex(datatype.FabricIndex) (*Identity, PeerVerifier, bool) {
	return r.id, r.verifier, true
}

type mapResumptionStore map[string]*ResumptionRecord

// ClaimResumptionID grants every claim.
func (mapResumptionStore) ClaimResumptionID([]byte) (func(), bool) { return func() {}, true }

func (m mapResumptionStore) GetByID(id []byte) (*ResumptionRecord, error) {
	rec, ok := m[string(id)]
	if !ok {
		return nil, errors.New("unknown resumption id")
	}
	return rec, nil
}

type peerFixture struct {
	device, controller *Identity
	verifier           nocVerifier
	root               []byte
}

func newPeerFixture(t *testing.T) peerFixture {
	t.Helper()
	ipk := fabricIPK()
	device := newTestIdentity(t, 0xD0D0, 0xFAB, ipk)
	controller := newTestIdentity(t, 0xC0C0, 0xFAB, ipk)
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root, err := rootKey.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return peerFixture{
		device:     device,
		controller: controller,
		root:       root,
		verifier: nocVerifier{
			nodes:   map[string]uint64{string(device.NOC): uint64(device.NodeID), string(controller.NOC): uint64(controller.NodeID)},
			fabrics: map[string]uint64{string(device.NOC): uint64(device.FabricID), string(controller.NOC): uint64(controller.FabricID)},
			cats:    map[string][]uint32{string(controller.NOC): {0x00010001}},
		},
	}
}

// responder builds the controller side, resolving destinations against
// the controller's identity exactly as a production responder does, with the
// resumption records of store (nil: none).
func (f peerFixture) responder(sessionID datatype.SessionID, store ResumptionStore) *Responder {
	return NewResponder(ResponderConfig{
		Identity: f.controller, Verifier: f.verifier, SessionID: sessionID,
		Resolver:   singleFabricResolver{id: f.controller, verifier: f.verifier, root: f.root},
		Resumption: store,
	})
}

func (f peerFixture) initiator(t *testing.T, sessionID datatype.SessionID, rec *ResumptionRecord) *Initiator {
	t.Helper()
	i, err := NewPeerInitiator(InitiatorConfig{
		Identity:      f.device,
		Verifier:      f.verifier,
		SessionID:     sessionID,
		PeerNodeID:    f.controller.NodeID,
		RootPublicKey: f.root,
		Resumption:    rec,
		SessionParams: &sessionparams.Parameters{SessionIdleInterval: 500, SessionActiveInterval: 300},
	})
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// TestPeerInitiator_FullHandshakeAgainstResponder drives the device-side
// initiator against the in-module responder end to end: destination-id
// resolution, Sigma2 verification from wire bytes, Sigma3, and matching
// keys. Mirrors matter.js CaseClient.ts:pair ↔ CaseServer.ts.
func TestPeerInitiator_FullHandshakeAgainstResponder(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	initiator := f.initiator(t, 0x1111, nil)
	responder := f.responder(0x2222, nil)

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := UnmarshalSigma1(s1)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.InitiatorSessionParams == nil || parsed.InitiatorSessionParams.SessionIdleInterval != 500 {
		t.Fatalf("Sigma1 must carry the initiator session parameters, got %+v", parsed.InitiatorSessionParams)
	}
	if len(parsed.ResumptionID) != 0 {
		t.Fatal("no record held — Sigma1 must not offer resumption")
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("responder rejected Sigma1 (destination id?): %v", err)
	}
	s3, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatal(err)
	}
	res, ok := initiator.Result()
	if !ok {
		t.Fatal("no result after a finished handshake")
	}
	respKeys, _ := responder.sessionKeysForTest()
	if !constantTimeKeysEqual(res.Keys, respKeys) {
		t.Fatal("initiator and responder keys differ")
	}
	if res.PeerSessionID != 0x2222 || res.PeerNodeID != f.controller.NodeID || res.Resumed {
		t.Fatalf("result = %+v", res)
	}
	if len(res.PeerCATs) != 1 || res.PeerCATs[0] != 0x00010001 {
		t.Fatalf("peer CATs = %v, want the controller NOC's CATs", res.PeerCATs)
	}
	if !bytes.Equal(res.PeerNOC, f.controller.NOC) {
		t.Fatal("PeerNOC is not the responder's NOC")
	}
	if !bytes.Equal(res.SharedSecret, responder.ecdhSharedSecretForTest()) || !bytes.Equal(res.ResumptionID, responder.resumptionIDForTest()) {
		t.Fatal("resumption material differs between initiator and responder")
	}
	if responder.peerNodeIDForTest() != f.device.NodeID {
		t.Fatalf("responder saw peer %#x, want the device", responder.peerNodeIDForTest())
	}
}

// TestPeerInitiator_ResumesWithRecord runs a full handshake, then a second
// one offering the resulting record: the responder answers Sigma2_Resume
// and both sides derive the same resumption keys.
func TestPeerInitiator_ResumesWithRecord(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	first := f.initiator(t, 0x1111, nil)
	resp1 := f.responder(0x2222, nil)
	s1, _ := first.GenerateSigma1()
	sigma2, err := sigma2Of(resp1.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := first.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resp1.ProcessSigma3(s3); err != nil {
		t.Fatal(err)
	}
	firstRes, _ := first.Result()

	store := mapResumptionStore{string(resp1.resumptionIDForTest()): {
		SharedSecret: resp1.ecdhSharedSecretForTest(),
		ResumptionID: resp1.resumptionIDForTest(),
		FabricIndex:  1,
		PeerNodeID:   f.device.NodeID,
	}}
	second := f.initiator(t, 0x1112, &ResumptionRecord{
		SharedSecret: firstRes.SharedSecret,
		ResumptionID: firstRes.ResumptionID,
		PeerNodeID:   f.controller.NodeID,
		PeerCATs:     []uint32{0x00020001},
	})
	resp2 := f.responder(0x2223, store)

	s1b, err := second.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	result, err := resp2.ProcessSigma1(s1b)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsResume() {
		t.Fatal("responder did not take the resumption fast path")
	}
	if err := second.ProcessSigma2Resume(MarshalSigma2Resume(*result.Sigma2Resume)); err != nil {
		t.Fatal(err)
	}
	res, _ := second.Result()
	if !res.Resumed || !constantTimeKeysEqual(res.Keys, result.Established.Keys) {
		t.Fatal("resumed keys differ from the responder's")
	}
	if res.PeerSessionID != 0x2223 || !bytes.Equal(res.ResumptionID, result.Sigma2Resume.ResumptionID) {
		t.Fatalf("result = %+v", res)
	}
	if len(res.PeerCATs) != 1 || res.PeerCATs[0] != 0x00020001 {
		t.Fatalf("resumed CATs = %v, want the record's", res.PeerCATs)
	}
}

// TestPeerInitiator_StaleRecordFallsBackToFullSigma: a record the
// responder no longer knows still yields a full handshake, as matter.js
// CaseClient handles a Sigma2 answer to a resumption offer.
func TestPeerInitiator_StaleRecordFallsBackToFullSigma(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	stale := &ResumptionRecord{SharedSecret: bytes.Repeat([]byte{1}, 32), ResumptionID: bytes.Repeat([]byte{2}, 16)}
	initiator := f.initiator(t, 0x1111, stale)
	responder := f.responder(0x2222, mapResumptionStore{})
	s1, _ := initiator.GenerateSigma1()
	result, err := responder.ProcessSigma1(s1)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsResume() {
		t.Fatal("unknown record must not resume")
	}
	s3, err := initiator.ProcessSigma2Bytes(result.Sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatal(err)
	}
	if res, _ := initiator.Result(); res.Resumed {
		t.Fatal("fallback must not report resumption")
	}
}

// TestPeerInitiator_RejectsWrongPeerNode: a responder whose NOC names
// another node is refused before Sigma3 — matter.js CaseClient.ts throws
// on `peerNodeIdNOCert !== peerNodeId`.
func TestPeerInitiator_RejectsWrongPeerNode(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	f.verifier.nodes[string(f.controller.NOC)] = 0xBAD
	initiator := f.initiator(t, 0x1111, nil)
	responder := NewResponder(ResponderConfig{Identity: f.controller, Verifier: f.verifier, SessionID: 0x2222})
	s1, _ := initiator.GenerateSigma1()
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initiator.ProcessSigma2Bytes(sigma2.Marshal()); !errors.Is(err, ErrPeerIdentityMismatch) {
		t.Fatalf("err = %v, want ErrPeerIdentityMismatch", err)
	}
	if _, ok := initiator.Result(); ok {
		t.Fatal("a rejected handshake must yield no result")
	}
}

// TestPeerInitiator_RejectsWrongFabric mirrors CaseClient.ts's fabric-id
// check on the responder NOC.
func TestPeerInitiator_RejectsWrongFabric(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	f.verifier.fabrics[string(f.controller.NOC)] = 0xEEE
	initiator := f.initiator(t, 0x1111, nil)
	responder := NewResponder(ResponderConfig{Identity: f.controller, Verifier: f.verifier, SessionID: 0x2222})
	s1, _ := initiator.GenerateSigma1()
	sigma2, _ := sigma2Of(responder.ProcessSigma1(s1))
	if _, err := initiator.ProcessSigma2Bytes(sigma2.Marshal()); !errors.Is(err, ErrFabricIDMismatch) {
		t.Fatalf("err = %v, want ErrFabricIDMismatch", err)
	}
}

// TestPeerInitiator_UnexpectedSigma2Resume: no resumption was offered, so
// a Sigma2_Resume is a protocol error (CaseClient.ts "Received an
// unexpected sigma2Resume.").
func TestPeerInitiator_UnexpectedSigma2Resume(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	initiator := f.initiator(t, 0x1111, nil)
	if _, err := initiator.GenerateSigma1(); err != nil {
		t.Fatal(err)
	}
	raw := MarshalSigma2Resume(Sigma2Resume{ResumptionID: make([]byte, 16), Sigma2ResumeMIC: make([]byte, 16), ResponderSessionID: 9})
	if err := initiator.ProcessSigma2Resume(raw); !errors.Is(err, ErrUnexpectedSigma2Resume) {
		t.Fatalf("err = %v, want ErrUnexpectedSigma2Resume", err)
	}
}

// TestPeerInitiator_TamperedResumeMICRejected: a Sigma2_Resume whose MIC
// does not verify under the record's secret does not establish a session.
func TestPeerInitiator_TamperedResumeMICRejected(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	rec := &ResumptionRecord{SharedSecret: bytes.Repeat([]byte{3}, 32), ResumptionID: bytes.Repeat([]byte{4}, 16)}
	initiator := f.initiator(t, 0x1111, rec)
	if _, err := initiator.GenerateSigma1(); err != nil {
		t.Fatal(err)
	}
	raw := MarshalSigma2Resume(Sigma2Resume{ResumptionID: bytes.Repeat([]byte{5}, 16), Sigma2ResumeMIC: make([]byte, 16), ResponderSessionID: 9})
	if err := initiator.ProcessSigma2Resume(raw); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated", err)
	}
}

func TestNewPeerInitiator_RequiresIdentityVerifierAndRoot(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	for name, cfg := range map[string]InitiatorConfig{
		"identity": {Verifier: f.verifier, RootPublicKey: f.root},
		"verifier": {Identity: f.device, RootPublicKey: f.root},
		"root":     {Identity: f.device, Verifier: f.verifier},
	} {
		if _, err := NewPeerInitiator(cfg); err == nil {
			t.Errorf("missing %s: want an error", name)
		}
	}
}

// wrappedVerifier is a host's wrapper around a verifier — logging,
// metrics, a cache — that forwards the one PeerVerifier method and
// nothing else.
type wrappedVerifier struct{ PeerVerifier }

// TestPeerVerifier_WrapperKeepsIdentity: a wrapper that forwards only
// Verify keeps the whole peer identity on both sides of the handshake —
// the initiator binds the responder's node and fabric, and the responder
// keeps the initiator's node id and CATs. Under the former optional
// extractor interfaces such a wrapper silently dropped them (E21).
func TestPeerVerifier_WrapperKeepsIdentity(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	f.verifier.cats[string(f.device.NOC)] = []uint32{0x00020001}
	wrapped := wrappedVerifier{f.verifier}
	initiator, err := NewPeerInitiator(InitiatorConfig{
		Identity: f.device, Verifier: wrapped, SessionID: 0x1111,
		PeerNodeID: f.controller.NodeID, RootPublicKey: f.root,
	})
	if err != nil {
		t.Fatal(err)
	}
	responder := NewResponder(ResponderConfig{
		Identity: f.controller, Verifier: wrapped, SessionID: 0x2222,
		Resolver: singleFabricResolver{id: f.controller, verifier: wrapped, root: f.root},
	})
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatal(err)
	}
	res, _ := initiator.Result()
	if res.PeerNodeID != f.controller.NodeID || len(res.PeerCATs) != 1 || res.PeerCATs[0] != 0x00010001 {
		t.Fatalf("initiator result = %+v, want the controller's node id and CATs", res)
	}
	if got := responder.peerNodeIDForTest(); got != f.device.NodeID {
		t.Fatalf("responder PeerNodeID = 0x%X, want 0x%X", got, f.device.NodeID)
	}
	if cats := responder.peerCATsForTest(); len(cats) != 1 || cats[0] != 0x00020001 {
		t.Fatalf("responder PeerCATs = %v, want [0x00020001]", cats)
	}
}

func TestUnmarshalSigma2_RejectsMissingFields(t *testing.T) {
	t.Parallel()
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, make([]byte, RandomSize))
	enc.endContainer()
	if _, err := UnmarshalSigma2(enc.bytes()); !errors.Is(err, ErrSessionState) {
		t.Fatalf("err = %v, want ErrSessionState", err)
	}
	if _, err := UnmarshalSigma2Resume(enc.bytes()); !errors.Is(err, ErrSessionState) {
		t.Fatalf("resume err = %v, want ErrSessionState", err)
	}
}

// countingSigner is a crypto.Signer that keeps its key to itself — what a
// key file, HSM or KMS signer is to the handshake: nothing outside it
// can read the private scalar, only Public and Sign.
type countingSigner struct {
	key   *ecdsa.PrivateKey
	signs int
}

func (s *countingSigner) Public() crypto.PublicKey { return &s.key.PublicKey }

func (s *countingSigner) Sign(r io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	s.signs++
	return s.key.Sign(r, digest, opts)
}

// TestHandshake_SignsThroughOpaqueSigners: both identities sign through
// a signer without a readable scalar; Sigma2 is signed by the responder's
// signer once and Sigma3 by the initiator's once, and each side verifies
// the other's against the NOC (E13).
func TestHandshake_SignsThroughOpaqueSigners(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	devSigner := &countingSigner{key: f.device.Signer.(*ecdsa.PrivateKey)}
	ctlSigner := &countingSigner{key: f.controller.Signer.(*ecdsa.PrivateKey)}
	f.device.Signer, f.controller.Signer = devSigner, ctlSigner
	initiator := f.initiator(t, 0x1111, nil)
	responder := f.responder(0x2222, nil)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatalf("initiator rejected the signer's Sigma2: %v", err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatalf("responder rejected the signer's Sigma3: %v", err)
	}
	if devSigner.signs != 1 || ctlSigner.signs != 1 {
		t.Fatalf("signers used %d (initiator) and %d (responder) times, want 1 each", devSigner.signs, ctlSigner.signs)
	}
	if _, err := NewPeerInitiator(InitiatorConfig{Identity: &Identity{NOC: f.device.NOC}, Verifier: f.verifier, RootPublicKey: f.root}); err == nil {
		t.Fatal("an identity without a Signer was accepted")
	}
}

// shapeSigner returns a fixed signature and names a fixed public key, to
// drive signTranscript's checks on what a signer hands back.
type shapeSigner struct {
	pub crypto.PublicKey
	sig []byte
}

func (s shapeSigner) Public() crypto.PublicKey { return s.pub }

func (s shapeSigner) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) { return s.sig, nil }

// TestSignTranscript_ChecksSignerAndSignature: a signer whose key is not
// P-256 is refused before it signs, and a signature that is not ASN.1 or
// whose components fall outside (0, n) is refused instead of being
// packed into a Sigma2 / Sigma3 the peer would reject (E13).
func TestSignTranscript_ChecksSignerAndSignature(t *testing.T) {
	t.Parallel()
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signTranscript(p384, nil, nil, nil, nil); err == nil {
		t.Error("a P-384 signer was accepted")
	}
	if _, err := NewPeerInitiator(InitiatorConfig{Identity: &Identity{Signer: p384}, Verifier: nocVerifier{}, RootPublicKey: []byte{4}}); err == nil {
		t.Error("NewPeerInitiator accepted a P-384 signer")
	}
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der := func(r, s *big.Int) []byte {
		b, err := asn1.Marshal(struct{ R, S *big.Int }{r, s})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, sig := range map[string][]byte{
		"not ASN.1":       {0x01, 0x02},
		"trailing bytes":  append(der(big.NewInt(1), big.NewInt(1)), 0),
		"r zero":          der(big.NewInt(0), big.NewInt(1)),
		"s negative":      der(big.NewInt(1), big.NewInt(-1)),
		"r over 256 bits": der(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)),
		"r equal to n":    der(elliptic.P256().Params().N, big.NewInt(1)),
		"s above n":       der(big.NewInt(1), new(big.Int).Add(elliptic.P256().Params().N, big.NewInt(1))),
	} {
		if _, err := signTranscript(shapeSigner{pub: &p256.PublicKey, sig: sig}, nil, nil, nil, nil); err == nil {
			t.Errorf("%s: signature accepted", name)
		}
	}
}

// nilPublicSigner names no public key at all.
type nilPublicSigner struct{}

func (nilPublicSigner) Public() crypto.PublicKey { return nil }

func (nilPublicSigner) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) { return nil, nil }

// TestCheckSigner_TypedNilAndNilPublicAreErrors: a crypto.Signer that
// holds a nil *ecdsa.PrivateKey is not a nil interface, and its Public
// dereferences the nil key; it, and a signer whose Public is nil or a nil
// *ecdsa.PublicKey, is refused with an error instead of a panic (L1).
func TestCheckSigner_TypedNilAndNilPublicAreErrors(t *testing.T) {
	t.Parallel()
	var typedNil *ecdsa.PrivateKey
	for name, s := range map[string]crypto.Signer{
		"typed nil *ecdsa.PrivateKey":         typedNil,
		"Public returns nil":                  nilPublicSigner{},
		"Public returns nil *ecdsa.PublicKey": shapeSigner{pub: (*ecdsa.PublicKey)(nil)},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: checkSigner panicked: %v", name, r)
				}
			}()
			if err := checkSigner(s); err == nil {
				t.Errorf("%s: checkSigner accepted", name)
			}
		}()
	}
}
