// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"errors"
	"fmt"
	"io"
	"net/http"
)

// IsTransient reports whether err, of a [Client] or an [OTAVersions], says that
// nothing was learned and the same request may succeed later: the ledger or the
// image's server was not reached, broke off, or answered that it cannot answer
// now, or something else than the ledger answered. An answer, also one this
// client cannot use, is not transient: the record is absent ([IsNotFound]), of an
// unknown schema version, or the image is not the one the record describes. An
// err that joins several is transient when one of them is.
//
// It is what a caller that repeats a request decides by: a transient failure is
// worth an early second try, and any other is the same until the ledger changes.
func IsTransient(err error) bool {
	if t, ok := err.(interface{ transient() bool }); ok { //nolint:errorlint // the recursion below is the unwrapping
		return t.transient()
	}
	switch u := err.(type) { //nolint:errorlint // as above
	case interface{ Unwrap() error }:
		return IsTransient(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if IsTransient(e) {
				return true
			}
		}
	}
	return false
}

// The gRPC codes with which the ledger says that it did not get to an answer, and
// the 0 of an error body that is not the ledger's, a proxy's for one.
const (
	codeNone              = 0
	codeUnknown           = 2
	codeDeadlineExceeded  = 4
	codeResourceExhausted = 8
	codeAborted           = 10
	codeInternal          = 13
	codeUnavailable       = 14
)

// transient: a request that failed has a cause; the ledger's own error says
// by its code whether it is an answer.
func (e *ResponseError) transient() bool {
	if e.Err != nil {
		return true
	}
	switch e.Code {
	case codeNone, codeUnknown, codeDeadlineExceeded, codeResourceExhausted, codeAborted, codeInternal, codeUnavailable:
		return true
	}
	return false
}

// transferError is a download whose connection failed.
type transferError struct{ err error }

func (e *transferError) Error() string   { return e.err.Error() }
func (e *transferError) Unwrap() error   { return e.err }
func (e *transferError) transient() bool { return true }

// statusError is a download the server refused.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("%d %s", int(e), http.StatusText(int(e))) }

func (e statusError) transient() bool {
	return e >= 500 || e == http.StatusRequestTimeout || e == http.StatusTooManyRequests
}

// transferReader marks the errors of a download's body, so that they stay apart
// from those of the writer it is copied to.
type transferReader struct{ body io.Reader }

func (r transferReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &transferError{err}
	}
	return n, err
}
