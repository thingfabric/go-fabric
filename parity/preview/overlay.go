// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import "encoding/json"

// Sources names, per aspect, where a value of the overlay is from:
//
//   - "zap:<file>:<line>": connectedhomeip's ZAP XML at the overlay's commit;
//     "zap:<file>:<line> absent" for something the definition at the line does
//     not hold;
//   - "file:<path>:<line>": another file of connectedhomeip at that commit;
//   - "fill:<key>": the entry of the fills with that key;
//   - "base" or "base:<cluster>": parity/schema.json, for a new cluster the
//     sibling it shares its base cluster with;
//   - "matterjs:<path>:<line>": matter.js at the commit parity/schema.json is of;
//   - "derived:<aspect>": computed from another aspect of the same entry;
//   - "withheld": the lists withhold it, with the reason.
//
// The key "*" is every aspect no other key names. An aspect of a member is
// "fields.<member>.<aspect>", a whole new member "fields.<member>".
type Sources map[string]string

// Overlay is what a version in preview changes in the base.
type Overlay struct {
	Version string        `json:"version"`
	Source  OverlaySource `json:"source"`

	// Matter are the revisions of the version, each with its source.
	Matter Matter `json:"matter"`

	Clusters    []*ClusterChange `json:"clusters"`
	DeviceTypes []*DeviceType    `json:"deviceTypes"`
	Removed     []Removed        `json:"removed"`
}

// OverlaySource is what the overlay was extracted from.
type OverlaySource struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Path       string `json:"path"`
	Stamp      string `json:"stamp"`
	Base       string `json:"base"`
}

// Matter are the revisions of a Matter version.
type Matter struct {
	Revision                 string  `json:"revision"`
	SpecificationVersion     uint32  `json:"specificationVersion"`
	InteractionModelRevision int     `json:"interactionModelRevision"`
	DataModelRevision        int     `json:"dataModelRevision"`
	Sources                  Sources `json:"sources"`
}

// ClusterChange is a cluster of the overlay: its revision where it changed,
// and only its new or changed elements. A new cluster ([ClusterChange.New])
// states everything.
type ClusterChange struct {
	ID             uint32      `json:"id"`
	Name           string      `json:"name"`
	New            bool        `json:"new,omitempty"`
	Revision       int         `json:"revision,omitempty"`
	Base           string      `json:"base,omitempty"`
	Classification string      `json:"classification,omitempty"`
	Features       []*Feature  `json:"features,omitempty"`
	Attributes     []*Element  `json:"attributes,omitempty"`
	Commands       []*Element  `json:"commands,omitempty"`
	Events         []*Element  `json:"events,omitempty"`
	Datatypes      []*Datatype `json:"datatypes,omitempty"`
	Sources        Sources     `json:"sources,omitempty"`
}

// Removed names an element of the base the version does not have. Path is the
// cluster or device type, or the cluster and the element.
type Removed struct {
	Kind   string `json:"kind"` // cluster, deviceType, feature, attribute, command, event, datatype
	Path   string `json:"path"`
	Source string `json:"source"`
}

// Fill is a value the ZAP XML does not carry and another Apache-2.0 file
// shows.
type Fill struct {
	Key     string `json:"key"`
	Cluster string `json:"cluster"`

	// Element is "<kind>.<name>" (attribute.OnTime) or
	// "<kind>.<name>.<member>"; empty for an aspect of the cluster.
	Element string `json:"element,omitempty"`

	// Aspect is quality.<flag>, default, conformance, access.fabric, response,
	// base or classification.
	Aspect string          `json:"aspect"`
	Value  json.RawMessage `json:"value"`

	// Source is "<path>:<lines>" at the overlay's commit, of connectedhomeip.
	Source string `json:"source"`
	Note   string `json:"note"`
}

// Lists are what the overlay does not state.
type Lists struct {
	Gaps     []Gap      `json:"gaps"`
	Withheld []Withheld `json:"withheld"`
	Rejected []Rejected `json:"rejected"`
}

// Gap is an aspect or a member the XML does not settle: the preview keeps Ours.
// Reason says what the XML or the base states, and why the module keeps its
// value. "*" stands for one segment of the path.
type Gap struct {
	Path     string `json:"path"`
	Property string `json:"property"`
	Ours     string `json:"ours"`
	Reason   string `json:"reason"`
}

// Withheld is a cluster, a device type or an element the preview does not
// have although the XML has it. Reason says why.
type Withheld struct {
	Kind   string  `json:"kind"` // as Removed.Kind, field of a data type, command or event, or revision
	Path   string  `json:"path"`
	ID     *uint32 `json:"id,omitempty"` // of a cluster or a device type, the bit of a feature
	Reason string  `json:"reason"`

	// OptionalFor are the device types that gain an optional requirement of a
	// withheld cluster; the requirement is withheld with it.
	OptionalFor []string `json:"optionalFor,omitempty"`
}

// Rejected is a value of the ZAP XML. These values of the XML are not taken over.
type Rejected struct {
	Path   string `json:"path"`
	Aspect string `json:"aspect"`
	Zap    string `json:"zap"`
}

// Stamps are the ZAP files without the expected specification stamp.
type Stamps struct {
	Expected string  `json:"expected"`
	Files    []Stamp `json:"files"`
}

// Stamp is a ZAP file with another stamp, or none. It supplies nothing unless
// Released.
type Stamp struct {
	File     string `json:"file"`
	Stamp    string `json:"stamp"`
	Released bool   `json:"released,omitempty"`
	Reason   string `json:"reason"`
}
