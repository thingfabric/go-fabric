// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// --tls-sim (TESTING ONLY): TlsCertificateManagement and TlsClientManagement
// on the root (node.Config.TLS) over a software key store, for the TLSCERT
// and TLSCLIENT certification families and for the camera's
// PushAvStreamTransport, which reaches its TLS endpoints through the node.
// connectedhomeip serves both clusters on the root of its all-clusters and
// camera apps (camera-app.matter's endpoint 0 at the harness pin 6170af84);
// its certificate table makes a P-256 key pair per client certificate
// (CertificateTableImpl.cpp PrepareClientCertificate: NewCertificateSigningRequest,
// ECDSA_sign_msg of the nonce) and matches a provisioned certificate's
// public key against it (UpdateClientCertificateEntry: ExtractPubkeyFromX509Cert).
// tlsKeys does the same with crypto/ecdsa. The keys live in the daemon's
// settings (tlsKeysSetting), so a daemon restarted on the same --db still
// holds the key of every certificate its tables (the node's store) list.

// tlsKeysSetting is the settings key the client keys are kept under: a
// secret, so with --seal-key the sealed store seals them (R2-P6-store-2603,
// #50). A release before declared it a plain setting; getSecretSetting
// is its upgrade step.
const tlsKeysSetting store.SecretSetting = "tlssim.keys"

// getSecretSetting reads key, a secret a release before kept in clear: a
// sealed store refuses a SecretSetting whose row is in clear
// (store.ErrUnseal), so such a row is read as the store.Setting it was
// written as and written back as the secret it is — the upgrade step a
// host owes a key that becomes a secret. A sealed row that does not open
// keeps its error.
func getSecretSetting(ctx context.Context, st settings, key store.SecretSetting) (value string, ok bool, err error) {
	value, ok, err = st.GetSetting(ctx, key)
	if !errors.Is(err, store.ErrUnseal) {
		return value, ok, err
	}
	plain, found, cerr := st.GetSetting(ctx, store.Setting(key))
	if cerr != nil || !found {
		return "", false, err
	}
	if err := st.SetSetting(ctx, key, plain); err != nil {
		return "", false, err
	}
	return plain, true, nil
}

// tlsKeys is the CertificatePort of --tls-sim.
type tlsKeys struct {
	mu     sync.Mutex
	keys   map[string]*ecdsa.PrivateKey
	st     settings
	logger *slog.Logger
	now    func() time.Time
	// keptUnread is why the kept key set could not be read whole
	// (attach); while it stands nothing is persisted over it, as the
	// camera keeps a state it cannot read (R2-P6-store-2652,
	// R2-C2-store-2605).
	keptUnread error
}

// newTLSKeys returns the key store; attach binds it to the node's settings
// once the node exists.
func newTLSKeys(logger *slog.Logger) *tlsKeys {
	return &tlsKeys{keys: map[string]*ecdsa.PrivateKey{}, logger: logger, now: time.Now}
}

// tlsConfig is the node's TLS configuration over the key store.
func (k *tlsKeys) tlsConfig() *node.TLSConfig {
	return &node.TLSConfig{CertificatePort: k}
}

// attach loads the persisted keys from st and persists every later change.
// A key set it cannot read, decode or take whole is logged, and kept: the
// keys it did decode serve, and nothing is persisted over the setting
// (keptUnread) — a later write of the in-memory set would drop the private
// key of every certificate the node's TLS tables still list.
func (k *tlsKeys) attach(ctx context.Context, st settings) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.st = st
	v, ok, err := getSecretSetting(ctx, st, tlsKeysSetting)
	if err != nil {
		k.keepUnreadLocked(fmt.Errorf("read %s: %w", tlsKeysSetting, err))
		return
	}
	if !ok {
		return
	}
	var stored map[string]string
	if err := json.Unmarshal([]byte(v), &stored); err != nil {
		k.keepUnreadLocked(fmt.Errorf("decode %s: %w", tlsKeysSetting, err))
		return
	}
	for id, b64 := range stored {
		der, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			k.keepUnreadLocked(fmt.Errorf("decode %s key %s: %w", tlsKeysSetting, id, err))
			continue
		}
		key, err := x509.ParseECPrivateKey(der)
		if err != nil {
			k.keepUnreadLocked(fmt.Errorf("decode %s key %s: %w", tlsKeysSetting, id, err))
			continue
		}
		k.keys[id] = key
	}
}

