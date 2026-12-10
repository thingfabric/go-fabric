// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build windows

package udp

import (
	"fmt"
	"net"
	"sync"

	"golang.org/x/net/ipv6"
)

// multicastIfMu serialises the set-then-write pair of sendOnInterface:
// IPV6_MULTICAST_IF is socket state, so two sends interleaving their set
// and their write would put one datagram on the other's interface. It is
// held only around that pair. One lock for every socket of the process —
// the pair is two system calls, and a per-socket lock would need a field
// that only this platform uses.
var multicastIfMu sync.Mutex

// sendOnInterface writes one datagram to dst leaving on ifi. On Windows
// golang.org/x/net/ipv6 applies no control message — its WriteTo drops
// the ControlMessage (payload_nocmsg.go, whose build constraint includes
// windows) — so the egress interface is the socket's IPV6_MULTICAST_IF,
// set before each write (SetMulticastInterface, implemented on windows by
// sys_windows.go's sockOpts table). The index is checked against the
// host's interface table first: whether the Windows kernel's setsockopt
// refuses an unknown index is not documented in the x/net source, and a
// datagram sent on the default interface while the caller named another
// would be the silent misroute #741 is about.
func sendOnInterface(pc *ipv6.PacketConn, ifi *net.Interface, payload []byte, dst *net.UDPAddr) error {
	if _, err := net.InterfaceByIndex(ifi.Index); err != nil {
		return fmt.Errorf("interface %d (%s): %w", ifi.Index, ifi.Name, err)
	}
	multicastIfMu.Lock()
	defer multicastIfMu.Unlock()
	if err := pc.SetMulticastInterface(ifi); err != nil {
		return fmt.Errorf("interface %d (%s): set IPV6_MULTICAST_IF: %w", ifi.Index, ifi.Name, err)
	}
	_, err := pc.WriteTo(payload, nil, dst)
	return err
}
