// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "errors"

// Error is the error of an operation that has a report: Err as the
// operation returned it, and the ID of its report. It adds nothing to
// Err's text, and errors.Is and errors.As see through it to Err's chain,
// so a caller that tests the error as before keeps working; one that
// wants the report takes the ID with errors.As or [ReportID]. Report is
// set where no keeper holds the report — a start that failed before the
// role's store was open — and [ReportOf] reads it.
type Error struct {
	ReportID string
	Err      error
	Report   *Report
}

func (e *Error) Error() string { return e.Err.Error() }

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }

// ReportID is the ID of the report err names, false when err carries
// none.
func ReportID(err error) (string, bool) {
	var e *Error
	if errors.As(err, &e) && e.ReportID != "" {
		return e.ReportID, true
	}
	return "", false
}

// ReportOf is the report err carries itself ([Error].Report), false when
// it carries none.
func ReportOf(err error) (*Report, bool) {
	var e *Error
	if errors.As(err, &e) && e.Report != nil {
		return e.Report, true
	}
	return nil, false
}

// The answers of every Diagnose… method of the node and the controller
// that has no report to cut, one pair for both roles.
var (
	// ErrNoRecorder: the diagnostic recorder the method reads does not
	// exist — a node New did not build, a controller without an OTA
	// provider asked for an update report.
	ErrNoRecorder = errors.New("diagreport: no diagnostic recorder")
	// ErrNoRecord: the recorder holds no record of what was asked for —
	// a peer the provider has not heard from since the start or the
	// last report of it, a node that runs no OTA requestor.
	ErrNoRecord = errors.New("diagreport: no record")
)
