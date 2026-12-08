// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
	"fmt"
	"log/slog"
	"unsafe"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// DefaultMaxImageBytesPerNode is the image quota of a node when none is
// configured ([RegistryConfig].MaxImageBytesPerNode): the bytes one node's
// image is charged — its attribute values in their stored form and, for
// each endpoint, cluster, attribute and TLV element, what the entry holds
// in memory (imageEndpointBytes and its siblings) — so that it bounds the
// image's heap and its store's rows, not only the values' bytes. Module's
// own (review II, R2-P3-ctl-dev-02, owner decision 54; R2-P3-dr-ctl-02):
// matter.js bounds neither what a peer's reports store nor their sum
// (ClientStructure.ts:568-610, :1147-1193 at db021da0). The value is
// chosen (decision 59), sixteen times the 2 MiB report bound of then;
// since decision 220 interaction.DefaultMaxReportBytesPerSession is
// 16 MiB of charged memory, half of this quota.
const DefaultMaxImageBytesPerNode = 32 << 20

// What the image charges towards a node's quota beside a value's stored
// bytes (review II, R2-P3-dr-ctl-02): each entry costs what it holds in
// memory, so the quota bounds the image's heap — within a factor of two,
// measured by TestImageQuotaBoundsMemoryAndRows for one-byte values under
// fresh attribute, cluster and endpoint ids and for lists of one-byte
// elements — and the store's rows: an attribute is one row of the
// store's values, a cluster one row of its versions, each charged at
// least its entry's bytes.
const (
	// imageElementBytes is one TLV element of a value, the value itself
	// and every member of a list or structure in it: one spec.Node in the
	// image (unsafe.Sizeof, 112 bytes on a 64-bit platform).
	imageElementBytes = int(unsafe.Sizeof(spec.Node{}))
	// imageAttributeBytes is one attribute beside its value's elements:
	// its slots in the cache's values map (a uint32 key and a spec.Node)
	// and sizes map (a uint32 key and an int), unsafe.Sizeof of each, 136
	// bytes on a 64-bit platform. The maps' spare slots are not charged.
	imageAttributeBytes = int(unsafe.Sizeof(struct {
		k uint32
		v spec.Node
	}{}) + unsafe.Sizeof(struct {
		k uint32
		v int
	}{}))
	// imageClusterBytes is one cluster beside its attributes: the Cluster
	// (184 bytes), its cache (72) and the first slot groups of the cache's
	// maps. Measured with TestImageQuotaBoundsMemoryAndRows before the
	// charges (darwin/arm64, go1.27.4): a fresh cluster holding one one-byte
	// value took 1844 heap bytes, a fresh attribute 239, so 1605; rounded
	// up to 2 KiB.
	imageClusterBytes = 2 << 10
	// imageEndpointBytes is one endpoint beside its clusters: the Endpoint
	// (112 bytes), its slot in the structure's map and its own cluster
	// map. Measured as above: a fresh endpoint with one such cluster took
	// 2147 heap bytes, 303 beyond the cluster's; rounded up to 512.
	imageEndpointBytes = 512
)

// quota is the node's image quota.
func (s *structure) quota() int {
	if s.maxImageBytes <= 0 {
		return DefaultMaxImageBytesPerNode
	}
	return s.maxImageBytes
}

// imageBytes is what the image is charged towards the quota: every
// endpoint and cluster of it and each attribute's charge ([valueCharge]);
// the node's own settings, record, ICD and onboarding entries are no
// cluster of the image and do not count.
func (s *structure) imageBytes() int { return s.bytes }

// checkImageTotal makes admit check the running total against the
// structure's sum (recountImageBytes) and panic on a difference: the
// package's tests set it, so each of them holds the total's invariant
// (review II, N3-finimg-3). Off in production.
var checkImageTotal = false

// recountImageBytes is imageBytes summed from the structure.
func (s *structure) recountImageBytes() int {
	total := 0
	for _, ep := range s.endpoints {
		total += imageEndpointBytes
		for _, c := range ep.clusters {
			total += imageClusterBytes + c.cache.bytes
		}
	}
	return total
}

// valueCharge is what an attribute holding n is charged: the stored bytes
// of n, one imageElementBytes per TLV element of it and the attribute's
// own imageAttributeBytes.
func valueCharge(n spec.Node) int {
	return valueSize(n) + elements(n)*imageElementBytes + imageAttributeBytes
}

// elements is the number of TLV elements of n, n among them.
func elements(n spec.Node) int {
	count := 1
	for i := range n.Children {
		count += elements(n.Children[i])
	}
	return count
}

