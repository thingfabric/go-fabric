// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import "encoding/json"

// The shape of parity/schema.json, both layers: the element files' text and
// the resolved "effective" layer. Every key of the base is modelled
// ([decodeStrict] refuses another), so an element written back is the element
// read.

// Cluster is a cluster of the snapshot.
type Cluster struct {
	ID             uint32      `json:"id"`
	Name           string      `json:"name"`
	Revision       int         `json:"revision"`
	FeatureMap     uint32      `json:"featureMap"`
	Base           string      `json:"base,omitempty"`
	Classification string      `json:"classification,omitempty"`
	Bindable       *bool       `json:"bindable,omitempty"`
	Features       []*Feature  `json:"features"`
	Attributes     []*Element  `json:"attributes"`
	AttributeOrder []uint32    `json:"attributeOrder"`
	Commands       []*Element  `json:"commands"`
	Events         []*Element  `json:"events"`
	Datatypes      []*Datatype `json:"datatypes"`
}

// Feature is a feature of a cluster.
type Feature struct {
	Name        string `json:"name"`
	Conformance string `json:"conformance,omitempty"`
	Bit         int    `json:"bit"`
	Effective   struct {
		Title       string       `json:"title"`
		Conformance *Conformance `json:"conformance,omitempty"`
	} `json:"effective"`
	Sources Sources `json:"sources,omitempty"`
}

// Element is an attribute, a command or an event.
type Element struct {
	ID          uint32          `json:"id"`
	Name        string          `json:"name"`
	Type        string          `json:"type,omitempty"`
	Direction   string          `json:"direction,omitempty"`
	Priority    string          `json:"priority,omitempty"`
	Conformance string          `json:"conformance,omitempty"`
	Access      string          `json:"access,omitempty"`
	Constraint  string          `json:"constraint,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	Quality     string          `json:"quality,omitempty"`
	Response    string          `json:"response,omitempty"`
	Effective   *Value          `json:"effective"`
	Sources     Sources         `json:"sources,omitempty"`
}

// Value is the resolved description of an attribute, a command, an event, a
// field, a list entry or a member of a data type.
type Value struct {
	ID          *uint32         `json:"id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Direction   string          `json:"direction,omitempty"`
	Response    string          `json:"response,omitempty"`
	Priority    string          `json:"priority,omitempty"`
	Type        string          `json:"type,omitempty"`
	Metatype    string          `json:"metatype,omitempty"`
	Primitive   string          `json:"primitive,omitempty"`
	Scope       string          `json:"scope,omitempty"`
	Entry       *Value          `json:"entry,omitempty"`
	Conformance *Conformance    `json:"conformance,omitempty"`
	Access      *Access         `json:"access,omitempty"`
	Quality     map[string]bool `json:"quality,omitempty"`
	IsSecret    bool            `json:"isSecret,omitempty"`
	Constraint  json.RawMessage `json:"constraint,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	Fields      []*Value        `json:"fields,omitzero"`
}

// Conformance is a conformance as matter.js writes it and its syntax tree.
type Conformance struct {
	Text string          `json:"text"`
	AST  json.RawMessage `json:"ast"`
}

// Access is an element's access.
type Access struct {
	RW        string `json:"rw,omitempty"`
	ReadPriv  string `json:"readPriv,omitempty"`
	WritePriv string `json:"writePriv,omitempty"`
	Fabric    string `json:"fabric,omitempty"`
	Timed     bool   `json:"timed,omitempty"`
}

// Datatype is an enum, a bitmap, a struct or a named number of a cluster.
type Datatype struct {
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Metatype   string          `json:"metatype"`
	Primitive  string          `json:"primitive"`
	Scope      string          `json:"scope,omitempty"`
	Constraint json.RawMessage `json:"constraint,omitempty"`
	Fields     []*Value        `json:"fields,omitzero"`
	Sources    Sources         `json:"sources,omitempty"`
}

// DeviceType is a device type of the snapshot.
type DeviceType struct {
	ID             uint32            `json:"id"`
	Name           string            `json:"name"`
	Classification string            `json:"classification"`
	Revision       int               `json:"revision"`
	Requirements   []*RawRequirement `json:"requirements"`
	Effective      struct {
		Composition  string         `json:"composition"`
		Base         string         `json:"base,omitempty"`
		Conditions   []string       `json:"conditions"`
		Requirements []*Requirement `json:"requirements"`
	} `json:"effective"`
	Sources Sources `json:"sources,omitempty"`
}

// RawRequirement is a requirement of the text layer.
type RawRequirement struct {
	ID          uint32 `json:"id"`
	Name        string `json:"name"`
	Element     string `json:"element"`
	Conformance string `json:"conformance,omitempty"`
}

// Requirement is a requirement of the resolved layer.
type Requirement struct {
	Element      string          `json:"element"`
	Name         string          `json:"name"`
	ID           *uint32         `json:"id,omitempty"`
	Type         string          `json:"type,omitempty"`
	Instance     int             `json:"instance,omitempty"`
	Location     string          `json:"location,omitempty"`
	Conformance  *Conformance    `json:"conformance,omitempty"`
	Constraint   json.RawMessage `json:"constraint,omitempty"`
	Default      json.RawMessage `json:"default,omitempty"`
	Quality      map[string]bool `json:"quality,omitempty"`
	Referent     *Referent       `json:"referent,omitempty"`
	Requirements []*Requirement  `json:"requirements,omitempty"`
}

// Referent is the element a requirement names.
type Referent struct {
	ID          *uint32 `json:"id,omitempty"`
	Bit         *int    `json:"bit,omitempty"`
	Name        string  `json:"name,omitempty"`
	Command     string  `json:"command,omitempty"`
	Declarer    string  `json:"declarer,omitempty"`
	Provisional bool    `json:"provisional,omitempty"`
}
