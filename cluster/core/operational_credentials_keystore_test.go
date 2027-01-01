// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// signsWith reports whether s signs, and its signature verifies under the
// uncompressed P-256 point pub.
func signsWith(t *testing.T, s crypto.Signer, pub []byte) bool {
	t.Helper()
	digest := sha256.Sum256([]byte("operational keystore"))
	sig, err := s.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return false
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
	if err != nil {
		t.Fatal(err)
	}
	return ecdsa.VerifyASN1(key, digest[:], sig)
}

// publicOf is the signer's public key as the uncompressed point, nil
// without one.
func publicOf(t *testing.T, s crypto.Signer) []byte {
	t.Helper()
	pub, ok := s.Public().(*ecdsa.PublicKey)
	if !ok || pub == nil {
		return nil
	}
	raw, err := pub.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// nocPublicKey is the public key of the fabric's stored NOC.
func nocPublicKey(ctx context.Context, t *testing.T, st core.StoreFacade, idx datatype.FabricIndex) []byte {
	t.Helper()
	id, err := st.GetIdentity(ctx, idx)
	if err != nil {
		t.Fatal(err)
	}
	noc, err := mattercert.Decode(id.NOC)
	if err != nil {
		t.Fatal(err)
	}
	return noc.PublicKey
}

// TestOpcredsKeystore_AddNOCExpiryDiscardsTheKey: the key an AddNOC
// activated signs for the new fabric before CommissioningComplete
// (connectedhomeip src/crypto/OperationalKeystore.h:87-88 at 043d5633),
// and the fail-safe's end discards it — no signature with it afterwards, nothing pending.
func TestOpcredsKeystore_AddNOCExpiryDiscardsTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := memstore.New()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	_, _, idx := commissionTestFabric(ctx, t, oc)
	ks := oc.Keystore()
	pub := nocPublicKey(ctx, t, st, idx)
	if !ks.Has(ctx, idx) || !signsWith(t, ks.Signer(idx), pub) {
		t.Fatal("the key AddNOC activated does not sign for its fabric before CommissioningComplete")
	}
	oc.OnFailSafeExpiry(ctx, idx)
	if ks.HasPending(context.Background()) || ks.Has(ctx, idx) {
		t.Fatalf("after the fail-safe's end: pending=%v has=%v, want neither", ks.HasPending(context.Background()), ks.Has(ctx, idx))
	}
	if _, err := ks.Signer(idx).Sign(rand.Reader, make([]byte, 32), crypto.SHA256); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("the discarded key's signer = %v, want ErrKeystoreFabric", err)
	}
}

// TestOpcredsKeystore_UpdateNOCExpiryRestoresTheKey: after an UpdateNOC the
// new key signs; the fail-safe's end before CommissioningComplete brings the
// replaced key back (connectedhomeip src/crypto/OperationalKeystore.h:179-182
// at 043d5633) — in the keystore and in the store row it reads at the next start.
func TestOpcredsKeystore_UpdateNOCExpiryRestoresTheKey(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := open(t)
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
			if err != nil {
				t.Fatal(err)
			}
			_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			ks := oc.Keystore()
			oldPub := nocPublicKey(ctx, t, st, idx)
			fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
			nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)
			resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
			if err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
				t.Fatalf("UpdateNOC = %+v, %v", resp, err)
			}
			newPub := nocPublicKey(ctx, t, st, idx)
			if bytes.Equal(newPub, oldPub) || !signsWith(t, ks.Signer(idx), newPub) {
				t.Fatal("the updated key does not sign for the fabric")
			}
			oc.OnFailSafeExpiry(ctx, idx)
			if !bytes.Equal(publicOf(t, ks.Signer(idx)), oldPub) || !signsWith(t, ks.Signer(idx), oldPub) {
				t.Fatal("the fail-safe's end did not bring the replaced key back")
			}
			restarted := restartOpcreds(t, st)
			if !signsWith(t, restarted.Keystore().Signer(idx), oldPub) {
				t.Fatal("after a restart the fabric does not sign with the restored key")
			}
		})
	}
}