// storedValueCharge is valueCharge of a stored value b: its bytes, the
// elements its encoding holds as far as it decodes, at least one, and the
// attribute.
func storedValueCharge(b []byte) int {
	count := 0
	dec := tlv.NewDecoder(b)
	for dec.Remaining() > 0 {
		el, err := dec.Next()
		if err != nil {
			break
		}
		if !el.IsEndContainer {
			count++
		}
	}
	return len(b) + max(count, 1)*imageElementBytes + imageAttributeBytes
}

// descriptorList reads a Descriptor list of one endpoint.
type descriptorList func(ep datatype.EndpointNumber, attr datatype.AttributeID) (spec.Node, bool)

// structureNames is what the peer's structure names: endpoint 0 and every
// endpoint reached from it through PartsLists, each visited once, with
// every cluster on it.
func structureNames(list descriptorList) func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	named := map[datatype.EndpointNumber]bool{0: true}
	queue := []uint16{0}
	for len(queue) > 0 {
		ep := queue[0]
		queue = queue[1:]
		parts, ok := list(datatype.EndpointNumber(ep), descriptor.AttrPartsList)
		if !ok {
			continue
		}
		for _, e := range parts.Children {
			// EndpointNumber.isValid, 0 to 0xFFFE, as synchronizePartsList.
			if !isUint(e) || e.El.Uint > 0xFFFE || named[datatype.EndpointNumber(e.El.Uint)] {
				continue
			}
			named[datatype.EndpointNumber(e.El.Uint)] = true
			queue = append(queue, uint16(e.El.Uint))
		}
	}
	return func(ep datatype.EndpointNumber, _ datatype.ClusterID) bool { return named[ep] }
}

// admit is the attribute data of r the image takes (review II,
// R2-P3-ctl-dev-02, owner decision 54; module's own, matter.js stores
// every path a report names, ClientStructure.ts:582-624 at b25ed960):
//
//   - a path the peer's structure names ([structureNames], judged on the
//     report's own Descriptor lists where it carries them, else the
//     image's, so a priming report keeps the data that precedes its
//     Descriptor), a path of an endpoint that describes itself — the
//     report carries its Descriptor DeviceTypeList or PartsList, or the
//     image holds one ([structure.reportedLists]) — or a path the request
//     asked for ([scope].asks, and per attribute [scope].asksAttribute);
//     any other is dropped, logged once per node;
//   - a report whose kept values would raise the image above the node's
//     quota, and above its present size, is refused whole: nothing of it
//     is applied, logged once per node.
//
// The self-described endpoint is owner decision 342, which narrows decision
// 54 as decision 57 did: it is the evidence matter.js takes to treat an
// endpoint a PartsList names as existing (ClientStructure.ts:1503,
// :1513-1515 at b25ed960, #findEndpointsOnTheNode and
// #hasReportedDescriptorList), so an aggregator and its devices reported
// before the root's PartsList names the aggregator are kept and placed once
// it does (097e5a8da). The quota stays the memory bound.
//
// A report whose fabric filter differs from the cache's stores nothing
// (mutateAttribute) and is returned as it is.
func (s *structure) admit(sc scope, r *Report) []AttributeData {
	if len(r.Attributes) == 0 || s.cacheFabricFiltered() != sc.fabricFiltered {
		return r.Attributes
	}
	reported, described := reportedDescriptorLists(r)
	names := structureNames(func(ep datatype.EndpointNumber, attr datatype.AttributeID) (spec.Node, bool) {
		if v, ok := reported[ep][attr]; ok {
			return v, true
		}
		if e := s.endpoints[ep]; e != nil {
			if d := e.clusters[descriptor.ClusterID]; d != nil {
				if v, ok := d.cache.values[attr]; ok && isList(v) {
					return v, true
				}
			}
		}
		return spec.Node{}, false
	})
	type place = imagePlace
	type key struct {
		place
		attr datatype.AttributeID
	}
	decided := map[place]bool{}
	sizes := map[key]int{}
	kept := make([]AttributeData, 0, len(r.Attributes))
	for i := range r.Attributes {
		a := &r.Attributes[i]
		at := place{a.Path.Endpoint, a.Path.Cluster}
		keep, ok := decided[at]
		if !ok {
			keep = sc.asks(at.ep, at.cluster) || names(at.ep, at.cluster) || described[at.ep] || s.hasReportedDescriptorList(at.ep)
			decided[at] = keep
		}
		if !keep && !sc.asksAttribute(a.Path.Attribute) {
			if !s.droppedLogged {
				s.droppedLogged = true
				s.log.Warn("matter.controller.client.report_path_dropped", slog.Int("endpoint", int(at.ep)),
					slog.Uint64("cluster", uint64(at.cluster)), slog.Uint64("attribute", uint64(a.Path.Attribute)),
					slog.String("reason", "the peer's structure does not name the path and the request did not ask for it; further paths of the node are dropped without a log line"))
			}
			continue
		}
		kept = append(kept, *a)
		sizes[key{at, a.Path.Attribute}] = valueCharge(a.Value)
	}
	before := s.imageBytes()
	if checkImageTotal {
		if sum := s.recountImageBytes(); sum != before {
			panic(fmt.Sprintf("client: the image's running total %d differs from its structure's %d", before, sum))
		}
	}
	after := before
	newEndpoints, newClusters := map[datatype.EndpointNumber]bool{}, map[place]bool{}
	for k, size := range sizes {
		e := s.endpoints[k.ep]
		switch {
		case e == nil:
			newEndpoints[k.ep] = true
			newClusters[k.place] = true
		case e.clusters[k.cluster] == nil:
			newClusters[k.place] = true
		default:
			after -= e.clusters[k.cluster].cache.sizes[k.attr]
		}
		after += size
	}
	s.chargeDescriptorLists(kept, newEndpoints, newClusters)
	after += len(newEndpoints)*imageEndpointBytes + len(newClusters)*imageClusterBytes
	if quota := s.quota(); after > quota && after > before {
		if !s.quotaLogged {
			s.quotaLogged = true
			s.log.Warn("matter.controller.client.image_quota_reached", slog.Int("bytes", before),
				slog.Int("total", after), slog.Int("max_bytes", quota),
				slog.String("reason", "the report's values would raise the node's image above its quota; the report is not applied, and further refusals of the node are not logged"))
		}
		return nil
	}
	return kept
}

