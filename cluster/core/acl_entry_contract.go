// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// The edge between the stored ACL entry (store.ACLEntry, the row the
// store persists, with its wire auth mode) and the port value
// (contract.ACLEntry) every port names: the admin-entry link
// (contract.AdminEntrySource, contract.AdminEntryReporter), the auxiliary
// source ([AuxiliaryACLSource]), [AccessControl.EnsureEntry] and the
// stored ACL the dispatcher reads ([StoredACL]). It is the one place the
// two forms meet; [ACLStoreFacade], which the store implements, keeps the
// stored form.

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
		Privilege:   contract.Privilege(e.Privilege),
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

// storeACLEntries converts port values to stored entries; nil stays nil.
func storeACLEntries(in []contract.ACLEntry) []store.ACLEntry {
	if in == nil {
		return nil
	}
	out := make([]store.ACLEntry, 0, len(in))
	for _, e := range in {
		out = append(out, storeACLEntry(e))
	}
	return out
}

// contractACLEntries converts stored entries to port values; nil stays nil.
func contractACLEntries(in []store.ACLEntry) []contract.ACLEntry {
	if in == nil {
		return nil
	}
	out := make([]contract.ACLEntry, 0, len(in))
	for _, e := range in {
		out = append(out, contractACLEntry(e))
	}
	return out
}

// auxiliaryEntries reads src's entries for fabricIndex in the stored form
// the AccessControl server keeps them in (auxApplied, aclEntryStruct).
func auxiliaryEntries(ctx context.Context, src AuxiliaryACLSource, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error) {
	entries, err := src.AuxiliaryACL(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	return storeACLEntries(entries), nil
}

// ACLListReader is the read half of [ACLStoreFacade]: a fabric's stored
// ACL, in list order. *store.Store and the in-memory store implement it.
type ACLListReader interface {
	ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error)
}

// errNoACLStore is [StoredACL.ListACL]'s answer without a store.
var errNoACLStore = errors.New("core: StoredACL: no store")

// StoredACL is the ACL a store holds, read in the port form: the ACL
// lister the dispatcher's access check consults (endpoint.ACLLister,
// bridge.Bridge.AttachACLLister). The node facade wires it over its
// store. It reads the store on every call and keeps nothing; the entries
// it returns are the store's, in its order, converted by
// [contract.AuthMode] name.
type StoredACL struct {
	// Store is the ACL store read. Without one every ListACL fails, and
	// the access check denies (fail closed).
	Store ACLListReader
}

// ListACL returns fabricIndex's stored entries as port values. A store
// error is returned as is.
func (s StoredACL) ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if s.Store == nil {
		return nil, errNoACLStore
	}
	entries, err := s.Store.ListACL(ctx, fabricIndex)
	if err != nil {
		return nil, err
	}
	return contractACLEntries(entries), nil
}
