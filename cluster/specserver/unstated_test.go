// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestUnstatedRevisionAndPriorityAreRefused: a server puts its revision and
// its events' priorities on the wire, so a definition whose source states none
// is served only once the host states them in a copy of its own.
func TestUnstatedRevisionAndPriorityAreRefused(t *testing.T) {
	t.Parallel()
	source := spec.Cluster{
		ID: 0xFFF1_FC30, Name: "Vendor",
		Events: []spec.Event{{ID: 0, Name: "seen", Priority: spec.PriorityUnstated}, {ID: 1, Name: "left", Priority: spec.PriorityInfo}},
	}
	refused := func(def *spec.Cluster, sel specserver.Selection, want string) {
		t.Helper()
		if _, err := specserver.NewElements(def, sel); !errors.Is(err, specserver.ErrUnstated) || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want ErrUnstated naming %q", err, want)
		}
	}
	seen := specserver.Selection{Events: []datatype.EventID{0}}
	refused(&source, seen, "revision")

	stated := source
	stated.Revision = 1
	refused(&stated, seen, "seen")
	if _, err := specserver.NewElements(&stated, specserver.Selection{Events: []datatype.EventID{1}}); err != nil {
		t.Errorf("a server without the event: %v", err)
	}

	stated.Events = append([]spec.Event(nil), source.Events...)
	stated.Events[0].Priority = spec.PriorityInfo
	if _, err := specserver.NewElements(&stated, seen); err != nil {
		t.Errorf("a definition that states both: %v", err)
	}
}
