// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package fixture is the statuscheck guard's negative case: each status
// type and each lossy format below is one the guard must flag.
package fixture

import (
	"errors"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/im"
)

// private is a second status type.
type private struct{ msg string }

func (e private) Error() string                   { return e.msg }
func (private) MatterStatusCode() im.StatusCode { return im.StatusFailure }

// embedded promotes spec.StatusError's status: a second type all the same.
type embedded struct{ *spec.StatusError }

// plain is an error without a status: not flagged.
type plain struct{}

func (plain) Error() string { return "plain" }

var errCause = errors.New("fixture: cause")

// Local declares a status type inside a function.
func Local() error {
	type local struct{ private }
	return local{}
}

// Formats holds one call per format case.
func Formats(n int) []error {
	return []error{
		spec.Errorf(im.StatusFailure, "lossy: %v", errCause),
		spec.ClusterErrorf(im.StatusFailure, 1, "lossy: %s", plain{}),
		spec.Errorf(im.StatusFailure, "kept: %w", errCause),
		spec.Errorf(im.StatusFailure, "number: %v", n),
		embedded{}, private{},
	}
}
