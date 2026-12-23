// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import "strings"

// virtualIfacePrefixes are interface-name prefixes that belong to
// container / virtualisation bridges rather than a real LAN link. Their
// addresses must NOT end up in advertised A-records: a commissioner that
// resolves the bridge to e.g. the Home Assistant `hassio` bridge gateway
// (172.30.232.1) or a `docker0` address cannot route to the bridge from
// its own namespace. A controller tries the addresses one after the other
// (connectedhomeip src/app/OperationalSessionSetup.cpp:477 at 043d5633), so an
// unreachable one costs it a failed handshake. Matching is case-insensitive
// prefix.
//
// Deliberately conservative — only names that are unambiguously container/
// hypervisor bridges. Real LAN links (eth*, en*, wlan*, eno*, enp*, end*)
// and VPN overlays (wg*, tun*, tailscale*) are left untouched. The "br-"
// form targets Docker's `br-<hex>` user-network bridges (a plain "br0" is
// not matched).
//
// A host that advertises the same machine over DNS-SD for its own purposes
// will carry its own copy of this policy. Both then publish A-records for
// one host, so a divergence makes one announce an address the other
// deliberately suppresses. This module cannot see the host's copy, so
// pinning the two against each other is the host's job.
var virtualIfacePrefixes = []string{
	"docker",
	"br-",
	"veth",
	"hassio",
	"virbr",
	"cni",
	"flannel",
	"cali",
	"kube",
	"podman",
	"cni-podman",
}

// DefaultInterfaceFilter reports whether name looks like a container /
// virtualisation bridge whose addresses are not routable from peers
// (virtualIfacePrefixes, matched case-insensitively). It is the default
// [Responder.InterfaceFilter]; a filter of the host's own composes it, so
// a narrower choice of interfaces keeps the bridges out as well.
func DefaultInterfaceFilter(name string) bool {
	n := strings.ToLower(name)
	for _, p := range virtualIfacePrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}
