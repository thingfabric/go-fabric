// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestDecodePresenceAndBounds holds which certificates Decode takes and
// which it refuses, by what is absent, given twice, unknown or at a bound:
// the part of the decoder that its field-shape table
// (TestDecodeRefusesAFieldOfAnotherTypeOrWidth) does not reach.
func TestDecodePresenceAndBounds(t *testing.T) {
	t.Parallel()
	type writer = func(e *tlv.Encoder)
	octets := func(tag uint8, n int) writer {
		return func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(tag), make([]byte, n)) }
	}
	uints := func(tag uint8, vs ...uint64) writer {
		return func(e *tlv.Encoder) {
			for _, v := range vs {
				e.PutUint(tlv.ContextTag(tag), v)
			}
		}
	}
	basic := func(fill writer) writer {
		return func(e *tlv.Encoder) {
			e.StartStruct(tlv.ContextTag(extTagBasicConstraints))
			fill(e)
			_ = e.EndContainer()
		}
	}
	container := func(tag uint8) writer {
		return func(e *tlv.Encoder) {
			e.StartStruct(tlv.ContextTag(tag))
			e.StartArray(tlv.ContextTag(1))
			_ = e.EndContainer()
			_ = e.EndContainer()
		}
	}
	for name, tc := range map[string]struct {
		over map[string]writer
		want error
	}{
		"serial absent":               {map[string]writer{"serial": nil}, ErrMalformed},
		"serial empty":                {map[string]writer{"serial": octets(tagSerialNumber, 0)}, ErrMalformed},
		"serial of 21 bytes":          {map[string]writer{"serial": octets(tagSerialNumber, 21)}, nil},
		"serial of 22 bytes":          {map[string]writer{"serial": octets(tagSerialNumber, 22)}, ErrMalformed},
		"signature algorithm absent":  {map[string]writer{"sigAlgo": nil}, ErrUnsupportedAlgorithm},
		"public-key algorithm absent": {map[string]writer{"pubAlgo": nil}, ErrUnsupportedAlgorithm},
		"curve absent":                {map[string]writer{"curve": nil}, ErrUnsupportedAlgorithm},
		"public key absent":           {map[string]writer{"pub": nil}, ErrMalformed},
		"public key of 64 bytes":      {map[string]writer{"pub": octets(tagEllipticCurvePub, 64)}, ErrMalformed},
		"public key without 0x04":     {map[string]writer{"pub": octets(tagEllipticCurvePub, 65)}, ErrMalformed},
		"signature absent":            {map[string]writer{"signature": nil}, ErrMalformed},
		"signature of 63 bytes":       {map[string]writer{"signature": octets(tagSignature, 63)}, ErrMalformed},
		"issuer empty":                {map[string]writer{"issuer20": nil}, nil},
		"issuer absent":               {map[string]writer{"issuer": nil}, ErrMalformed},
		"subject absent":              {map[string]writer{"subject": nil}, ErrMalformed},
		"subject empty":               {map[string]writer{"subject17": nil, "subject21": nil}, nil},
		"notBefore absent":            {map[string]writer{"notBefore": nil}, ErrMalformed},
		"notAfter absent":             {map[string]writer{"notAfter": nil}, ErrMalformed},
		"notAfter 0":                  {map[string]writer{"notAfter": uints(tagNotAfter, 0)}, nil},
		"notAfter at notBefore":       {map[string]writer{"notAfter": uints(tagNotAfter, 1)}, ErrMalformed},
		"isCA absent":                 {map[string]writer{"bc": basic(func(*tlv.Encoder) {})}, ErrMalformed},
		"isCA twice": {map[string]writer{"bc": basic(func(e *tlv.Encoder) {
			e.PutBool(tlv.ContextTag(extBCInnerTagIsCa), true)
			e.PutBool(tlv.ContextTag(extBCInnerTagIsCa), false)
		})}, nil},
		"basic constraints with an unknown field": {map[string]writer{"bc": basic(func(e *tlv.Encoder) {
			e.PutBool(tlv.ContextTag(extBCInnerTagIsCa), false)
			container(9)(e)
		})}, nil},
		"top-level field twice":         {map[string]writer{"sigAlgo": uints(tagSignatureAlgorithm, 9, 1)}, nil},
		"unknown top-level field":       {map[string]writer{"curve": func(e *tlv.Encoder) { uints(tagEllipticCurveID, 1)(e); container(40)(e) }}, nil},
		"unknown extension":             {map[string]writer{"ext+": container(9)}, nil},
		"unknown DN attribute":          {map[string]writer{"subject+": container(60)}, nil},
		"node id twice":                 {map[string]writer{"subject+": uints(dnTagMatterNodeID, 5)}, ErrMalformed},
		"node id 0":                     {map[string]writer{"subject17": uints(dnTagMatterNodeID, 0)}, nil},
		"fabric id 0":                   {map[string]writer{"subject21": uints(dnTagMatterFabricID, 0)}, nil},
		"four CATs":                     {map[string]writer{"subject+": uints(dnTagMatterCASEAuth, 0x1_0001, 0x2_0001, 0x3_0001, 0x4_0001)}, nil},
		"a CAT of version 0":            {map[string]writer{"subject+": uints(dnTagMatterCASEAuth, 0x1_0000)}, nil},
		"key usage with unknown bits":   {map[string]writer{"ku": uints(extTagKeyUsage, 0x8001)}, nil},
		"certificate of over 400 bytes": {map[string]writer{"ext+": octets(extTagFutureExtension, 400)}, ErrMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Decode(shapeCert(t, tc.over)); !errors.Is(err, tc.want) {
				t.Errorf("Decode = %v, want %v", err, tc.want)
			}
		})
	}
	raw := shapeCert(t, nil)
	if _, err := Decode(append(raw, 0x18, 0x01)); err != nil {
		t.Errorf("bytes after the certificate: %v, want them ignored", err)
	}
	if _, err := Decode(raw[:len(raw)-1]); !errors.Is(err, ErrTruncated) {
		t.Errorf("a certificate without its end: %v, want ErrTruncated", err)
	}
}
