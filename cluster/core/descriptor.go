// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
	// inst is the definition of the version the server is built at, bound to
	// what it serves; instTagList the one with the TagList feature.
	inst, instTagList *specserver.Elements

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

	// version is the cluster's DataVersion, advanced whenever the lists
	// observed differ from the last ones, last (nil before the first
	// observation). versionMu is held from the observation through the
	// comparison. See MatterDataVersion.
	versionMu sync.Mutex
	version   contract.DataVersionTracker
	last      *descriptorLists
}

// descriptorLists is one observation of the lists that can move.
// DeviceTypeList and ClientList are fixed at construction.
type descriptorLists struct {
	servers   []datatype.ClusterID
	parts     []datatype.EndpointNumber
	tagListOn bool
	tags      []descdef.Semtag
}

// equal compares the lists by content, a tag's label by its value.
func (l descriptorLists) equal(o descriptorLists) bool {
	return l.tagListOn == o.tagListOn && slices.Equal(l.servers, o.servers) && slices.Equal(l.parts, o.parts) &&
		slices.EqualFunc(l.tags, o.tags, func(a, b descdef.Semtag) bool {
			return a.MfgCode == b.MfgCode && a.NamespaceId == b.NamespaceId && a.Tag == b.Tag &&
				(a.Label == nil) == (b.Label == nil) && (a.Label == nil || *a.Label == *b.Label)
		})
}

// MatterDataVersion implements [contract.ClusterDataVersion].
//
// Descriptor's content changes only through its providers (the mounted set
// and the topology), never through a write, so there is no write path to
// bump on. The version is therefore derived from the content: each call
// observes the lists that can move — ServerList, PartsList and, with the
// feature, TagList ([Descriptor.EnableTagList], [Descriptor.AddTags]) — and
// advances it when they differ from the last observation. Observing and
// comparing are one step, so concurrent calls advance it once for one
// change; a provider must therefore not ask for the version. A Descriptor
// without a version answered every read with the sentinel DataVersion, which
// the read path will not filter on: a controller's DataVersionFilter for it
// never matched, and the CHIP read cases (TC-IDM-2.2 step 13) fail exactly
// that. In matter.js every cluster's state has a version that a changing
// commit advances (Datasource.ts:1672-1673 at 2fc8945be).
func (d *Descriptor) MatterDataVersion() datatype.DataVersion {
	d.versionMu.Lock()
	defer d.versionMu.Unlock()
	now := d.lists()
	if d.last != nil && !d.last.equal(now) {
		d.version.Bump()
	}
	d.last = &now
	return d.version.Current()
}

// lists observes the lists that can move, as a local read: no accessing
// fabric filters them.
func (d *Descriptor) lists() descriptorLists {
	servers := d.serverIDs(contract.WithSubject(context.Background(), contract.InternalSubject()))
	parts := d.partIDs()
	d.mu.RLock()
	defer d.mu.RUnlock()
	return descriptorLists{servers: servers, parts: parts, tagListOn: d.tagListOn, tags: cloneTags(d.tagList)}
}

// serverIDs is ServerList: the provider's answer, else a copy of the static
// list. Every assembled endpoint has a provider, so the copy is made only
// without one.
func (d *Descriptor) serverIDs(ctx context.Context) []datatype.ClusterID {
	d.mu.RLock()
	provider, static := d.serverListProvider, d.serverList
	d.mu.RUnlock()
	if provider != nil {
		return provider(ctx)
	}
	return slices.Clone(static)
}

// partIDs is PartsList, as [Descriptor.serverIDs] is ServerList. The static
// list is never nil: an empty one is an empty list on the wire, not null.
func (d *Descriptor) partIDs() []datatype.EndpointNumber {
	d.mu.RLock()
	provider, static := d.partsListProvider, d.partsList
	d.mu.RUnlock()
	if provider != nil {
		return provider()
	}
	return append(make([]datatype.EndpointNumber, 0, len(static)), static...)
}

// Cluster ID, revision and attribute ids: the generated definition's
// (cluster/spec/descriptor, ADR 0013). The attribute list and the write
// statuses come from it as well; the lists' content is the topology's.
const (
	descriptorClusterID = descdef.ClusterID

	descriptorAttrDeviceTypeList = descdef.AttrDeviceTypeList
	descriptorAttrServerList     = descdef.AttrServerList
	descriptorAttrClientList     = descdef.AttrClientList
	descriptorAttrPartsList      = descdef.AttrPartsList
	descriptorAttrTagList        = descdef.AttrTagList
)