// keepUnreadLocked records why the kept key set was not taken whole and
// logs it once. Caller holds k.mu.
func (k *tlsKeys) keepUnreadLocked(err error) {
	if k.keptUnread != nil {
		return
	}
	k.keptUnread = err
	k.logger.Warn("tlssim.load", slog.Any("err", err),
		slog.String("hint", "the TLS simulation keeps no key until the setting is repaired or removed and the daemon restarted"))
}

// persistLocked writes the key set — nothing while a kept key set it
// could not read stands (keptUnread); k.mu is held.
func (k *tlsKeys) persistLocked(ctx context.Context) {
	if k.st == nil || k.keptUnread != nil {
		return
	}
	stored := make(map[string]string, len(k.keys))
	for id, key := range k.keys {
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			continue
		}
		stored[id] = base64.StdEncoding.EncodeToString(der)
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return
	}
	if err := k.st.SetSetting(context.WithoutCancel(ctx), tlsKeysSetting, string(data)); err != nil {
		k.logger.Warn("tlssim.persist", slog.Any("err", err))
	}
}

func tlsKeyID(fabricIndex datatype.FabricIndex, ccdid uint16) string {
	return fmt.Sprintf("%d/%d", fabricIndex, ccdid)
}

// GenerateCSR makes (or reuses) ccdid's P-256 key and returns its DER
// PKCS#10 request, signed ecdsa-with-SHA256, and the raw r‖s signature of
// the nonce, as chip's P256Keypair::ECDSA_sign_msg returns it.
func (k *tlsKeys) GenerateCSR(ctx context.Context, fabricIndex datatype.FabricIndex, ccdid uint16, newKey bool, nonce []byte) (csr, nonceSignature []byte, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	id := tlsKeyID(fabricIndex, ccdid)
	key := k.keys[id]
	if key == nil || newKey {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, nil, err
		}
		k.keys[id] = key
		k.persistLocked(ctx)
	}
	csr, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{SignatureAlgorithm: x509.ECDSAWithSHA256}, key)
	if err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return csr, sig, nil
}

// CertificateValid reports a DER X.509 certificate valid at the current
// time (chip's Crypto::IsCertificateValidAtCurrentTime).
func (k *tlsKeys) CertificateValid(_ context.Context, certificate []byte) bool {
	cert, err := x509.ParseCertificate(certificate)
	if err != nil {
		return false
	}
	now := k.now()
	return !now.Before(cert.NotBefore) && !now.After(cert.NotAfter)
}

// ClientKeyMatches reports that the certificate carries ccdid's public key.
func (k *tlsKeys) ClientKeyMatches(_ context.Context, fabricIndex datatype.FabricIndex, ccdid uint16, certificate []byte) bool {
	cert, err := x509.ParseCertificate(certificate)
	if err != nil {
		return false
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return false
	}
	k.mu.Lock()
	key := k.keys[tlsKeyID(fabricIndex, ccdid)]
	k.mu.Unlock()
	return key != nil && key.PublicKey.Equal(pub)
}

// RemoveClientKey drops ccdid's key.
func (k *tlsKeys) RemoveClientKey(ctx context.Context, fabricIndex datatype.FabricIndex, ccdid uint16) {
	k.mu.Lock()
	defer k.mu.Unlock()
	id := tlsKeyID(fabricIndex, ccdid)
	if _, ok := k.keys[id]; ok {
		delete(k.keys, id)
		k.persistLocked(ctx)
	}
}
