// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/contract"
)

// Show prints changes with their values, which no verb does
// ([contract.Change.Format]), for a test's failure.
func Show(changes ...contract.Change) string {
	var b strings.Builder
	for _, c := range changes {
		fmt.Fprintf(&b, "\n  %v %v", c.Origin, c.Attributes)
		for _, v := range c.Values {
			old := "?"
			if v.HasOld {
				old = fmt.Sprintf("%#v", v.Old)
			}
			fmt.Fprintf(&b, " %v: %s -> %#v", v.ID, old, v.New)
		}
	}
	if len(changes) == 0 {
		return "nothing"
	}
	return b.String()
}
