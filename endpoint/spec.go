// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"strings"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/schema"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/contract"
)

// AvailabilityProbe reports whether the source behind a bridged
// endpoint is reachable right now.
//
// It is a probe rather than a captured bool because the cluster
// surface is rebuilt on every dispatch and re-reads it there: a source
// that dies between two assemblies must stop advertising
// Reachable=true, and a topology-time snapshot cannot express that.
// [Topology] assembly still records one reading into
// [Endpoint.Reachable] so a commissioner that never subscribes sees
// the state the topology was built with. nil means "always reachable",
// which is what an endpoint with no live source (the root and the
// aggregator) needs.
type AvailabilityProbe func() bool

// Spec is one bridged endpoint as its owner describes it: the
// assembly input for [Assembler.Assemble].
//
// It is deliberately flat and free of any device-model type. The
// caller walks whatever tree it has, decides what deserves an
// endpoint, resolves the operator-facing strings through its own
// naming authority and hands the result over as values. Everything the assembly then does — endpoint-id allocation
// and persistence, the three-tier root/aggregator scaffolding, the
// per-endpoint state that must survive a reassembly, the cluster
// surface — depends on nothing but the fields below.
type Spec struct {
	// StableKey identifies the source across reassemblies and daemon
	// restarts. It is the owner's persisted endpoint-identity key, so
	// it decides which endpoint id the endpoint gets back, which
	// per-endpoint state it reuses, and which UniqueID it publishes.
	// Two specs must never share one key. See [SourceKey] for the
	// stability the rendering owes a paired controller.
	StableKey SourceKey
	// DeviceKey names the physical device this endpoint belongs to
	// ([DeviceKey]): the endpoints of one device share it, and a
	// device-level operation reaches all of them. It never reaches the
	// wire. The zero value makes the endpoint a device of its own.
	DeviceKey DeviceKey
	// DeviceType is the Matter Device Type ID the endpoint advertises
	// as its primary type (e.g. 0x010A OnOffPlugInUnit).
	DeviceType datatype.DeviceTypeID
	// VendorName is the bridged device's manufacturer, served as its
	// BridgedDeviceBasicInformation VendorName as stated; one beyond the
	// attribute's constraint refuses the assembly. The vendor is the host's
	// knowledge, never the module's: empty serves no VendorName.
	VendorName string
	// BridgedBasicInformation is what the host states of the bridged
	// device's BridgedDeviceBasicInformation (the typed declaration's
	// Initial, device.New): an attribute it sets is served with that
	// value, 0 and the empty string included. VendorName, VendorID, ProductName, ProductID, ProductLabel
	// and SerialNumber are served only when stated — the module derives
	// none of them — and NodeLabel only when stated here or as FriendlyName or a host name.
	// Reachable and ConfigurationVersion stay the assembler's.
	//
	// UniqueId is the device's own identifier where it has one, such as a
	// Matter device's behind the bridge: 1 to 32 bytes, and no other
	// bridged endpoint's of the node ([ErrUniqueIDShared]). nil serves a
	// hash of StableKey, the same after every restart. The value holds for
	// the endpoint's life: another one under the same StableKey is a new
	// instance ([Spec.Instance]), of the endpoint and of its Parts. A part
	// serves none; one it states is not read.
	BridgedBasicInformation bdbidef.Patch
	// FriendlyName is the finished BridgedDeviceBasicInformation
	// NodeLabel. The assembly caps it at the Matter 32-byte maximum but
	// never derives it — naming is the owner's authority.
	FriendlyName string
	// Availability probes the source's live reachability. nil reads as
	// permanently reachable.
	Availability AvailabilityProbe
	// DeviceGate is the host's rule for the requests to the stack's servers of the
	// endpoint that have to reach the device (RecallScene, Identify; the type's
	// comment lists them), in place of the default: nil refuses them with FAILURE
	// while the endpoint is not Reachable. A host sets one that can tell better
	// than Reachable does, or that wants them to run anyway for a device that hears
	// them later. A part without one takes that of the endpoint it is a part of,
	// whose Reachable stands for the whole device.
	DeviceGate contract.DeviceGate
	// Source is the rich-model implementation of the endpoint's cluster
	// surface. nil for measurement-only endpoints, which carry
	// Measurement instead.
	Source contract.EndpointSource
	// Measurement is set on sensor endpoints assembled from a
	// measurement source. nil otherwise. With Source also set, the
	// clusters it materialises follow the source's own.
	Measurement contract.MeasurementSource
	// NodeLabel is a BridgedDeviceBasicInformation NodeLabel a controller
	// wrote in an earlier run and the host persisted through
	// [Config.Persistence]. Empty serves FriendlyName until a
	// controller writes one.
	NodeLabel string
	// ConfigurationVersion is the bridged device's
	// BridgedDeviceBasicInformation ConfigurationVersion as the host last
	// persisted it ([Endpoint.IncreaseConfigurationVersion] returns each new
	// value). Zero serves 1. The version may never decrease, so a host that
	// raises it keeps it across restarts — matter.js persists it as state.
	ConfigurationVersion uint32
	// PowerSource carries a battery reading to be served by the
	// PowerSource cluster (0x002F) on this endpoint. At most one
	// endpoint per physical device sets it — see the assembly's
	// power-source placement rule.
	PowerSource contract.MeasurementSource
	// DeviceConditions are the device-type conditions the host states for
	// the endpoint ([Endpoint.DeviceConditions]); nil states none.
	DeviceConditions []string
	// DeviceTypes are further device types the endpoint lists in its
	// Descriptor DeviceTypeList after DeviceType and before BridgedNode
	// ([Endpoint.DeviceTypes]); nil lists none.
	DeviceTypes []datatype.DeviceTypeID
	// Tags are the semantic tags the endpoint's Descriptor serves in
	// TagList ([Endpoint.Tags]); nil leaves the TagList feature off. A
	// manufacturer's tag without a Label refuses the assembly (cluster/core
	// CheckTagList).
	Tags []descdef.Semtag
	// ClientClusters are the client clusters the endpoint declares: the
	// Descriptor's ClientList, as matter.js MutableEndpoint.ts:53-61
	// registers a type's mandatory client clusters and
	// DescriptorServer.ts:290-296 lists them. nil declares none.
	ClientClusters []datatype.ClusterID
	// OptIn names the stack-mounted optional server clusters the endpoint
	// opts into: Groups (0x0004) and ScenesManagement (0x0062), which the
	// assembler mounts where the device type mandates them and, with this,
	// where the device type allows them as optional — matter.js's
	// `MutableEndpoint.with(GroupsServer)` adds a behavior to any endpoint
	// type (packages/node/src/endpoint/type/MutableEndpoint.ts:95-112). An
	// id the device type does not allow as a server cluster, and any other
	// id, is ignored. nil opts into nothing.
	OptIn []datatype.ClusterID
	// Parts are the endpoint's child endpoints — matter.js Endpoint
	// `parts` — such as the PowerSource (0x0011) component a SmokeCoAlarm
	// requires (matter.js examples/device-smoke-co-alarm). Each part is an
	// endpoint of its own: its StableKey (unique like any other) persists
	// its number, it sits in this endpoint's Descriptor PartsList and in
	// the Aggregator's full-family one, and its ParentEndpoint is this
	// endpoint. A part is a component, not a bridged node: its Descriptor
	// lists its DeviceType alone, it serves no BridgedDeviceBasicInformation,
	// and Identify only when its device type mandates it. Parts may carry
	// parts; FriendlyName, VendorName, NodeLabel and ConfigurationVersion
	// of a part are not served.
	Parts []Spec
	// Instance names the host's object behind StableKey — compared with
	// == against the last Instance that was set for the key by an
	// assembly that succeeded (a failed one sets none). When it
	// differs, the endpoint is a new instance under the key, as matter.js
	// closes an endpoint and adds another under the same id: every one of
	// its clusters starts at a new random DataVersion (matter.js
	// packages/node/src/behavior/state/managed/Datasource.ts:763 at
	// 2fc8945be) and the bridge reports every readable attribute but the
	// changes-omitted ones to the running subscriptions
	// (packages/node/src/node/integration/
	// ProtocolService.ts:290-296). What a controller wrote under the key
	// — the NodeLabel, the scene table, the Binding, a running Identify —
	// and the ConfigurationVersion stay with the key and the new instance
	// serves them (issue #589). A part without an Instance of its own takes
	// its parent's. nil — or a value that cannot be compared — names no
	// instance: the endpoint keeps its DataVersions across every assembly,
	// unless its UniqueID changes, which makes a new instance by itself.
	// node's Aggregator sets it for every endpoint it holds.
	Instance any
	// IdentifyType is the IdentifyType the endpoint's Identify server
	// serves: how the device identifies itself when a controller asks it
	// to (the typed declaration's Initial, device.New). The zero value is
	// None, matter.js's default (IdentifyServer.ts:36-39 at 2fc8945be); a
	// value outside IdentifyTypeEnum refuses the assembly. The type is the
	// host's knowledge, never the module's. An assembly that states
	// another type for the key is served, once committed, by a new
	// Identify server, which ends a running countdown.
	IdentifyType identifydef.IdentifyTypeEnum
}

