// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface

import (
	"fmt"
	"strconv"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Kind is what an [Element] or a [Change] is about.
type Kind uint8

// Kinds. The zero value is no kind.
const (
	KindDeviceType Kind = iota + 1
	KindCluster
	KindFeature
	KindAttribute
	KindCommand
	KindEvent
)

var kindNames = map[Kind]string{
	KindDeviceType: "device-type", KindCluster: "cluster", KindFeature: "feature",
	KindAttribute: "attribute", KindCommand: "command", KindEvent: "event",
}

// String returns the kind's name ("device-type", "cluster", "feature",
// "attribute", "command", "event").
func (k Kind) String() string { return enumName(kindNames, k) }

// MarshalText implements [encoding.TextMarshaler].
func (k Kind) MarshalText() ([]byte, error) { return marshalEnum(kindNames, k) }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (k *Kind) UnmarshalText(b []byte) error { return unmarshalEnum(kindNames, k, b) }

// Provenance is why a candidate [Element] exists.
type Provenance uint8

// Provenances. The zero value is no provenance. The text form keeps
// the JSON key "origin" of a persisted surface, so a stored surface reads
// back unchanged (review 2026-11 W5-api-17).
const (
	// ProvenanceClusterMandatory: the cluster's own conformance makes the
	// feature or element mandatory for the selected features.
	ProvenanceClusterMandatory Provenance = iota + 1
	// ProvenanceDeviceType: the device type mandates the cluster, the feature
	// or the element — or is the element.
	ProvenanceDeviceType
	// ProvenanceHostDeclared: the host declared it — a feature selection, an
	// optional element or initial value, an opted-in optional cluster, a
	// host's own server.
	ProvenanceHostDeclared
	// ProvenanceKitDefault: a server's own optional choice — an optional root
	// cluster the node mounts by default, an element a hand-written server
	// serves on its own (the level policy's server-internal decisions).
	ProvenanceKitDefault
)

var provenanceNames = map[Provenance]string{
	ProvenanceClusterMandatory: "cluster-mandatory", ProvenanceDeviceType: "device-type",
	ProvenanceHostDeclared: "host-declared", ProvenanceKitDefault: "kit-default",
}

// String returns the provenance's name.
func (o Provenance) String() string { return enumName(provenanceNames, o) }

// MarshalText implements [encoding.TextMarshaler].
func (o Provenance) MarshalText() ([]byte, error) { return marshalEnum(provenanceNames, o) }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (o *Provenance) UnmarshalText(b []byte) error { return unmarshalEnum(provenanceNames, o, b) }

// Reference is the reference an element is served against: matter.js's
// baseline, or an entry of the "Ahead of matter.js" register.
type Reference struct {
	// Ahead is the register ID; "" is the matter.js baseline. The device
	// layer and the node set it from the servers' [AheadSet] declarations;
	// the built-in reference policy refuses it unless
	// [Policies].Extensions enables the row.
	Ahead string
}

// Element is one candidate of an endpoint's surface.
type Element struct {
	// Endpoint is the endpoint's rendered StableKey; "" for the root.
	Endpoint string
	// Cluster is the cluster id; 0 for a device type.
	Cluster datatype.ClusterID
	Kind    Kind
	// ID is the device type id, the cluster id, the feature's one-bit
	// mask, or the attribute, command or event id.
	ID         uint32
	Provenance Provenance
	Reference  Reference
	// Mandatory: removing the element would make the composition invalid
	// at the pin — the device type mandates it, or the cluster's
	// conformance does for the selected features.
	Mandatory bool
	// Levels are the specification levels the element exists at
	// ([ElementLevels], from the generated table); the device layer and
	// the node fill it. 0 is an element no level knows — a vendor's — which
	// the level policy does not control. It is not part of the JSON.
	Levels schema.LevelSet
}

// String names the element: "attribute 0x0001 of cluster 0x0006 on
// endpoint \"light\"".
func (e Element) String() string {
	where := fmt.Sprintf("endpoint %q", e.Endpoint)
	if e.Endpoint == "" {
		where = "the root endpoint"
	}
	switch e.Kind {
	case KindDeviceType:
		return fmt.Sprintf("device type 0x%04X on %s", e.ID, where)
	case KindCluster:
		return fmt.Sprintf("cluster 0x%04X on %s", e.ID, where)
	case KindFeature:
		return fmt.Sprintf("feature 0x%X of cluster 0x%04X on %s", e.ID, e.Cluster, where)
	default:
		return fmt.Sprintf("%s 0x%04X of cluster 0x%04X on %s", e.Kind, e.ID, e.Cluster, where)
	}
}

func enumName[E ~uint8](names map[E]string, v E) string {
	if n, ok := names[v]; ok {
		return n
	}
	return strconv.Itoa(int(v))
}

func marshalEnum[E ~uint8](names map[E]string, v E) ([]byte, error) {
	if n, ok := names[v]; ok {
		return []byte(n), nil
	}
	return nil, fmt.Errorf("surface: no name for %T %d", v, v)
}

func unmarshalEnum[E ~uint8](names map[E]string, v *E, b []byte) error {
	for k, n := range names {
		if n == string(b) {
			*v = k
			return nil
		}
	}
	return fmt.Errorf("surface: unknown %T %q", *v, b)
}
