// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/valuejson"
	"thingfabric.dev/go-fabric/tlv"
)

// AttributeValue is one attribute value the node serves, as
// [Node.ReadAttribute] and [Node.ReadCluster] return it.
type AttributeValue struct {
	// Version is the node's Matter version, whose definition names the value
	// in [AttributeValue.JSON].
	Version   Version
	Endpoint  datatype.EndpointNumber
	Cluster   datatype.ClusterID
	Attribute datatype.AttributeID
	// Value is the value as the cluster server's MatterRead returns it —
	// the Go value the node encodes on the wire; nil for a null and for
	// an attribute whose read failed.
	Value any
	// DataVersion is the cluster's DataVersion at the read; 0 for an
	// attribute whose read failed.
	DataVersion datatype.DataVersion
	// Status is the IM status of the attribute's read — 0 (SUCCESS) for
	// a value, otherwise the status a controller's read reports for the
	// path (the value a [contract.StatusError] carries). Only
	// [Node.ReadCluster] returns a failed attribute; [Node.ReadAttribute]
	// returns its failure as the error.
	Status contract.Status
}

// JSON renders Value by name, as a controller of this module renders the
// same attribute read over the wire (controller/client.DecodeJSON with
// NameBased and the attribute's type from the generated cluster
// definitions): a struct keyed by its camelCase field names, a list an
// array, bytes base64, null for a null. A value of a cluster or attribute
// without a definition renders untyped, a struct keyed by its context
// tags. A value of the attribute's definition is taken in its stored form
// first (spec.Stored, which leaves a stored value as it is), so a
// generated enum or bitmap renders as its number, as the node serves it,
// not as null (go-fabric#674).
func (v AttributeValue) JSON() (json.RawMessage, error) {
	version, err := v.Version.Profile()
	if err != nil {
		return nil, err
	}
	f, _ := specjson.AttributeField(spec.DefinitionsOf(version), v.Cluster, v.Attribute)
	val := v.Value
	if f != nil && val != nil {
		val = spec.Stored(f.Type, val)
	}
	return renderJSON(f, val)
}

// ReadAttribute returns the value one attribute of the node serves, read
// through the node's own read path — the cluster server's MatterRead, as a
// controller's read reaches it — with the cluster's DataVersion. It applies
// no access control (the host reads its own node) and no fabric: it reads
// as matter.js's local actor, so a fabric-scoped list holds every fabric's
// entries whole, their fabric-sensitive fields included
// (packages/protocol/src/action/server/AccessControl.ts:250-253, :342-345
// and packages/node/src/behavior/state/managed/values/ListManager.ts:615-625
// at 2fc8945be). A value read here is the node's own; a host that shows it
// to a less trusted viewer withholds what that viewer may not see. An
// attribute the node does not serve is a [contract.StatusError] with the
// status a controller's read receives
// (UNSUPPORTED_ENDPOINT, UNSUPPORTED_CLUSTER, UNSUPPORTED_ATTRIBUTE);
// before [Node.Start] it is [ErrNotStarted]. After [Node.Stop] it reads
// the topology the node served last, from servers no controller reaches
// any more.
func (n *Node) ReadAttribute(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) (AttributeValue, error) {
	results, err := n.readServed(ctx, im.ConcreteAttributePath{
		Endpoint: endpoint, Cluster: cluster, Attribute: attribute,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	})
	if err != nil {
		return AttributeValue{}, err
	}
	if len(results) == 0 {
		return AttributeValue{}, contract.StatusError{Status: contract.StatusUnsupportedAttribute}
	}
	if r := results[0]; r.Status != contract.StatusSuccess {
		return AttributeValue{}, statusError(r)
	}
	return n.attributeValueOf(results[0]), nil
}

// ReadCluster returns every attribute one cluster of an endpoint serves,
// the global attributes among them, in the order a controller's wildcard
// read reports them, each as [Node.ReadAttribute] returns it — an
// attribute whose read fails among them, with its Status and a nil Value,
// which a controller's wildcard read leaves out (it answers a status for a
// fully concrete path only). An endpoint or cluster the node does not
// serve is a [contract.StatusError]; before [Node.Start] it is
// [ErrNotStarted]. After [Node.Stop] it reads the topology the node served
// last, as ReadAttribute does.
func (n *Node) ReadCluster(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID) ([]AttributeValue, error) {
	results, err := n.readServed(ctx, im.ConcreteAttributePath{
		Endpoint: endpoint, Cluster: cluster, HasEndpoint: true, HasCluster: true,
	})
	if err != nil {
		return nil, err
	}
	out := make([]AttributeValue, 0, len(results))
	for _, r := range results {
		if r.Status != contract.StatusSuccess {
			if !r.Path.HasAttribute || r.Status == contract.StatusUnsupportedEndpoint || r.Status == contract.StatusUnsupportedCluster {
				return nil, statusError(r)
			}
			out = append(out, AttributeValue{
				Version:  Version(n.version.Line()),
				Endpoint: r.Path.Endpoint, Cluster: r.Path.Cluster, Attribute: r.Path.Attribute, Status: r.Status,
			})
			continue
		}
		out = append(out, n.attributeValueOf(r))
	}
	return out, nil
}

