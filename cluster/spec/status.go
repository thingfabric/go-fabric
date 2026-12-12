// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// StatusError carries an exact IM status to the dispatcher: the one
// typed error a server spells a wire status with (ADR 0026 principle 8),
// which the dispatcher maps to the status by type, never by its text.
// A cluster-specific status (Matter §10.6.2.2 StatusIB.ClusterStatus)
// travels in the same type ([ClusterErrorf]); no server declares a status
// type of its own (script/statuscheck holds cluster/** to it).
type StatusError struct {
	Status contract.Status
	// ClusterStatus is the cluster-specific status sent beside Status;
	// nil sends none.
	ClusterStatus *uint8
	Msg           string
	// wrapped are the errors the message wrapped with %w ([Errorf]).
	wrapped []error
}

// Error implements error.
func (e *StatusError) Error() string { return e.Msg }

// Unwrap returns the errors [Errorf] wrapped with %w, so errors.Is and
// errors.As reach a sentinel the message wraps.
func (e *StatusError) Unwrap() []error { return e.wrapped }

// MatterStatusCode implements [im.StatusCodeError].
func (e *StatusError) MatterStatusCode() contract.Status { return e.Status }

// MatterClusterStatus implements [im.MatterClusterStatusError]: the
// cluster-specific status and whether the error carries one.
func (e *StatusError) MatterClusterStatus() (uint8, bool) {
	if e.ClusterStatus == nil {
		return 0, false
	}
	return *e.ClusterStatus, true
}

// Errorf returns a [StatusError] with status and a formatted message;
// a %w verb wraps its operand as [fmt.Errorf] does.
func Errorf(status contract.Status, format string, args ...any) error {
	return newStatusError(status, format, args...)
}

// ClusterErrorf is [Errorf] with a cluster-specific status beside status
// (Matter §10.6.2.2): the dispatcher answers StatusIB with both, as for
// AdministratorCommissioning's Busy — FAILURE with the cluster status
// 0x02.
func ClusterErrorf(status contract.Status, clusterStatus uint8, format string, args ...any) error {
	e := newStatusError(status, format, args...)
	e.ClusterStatus = &clusterStatus
	return e
}

// newStatusError builds the [StatusError] of [Errorf] and [ClusterErrorf].
func newStatusError(status contract.Status, format string, args ...any) *StatusError {
	err := fmt.Errorf(format, args...)
	e := &StatusError{Status: status, Msg: err.Error()}
	switch u := err.(type) { //nolint:errorlint // the wrapping fmt.Errorf built, not a chain
	case interface{ Unwrap() error }:
		e.wrapped = []error{u.Unwrap()}
	case interface{ Unwrap() []error }:
		e.wrapped = u.Unwrap()
	}
	return e
}

var (
	_ im.StatusCodeError          = (*StatusError)(nil)
	_ im.MatterClusterStatusError = (*StatusError)(nil)
)
