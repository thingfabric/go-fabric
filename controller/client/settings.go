// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
	"fmt"
	"math"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The node's settings — matter.js NetworkClient.State's persisted fields
// (behavior/system/network/NetworkClient.ts:497-538 at db91886c, all
// quality N) — are stored with the image, under a cluster id no cluster
// has, on endpoint 0: the place of matter.js's "network" behaviour context
// in ClientNodeStores.
const (
	settingsCluster datatype.ClusterID = 0xFFFF_FFFF

	settingDisabled            datatype.AttributeID = 0
	settingAutoSubscribe       datatype.AttributeID = 1
	settingMaxEventNumber      datatype.AttributeID = 2
	settingDefaultSubscription datatype.AttributeID = 3
	// settingCacheFabricFiltered is the cache's recorded fabric filter —
	// ClientNodeStore's "fabricFiltered" key of its cache context
	// (packages/node/src/storage/client/ClientNodeStore.ts:17, :88-97 at
	// db021da0). It is written on its own ([Node.adoptFabricFilter]),
	// never with the other settings.
	settingCacheFabricFiltered datatype.AttributeID = 4
)

// settings are a node's persisted settings.
type settings struct {
	disabled            bool
	autoSubscribe       bool
	maxEventNumber      datatype.EventNumber
	defaultSubscription *SubscribeOptions
	// cacheFabricFiltered is the recorded fabric filter of the cache, nil
	// when none is recorded; encode leaves it out.
	cacheFabricFiltered *bool
}

// encode is the settings' stored form.
func (s settings) encode() (map[datatype.AttributeID][]byte, error) {
	out := map[datatype.AttributeID][]byte{settingDefaultSubscription: nil}
	for id, put := range map[datatype.AttributeID]func(e *tlv.Encoder){
		settingDisabled:       func(e *tlv.Encoder) { e.PutBool(tlv.AnonymousTag(), s.disabled) },
		settingAutoSubscribe:  func(e *tlv.Encoder) { e.PutBool(tlv.AnonymousTag(), s.autoSubscribe) },
		settingMaxEventNumber: func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), uint64(s.maxEventNumber)) },
	} {
		e := tlv.NewEncoder()
		put(e)
		b, err := e.Bytes()
		if err != nil {
			return nil, err
		}
		out[id] = b
	}
	if s.defaultSubscription != nil {
		b, err := encodeSubscribeOptions(s.defaultSubscription)
		if err != nil {
			return nil, err
		}
		out[settingDefaultSubscription] = b
	}
	return out, nil
}

// decodeSettings reads stored settings; an absent value keeps its default.
func decodeSettings(values map[datatype.AttributeID][]byte) (settings, error) {
	var s settings
	for id, b := range values {
		n, err := decodeValue(b)
		if err != nil {
			return s, fmt.Errorf("setting %d: %w", id, err)
		}
		switch id {
		case settingDisabled:
			s.disabled, err = spec.DecodeBool(n)
		case settingAutoSubscribe:
			s.autoSubscribe, err = spec.DecodeBool(n)
		case settingMaxEventNumber:
			s.maxEventNumber, err = spec.DecodeUint[datatype.EventNumber](64)(n)
		case settingDefaultSubscription:
			s.defaultSubscription, err = decodeSubscribeOptions(n)
		case settingCacheFabricFiltered:
			var f bool
			if f, err = spec.DecodeBool(n); err == nil {
				s.cacheFabricFiltered = &f
			}
		}
		if err != nil {
			return s, fmt.Errorf("setting %d: %w", id, err)
		}
	}
	return s, nil
}

// The stored form of SubscribeOptions: a struct of 0 attribute paths, 1
// event paths (each list present when not nil), 2 noFabricFilter, 3
// keepSubscriptions, 4 and 5 the interval bounds in milliseconds (present
// when set). A path is a struct of 0 node, 1 endpoint, 2 cluster, 3
// attribute or event — each present when given — and, for an event, 4 urgent.

func encodeSubscribeOptions(o *SubscribeOptions) ([]byte, error) {
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	if o.Attributes != nil {
		e.StartArray(tlv.ContextTag(0))
		for _, p := range o.Attributes {
			putPath(e, p.HasNode, p.Node, p.HasEndpoint, p.Endpoint, p.HasCluster, p.Cluster, p.HasAttribute, uint32(p.Attribute))
			_ = e.EndContainer()
		}
		_ = e.EndContainer()
	}
	if o.Events != nil {
		e.StartArray(tlv.ContextTag(1))
		for _, p := range o.Events {
			putPath(e, p.HasNode, p.Node, p.HasEndpoint, p.Endpoint, p.HasCluster, p.Cluster, p.HasEvent, uint32(p.Event))
			e.PutBool(tlv.ContextTag(4), p.IsUrgent)
			_ = e.EndContainer()
		}
		_ = e.EndContainer()
	}
	e.PutBool(tlv.ContextTag(2), o.NoFabricFilter)
	e.PutBool(tlv.ContextTag(3), o.KeepSubscriptions)
	if o.MinIntervalFloor != nil {
		e.PutUint(tlv.ContextTag(4), uint64(o.MinIntervalFloor.Milliseconds())) //nolint:gosec // a bound is not negative
	}
	if o.MaxIntervalCeiling != nil {
		e.PutUint(tlv.ContextTag(5), uint64(o.MaxIntervalCeiling.Milliseconds())) //nolint:gosec // a bound is not negative
	}
	_ = e.EndContainer()
	return e.Bytes()
}