// TestOpcredsKeystore_RestartWithAPendingKey: a node that goes down after
// AddNOC or UpdateNOC and before CommissioningComplete comes back with no
// key pending; an added fabric has no key, an updated one its committed
// key (the start's rollback, rollbackPendingAtStart).
func TestOpcredsKeystore_RestartWithAPendingKey(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := open(t)
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
			if err != nil {
				t.Fatal(err)
			}
			_, rootPriv, committed := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			oldPub := nocPublicKey(ctx, t, st, committed)
			fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: committed, FabricFiltered: true})
			nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)
			if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
				t.Fatalf("UpdateNOC = %+v, %v", resp, err)
			}
			restarted := restartOpcreds(t, st)
			ks := restarted.Keystore()
			if ks.HasPending(context.Background()) {
				t.Error("a key is pending after the restart")
			}
			if !signsWith(t, ks.Signer(committed), oldPub) {
				t.Error("the updated fabric does not sign with its committed key after the restart")
			}

			// The added fabric of an interrupted AddNOC has no key.
			restarted.ReplaceFailSafeForTest(armedFailSafe(0))
			_, _, added := commissionTestFabric(ctx, t, restarted)
			again := restartOpcreds(t, st)
			if again.Keystore().Has(ctx, added) && added != committed {
				t.Errorf("the rolled-back fabric %d has a key after the restart", added)
			}
		})
	}
}

// TestOpcredsKeystore_DisarmDrawsANewPair: the pair belongs to one
// fail-safe context. A repeated CSRRequest in it answers over the same
// pair (matter.js FailsafeContext.ts:185 at 2fc8945be); after ArmFailSafe
// with ExpiryLengthSeconds 0 — which runs OperationalCredentials' rollback
// — and a new arm, the next CSRRequest draws another, and an AddNOC with a
// NOC over the old key answers InvalidPublicKey (TC_OPCREDS_3_1.py
// :542-546 at 043d5633). The old key never signs.
func TestOpcredsKeystore_DisarmDrawsANewPair(t *testing.T) {
	t.Parallel()
	ctx := overPASE(context.Background())
	st := memstore.New()
	r := newFailSafeRig(t, st, st, nil, nil)
	arm := func(seconds uint16) {
		t.Helper()
		resp, err := r.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
		if err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("ArmFailSafe(%d) = %+v, %v", seconds, resp, err)
		}
	}
	root := func() *ecdsa.PrivateKey {
		t.Helper()
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: buildCoreSignedCert(t, priv, true, priv)}); err != nil {
			t.Fatalf("AddTrustedRootCertificate: %v", err)
		}
		return priv
	}
	arm(60)
	root()
	first := issueCSRPendingPubKey(ctx, t, r.oc, false)
	if again := issueCSRPendingPubKey(ctx, t, r.oc, false); !bytes.Equal(again, first) {
		t.Fatal("a repeated CSRRequest in the same fail-safe drew another pair")
	}
	arm(0) // disarm: the fail-safe's rollback
	if r.oc.Keystore().HasPending(context.Background()) {
		t.Fatal("the disarm left the key pending")
	}
	arm(60)
	rootPriv := root()
	second := issueCSRPendingPubKey(ctx, t, r.oc, false)
	if bytes.Equal(second, first) {
		t.Fatal("the CSRRequest after the disarm answered over the old pair")
	}
	add := func(pub []byte) nocResult {
		t.Helper()
		resp, err := r.oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
			NocValue:         buildCoreSignedCertForPubKey(t, pub, false, rootPriv, testDefaultFabricID, testDefaultNodeID),
			IpkValue:         make([]byte, 16),
			CaseAdminSubject: 0xABCD,
			AdminVendorId:    0x1234,
		})
		if err != nil {
			t.Fatalf("AddNOC: %v", err)
		}
		return nocAnswer(resp)
	}
	if got := add(first); got.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidPublicKey {
		t.Fatalf("AddNOC over the old pair = %d (%s), want InvalidPublicKey", got.StatusCode, got.DebugText)
	}
	got := add(second)
	if got.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC over the new pair = %d (%s)", got.StatusCode, got.DebugText)
	}
	if s := r.oc.Keystore().Signer(got.FabricIndex); signsWith(t, s, first) || !signsWith(t, s, second) {
		t.Fatal("the fabric does not sign with the new pair alone")
	}
}

