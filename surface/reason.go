// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package surface

// ReasonCode is what a [Reason] says, as a value a reader branches on;
// the text of a reason is for display only (review finding #127).
type ReasonCode uint8

// Reason codes. The zero value is no reason: a plain Keep.
const (
	// ReasonCustom is a host policy's own reason; Detail is its text.
	// [Evaluate] gives a reason with text and no code this code.
	ReasonCustom ReasonCode = iota + 1
	// ReasonExtensionNotEnabled: the reference policy refuses an
	// ahead-of-matter.js element whose register row is not in
	// [Policies].Extensions; Detail is the row's ID.
	ReasonExtensionNotEnabled
	// ReasonAbsentAtLevel: the level policy removes an element the level
	// does not know; Detail is the level.
	ReasonAbsentAtLevel
	// ReasonWithheld: the level policy keeps an element that withholds its
	// endpoint ([ErrWithheld]); Detail is the level.
	ReasonWithheld
	// ReasonFeatureSetInvalid: the level policy keeps a feature the level
	// does not know because the cluster's remaining selection fails its
	// conformance at the pin without it.
	ReasonFeatureSetInvalid
	// ReasonSurfaceChangeSignal: the level policy keeps
	// BridgedDeviceBasicInformation's ConfigurationVersion at every level
	// (concept v11 §D.9).
	ReasonSurfaceChangeSignal
	// ReasonServerInternal: the level policy keeps an effective element
	// the level does not know that no candidate decided — a hand-written
	// server's own choice ([Policies.ServerInternal]).
	ReasonServerInternal
	// ReasonProfileRemove: a controller profile's Reproduced remove rule
	// removes the element; Detail is "<profile>: <the rule's reason>
	// (<its source>)".
	ReasonProfileRemove
	// ReasonProfileWarn: a controller profile's rules warn about the
	// element; Detail is every matching rule as "warning (<confidence>)
	// profile <profile>: <reason> (<source>)", joined by "; ".
	ReasonProfileWarn
	// ReasonMandatoryAtPin: [Evaluate] kept an element a policy removed,
	// because the element is mandatory at the pin; Detail is the text of
	// the removing policy's reason ([Decision].Policy names the policy).
	ReasonMandatoryAtPin
)

var reasonCodeNames = map[ReasonCode]string{
	0: "", ReasonCustom: "custom", ReasonExtensionNotEnabled: "extension-not-enabled",
	ReasonAbsentAtLevel: "absent-at-level", ReasonWithheld: "withheld",
	ReasonFeatureSetInvalid: "feature-set-invalid", ReasonSurfaceChangeSignal: "surface-change-signal",
	ReasonServerInternal: "server-internal", ReasonProfileRemove: "profile-remove",
	ReasonProfileWarn: "profile-warn", ReasonMandatoryAtPin: "mandatory-at-pin",
}

// String returns the code's name ("" for no reason, "custom",
// "extension-not-enabled", "absent-at-level", "withheld",
// "feature-set-invalid", "surface-change-signal", "server-internal",
// "profile-remove", "profile-warn", "mandatory-at-pin").
func (c ReasonCode) String() string { return enumName(reasonCodeNames, c) }

// MarshalText implements [encoding.TextMarshaler].
func (c ReasonCode) MarshalText() ([]byte, error) { return marshalEnum(reasonCodeNames, c) }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (c *ReasonCode) UnmarshalText(b []byte) error { return unmarshalEnum(reasonCodeNames, c, b) }

// Reason is why a policy judged an element as it did: a code and the
// detail the code names (see each code). The zero value is no reason.
type Reason struct {
	Code   ReasonCode
	Detail string
}

// IsZero reports whether r is no reason.
func (r Reason) IsZero() bool { return r == Reason{} }

// String renders r for display: "absent at level 1.4.2", "kept: mandatory
// at pin (absent at level 1.4.2)", a host policy's own text; "" for no
// reason. A reader branches on [Reason].Code, never on this text.
func (r Reason) String() string {
	switch r.Code {
	case 0, ReasonCustom, ReasonProfileWarn:
		return r.Detail
	case ReasonExtensionNotEnabled:
		return "ahead-of-matter.js row " + r.Detail + " is not enabled (surface.Policies.Extensions)"
	case ReasonAbsentAtLevel:
		return "absent at level " + r.Detail
	case ReasonWithheld:
		return "withheld: absent at level " + r.Detail
	case ReasonFeatureSetInvalid:
		return "kept: feature selection invalid at pin without it"
	case ReasonSurfaceChangeSignal:
		return "kept: surface-change signal (concept v11 D.9)"
	case ReasonServerInternal:
		return "kept: server-internal, not level-controlled"
	case ReasonProfileRemove:
		return "removed by profile " + r.Detail
	case ReasonMandatoryAtPin:
		return "kept: mandatory at pin (" + r.Detail + ")"
	default:
		return r.Code.String() + ": " + r.Detail
	}
}
