// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
)

// OperationalInstanceQName returns the DNS-SD name of a node's operational
// instance, `<CompressedFabricID>-<NodeID>._matter._tcp.local.`, both ids as
// 16 upper-case hex digits. Mirrors matter.js
// packages/protocol/src/mdns/MdnsConsts.ts:getOperationalDeviceQname, and
// is the instance name [BuildOperationalService] advertises.
func OperationalInstanceQName(compressedFabricID [8]byte, nodeID datatype.NodeID) string {
	return fmt.Sprintf("%s-%016X.%s.local.", strings.ToUpper(hex.EncodeToString(compressedFabricID[:])), nodeID, ServiceTypeOperational)
}

// SelectionPreference ranks an address for connection attempts, lower
// first: IPv6 link-local 0, IPv6 ULA 1, other IPv6 2, IPv4 3. Mirrors
// matter.js packages/general/src/net/ServerAddress.ts:195-209
// (selectionPreferenceOfIp) at effbe2151, which ranks the address string:
// an IPv4-mapped one has a colon and counts as IPv6 there (:204). Here it
// is the 16-byte form net.IP gives an IPv4 address, and ranks as IPv4.
func SelectionPreference(a netip.Addr) int {
	a = a.Unmap()
	switch {
	case a.Is4():
		return 3
	case a.IsLinkLocalUnicast():
		return 0
	case a.As16()[0]&0xFE == 0xFC:
		return 1
	default:
		return 2
	}
}
