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
	// reports is, for a read, how many subscription reports the image had
	// taken in when the request left ([structure.beginRead]).
	reports uint64
}

// attributePlace is one attribute of the peer.
type attributePlace struct {
	imagePlace
	attribute datatype.AttributeID
}

// reportStamps keeps a read's answer from undoing a subscription report that
// overtook it. A report is applied inside its exchange and a read's answer
// when the read returns, so the answer can state a value older than the one a
// report has brought since the request left. Each report applied gets the
// next number and leaves it on the attributes it touches; a value whose
// attribute carries a higher number than the read noted at its start stays
// out of the image. DataVersions are not compared: a peer that restarted may
// count from anywhere (BD-Matter-ClientCache-ReportBeforeRead).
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
	at      map[attributePlace]uint64
	reads   map[*origin]struct{}
}

// beginRead notes where a read starts, before its request leaves. The read
// passes it to [Node.applyIn] and ends it with [structure.endRead]. The
// caller holds the node's lock for writing.
func (s *structure) beginRead() *origin {
	o := &origin{epoch: s.epoch, reports: s.stamps.applied}
	if s.stamps.reads == nil {
		s.stamps.reads = map[*origin]struct{}{}
	}
	s.stamps.reads[o] = struct{}{}
	return o
}

// endRead drops the stamps that only the read o needed. The caller holds the
// node's lock for writing.
func (s *structure) endRead(o *origin) {
	delete(s.stamps.reads, o)
	if len(s.stamps.reads) == 0 {
		s.stamps.at = nil
		return
	}
	oldest := s.stamps.applied
	for r := range s.stamps.reads {
		oldest = min(oldest, r.reports)
	}
	for at, stamp := range s.stamps.at {
		if stamp <= oldest {
			delete(s.stamps.at, at)
		}
	}
}

// stamp marks an attribute the report being applied touched, by a value or by
// its removal.
func (r *reportStamps) stamp(ep datatype.EndpointNumber, cluster datatype.ClusterID, id datatype.AttributeID) {
	if r.current == 0 || len(r.reads) == 0 {
		return
	}
	if r.at == nil {
		r.at = map[attributePlace]uint64{}
	}
	r.at[attributePlace{imagePlace{ep, cluster}, id}] = r.current
}

// stampRemoved marks every value of a cluster that leaves the image.
func (r *reportStamps) stampRemoved(ep datatype.EndpointNumber, c *Cluster) {
	for id := range c.cache.values {
		r.stamp(ep, c.id, id)
	}
}

// leaveOutOvertaken takes the values out of a read's batch that a
// subscription report has overtaken since the read began, and tells whether
// there were any.
func (r *reportStamps) leaveOutOvertaken(ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID]*spec.Node, read *origin) bool {
	if read.subscription || len(r.at) == 0 {
		return false
	}
	n := len(values)
	for id := range values {
		if r.at[attributePlace{imagePlace{ep, cluster}, id}] > read.reports {
			delete(values, id)
		}
	}
	return len(values) < n
}