// opaqueKeystore is a host keystore whose keys cannot be exported: it
// answers only through the port. It keeps the semantics of the port in
// the smallest form.
type opaqueKeystore struct {
	mu        sync.Mutex
	pending   *opaqueKey
	committed map[datatype.FabricIndex]*ecdsa.PrivateKey
}

type opaqueKey struct {
	fabric datatype.FabricIndex
	key    *ecdsa.PrivateKey
	active bool
}

func (k *opaqueKeystore) HasPending(context.Context) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pending != nil
}

func (k *opaqueKeystore) active(fabric datatype.FabricIndex) *ecdsa.PrivateKey {
	if p := k.pending; p != nil && p.active && p.fabric == fabric {
		return p.key
	}
	return k.committed[fabric]
}

func (k *opaqueKeystore) Has(_ context.Context, fabric datatype.FabricIndex) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.active(fabric) != nil
}

func (k *opaqueKeystore) New(_ context.Context, fabric datatype.FabricIndex) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending != nil && k.pending.fabric != fabric {
		return nil, contract.ErrKeystoreFabric
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := mattercert.CreateCSR(priv, rand.Reader)
	if err != nil {
		return nil, err
	}
	k.pending = &opaqueKey{fabric: fabric, key: priv}
	return csr, nil
}

func (k *opaqueKeystore) Activate(_ context.Context, fabric datatype.FabricIndex, nocPublicKey []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.pending
	if p == nil || (p.fabric != fabric && p.fabric != datatype.NoFabric) {
		return contract.ErrKeystoreFabric
	}
	if pub, _ := p.key.PublicKey.Bytes(); !bytes.Equal(pub, nocPublicKey) {
		return contract.ErrKeystorePublicKey
	}
	p.fabric, p.active = fabric, true
	return nil
}

func (k *opaqueKeystore) Commit(_ context.Context, fabric datatype.FabricIndex) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending == nil || k.pending.fabric != fabric {
		return contract.ErrKeystoreFabric
	}
	if !k.pending.active {
		return contract.ErrKeystoreState
	}
	k.committed[fabric], k.pending = k.pending.key, nil
	return nil
}

func (k *opaqueKeystore) Remove(_ context.Context, fabric datatype.FabricIndex) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, had := k.committed[fabric]
	delete(k.committed, fabric)
	if k.pending != nil && k.pending.fabric == fabric {
		k.pending, had = nil, true
	}
	if !had {
		return contract.ErrKeystoreFabric
	}
	return nil
}

func (k *opaqueKeystore) RevertPending(context.Context) {
	k.mu.Lock()
	k.pending = nil
	k.mu.Unlock()
}

func (k *opaqueKeystore) Signer(fabric datatype.FabricIndex) crypto.Signer {
	return opaqueSigner{k: k, fabric: fabric}
}

type opaqueSigner struct {
	k      *opaqueKeystore
	fabric datatype.FabricIndex
}

func (s opaqueSigner) Public() crypto.PublicKey {
	s.k.mu.Lock()
	defer s.k.mu.Unlock()
	if p := s.k.active(s.fabric); p != nil {
		return &p.PublicKey
	}
	return nil
}

func (s opaqueSigner) Sign(rnd io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	s.k.mu.Lock()
	p := s.k.active(s.fabric)
	s.k.mu.Unlock()
	if p == nil {
		return nil, contract.ErrKeystoreFabric
	}
	return p.Sign(rnd, digest, opts)
}

