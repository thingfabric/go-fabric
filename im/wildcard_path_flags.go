// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"math"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/readpass"
	"thingfabric.dev/go-fabric/schema"
)

// WildcardPathFlags is the bitmap of an AttributePathIB (Matter Core §8.9.2.5): each
// asks a wildcard expansion to skip a class of paths. Mirrors matter.js
// packages/types/src/globals/WildcardPathFlags.ts:18-58 (bit 3 is
// doNotUse).
type WildcardPathFlags uint32

// The bits of [WildcardPathFlags].
const (
	WildcardSkipRootNode                 WildcardPathFlags = 1 << 0
	WildcardSkipGlobalAttributes         WildcardPathFlags = 1 << 1
	WildcardSkipAttributeList            WildcardPathFlags = 1 << 2
	WildcardSkipCommandLists             WildcardPathFlags = 1 << 4
	WildcardSkipCustomElements           WildcardPathFlags = 1 << 5
	WildcardSkipFixedAttributes          WildcardPathFlags = 1 << 6
	WildcardSkipChangesOmittedAttributes WildcardPathFlags = 1 << 7
	WildcardSkipDiagnosticsClusters      WildcardPathFlags = 1 << 8
)

// The global attribute ids a WildcardPathFlags filter names.
const (
	globalGeneratedCommandList datatype.AttributeID = 0xFFF8
	globalAcceptedCommandList  datatype.AttributeID = 0xFFF9
	globalAttributeList        datatype.AttributeID = 0xFFFB
	globalFeatureMap           datatype.AttributeID = 0xFFFC
	globalClusterRevision      datatype.AttributeID = 0xFFFD
)

// The path of the version a WildcardFilterConfigurationVersion is judged
// against: ConfigurationVersion on the root endpoint.
const (
	basicInformationCluster           datatype.ClusterID   = 0x0028
	basicInfoConfigurationVersionAttr datatype.AttributeID = 0x0018
)

// ElementQualities are the model qualities a WildcardPathFlags filter judges
// that neither the path ids nor package schema carry: the Diagnostics (K)
// quality of a cluster and the Fixed (F) quality of an attribute. Every
// [Dispatcher] answers them for the clusters it serves, so a filter cannot
// lose one. The Changes Omitted (C) quality is [schema.VersionProfile.AttributeChangesOmitted],
// and the five global attributes are Fixed without asking.
type ElementQualities interface {
	DiagnosticsCluster(cluster datatype.ClusterID) bool
	AttributeFixed(cluster datatype.ClusterID, attribute datatype.AttributeID) bool
	// Version is the node's Matter version, whose model says which
	// attributes are Changes Omitted.
	Version() *schema.VersionProfile
}

// ApplyWildcardPathFlags drops from results — the expansion of the request
// path — every path its WildcardPathFlags skip. A concrete path, a path
// without flags and a path whose WildcardFilterConfigurationVersion is
// older than the node's ConfigurationVersion return results unchanged.
//
// Mirrors matter.js packages/protocol/src/action/server/
// AttributeReadResponse.ts:149-197 (addWildcard: the flags apply to a
// wildcard path only, and not once the configuration changed past the
// filter version — an omitted filter or 0xFFFFFFFF is current) with the
// per-level skips of readEndpointForWildcard (:322-325),
// readClusterForWildcard (:356-359) and readAttributeForWildcard
// (:404-406), and the flags each level carries from
// packages/node/src/node/integration/ProtocolService.ts:249 (endpoint 0),
// :429-432 (Diagnostics cluster, custom cluster) and :475-500 (the global
// lists, custom, Fixed and Changes Omitted attributes), all at 2fc8945be.
func ApplyWildcardPathFlags(ctx context.Context, d Dispatcher, subject contract.Subject, path ConcreteAttributePath, results []ReadResult) []ReadResult {
	filter := wildcardFilterOf(ctx, d, subject, path)
	if filter.flags == 0 {
		return results
	}
	kept := make([]ReadResult, 0, len(results))
	for _, r := range results {
		if !filter.skips(r.Path) {
			kept = append(kept, r)
		}
	}
	return kept
}

// WildcardPathFlagsSkip reports whether the WildcardPathFlags of the
// request path skip the concrete path — the test [ApplyWildcardPathFlags]
// applies to each result, for a caller that holds a concrete path already
// (a subscription's changed attribute).
func WildcardPathFlagsSkip(ctx context.Context, d Dispatcher, subject contract.Subject, request, concrete ConcreteAttributePath) bool {
	return wildcardFilterOf(ctx, d, subject, request).skips(concrete)
}

