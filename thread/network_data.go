// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/tlv/diag/NetworkData.ts (matter.js) — pin lifts are followed function by function.

package thread

import (
	"encoding/binary"
	"fmt"
)

// NetworkData is the Thread network data of a node, the prefixes and the
// services its network offers (ThreadNetworkData,
// tlv/diag/NetworkData.ts:95-100 of matter.js's packages/thread-br-client at
// 2fc8945be).
type NetworkData struct {
	// Entries are the top-level TLVs in wire order, those Prefixes and
	// Services read among them.
	Entries  []NetworkDataEntry
	Prefixes []NetworkDataPrefix
	Services []NetworkDataService
	// Raw is what was decoded.
	Raw []byte
}

// NetworkDataEntry is one top-level network data TLV.
type NetworkDataEntry struct {
	Type NetworkDataType
	// Stable marks stable network data.
	Stable bool
	Value  []byte
}

// NetworkDataType is a network data TLV's type
// (tlv/diag/NetworkData.ts:102-110).
type NetworkDataType uint8

// The network data TLV types.
const (
	NetworkDataTypeHasRoute NetworkDataType = iota
	NetworkDataTypePrefix
	NetworkDataTypeBorderRouter
	NetworkDataTypeContext
	NetworkDataTypeCommissioning
	NetworkDataTypeService
	NetworkDataTypeServer
)

// NetworkDataPrefix is an on-mesh or external prefix and the border routers
// that serve it.
type NetworkDataPrefix struct {
	DomainID uint8
	// Length is the prefix's length in bits, Prefix its bytes, as many as
	// hold them.
	Length        uint8
	Prefix        []byte
	HasRoutes     []HasRoute
	BorderRouters []PrefixBorderRouter
}

// HasRoute is a border router with an external route to a prefix.
type HasRoute struct {
	Rloc16 uint16
	// Preference is the route preference's two bits as sent.
	Preference uint8
}

// PrefixBorderRouter is a border router of an on-mesh prefix, with its flags
// as sent.
type PrefixBorderRouter struct {
	Rloc16 uint16
	Flags  uint16
}

// NetworkDataService is a service and the servers that offer it.
type NetworkDataService struct {
	ID uint8
	// EnterpriseNumber is nil for a service of Thread's own enterprise.
	EnterpriseNumber *uint32
	Data             []byte
	Servers          []NetworkDataServer
}

// NetworkDataServer is one server of a service.
type NetworkDataServer struct {
	Rloc16 uint16
	Data   []byte
}

// DecodeNetworkData reads the value of a Network Data TLV, a TLV stream of
// its own. It does not fail: a stream cut off at the top level is Raw alone,
// a malformed prefix or service stays in Entries only. Mirrors matter.js
// packages/thread-br-client/src/tlv/diag/NetworkData.ts:216-245 (`decode`) at 2fc8945be;
// a prefix TLV without its two leading bytes is malformed here, where
// matter.js reads past the end.
func DecodeNetworkData(value []byte) NetworkData {
	nd := NetworkData{Raw: append([]byte{}, value...)}
	entries, err := walkNetworkData(value)
	if err != nil {
		return nd
	}
	nd.Entries = entries
	for _, e := range entries {
		switch e.Type {
		case NetworkDataTypePrefix:
			if p, err := parseNetworkDataPrefix(e.Value); err == nil {
				nd.Prefixes = append(nd.Prefixes, p)
			}
		case NetworkDataTypeService:
			if s, err := parseNetworkDataService(e.Value); err == nil {
				nd.Services = append(nd.Services, s)
			}
		case NetworkDataTypeHasRoute, NetworkDataTypeBorderRouter, NetworkDataTypeContext, NetworkDataTypeCommissioning, NetworkDataTypeServer:
		}
	}
	return nd
}

// walkNetworkData splits a network data TLV stream: the type byte carries the
// stable flag in its lowest bit, and there is no extended length, so
// [WalkTLVs] does not read it (NetworkData.ts:118-138).
func walkNetworkData(blob []byte) ([]NetworkDataEntry, error) {
	var out []NetworkDataEntry
	for rest := blob; len(rest) > 0; {
		if len(rest) < 2 || len(rest) < 2+int(rest[1]) {
			return nil, fmt.Errorf("%w: network data cut off at offset %d", ErrThreadTLV, len(blob)-len(rest))
		}
		end := 2 + int(rest[1])
		out = append(out, NetworkDataEntry{Type: NetworkDataType(rest[0] >> 1), Stable: rest[0]&1 != 0, Value: append([]byte{}, rest[2:end]...)})
		rest = rest[end:]
	}
	return out, nil
}

// parseNetworkDataPrefix is NetworkData.ts:162-178 (parsePrefix).
func parseNetworkDataPrefix(value []byte) (NetworkDataPrefix, error) {
	if len(value) < 2 {
		return NetworkDataPrefix{}, fmt.Errorf("%w: a prefix of %d bytes", ErrThreadTLV, len(value))
	}
	p := NetworkDataPrefix{DomainID: value[0], Length: value[1]}
	end := min(2+(int(p.Length)+7)/8, len(value))
	p.Prefix = value[2:end:end]
	subs, err := walkNetworkData(value[end:])
	if err != nil {
		return p, err
	}
	for _, sub := range subs {
		switch sub.Type {
		case NetworkDataTypeHasRoute:
			for v := sub.Value; len(v) >= 3; v = v[3:] {
				p.HasRoutes = append(p.HasRoutes, HasRoute{Rloc16: binary.BigEndian.Uint16(v), Preference: v[2] >> 6})
			}
		case NetworkDataTypeBorderRouter:
			for v := sub.Value; len(v) >= 4; v = v[4:] {
				p.BorderRouters = append(p.BorderRouters, PrefixBorderRouter{Rloc16: binary.BigEndian.Uint16(v), Flags: binary.BigEndian.Uint16(v[2:])})
			}
		case NetworkDataTypePrefix, NetworkDataTypeContext, NetworkDataTypeCommissioning, NetworkDataTypeService, NetworkDataTypeServer:
		}
	}
	return p, nil
}

// parseNetworkDataService is NetworkData.ts:181-212 (parseService): bit 7 of
// the first byte leaves the enterprise number out, its low four bits are the
// service id; a server without an RLOC16 is left out.
func parseNetworkDataService(value []byte) (NetworkDataService, error) {
	cutOff := fmt.Errorf("%w: a service of %d bytes", ErrThreadTLV, len(value))
	if len(value) == 0 {
		return NetworkDataService{}, cutOff
	}
	s := NetworkDataService{ID: value[0] & 0x0F}
	rest := value[1:]
	if value[0]&0x80 == 0 {
		if len(rest) < 4 {
			return s, cutOff
		}
		s.EnterpriseNumber = new(binary.BigEndian.Uint32(rest))
		rest = rest[4:]
	}
	if len(rest) == 0 {
		return s, cutOff
	}
	end := min(1+int(rest[0]), len(rest))
	s.Data = rest[1:end:end]
	subs, err := walkNetworkData(rest[end:])
	if err != nil {
		return s, err
	}
	for _, sub := range subs {
		if sub.Type == NetworkDataTypeServer && len(sub.Value) >= 2 {
			s.Servers = append(s.Servers, NetworkDataServer{Rloc16: binary.BigEndian.Uint16(sub.Value), Data: sub.Value[2:]})
		}
	}
	return s, nil
}
