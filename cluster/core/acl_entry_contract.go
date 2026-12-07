// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"
)

// The edge between the stored ACL entry (store.ACLEntry, the row the
// store persists, with its wire auth mode) and the port value
// (contract.ACLEntry) the admin-entry link names: contract.AdminEntrySource
// and contract.AdminEntryReporter.

// Compile-time assertions: the root's OperationalCredentials and
// AccessControl implement the capabilities the bridge connects
// (bridge.AttachRootClusters fails closed without them).
var (
	_ contract.AdminEntrySource   = (*OperationalCredentials)(nil)
	_ contract.AdminEntryReporter = (*AccessControl)(nil)
)

// contractAuthMode converts a stored auth mode — the wire value of
// AccessControlEntryAuthModeEnum (store.AuthModePASE 1, store.AuthModeCASE
// 2, store.AuthModeGroup 3; store/acl.go) — to the contract's, whose
// ordinals differ (contract.AuthModePASE is 2; contract/subject.go). The
// mapping is by name, never by value. A value that names no auth mode is
// contract.AuthModeNone.
func contractAuthMode(m store.AuthMode) contract.AuthMode {
	switch m {
	case store.AuthModePASE:
		return contract.AuthModePASE
	case store.AuthModeCASE:
		return contract.AuthModeCASE
	case store.AuthModeGroup:
		return contract.AuthModeGroup
	default:
		return contract.AuthModeNone
	}
}

// storeAuthMode is [contractAuthMode]'s inverse. contract.AuthModeNone
// and contract.AuthModeInternal name no entry's auth mode and convert to
// 0, which is no AccessControlEntryAuthModeEnum value either.
func storeAuthMode(m contract.AuthMode) store.AuthMode {
	switch m {
	case contract.AuthModePASE:
		return store.AuthModePASE
	case contract.AuthModeCASE:
		return store.AuthModeCASE
	case contract.AuthModeGroup:
		return store.AuthModeGroup
	default:
		return 0
	}
}

// contractACLEntry converts a stored entry to the port value. The
// slices are copied, so a callback that keeps or changes the value does
// not reach the stored entry. The row's ID and Position have no place in
// the port value.
func contractACLEntry(e store.ACLEntry) contract.ACLEntry {
	out := contract.ACLEntry{
		FabricIndex: e.FabricIndex,
		Privilege:   uint8(e.Privilege),
		AuthMode:    contractAuthMode(e.AuthMode),
		Subjects:    append([]uint64(nil), e.Subjects...),
	}
	if e.Targets != nil {
		out.Targets = make([]contract.ACLTarget, 0, len(e.Targets))
		for _, t := range e.Targets {
			out.Targets = append(out.Targets, contract.ACLTarget{Cluster: t.Cluster, Endpoint: t.Endpoint, DeviceType: t.DeviceType})
		}
	}
	return out
}

// storeACLEntry is [contractACLEntry]'s inverse, with ID and Position 0.
func storeACLEntry(e contract.ACLEntry) store.ACLEntry {
	out := store.ACLEntry{
		FabricIndex: e.FabricIndex,
		Privilege:   store.Privilege(e.Privilege),
		AuthMode:    storeAuthMode(e.AuthMode),
		Subjects:    append([]uint64(nil), e.Subjects...),
	}
	if e.Targets != nil {
		out.Targets = make([]store.ACLTarget, 0, len(e.Targets))
		for _, t := range e.Targets {
			out.Targets = append(out.Targets, store.ACLTarget{Cluster: t.Cluster, Endpoint: t.Endpoint, DeviceType: t.DeviceType})
		}
	}
	return out
}
