// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

// Package secure_test exercises the public surface of the sigma sub-package
// against the CASE rules of matter.js.
//
// Canonical source: matter.js packages/protocol/test/session/secure/CasePairingTest.ts
// at effbe2151 (3 test cases: "generates the right bytes for sigma 2",
// "generates the right signature", "generates the right bytes for sigma 3").
// The tests here run whole handshakes and check invariants of those cases;
// of the hex vectors only the IPK is used. All other tests below are derived
// invariants ported from the CaseServer / CaseMessages / Fabric.ts production
// code rather than from the test file itself.
package secure_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// mustDecodeHex decodes a hex string; fatal on error.
func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("mustDecodeHex %q: %v", s, err)
	}
	return b
}

// caseTestVerifier is a test-only PeerVerifier whose NOC bytes ARE the
// uncompressed P-256 public key (shortcut to avoid TLV certificate parsing).
type caseTestVerifier struct{}

func (caseTestVerifier) Verify(noc, _ []byte) (sigma.PeerIdentity, error) {
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), noc)
	if err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("caseTestVerifier: invalid noc fixture: %w", err)
	}
	s, ok := caseTestSubjects.Load(string(noc))
	if !ok {
		return sigma.PeerIdentity{}, errors.New("caseTestVerifier: no subject for noc fixture")
	}
	subj := s.([2]uint64)
	return sigma.PeerIdentity{PublicKey: pub, NodeID: datatype.NodeID(subj[0]), FabricID: datatype.FabricID(subj[1])}, nil
}

// caseTestSubjects is the rig's adapter for the NOC subject: the fixture
// NOC is a bare public key, so newCaseIdentity records its node and
// fabric id here and caseTestVerifier returns them as the peer identity.
var caseTestSubjects sync.Map // string(noc) → [2]uint64{nodeID, fabricID}

func newCaseIdentity(t *testing.T, nodeID datatype.NodeID, fabricID datatype.FabricID, ipk [16]byte) *sigma.Identity {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("newCaseIdentity: %v", err)
	}
	// The NOC fixture is the bare 65-byte uncompressed P-256 point that
	// caseTestVerifier parses back with ecdsa.ParseUncompressedPublicKey
	// above; PublicKey.Bytes is that call's exact inverse, so the
	// deprecated elliptic.Marshal is not needed here.
	noc, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("newCaseIdentity: PublicKey.Bytes: %v", err)
	}
	caseTestSubjects.Store(string(noc), [2]uint64{uint64(nodeID), uint64(fabricID)})
	return &sigma.Identity{NOC: noc, Signer: priv, NodeID: nodeID, FabricID: fabricID, IPK: ipk}
}

func randomIPK(t *testing.T) [16]byte {
	t.Helper()
	var ipk [16]byte
	if _, err := rand.Read(ipk[:]); err != nil {
		t.Fatalf("randomIPK: %v", err)
	}
	return ipk
}

// runFullSigma drives a complete Sigma1/2/3 exchange and returns both sides'
// session keys. Any step failure is fatal.
func runFullSigma(t *testing.T, initID, respID *sigma.Identity) (initiatorKeys, responderKeys sigma.SessionKeys) {
	t.Helper()
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, initID, verifier, 0x1001)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: respID, Verifier: verifier, SessionID: 0x2001})

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	est, err := responder.ProcessSigma3(s3)
	if err != nil {
		t.Fatalf("ProcessSigma3: %v", err)
	}
	ik, _ := initiator.SessionKeys()
	rk := est.Keys
	return ik, rk
}