// readServed runs path through the node's dispatcher as the node itself
// ([contract.InternalSubject]): the host's read of its own node sees every
// fabric's entries whole, as no peer asked for it.
func (n *Node) readServed(ctx context.Context, path im.ConcreteAttributePath) ([]im.ReadResult, error) {
	d := n.br.Dispatcher()
	if d == nil {
		return nil, ErrNotStarted
	}
	return d.Read(ctx, contract.InternalSubject(), path), nil
}

func (n *Node) attributeValueOf(r im.ReadResult) AttributeValue {
	v := r.Value.Value
	if r.Value.IsNull {
		v = nil
	}
	return AttributeValue{
		Version:  Version(n.version.Line()),
		Endpoint: r.Path.Endpoint, Cluster: r.Path.Cluster, Attribute: r.Path.Attribute,
		Value: v, DataVersion: r.DataVersion,
	}
}

func statusError(r im.ReadResult) error {
	return contract.StatusError{
		Status:  r.Status,
		Message: fmt.Sprintf("read %d/0x%04X/0x%04X", r.Path.Endpoint, r.Path.Cluster, r.Path.Attribute),
	}
}

// Event is one event the node served, as [Node.Events] returns it and
// [Observers].OnEvent receives it: the record of the node's event log,
// which answers a controller's event read.
type Event struct {
	// Version is the node's Matter version, whose definition names the
	// payload in [Event.JSON].
	Version Version
	// Number is the node-wide event number (Matter Core §7.14.1.1).
	Number   datatype.EventNumber
	Priority contract.EventPriority
	Endpoint datatype.EndpointNumber
	Cluster  datatype.ClusterID
	Event    datatype.EventID
	// Time is the event's epoch timestamp, millisecond precision.
	Time time.Time
	// Payload is the event's data as the cluster server emitted it; nil
	// without data.
	Payload any
}

// JSON renders Payload by name, as [AttributeValue.JSON] renders a value,
// with the event's type from the generated cluster definitions.
func (e Event) JSON() (json.RawMessage, error) {
	version, err := e.Version.Profile()
	if err != nil {
		return nil, err
	}
	f, _ := specjson.EventField(spec.DefinitionsOf(version), e.Cluster, e.Event)
	return renderJSON(f, e.Payload)
}

// EventQuery selects the events [Node.Events] returns. A nil Endpoint,
// Cluster or Event matches every one; the zero query matches every event.
type EventQuery struct {
	Endpoint *datatype.EndpointNumber
	Cluster  *datatype.ClusterID
	Event    *datatype.EventID
	// MinNumber is the lowest event number returned (inclusive), as a
	// controller's EventMin filter.
	MinNumber datatype.EventNumber
	// Limit, when positive, keeps only the newest Limit matching events.
	Limit int
}

// Events returns the events the node's event log holds that match q,
// oldest first — the log a controller's event read is answered from, the
// same records, without access control. The log is bounded (the oldest of
// the lowest priority go first) and volatile: it is emptied when the node
// stops. A node not started returns none.
func (n *Node) Events(q EventQuery) []Event {
	endpoint, cluster, event := datatype.EndpointNumber(0xFFFF), datatype.ClusterID(0xFFFFFFFF), datatype.EventID(0xFFFFFFFF)
	if q.Endpoint != nil {
		endpoint = *q.Endpoint
	}
	if q.Cluster != nil {
		cluster = *q.Cluster
	}
	if q.Event != nil {
		event = *q.Event
	}
	records := n.br.EventLog().Query(endpoint, cluster, event, q.MinNumber)
	if q.Limit > 0 && len(records) > q.Limit {
		records = records[len(records)-q.Limit:]
	}
	out := make([]Event, 0, len(records))
	for _, r := range records {
		out = append(out, n.eventOf(r))
	}
	return out
}

func (n *Node) eventOf(r im.EventRecord) Event {
	return Event{
		Version: Version(n.version.Line()),
		Number:  r.Number, Priority: contract.EventPriority(r.Priority),
		Endpoint: r.Endpoint, Cluster: r.Cluster, Event: r.EventID,
		Time: time.UnixMilli(int64(r.EpochMS)), Payload: r.Payload, //nolint:gosec // an epoch in milliseconds fits int64
	}
}

// renderJSON encodes v as the node puts it on the wire and renders the
// element by name with the decoder controller/client.DecodeJSON uses
// (internal/valuejson), so the node and a controller render one value
// alike.
func renderJSON(f *spec.Field, v any) (json.RawMessage, error) {
	b, err := bridge.AttributeValueTLV(v)
	if err != nil {
		return nil, fmt.Errorf("node: encode %T: %w", v, err)
	}
	el, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return nil, fmt.Errorf("node: decode %T: %w", v, err)
	}
	return valuejson.Decode(f, el, true)
}
