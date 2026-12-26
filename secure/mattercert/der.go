// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"bytes"
	"encoding/asn1"
	"fmt"
	"math"
	"math/big"
	"slices"
	"time"

	dertree "thingfabric.dev/go-fabric/internal/der"
)

// MaxOperationalCertDERBytes caps a Matter operational certificate in its
// X.509 DER form — §6.1.3; matter.js MAX_DER_CERTIFICATE_SIZE
// (packages/protocol/src/certificate/kinds/common.ts:13 at 2fc8945be),
// checked before a DER certificate is parsed
// (Certificate.ts:650-655 parseAsn1Certificate).
const MaxOperationalCertDERBytes = 600

// DecodeDER parses an X.509 DER operational certificate (RCAC, ICAC or
// NOC, as a PKI outside Matter issues them) into the [Certificate] its
// Matter TLV form carries — Rcac/Icac/Noc.fromAsn1 (Certificate.ts:645-815
// parseAsn1Certificate at 2fc8945be): the DER is refused over 600 bytes
// before parsing (:650-655), the signature algorithm must be the same
// inside and outside the TBSCertificate (RFC 5280 §4.1.1.2, :695-698), the
// DN attributes come back in their arrival order with the Matter ids
// parsed from their hex strings (parseSubjectOrIssuer :302-382,
// parseMatterRdnHex :242-249; see derMatterAttribute), a recognised
// extension (basicConstraints, keyUsage, extendedKeyUsage,
// subjectKeyIdentifier, authorityKeyIdentifier) without its value OCTET
// STRING is refused (:488-490) and an extension of any other OID is not
// read (:484-485) — whatever its value holds. The TBSCertificate bytes are
// kept on Certificate.TBSDER, which [TBSToDER] then returns unchanged
// (asUnsignedDer, Certificate.ts:187-194), and Certificate.Raw is the TLV
// form ([Encode]).
func DecodeDER(der []byte) (*Certificate, error) {
	if len(der) > MaxOperationalCertDERBytes {
		return nil, fmt.Errorf("%w: the DER certificate has %d bytes, more than %d are not taken", ErrMalformed, len(der), MaxOperationalCertDERBytes)
	}
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(der, &outer)
	if err != nil || len(rest) != 0 || !outer.IsCompound || outer.Tag != asn1.TagSequence {
		return nil, fmt.Errorf("%w: not a DER certificate", ErrMalformed)
	}
	parts, err := derChildren(outer.Bytes)
	if err != nil || len(parts) != 3 {
		return nil, fmt.Errorf("%w: expected 3 root elements, got %d", ErrMalformed, len(parts))
	}
	tbsNode, outerAlg, sigNode := parts[0], parts[1], parts[2]
	c := &Certificate{TBSDER: append([]byte(nil), tbsNode.FullBytes...)}

	fields, err := derChildren(tbsNode.Bytes)
	if err != nil || len(fields) < 7 {
		return nil, fmt.Errorf("%w: invalid TBSCertificate structure", ErrMalformed)
	}
	idx := 0
	if fields[idx].Class == asn1.ClassContextSpecific && fields[idx].Tag == 0 {
		if err := derVersion(fields[idx]); err != nil {
			return nil, err
		}
		idx++
	}
	c.SerialNumber = append([]byte(nil), fields[idx].Bytes...)
	idx++
	innerAlg := fields[idx]
	idx++
	if !bytes.Equal(innerAlg.FullBytes, outerAlg.FullBytes) {
		return nil, fmt.Errorf("%w: the certificate names two signature algorithms, one outside its TBSCertificate and another one in it", ErrMalformed)
	}
	algOID, err := derFirstOID(innerAlg)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid signature algorithm structure", ErrMalformed)
	}
	if !algOID.Equal(oidEcdsaWithSHA256) {
		return nil, fmt.Errorf("%w: signature algorithm %v", ErrUnsupportedAlgorithm, algOID)
	}
	c.SignatureAlgorithm = SigAlgoECDSAWithSHA256
	if c.Issuer, err = derDN(fields[idx]); err != nil {
		return nil, fmt.Errorf("issuer: %w", err)
	}
	idx++
	validity, err := derChildren(fields[idx].Bytes)
	if err != nil || len(validity) != 2 {
		return nil, fmt.Errorf("%w: invalid validity structure", ErrMalformed)
	}
	if c.NotBefore, err = derDate(validity[0]); err != nil {
		return nil, err
	}
	if c.NotAfter, err = derDate(validity[1]); err != nil {
		return nil, err
	}
	idx++
	if c.Subject, err = derDN(fields[idx]); err != nil {
		return nil, fmt.Errorf("subject: %w", err)
	}
	idx++
	if c.PublicKey, err = derP256Key(fields[idx]); err != nil {
		return nil, err
	}
	c.PublicKeyAlgorithm, c.EllipticCurveID = PubKeyAlgoEC, CurvePrime256v1
	idx++
	if idx >= len(fields) || fields[idx].Class != asn1.ClassContextSpecific || fields[idx].Tag != 3 {
		return nil, fmt.Errorf("%w: a mandatory extension is missing: the certificate has none", ErrMalformed)
	}
	if c.Extensions, err = derExtensions(fields[idx]); err != nil {
		return nil, err
	}
	if c.Signature, err = derECDSASignature(sigNode); err != nil {
		return nil, err
	}
	if err := validateMandatory(c); err != nil {
		return nil, err
	}
	if c.Raw, err = Encode(c); err != nil {
		return nil, err
	}
	return c, nil
}

