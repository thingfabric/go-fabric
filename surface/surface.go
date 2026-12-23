// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/bits"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
)

// Surface is the served surface of a node: the root endpoint and every
// other endpoint, ordered by Key.
type Surface struct {
	Root      Endpoint
	Endpoints []Endpoint
}

// Endpoint is one endpoint's surface.
type Endpoint struct {
	// Key is the endpoint's rendered StableKey; "" for the root.
	Key string
	// Number is the endpoint number, 0 until the endpoint is assembled. It
	// is not part of any digest.
	Number datatype.EndpointNumber
	// DeviceTypes are the device types in the order the Descriptor lists
	// them.
	DeviceTypes []DeviceTypeRef
	// Clusters are the server clusters, ordered by ID.
	Clusters []Cluster
}

// DeviceTypeRef is one entry of a Descriptor's DeviceTypeList.
type DeviceTypeRef struct {
	ID       datatype.DeviceTypeID
	Revision uint16
}

// Cluster is one server cluster's surface: its ClusterRevision and
// FeatureMap, and its four lists, each sorted ascending. Attributes
// includes the global attributes as the dispatcher serves them.
type Cluster struct {
	ID         datatype.ClusterID
	Revision   uint16
	FeatureMap uint32
	Attributes []datatype.AttributeID
	Accepted   []datatype.CommandID
	Generated  []datatype.CommandID
	Events     []datatype.EventID
}

// Clone returns a deep copy of s.
func (s Surface) Clone() Surface {
	out := Surface{Root: s.Root.Clone()}
	if s.Endpoints != nil {
		out.Endpoints = make([]Endpoint, len(s.Endpoints))
		for i := range s.Endpoints {
			out.Endpoints[i] = s.Endpoints[i].Clone()
		}
	}
	return out
}

// Clone returns a deep copy of e.
func (e Endpoint) Clone() Endpoint {
	out := e
	out.DeviceTypes = slices.Clone(e.DeviceTypes)
	if e.Clusters != nil {
		out.Clusters = make([]Cluster, len(e.Clusters))
		for i, c := range e.Clusters {
			c.Attributes = slices.Clone(c.Attributes)
			c.Accepted = slices.Clone(c.Accepted)
			c.Generated = slices.Clone(c.Generated)
			c.Events = slices.Clone(c.Events)
			out.Clusters[i] = c
		}
	}
	return out
}

// Digest is the SHA-256 of the canonical JSON of s with every endpoint
// number left out: two surfaces a controller cannot tell apart have the
// same digest, wherever their endpoints are numbered.
func (s Surface) Digest() [32]byte {
	b, err := json.Marshal(s.wire(false))
	if err != nil {
		// The wire form holds nothing but strings, numbers and slices.
		panic(fmt.Sprintf("surface: digest: %v", err))
	}
	return sha256.Sum256(b)
}

// Digest is the SHA-256 of the canonical JSON of e, its number left out.
func (e Endpoint) Digest() [32]byte {
	b, err := json.Marshal(e.wire(false))
	if err != nil {
		panic(fmt.Sprintf("surface: digest: %v", err))
	}
	return sha256.Sum256(b)
}

// MarshalJSON implements [json.Marshaler]: the canonical encoding —
// object keys sorted, no insignificant whitespace, endpoints by key,
// clusters by ID, every id list ascending and present (empty as []),
// device types in Descriptor order, endpoint numbers only where assembled.
// Every id is a lower-case hex string with the 0x prefix: four digits for
// a device type and a cluster ("0x0201"), eight for an attribute, command
// or event and for the FeatureMap ("0x00000000"); revisions and endpoint
// numbers are decimal.
func (s Surface) MarshalJSON() ([]byte, error) { return json.Marshal(s.wire(true)) }

// UnmarshalJSON implements [json.Unmarshaler] for the encoding
// [Surface.MarshalJSON] writes; an id may also be a decimal number.
func (s *Surface) UnmarshalJSON(b []byte) error {
	var w wireSurface
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*s = w.value()
	return nil
}

// The wire forms: fields in the order of their JSON keys, so
// encoding/json writes the keys sorted.
type (
	wireSurface struct {
		Endpoints []wireEndpoint `json:"endpoints"`
		Root      wireEndpoint   `json:"root"`
	}
	wireEndpoint struct {
		Clusters    []wireCluster    `json:"clusters"`
		DeviceTypes []wireDeviceType `json:"deviceTypes"`
		Key         string           `json:"key"`
		Number      uint16           `json:"number,omitempty"`
	}
	wireDeviceType struct {
		ID       id16   `json:"id"`
		Revision uint16 `json:"revision"`
	}
	wireCluster struct {
		Accepted   []id32 `json:"accepted"`
		Attributes []id32 `json:"attributes"`
		Events     []id32 `json:"events"`
		FeatureMap id32   `json:"featureMap"`
		Generated  []id32 `json:"generated"`
		ID         id32   `json:"id"`
		Revision   uint16 `json:"revision"`
	}
)