// TestParityMatterJS_CasePairing_Sigma2_KeyMaterial asserts that a full
// Sigma1/2/3 exchange produces matching session keys on both sides. Drift in
// sigma2Salt, S2K, AES-CCM encryption, TBE2 encoding or TBE3 decryption
// surfaces as a key mismatch.
//
// Source-Origin: derived invariant covering the key-material path of
// matter.js packages/protocol/test/session/secure/CasePairingTest.ts:14
// (case "generates the right bytes for sigma 2"). The canonical test pins
// specific hex vectors; this test pins the symmetry invariant end-to-end.
func TestParityMatterJS_CasePairing_Sigma2_KeyMaterial(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	ik, rk := runFullSigma(t, newCaseIdentity(t, 0xAAAA, 1, ipk), newCaseIdentity(t, 0xBBBB, 1, ipk))

	if !bytes.Equal(ik.I2RKey[:], rk.I2RKey[:]) {
		t.Errorf("I2RKey mismatch\n init=%x\n resp=%x", ik.I2RKey, rk.I2RKey)
	}
	if !bytes.Equal(ik.R2IKey[:], rk.R2IKey[:]) {
		t.Errorf("R2IKey mismatch\n init=%x\n resp=%x", ik.R2IKey, rk.R2IKey)
	}
	if !bytes.Equal(ik.AttestationChallenge[:], rk.AttestationChallenge[:]) {
		t.Errorf("AttestationChallenge mismatch\n init=%x\n resp=%x", ik.AttestationChallenge, rk.AttestationChallenge)
	}
}

// TestParityMatterJS_CasePairing_Sigma2_TamperedEncryptedRejected verifies
// that Encrypted2 with its first byte flipped returns ErrUnauthenticated on
// the initiator side. Pins the AES-CCM tag-verification path.
//
// Source-Origin: derived invariant; the initiator opens what the case
// "generates the right bytes for sigma 2" seals at
// matter.js packages/protocol/test/session/secure/CasePairingTest.ts:58
// (`const encrypted = crypto.encrypt(sigma2Key, encryptedDataPlain, ...)`).
func TestParityMatterJS_CasePairing_Sigma2_TamperedEncryptedRejected(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0xAAAA, 1, ipk), verifier, 1)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xBBBB, 1, ipk), Verifier: verifier, SessionID: 2})

	s1, _ := initiator.GenerateSigma1()
	s2, _ := sigma2Of(responder.ProcessSigma1(s1))
	s2.Encrypted2 = append([]byte(nil), s2.Encrypted2...)
	s2.Encrypted2[0] ^= 0xFF
	if _, err := initiator.ProcessSigma2Bytes(s2.Marshal()); !errors.Is(err, sigma.ErrUnauthenticated) {
		t.Fatalf("tampered Encrypted2: err=%v, want ErrUnauthenticated", err)
	}
}

// TestParityMatterJS_CasePairing_Sigma3_KeySchedule verifies the Sigma3
// key-schedule path (sigma3Salt, S3K, final session keys).
//
// Source-Origin: derived invariant covering the key-schedule path of
// matter.js packages/protocol/test/session/secure/CasePairingTest.ts:75
// (case "generates the right bytes for sigma 3"). The canonical test pins
// specific decryptKey hex vectors; this test pins the symmetry invariant.
func TestParityMatterJS_CasePairing_Sigma3_KeySchedule(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	ik, rk := runFullSigma(t, newCaseIdentity(t, 0x1111, 2, ipk), newCaseIdentity(t, 0x2222, 2, ipk))
	if !bytes.Equal(ik.I2RKey[:], rk.I2RKey[:]) {
		t.Errorf("Sigma3: I2RKey mismatch\n init=%x\n resp=%x", ik.I2RKey, rk.I2RKey)
	}
}

// TestParityMatterJS_CasePairing_Sigma3_TamperedRejected verifies that a
// tampered Sigma3 encrypted3 payload returns ErrUnauthenticated on the
// responder side. Pins the AES-CCM tag-verification path on the Sigma3 side.
//
// Source-Origin: derived invariant; covers the AES-CCM decrypt path at
// matter.js packages/protocol/test/session/secure/CasePairingTest.ts:98
// (`const peerEncryptedData = crypto.decrypt(sigma3Key, peerEncrypted, ...)`).
func TestParityMatterJS_CasePairing_Sigma3_TamperedRejected(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0xCCCC, 3, ipk), verifier, 0x0001)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xDDDD, 3, ipk), Verifier: verifier, SessionID: 0x0002})
	s1, _ := initiator.GenerateSigma1()
	s2, _ := sigma2Of(responder.ProcessSigma1(s1))
	s3, _ := initiator.ProcessSigma2Bytes(s2.Marshal())
	tampered := append([]byte(nil), s3...)
	tampered[len(tampered)-8] ^= 0x01
	if _, err := responder.ProcessSigma3(tampered); !errors.Is(err, sigma.ErrUnauthenticated) {
		t.Fatalf("tampered Sigma3: err=%v, want ErrUnauthenticated", err)
	}
}

