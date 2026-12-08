// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import "thingfabric.dev/go-fabric/internal/coreseam"

// The one-way seams that set the SpecificationVersion a BasicInformation
// server reports and hook an ICDManagement server's registration
// commands; see the coreseam package doc for why they are not fields of
// Config.
func init() {
	coreseam.SetSpecificationVersion = func(b *BasicInformation, version uint32) {
		if b == nil || version == 0 {
			return
		}
		b.mu.Lock()
		b.specVersion = version
		b.mu.Unlock()
	}
	coreseam.ObserveICDRegistrations = func(m *ICDManagement, hook func(register bool) error) {
		m.mu.Lock()
		m.registrationHook = hook
		m.mu.Unlock()
	}
}