// derVersion checks the TBSCertificate's version [0]: its first element an
// INTEGER with content; the value itself is not refused. Mirrors matter.js
// packages/protocol/src/certificate/kinds/Certificate.ts:676-684 and
// derUnsignedInteger (:399-406) at 2fc8945be.
func derVersion(field asn1.RawValue) error {
	version, err := derChildren(field.Bytes)
	if err != nil || len(version) == 0 || version[0].Class != asn1.ClassUniversal || version[0].Tag != asn1.TagInteger || version[0].IsCompound {
		return fmt.Errorf("%w: invalid certificate version structure", ErrMalformed)
	}
	if len(version[0].Bytes) == 0 {
		return fmt.Errorf("%w: certificate version is an INTEGER without content", ErrMalformed)
	}
	return nil
}

// EncodeDER is c as a signed X.509 DER certificate — asSignedDer
// (Certificate.ts:174-182 at 2fc8945be): the TBSCertificate rebuilt from
// the fields ([TBSToDER] without a kept TBSDER, the TLV serial verbatim,
// BD-Matter-CertSerialIsDERIntegerContent), the ecdsa-with-SHA256
// algorithm and the signature as a DER ECDSA-Sig-Value; refused over 600
// bytes.
func EncodeDER(c *Certificate) ([]byte, error) {
	tbs, err := buildTBS(c, c.SerialNumber)
	if err != nil {
		return nil, err
	}
	tbsDER, err := asn1.Marshal(tbs)
	if err != nil {
		return nil, fmt.Errorf("matter cert: TBS asn1.Marshal: %w", err)
	}
	if len(c.Signature) != 64 {
		return nil, fmt.Errorf("%w: signature length=%d (want 64)", ErrMalformed, len(c.Signature))
	}
	sig, err := asn1.Marshal(ecdsaSignature{R: new(big.Int).SetBytes(c.Signature[:32]), S: new(big.Int).SetBytes(c.Signature[32:])})
	if err != nil {
		return nil, fmt.Errorf("matter cert: signature asn1.Marshal: %w", err)
	}
	out, err := asn1.Marshal(signedCertificate{
		TBS:                asn1.RawValue{FullBytes: tbsDER},
		SignatureAlgorithm: algorithmIdentifier{Algorithm: oidEcdsaWithSHA256},
		Signature:          asn1.BitString{Bytes: sig, BitLength: len(sig) * 8},
	})
	if err != nil {
		return nil, fmt.Errorf("matter cert: certificate asn1.Marshal: %w", err)
	}
	if len(out) > MaxOperationalCertDERBytes {
		return nil, fmt.Errorf("%w: the DER certificate has %d bytes, more than %d are not taken", ErrMalformed, len(out), MaxOperationalCertDERBytes)
	}
	return out, nil
}

