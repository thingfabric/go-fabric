// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The one-way seams that set the SpecificationVersion a BasicInformation
// server reports, hook an ICDManagement server's registration commands and
// install the bridge's live PartsList on a Descriptor; see the coreseam
// package doc for why they are not fields of Config or public methods.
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
	coreseam.SetPartsListProvider = func(d *Descriptor, p func() []datatype.EndpointNumber) {
		d.setPartsListProvider(p)
	}
	coreseam.ObserveFailSafe = func(g *GeneralCommissioning, sink pairsignal.Sink) {
		if sink == nil {
			g.pairSink.Store(nil)
			return
		}
		g.pairSink.Store(&sink)
	}
	coreseam.ObserveWiFiConnect = func(w *WiFiNetworkCommissioning, sink pairsignal.Sink) {
		if sink == nil {
			w.pairSink.Store(nil)
			return
		}
		w.pairSink.Store(&sink)
	}
	coreseam.ObserveOTAProvider = func(p *OTAProvider, sink pairsignal.Sink) {
		if sink == nil {
			p.diagSink.Store(nil)
			return
		}
		p.diagSink.Store(&sink)
	}
	coreseam.ObserveOTARequestor = func(r *OTASoftwareUpdateRequestor, sink pairsignal.Sink) {
		if sink == nil {
			r.diagSink.Store(nil)
			return
		}
		r.diagSink.Store(&sink)
	}
}
