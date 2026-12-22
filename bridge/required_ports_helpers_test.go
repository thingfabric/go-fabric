// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// skipRequiredPortCheck lets b start without its required ports
// ([ErrPortMissing]). Tests only: a test that drives one part of the
// bridge — its listener, its lifecycle, one handshake — attaches what that
// part reaches and no more; the reference host wiring
// (host_without_facade_test.go) and TestStartRefusesAMissingRequiredPort
// keep the check.
func skipRequiredPortCheck(b *Bridge) {
	b.mu.Lock()
	b.requiredPortsUnchecked = true
	b.mu.Unlock()
}
