// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import "thingfabric.dev/go-fabric/transport/udp"

// SetOpenListener sets [Config].OpenListener on a built bridge, for the
// external tests that build a bridge first and choose its socket after:
// false when b has started or takes TCP connections, whose listener
// shares the bound port.
func SetOpenListener(b *Bridge, open func() (*udp.Listener, error)) bool {
	if b == nil || open == nil || b.cfg.TCP.Incoming || b.startClaim.Load() {
		return false
	}
	b.cfg.OpenListener = open
	return true
}

// SkipRequiredPortCheck lets b start without its required ports, for the
// tests that drive a part of the bridge a port they do not attach never
// reaches ([skipRequiredPortCheck]).
func SkipRequiredPortCheck(b *Bridge) { skipRequiredPortCheck(b) }