// TestParityMatterJS_CasePairing_DestinationID_Deterministic verifies that
// ComputeDestinationID is deterministic and fabric-scoped: another fabric id
// must produce a distinct output. The other inputs are not varied.
//
// Source-Origin: derived invariant from
// matter.js packages/protocol/src/fabric/Fabric.ts destinationIdsFor /
// #generateSalt.
func TestParityMatterJS_CasePairing_DestinationID_Deterministic(t *testing.T) {
	t.Parallel()
	var ipk [16]byte
	for i := range ipk {
		ipk[i] = byte(0xAA + i)
	}
	var rnd [sigma.RandomSize]byte
	for i := range rnd {
		rnd[i] = byte(i * 7)
	}
	rootPub := make([]byte, 65)
	rootPub[0] = 0x04
	for i := 1; i < 65; i++ {
		rootPub[i] = byte(i * 3)
	}
	a := sigma.ComputeDestinationID(ipk, rnd, rootPub, 0x1122334455667788, 0xAABBCCDDEEFF0011)
	b := sigma.ComputeDestinationID(ipk, rnd, rootPub, 0x1122334455667788, 0xAABBCCDDEEFF0011)
	if a != b {
		t.Fatalf("non-deterministic: %x vs %x", a, b)
	}
	c := sigma.ComputeDestinationID(ipk, rnd, rootPub, 0x1122334455667789, 0xAABBCCDDEEFF0011)
	if a == c {
		t.Errorf("collides across distinct fabricIDs")
	}
}

// TestParityMatterJS_CasePairing_Sigma1_BadEphPoint verifies that an
// off-curve ephemeral public key in Sigma1 returns ErrInvalidPoint. Pins
// the eph-key validation path in the responder.
//
// Source-Origin: derived invariant; matter.js uses the peer's key in
// packages/protocol/src/session/case/CaseServer.ts:231-251 (#generateSigma2).
func TestParityMatterJS_CasePairing_Sigma1_BadEphPoint(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xFFFF, 4, ipk), Verifier: caseTestVerifier{}, SessionID: 3})
	badEph := make([]byte, sigma.EphPubKeySize)
	badEph[0] = 0x05
	bad := sigma.Sigma1{
		InitiatorRandom:    [sigma.RandomSize]byte{},
		InitiatorSessionID: 1,
		DestinationID:      [32]byte{},
		InitiatorEphPubKey: badEph,
	}.Marshal()
	if _, err := sigma2Of(responder.ProcessSigma1(bad)); !errors.Is(err, sigma.ErrInvalidPoint) {
		t.Fatalf("off-curve eph: err=%v, want ErrInvalidPoint", err)
	}
}

// TestParityMatterJS_CasePairing_IPKDivergence verifies that peers with
// different IPKs fail with ErrUnauthenticated. Locks that the IPK starts
// sigma2Salt: with another IPK the initiator derives another S2K and
// cannot open Encrypted2.
//
// Source-Origin: derived invariant from the sigma2Salt construction in
// matter.js packages/protocol/src/session/case/CaseServer.ts:253-258
// (operationalIdentityProtectionKey first in sigma2Salt).
func TestParityMatterJS_CasePairing_IPKDivergence(t *testing.T) {
	t.Parallel()
	ipkA := randomIPK(t)
	ipkB := randomIPK(t)
	for bytes.Equal(ipkA[:], ipkB[:]) {
		ipkB = randomIPK(t)
	}
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0x1234, 5, ipkA), verifier, 0x10)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0x5678, 5, ipkB), Verifier: verifier, SessionID: 0x20})
	s1, _ := initiator.GenerateSigma1()
	s2, _ := sigma2Of(responder.ProcessSigma1(s1))
	if _, err := initiator.ProcessSigma2Bytes(s2.Marshal()); !errors.Is(err, sigma.ErrUnauthenticated) {
		t.Fatalf("IPK mismatch: err=%v, want ErrUnauthenticated", err)
	}
}

