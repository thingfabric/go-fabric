// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specjson

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// ErrUnknown is a lookup no registered definition answers; the
// [*UnknownError] it comes as says which id missed.
var ErrUnknown = errors.New("specjson: no definition")

// Kind is the kind of element a lookup missed.
type Kind uint8

// The kinds of [UnknownError].
const (
	// KindCluster: no definition of the cluster is registered.
	KindCluster Kind = iota + 1
	// KindAttribute: the cluster's definition names no such attribute.
	KindAttribute
	// KindCommand: the cluster's definition names no such request command.
	KindCommand
	// KindResponse: the cluster's definition names no such response
	// command, or a request names a response the definition does not
	// define.
	KindResponse
	// KindEvent: the cluster's definition names no such event.
	KindEvent
)

// String names the kind in lower case.
func (k Kind) String() string {
	switch k {
	case KindCluster:
		return "cluster"
	case KindAttribute:
		return "attribute"
	case KindCommand:
		return "command"
	case KindResponse:
		return "response"
	case KindEvent:
		return "event"
	default:
		return fmt.Sprintf("Kind(%d)", uint8(k))
	}
}

// UnknownError is a lookup that missed: Kind says what, Cluster and ID
// which (ID is the cluster's own for [KindCluster]). errors.Is(err,
// [ErrUnknown]) holds for it.
type UnknownError struct {
	Kind    Kind
	Cluster datatype.ClusterID
	ID      uint32
}

func (e *UnknownError) Error() string {
	if e.Kind == KindCluster {
		return fmt.Sprintf("%s: cluster 0x%04X is not registered", ErrUnknown, e.Cluster)
	}
	return fmt.Sprintf("%s: cluster 0x%04X has no %s 0x%04X", ErrUnknown, e.Cluster, e.Kind, e.ID)
}

// Unwrap returns [ErrUnknown].
func (e *UnknownError) Unwrap() error { return ErrUnknown }

func unknown(kind Kind, cluster datatype.ClusterID, id uint32) error {
	return &UnknownError{Kind: kind, Cluster: cluster, ID: id}
}

// lookup is defs' definition of cluster. A cluster's definition
// is stated by the init of its generated package
// (cluster/spec/<cluster>): one that is not linked into the program is
// not registered, and this package links none of them.
func lookup(defs *spec.Definitions, cluster datatype.ClusterID) (*spec.Cluster, error) {
	if def := defs.Cluster(cluster); def != nil {
		return def, nil
	}
	return nil, unknown(KindCluster, cluster, uint32(cluster))
}

// AttributeField is the field of an attribute's value. A global
// attribute (ClusterRevision, FeatureMap, the id lists) resolves first,
// for any cluster, a registered one or not, to its cluster-independent
// type — the order spec.DecodeAttribute takes. matter.js resolves a
// global by its cluster-independent schema on an unknown cluster
// (packages/protocol/src/action/client/InputChunk.ts:106-109 at 2fc8945be)
// and seeds a known cluster's attributes with the same schemas (:99)
// except FeatureMap, which it resolves per cluster with that cluster's bit
// names (:76-79); here FeatureMap takes the cluster-independent bitmap
// type on every cluster.
// Any other attribute is defs' definition's
// (spec.AttributeField), or one a registered extension adds to the cluster
// ([spec.RegisterExtension]). A miss is an [*UnknownError] of [KindCluster] or
// [KindAttribute].
func AttributeField(defs *spec.Definitions, cluster datatype.ClusterID, attribute datatype.AttributeID) (*spec.Field, error) {
	if t, ok := spec.GlobalAttributeType(attribute); ok {
		return &spec.Field{ID: uint32(attribute), Type: t}, nil
	}
	def, err := lookup(defs, cluster)
	if err != nil {
		return nil, err
	}
	a := def.Attribute(attribute)
	if a == nil {
		a = addedAttribute(cluster, attribute)
	}
	if a == nil {
		return nil, unknown(KindAttribute, cluster, uint32(attribute))
	}
	return spec.AttributeField(a), nil
}

// addedAttribute is the attribute a registered extension adds to cluster
// ([spec.RegisterExtension]), or nil. Only this package reads the extensions:
// what a server is held to is the cluster's definition alone.
func addedAttribute(cluster datatype.ClusterID, attribute datatype.AttributeID) *spec.Attribute {
	for _, x := range spec.ExtensionsOf(cluster) {
		if a := x.Attribute(attribute); a != nil {
			return a
		}
	}
	return nil
}