// TestOpcredsKeystore_HostKeystoreKeepsTheKey: with a host keystore the key
// never reaches the store — the identity row holds an empty key after
// CommissioningComplete and after UpdateNOC — and the fabric signs
// through the keystore, the VID verification response among it.
func TestOpcredsKeystore_HostKeystoreKeepsTheKey(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := open(t)
			ks := &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks})
			if err != nil {
				t.Fatal(err)
			}
			if oc.Keystore() != contract.OperationalKeystore(ks) {
				t.Fatal("the server does not use the host keystore")
			}
			_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			emptyKey := func(step string) {
				t.Helper()
				id, err := st.GetIdentity(ctx, idx)
				if err != nil {
					t.Fatal(err)
				}
				if len(id.PrivateKey) != 0 {
					t.Fatalf("after %s the store holds an operational key (%d bytes)", step, len(id.PrivateKey))
				}
			}
			emptyKey("CommissioningComplete")
			if !signsWith(t, ks.Signer(idx), nocPublicKey(ctx, t, st, idx)) {
				t.Fatal("the committed fabric does not sign through the host keystore")
			}
			fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
			nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)
			if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
				t.Fatalf("UpdateNOC = %+v, %v", resp, err)
			}
			emptyKey("UpdateNOC")
			commitForTest(t, oc)
			if !signsWith(t, ks.Signer(idx), nocPublicKey(ctx, t, st, idx)) {
				t.Fatal("the updated fabric does not sign through the host keystore")
			}
			resp, err := oc.MatterInvoke(sessionChallengeCtx(fabCtx), 0x0D, opcredsdef.SignVidVerificationRequestRequest{
				FabricIndex: idx, ClientChallenge: make([]byte, 32),
			})
			if err != nil {
				t.Fatalf("SignVIDVerificationRequest: %v", err)
			}
			if sig := resp.(opcredsdef.SignVidVerificationResponse).Signature; len(sig) != 64 {
				t.Fatalf("SignVIDVerificationRequest signature of %d bytes", len(sig))
			}
		})
	}
}

// pendingTarget is the target of the keystore's pending key, and whether
// one is pending.
func (k *opaqueKeystore) pendingTarget() (datatype.FabricIndex, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending == nil {
		return datatype.NoFabric, false
	}
	return k.pending.fabric, true
}

// TestOpcredsKeystore_CSRForAnotherTargetDrawsANewPair: in one fail-safe
// context a CSRRequest for the same target answers over the pending pair,
// one for another target (UpdateNOC's accessing fabric, AddNOC's NoFabric)
// reverts the pending key and draws a new pair bound to the new target.
// The host keystore refuses New while a key for another target is pending
// (connectedhomeip's default keystore does too,
// PersistentStorageOperationalKeystore.cpp:205-209 at 043d5633), so the
// requests succeed only because the server reverts first; the UpdateNOC
// over the last pair activates it for the fabric. This module's own
// behaviour, between matter.js's one pair per context and
// connectedhomeip's Failure (by_design BD-chip-OperationalKeystore-Port).
func TestOpcredsKeystore_CSRForAnotherTargetDrawsANewPair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ks := &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: memstore.New(), SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks})
	if err != nil {
		t.Fatal(err)
	}
	_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
	commitForTest(t, oc)
	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
	oc.ReplaceFailSafeForTest(armedFailSafe(idx))
	oc.ClearPendingState()

	csr := func(forUpdate bool, want datatype.FabricIndex) []byte {
		t.Helper()
		pub := issueCSRPendingPubKey(fabCtx, t, oc, forUpdate)
		if got, ok := ks.pendingTarget(); !ok || got != want {
			t.Fatalf("CSRRequest(IsForUpdateNOC=%v): pending key for %d (pending %v), want %d", forUpdate, got, ok, want)
		}
		return pub
	}
	update := csr(true, idx)
	add := csr(false, datatype.NoFabric)
	if bytes.Equal(add, update) {
		t.Fatal("a CSRRequest for AddNOC answered over the pair drawn for UpdateNOC")
	}
	if again := csr(false, datatype.NoFabric); !bytes.Equal(again, add) {
		t.Fatal("a repeated CSRRequest for the same target drew another pair")
	}
	back := csr(true, idx)
	if bytes.Equal(back, add) || bytes.Equal(back, update) {
		t.Fatal("a CSRRequest back to UpdateNOC answered over an earlier pair")
	}
	nocRaw := buildCoreSignedCertForPubKey(t, back, false, rootPriv, testDefaultFabricID, testDefaultNodeID)
	if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("UpdateNOC over the last pair = %+v, %v", resp, err)
	}
	if !signsWith(t, ks.Signer(idx), back) {
		t.Fatal("the fabric does not sign with the pair of the last CSRRequest")
	}
}