// TestParityMatterJS_CasePairing_MulticastIdempotency verifies that N
// concurrent ProcessSigma1 calls with identical bytes return the same Sigma2:
// the responder keeps the first Sigma2 it computed and returns it for a
// duplicate Sigma1 (see docs/matter-ecosystem-observations.md). The cache is
// this module's own: matter.js's #handleSigma1 keeps no Sigma2
// (packages/protocol/src/session/case/CaseServer.ts:104-143 at effbe2151).
func TestParityMatterJS_CasePairing_MulticastIdempotency(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0xAAAA, 6, ipk), verifier, 0x100)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xBBBB, 6, ipk), Verifier: verifier, SessionID: 0x200})
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	type res struct {
		s2  sigma.Sigma2
		err error
	}
	const fanout = 4
	ch := make(chan res, fanout)
	goStart := make(chan struct{})
	for range fanout {
		go func() {
			<-goStart
			s2, err := sigma2Of(responder.ProcessSigma1(s1))
			ch <- res{s2, err}
		}()
	}
	close(goStart)
	first := <-ch
	if first.err != nil {
		t.Fatalf("ProcessSigma1[0]: %v", first.err)
	}
	for i := 1; i < fanout; i++ {
		r := <-ch
		if r.err != nil {
			t.Errorf("ProcessSigma1[%d]: %v", i, r.err)
		}
		if !bytes.Equal(r.s2.Encrypted2, first.s2.Encrypted2) {
			t.Errorf("ProcessSigma1[%d]: Encrypted2 diverged (race regressed)", i)
		}
	}
}

// TestParityMatterJS_CasePairing_Sigma3_Idempotency verifies that a duplicate
// Sigma3 (an MRP retransmission, see docs/matter-ecosystem-observations.md)
// is accepted after the session is finished: the first step returns the
// session, the duplicate sigma.ErrSigma3Retransmitted and none.
func TestParityMatterJS_CasePairing_Sigma3_Idempotency(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0x3333, 7, ipk), verifier, 0x300)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0x4444, 7, ipk), Verifier: verifier, SessionID: 0x400})
	s1, _ := initiator.GenerateSigma1()
	s2, _ := sigma2Of(responder.ProcessSigma1(s1))
	s3, _ := initiator.ProcessSigma2Bytes(s2.Marshal())
	if est, err := responder.ProcessSigma3(s3); err != nil || est == nil {
		t.Fatalf("ProcessSigma3 first = %v, %v; want the established session", est, err)
	}
	if est, err := responder.ProcessSigma3(s3); !errors.Is(err, sigma.ErrSigma3Retransmitted) || est != nil {
		t.Fatalf("ProcessSigma3 retransmit = %v, %v; want nil, ErrSigma3Retransmitted", est, err)
	}
}

// TestParityMatterJS_CasePairing_StateGuards locks the state-machine
// invariants for both Initiator and Responder.
//
// Source-Origin: this module's own guards. matter.js's CaseServer has no
// states to guard: #generateSigma2 sends Sigma2 and reads Sigma3 itself
// (readSigma3, packages/protocol/src/session/case/CaseServer.ts:287 at
// effbe2151).
func TestParityMatterJS_CasePairing_StateGuards(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	v := caseTestVerifier{}

	t.Run("double_sigma1", func(t *testing.T) {
		t.Parallel()
		i := newFixtureInitiator(t, newCaseIdentity(t, 1, 8, ipk), v, 1)
		_, _ = i.GenerateSigma1()
		if _, err := i.GenerateSigma1(); !errors.Is(err, sigma.ErrSessionState) {
			t.Fatalf("err=%v, want ErrSessionState", err)
		}
	})
	t.Run("sigma2_before_sigma1", func(t *testing.T) {
		t.Parallel()
		i := newFixtureInitiator(t, newCaseIdentity(t, 2, 8, ipk), v, 2)
		if _, err := i.ProcessSigma2Bytes(nil); !errors.Is(err, sigma.ErrSessionState) {
			t.Fatalf("err=%v, want ErrSessionState", err)
		}
	})
	t.Run("sigma3_before_sigma1", func(t *testing.T) {
		t.Parallel()
		r := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 3, 8, ipk), Verifier: v, SessionID: 3})
		if _, err := r.ProcessSigma3(nil); !errors.Is(err, sigma.ErrSessionState) {
			t.Fatalf("err=%v, want ErrSessionState", err)
		}
	})
}