type signedCertificate struct {
	TBS                asn1.RawValue
	SignatureAlgorithm algorithmIdentifier
	Signature          asn1.BitString
}

type ecdsaSignature struct{ R, S *big.Int }

// derChildren splits a constructed value's content into its elements.
func derChildren(content []byte) ([]asn1.RawValue, error) {
	var out []asn1.RawValue
	for rest := content; len(rest) > 0; {
		var v asn1.RawValue
		var err error
		if rest, err = asn1.Unmarshal(rest, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// derFirstOID is the OBJECT IDENTIFIER that opens an AlgorithmIdentifier.
func derFirstOID(alg asn1.RawValue) (asn1.ObjectIdentifier, error) {
	parts, err := derChildren(alg.Bytes)
	if err != nil || len(parts) == 0 || parts[0].Tag != asn1.TagOID {
		return nil, fmt.Errorf("%w: no algorithm OID", ErrMalformed)
	}
	var oid asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(parts[0].FullBytes, &oid); err != nil {
		return nil, fmt.Errorf("%w: algorithm OID: %w", ErrMalformed, err)
	}
	return oid, nil
}

// standardDNTag is the DN TLV tag of a standard X.520 attribute OID with
// the ASN.1 string tag its value carries — the inverse of
// [standardDNAttribute].
func standardDNTag(oid asn1.ObjectIdentifier, asn1Tag int) (DNTag, bool) {
	if oid.Equal(oidDomainComponent) {
		return dnStandardLast, true
	}
	if len(oid) != 4 || oid[0] != 2 || oid[1] != 5 || oid[2] != 4 {
		return 0, false
	}
	for i, n := range x520AttributeTypes {
		if oid[3] != n {
			continue
		}
		tag := dnStandardFirst + DNTag(i)
		if asn1Tag == asn1.TagPrintableString {
			return tag + (dnPrintableFirst - dnStandardFirst), true
		}
		return tag, true
	}
	return 0, false
}

// derDate reads a UTCTime or GeneralizedTime as Matter epoch seconds —
// parseDate (Certificate.ts:601-617 at 2fc8945be): a time in a form RFC 5280
// §4.1.2.5 does not allow is an error ([dertree.Time]), and the
// non-well-defined date 99991231235959Z is 0.
func derDate(v asn1.RawValue) (uint64, error) {
	node, err := dertree.Decoder{}.Decode(v.FullBytes)
	if err != nil {
		return 0, fmt.Errorf("%w: unsupported date: %w", ErrMalformed, err)
	}
	t, err := dertree.Time(&node)
	if err != nil {
		return 0, fmt.Errorf("%w: unsupported date: %w", ErrMalformed, err)
	}
	if t.Equal(time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)) {
		return 0, nil
	}
	secs := t.Unix() - matterEpochUTCSeconds
	if secs < 0 {
		return 0, fmt.Errorf("%w: date %v before the Matter epoch", ErrMalformed, t)
	}
	// The TLV form carries notBefore/notAfter as TlvUInt32
	// (operational.ts:138-139 at 2fc8945be).
	if secs > math.MaxUint32 {
		return 0, fmt.Errorf("%w: date %v exceeds 32 bits of Matter epoch seconds", ErrMalformed, t)
	}
	return uint64(secs), nil
}

// derP256Key reads a SubjectPublicKeyInfo of an id-ecPublicKey on
// prime256v1 into the 65-byte uncompressed point (Certificate.ts:720-762
// at 2fc8945be).
func derP256Key(spki asn1.RawValue) ([]byte, error) {
	parts, err := derChildren(spki.Bytes)
	if err != nil || len(parts) != 2 {
		return nil, fmt.Errorf("%w: invalid public key structure", ErrMalformed)
	}
	alg, err := derChildren(parts[0].Bytes)
	if err != nil || len(alg) != 2 || alg[0].Tag != asn1.TagOID || alg[1].Tag != asn1.TagOID {
		return nil, fmt.Errorf("%w: invalid public key algorithm structure", ErrMalformed)
	}
	var keyOID, curveOID asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(alg[0].FullBytes, &keyOID); err != nil {
		return nil, fmt.Errorf("%w: public key algorithm: %w", ErrMalformed, err)
	}
	if _, err := asn1.Unmarshal(alg[1].FullBytes, &curveOID); err != nil {
		return nil, fmt.Errorf("%w: public key curve: %w", ErrMalformed, err)
	}
	if !keyOID.Equal(oidEcPublicKey) || !curveOID.Equal(oidPrime256v1) {
		return nil, fmt.Errorf("%w: public key %v on %v", ErrUnsupportedAlgorithm, keyOID, curveOID)
	}
	var key asn1.BitString
	if _, err := asn1.Unmarshal(parts[1].FullBytes, &key); err != nil || key.BitLength%8 != 0 {
		return nil, fmt.Errorf("%w: the public key's BIT STRING has unused bits", ErrMalformed)
	}
	return append([]byte(nil), key.Bytes...), nil
}

// derECDSASignature reads the certificate's signature BIT STRING, a DER
// ECDSA-Sig-Value, as the 64-byte r‖s the TLV carries.
//
// Mirrors matter.js EcdsaSignature (EcdsaSignature.ts:28-29 at 2fc8945be):
// r and s each through DerCodec.decodeBigUint(…, 32) (DerCodec.ts:323-353),
// which takes the INTEGER's content bytes as they are — 32 of them, 33 with
// a leading zero, fewer padded to 32 — and refuses anything wider ("Encoded
// integer contains too many bytes"). The certificate arrives before it is
// trusted, so a wide value is ErrMalformed, never a panic.
func derECDSASignature(v asn1.RawValue) ([]byte, error) {
	var bits asn1.BitString
	if _, err := asn1.Unmarshal(v.FullBytes, &bits); err != nil {
		return nil, fmt.Errorf("%w: signature: %w", ErrMalformed, err)
	}
	var sig struct{ R, S asn1.RawValue }
	if _, err := asn1.Unmarshal(bits.Bytes, &sig); err != nil {
		return nil, fmt.Errorf("%w: signature is not an ECDSA-Sig-Value: %w", ErrMalformed, err)
	}
	r, err := derSignatureInteger(sig.R, "r")
	if err != nil {
		return nil, err
	}
	s, err := derSignatureInteger(sig.S, "s")
	if err != nil {
		return nil, err
	}
	return slices.Concat(r, s), nil
}

// derSignatureInteger is DerCodec.decodeBigUint(value, 32) (DerCodec.ts:
// 323-353 at 2fc8945be) for one ECDSA-Sig-Value component.
func derSignatureInteger(v asn1.RawValue, name string) ([]byte, error) {
	if v.Class != asn1.ClassUniversal || v.Tag != asn1.TagInteger || v.IsCompound {
		return nil, fmt.Errorf("%w: signature is not an ECDSA-Sig-Value: %s is not an INTEGER", ErrMalformed, name)
	}
	b := v.Bytes
	switch {
	case len(b) == 33 && b[0] == 0:
		b = b[1:]
	case len(b) > 32:
		return nil, fmt.Errorf("%w: signature %s is longer than 32 bytes", ErrMalformed, name)
	}
	return append(make([]byte, 32-len(b), 32), b...), nil
}
