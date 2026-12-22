// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/specbase"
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
//   - every entry goes without its FabricIndex (field 254), nested structs
//     included — read back and new alike: the device sets it from the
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
	entries := make([]T, 0, len(v.Children))
	for i, c := range v.Children {
		e, err := spec.DecodeStruct[T, P](c)
		if err != nil {
			return fmt.Errorf("client: %v entry %d: %w", path, i, err)
		}
		entries = append(entries, e)
	}
	out, err := update(entries)
	if err != nil {
		return err
	}
	list := spec.Node{El: tlv.Element{Tag: tlv.AnonymousTag(), Type: tlv.TypeArray, IsContainer: true}}
	for i, e := range out {
		node, err := writeForm(e)
		if err != nil {
			return fmt.Errorf("client: %v entry %d: %w", path, i, err)
		}
		list.Children = append(list.Children, node)
	}
	w := WriteRequest{Path: path, Value: interaction.Raw(list)}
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

// writeForm is e as the node a write sends: its TLV read back with every
// FabricIndex field (254) of a structure left out, at any depth.
func writeForm(e spec.Encodable) (spec.Node, error) {
	enc := tlv.NewEncoder()
	e.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		return spec.Node{}, err
	}
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return spec.Node{}, err
	}
	return withoutFabricIndex(n), nil
}

// withoutFabricIndex is n with the field 254 of every structure in it
// removed.
func withoutFabricIndex(n spec.Node) spec.Node {
	if !n.El.IsContainer {
		return n
	}
	kids := make([]spec.Node, 0, len(n.Children))
	for _, c := range n.Children {
		if n.El.Type == tlv.TypeStructure && c.El.Tag.Kind == tlv.TagKindContext && c.El.Tag.Number == specbase.FabricIndexFieldID {
			continue
		}
		kids = append(kids, withoutFabricIndex(c))
	}
	n.Children = kids
	return n
}
