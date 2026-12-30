// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versionseam carries the one-way seam through which the module's
// tests add a Matter version the module does not serve (ADR 0039): a preview
// whose revisions differ from every served version's, so a test sees a value
// that did not come from the version's profile, and the version the module
// holds the definitions of and does not serve yet.
//
// Direction of the edge: package schema installs [AddPreview] and
// [AddUnserved] from its init; internal/versiontest calls them. The seam names every type itself,
// so it is typed (ADR 0035). A version added here resolves like a served
// one and is listed nowhere: neither the served versions nor an error text
// names it.
package versionseam

import (
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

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
	// AddedDeviceTypes are the device types only it has.
	AddedDeviceTypes map[datatype.DeviceTypeID]AddedDeviceType
}

// AddedDeviceType is a device type of a preview alone: the definition of As
// under Name.
type AddedDeviceType struct {
	Name string
	As   datatype.DeviceTypeID
}

// AddPreview adds p to the versions that resolve. Adding a line again with
// the same call is no change; a line the module serves is refused by a
// panic, a test's build defect. Set by schema's init; nil until that
// package is linked. TESTING ONLY.
var AddPreview func(p Preview)

// AddUnserved makes a version resolve whose definitions the module holds and
// which it does not serve yet, and reports whether there is one of that line.
// Set by schema's init; nil until that package is linked. TESTING ONLY.
var AddUnserved func(line string) bool

// definitionLines are the served lines whose definitions the added previews
// use, by the preview's line.
var definitionLines struct {
	sync.RWMutex
	base map[string]string
}

// SetDefinitionLine states that the preview line uses the definitions of
// base. Schema's AddPreview calls it.
func SetDefinitionLine(line, base string) {
	definitionLines.Lock()
	defer definitionLines.Unlock()
	if definitionLines.base == nil {
		definitionLines.base = map[string]string{}
	}
	definitionLines.base[line] = base
}

// DefinitionLine is the line whose definitions line uses: its own, for a
// preview a test added the one it is based on.
func DefinitionLine(line string) string {
	definitionLines.RLock()
	defer definitionLines.RUnlock()
	if base, ok := definitionLines.base[line]; ok {
		return base
	}
	return line
}

// CommandError is the refusal of a declared handler by the cluster's server:
// the device kit leaves out the one of a command only another Matter version
// has, by its id.
type CommandError struct {
	Command datatype.CommandID
	Err     error
}

func (e *CommandError) Error() string { return e.Err.Error() }
func (e *CommandError) Unwrap() error { return e.Err }
