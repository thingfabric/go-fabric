// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// Descriptor implements the Matter Descriptor cluster (0x001D) per
// Matter Core Specification 1.5.1 §9.5. Mandatory on every endpoint:
// it advertises the device-type list, the server cluster list, the
// client cluster list, and the parts list (sub-endpoints).
//
// The bridge wires one Descriptor per endpoint. The Root endpoint's and
// the Aggregator's PartsList are the bridge's live topology (its default
// providers, unless the host attaches its own); a bridged endpoint lists
// its own parts — empty for a device of one endpoint, its sub-endpoints
// for a composed one.
type Descriptor struct {
	deviceTypes []descdef.DeviceTypeStruct
	clientList  []datatype.ClusterID

	// mu guards the fields the topology assembler installs after the
	// endpoint is already serving reads. The daemon attaches the
	// PartsList / ServerList providers well after bridge.Start, so a
	// commissioner re-establishing CASE can be inside MatterRead while
	// the provider is written.
	mu                 sync.RWMutex
	serverList         []datatype.ClusterID
	partsList          []datatype.EndpointNumber
	partsListProvider  func() []datatype.EndpointNumber
	serverListProvider func(context.Context) []datatype.ClusterID
	// tagList is TagList, served only with the TagList feature selected
	// (tagListOn, [Descriptor.EnableTagList]).
	tagListOn bool
	tagList   []descdef.Semtag

	// version is the cluster's DataVersion, bumped whenever an observed
	// DeviceTypeList / ServerList / PartsList / TagList differs from the
	// last one; lastLists is that last observation. See MatterDataVersion.
	versionMu sync.Mutex
	version   contract.DataVersionTracker
	lastLists string
}

// MatterDataVersion implements [contract.ClusterDataVersion].
//
// Descriptor's content changes only through its providers (the mounted set
// and the topology), never through a write, so there is no write path to
// bump on. The version is therefore derived from the content: each call
// renders the lists that can move — DeviceTypeList, ServerList, PartsList
// and, with the feature, TagList ([Descriptor.EnableTagList],
// [Descriptor.AddTags]) — and bumps when they differ from the last
// rendering. A Descriptor without a version answered every read with the
// sentinel DataVersion, which the read path will not filter on — a
// controller's DataVersionFilter for it never matched, and the CHIP read
// cases (TC-IDM-2.2 step 13) fail exactly that. Mirrors matter.js, where
// every cluster's Datasource carries a version that advances when its
// state changes (Datasource.ts).
func (d *Descriptor) MatterDataVersion() datatype.DataVersion {
	deviceTypes, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descriptorAttrDeviceTypeList)
	server, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descriptorAttrServerList)
	parts, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descriptorAttrPartsList)
	lists := fmt.Sprint(deviceTypes, server, parts, d.tagListDigest())
	d.versionMu.Lock()
	defer d.versionMu.Unlock()
	if d.lastLists != "" && d.lastLists != lists {
		d.version.Bump()
	}
	d.lastLists = lists
	return d.version.Current()
}

// tagListDigest renders the TagList state for the version digest: whether
// the feature is selected, and every tag with its label by value — a label
// is a pointer, which fmt would render as an address that differs on every
// read.
func (d *Descriptor) tagListDigest() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if !d.tagListOn {
		return "-"
	}
	var b strings.Builder
	b.WriteByte('+')
	for _, t := range d.tagList {
		fmt.Fprintf(&b, "%v/%d/%d/", t.MfgCode, t.NamespaceId, t.Tag)
		switch {
		case t.Label == nil:
			b.WriteByte('-')
		case t.Label.Null:
			b.WriteByte('0')
		default:
			fmt.Fprintf(&b, "%q", t.Label.Value)
		}
		b.WriteByte(';')
	}
	return b.String()
}

// Cluster ID, revision and attribute ids: the generated definition's
// (cluster/spec/descriptor, ADR 0013). The attribute list and the write
// statuses come from it as well; the lists' content is the topology's.
const (
	descriptorClusterID       = descdef.ClusterID
	descriptorClusterRevision = descdef.Revision

	descriptorAttrDeviceTypeList = descdef.AttrDeviceTypeList
	descriptorAttrServerList     = descdef.AttrServerList
	descriptorAttrClientList     = descdef.AttrClientList
	descriptorAttrPartsList      = descdef.AttrPartsList
	descriptorAttrTagList        = descdef.AttrTagList
)

// descriptorInst is the definition bound to what the server serves: no
// feature, so TagList (conformance TAGLIST) is not served.
var descriptorInst = mustInstance(descdef.Definition, specserver.Selection{})

