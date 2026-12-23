// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"fmt"

	"thingfabric.dev/go-fabric/tlv"
)

// Encode writes c as a Matter TLV operational certificate, signature included:
// the members in the order of their tags, the names and the
// extensions as they are listed. What [Decode] read is written back as
// the bytes it was. matter.js: asSignedTlv,
// packages/protocol/src/certificate/kinds/Noc.ts:58-60 at effbe2151.
func Encode(c *Certificate) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: nil certificate", ErrMalformed)
	}
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	e.PutOctets(tlv.ContextTag(tagSerialNumber), c.SerialNumber)
	e.PutUint(tlv.ContextTag(tagSignatureAlgorithm), c.SignatureAlgorithm)
	if err := encodeDN(e, tagIssuer, c.Issuer); err != nil {
		return nil, fmt.Errorf("issuer: %w", err)
	}
	e.PutUint(tlv.ContextTag(tagNotBefore), c.NotBefore)
	e.PutUint(tlv.ContextTag(tagNotAfter), c.NotAfter)
	if err := encodeDN(e, tagSubject, c.Subject); err != nil {
		return nil, fmt.Errorf("subject: %w", err)
	}
	e.PutUint(tlv.ContextTag(tagPublicKeyAlgorithm), c.PublicKeyAlgorithm)
	e.PutUint(tlv.ContextTag(tagEllipticCurveID), c.EllipticCurveID)
	e.PutOctets(tlv.ContextTag(tagEllipticCurvePub), c.PublicKey)
	if err := encodeExtensions(e, c.Extensions); err != nil {
		return nil, fmt.Errorf("extensions: %w", err)
	}
	e.PutOctets(tlv.ContextTag(tagSignature), c.Signature)
	if err := e.EndContainer(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return e.Bytes()
}