// descriptorInst is the definition bound to what the server serves: no
// feature, so TagList (conformance TAGLIST) is not served.
var descriptorInst = derived(descdef.Definition, specserver.Selection{})

// descriptorInstTagList is the definition with the TagList feature, for a
// Descriptor [Descriptor.EnableTagList] opted in.
var descriptorInstTagList = derived(descdef.Definition, specserver.Selection{Features: uint32(descdef.FeatureTagList)})

// ErrTagListNotEnabled is [Descriptor.AddTags] on a Descriptor without the
// TagList feature. Mirrors matter.js DescriptorServer.ts:124-126.
var ErrTagListNotEnabled = errors.New(`core: a descriptor without the feature "TagList" takes no tags`)

// ErrTagWithoutLabel is a manufacturer's tag — one whose MfgCode is not null —
// without a Label in a TagList ([CheckTagList]).
var ErrTagWithoutLabel = errors.New("core: a semantic tag with a manufacturer code needs a label")

// CheckTagList is [ErrTagWithoutLabel] when tags hold a manufacturer's tag
// whose Label is missing; a null one is there. A standard tag states its
// MfgCode null (spec.NullOf): the zero value of the field is manufacturer code
// 0. Core §7.19.2.46 requires the field; matter.js does not
// (support/models/src/local/semtag.ts:10-22 at 2fc8945be, LocalMatter,
// BD-Spec-Descriptor-ManufacturerTagLabel).
func CheckTagList(tags []descdef.Semtag) error {
	for _, t := range tags {
		if !t.MfgCode.Null && t.Label == nil {
			return fmt.Errorf("%w: MfgCode 0x%04X, namespace 0x%02X, tag 0x%02X (a standard tag has a null MfgCode)",
				ErrTagWithoutLabel, uint16(t.MfgCode.Value), uint8(t.NamespaceId), t.Tag)
		}
	}
	return nil
}

// errDescriptorReadOnly is returned for any write attempt — the
// Descriptor cluster has no writable attributes.
var errDescriptorReadOnly = spec.Errorf(contract.StatusUnsupportedWrite, "core: Descriptor is read-only")

// DescriptorConfig is a Descriptor server's static lists.
type DescriptorConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	if err := versiondef.Check(cfg.Version, "core.DescriptorConfig"); err != nil {
		return nil, err
	}
	deviceTypes, serverList, clientList, partsList := cfg.DeviceTypes, cfg.ServerList, cfg.ClientList, cfg.PartsList
	if len(deviceTypes) == 0 {
		return nil, errors.New("core: Descriptor requires at least one DeviceType entry")
	}
	inst, err := descriptorInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	instTagList, err := descriptorInstTagList.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	return &Descriptor{
		inst: inst, instTagList: instTagList,
		deviceTypes: dedupeDeviceTypes(deviceTypes),
		serverList:  append([]datatype.ClusterID(nil), serverList...),
		clientList:  append([]datatype.ClusterID(nil), clientList...),
		partsList:   append([]datatype.EndpointNumber(nil), partsList...),
	}, nil
}

// dedupeDeviceTypes returns a copy of deviceTypes in which every device
// type ID appears once, in the order of its first entry and at that
// entry's revision. Mirrors matter.js 2fc8945be packages/node/src/behaviors/
// descriptor/DescriptorServer.ts:91-111 (addDeviceTypes: `if
// (existingDeviceType.deviceType === newDeviceType.deviceType) continue
// nextInput` at :104-108 — the listed revision stays, :86-87). It catches a
// bridged endpoint whose host device type is BridgedNode itself, which
// endpoint.ClusterServers lists next to the BridgedNode entry it adds
// (descriptorDeviceTypes).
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
		// A controller takes the served clusters from this list. Mirrors
		// matter.js DescriptorServer.#serverList
		// (DescriptorServer.ts:275-284 at 2fc8945be): always derived from the set of
		// mounted behaviors, never hardcoded. The provider closure is
		// the go-fabric equivalent — set after endpoint composition
		// is complete so the list cannot drift from the actual mounted
		// cluster set.
		return d.serverIDs(ctx), true
	case descriptorAttrClientList:
		// Always return a non-nil slice: the attribute is a list, not nullable,
		// and matter.js's default is `[]`.
		out := make([]datatype.ClusterID, 0, len(d.clientList))
		out = append(out, d.clientList...)
		return out, true
	case descriptorAttrPartsList:
		return d.partIDs(), true
	case descriptorAttrTagList:
		d.mu.RLock()
		defer d.mu.RUnlock()
		if d.tagListOn {
			return cloneTags(d.tagList), true
		}
		// TagList (Matter 1.4 §9.5.6.5) is conformance "TAGLIST" —
		// it is there only with that feature in the
		// FeatureMap. Without [Descriptor.EnableTagList] FeatureMap is 0
		// and the attribute is reported as unsupported, as chip lists TagList
		// only when the endpoint has tags (DescriptorCluster.cpp:197-198 at
		// 043d5633). A TagList served without the feature made Apple Home
		// reject the Descriptor in this project's pairing runs (HAPErrorDomain
		// Code=14; notes/parity/by_design.md, L0-D04 and L4-TagList).
		// connectedhomeip's Matter.framework decodes the attribute at the pin
		// (src/darwin/Framework/CHIP/zap-generated/MTRAttributeTLVValueDecoder.mm:593),
		// so whether the finding, recorded 2026-05-12, still holds is not
		// measured.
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
		return d.instTagList
	}
	return d.inst
}

