// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package updateseam carries the one-way seam through which the update
// manager, controller/internal/updates, reaches the unexported helpers of
// the value package it serves, controller/softwareupdate: the period of a
// check policy, the check of a policy, and the stored images applicable to
// a node.
//
// Direction of the edge: package controller/softwareupdate installs every
// helper from its init; controller/internal/updates reads them once, at
// its own package initialisation, which Go orders after
// controller/softwareupdate's init. Exporting the helpers would put the
// manager's plumbing in front of every host of the value package; the seam
// sits under controller/internal, so only the controller's own packages
// can import it.
//
// This package must not import controller/softwareupdate (that package
// imports it), so each helper is held as any and carries its function
// type in its comment; controller/internal/updates asserts that type at
// initialisation, so a mismatch fails the first test that links the
// manager.
package updateseam

// The helpers, each set by controller/softwareupdate's init; nil until
// that package is linked.
var (
	// CheckInterval is func(softwareupdate.CheckPolicy) (time.Duration,
	// bool): the period of the periodic check; false under
	// CheckOnRequestOnly.
	CheckInterval any
	// ValidateCheck is func(softwareupdate.CheckPolicy) error: New's
	// check of the policy.
	ValidateCheck any
	// Applicable is func(*softwareupdate.Images, context.Context,
	// datatype.VendorID, uint16, uint32, softwareupdate.ModeSet)
	// ([]softwareupdate.StoredImage, []*softwareupdate.UnreadableImageError,
	// error): the stored images a node at the version can update to, and
	// those that could not be read (Images.applicable).
	Applicable any
)
