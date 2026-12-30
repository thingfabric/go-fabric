// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ReasonCode is what a [Reason] says, as a value a reader branches on;
// the text of a reason is for display only.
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
	// BridgedDeviceBasicInformation's ConfigurationVersion at every level.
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
	// because the element is mandatory at the pin; Overruled and Detail
	// are the removing policy's reason, its code and its detail
	// ([Decision].Policy names the policy).
	ReasonMandatoryAtPin
	// ReasonAbsentAtVersion: the Matter version of the policies does not
	// have the element, which another served version has; Detail is the
	// version. A device type it is said of withholds its endpoint
	// ([ErrWithheld]).
	ReasonAbsentAtVersion
	// ReasonWithheldAtVersion: the module does not serve a feature the
	// Matter version of the policies has, and the element that selects it
	// withholds its endpoint ([ErrWithheld]); Detail says why. Only a version
	// in preview has such features ([Report].VersionState).
	ReasonWithheldAtVersion
)

// versionPolicyName names the Matter version in a [Decision] it decides.
const versionPolicyName = "version"

// AbsentAtVersion is the decision on el, an element version does not have and
// another Matter version has ([schema.VersionProfile.Foreign]): it is not
// served. A device type is kept, and withholds its endpoint ([ErrWithheld]).
func AbsentAtVersion(el Element, version Version) Decision {
	d := Decision{Element: el, Policy: versionPolicyName, Verdict: Remove, Reason: Reason{Code: ReasonAbsentAtVersion, Detail: string(version)}}
	if el.Kind == KindDeviceType {
		d.Verdict = Keep
	}
	return d
}

var reasonCodeNames = map[ReasonCode]string{
	0: "", ReasonCustom: "custom", ReasonExtensionNotEnabled: "extension-not-enabled",
	ReasonAbsentAtLevel: "absent-at-level", ReasonWithheld: "withheld",
	ReasonFeatureSetInvalid: "feature-set-invalid", ReasonSurfaceChangeSignal: "surface-change-signal",
	ReasonServerInternal: "server-internal", ReasonProfileRemove: "profile-remove",
	ReasonProfileWarn: "profile-warn", ReasonMandatoryAtPin: "mandatory-at-pin",
	ReasonAbsentAtVersion: "absent-at-version", ReasonWithheldAtVersion: "withheld-at-version",
}

// String returns the code's name ("" for no reason, "custom",
// "extension-not-enabled", "absent-at-level", "withheld",
// "feature-set-invalid", "surface-change-signal", "server-internal",
// "profile-remove", "profile-warn", "mandatory-at-pin",
// "absent-at-version").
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
	// Overruled is, for [ReasonMandatoryAtPin], the code of the removing
	// policy's reason, whose detail is Detail; 0 for every other code.
	Overruled ReasonCode
}

// WithheldAtVersion is the decision on el, a feature the Matter version has and
// the module does not serve, for the reason why: the endpoint that selects it
// is withheld ([ErrWithheld]), never served without it in silence.
func WithheldAtVersion(el Element, why string) Decision {
	return Decision{Element: el, Policy: versionPolicyName, Verdict: Keep, Reason: Reason{Code: ReasonWithheldAtVersion, Detail: why}}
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
		return "kept: surface-change signal"
	case ReasonServerInternal:
		return "kept: server-internal, not level-controlled"
	case ReasonProfileRemove:
		return "removed by profile " + r.Detail
	case ReasonAbsentAtVersion:
		return "not in Matter " + r.Detail
	case ReasonWithheldAtVersion:
		return "withheld: " + r.Detail
	case ReasonMandatoryAtPin:
		return "kept: mandatory at pin (" + r.overruled().String() + ")"
	default:
		return r.Code.String() + ": " + r.Detail
	}
}

// overruled is the removing policy's reason a [ReasonMandatoryAtPin]
// reason carries.
func (r Reason) overruled() Reason { return Reason{Code: r.Overruled, Detail: r.Detail} }

// admit is the reason [Evaluate] records for r, which a policy returned;
// host reports that the policy is a host's ([Policies].Custom). A host's
// reason other than [ReasonCustom] — a built-in code, a code without a
// name, a Detail without a code — and a built-in policy's reason without
// a named code become ReasonCustom with the reason's text as the Detail,
// so a host cannot claim a built-in code and every report marshals.
func admit(r Reason, host bool) Reason {
	_, named := reasonCodeNames[r.Code]
	switch {
	case r.IsZero():
		return r
	case host && r.Code == ReasonCustom:
		return Reason{Code: ReasonCustom, Detail: r.Detail}
	case host || !named || r.Code == 0:
		return Reason{Code: ReasonCustom, Detail: r.String()}
	default:
		return r
	}
}

// wireReason is a [Reason] in a report's JSON: {"code", "detail",
// "overruled"}, each key left out when empty, so no reason is {}.
type wireReason struct {
	Code      ReasonCode `json:"code,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	Overruled ReasonCode `json:"overruled,omitempty"`
}

func reasonWire(r Reason) *wireReason {
	return &wireReason{Code: r.Code, Detail: r.Detail, Overruled: r.Overruled}
}

// UnmarshalJSON reads the object and rejects the text form a report held
// earlier an overruled code beside a code other than
// [ReasonMandatoryAtPin] and a detail without a code; an unknown code
// fails its [ReasonCode.UnmarshalText].
func (w *wireReason) UnmarshalJSON(b []byte) error {
	if err := structured(b, "reason"); err != nil {
		return err
	}
	type plain wireReason
	if err := json.Unmarshal(b, (*plain)(w)); err != nil {
		return err
	}
	switch {
	case w.Overruled != 0 && w.Code != ReasonMandatoryAtPin:
		return fmt.Errorf("surface: report reason %q overrules %q; only %q does", w.Code, w.Overruled, ReasonMandatoryAtPin)
	case w.Code == 0 && w.Detail != "":
		return fmt.Errorf("surface: report reason has the detail %q and no code", w.Detail)
	}
	return nil
}

func (w *wireReason) value() Reason {
	return Reason{Code: w.Code, Detail: w.Detail, Overruled: w.Overruled}
}

// structured fails unless b, the JSON value of the report's key, is an
// object: a string is the text form a report held before the text
// encoding was replaced.
func structured(b []byte, key string) error {
	b = bytes.TrimLeft(b, " \t\r\n")
	switch {
	case len(b) > 0 && b[0] == '{':
		return nil
	case len(b) > 0 && b[0] == '"':
		return fmt.Errorf("surface: report written before the text encoding was replaced: %q is text, not an object; this version reads only the structured form", key)
	default:
		return fmt.Errorf("surface: report %q is %.20s, not an object", key, b)
	}
}

// required fails when the report's key is missing (nil).
func required[T any](v *T, key string) error {
	if v == nil {
		return fmt.Errorf("surface: report has no %q", key)
	}
	return nil
}
