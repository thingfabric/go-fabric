// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// TestDiagnoseFailure: a failed advertiser is one Error finding that
// names the failure; a serving one (nil) is none.
func TestDiagnoseFailure(t *testing.T) {
	t.Parallel()
	if got := mdns.DiagnoseFailure(nil); got != nil {
		t.Fatalf("DiagnoseFailure(nil) = %+v, want none", got)
	}
	err := fmt.Errorf("%w (v6): read: broken", mdns.ErrReceiveStopped)
	got := mdns.DiagnoseFailure(err)
	if len(got) != 1 || got[0].Code != mdns.CodeAdvertiserFailed || got[0].Severity != mdns.SeverityError ||
		!strings.Contains(got[0].Message, err.Error()) {
		t.Fatalf("DiagnoseFailure(%v) = %+v, want one %s error naming it", err, got, mdns.CodeAdvertiserFailed)
	}
}

// TestDiagnoseNotPublished: a refused record is an error finding that names the
// record and the reason.
func TestDiagnoseNotPublished(t *testing.T) {
	t.Parallel()
	if got := mdns.DiagnoseNotPublished("A-B", nil); got != nil {
		t.Errorf("no refusal: %+v", got)
	}
	got := mdns.DiagnoseNotPublished("A-B", errors.New("port taken"))
	if len(got) != 1 || got[0].Code != mdns.CodeNotPublished || got[0].Severity != mdns.SeverityError || got[0].Service != "A-B" || !strings.Contains(got[0].Message, "port taken") {
		t.Errorf("DiagnoseNotPublished = %+v", got)
	}
}
