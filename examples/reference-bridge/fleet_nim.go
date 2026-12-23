// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync"

	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	tdirdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/thread"
)

// --- device: a network infrastructure manager -------------------------------

// demoNetworkManager is a Network Infrastructure Manager, the device type
// whose WiFiNetworkManagement shares a Wi-Fi network's credentials with
// the controllers that ask (TC-WIFINM-2.1, 2.2). The device type also
// mandates ThreadBorderRouterManagement, ThreadNetworkDiagnostics and
// ThreadNetworkDirectory; the module's servers of the first two run on a
// border router, and the daemon has no Thread radio (a scope boundary, not
// backlog), so they run on simBorderRouter: a SIMULATED border router that
// keeps the datasets a controller sets in memory and attaches to nothing.
// Its servers answer as the module's do; no Thread network exists behind
// them. The Thread certification families run against a real border
// router's API (--otbr, otbr.go), never against this one.
type demoNetworkManager struct {
	name string
	br   *simBorderRouter
}

// The Wi-Fi network the manager shares: credentials it knows from the
// start (WiFiNetworkManagement Ssid and the passphrase
// NetworkPassphraseRequest answers).
const (
	nimSSID       = "go-fabric-reference"
	nimPassphrase = "reference-passphrase"
)

func newDemoNetworkManager(name string) *demoNetworkManager {
	return &demoNetworkManager{name: name, br: &simBorderRouter{name: name + " (simulated border router)"}}
}

// device builds the manager with the network's credentials set.
func (m *demoNetworkManager) device(ctx context.Context, opts device.Options) (*device.NetworkInfrastructureManager, error) {
	d, err := device.NewNetworkInfrastructureManager(ctx, opts,
		tbrmdef.Declare{BorderRouter: m.br},
		tdirdef.Declare{})
	if err != nil {
		return nil, err
	}
	wifi := d.WiFiNetworkManagement().Host()
	if wifi == nil {
		return nil, fmt.Errorf("network manager: WiFiNetworkManagement is %T, not the module's server", d.WiFiNetworkManagement().Underlying())
	}
	if err := wifi.SetNetworkCredentials(ctx, []byte(nimSSID), []byte(nimPassphrase)); err != nil {
		return nil, fmt.Errorf("network manager: %w", err)
	}
	return d, nil
}

// simBorderRouter is the network manager's SIMULATED Thread border router
// (tbrmdef.BorderRouter): the active and pending datasets in memory, an
// active dataset "attached" the moment it is set, the previous one kept
// until the fail-safe commits or reverts it. It has no radio and no mesh:
// its diagnostics are those of a leader alone on its network while it has
// an active dataset, of a disabled interface without one.
type simBorderRouter struct {
	name string

	mu      sync.Mutex
	active  []byte
	pending []byte
	// previous is the active dataset before the last SetActiveDataset,
	// restored by RevertActiveDataset; staged tells whether one is
	// awaiting the commit.
	previous []byte
	staged   bool
}

var _ tbrmdef.BorderRouter = (*simBorderRouter)(nil)

// simBorderAgentID and simExtAddress are the simulated border router's
// fixed identities.
var (
	simBorderAgentID = []byte("go-fabric-sim-br")
	simExtAddress    = []byte{0x0F, 0xAB, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}
)

func (b *simBorderRouter) BorderRouterName(context.Context) string { return b.name }

func (b *simBorderRouter) BorderAgentID(context.Context) ([]byte, error) {
	return bytes.Clone(simBorderAgentID), nil
}

// ThreadVersion is the version the --otbr border router reports without
// its own (otbrThreadVersion).
func (b *simBorderRouter) ThreadVersion(context.Context) (uint16, error) {
	return otbrThreadVersion, nil
}

func (b *simBorderRouter) InterfaceEnabled(context.Context) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active != nil, nil
}

func (b *simBorderRouter) Dataset(_ context.Context, pending bool) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if pending {
		return bytes.Clone(b.pending), nil
	}
	return bytes.Clone(b.active), nil
}

func (b *simBorderRouter) SetActiveDataset(_ context.Context, dataset []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.staged {
		b.previous, b.staged = b.active, true
	}
	b.active = bytes.Clone(dataset)
	slog.Info("nim.border_router.active_dataset", slog.String("device", b.name), slog.Int("bytes", len(dataset)))
	return nil
}

func (b *simBorderRouter) CommitActiveDataset(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.previous, b.staged = nil, false
	return nil
}

func (b *simBorderRouter) RevertActiveDataset(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.staged {
		b.active, b.previous, b.staged = b.previous, nil, false
	}
	return nil
}

func (b *simBorderRouter) SetPendingDataset(_ context.Context, dataset []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = bytes.Clone(dataset)
	return nil
}

func (b *simBorderRouter) Diagnostics(context.Context) (thread.NodeDiagnostics, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	role := thread.RoleDisabled
	if b.active != nil {
		role = thread.RoleLeader
	}
	return thread.NodeDiagnostics{Role: role, ExtAddress: bytes.Clone(simExtAddress)}, nil
}
