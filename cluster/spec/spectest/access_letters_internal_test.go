// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spectest

import (
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/schema"
)

// letterRecorder records Errorf.
type letterRecorder struct {
	testing.TB
	errs []string
}

func (r *letterRecorder) Helper() {}

func (r *letterRecorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// TestCheckEffectiveRefusesAnUnknownAccessLetter: a snapshot access letter
// the check has no constant for is a failure that names it, not a zero
// value that would compare equal to an unstated access.
func TestCheckEffectiveRefusesAnUnknownAccessLetter(t *testing.T) {
	t.Parallel()
	for kind, acc := range map[string]paritytest.Access{
		"rw":              {RW: "Q"},
		"fabric":          {Fabric: "Z"},
		"read privilege":  {ReadPriv: "X"},
		"write privilege": {WritePriv: "Y"},
	} {
		r := &letterRecorder{TB: t}
		checkEffective(r, "A.X", &paritytest.Effective{Access: &acc}, schema.Conformance{}, spec.Access{})
		if !strings.Contains(strings.Join(r.errs, "\n"), "access "+kind) {
			t.Errorf("unknown %s letter: %q, want a failure naming it", kind, r.errs)
		}
	}
	r := &letterRecorder{TB: t}
	checkEffective(r, "A.X", &paritytest.Effective{Access: &paritytest.Access{RW: "RW", Fabric: "F", ReadPriv: "V", WritePriv: "M"}},
		schema.Conformance{}, spec.Access{RW: spec.RWReadWrite, Fabric: spec.FabricScoped, Read: privileges["V"], Write: privileges["M"]})
	if len(r.errs) != 0 {
		t.Errorf("known letters: %q", r.errs)
	}
}