// refusingKeystore is a host keystore whose Commit fails while refuse is
// set.
type refusingKeystore struct {
	*opaqueKeystore
	refuse bool
}

var errKeystoreDown = errors.New("keystore: the secure element is gone")

func (k *refusingKeystore) Commit(ctx context.Context, fabric datatype.FabricIndex) error {
	if k.refuse {
		return errKeystoreDown
	}
	return k.opaqueKeystore.Commit(ctx, fabric)
}

// TestOpcredsKeystore_CommitRefusedDeletesTheFabric: a keystore that
// refuses to commit the key after the store committed the row leaves no
// fabric — not after AddNOC, not after UpdateNOC — and the commit fails, as
// connectedhomeip deletes the fabric when the commit of its pending data
// fails, on an update as well (FabricTable.cpp:2064-2071 at 043d5633). A
// restart finds no fabric either.
func TestOpcredsKeystore_CommitRefusedDeletesTheFabric(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		for _, update := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				st := open(t)
				ks := &refusingKeystore{opaqueKeystore: &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}}
				oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks})
				if err != nil {
					t.Fatal(err)
				}
				removed := 0
				oc.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { removed++ })
				// The fabric leaves before its row goes, as RemoveFabric's
				// does: the hook still finds the row.
				left, rowWhileLeaving := 0, false
				oc.OnFabricLeaving(func(ctx context.Context, f datatype.FabricIndex) {
					left++
					_, err := st.GetFabric(ctx, f)
					rowWhileLeaving = err == nil
				})
				_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
				if update {
					commitForTest(t, oc)
					fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
					nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)
					if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
						t.Fatalf("UpdateNOC = %+v, %v", resp, err)
					}
				}
				ks.refuse = true
				var commitErr error
				oc.CommitFailSafe(ctx, func(commit func(context.Context) error) { commitErr = commit(ctx) })
				if commitErr == nil {
					t.Fatal("the commit answered success although the keystore refused the key")
				}
				if _, err := st.GetFabric(ctx, idx); !errors.Is(err, mstore.ErrFabricNotFound) {
					t.Fatalf("the fabric whose key was refused survived (err=%v)", err)
				}
				if ks.Has(ctx, idx) || ks.HasPending(context.Background()) {
					t.Fatal("the keystore still holds a key of the deleted fabric")
				}
				if removed != 1 {
					t.Fatalf("the removal fan-out ran %d times, want 1", removed)
				}
				if left != 1 || !rowWhileLeaving {
					t.Fatalf("the leaving hook ran %d times (row present: %v), want once before the row went", left, rowWhileLeaving)
				}
				restartOpcreds(t, st)
				if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
					t.Fatalf("%d fabric(s) after the restart, want none", len(fabrics))
				}
			})
		}
	}
}

// TestOpcredsKeystore_DefaultKeystoreFailsClosedOnAKeylessRow: a committed
// row whose stored key is empty (a host keystore's), short or zero loads
// no key into the default keystore — the start goes on — and its signer
// never signs: no panic, no zero key.
func TestOpcredsKeystore_DefaultKeystoreFailsClosedOnAKeylessRow(t *testing.T) {
	t.Parallel()
	for name, open := range restartStores {
		for kind, key := range map[string][]byte{"empty": {}, "nil": nil, "short": bytes.Repeat([]byte{7}, 31), "zero": make([]byte, 32)} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				st := open(t)
				idx, err := st.AddFabric(ctx, mstore.FabricRecord{FabricID: 0xFAB, NodeID: 0x1234, RootPublicKey: bytes.Repeat([]byte{4}, 65)})
				if err != nil {
					t.Fatal(err)
				}
				if err := st.UpsertIdentity(ctx, mstore.IdentityRecord{FabricIndex: idx, NOC: []byte{1}, PrivateKey: key, IPK: make([]byte, 16)}); err != nil {
					t.Fatal(err)
				}
				oc := restartOpcreds(t, st)
				ks := oc.Keystore()
				if ks.Has(ctx, idx) {
					t.Fatal("the default keystore has a key for a row without a usable one")
				}
				s := ks.Signer(idx)
				if s.Public() != nil {
					t.Fatalf("the signer's public key = %v, want none", s.Public())
				}
				if _, err := s.Sign(rand.Reader, make([]byte, 32), crypto.SHA256); !errors.Is(err, contract.ErrKeystoreFabric) {
					t.Fatalf("the signer of a keyless row = %v, want ErrKeystoreFabric", err)
				}
			})
		}
	}
}

