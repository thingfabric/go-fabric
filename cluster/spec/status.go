// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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

// StatusDef describes the snapshot's global datatype "status" — the
// Interaction Model status code, typed once as [contract.Status]: a
// generated field of it (Groups' AddGroupResponse.Status, Thermostat's
// AtomicResponse.StatusCode, ...) is a contract.Status and names this
// descriptor (WC-C6-GEN-1). script/clustergen's
// TestStatusDefIsTheSnapshotStatus holds it to parity/schema.json, value
// for value and in its order.
var StatusDef = &Enum{Name: "status", Bits: 8, Values: []EnumValue{
	{Value: uint64(contract.StatusSuccess), Name: "Success"},
	{Value: uint64(contract.StatusFailure), Name: "Failure"},
	{Value: uint64(contract.StatusInvalidSubscription), Name: "InvalidSubscription"},
	{Value: uint64(contract.StatusUnsupportedAccess), Name: "UnsupportedAccess"},
	{Value: uint64(contract.StatusUnsupportedEndpoint), Name: "UnsupportedEndpoint"},
	{Value: uint64(contract.StatusInvalidAction), Name: "InvalidAction"},
	{Value: uint64(contract.StatusUnsupportedCommand), Name: "UnsupportedCommand"},
	{Value: uint64(contract.StatusInvalidCommand), Name: "InvalidCommand"},
	{Value: uint64(contract.StatusUnsupportedAttribute), Name: "UnsupportedAttribute"},
	{Value: uint64(contract.StatusConstraintError), Name: "ConstraintError"},
	{Value: uint64(contract.StatusUnsupportedWrite), Name: "UnsupportedWrite"},
	{Value: uint64(contract.StatusResourceExhausted), Name: "ResourceExhausted"},
	{Value: uint64(contract.StatusNotFound), Name: "NotFound"},
	{Value: uint64(contract.StatusInvalidDataType), Name: "InvalidDataType"},
	{Value: uint64(contract.StatusUnsupportedRead), Name: "UnsupportedRead"},
	{Value: uint64(contract.StatusDataVersionMismatch), Name: "DataVersionMismatch"},
	{Value: uint64(contract.StatusTimeout), Name: "Timeout"},
	{Value: uint64(contract.StatusUnsupportedNode), Name: "UnsupportedNode"},
	{Value: uint64(contract.StatusBusy), Name: "Busy"},
	{Value: uint64(contract.StatusAccessRestricted), Name: "AccessRestricted"},
	{Value: uint64(contract.StatusUnsupportedCluster), Name: "UnsupportedCluster"},
	{Value: uint64(contract.StatusNeedsTimedInteraction), Name: "NeedsTimedInteraction"},
	{Value: uint64(contract.StatusUnsupportedEvent), Name: "UnsupportedEvent"},
	{Value: uint64(contract.StatusPathsExhausted), Name: "PathsExhausted"},
	{Value: uint64(contract.StatusTimedRequestMismatch), Name: "TimedRequestMismatch"},
	{Value: uint64(contract.StatusFailsafeRequired), Name: "FailsafeRequired"},
	{Value: uint64(contract.StatusInvalidInState), Name: "InvalidInState"},
	{Value: uint64(contract.StatusNoCommandResponse), Name: "NoCommandResponse"},
	{Value: uint64(contract.StatusTermsAndConditionsChanged), Name: "TermsAndConditionsChanged"},
	{Value: uint64(contract.StatusMaintenanceRequired), Name: "MaintenanceRequired"},
	{Value: uint64(contract.StatusDynamicConstraintError), Name: "DynamicConstraintError"},
	{Value: uint64(contract.StatusAlreadyExists), Name: "AlreadyExists"},
	{Value: uint64(contract.StatusInvalidTransportType), Name: "InvalidTransportType"},
}}