// putPath opens a path struct and writes its ids; the caller closes it.
func putPath(e *tlv.Encoder, hasNode bool, node datatype.NodeID, hasEP bool, ep datatype.EndpointNumber, hasCluster bool, cluster datatype.ClusterID, hasElement bool, element uint32) {
	e.StartStruct(tlv.AnonymousTag())
	if hasNode {
		e.PutUint(tlv.ContextTag(0), uint64(node))
	}
	if hasEP {
		e.PutUint(tlv.ContextTag(1), uint64(ep))
	}
	if hasCluster {
		e.PutUint(tlv.ContextTag(2), uint64(cluster))
	}
	if hasElement {
		e.PutUint(tlv.ContextTag(3), uint64(element))
	}
}

func decodeSubscribeOptions(n spec.Node) (*SubscribeOptions, error) {
	o := &SubscribeOptions{}
	err := spec.DecodeFields(n, "defaultSubscription",
		spec.Bind(0, "attributes", false, &o.Attributes, spec.DecodeList(decodeAttributePath)),
		spec.Bind(1, "events", false, &o.Events, spec.DecodeList(decodeEventPath)),
		spec.Bind(2, "noFabricFilter", true, &o.NoFabricFilter, spec.DecodeBool),
		spec.Bind(3, "keepSubscriptions", true, &o.KeepSubscriptions, spec.DecodeBool),
		spec.Bind(4, "minIntervalFloor", false, &o.MinIntervalFloor, spec.DecodeOptional(decodeMillis)),
		spec.Bind(5, "maxIntervalCeiling", false, &o.MaxIntervalCeiling, spec.DecodeOptional(decodeMillis)),
	)
	if err != nil {
		return nil, err
	}
	return o, nil
}

func decodeMillis(n spec.Node) (time.Duration, error) {
	ms, err := spec.DecodeUint[uint64](64)(n)
	return time.Duration(ms) * time.Millisecond, err //nolint:gosec // stored by encodeSubscribeOptions
}

// pathIDs reads a path struct's ids, each with its presence.
type pathIDs struct {
	node    *datatype.NodeID
	ep      *datatype.EndpointNumber
	cluster *datatype.ClusterID
	element *uint32
	urgent  bool
}

func decodePathIDs(n spec.Node) (pathIDs, error) {
	var p pathIDs
	err := spec.DecodeFields(n, "path",
		spec.Bind(0, "node", false, &p.node, spec.DecodeOptional(spec.DecodeUint[datatype.NodeID](64))),
		spec.Bind(1, "endpoint", false, &p.ep, spec.DecodeOptional(spec.DecodeUint[datatype.EndpointNumber](16))),
		spec.Bind(2, "cluster", false, &p.cluster, spec.DecodeOptional(spec.DecodeUint[datatype.ClusterID](32))),
		spec.Bind(3, "element", false, &p.element, spec.DecodeOptional(spec.DecodeUint[uint32](32))),
		spec.Bind(4, "urgent", false, &p.urgent, spec.DecodeBool),
	)
	return p, err
}

func decodeAttributePath(n spec.Node) (AttributePath, error) {
	ids, err := decodePathIDs(n)
	var p AttributePath
	if ids.node != nil {
		p.Node, p.HasNode = *ids.node, true
	}
	if ids.ep != nil {
		p.Endpoint, p.HasEndpoint = *ids.ep, true
	}
	if ids.cluster != nil {
		p.Cluster, p.HasCluster = *ids.cluster, true
	}
	if ids.element != nil {
		p.Attribute, p.HasAttribute = datatype.AttributeID(*ids.element), true
	}
	return p, err
}

func decodeEventPath(n spec.Node) (EventPath, error) {
	ids, err := decodePathIDs(n)
	p := EventPath{IsUrgent: ids.urgent}
	if ids.node != nil {
		p.Node, p.HasNode = *ids.node, true
	}
	if ids.ep != nil {
		p.Endpoint, p.HasEndpoint = *ids.ep, true
	}
	if ids.cluster != nil {
		p.Cluster, p.HasCluster = *ids.cluster, true
	}
	if ids.element != nil {
		p.Event, p.HasEvent = datatype.EventID(*ids.element), true
	}
	return p, err
}

// clone copies the options.
func (o *SubscribeOptions) clone() *SubscribeOptions {
	if o == nil {
		return nil
	}
	c := *o
	if o.Attributes != nil {
		c.Attributes = slices.Clone(o.Attributes)
	}
	if o.Events != nil {
		c.Events = slices.Clone(o.Events)
	}
	// The interval bounds are pointers: the copy gets its own, so a write
	// through the caller's pointer changes neither the stored setting nor
	// a clone handed out (review II, R2-P6-api-2356).
	if o.MinIntervalFloor != nil {
		v := *o.MinIntervalFloor
		c.MinIntervalFloor = &v
	}
	if o.MaxIntervalCeiling != nil {
		v := *o.MaxIntervalCeiling
		c.MaxIntervalCeiling = &v
	}
	return &c
}

// nextEventMin is the EventMin the default subscription and its bootstrap
// read ask from: the event cursor + 1, saturated at the top of the range —
// a cursor a node raised to 2^64-1 would wrap to 0 and ask for every
// retained event again (review II, R2-C2-wire-2351). Every site that
// builds the default event filter takes it here.
func (s *settings) nextEventMin() datatype.EventNumber {
	if s.maxEventNumber == math.MaxUint64 {
		return math.MaxUint64
	}
	return s.maxEventNumber + 1
}