// reportedDescriptorLists reads r's Descriptor data for admit: the
// PartsLists it carries, per endpoint, and the endpoints that describe
// themselves in it — it carries their DeviceTypeList or PartsList (owner
// decision 342).
func reportedDescriptorLists(r *Report) (reported map[datatype.EndpointNumber]map[datatype.AttributeID]spec.Node, described map[datatype.EndpointNumber]bool) {
	reported, described = map[datatype.EndpointNumber]map[datatype.AttributeID]spec.Node{}, map[datatype.EndpointNumber]bool{}
	for i := range r.Attributes {
		a := &r.Attributes[i]
		p := a.Path
		if p.Cluster != descriptor.ClusterID {
			continue
		}
		if p.Attribute == descriptor.AttrDeviceTypeList || p.Attribute == descriptor.AttrPartsList {
			described[p.Endpoint] = true
		}
		if p.Attribute != descriptor.AttrPartsList || !isList(a.Value) {
			continue
		}
		if reported[p.Endpoint] == nil {
			reported[p.Endpoint] = map[datatype.AttributeID]spec.Node{}
		}
		reported[p.Endpoint][p.Attribute] = a.Value
	}
	return reported, described
}

// imagePlace is a cluster of an endpoint, as admit charges it.
type imagePlace struct {
	ep      datatype.EndpointNumber
	cluster datatype.ClusterID
}

// chargeDescriptorLists adds to newEndpoints and newClusters what the
// Descriptor lists of kept would create. synchronizeServerList creates a
// cluster, with its cache, for every id a ServerList names,
// synchronizePartsList an endpoint for every part a PartsList names; the
// image charges them once they exist, so admit's projection charges them
// now — what a reported list would create, not only what the report
// carries values for (review II, R2-P6-bound-2351, owner decision 54).
// The structure code that creates them stays as it is.
func (s *structure) chargeDescriptorLists(kept []AttributeData, newEndpoints map[datatype.EndpointNumber]bool, newClusters map[imagePlace]bool) {
	for i := range kept {
		a := &kept[i]
		if a.Path.Cluster != descriptor.ClusterID || !isList(a.Value) {
			continue
		}
		ep := a.Path.Endpoint
		switch a.Path.Attribute {
		case descriptor.AttrServerList:
			e := s.endpoints[ep]
			if e == nil {
				newEndpoints[ep] = true
			}
			for _, c := range a.Value.Children {
				if !isUint(c) || c.El.Uint > 0xFFFF_FFFF {
					continue
				}
				if at := (imagePlace{ep, datatype.ClusterID(c.El.Uint)}); e == nil || e.clusters[at.cluster] == nil {
					newClusters[at] = true
				}
			}
		case descriptor.AttrPartsList:
			for _, c := range a.Value.Children {
				// EndpointNumber.isValid, 0 to 0xFFFE, as synchronizePartsList;
				// the root and the endpoint itself are no parts there.
				if !isUint(c) || c.El.Uint > 0xFFFE || c.El.Uint == 0 || c.El.Uint == uint64(ep) {
					continue
				}
				if part := datatype.EndpointNumber(c.El.Uint); s.endpoints[part] == nil {
					newEndpoints[part] = true
				}
			}
		}
	}
}