// addedCommand is the command a registered extension adds to cluster, and what
// a response it names is looked up in: the extension's commands, then the
// cluster's.
func addedCommand(def *spec.Cluster, command datatype.CommandID, dir spec.Direction) (*spec.Command, *spec.Cluster) {
	for _, x := range spec.ExtensionsOf(def.ID) {
		if c := x.Command(command, dir); c != nil {
			return c, &spec.Cluster{ID: def.ID, Commands: slices.Concat(x.Commands, def.Commands)}
		}
	}
	return nil, nil
}

// CommandFields is the field of the request command request's payload
// and of its response's. resp is nil, with no error, for a command
// answered with a status only. The response is the command of the
// definition that the request names, in the response direction
// (spec.Cluster.ResponseOf). A command a registered extension adds to the
// cluster is found as well. A miss is an [*UnknownError]: [KindCluster],
// [KindCommand] for an id that is no request command of the cluster (a
// response command's id included), or [KindResponse] when the request
// names a response its definition does not define — then req is
// returned beside the error.
func CommandFields(defs *spec.Definitions, cluster datatype.ClusterID, request datatype.CommandID) (req, resp *spec.Field, err error) {
	def, err := lookup(defs, cluster)
	if err != nil {
		return nil, nil, err
	}
	c := def.Command(request, spec.Request)
	if c == nil {
		c, def = addedCommand(def, request, spec.Request)
	}
	if c == nil {
		return nil, nil, unknown(KindCommand, cluster, uint32(request))
	}
	req = spec.CommandField(c)
	if c.Response == "" || c.Response == "status" {
		return req, nil, nil
	}
	r := def.ResponseOf(c)
	if r == nil {
		return req, nil, &UnknownError{Kind: KindResponse, Cluster: cluster, ID: uint32(request)}
	}
	return req, spec.CommandField(r), nil
}

// ResponseField is the field of a response command's payload, by the
// response command's own id (what an invoke result carries). A miss is
// an [*UnknownError] of [KindCluster] or [KindResponse] — a request
// command's id included.
func ResponseField(defs *spec.Definitions, cluster datatype.ClusterID, response datatype.CommandID) (*spec.Field, error) {
	def, err := lookup(defs, cluster)
	if err != nil {
		return nil, err
	}
	c := def.Command(response, spec.Response)
	if c == nil {
		c, _ = addedCommand(def, response, spec.Response)
	}
	if c == nil {
		return nil, unknown(KindResponse, cluster, uint32(response))
	}
	return spec.CommandField(c), nil
}

// EventField is the field of an event's data, a struct of its fields. A
// miss is an [*UnknownError] of [KindCluster] or [KindEvent].
func EventField(defs *spec.Definitions, cluster datatype.ClusterID, event datatype.EventID) (*spec.Field, error) {
	def, err := lookup(defs, cluster)
	if err != nil {
		return nil, err
	}
	e := def.Event(event)
	if e == nil {
		return nil, unknown(KindEvent, cluster, uint32(event))
	}
	return spec.EventField(e), nil
}

// UnmarshalAttribute decodes data, a JSON value of the attribute in
// [Marshal]'s form, into dst, a pointer to the Go type the generated
// definition gives the attribute's value (a State or Patch field's type:
// a generated enum, bitmap, struct or list, a spec.Nullable, a pointer,
// a scalar). The JSON is encoded as the attribute's TLV value
// ([UnmarshalNode]), decoded by the definition — its generated decoder
// where it has one, else by the attribute's type, as spec.DecodeAttribute
// decodes a reported value — and converted to dst's type (spec.Convert);
// null sets a nullable or a pointer to null. The lookup is
// [AttributeField]'s, keyed by the ids rather than a field, because the
// generated decoder is the attribute's, not the field's. A lookup miss
// is its [*UnknownError]; a dst that is no non-nil pointer and a value
// that does not fit are [ErrValue].
func UnmarshalAttribute(defs *spec.Definitions, cluster datatype.ClusterID, attribute datatype.AttributeID, data []byte, dst any) error {
	f, err := AttributeField(defs, cluster, attribute)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("%w: dst is %T, not a non-nil pointer", ErrValue, dst)
	}
	n, err := UnmarshalNode(f, data)
	if err != nil {
		return err
	}
	def := defs.Cluster(cluster)
	if def != nil && def.Attribute(attribute) == nil {
		if a := addedAttribute(cluster, attribute); a != nil {
			def = &spec.Cluster{ID: cluster, Attributes: []spec.Attribute{*a}}
		}
	}
	v, err := spec.DecodeAttribute(def, attribute, n)
	if err != nil {
		return errors.Join(ErrValue, err)
	}
	out, ok := spec.Convert(v, rv.Elem().Type())
	if !ok {
		return fmt.Errorf("%w: %s is not a value of %s", ErrValue, data, rv.Elem().Type())
	}
	rv.Elem().Set(out)
	return nil
}