func (s Surface) wire(numbers bool) wireSurface {
	w := wireSurface{Root: s.Root.wire(numbers), Endpoints: make([]wireEndpoint, 0, len(s.Endpoints))}
	for i := range s.Endpoints {
		w.Endpoints = append(w.Endpoints, s.Endpoints[i].wire(numbers))
	}
	slices.SortStableFunc(w.Endpoints, func(x, y wireEndpoint) int { return cmp.Compare(x.Key, y.Key) })
	return w
}

func (e Endpoint) wire(numbers bool) wireEndpoint {
	w := wireEndpoint{
		Key:         e.Key,
		DeviceTypes: make([]wireDeviceType, 0, len(e.DeviceTypes)),
		Clusters:    make([]wireCluster, 0, len(e.Clusters)),
	}
	if numbers {
		w.Number = uint16(e.Number)
	}
	for _, dt := range e.DeviceTypes {
		w.DeviceTypes = append(w.DeviceTypes, wireDeviceType{ID: id16(dt.ID), Revision: dt.Revision})
	}
	for _, c := range e.Clusters {
		w.Clusters = append(w.Clusters, wireCluster{
			ID: id32(c.ID), Revision: c.Revision, FeatureMap: id32(c.FeatureMap),
			Attributes: sorted(c.Attributes), Accepted: sorted(c.Accepted),
			Generated: sorted(c.Generated), Events: sorted(c.Events),
		})
	}
	slices.SortStableFunc(w.Clusters, func(x, y wireCluster) int { return cmp.Compare(x.ID, y.ID) })
	return w
}

func (w wireSurface) value() Surface {
	s := Surface{Root: w.Root.value()}
	for _, e := range w.Endpoints {
		s.Endpoints = append(s.Endpoints, e.value())
	}
	return s
}

func (w wireEndpoint) value() Endpoint {
	e := Endpoint{Key: w.Key, Number: datatype.EndpointNumber(w.Number)}
	for _, dt := range w.DeviceTypes {
		e.DeviceTypes = append(e.DeviceTypes, DeviceTypeRef{ID: datatype.DeviceTypeID(dt.ID), Revision: dt.Revision})
	}
	for _, c := range w.Clusters {
		e.Clusters = append(e.Clusters, Cluster{
			ID: datatype.ClusterID(c.ID), Revision: c.Revision, FeatureMap: uint32(c.FeatureMap),
			Attributes: plain[datatype.AttributeID](c.Attributes), Accepted: plain[datatype.CommandID](c.Accepted),
			Generated: plain[datatype.CommandID](c.Generated), Events: plain[datatype.EventID](c.Events),
		})
	}
	return e
}

// sorted is an ascending copy of ids in their JSON form, [] for none.
func sorted[T ~uint32](ids []T) []id32 {
	out := append(make([]T, 0, len(ids)), ids...)
	slices.Sort(out)
	return ids32(out)
}

// Change is one difference between two surfaces ([Diff]): the element of
// kind Kind with ID on cluster Cluster of the endpoint with key Endpoint,
// as it is before and after. An absent element is the zero [State].
//
// What Before and After hold per kind: a device type the revisions of its
// entries in DeviceTypeList order, or — when only their order moved —
// their positions; a cluster its revision; a feature (ID its one-bit
// mask), an attribute and an event only that it is present; a command the
// list it is in, one Change per list.
type Change struct {
	Endpoint      string
	Cluster       datatype.ClusterID
	Kind          Kind
	ID            uint32
	Before, After State
}

// State is how one side of a [Change] has its element. The zero value is
// an absent element.
type State struct {
	// Present reports that the element is there.
	Present bool
	// Revisions are a device type's entries' revisions in DeviceTypeList
	// order (two for an id listed twice) or a cluster's ClusterRevision;
	// nil for another kind and when Positions are set.
	Revisions []uint16
	// Positions are the positions in DeviceTypeList of a device type's
	// entries when only their order moved; nil otherwise.
	Positions []int
	// List is the list a command is in; 0 for another kind.
	List CommandList
}

