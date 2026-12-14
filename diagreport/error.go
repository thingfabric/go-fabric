// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package diagreport

import "errors"

// Error is the error of a pairing attempt that has a report: Err as the
// attempt returned it, and the ID of its report. It adds nothing to Err's
// text, and errors.Is and errors.As see through it to Err's chain, so a
// caller that tests the error as before keeps working; one that wants the
// report takes the ID with errors.As or [ReportID].
type Error struct {
	ReportID string
	Err      error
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
