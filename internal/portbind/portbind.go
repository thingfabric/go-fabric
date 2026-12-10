// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package portbind classifies a listen error for the UDP/TCP port pair
// the bridge and the controller bind: [Taken] reports whether the TCP
// listener failed because its port cannot be bound while another port
// might be, the condition on which an auto-assigned pair is bound again
// (bridge openTransports, controller bindTransports). The test is per
// operating system because Go spells "address in use" differently on
// Windows: there syscall.EADDRINUSE is an invented value no socket call
// returns, and Winsock's own code arrives as a bare syscall.Errno.
package portbind
