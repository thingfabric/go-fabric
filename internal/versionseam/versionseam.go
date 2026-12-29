// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versionseam carries the one-way seam through which the module's
// tests add a Matter version the module does not serve: a preview whose
// revisions differ from every served version's, so a test sees a value
// that did not come from the version's profile (ADR 0039).
//
// Direction of the edge: package schema installs [AddPreview] from its
// init; internal/versiontest calls it. The seam names every type itself,
// so it is typed (ADR 0035). A version added here resolves like a served
// one and is listed nowhere: neither the served versions nor an error text
// names it.
package versionseam

import "thingfabric.dev/go-fabric/datatype"

// Preview is a version a test adds: its line, its newest patch and the
// revisions it states. The cluster revisions, and every device type
// revision DeviceTypes does not name, are the newest served version's.
type Preview struct {
	Line                     string
	Level                    string
	SpecificationVersion     uint32
	DataModelRevision        uint16
	InteractionModelRevision datatype.InteractionModelRevision
	DeviceTypes              map[datatype.DeviceTypeID]uint16
}

// AddPreview adds p to the versions that resolve. Adding a line again with
// the same call is no change; a line the module serves is refused by a
// panic, a test's build defect. Set by schema's init; nil until that
// package is linked. TESTING ONLY.
var AddPreview func(p Preview)