// TestParityMatterJS_CasePairing_HexPinned_IPK drives a full exchange with the
// IPK vector from CasePairingTest.ts line 17 and asserts the resulting I2RKey
// is non-zero. Guards against silent HKDF derivation failures.
//
// The IPK is that of matter.js
// packages/protocol/test/session/secure/CasePairingTest.ts:17 (case
// "generates the right bytes for sigma 2", ipk vector `0c677d9b...`); no
// other vector of the case is used and none of its bytes is compared.
func TestParityMatterJS_CasePairing_HexPinned_IPK(t *testing.T) {
	t.Parallel()
	var ipk [16]byte
	copy(ipk[:], mustDecodeHex(t, "0c677d9b5ac585827b577470bd9bd516"))
	ik, _ := runFullSigma(t, newCaseIdentity(t, 0x1234, 42, ipk), newCaseIdentity(t, 0x5678, 42, ipk))
	if bytes.Equal(ik.I2RKey[:], make([]byte, 16)) {
		t.Error("I2RKey is all-zero — HKDF derivation silent-failed")
	}
}

// TestParityMatterJS_CasePairing_Sigma2_SessionParamsField5 pins that the
// Sigma2 wire output includes the responderSessionParams sub-struct (field 5)
// when the responder has non-zero session parameters configured. A missing
// field 5 causes the commissioner to fall back to spec defaults (500/300 ms)
// which is wrong for a bridge that wants longer idle intervals.
//
// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts:275-281
// at effbe2151 (`sendSigma2({ ..., responderSessionParams:
// this.#sessions.sessionParameters })`) and chip CASESession.cpp:91, :1383-1384
// at 043d5633 (context tag 5, kResponderSessionParams).
func TestParityMatterJS_CasePairing_Sigma2_SessionParamsField5(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0xAAAA, 9, ipk), verifier, 0x500)

	// Wire session parameters: non-zero SII + SAI to exercise field-5 emission.
	sp := &sessionparams.Parameters{
		SessionIdleInterval:   5000, // 5 s — larger than spec default 500 ms
		SessionActiveInterval: 500,
	}
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xBBBB, 9, ipk), Verifier: verifier, SessionID: 0x600, SessionParameters: sp})

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}

	// Field 5 must be present in the Sigma2 struct and match what was set.
	if s2.SessionParams == nil {
		t.Fatal("Sigma2.SessionParams is nil — responder did not emit field 5")
	}
	if s2.SessionParams.SessionIdleInterval != sp.SessionIdleInterval {
		t.Errorf("SessionIdleInterval: got %d, want %d",
			s2.SessionParams.SessionIdleInterval, sp.SessionIdleInterval)
	}
	if s2.SessionParams.SessionActiveInterval != sp.SessionActiveInterval {
		t.Errorf("SessionActiveInterval: got %d, want %d",
			s2.SessionParams.SessionActiveInterval, sp.SessionActiveInterval)
	}

	// Complete the exchange to verify field 5 does not break the key schedule.
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	est, err := responder.ProcessSigma3(s3)
	if err != nil {
		t.Fatalf("ProcessSigma3: %v", err)
	}
	ik, _ := initiator.SessionKeys()
	rk := est.Keys
	if !bytes.Equal(ik.I2RKey[:], rk.I2RKey[:]) {
		t.Errorf("I2RKey mismatch after session-params exchange\n init=%x\n resp=%x", ik.I2RKey, rk.I2RKey)
	}

	// When no session params are set, field 5 is absent or carries no
	// interval.
	initiator2 := newFixtureInitiator(t, newCaseIdentity(t, 0xCCCC, 9, ipk), verifier, 0x700)
	responder2 := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xDDDD, 9, ipk), Verifier: verifier, SessionID: 0x800})
	s1b, _ := initiator2.GenerateSigma1()
	s2b, err := sigma2Of(responder2.ProcessSigma1(s1b))
	if err != nil {
		t.Fatalf("ProcessSigma1 no-params: %v", err)
	}
	// The key invariant: no session params on the responder → SessionParams nil or empty.
	if s2b.SessionParams != nil &&
		(s2b.SessionParams.SessionIdleInterval != 0 ||
			s2b.SessionParams.SessionActiveInterval != 0 ||
			s2b.SessionParams.SessionActiveThreshold != 0) {
		t.Errorf("Sigma2 without SessionParameters emitted non-empty field 5: %+v", s2b.SessionParams)
	}
}

