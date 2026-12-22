// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// TestEventTriggers arms the root GeneralDiagnostics' TestEventTrigger
// (Matter Core §11.12.7.1): the device's test enable key and the host's own
// trigger handlers. A device in the field arms none.
//
// A trigger that passed the key check goes to the handlers in order —
// first the cluster servers of the node's topology that handle test event
// triggers themselves ([contract.TestEventTriggerHandler]), endpoint by
// endpoint in number order and on an endpoint in the order it serves them,
// then Handlers — and stops at the first that takes it, as
// connectedhomeip's TestEventTriggerDelegate asks its handler list
// (src/app/TestEventTriggerDelegate.h:75-88 at 043d5633) — the order and
// the stop, not the choice of servers. A trigger whose endpoint bits
// ([contract.TestEventTriggerEndpointMask]) name an endpoint is offered to
// that endpoint's servers only; endpoint bits of 0 offer it to every
// endpoint's. That selection is this module's own: connectedhomeip's
// handlers clear the endpoint bits before they compare
// (BooleanStateConfigurationTestEventTriggerHandler.cpp:26 at 043d5633),
// and matter.js's test node asks its endpoints in order without reading
// them (support/chip-testing/src/cluster/TestGeneralDiagnosticsServer.ts:
// 25-36 at effbe2151); see notes/parity/by_design.md
// BD-chip-TestEventTriggers-PerServer. Handlers receive every trigger,
// endpoint bits included. A trigger whose code — the trigger without its endpoint bits —
// is 0 reaches no handler and answers InvalidCommand, which
// TC-DGGEN-2.3 step 3 requires (Test_TC_DGGEN_2_3.yaml:64-77 at 043d5633).
// When no handler takes the trigger, the last one's error answers:
// InvalidCommand, or the status a [contract.StatusError] carries.
type TestEventTriggers struct {
	// EnableKey is the test enable key, 16 bytes; nil or all-zero leaves
	// TestEventTrigger and PayloadTestRequest disabled
	// (mattercore.GeneralDiagnosticsConfig.TestEnableKey).
	EnableKey []byte
	// Handlers are the host's own handlers: the actions of a device the
	// module does not model — the device simulation behind a cluster's
	// trigger codes, which connectedhomeip implements in its example apps
	// rather than in its cluster servers.
	Handlers []contract.TestEventTriggerHandler
}

// testEventTriggerConfig is the node's [TestEventTriggers].
func (n *Node) testEventTriggerConfig() TestEventTriggers {
	return n.cfg.TestEventTriggers
}

// testEventTriggers is the node's handler of the root GeneralDiagnostics'
// TestEventTrigger: the topology's servers, then the host's handlers.
func (n *Node) testEventTriggers() contract.TestEventTriggerHandler {
	return nodeTestEventTriggers{topology: n.br.Topology, host: slices.Clone(n.testEventTriggerConfig().Handlers)}
}

// nodeTestEventTriggers asks the topology's handlers, then host
// ([TestEventTriggers]).
type nodeTestEventTriggers struct {
	topology func() *endpoint.Topology
	host     []contract.TestEventTriggerHandler
}

// HandleTestEventTrigger implements [contract.TestEventTriggerHandler].
func (t nodeTestEventTriggers) HandleTestEventTrigger(ctx context.Context, trigger uint64) error {
	if trigger&^contract.TestEventTriggerEndpointMask == 0 {
		return fmt.Errorf("%w: 0x%016X, code 0 is no handler's", contract.ErrUnknownTestEventTrigger, trigger)
	}
	err := fmt.Errorf("%w: 0x%016X", contract.ErrUnknownTestEventTrigger, trigger)
	for _, h := range slices.Concat(t.servers(trigger), t.host) {
		if err = h.HandleTestEventTrigger(ctx, trigger); err == nil {
			return nil
		}
	}
	return err
}

// servers are the topology's servers that handle test event triggers, on
// the endpoint trigger's endpoint bits name or, with none named, on every
// endpoint: endpoints in number order, servers in the order each serves
// them.
func (t nodeTestEventTriggers) servers(trigger uint64) []contract.TestEventTriggerHandler {
	topo := t.topology()
	if topo == nil {
		return nil
	}
	at := datatype.EndpointNumber((trigger & contract.TestEventTriggerEndpointMask) >> 32) //nolint:gosec // the 16 endpoint bits
	eps := slices.DeleteFunc(slices.Clone(topo.Endpoints), func(ep *endpoint.Endpoint) bool { return ep == nil })
	slices.SortStableFunc(eps, func(a, b *endpoint.Endpoint) int { return cmp.Compare(a.ID, b.ID) })
	var out []contract.TestEventTriggerHandler
	for _, ep := range eps {
		if at != 0 && ep.ID != at {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if h, ok := srv.(contract.TestEventTriggerHandler); ok {
				out = append(out, h)
			}
		}
	}
	return out
}
