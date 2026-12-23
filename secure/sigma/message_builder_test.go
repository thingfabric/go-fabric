// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import "thingfabric.dev/go-fabric/tlv"

// sigmaEncoder builds a message member by member, malformed ones too.
type sigmaEncoder struct{ enc *tlv.Encoder }

func sigmaTLVEncoder() *sigmaEncoder { return &sigmaEncoder{enc: tlv.NewEncoder()} }

func (e *sigmaEncoder) startStruct()                  { e.enc.StartStruct(tlv.AnonymousTag()) }
func (e *sigmaEncoder) startStructTag(tag uint8)      { e.enc.StartStruct(tlv.ContextTag(tag)) }
func (e *sigmaEncoder) putOctets(tag uint8, b []byte) { e.enc.PutOctets(tlv.ContextTag(tag), b) }
func (e *sigmaEncoder) putUint(tag uint8, v uint64)   { e.enc.PutUint(tlv.ContextTag(tag), v) }
func (e *sigmaEncoder) putUint16(tag uint8, v uint16) { e.enc.PutUint16(tlv.ContextTag(tag), v) }
func (e *sigmaEncoder) putUint32(tag uint8, v uint32) { e.enc.PutUint32(tlv.ContextTag(tag), v) }

func (e *sigmaEncoder) endContainer() {
	if err := e.enc.EndContainer(); err != nil {
		panic(err)
	}
}

func (e *sigmaEncoder) bytes() []byte {
	b, err := e.enc.Bytes()
	if err != nil {
		panic(err)
	}
	return b
}
