// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "context"

// StateKeeper is the optional capability of a [ClusterServer] with a state that
// has to outlive it and that neither its attributes nor a [TimedState] say: what an
// EnergyEvse was allowed by its last commands, which DeviceEnergyManagement
// session an appliance is in, that the user opted out.
//
// Two things keep it. The node stores it while the server is served
// (docs/guides/persistence.md) and gives it to the server of a later start, or to
// the one of an endpoint that comes back. The bridge has a closed server hand what
// runs to the one that serves the same cluster of the same endpoint from then on.
//
// A server that wraps another one forwards the four methods; one that hides them
// loses the state with the server.
type StateKeeper interface {
	// MatterKeptState is the state as the next start needs it, in the server's own
	// form; empty for none. It calls nobody.
	MatterKeptState() string
	// OnMatterKeptState calls cb after each change of it, holding no lock of the
	// server. It returns a closure that ends the subscription.
	OnMatterKeptState(cb func(ctx context.Context)) (unsubscribe func())
	// MatterRestoreState gives a server that is not served yet the state stored
	// last. A server a command or its host has changed since it was made knows
	// better and keeps its own. The error is of a state it cannot read, which
	// changes nothing.
	MatterRestoreState(ctx context.Context, state string) error
	// MatterHandOver gives what a closed server has to successor, which serves its
	// place now, and ends what successor does not take. Nil is nobody: the endpoint
	// is gone, or the node was reset. What a command still running on the closed
	// server leaves goes the same way when it ends. A server that is served again
	// ends the hand-over.
	MatterHandOver(ctx context.Context, successor ClusterServer)
}