// privateCluster is one of the node's own entries the store keeps on
// endpoint 0 beside the image (settings, record, ICD, onboarding).
func privateCluster(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	return ep == 0 && (cluster == settingsCluster || cluster == recordCluster || cluster == icdCluster || cluster == onboardingCluster)
}

// storedImageBytes is what the image stored is charged, as
// [structure.imageBytes] charges the image it loads into, the node's own
// entries aside.
func storedImageBytes(stored []StoredEndpoint) int {
	total := 0
	for _, se := range stored {
		endpoint := 0
		for _, sc := range se.Clusters {
			if privateCluster(se.Number, sc.ID) {
				continue
			}
			endpoint = imageEndpointBytes
			total += imageClusterBytes
			for _, b := range sc.Values {
				total += storedValueCharge(b)
			}
		}
		total += endpoint
	}
	return total
}

// cutBackStored is stored without what the structure the stored
// Descriptors describe does not name, when the stored image exceeds the
// quota: an image an earlier version stored beyond it loads, cut back by
// the rule a report meets ([structure.admit]; no request asks for
// anything here). What is dropped is erased from the store. The node's own
// entries on endpoint 0 stay. An image still above the quota loads too; a
// report that would grow it is refused.
func (s *structure) cutBackStored(stored []StoredEndpoint) []StoredEndpoint {
	total, quota := storedImageBytes(stored), s.quota()
	if total <= quota {
		return stored
	}
	lists := map[datatype.EndpointNumber]map[datatype.AttributeID][]byte{}
	for _, se := range stored {
		for _, sc := range se.Clusters {
			if sc.ID == descriptor.ClusterID {
				lists[se.Number] = sc.Values
			}
		}
	}
	names := structureNames(func(ep datatype.EndpointNumber, attr datatype.AttributeID) (spec.Node, bool) {
		b, ok := lists[ep][attr]
		if !ok {
			return spec.Node{}, false
		}
		v, err := decodeValue(b)
		if err != nil || !isList(v) {
			return spec.Node{}, false
		}
		return v, true
	})
	out := make([]StoredEndpoint, 0, len(stored))
	dropped := 0
	for _, se := range stored {
		keep := StoredEndpoint{Number: se.Number}
		var cut []datatype.ClusterID
		for _, sc := range se.Clusters {
			if privateCluster(se.Number, sc.ID) || names(se.Number, sc.ID) {
				keep.Clusters = append(keep.Clusters, sc)
			} else {
				cut = append(cut, sc.ID)
			}
		}
		dropped += len(cut)
		// Only what is cut is erased. An endpoint whose every stored
		// cluster is cut goes whole; endpoint 0, always named, never does:
		// the store keeps the node's record, ICD and onboarding entries
		// there, which New took out of stored before (node.go).
		whole := len(keep.Clusters) == 0 && len(cut) > 0 && se.Number != 0
		s.eraseStored(se.Number, cut, whole)
		if whole {
			continue
		}
		out = append(out, keep)
	}
	// A cut that dropped nothing is no cut: the image loads above its
	// quota as it is, and a report that would grow it is refused (and
	// logged) as at any other time (review II, N3-finimg-1).
	if dropped > 0 {
		s.log.Warn("matter.controller.client.image_cut_at_load", slog.Int("bytes", total), slog.Int("trimmed_bytes", total-storedImageBytes(out)),
			slog.Int("max_bytes", quota), slog.Int("dropped", dropped),
			slog.String("reason", "the stored image exceeds the node's quota; what the node's structure does not name is dropped from the image and the store"))
	}
	return out
}

// eraseStored erases clusters of endpoint ep from the store, or with whole
// the endpoint; a failure is logged.
func (s *structure) eraseStored(ep datatype.EndpointNumber, clusters []datatype.ClusterID, whole bool) {
	if whole {
		if err := s.p.store.EraseEndpoint(ownStoreIO(), s.p.nodeID, ep); err != nil {
			s.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(ep)), slog.Any("err", err))
		}
		return
	}
	for _, id := range clusters {
		if err := s.p.store.EraseCluster(ownStoreIO(), s.p.nodeID, ep, id); err != nil {
			s.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(ep)),
				slog.Uint64("cluster", uint64(id)), slog.Any("err", err))
		}
	}
}
