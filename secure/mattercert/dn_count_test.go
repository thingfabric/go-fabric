// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"errors"
	"testing"
)

// TestDNLimitCountsEveryAttribute: a subject or an issuer of six attributes is
// refused, of whatever kind they are; one of five is not.
func TestDNLimitCountsEveryAttribute(t *testing.T) {
	t.Parallel()
	five := DistinguishedName{{Tag: DNNodeID, ID: 1}, {Tag: DNFabricID, ID: 2}, {Tag: 1, Text: "node"}, {Tag: DNCASEAuthTag, ID: 0x1_0001}, {Tag: DNCASEAuthTag, ID: 0x2_0001}}
	for refused, name := range map[bool]DistinguishedName{false: five, true: with(five, DNCASEAuthTag, 0x1_0001, 0x2_0001, 0x3_0001)} {
		for part, c := range map[string]*Certificate{"subject": {Subject: name}, "issuer": {Issuer: name}} {
			if err := checkDNLimits(c, "NOC"); errors.Is(err, ErrMalformed) != refused {
				t.Errorf("%s of %d attributes: %v, refused want %t", part, len(name), err, refused)
			}
		}
	}
}