// TestParityMatterJS_CasePairing_Sigma3_TranscriptEphOrderAsymmetry runs a
// whole handshake between this module's initiator and responder: it succeeds
// only when each side verifies the ephemeral-key order the other signs. The
// responder signs (respEph, initEph) in Sigma2 and the initiator signs
// (initEph, respEph) in Sigma3; a side that verifies the other order answers
// ErrSignatureInvalid. The test does not compare the order with matter.js's
// bytes.
//
// The asymmetry is that of Matter Core Spec §4.14.2.3:
//   - Sigma2 TlvSignedData: {respNOC, respEph [tag 3], initEph [tag 4]}
//   - Sigma3 TlvSignedData: {initNOC, initEph [tag 3], respEph [tag 4]}
//
// matter.js's case "generates the right bytes for sigma 3" builds
// peerSignatureData the same way, as the responder reading Sigma3
// (packages/protocol/test/session/secure/CasePairingTest.ts:106-111):
// responderPublicKey (tag 3) is peerEcdhPublicKey, the initiator's key, and
// initiatorPublicKey (tag 4) is ecdhPublicKey, its own.
func TestParityMatterJS_CasePairing_Sigma3_TranscriptEphOrderAsymmetry(t *testing.T) {
	t.Parallel()
	ipk := randomIPK(t)
	verifier := caseTestVerifier{}

	// Run a successful exchange to establish that the asymmetric signing is
	// consistent end-to-end: Sigma2 signs (respEph, initEph) and Sigma3 signs
	// (initEph, respEph). Any regression in either order produces a failed
	// verifyTranscript call which surfaces as ErrSignatureInvalid.
	initiator := newFixtureInitiator(t, newCaseIdentity(t, 0xA1B2, 10, ipk), verifier, 0x900)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0xC3D4, 10, ipk), Verifier: verifier, SessionID: 0xA00})

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v — Sigma2 transcript signature verification failed", err)
	}
	est, err := responder.ProcessSigma3(s3)
	if err != nil {
		t.Fatalf("ProcessSigma3: %v — Sigma3 transcript signature verification failed", err)
	}

	// Verify the session is established successfully — if either signature was
	// computed with the wrong eph order the exchange would have failed above.
	ik, ok := initiator.SessionKeys()
	if !ok {
		t.Fatal("initiator has no session keys")
	}
	if est == nil {
		t.Fatal("responder has no session keys")
	}
	rk := est.Keys
	if !bytes.Equal(ik.I2RKey[:], rk.I2RKey[:]) {
		t.Errorf("eph-order asymmetry regression: I2RKey mismatch\n init=%x\n resp=%x", ik.I2RKey, rk.I2RKey)
	}

	// A tampered Sigma3 must be rejected.
	initiator2 := newFixtureInitiator(t, newCaseIdentity(t, 0xE5F6, 10, ipk), verifier, 0xB00)
	responder2 := sigma.NewResponder(sigma.ResponderConfig{Identity: newCaseIdentity(t, 0x0708, 10, ipk), Verifier: verifier, SessionID: 0xC00})
	s1b, _ := initiator2.GenerateSigma1()
	s2b, _ := sigma2Of(responder2.ProcessSigma1(s1b))
	s3b, _ := initiator2.ProcessSigma2Bytes(s2b.Marshal())

	// Flip a byte in the middle of the Sigma3 message, away from the AES-CCM
	// tag at the tail: the tag check fails over the changed ciphertext, so
	// the responder refuses before it reads a signature.
	corrupted := append([]byte(nil), s3b...)
	if len(corrupted) > 10 {
		corrupted[len(corrupted)/2] ^= 0xFF
	}
	if _, err := responder2.ProcessSigma3(corrupted); !errors.Is(err, sigma.ErrUnauthenticated) {
		t.Errorf("corrupted Sigma3: err=%v, want ErrUnauthenticated", err)
	}
}

// sigma2Of is the full handshake's reply of a [sigma.Responder.ProcessSigma1]
// step: its Sigma2, or an error when the step failed or took the
// resumption fast path.
func sigma2Of(res sigma.Sigma1ProcessResult, err error) (sigma.Sigma2, error) {
	if err != nil {
		return sigma.Sigma2{}, err
	}
	if res.Sigma2 == nil {
		return sigma.Sigma2{}, errors.New("test: the Sigma1 took the resumption fast path")
	}
	return *res.Sigma2, nil
}
