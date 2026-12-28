// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// origin is the interaction a report belongs to, as [structure.mutate] needs
// to know it.
type origin struct {
	// epoch is the one the interaction began in, nil for the current one.
	epoch *epoch
	// subscription marks a subscription's report; any other is a read's
	// answer.
	subscription bool
	// image is, for a read, the structure it began on, and reports how many
	// subscription reports that had taken in when the request left
	// ([Node.beginRead]). The answer goes into no other image: [Node.Erase]
	// makes a new one.
	image   *structure
	reports uint64
}

// place is what a stamp is of: an attribute, or a whole cluster or endpoint
// that left the image.
type place struct {
	ep        datatype.EndpointNumber
	cluster   datatype.ClusterID
	attribute datatype.AttributeID
	extent    placeExtent
}

// placeExtent says how much of the peer a [place] is.
type placeExtent uint8

const (
	extentAttribute placeExtent = iota
	extentCluster
	extentEndpoint
)

// reportStamps keeps a read's answer from undoing a subscription report that
// overtook it. A report is applied inside its exchange and a read's answer
// when the read returns, so the answer can state a value older than the one a
// report has brought since the request left. Each report applied gets the
// next number and leaves it on the attributes it touches, and on the clusters
// and endpoints it removes; what carries a higher number than the read noted
// at its start stays as the report left it. DataVersions are not compared: a
// peer that restarted may count from anywhere
// (BD-Matter-ClientCache-ReportBeforeRead).
//
// Stamps exist only for the reads under way: without one nothing is stamped,
// and a read that ends takes along those no other read needs. They are kept
// apart from the caches because the stamp of a removed cluster has to outlive
// it. Guarded by the node's lock.
type reportStamps struct {
	// applied counts the subscription reports the image took in.
	applied uint64
	// current is the stamp of the report being applied, 0 outside one.
	current uint64
	at      map[place]uint64
	reads   map[*origin]struct{}
}

// beginRead notes that a read's request leaves now. s and e are the image and
// the epoch its version filters were made from. The read passes the result to
// [Node.applyIn] and ends it with [Node.endRead].
func (n *Node) beginRead(s *structure, e *epoch) *origin {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := &origin{epoch: e, image: s, reports: s.stamps.applied}
	if s.stamps.reads == nil {
		s.stamps.reads = map[*origin]struct{}{}
	}
	s.stamps.reads[o] = struct{}{}
	return o
}

// endRead ends the read o and drops the stamps that only it needed.
func (n *Node) endRead(o *origin) {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := &o.image.stamps
	delete(r.reads, o)
	if len(r.reads) == 0 {
		r.at = nil
		return
	}
	oldest := r.applied
	for read := range r.reads {
		oldest = min(oldest, read.reports)
	}
	for at, stamp := range r.at {
		if stamp <= oldest {
			delete(r.at, at)
		}
	}
}

// stamp marks a place the report being applied touched: an attribute it
// brought or removed, a cluster or an endpoint it removed.
func (r *reportStamps) stamp(at place) {
	if r.current == 0 || len(r.reads) == 0 {
		return
	}
	if r.at == nil {
		r.at = map[place]uint64{}
	}
	r.at[at] = r.current
}

// overtook tells whether a subscription report has touched the place since the
// read began.
func (r *reportStamps) overtook(read *origin, at place) bool {
	return !read.subscription && r.at[at] > read.reports
}

// removedSince tells whether a subscription report has removed the cluster,
// or its endpoint, since the read began. That a later report brought it back
// makes no difference: what the read has of it is of the time before.
func (r *reportStamps) removedSince(read *origin, ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	return r.overtook(read, place{ep: ep, extent: extentEndpoint}) || r.overtook(read, place{ep: ep, cluster: cluster, extent: extentCluster})
}

// leaveOutOvertaken takes the values out of a read's batch that a
// subscription report has overtaken since the read began, and tells whether
// there were any.
func (r *reportStamps) leaveOutOvertaken(read *origin, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID]*spec.Node) bool {
	n := len(values)
	for id := range values {
		if r.overtook(read, place{ep: ep, cluster: cluster, attribute: id}) {
			delete(values, id)
		}
	}
	return len(values) < n
}
