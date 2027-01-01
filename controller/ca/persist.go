// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package ca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// FabricRecord is what a controller keeps of the one fabric it owns, beside
// the CA that roots it: enough to rebuild the same operational identity on
// the next start, so every node it commissioned still trusts it.
//
// It is matter.js Fabric.Config (packages/protocol/src/fabric/Fabric.ts:732-751
// at 2fc8945be), which FabricManager persists as a list under "fabrics" with
// "nextFabricIndex" beside it (packages/protocol/src/fabric/FabricManager.ts:85-91),
// narrowed to one fabric per store. Kept: fabricIndex, fabricId, rootNodeId
// (which is the controller's nodeId on its own fabric), rootVendorId,
// identityProtectionKey, label, keyPair and operationalCert, and the derived
// rootPublicKey as a consistency check against the CA. Dropped: rootCert and
// intermediateCACert (the CA's [Stored] holds them), vidVerificationStatement
// and vvsc (no VID verification on the controller side), globalId and
// operationalIdentityProtectionKey (derived again on load), and
// nextFabricIndex (no fabric list).
type FabricRecord struct {
	FabricID     datatype.FabricID `json:"fabricId"`
	RootNodeID   datatype.NodeID   `json:"rootNodeId"`
	RootVendorID datatype.VendorID `json:"rootVendorId"`
	// IPK is the 16-byte epoch identity protection key.
	IPK         []byte               `json:"identityProtectionKey"`
	FabricIndex datatype.FabricIndex `json:"fabricIndex"`
	Label       string               `json:"label"`
	// KeyPair is the controller's operational key; NOC its operational
	// certificate. Both nil makes the loader mint a new NOC from the CA.
	KeyPair *KeyPair `json:"keyPair,omitempty"`
	NOC     []byte   `json:"operationalCert,omitempty"`
	// KeyRef names the operational key when it is a signer
	// (commissioner.FabricConfig.OperationalSigner); KeyPair then holds
	// the public key only. Not in matter.js's Fabric.Config.
	KeyRef string `json:"keyRef,omitempty"`
	// RootPublicKey is the RCAC public key the record was made under.
	RootPublicKey []byte `json:"rootPublicKey,omitempty"`
}

// FabricStore keeps a [FabricRecord].
type FabricStore interface {
	// LoadFabric returns what is stored; ok is false when nothing is.
	LoadFabric(ctx context.Context) (r FabricRecord, ok bool, err error)
	// SaveFabric replaces what is stored.
	SaveFabric(ctx context.Context, r FabricRecord) error
}

// LoadFabric implements [FabricStore].
func (m *MemoryStore) LoadFabric(context.Context) (FabricRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fabric == nil {
		return FabricRecord{}, false, nil
	}
	return m.fabric.clone(), true, nil
}

// SaveFabric implements [FabricStore].
func (m *MemoryStore) SaveFabric(_ context.Context, r FabricRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := r.clone()
	m.fabric = &c
	return nil
}

func (r FabricRecord) clone() FabricRecord {
	r.IPK = append([]byte(nil), r.IPK...)
	r.NOC = append([]byte(nil), r.NOC...)
	r.RootPublicKey = append([]byte(nil), r.RootPublicKey...)
	if r.KeyPair != nil {
		kp := r.KeyPair.clone()
		r.KeyPair = &kp
	}
	return r
}

// Settings is a string key-value store — store.Settings' GetSetting and
// SetSetting, the table the node keeps its own settings in. Both of
// SettingStore's keys are [store.SecretSetting]s: the CA record holds the
// root (and ICAC) key, the fabric record the IPK and the operational key.
type Settings interface {
	GetSetting(ctx context.Context, key store.SettingKey) (string, bool, error)
	SetSetting(ctx context.Context, key store.SettingKey, value string) error
}

