// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"errors"
	"testing"
)

// TestDNLimitCountsWhatTheNameCarries: a subject or an issuer with six
// attributes is refused whether or not the name states their order; five are
// not.
func TestDNLimitCountsWhatTheNameCarries(t *testing.T) {
	t.Parallel()
	name := func(cats int, ordered bool) DistinguishedName {
		dn := DistinguishedName{
			MatterNodeID: 1, HasNodeID: true, MatterFabricID: 2, HasFabricID: true,
			Attributes: []DNAttribute{{Tag: 1, Value: "node"}},
		}
		for i := range cats {
			dn.CASEAuthTags = append(dn.CASEAuthTags, uint32(i+1)<<16|1) //nolint:gosec // a handful
		}
		if ordered {
			dn.Order = canonicalDNOrder(&dn)
		}
		return dn
	}
	for _, ordered := range []bool{true, false} {
		for cats, refused := range map[int]bool{2: false, 3: true} {
			for part, c := range map[string]*Certificate{"subject": {Subject: name(cats, ordered)}, "issuer": {Issuer: name(cats, ordered)}} {
				if err := checkDNLimits(c, "NOC"); errors.Is(err, ErrMalformed) != refused {
					t.Errorf("%s of %d attributes, order stated %v: %v, refused want %v", part, cats+3, ordered, err, refused)
				}
			}
		}
	}
}