// descriptorInstTagList is the definition with the TagList feature, for a
// Descriptor [Descriptor.EnableTagList] opted in.
var descriptorInstTagList = mustInstance(descdef.Definition, specserver.Selection{Features: uint32(descdef.FeatureTagList)})

// ErrTagListNotEnabled is [Descriptor.AddTags] on a Descriptor without the
// TagList feature. Mirrors matter.js DescriptorServer.ts:124-126.
var ErrTagListNotEnabled = errors.New(`core: you must enable the descriptor "TagList" feature to set tags`)

// errDescriptorReadOnly is returned for any write attempt — the
// Descriptor cluster has no writable attributes.
var errDescriptorReadOnly = spec.Errorf(contract.StatusUnsupportedWrite, "core: Descriptor is read-only")

// DescriptorConfig is a Descriptor server's static lists.
type DescriptorConfig struct {
	// DeviceTypes is the DeviceTypeList; at least one entry (Matter
	// §9.5.6.1). A device type listed twice is kept once, at the revision
	// of its first entry (see [dedupeDeviceTypes]).
	DeviceTypes []descdef.DeviceTypeStruct
	// ServerList is the ServerList; nil serves an empty one until a
	// provider is set ([Descriptor.SetServerListProvider]).
	ServerList []datatype.ClusterID
	// ClientList is the ClientList.
	ClientList []datatype.ClusterID
	// PartsList is the PartsList ([Descriptor.SetPartsList] changes it).
	PartsList []datatype.EndpointNumber
}

// NewDescriptor returns a Descriptor with cfg's static lists.
func NewDescriptor(cfg DescriptorConfig) (*Descriptor, error) {
	deviceTypes, serverList, clientList, partsList := cfg.DeviceTypes, cfg.ServerList, cfg.ClientList, cfg.PartsList
	if len(deviceTypes) == 0 {
		return nil, errors.New("core: Descriptor requires at least one DeviceType entry")
	}
	return &Descriptor{
		deviceTypes: dedupeDeviceTypes(deviceTypes),
		serverList:  append([]datatype.ClusterID(nil), serverList...),
		clientList:  append([]datatype.ClusterID(nil), clientList...),
		partsList:   append([]datatype.EndpointNumber(nil), partsList...),
	}, nil
}

// dedupeDeviceTypes returns a copy of deviceTypes in which every device
// type ID appears once, in the order of its first entry and at that
// entry's revision. Mirrors matter.js effbe2151 packages/node/src/behaviors/
// descriptor/DescriptorServer.ts:91-111 (addDeviceTypes: `if
// (existingDeviceType.deviceType === newDeviceType.deviceType) continue
// nextInput` at :104-108 — "A device type that is already listed keeps its
// listed revision", :86-87). It catches a bridged endpoint whose host
// device type is BridgedNode itself, which endpoint.ClusterServers lists
// next to the BridgedNode entry it adds (descriptorDeviceTypes).
func dedupeDeviceTypes(deviceTypes []descdef.DeviceTypeStruct) []descdef.DeviceTypeStruct {
	out := make([]descdef.DeviceTypeStruct, 0, len(deviceTypes))
next:
	for _, dt := range deviceTypes {
		for _, listed := range out {
			if listed.DeviceType == dt.DeviceType {
				continue next
			}
		}
		out = append(out, dt)
	}
	return out
}

// Compile-time assertion: Descriptor satisfies MatterClusterServer.
var _ contract.ClusterServer = (*Descriptor)(nil)