// SettingStore is a [Store] and a [FabricStore] under keys of a [Settings]
// store: the CA as JSON under Key, the fabric record under Key+".fabric".
// The JSON field names are matter.js's (CertificateAuthority.Configuration,
// CertificateAuthority.ts:448-474; Fabric.Config, Fabric.ts:732-751), byte
// strings in base64.
type SettingStore struct {
	Settings Settings
	// Key is the settings key of the CA; "" is "controller.ca". Both
	// records are secrets ([store.SecretSetting]). A release before kept
	// the records of a Key of its own in clear under a sealer; a sealed
	// store reads those rows as [store.ErrUnseal], and the host that chose
	// the Key reads both keys once through [store.AdoptSecretSetting]
	// before [New] — the module's upgrade step knows only the default
	// names.
	Key string
}

// DefaultSettingKey is the key a [SettingStore] with no Key uses.
const DefaultSettingKey store.SecretSetting = "controller.ca"

// key is the settings key the CA record is kept under: Key, or
// [DefaultSettingKey].
func (s SettingStore) key() store.SecretSetting {
	if s.Key == "" {
		return DefaultSettingKey
	}
	return store.SecretSetting(s.Key)
}

// FabricKey is the settings key the fabric record is kept under.
func (s SettingStore) FabricKey() store.SecretSetting { return s.key() + ".fabric" }

// storedJSON is [Stored] with matter.js's field names
// (CertificateAuthority.ts:448-474).
type storedJSON struct {
	RootCertID        uint64   `json:"rootCertId"`
	RootKeyIdentifier []byte   `json:"rootKeyIdentifier"`
	RootCertBytes     []byte   `json:"rootCertBytes"`
	NextCertificateID uint64   `json:"nextCertificateId"`
	RootKeyPair       *KeyPair `json:"rootKeyPair,omitempty"`
	ICACCertID        *uint64  `json:"icacCertId,omitempty"`
	ICACKeyPair       *KeyPair `json:"icacKeyPair,omitempty"`
	ICACKeyIdentifier []byte   `json:"icacKeyIdentifier,omitempty"`
	ICACCertBytes     []byte   `json:"icacCertBytes,omitempty"`
	// RootKeyRef and ICACKeyRef name keys kept by a signer
	// (Stored.RootKeyRef, StoredICAC.KeyRef); not in matter.js's
	// Configuration.
	RootKeyRef string `json:"rootKeyRef,omitempty"`
	ICACKeyRef string `json:"icacKeyRef,omitempty"`
	// Restored is [Stored].Restored; not in matter.js's Configuration.
	Restored uint64 `json:"restored,omitempty"`
}

// MarshalJSON gives [KeyPair] matter.js BinaryKeyPair's field names; a
// key pair whose private key a signer keeps has no privateKey.
func (k KeyPair) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		PublicKey  []byte `json:"publicKey"`
		PrivateKey []byte `json:"privateKey,omitempty"`
	}{k.PublicKey, k.PrivateKey})
}

