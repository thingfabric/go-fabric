// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
)

// Every CASE message, and what the encrypted ones seal, is one anonymous
// structure whose members have context tags. encodeStruct writes one, and
// decodeStruct reads one by the list of its members.

// encodeStruct is the anonymous structure whose members put writes.
func encodeStruct(put func(e *tlv.Encoder)) []byte {
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	put(e)
	err := e.EndContainer()
	out, bytesErr := e.Bytes()
	if err = errors.Join(err, bytesErr); err != nil {
		// Only a put that leaves a container open gets here; no message of a
		// peer can.
		panic(fmt.Sprintf("sigma: encode: %v", err))
	}
	return out
}

// member is one member of a message: its context tag, its name for an error,
// and how its value is read once decodeStruct is at its element.
type member struct {
	tag      uint8
	name     string
	read     func(el tlv.Element, dec *tlv.Decoder) error
	optional bool
}

// opt is m as a member that a message may leave out.
func opt(m member) member {
	m.optional = true
	return m
}

// decodeStruct reads b, one anonymous structure, into members. It refuses
// anything else at the top level, an array or a list included; a member without
// a context tag; one whose element has another type or length than its member's;
// and a structure that lacks a member that is not optional. A member with a tag
// that is not listed is skipped with all it contains, and one that comes twice
// is read twice.
//
// matter.js refuses the same: another top-level type
// (packages/types/src/tlv/TlvObject.ts:205-207 at 2fc8945be), a missing member
// (:257-261), another type or length
// (packages/types/src/tlv/TlvString.ts:67, :92-100). connectedhomeip does for
// the sealed structures (src/protocols/secure_channel/CASESession.cpp:1751-1792,
// :2173-2203 at 043d5633).
func decodeStruct(b []byte, members ...member) error {
	dec := tlv.NewDecoder(b)
	top, err := dec.Next()
	if err != nil {
		return fmt.Errorf("read the structure: %w", err)
	}
	if top.Type != tlv.TypeStructure {
		return fmt.Errorf("sigma: TLV type 0x%02X, want a structure", uint8(top.Type))
	}
	seen := make([]bool, len(members))
	for {
		el, err := dec.Next()
		if err != nil {
			return fmt.Errorf("read a member: %w", err)
		}
		if el.IsEndContainer {
			break
		}
		if el.Tag.Kind != tlv.TagKindContext || el.Tag.Number > 0xFF {
			return fmt.Errorf("sigma: a member with a tag of kind %d and number %d, want a context tag", el.Tag.Kind, el.Tag.Number)
		}
		known := false
		for i, m := range members {
			if uint32(m.tag) == el.Tag.Number {
				if err := m.read(el, dec); err != nil {
					return fmt.Errorf("%s: %w", m.name, err)
				}
				seen[i], known = true, true
			}
		}
		if !known && el.IsContainer {
			if err := skipContainer(dec); err != nil {
				return err
			}
		}
	}
	for i, m := range members {
		if !seen[i] && !m.optional {
			return fmt.Errorf("sigma: %s is missing", m.name)
		}
	}
	return nil
}

// skipContainer reads on to the end of the container dec has just entered.
func skipContainer(dec *tlv.Decoder) error {
	for depth := 1; depth > 0; {
		el, err := dec.Next()
		if err != nil {
			return fmt.Errorf("skip a container: %w", err)
		}
		switch {
		case el.IsContainer:
			depth++
		case el.IsEndContainer:
			depth--
		}
	}
	return nil
}

// octetsOf is the value of el, an octet string and nothing else: a text, a
// number or a container is no empty value. The slice is el's.
func octetsOf(el tlv.Element) ([]byte, error) {
	switch el.Type {
	case tlv.TypeOctetStr1, tlv.TypeOctetStr2, tlv.TypeOctetStr4, tlv.TypeOctetStr8:
		return el.Octets, nil
	default:
		return nil, fmt.Errorf("sigma: TLV type 0x%02X, want an octet string", uint8(el.Type))
	}
}

// octets is an octet string of any length.
func octets(tag uint8, name string, to *[]byte) member {
	return member{tag: tag, name: name, read: func(el tlv.Element, _ *tlv.Decoder) error {
		v, err := octetsOf(el)
		if err != nil {
			return err
		}
		*to = append([]byte(nil), v...)
		return nil
	}}
}

// certificate is the octet string of a certificate, which is not empty.
//
// It is for the optional ICAC of a peer: matter.js parses one whenever the
// field is there (packages/protocol/src/fabric/Fabric.ts:362 at 2fc8945be, Icac.fromTlv),
// and a certificate of no bytes does not parse, so its handshake ends. Read
// as absent it would be left out of the signed data as well, the reading of
// connectedhomeip (src/protocols/secure_channel/CASESession.cpp:2398-2401 at
// 043d5633, kSenderICAC).
func certificate(tag uint8, name string, to *[]byte) member {
	m := octets(tag, name, to)
	read := m.read
	m.read = func(el tlv.Element, dec *tlv.Decoder) error {
		if err := read(el, dec); err != nil {
			return err
		}
		if len(*to) == 0 {
			return errors.New("sigma: the certificate is empty")
		}
		return nil
	}
	return m
}

// octetsN is an octet string of exactly size bytes.
func octetsN(tag uint8, name string, size int, to *[]byte) member {
	return member{tag: tag, name: name, read: func(el tlv.Element, _ *tlv.Decoder) error {
		v, err := octetsOf(el)
		if err != nil {
			return err
		}
		if len(v) != size {
			return fmt.Errorf("sigma: length %d, want %d", len(v), size)
		}
		*to = append([]byte(nil), v...)
		return nil
	}}
}

// octets32 is an octet string of 32 bytes.
func octets32(tag uint8, name string, to *[32]byte) member {
	var v []byte
	m := octetsN(tag, name, len(to), &v)
	read := m.read
	m.read = func(el tlv.Element, dec *tlv.Decoder) error {
		if err := read(el, dec); err != nil {
			return err
		}
		copy(to[:], v)
		return nil
	}
	return m
}

// sessionID is a session id: an unsigned integer whose value fits 16 bits, in
// whatever width it comes.
func sessionID(tag uint8, name string, to *datatype.SessionID) member {
	return member{tag: tag, name: name, read: func(el tlv.Element, _ *tlv.Decoder) error {
		switch el.Type {
		case tlv.TypeUnsignedInt1, tlv.TypeUnsignedInt2, tlv.TypeUnsignedInt4, tlv.TypeUnsignedInt8:
		default:
			return fmt.Errorf("sigma: TLV type 0x%02X, want an unsigned integer", uint8(el.Type))
		}
		if el.Uint > 0xFFFF {
			return fmt.Errorf("sigma: value %d exceeds 16 bits", el.Uint)
		}
		*to = datatype.SessionID(el.Uint & 0xFFFF)
		return nil
	}}
}

// sessionParams is the optional structure of a node's session parameters
// ([sessionparams.DecodeFields]), which *to is nil without.
func sessionParams(tag uint8, to **sessionparams.Parameters) member {
	return member{tag: tag, name: "sessionParams", optional: true, read: func(el tlv.Element, dec *tlv.Decoder) error {
		if el.Type != tlv.TypeStructure {
			return fmt.Errorf("sigma: TLV type 0x%02X, want a structure", uint8(el.Type))
		}
		p, err := sessionparams.DecodeFields(dec)
		if err != nil {
			return err
		}
		*to = &p
		return nil
	}}
}
