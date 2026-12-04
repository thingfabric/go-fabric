// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// StatusError carries an exact IM status to the dispatcher: the one
// typed error a server spells a wire status with (ADR 0026 principle 8),
// which the dispatcher maps to the status by type, never by its text.
type StatusError struct {
	Status im.StatusCode
	Msg    string
	// wrapped are the errors the message wrapped with %w ([Errorf]).
	wrapped []error
}

// Error implements error.
func (e *StatusError) Error() string { return e.Msg }

// Unwrap returns the errors [Errorf] wrapped with %w, so errors.Is and
// errors.As reach a sentinel the message wraps.
func (e *StatusError) Unwrap() []error { return e.wrapped }

// MatterStatusCode implements [im.StatusCodeError].
func (e *StatusError) MatterStatusCode() im.StatusCode { return e.Status }

// Errorf returns a [StatusError] with status and a formatted message;
// a %w verb wraps its operand as [fmt.Errorf] does.
func Errorf(status im.StatusCode, format string, args ...any) error {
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

// CarriesStatus reports whether err names the wire status it answers by
// type: a host's [contract.StatusError] (by value or by pointer — the
// facade's way to carry a status, contract/status.go) or an
// [im.StatusCodeError] (a server's own, [StatusError] among them). A
// server that forwards a port's refusal returns such an error as is — the
// dispatcher answers the status it names (endpoint classifyError) — and
// wraps any other in FAILURE.
func CarriesStatus(err error) bool {
	if _, ok := hostStatus(err); ok {
		return true
	}
	_, ok := errors.AsType[im.StatusCodeError](err)
	return ok
}

// StatusOf is the IM status err answers: Success for nil, the status a
// [CarriesStatus] error names, FAILURE for any other error and for a host
// status naming Success (an error never answers Success) — as the
// dispatcher answers them, in its order (a host's status first). A
// cluster-specific status the error carries is not part of it.
func StatusOf(err error) im.StatusCode {
	if err == nil {
		return im.StatusSuccess
	}
	if se, ok := hostStatus(err); ok {
		if se.Status == uint8(im.StatusSuccess) {
			return im.StatusFailure
		}
		return im.StatusCode(se.Status)
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return im.StatusFailure
}

// hostStatus is the [contract.StatusError] in err's chain, by value or by
// pointer (the dispatcher's hostStatusError).
func hostStatus(err error) (contract.StatusError, bool) {
	if se, ok := errors.AsType[contract.StatusError](err); ok {
		return se, true
	}
	if se, ok := errors.AsType[*contract.StatusError](err); ok && se != nil {
		return *se, true
	}
	return contract.StatusError{}, false
}

var _ im.StatusCodeError = (*StatusError)(nil)