// UnmarshalJSON is the inverse of [KeyPair.MarshalJSON].
func (k *KeyPair) UnmarshalJSON(b []byte) error {
	var v struct {
		PublicKey  []byte `json:"publicKey"`
		PrivateKey []byte `json:"privateKey"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	k.PublicKey, k.PrivateKey = v.PublicKey, v.PrivateKey
	return nil
}

func (s SettingStore) load(ctx context.Context, key store.SecretSetting, into any) (bool, error) {
	if s.Settings == nil {
		return false, errors.New("ca: SettingStore without Settings")
	}
	v, ok, err := s.Settings.GetSetting(ctx, key)
	if err != nil || !ok {
		return false, err
	}
	if err := json.Unmarshal([]byte(v), into); err != nil {
		// A record that does not parse is refused, never replaced.
		return false, fmt.Errorf("%w: setting %q: %w", ErrConfig, key, err)
	}
	return true, nil
}

func (s SettingStore) save(ctx context.Context, key store.SecretSetting, v any) error {
	if s.Settings == nil {
		return errors.New("ca: SettingStore without Settings")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Settings.SetSetting(ctx, key, string(b))
}

// Load implements [Store].
func (s SettingStore) Load(ctx context.Context) (Stored, bool, error) {
	var j storedJSON
	ok, err := s.load(ctx, s.key(), &j)
	if err != nil || !ok {
		return Stored{}, false, err
	}
	st := Stored{
		RootCertID:        j.RootCertID,
		RootKeyIdentifier: j.RootKeyIdentifier,
		RootCertBytes:     j.RootCertBytes,
		NextCertificateID: j.NextCertificateID,
		RootKeyPair:       j.RootKeyPair,
		RootKeyRef:        j.RootKeyRef,
		Restored:          j.Restored,
	}
	if err := s.passRestore(ctx, &st); err != nil {
		return Stored{}, false, err
	}
	anyICAC := j.ICACCertID != nil || j.ICACKeyPair != nil || len(j.ICACKeyIdentifier) > 0 || len(j.ICACCertBytes) > 0 || j.ICACKeyRef != ""
	switch {
	case j.ICACCertID != nil && j.ICACKeyPair != nil:
		st.ICAC = &StoredICAC{CertID: *j.ICACCertID, KeyPair: *j.ICACKeyPair, KeyIdentifier: j.ICACKeyIdentifier, CertBytes: j.ICACCertBytes, KeyRef: j.ICACKeyRef}
	case anyICAC:
		// Some ICAC fields without the id or the key pair: not a CA
		// without an ICAC, whose next save would drop the fields still
		// there.
		return Stored{}, false, fmt.Errorf("%w: the stored ICAC is incomplete: icacCertId or icacKeyPair is missing", ErrConfig)
	}
	return st, true, nil
}

// passRestore raises the certificate counter of a record that came back with a
// snapshot past the certificates issued since it was made, once for each restore: a
// serial number issued then is not issued again. What it raised is saved with the
// next certificate, and until then read the same again.
func (s SettingStore) passRestore(ctx context.Context, st *Stored) error {
	v, ok, err := s.Settings.GetSetting(ctx, store.SettingRestored)
	if err != nil || !ok {
		return err
	}
	restored, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: setting %q: %w", ErrConfig, store.SettingRestored, err)
	}
	if restored != st.Restored {
		st.NextCertificateID += restored
		st.Restored = restored
	}
	return nil
}

// Save implements [Store].
func (s SettingStore) Save(ctx context.Context, st Stored) error {
	j := storedJSON{
		RootCertID:        st.RootCertID,
		RootKeyIdentifier: st.RootKeyIdentifier,
		RootCertBytes:     st.RootCertBytes,
		NextCertificateID: st.NextCertificateID,
		RootKeyPair:       st.RootKeyPair,
		RootKeyRef:        st.RootKeyRef,
		Restored:          st.Restored,
	}
	if st.ICAC != nil {
		id := st.ICAC.CertID
		kp := st.ICAC.KeyPair
		j.ICACCertID, j.ICACKeyPair, j.ICACKeyIdentifier, j.ICACCertBytes = &id, &kp, st.ICAC.KeyIdentifier, st.ICAC.CertBytes
		j.ICACKeyRef = st.ICAC.KeyRef
	}
	return s.save(ctx, s.key(), j)
}

// LoadFabric implements [FabricStore].
func (s SettingStore) LoadFabric(ctx context.Context) (FabricRecord, bool, error) {
	var r FabricRecord
	ok, err := s.load(ctx, s.FabricKey(), &r)
	if err != nil || !ok {
		return FabricRecord{}, false, err
	}
	return r, true, nil
}

// SaveFabric implements [FabricStore].
func (s SettingStore) SaveFabric(ctx context.Context, r FabricRecord) error {
	return s.save(ctx, s.FabricKey(), r)
}