// EnableTagList selects the TagList feature and sets the initial TagList —
// matter.js DescriptorServer.with("TagList") with a tagList state. FeatureMap
// then carries TAGLIST and TagList is served. Without it neither is, which
// is the default ([Descriptor.MatterRead], TagList). It fails with
// [ErrTagWithoutLabel], the feature unchanged, for tags [CheckTagList] refuses.
func (d *Descriptor) EnableTagList(tags ...descdef.Semtag) error {
	if err := CheckTagList(tags); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tagListOn = true
	d.tagList = cloneTags(tags)
	return nil
}

// AddTags adds semantic tags to TagList. Manufacturer code, namespace and tag
// identify one, so each is listed once: given again, it only brings its label,
// and that only when the label is neither null nor missing. It fails with [ErrTagListNotEnabled] without the
// TagList feature and with [ErrTagWithoutLabel], no tag added, when the list
// would hold a manufacturer's tag without a label. Mirrors matter.js DescriptorServer.ts addTags (:122-147).
func (d *Descriptor) AddTags(tags ...descdef.Semtag) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.tagListOn {
		return ErrTagListNotEnabled
	}
	list := cloneTags(d.tagList)
next:
	for _, t := range tags {
		for i := range list {
			listed := &list[i]
			if listed.MfgCode == t.MfgCode && listed.NamespaceId == t.NamespaceId && listed.Tag == t.Tag {
				if t.Label != nil && !t.Label.Null && (listed.Label == nil || listed.Label.Null || listed.Label.Value != t.Label.Value) {
					listed.Label = &spec.Nullable[string]{Value: t.Label.Value}
				}
				continue next
			}
		}
		list = append(list, cloneTags([]descdef.Semtag{t})...)
	}
	if err := CheckTagList(list); err != nil {
		return err
	}
	d.tagList = list
	return nil
}

// cloneTags copies tags, labels included.
func cloneTags(tags []descdef.Semtag) []descdef.Semtag {
	out := make([]descdef.Semtag, len(tags))
	for i, t := range tags {
		out[i] = t.Clone() // the generated deep copy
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

// describeReportable lists what a subscription hears of: PartsList moves
// when the bridge adds or removes a bridged endpoint, ServerList with the
// mounted cluster set, and TagList — listed only with the feature, since an
// unserved attribute cannot be read back — with [Descriptor.AddTags].
// DeviceTypeList is fixed at construction and listed with them.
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
// Its Attributes name every served attribute, so a wildcard read or
// subscribe finds the whole cluster. A bridged endpoint without a Descriptor
// was observed to end Apple Home's pairing with HMMTRErrorDomain Code 9, "no
// topology" (docs/matter-ecosystem-observations.md).
//
// FeatureMap (0xFFFC) and ClusterRevision (0xFFFD) are included explicitly
// here in addition to being prepended by the dispatcher's global-attribute
// expansion (the attributesFor and synthesizeGlobalRead lists of
// endpoint/dispatcher.go). The explicit listing ensures that any
// Subscribe wildcard on a Descriptor cluster sees these attributes even if the
// dispatcher's global prepend behaviour changes.
// Mirrors chip src/app/clusters/descriptor/DescriptorCluster.cpp:207-221 (DescriptorCluster::ReadAttribute):
// FeatureMap carries the TagList bit only when the endpoint has semantic tags, 0 otherwise, and
// ClusterRevision is Descriptor::kRevision.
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
// `0:0x001D:0x0003` reads. A controller finds the node's endpoints through
// PartsList; an empty list is a node without any.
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
// endpoint composition completes) decides alone, and the advertised ServerList
// cannot drift from it.
//
// Mirrors matter.js DescriptorServer.#serverList
// (packages/node/src/behaviors/descriptor/DescriptorServer.ts:275-284 at 2fc8945be):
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
