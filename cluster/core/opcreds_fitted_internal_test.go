// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"strings"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
)

// TestFittedCutsBothForms: the DebugText of a NOCResponse is cut to what the
// definition takes, whether the answer is the struct or a pointer to it, and
// the caller's own struct stays as it was. Anything else passes unchanged.
func TestFittedCutsBothForms(t *testing.T) {
	t.Parallel()
	const most = 16
	o := &OperationalCredentials{debugTextMax: most}
	long := strings.Repeat("x", 2*most)
	resp := opcredsdef.NocResponse{DebugText: &long}
	for name, in := range map[string]any{"a struct": resp, "a pointer": &resp} {
		got, ok := o.fitted(in).(opcredsdef.NocResponse)
		if !ok || got.DebugText == nil || len(*got.DebugText) != most {
			t.Errorf("%s: %+v, want a DebugText of %d bytes", name, got, most)
		}
	}
	if *resp.DebugText != long {
		t.Error("the caller's response was changed")
	}
	var none *opcredsdef.NocResponse
	for _, in := range []any{nil, none, "other"} {
		if got := o.fitted(in); got != in {
			t.Errorf("fitted(%v) = %v", in, got)
		}
	}
}
