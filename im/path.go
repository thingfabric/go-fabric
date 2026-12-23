// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"errors"
	"fmt"
	"io"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// AttributePathIB tag numbers (Matter Core Spec §10.6.2).
const (
	tagAttrPathEnableTagCompression uint8 = 0
	tagAttrPathNode                 uint8 = 1
	tagAttrPathEndpoint             uint8 = 2
	tagAttrPathCluster              uint8 = 3
	tagAttrPathAttribute            uint8 = 4
	tagAttrPathListIndex            uint8 = 5
	tagAttrPathWildcardPathFlags    uint8 = 6
	tagAttrPathWildcardFilterCfgVer uint8 = 7
)

// CommandPathIB tag numbers (Matter Core Spec §10.6.11).
const (
	tagCmdPathEndpoint uint8 = 0
	tagCmdPathCluster  uint8 = 1
	tagCmdPathCommand  uint8 = 2
)

// Errors.
var (
	// ErrInvalidPath is returned when a TLV-encoded path violates
	// structural invariants (wrong container type, missing required
	// field, repeated field).
	ErrInvalidPath = errors.New("im: invalid path")
)

// ConcreteAttributePath identifies one attribute. Each Has* flag
// distinguishes "field present, value below" from "wildcard". The
// optional ListIndex points into an array attribute.
type ConcreteAttributePath struct {
	Node      datatype.NodeID
	Endpoint  datatype.EndpointNumber
	Cluster   datatype.ClusterID
	Attribute datatype.AttributeID
	ListIndex uint16

	HasNode      bool
	HasEndpoint  bool
	HasCluster   bool
	HasAttribute bool
	HasListIndex bool
	// ListAppend marks a null ListIndex: the write appends its value — one
	// list element — to the list (Matter §10.6.4.3.1; the chunked list
	// encoding a controller uses for a list too large for one message).
	ListAppend bool

	// WildcardPathFlags (tag 6) asks a wildcard read or subscribe to skip
	// classes of paths ([WildcardSkipRootNode] …); zero when absent.
	// [ApplyWildcardPathFlags] applies them. Mirrors matter.js
	// packages/types/src/protocol/types/TlvAttributePath.ts:27.
	WildcardPathFlags WildcardPathFlags
	// WildcardFilterConfigurationVersion (tag 7) is the ConfigurationVersion
	// the flags were chosen for (TlvAttributePath.ts:28).
	WildcardFilterConfigurationVersion    uint32
	HasWildcardFilterConfigurationVersion bool
}

// IsWildcardEndpoint reports whether the path matches every endpoint.
func (p ConcreteAttributePath) IsWildcardEndpoint() bool { return !p.HasEndpoint }

// IsWildcardCluster reports whether the path matches every cluster.
func (p ConcreteAttributePath) IsWildcardCluster() bool { return !p.HasCluster }

// IsWildcardAttribute reports whether the path matches every attribute.
func (p ConcreteAttributePath) IsWildcardAttribute() bool { return !p.HasAttribute }

// MarshalTLV encodes p as a Matter AttributePathIB (LIST). The caller
// supplies the wrapping tag so the path can ride either anonymously
// (inside an Array) or context-tagged (inside an enclosing Structure).
//
// Field widths are deliberately magnitude-driven via [tlv.Encoder.PutUint]:
// the matter.js reference behaviour has the same wire shape, connectedhomeip
// reads any width that fits (src/lib/core/TLVReader.cpp:219-262 at 043d5633),
// and in this project's pairing runs Apple Home read 35 reports whose paths
// rode as TypeUnsignedInt1 (no log of them is in the repository). The strict-
// width treatment is reserved for the AttributeData fields
// `DataVersion` (Matter §10.6.4.1 TlvUInt32) and the ReportData
// `SubscriptionId` (§10.6.4.1 TlvUInt32) — see read.go for those.
func (p ConcreteAttributePath) MarshalTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartList(tag)
	if p.HasNode {
		enc.PutUint(tlv.ContextTag(tagAttrPathNode), uint64(p.Node))
	}
	if p.HasEndpoint {
		enc.PutUint(tlv.ContextTag(tagAttrPathEndpoint), uint64(p.Endpoint))
	}
	if p.HasCluster {
		enc.PutUint(tlv.ContextTag(tagAttrPathCluster), uint64(p.Cluster))
	}
	if p.HasAttribute {
		enc.PutUint(tlv.ContextTag(tagAttrPathAttribute), uint64(p.Attribute))
	}
	switch {
	case p.ListAppend:
		enc.PutNull(tlv.ContextTag(tagAttrPathListIndex))
	case p.HasListIndex:
		enc.PutUint(tlv.ContextTag(tagAttrPathListIndex), uint64(p.ListIndex))
	}
	if p.WildcardPathFlags != 0 {
		enc.PutUint(tlv.ContextTag(tagAttrPathWildcardPathFlags), uint64(p.WildcardPathFlags))
	}
	if p.HasWildcardFilterConfigurationVersion {
		enc.PutUint(tlv.ContextTag(tagAttrPathWildcardFilterCfgVer), uint64(p.WildcardFilterConfigurationVersion))
	}
	_ = enc.EndContainer()
}