// CommandList is the list of a cluster a command [Change] is about.
type CommandList uint8

// Command lists. The zero value is no list.
const (
	// ListAccepted is the AcceptedCommandList.
	ListAccepted CommandList = iota + 1
	// ListGenerated is the GeneratedCommandList.
	ListGenerated
)

var commandListNames = map[CommandList]string{0: "", ListAccepted: "accepted", ListGenerated: "generated"}

// String returns the list's name ("accepted", "generated"; "" for none).
func (l CommandList) String() string { return enumName(commandListNames, l) }

// MarshalText implements [encoding.TextMarshaler].
func (l CommandList) MarshalText() ([]byte, error) { return marshalEnum(commandListNames, l) }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (l *CommandList) UnmarshalText(b []byte) error { return unmarshalEnum(commandListNames, l, b) }

// String renders c for a log line, a test failure or a page: the element,
// then each side as text — "" for an absent element, "revision 4" (or
// "revision 3, revision 2" for an id listed twice), "position 0", "set"
// for a feature, "served" for an attribute and an event, "accepted" or
// "generated" for a command. A reader branches on the [State], never on
// this text.
func (c Change) String() string {
	return fmt.Sprintf("%s: %q → %q", Element{Endpoint: c.Endpoint, Cluster: c.Cluster, Kind: c.Kind, ID: c.ID}, c.text(c.Before), c.text(c.After))
}

// text renders one side of c, as [Change.String] says.
func (c Change) text(s State) string {
	switch {
	case !s.Present:
		return ""
	case s.Positions != nil:
		return positions(s.Positions)
	case s.Revisions != nil:
		return revisions(s.Revisions)
	case s.List != 0:
		return s.List.String()
	case c.Kind == KindFeature:
		return "set"
	default:
		return "served"
	}
}

// clone returns a deep copy of s.
func (s State) clone() State {
	s.Revisions = slices.Clone(s.Revisions)
	s.Positions = slices.Clone(s.Positions)
	return s
}

// cloneChanges returns a deep copy of cs.
func cloneChanges(cs []Change) []Change {
	if cs == nil {
		return nil
	}
	out := make([]Change, len(cs))
	for i := range cs {
		out[i] = cs[i]
		out[i].Before, out[i].After = cs[i].Before.clone(), cs[i].After.clone()
	}
	return out
}