// ComposeNodeLabel appends the parameter suffix to the base label and
// caps the result at the Matter NodeLabel maximum. Over-long inputs
// lose the suffix first, then the tail of the base label.
//
// Exported for the owner that fills [Spec.FriendlyName]: the suffix
// convention and the 32-byte cap are Matter's, so a caller composing a
// label must not re-derive either of them.
func ComposeNodeLabel(p *schema.VersionProfile, base, suffix string) string {
	if suffix != "" {
		base = strings.TrimSpace(base + " (" + suffix + ")")
	}
	return truncateLabel(p, base)
}

// labelMaxBytes is the Matter maximum length of the
// BridgedDeviceBasicInformation strings the assembly fills — NodeLabel and
// VendorName, both "max 32" — 32 utf-8 BYTES, not 32 codepoints (Matter
// Core §11.1.5.6). It is the generated definition's NodeLabel constraint
// (matter.js packages/model/src/standard/elements/basic-information.element.ts:36,
// constraint "max 32", which BridgedDeviceBasicInformation's NodeLabel
// inherits), not a literal of this package.
func labelMaxBytes(p *schema.VersionProfile) int {
	return int(bdbidef.Definition(p).Attribute(bdbidef.AttrNodeLabel).Constraint.Max.Int)
}

// truncateLabel caps s at [labelMaxBytes], snapping back to a rune
// boundary so a multi-byte codepoint is never cut in half.
func truncateLabel(p *schema.VersionProfile, s string) string {
	limit := labelMaxBytes(p)
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && (s[cut]&0xC0) == 0x80 { //nolint:revive // continuation byte
		cut--
	}
	return s[:cut]
}
