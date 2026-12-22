// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package portbind classifies a listen error for the UDP/TCP port pair
// the bridge and the controller bind: [Taken] reports whether the TCP
// listener failed because its port cannot be bound while another port
// might be, the condition on which an auto-assigned pair is bound again
// (bridge openTransports, controller bindTransports). The test is per
// operating system because Go spells "address in use" differently on
// Windows: there syscall.EADDRINUSE is an invented value no socket call
// returns, and Winsock's own code arrives as a bare syscall.Errno.
package portbind

import (
	"math/rand/v2"
	"net"
	"strconv"
)

// The dynamic port range (IANA, RFC 6335 §6), the range Windows assigns
// ephemeral ports from by default.
const (
	dynamicPortFirst = 49152
	dynamicPortLast  = 65535
)

// excluded is [Excluded]; a test replaces it to take RetryAddr's
// exclusion branch on an OS without excluded ranges.
var excluded = Excluded

// randomPort picks the port [RetryAddr] binds; a test replaces it.
var randomPort = func() int {
	return dynamicPortFirst + rand.IntN(dynamicPortLast-dynamicPortFirst+1) //nolint:gosec // spreads binds, not a secret
}

// RetryAddr is the address the next attempt of an auto-assigned pair binds
// its UDP socket on, after the TCP twin was refused with err. As a rule it
// is listen itself: the OS assigns again, as matter.js does
// (ServerNetworkRuntime.ts:167-226 at effbe2151). After an [Excluded]
// refusal it is listen's host with a random port of the dynamic range:
// the OS would hand out the next port of the same excluded block, and ten
// attempts in sequence stay inside it (#784). A random port may be in use
// for UDP; the caller counts that bind as an attempt too ([Taken]).
func RetryAddr(listen string, err error) string {
	if !excluded(err) {
		return listen
	}
	host, _, splitErr := net.SplitHostPort(listen)
	if splitErr != nil {
		return listen
	}
	return net.JoinHostPort(host, strconv.Itoa(randomPort()))
}