// sealedSQLite is a SQLite store under a sealer, as a host opens it with
// store.NewSealed.
func sealedSQLite(t *testing.T) restartStore {
	t.Helper()
	db, err := mstore.OpenSQLite(filepath.Join(t.TempDir(), "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := mstore.Apply(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	sealer, err := mstore.NewAESGCMSealer(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	st, err := mstore.NewSealed(context.Background(), db, sealer)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestOpcredsKeystore_HostKeystoreUpdateRollbackOnASealedStore: with a host
// keystore the identity's key is empty, and under a sealer the fail-safe's
// end after an UpdateNOC rolls the row back — it does not stay pending —
// and the node starts again afterwards.
func TestOpcredsKeystore_HostKeystoreUpdateRollbackOnASealedStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := sealedSQLite(t)
	ks := &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
	cfg := core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks}
	oc, err := core.NewOperationalCredentials(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
	commitForTest(t, oc)
	oldNOC := nocPublicKey(ctx, t, st, idx)
	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
	nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)
	if resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw}); err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("UpdateNOC = %+v, %v", resp, err)
	}
	oc.OnFailSafeExpiry(ctx, idx)
	f, err := st.GetFabric(ctx, idx)
	if err != nil || f.Pending != mstore.FabricCommitted {
		t.Fatalf("after the fail-safe's end the row is %+v, %v; want it committed again", f, err)
	}
	if !bytes.Equal(nocPublicKey(ctx, t, st, idx), oldNOC) || !signsWith(t, ks.Signer(idx), oldNOC) {
		t.Fatal("the rollback did not bring the replaced NOC and key back")
	}
	if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: core.FixedFailSafe(0, false), Keystore: ks}); err != nil {
		t.Fatalf("the node does not start after the rollback: %v", err)
	}
}

// stuckStore is a store whose CommitFabric and RollbackFabric fail for
// one fabric: a row an earlier fail-safe's end could not roll back.
type stuckStore struct {
	restartStore
	stuck datatype.FabricIndex
}

func (s *stuckStore) CommitFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	if fabricIndex == s.stuck {
		return errCrashed
	}
	return s.restartStore.CommitFabric(ctx, fabricIndex)
}

func (s *stuckStore) RollbackFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (mstore.FabricPending, error) {
	if fabricIndex == s.stuck {
		return mstore.FabricCommitted, errCrashed
	}
	return s.restartStore.RollbackFabric(ctx, fabricIndex)
}

