// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/facadeseam"
	"thingfabric.dev/go-fabric/internal/nodeseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/operational"
)

// setSpecificationVersion is cluster/core's hook (internal/coreseam, form
// V), asserted once here: node imports cluster/core, so its init has run.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var setSpecificationVersion = coreseam.SetSpecificationVersion.(func(*BasicInformationServer, uint32))

// The pairing recorder's observers of cluster/core (internal/coreseam,
// form V): the fail-safe's arms and ends with their cause, and the Wi-Fi
// driver's connect result where the server received it.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var (
	observeFailSafe     = coreseam.ObserveFailSafe.(func(*GeneralCommissioningServer, pairsignal.Sink))
	observeWiFiConnect  = coreseam.ObserveWiFiConnect.(func(*WiFiNetworkCommissioningServer, pairsignal.Sink))
	observeOTAProvider  = coreseam.ObserveOTAProvider.(func(*OTAProviderServer, pairsignal.Sink))
	observeOTARequestor = coreseam.ObserveOTARequestor.(func(*OTARequestorServer, pairsignal.Sink))
)

// The facade's setters of cluster/core and bridge (internal/facadeseam,
// form V), asserted once here: node imports both, so their inits have run.
//
//nolint:errcheck,forcetypeassert // a setter of the wrong type is a build defect: it panics at initialisation, by design
var (
	setOwedFabricEvent = facadeseam.SetOwedFabricEvent.(func(*OperationalCredentialsServer, func(ctx context.Context, hooks, ack func(context.Context))))
	setRollbackOwed    = facadeseam.SetRollbackOwed.(func(*OperationalCredentialsServer, func(retry func(ctx context.Context) (done bool))))
	setFabricStays     = facadeseam.SetFabricStays.(func(*OperationalCredentialsServer, func(fabricIndex datatype.FabricIndex)))
	ownFabricState     = facadeseam.OwnFabricState.(func(*Bridge))
)

func init() {
	nodeseam.UseSpecificationVersion = func(c *Config, version uint32) { c.specificationVersion = version }
	nodeseam.Sessions = func(n *Node) *operational.Manager { return n.sec.sessions }
}
