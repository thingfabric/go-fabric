// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestDiscoveredAddressesAreUnicastOnly: a discovered address meets the
// filter a hinted one meets (netiface.Unicast): an AAAA record of the
// node's host that names the link's all-nodes group is not attempted, the one beside it is.
func TestDiscoveredAddressesAreUnicastOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig507(t)
		p := r.peer("")
		r.nodeOnly()
		r.mdns.announce(t, aaaaRR(r.hostQ, "ff02::1", 120))
		r.connect(p)
		r.advance(time.Minute)
		if len(r.sent) == 0 {
			t.Fatal("no Sigma1 sent to the node's unicast address")
		}
		for _, s := range r.sent {
			if strings.HasPrefix(s.to, "[ff02::1") {
				t.Fatalf("Sigma1 sent to the all-nodes group %s; order: %s", s.to, r.order())
			}
		}
	})
}