// wildcardFilter is what the WildcardPathFlags of one request path leave out;
// without flags, nothing.
type wildcardFilter struct {
	flags     WildcardPathFlags
	qualities ElementQualities
}

// wildcardFilterOf is the filter of path's expansion. Only a wildcard path has
// one, and only while the version it was made for is the node's
// ConfigurationVersion or a later one: a node that changed since shows all it
// has.
func wildcardFilterOf(ctx context.Context, d Dispatcher, subject contract.Subject, path ConcreteAttributePath) wildcardFilter {
	filter := wildcardFilter{flags: path.WildcardPathFlags, qualities: d}
	versioned := path.HasWildcardFilterConfigurationVersion && path.WildcardFilterConfigurationVersion != math.MaxUint32
	switch {
	case filter.flags == 0, isConcreteAttributePath(path),
		versioned && path.WildcardFilterConfigurationVersion < configurationVersion(ctx, d, subject):
		return wildcardFilter{}
	}
	return filter
}

// configurationVersion is the root endpoint's BasicInformation
// ConfigurationVersion, a uint32, as subject reads it, 0 when it does not. It
// is the node's own question: a reader that holds BasicInformation at its
// version ([readpass.WithHeld]) does not leave it unanswered.
func configurationVersion(ctx context.Context, d Dispatcher, subject contract.Subject) uint32 {
	results := d.Read(readpass.WithHeld(ctx, nil), subject, ConcreteAttributePath{
		Cluster: basicInformationCluster, Attribute: basicInfoConfigurationVersionAttr,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	})
	if len(results) == 0 || results[0].Status != contract.StatusSuccess {
		return 0
	}
	version, _ := results[0].Value.Value.(uint32)
	return version
}

// skips reports whether the filter leaves the concrete path p out.
func (f wildcardFilter) skips(p ConcreteAttributePath) bool {
	return slices.ContainsFunc(wildcardSkips, func(s wildcardSkip) bool {
		return f.flags&s.flag != 0 && s.covers(f.qualities, p)
	})
}

// wildcardSkip is the class of paths one flag skips.
type wildcardSkip struct {
	flag   WildcardPathFlags
	covers func(q ElementQualities, p ConcreteAttributePath) bool
}

// wildcardSkips are the classes of the flags. The global attributes' flag means
// the three lists, not FeatureMap and ClusterRevision, as matter.js gives it
// (packages/node/src/node/integration/ProtocolService.ts:477-486 at 2fc8945be).
var wildcardSkips = []wildcardSkip{
	{WildcardSkipRootNode, func(_ ElementQualities, p ConcreteAttributePath) bool { return p.Endpoint == 0 }},
	{WildcardSkipGlobalAttributes, func(_ ElementQualities, p ConcreteAttributePath) bool {
		return p.Attribute == globalAttributeList || isCommandList(p.Attribute)
	}},
	{WildcardSkipAttributeList, func(_ ElementQualities, p ConcreteAttributePath) bool { return p.Attribute == globalAttributeList }},
	{WildcardSkipCommandLists, func(_ ElementQualities, p ConcreteAttributePath) bool { return isCommandList(p.Attribute) }},
	{WildcardSkipCustomElements, func(_ ElementQualities, p ConcreteAttributePath) bool {
		return p.Cluster>>16 != 0 || p.Attribute>>16 != 0
	}},
	{WildcardSkipFixedAttributes, func(q ElementQualities, p ConcreteAttributePath) bool {
		return isCommandList(p.Attribute) || p.Attribute == globalAttributeList || p.Attribute == globalFeatureMap ||
			p.Attribute == globalClusterRevision || q.AttributeFixed(p.Cluster, p.Attribute)
	}},
	{WildcardSkipChangesOmittedAttributes, func(q ElementQualities, p ConcreteAttributePath) bool {
		return q.Version().AttributeChangesOmitted(p.Cluster, p.Attribute)
	}},
	{WildcardSkipDiagnosticsClusters, func(q ElementQualities, p ConcreteAttributePath) bool { return q.DiagnosticsCluster(p.Cluster) }},
}

func isCommandList(id datatype.AttributeID) bool {
	return id == globalGeneratedCommandList || id == globalAcceptedCommandList
}