// MatterRead returns the static lists. PartsList is mutable when the
// topology changes — callers update it via [Descriptor.SetPartsList].
func (d *Descriptor) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case descriptorAttrDeviceTypeList:
		return append([]descdef.DeviceTypeStruct(nil), d.deviceTypes...), true
	case descriptorAttrServerList:
		// Apple Home reads ServerList post-CASE and rejects an endpoint
		// as schematically inconsistent when a Subscribe AttributeReport
		// arrives for a cluster that is NOT in ServerList — or when a
		// cluster IS in ServerList but never produces an AttributeReport.
		// Mirrors matter.js DescriptorServer.#serverList
		// (DescriptorServer.ts:275-284 at effbe2151): always derived from the set of
		// mounted behaviors, never hardcoded. The provider closure is
		// the go-fabric equivalent — set after endpoint composition
		// is complete so the list cannot drift from the actual mounted
		// cluster set (Bug K).
		d.mu.RLock()
		provider := d.serverListProvider
		var static []datatype.ClusterID
		if provider == nil {
			// Copy only on the fallback path: every assembled endpoint
			// installs a provider, so materialising the static list first
			// would allocate on every read Apple Home drives post-CASE and
			// then throw the copy away.
			static = append(static, d.serverList...)
		}
		d.mu.RUnlock()
		if provider != nil {
			return provider(ctx), true
		}
		return static, true
	case descriptorAttrClientList:
		// Always return a non-nil slice — Apple Home's IM-decoder
		// rejects `null` for a list-typed attribute (matter.js spec
		// says default `[]`, not null) and drops the entire ClientList
		// from the topology dictionary cache, which then propagates
		// into HAPErrorDomain Code=14 "No Endpoints In Use".
		out := make([]datatype.ClusterID, 0, len(d.clientList))
		out = append(out, d.clientList...)
		return out, true
	case descriptorAttrPartsList:
		d.mu.RLock()
		provider := d.partsListProvider
		var out []datatype.EndpointNumber
		if provider == nil {
			// Same as ServerList above: the copy is only needed when no
			// provider answers the read.
			out = make([]datatype.EndpointNumber, 0, len(d.partsList))
			out = append(out, d.partsList...)
		}
		d.mu.RUnlock()
		if provider != nil {
			return provider(), true
		}
		return out, true
	case descriptorAttrTagList:
		d.mu.RLock()
		defer d.mu.RUnlock()
		if d.tagListOn {
			return cloneTags(d.tagList), true
		}
		// TagList (Matter 1.4 §9.5.6.5) is conformance "TAGLIST" —
		// only present when the TAGLIST feature bit is set in the
		// FeatureMap. Without [Descriptor.EnableTagList] FeatureMap is 0
		// and the attribute is reported as unsupported. Returning a
		// generic `[]datatype.ClusterID{}` here makes Apple's iOS Matter SDK
		// reject the whole Descriptor cluster (Apple does not yet
		// ship a `semtag` struct schema) and HAP-Service-Build
		// aborts with HAPErrorDomain Code=14. chip lists TagList only
		// when the endpoint has tags (DescriptorCluster.cpp:197-198 at
		// 043d5633).
		return nil, false
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return d.def().ReadGlobal(attrID)
	}
	return nil, false
}

// def is the definition bound to the server's feature selection.
func (d *Descriptor) def() *specserver.Elements {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.tagListOn {
		return descriptorInstTagList
	}
	return descriptorInst
}

// EnableTagList selects the TagList feature and sets the initial TagList —
// matter.js DescriptorServer.with("TagList") with a tagList state. FeatureMap
// then carries TAGLIST and TagList is served. Without it neither is (the
// default: Apple's Matter stack rejects a Descriptor serving TagList, see
// The description's Attributes).
func (d *Descriptor) EnableTagList(tags ...descdef.Semtag) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tagListOn = true
	d.tagList = cloneTags(tags)
}

// AddTags adds semantic tags to TagList, deduplicated: a tag with the
// manufacturer code, namespace and tag of a listed one is not added again;
// a non-null label given with it replaces the listed label, a null or
// missing label keeps it. It fails with [ErrTagListNotEnabled] without the
// TagList feature. Mirrors matter.js DescriptorServer.ts addTags (:122-147).
func (d *Descriptor) AddTags(tags ...descdef.Semtag) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.tagListOn {
		return ErrTagListNotEnabled
	}
next:
	for _, t := range tags {
		for i := range d.tagList {
			listed := &d.tagList[i]
			if listed.MfgCode == t.MfgCode && listed.NamespaceId == t.NamespaceId && listed.Tag == t.Tag {
				if t.Label != nil && !t.Label.Null && (listed.Label == nil || listed.Label.Null || listed.Label.Value != t.Label.Value) {
					listed.Label = &spec.Nullable[string]{Value: t.Label.Value}
				}
				continue next
			}
		}
		d.tagList = append(d.tagList, cloneTags([]descdef.Semtag{t})...)
	}
	return nil
}

// cloneTags copies tags, labels included.
func cloneTags(tags []descdef.Semtag) []descdef.Semtag {
	out := make([]descdef.Semtag, len(tags))
	for i, t := range tags {
		out[i] = t.Clone() // the generated deep copy (decision 142)
	}
	return out
}

// MatterWrite always rejects — Descriptor has no writable attributes: a
// served one answers UNSUPPORTED_WRITE and any other
// UNSUPPORTED_ATTRIBUTE, as the definition judges them; the error still
// matches errDescriptorReadOnly.
func (d *Descriptor) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := d.def().ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("%w: 0x%04X", errDescriptorReadOnly, attrID), err)
}