// UnmarshalAttributePathTLV reads a single AttributePathIB starting at
// the decoder's current position. The opening List element must
// already be ahead in the stream.
func UnmarshalAttributePathTLV(dec *tlv.Decoder) (ConcreteAttributePath, error) {
	open, err := dec.Next()
	if err != nil {
		return ConcreteAttributePath{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeList {
		return ConcreteAttributePath{}, fmt.Errorf("%w: expected list, got type 0x%02X", ErrInvalidPath, open.Type)
	}
	return readAttributePathFields(dec)
}

// CommandPath is a CommandPathIB as an InvokeRequest carries it: a
// [ConcreteCommandPath], which names its endpoint, or a
// [WildcardCommandPath], which names none — a group invoke's path, and a
// unicast invoke the server expands to the endpoints that serve the
// command. Cluster and command are mandatory on the wire, so both types
// always carry them; a decoded path without one is refused by the decoder
// ([UnmarshalCommandPathTLV]). The interface is sealed: these two types
// are its only implementations.
type CommandPath interface {
	// ClusterID is the path's cluster.
	ClusterID() datatype.ClusterID
	// CommandID is the path's command.
	CommandID() datatype.CommandID
	// MarshalTLV encodes the path as a CommandPathIB (LIST).
	MarshalTLV(enc *tlv.Encoder, tag tlv.Tag)
	commandPath()
}

// ConcreteCommandPath identifies one command of one cluster on one
// endpoint: a unicast invoke's path, the path a command is dispatched on,
// and the path of every InvokeResponse entry.
type ConcreteCommandPath struct {
	Endpoint datatype.EndpointNumber
	Cluster  datatype.ClusterID
	Command  datatype.CommandID
}

// ClusterID implements [CommandPath].
func (p ConcreteCommandPath) ClusterID() datatype.ClusterID { return p.Cluster }

// CommandID implements [CommandPath].
func (p ConcreteCommandPath) CommandID() datatype.CommandID { return p.Command }

func (ConcreteCommandPath) commandPath() {}

// MarshalTLV encodes p as a Matter CommandPathIB (LIST).
func (p ConcreteCommandPath) MarshalTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartList(tag)
	enc.PutUint(tlv.ContextTag(tagCmdPathEndpoint), uint64(p.Endpoint))
	enc.PutUint(tlv.ContextTag(tagCmdPathCluster), uint64(p.Cluster))
	enc.PutUint(tlv.ContextTag(tagCmdPathCommand), uint64(p.Command))
	_ = enc.EndContainer()
}

// WildcardCommandPath identifies a command of a cluster without an
// endpoint: a group invoke's path, and a unicast invoke whose endpoint is
// a wildcard, which the server expands ([AuthorizingInvoker]).
type WildcardCommandPath struct {
	Cluster datatype.ClusterID
	Command datatype.CommandID
}

// ClusterID implements [CommandPath].
func (p WildcardCommandPath) ClusterID() datatype.ClusterID { return p.Cluster }

// CommandID implements [CommandPath].
func (p WildcardCommandPath) CommandID() datatype.CommandID { return p.Command }

func (WildcardCommandPath) commandPath() {}

// At is p on endpoint ep: one endpoint of the expansion.
func (p WildcardCommandPath) At(ep datatype.EndpointNumber) ConcreteCommandPath {
	return ConcreteCommandPath{Endpoint: ep, Cluster: p.Cluster, Command: p.Command}
}

// MarshalTLV encodes p as a Matter CommandPathIB (LIST) without an
// endpoint.
func (p WildcardCommandPath) MarshalTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartList(tag)
	enc.PutUint(tlv.ContextTag(tagCmdPathCluster), uint64(p.Cluster))
	enc.PutUint(tlv.ContextTag(tagCmdPathCommand), uint64(p.Command))
	_ = enc.EndContainer()
}

// marshalCommandPath encodes p, an empty CommandPathIB for a nil p (which
// the peer refuses as a path without cluster and command).
func marshalCommandPath(enc *tlv.Encoder, tag tlv.Tag, p CommandPath) {
	if p == nil {
		enc.StartList(tag)
		_ = enc.EndContainer()
		return
	}
	p.MarshalTLV(enc, tag)
}

// UnmarshalCommandPathTLV reads a single CommandPathIB: a
// [ConcreteCommandPath] when it names an endpoint, a [WildcardCommandPath]
// when it does not. A path without its cluster or its command is
// [ErrInvalidPath].
func UnmarshalCommandPathTLV(dec *tlv.Decoder) (CommandPath, error) {
	open, err := dec.Next()
	if err != nil {
		return nil, err
	}
	if !open.IsContainer || open.Type != tlv.TypeList {
		return nil, fmt.Errorf("%w: expected list, got type 0x%02X", ErrInvalidPath, open.Type)
	}
	return readCommandPathFields(dec)
}

// EOF guard for the decoder helpers above.
var _ = io.EOF

type listAppendWriteKey struct{}

// ModuleRequestKey marks listAppendWriteKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (listAppendWriteKey) ModuleRequestKey() {}

// WithListAppendWrite marks ctx as carrying a list-append write (a
// ListIndex=null AttributeDataIB): the cluster server receives the whole
// list with one element appended, and only that element is new. A server
// that reports per-element changes (AccessControl's
// AccessControlEntryChanged) reports just the appended one, as chip's list
// append does (src/app/clusters/access-control-server/access-control-cluster.cpp:151-160
// at 043d5633, WriteAcl: CreateEntry).
func WithListAppendWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, listAppendWriteKey{}, true)
}

// IsListAppendWrite reports whether ctx carries [WithListAppendWrite].
func IsListAppendWrite(ctx context.Context) bool {
	v, _ := ctx.Value(listAppendWriteKey{}).(bool)
	return v
}