// TestOpcredsKeystore_KeyCommittedWithItsRow: when CommissioningComplete
// commits the fail-safe's row and then fails on a second row (the
// accessing fabric's, left pending by an earlier end), the first row's key
// is committed with it — it does not stay pending, and the fail-safe's end
// that follows does not take it away.
func TestOpcredsKeystore_KeyCommittedWithItsRow(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string]func() contract.OperationalKeystore{
		"default": func() contract.OperationalKeystore { return nil },
		"host": func() contract.OperationalKeystore {
			return &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := &stuckStore{restartStore: memstore.New()}
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: keys()})
			if err != nil {
				t.Fatal(err)
			}
			_, _, first := commissionTestFabric(ctx, t, oc)
			commitForTest(t, oc)
			// The first fabric's row is left pending and cannot move.
			id, err := st.GetIdentity(ctx, first)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.UpdateFabricCredentials(ctx, first, mstore.FabricCredentials{NOC: id.NOC, PrivateKey: id.PrivateKey, NodeID: testDefaultNodeID}); err != nil {
				t.Fatal(err)
			}
			st.stuck = first

			oc.ReplaceFailSafeForTest(armedFailSafe(first))
			_, _, second := commissionTestFabric(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: first, FabricFiltered: true}), t, oc)
			ks := oc.Keystore()
			pub := nocPublicKey(ctx, t, st, second)
			var commitErr error
			accessing := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: first, FabricFiltered: true})
			oc.CommitFailSafe(accessing, func(commit func(context.Context) error) { commitErr = commit(accessing) })
			if commitErr == nil {
				t.Fatal("the commit answered success although the second row did not commit")
			}
			if f, _ := st.GetFabric(ctx, second); f.Pending != mstore.FabricCommitted {
				t.Fatalf("the fail-safe's row is %v, want committed", f.Pending)
			}
			if ks.HasPending(context.Background()) {
				t.Fatal("the committed row's key is still pending")
			}
			oc.OnFailSafeExpiry(ctx, second)
			if !signsWith(t, ks.Signer(second), pub) {
				t.Fatal("the fail-safe's end took the committed row's key away")
			}
		})
	}
}

// TestOpcredsKeystore_NoCommitWithoutAKey: a keystore that holds no key
// for the fail-safe's fabric fails CommissioningComplete before the store
// commits the row (FabricTable.cpp:1905-1912 at 043d5633): the row stays
// pending for the fail-safe's end.
func TestOpcredsKeystore_NoCommitWithoutAKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := memstore.New()
	ks := &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks})
	if err != nil {
		t.Fatal(err)
	}
	_, _, idx := commissionTestFabric(ctx, t, oc)
	ks.RevertPending(ctx) // the keystore lost the key
	var commitErr error
	oc.CommitFailSafe(ctx, func(commit func(context.Context) error) { commitErr = commit(ctx) })
	if !errors.Is(commitErr, contract.ErrKeystoreFabric) {
		t.Fatalf("the commit without a key = %v, want ErrKeystoreFabric", commitErr)
	}
	if f, err := st.GetFabric(ctx, idx); err != nil || f.Pending != mstore.FabricPendingAdd {
		t.Fatalf("the row after the refused commit = %+v, %v; want it still pending", f, err)
	}
}

// activateFailingKeystore is a host keystore whose Activate fails with err.
type activateFailingKeystore struct {
	*opaqueKeystore
	err error
}

func (k *activateFailingKeystore) Activate(context.Context, datatype.FabricIndex, []byte) error {
	return k.err
}

// TestOpcredsKeystore_ActivateErrorsMapAsChip: a keystore's Activate error
// answers AddNOC with the NOCResponse status connectedhomeip's
// ConvertToNOCResponseStatus gives it
// (OperationalCredentialsCluster.cpp:133-177 at 043d5633), and the row the
// command wrote goes.
func TestOpcredsKeystore_ActivateErrorsMapAsChip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want opcredsdef.NodeOperationalCertStatusEnum
	}{
		{contract.ErrKeystorePublicKey, opcredsdef.NodeOperationalCertStatusInvalidPublicKey},
		{contract.ErrKeystoreState, opcredsdef.NodeOperationalCertStatusMissingCsr},
		{contract.ErrKeystoreFabric, opcredsdef.NodeOperationalCertStatusInvalidFabricIndex},
		{errKeystoreDown, opcredsdef.NodeOperationalCertStatusInvalidNoc},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := memstore.New()
			ks := &activateFailingKeystore{opaqueKeystore: &opaqueKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}, err: tc.err}
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0), Keystore: ks})
			if err != nil {
				t.Fatal(err)
			}
			pctx := overPASE(ctx)
			resp, err := oc.MatterInvoke(pctx, 0x06, prepareAddNOC(pctx, t, oc))
			if err != nil {
				t.Fatal(err)
			}
			if got := nocAnswer(resp).StatusCode; got != tc.want {
				t.Fatalf("AddNOC with Activate failing %v = %d, want %d", tc.err, got, tc.want)
			}
			if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
				t.Fatalf("%d fabric row(s) after the refused activation, want none", len(fabrics))
			}
		})
	}
}