// Diff returns every difference from a to b, endpoint by endpoint in key
// order (the root first), then device types, then clusters by ID; an empty
// slice when a controller could not tell them apart. Endpoint numbers are
// no difference. A device type is one Change per id: its entries'
// revisions when they differ, else its positions in the DeviceTypeList
// when only the order moved ([State]). An endpoint or a cluster that only one side has is one
// Change per device type or one per cluster, not one per element.
func Diff(a, b Surface) []Change {
	out := []Change{}
	out = diffEndpoint(out, a.Root, b.Root)
	before := byKey(a.Endpoints)
	after := byKey(b.Endpoints)
	keys := make([]string, 0, len(before)+len(after))
	for k := range before {
		keys = append(keys, k)
	}
	for k := range after {
		if _, dup := before[k]; !dup {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = diffEndpoint(out, before[k], after[k])
	}
	return out
}

func byKey(eps []Endpoint) map[string]Endpoint {
	m := make(map[string]Endpoint, len(eps))
	for _, e := range eps {
		m[e.Key] = e
	}
	return m
}

// revisions renders a device type's entries' revisions or a cluster's
// revision: "revision 3", or "revision 3, revision 2" for a duplicated id.
func revisions(rs []uint16) string {
	parts := make([]string, len(rs))
	for n, r := range rs {
		parts[n] = fmt.Sprintf("revision %d", r)
	}
	return strings.Join(parts, ", ")
}

// revision is the state of a present cluster of revision r.
func revision(r uint16) State { return State{Present: true, Revisions: []uint16{r}} }

// deviceTypeEntries is, per device-type id, the revisions of its entries
// in a DeviceTypeList and their positions, in list order.
type deviceTypeEntries struct {
	revisions []uint16
	positions []int
}

func deviceTypesByID(dts []DeviceTypeRef) map[uint32]*deviceTypeEntries {
	m := map[uint32]*deviceTypeEntries{}
	for n, dt := range dts {
		e := m[uint32(dt.ID)]
		if e == nil {
			e = &deviceTypeEntries{}
			m[uint32(dt.ID)] = e
		}
		e.revisions = append(e.revisions, dt.Revision)
		e.positions = append(e.positions, n)
	}
	return m
}

func positions(ps []int) string {
	parts := make([]string, len(ps))
	for n, p := range ps {
		parts[n] = fmt.Sprintf("position %d", p)
	}
	return strings.Join(parts, ", ")
}

func diffEndpoint(out []Change, a, b Endpoint) []Change {
	key := cmp.Or(a.Key, b.Key)
	// The DeviceTypeList is an ordered list a controller reads as it is
	// served ([Endpoint.Digest] sees its order): an id whose entries'
	// revisions differ is a revision change, one whose entries only moved
	// a position change, so a list that differs always names a Change
	// (review II, R2-P6-api-1362).
	dtA := deviceTypesByID(a.DeviceTypes)
	dtB := deviceTypesByID(b.DeviceTypes)
	for _, id := range unionKeys(dtA, dtB) {
		ea, inA := dtA[id]
		eb, inB := dtB[id]
		ch := Change{Endpoint: key, Kind: KindDeviceType, ID: id}
		switch {
		case inA && inB && slices.Equal(ea.revisions, eb.revisions):
			if slices.Equal(ea.positions, eb.positions) {
				continue
			}
			ch.Before = State{Present: true, Positions: ea.positions}
			ch.After = State{Present: true, Positions: eb.positions}
		default:
			if inA {
				ch.Before = State{Present: true, Revisions: ea.revisions}
			}
			if inB {
				ch.After = State{Present: true, Revisions: eb.revisions}
			}
		}
		out = append(out, ch)
	}
	cA := map[uint32]Cluster{}
	for _, c := range a.Clusters {
		cA[uint32(c.ID)] = c
	}
	cB := map[uint32]Cluster{}
	for _, c := range b.Clusters {
		cB[uint32(c.ID)] = c
	}
	for _, id := range unionKeys(cA, cB) {
		ca, inA := cA[id]
		cb, inB := cB[id]
		switch {
		case inA && inB:
			out = diffCluster(out, key, ca, cb)
		case inA:
			out = append(out, Change{Endpoint: key, Cluster: datatype.ClusterID(id), Kind: KindCluster, ID: id, Before: revision(ca.Revision)})
		default:
			out = append(out, Change{Endpoint: key, Cluster: datatype.ClusterID(id), Kind: KindCluster, ID: id, After: revision(cb.Revision)})
		}
	}
	return out
}

func diffCluster(out []Change, key string, a, b Cluster) []Change {
	cluster := a.ID
	if a.Revision != b.Revision {
		out = append(out, Change{Endpoint: key, Cluster: cluster, Kind: KindCluster, ID: uint32(a.ID), Before: revision(a.Revision), After: revision(b.Revision)})
	}
	for x := a.FeatureMap ^ b.FeatureMap; x != 0; x &= x - 1 {
		bit := uint32(1) << bits.TrailingZeros32(x)
		ch := Change{Endpoint: key, Cluster: cluster, Kind: KindFeature, ID: bit}
		if a.FeatureMap&bit != 0 {
			ch.Before = State{Present: true}
		} else {
			ch.After = State{Present: true}
		}
		out = append(out, ch)
	}
	out = diffList(out, key, cluster, KindAttribute, State{Present: true}, a.Attributes, b.Attributes)
	out = diffList(out, key, cluster, KindCommand, State{Present: true, List: ListAccepted}, a.Accepted, b.Accepted)
	out = diffList(out, key, cluster, KindCommand, State{Present: true, List: ListGenerated}, a.Generated, b.Generated)
	return diffList(out, key, cluster, KindEvent, State{Present: true}, a.Events, b.Events)
}

func diffList[T ~uint32](out []Change, key string, cluster datatype.ClusterID, kind Kind, present State, a, b []T) []Change {
	inA := map[uint32]struct{}{}
	for _, id := range a {
		inA[uint32(id)] = struct{}{}
	}
	inB := map[uint32]struct{}{}
	for _, id := range b {
		inB[uint32(id)] = struct{}{}
	}
	for _, id := range unionKeys(inA, inB) {
		_, ok := inA[id]
		_, okB := inB[id]
		if ok == okB {
			continue
		}
		ch := Change{Endpoint: key, Cluster: cluster, Kind: kind, ID: id}
		if ok {
			ch.Before = present
		} else {
			ch.After = present
		}
		out = append(out, ch)
	}
	return out
}

func unionKeys[V any](a, b map[uint32]V) []uint32 {
	ids := make([]uint32, 0, len(a)+len(b))
	for id := range a {
		ids = append(ids, id)
	}
	for id := range b {
		if _, dup := a[id]; !dup {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}