// MatterInvoke always rejects — Descriptor has no commands.
func (d *Descriptor) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: Descriptor has no commands (got 0x%02X)", cmdID)
}

// The description's Reportable returns the lists MatterDataVersion digests: PartsList
// moves when the bridge adds or removes a bridged endpoint, ServerList with
// the mounted cluster set, and TagList — listed only with the feature,
// since an unserved attribute cannot be read back — with
// [Descriptor.AddTags]. DeviceTypeList is fixed at construction and listed
// with them.
func (d *Descriptor) describeReportable() []datatype.AttributeID {
	out := []datatype.AttributeID{descriptorAttrDeviceTypeList, descriptorAttrServerList, descriptorAttrPartsList}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.tagListOn {
		out = append(out, descriptorAttrTagList)
	}
	return out
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes ([contract.ClusterDescription])
// so wildcard subscribe / read enumerates the full Descriptor surface.
// Apple Home reads DeviceTypeList + ServerList + PartsList on every
// endpoint to build the HAP topology — missing entries trigger
// "no enumeration/topology dictionary found" and pairing fails.
//
// FeatureMap (0xFFFC) and ClusterRevision (0xFFFD) are included explicitly
// here in addition to being prepended by the dispatcher's global-attribute
// expansion (the attributesFor and synthesizeGlobalRead lists of
// endpoint/dispatcher.go). The explicit listing ensures that any
// Subscribe wildcard on a Descriptor cluster sees these attributes even if
// the dispatcher's global prepend behaviour changes, and closes the Apple
// cache-drop for EP14/EP28 Descriptor.FeatureMap / ClusterRevision.
// Mirrors chip src/app/clusters/descriptor/DescriptorCluster.cpp:207-221 (DescriptorCluster::ReadAttribute):
// FeatureMap carries the TagList bit only when the endpoint has semantic tags, 0 otherwise, and
// ClusterRevision is Descriptor::kRevision.
//
// The description's Reportable returns the lists MatterDataVersion digests: PartsList
// moves when the bridge adds or removes a bridged endpoint, ServerList with
// the mounted cluster set, and TagList — listed only with the feature,
// since an unserved attribute cannot be read back — with
// [Descriptor.AddTags]. DeviceTypeList is fixed at construction and listed
// with them.
func (d *Descriptor) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         descriptorClusterID,
		Attributes: append(d.def().MatterDescribe().Attributes, spec.AttrFeatureMap, spec.AttrClusterRevision),
		Reportable: d.describeReportable(),
	}
}

// SetPartsList replaces the parts list under a copy. Used by the
// endpoint assembler when the topology changes — typically only
// relevant on the Root endpoint's Descriptor.
func (d *Descriptor) SetPartsList(partsList []datatype.EndpointNumber) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.partsList = append([]datatype.EndpointNumber(nil), partsList...)
}

// setPartsListProvider installs a closure consulted on every
// PartsList read; it overrides the static list set by [NewDescriptor]
// and [Descriptor.SetPartsList]. The bridge installs its live list on the
// root's and the Aggregator's Descriptor through it
// (internal/coreseam.SetPartsListProvider), so the bridge's dynamic
// endpoint registry (populated post-Reassemble) surfaces directly through
// `0:0x001D:0x0003` reads. Apple Home reads
// PartsList right after the initial subscribe; an empty list makes
// the bridge look "empty" and Apple's iCloud-Heim sync rejects the
// commissioning with a generic add-failed error.
//
// Pass nil to revert to the static list.
func (d *Descriptor) setPartsListProvider(p func() []datatype.EndpointNumber) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.partsListProvider = p
}

// SetServerListProvider installs a closure consulted on every
// ServerList read; it overrides the static list set by [NewDescriptor].
// The Root endpoint's Descriptor uses this so the actual mounted
// MatterClusterServer set (assembled by the host after the full
// endpoint composition completes) is the single source of truth and
// the advertised ServerList cannot drift from it.
//
// Mirrors matter.js DescriptorServer.#serverList
// (packages/node/src/behaviors/descriptor/DescriptorServer.ts:275-284 at effbe2151):
// always derived from `endpoint.behaviors.supported`, never hardcoded.
//
// Pass nil to revert to the static list (only used by unit tests that
// pre-populate a synthetic ServerList). p gets the read's context, with
// its cancellation.
func (d *Descriptor) SetServerListProvider(p func(ctx context.Context) []datatype.ClusterID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.serverListProvider = p
}
