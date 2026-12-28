// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package netiface holds a role to network interfaces the host names: which
// names are valid, which interfaces they are now, and which addresses may be
// dialled. An empty list is no restriction everywhere.
package netiface

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Check refuses a list with an empty or a repeated name or with one the host
// has no interface for. An interface that is down is one the host has.
func Check(names []string) error { return check(names, net.Interfaces) }

func check(names []string, interfaces func() ([]net.Interface, error)) error {
	if len(names) == 0 {
		return nil
	}
	for i, name := range names {
		switch {
		case strings.TrimSpace(name) == "":
			return fmt.Errorf("Interfaces[%d] is empty", i) //nolint:staticcheck // the field's name
		case slices.Contains(names[:i], name):
			return fmt.Errorf("Interfaces names %q twice", name) //nolint:staticcheck // the field's name
		}
	}
	host, err := interfaces()
	if err != nil {
		return fmt.Errorf("list the network interfaces: %w", err)
	}
	have := make([]string, len(host))
	for i, ifi := range host {
		have[i] = ifi.Name
	}
	for _, name := range names {
		if !slices.Contains(have, name) {
			return fmt.Errorf("the host has no interface %q (it has %s)", name, strings.Join(have, ", "))
		}
	}
	return nil
}

// Select is the interfaces of ifaces that names holds the role to.
func Select(names []string, ifaces []net.Interface) []net.Interface {
	if len(names) == 0 {
		return ifaces
	}
	return slices.DeleteFunc(slices.Clone(ifaces), func(ifi net.Interface) bool { return !slices.Contains(names, ifi.Name) })
}

// Dialable reports whether a role held to names may dial ip: every address
// but an IPv6 link-local one whose zone is none of the names. One without a
// zone names no interface, so it is not dialled either. Of any other address
// the routing table chooses the interface.
func Dialable(names []string, ip netip.Addr) bool {
	if len(names) == 0 || !ip.Is6() || ip.Is4In6() || !ip.IsLinkLocalUnicast() {
		return true
	}
	return ip.Zone() != "" && slices.Contains(names, ZoneName(ip.Zone()))
}

// Named is ip with the interface's name as its zone. It may ask the system.
func Named(ip netip.Addr) netip.Addr {
	if ip.Zone() == "" {
		return ip
	}
	return ip.WithZone(ZoneName(ip.Zone()))
}

// ZoneName is the name of the interface a zone gives by index. A zone stays
// that is an interface's name, a number too, or the index of none.
func ZoneName(zone string) string {
	index, err := strconv.Atoi(zone)
	if err != nil {
		return zone
	}
	if _, err := net.InterfaceByName(zone); err == nil {
		return zone
	}
	ifi, err := net.InterfaceByIndex(index)
	if err != nil {
		return zone
	}
	return ifi.Name
}
