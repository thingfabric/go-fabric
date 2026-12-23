// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture is the statuscheck guard's negative case: each status
// type and each lossy format below is one the guard must flag.
package fixture

import (
	"errors"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
)

// private is a second status type.
type private struct{ msg string }

func (e private) Error() string                   { return e.msg }
func (private) MatterStatusCode() contract.Status { return contract.StatusFailure }

// embedded promotes spec.StatusError's status: a second type all the same.
type embedded struct{ *spec.StatusError }

// plain is an error without a status: not flagged.
type plain struct{}

func (plain) Error() string { return "plain" }

var errCause = errors.New("fixture: cause")

// secondStatus is a second IM status code type: the IM status rule
// flags it.
type secondStatus uint8

const (
	secondUnsupportedCommand secondStatus = 0x81
	secondConstraintError    secondStatus = 0x87
)

// notStatus is a uint8 enum with one of the two values only: not flagged.
type notStatus uint8

const notStatusConstraint notStatus = 0x87

// Unused keeps the fixture's constants referenced.
var Unused = []any{secondUnsupportedCommand, secondConstraintError, notStatusConstraint}

// Local declares a status type inside a function.
func Local() error {
	type local struct{ private }
	return local{}
}

// Formats holds one call per format case.
func Formats(n int) []error {
	return []error{
		spec.Errorf(contract.StatusFailure, "lossy: %v", errCause),
		spec.ClusterErrorf(contract.StatusFailure, 1, "lossy: %s", plain{}),
		spec.Errorf(contract.StatusFailure, "kept: %w", errCause),
		spec.Errorf(contract.StatusFailure, "number: %v", n),
		embedded{}, private{},
	}
}
