// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/tlv"
)

// ErrNoList is an [UpdateFabricScopedList] whose read reported no list for
// the path: a status in its place, no value at all, or a value that is no
// list. Nothing is written then — taking it for an empty list would write
// the new entries as the fabric's whole list, which for the ACL replaces
// every entry of the fabric.
var ErrNoList = errors.New("client: the read reported no list")

// UpdateFabricScopedList reads the fabric-scoped list attribute at path —
// the accessing fabric's entries, as a fabric-filtered read reports them —
// hands them to update in their generated type T (acldef.AccessControlEntryStruct,
// bindingdef.TargetStruct, gkmdef.GroupKeyMapStruct, …) and writes the
// list update returns back. update's error ends the call with nothing
// written.
//
// The write is the device's to complete:
//
//   - every entry goes without its FabricIndex, read back and new alike, as
//     in every write ([spec.EncodeWritten]): the device sets it from the
//     accessing fabric;
//   - the list goes as an ordinary list write: AccessControl's ACL and
//     Extension as one list, any other list as the empty list and one
//     append per entry ([WriteOptions] defaults);
//   - the device replaces only the accessing fabric's entries, so the list
//     update returns is the whole of that fabric's list. For the ACL it
//     must keep the administrator's own entry, or the fabric locks itself
//     out.
//
// The read and the write are two interactions. The write is conditional on
// the cluster's DataVersion the read reported, so a change another client
// made in between is not overwritten: the device refuses the write with
// DATA_VERSION_MISMATCH, the call's error, and the caller reads again (a
// report without a DataVersion writes unconditionally). For a list that
// goes in chunks, only the REPLACE-ALL and the appends together are the
// new list: they travel in one WriteRequest, which the device applies in
// order, not as one transaction. An entry's fields its generated type does
// not carry (a newer revision's) are not written back.
//
// path names one attribute of one endpoint ([ErrMalformedRequest]
// otherwise). A read that reports no list for path is [ErrNoList]; a write
// status other than Success is its error.
func UpdateFabricScopedList[T spec.Encodable, P interface {
	*T
	DecodeTLV(spec.Node) error
}](ctx context.Context, n *Node, path AttributePath, update func(entries []T) ([]T, error)) error {
	if !path.HasEndpoint || !path.HasCluster || !path.HasAttribute {
		return fmt.Errorf("%w: a fabric-scoped list update needs a concrete attribute path, not %v", ErrMalformedRequest, path)
	}
	rep, err := n.Read(ctx, ReadRequest{Attributes: []AttributePath{path}, IncludeKnownVersions: true})
	if err != nil {
		return err
	}
	v, ok := rep.Value(path.Endpoint, path.Cluster, path.Attribute)
	switch {
	case ok && v.El.IsContainer && v.El.Type == tlv.TypeArray:
	case len(rep.Statuses) > 0:
		return fmt.Errorf("%w: %v: %s", ErrNoList, path, rep.Statuses[0].Status)
	default:
		return fmt.Errorf("%w: %v", ErrNoList, path)
	}
	entries, err := reportedEntries[T, P](v)
	if err != nil {
		return fmt.Errorf("client: %v %w", path, err)
	}
	out, err := update(entries)
	if err != nil {
		return err
	}
	w := WriteRequest{Path: path, Value: spec.List[T](out)}
	for i := range rep.Attributes {
		if a := &rep.Attributes[i]; a.Path.Endpoint == path.Endpoint && a.Path.Cluster == path.Cluster && a.Path.Attribute == path.Attribute && a.DataVersion != 0 {
			version := a.DataVersion
			w.DataVersion = &version
			break
		}
	}
	st, err := n.Write(ctx, []WriteRequest{w}, WriteOptions{})
	if err != nil {
		return err
	}
	return st.Err()
}

// reportedEntries are the entries of a reported fabric-scoped list in their
// generated type. An entry that does not say its fabric is an error.
func reportedEntries[T any, P interface {
	*T
	DecodeTLV(spec.Node) error
}](v spec.Node) ([]T, error) {
	entries := make([]T, 0, len(v.Children))
	for i, c := range v.Children {
		e, err := spec.DecodeStruct[T, P](c)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		if err := spec.RequireFabricIndex(c); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		entries = append(entries, e)
	}
	return entries, nil
}
