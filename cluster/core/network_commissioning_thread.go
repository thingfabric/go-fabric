// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/thread"
)

// Parts of this file are ported from connectedhomeip:
//   - src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.cpp: the staged network, its backup and its commands;
//   - src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.h: the rules cited below;
//   - src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp: the SSID a scan accepts, and the commit.

// ThreadNetworkCommissioning is the NetworkCommissioning cluster (0x0031)
// with the Thread feature over a Thread Border Router's
// [tbrmdef.BorderRouter], the one cluster/threadbr's management server
// manages. Both clusters then reflect one network, as the border router's
// device type demands of an endpoint that is a secondary network
// interface too (matter.js
// packages/node/src/devices/thread-border-router.ts:34-39 at 2fc8945be;
// ADR 0027 decision 3). MaxNetworks is 1.
//
// The commands, their checks and statuses and the fail-safe are the core's,
// which the Wi-Fi server shares; here are the one staged network with its
// backup and the border router
// (src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.cpp of
// connectedhomeip at 043d5633). ScanNetworks has no radio scan to
// run: it answers the border router's own network from its active dataset
// (ADR 0027 decision 3).
type ThreadNetworkCommissioning struct {
	netcommCore

	br            tbrmdef.BorderRouter
	threadVersion uint16

	// staging is mStagingNetwork (GenericNetworkCommissioningThreadDriver.cpp:39-44): the network the commands
	// edit, attached by ConnectNetwork. backup is the fail-safe's copy
	// (FailSafeNetworkConfig, BackupConfiguration GenericNetworkCommissioningThreadDriver.cpp:301-315), nil for
	// none.
	staging []byte
	backup  []byte
	// connected is what the last read of the border router found: attached
	// to the staged network. InterfaceEnabled is read with it.
	connected bool
}

// ThreadNetworkCommissioningConfig drives [NewThreadNetworkCommissioning].
type ThreadNetworkCommissioningConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// BorderRouter is the border router; required.
	BorderRouter tbrmdef.BorderRouter
	// ScanMaxTimeSeconds and ConnectMaxTimeSeconds; 0 are the Thread
	// driver's 10 and 20 (GenericNetworkCommissioningThreadDriver.h:87-90).
	// ConnectMaxTimeSeconds bounds the attach a ConnectNetwork makes: a
	// border router that has not answered by then fails the command. The
	// bound is the context SetActiveDataset gets, so one that ignores it is
	// waited for.
	ScanMaxTimeSeconds, ConnectMaxTimeSeconds uint8
	// Clock is the clock that bound is measured on; nil is [clock.System].
	Clock clock.Clock
}

// threadNetcommInst is the definition bound to the Thread feature.
var threadNetcommInst = derived(netcommdef.Definition, specserver.Selection{Features: NetworkCommFeatureThread})

// threadCapabilities is SupportedThreadFeatures of a border router: a
// border-router-capable full Thread device that can route
// (GetSupportedThreadFeatures, GenericNetworkCommissioningThreadDriver.cpp:387-398, with
// CHIP_DEVICE_CONFIG_THREAD_BORDER_ROUTER and _FTD set).
const threadCapabilities = netcommdef.ThreadCapabilitiesIsBorderRouterCapable |
	netcommdef.ThreadCapabilitiesIsRouterCapable | netcommdef.ThreadCapabilitiesIsFullThreadDevice

// NewThreadNetworkCommissioning returns the Thread NetworkCommissioning
// server: the staged network is the border router's active dataset (Init
// reads the provision, GenericNetworkCommissioningThreadDriver.cpp:46-50), the last networking status, network
// id and connect error null. A failed read of the Thread version or the
// active dataset is the error, unless the border router does not serve
// it ([errors.ErrUnsupported]).
func NewThreadNetworkCommissioning(ctx context.Context, cfg ThreadNetworkCommissioningConfig) (*ThreadNetworkCommissioning, error) {
	if err := versiondef.Check(cfg.Version, "core.ThreadNetworkCommissioningConfig"); err != nil {
		return nil, err
	}
	if cfg.BorderRouter == nil {
		return nil, errors.New("core: Thread NetworkCommissioning needs a border router")
	}
	inst, err := threadNetcommInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	n := &ThreadNetworkCommissioning{br: cfg.BorderRouter}
	n.kind, n.inst, n.backend = "Thread", inst, n
	n.clk = clock.Or(cfg.Clock)
	n.hooks = netcommHooks{abandoned: n.reattachReverted}
	n.maxNetworks = 1
	n.scanMax, n.connectMax = cmp.Or(cfg.ScanMaxTimeSeconds, 10), cmp.Or(cfg.ConnectMaxTimeSeconds, 20)
	// A read the border router does not serve (errors.ErrUnsupported)
	// leaves the value unset; every other failure is the constructor's,
	// so the host decides on a retry instead of serving a version or a
	// network nobody read.
	switch v, err := n.br.ThreadVersion(ctx); {
	case err == nil:
		n.threadVersion = v
	case !errors.Is(err, errors.ErrUnsupported):
		return nil, fmt.Errorf("core: Thread NetworkCommissioning: ThreadVersion: %w", err)
	}
	switch active, err := n.br.Dataset(ctx, false); {
	case err == nil:
		n.staging = slices.Clone(active)
	case !errors.Is(err, errors.ErrUnsupported):
		return nil, fmt.Errorf("core: Thread NetworkCommissioning: active dataset: %w", err)
	}
	n.enabled, n.connected = n.probe(ctx, n.staging)
	n.dataVersion.Bump()
	return n, nil
}

var (
	_ contract.ClusterServer           = (*ThreadNetworkCommissioning)(nil)
	_ contract.ClusterDataVersion      = (*ThreadNetworkCommissioning)(nil)
	_ contract.AttributeChangeNotifier = (*ThreadNetworkCommissioning)(nil)
	_ netcommBackend                   = (*ThreadNetworkCommissioning)(nil)
)

// Refresh reads the border router's attachment and interface again
// (Networks' Connected, InterfaceEnabled) and reports a change
// ([ThreadNetworkCommissioning.OnAttributeChange]). ctx is the host's,
// entered as every host setter enters it (internal/hostcall.Enter): the
// read and the report run under it without its cancellation and without
// a module request value.
func (n *ThreadNetworkCommissioning) Refresh(ctx context.Context) {
	ctx = hostcall.Enter(ctx)
	n.mu.Lock()
	staging := slices.Clone(n.staging)
	n.mu.Unlock()
	enabled, connected := n.probe(ctx, staging)
	n.mu.Lock()
	moved := n.setLinkLocked(enabled, connected)
	n.mu.Unlock()
	n.changes.Notify(ctx, moved...)
}

// setLinkLocked takes what a read of the border router found and answers
// the attributes it moved: Networks when Connected changed,
// InterfaceEnabled when the interface did; the DataVersion advances when
// either did. Caller holds mu.
func (n *ThreadNetworkCommissioning) setLinkLocked(enabled, connected bool) []datatype.AttributeID {
	var moved []datatype.AttributeID
	if connected != n.connected {
		moved = append(moved, netcommAttrNetworks)
	}
	if enabled != n.enabled {
		moved = append(moved, netcommAttrInterfaceEnabled)
	}
	n.enabled, n.connected = enabled, connected
	if len(moved) > 0 {
		n.dataVersion.Bump()
	}
	return moved
}

// probe reads the border router's interface and, as
// ThreadNetworkIterator::Next's connected (GenericNetworkCommissioningThreadDriver.cpp:359-385), whether the
// staged network is connected: the border router is attached and its
// active dataset names the same Extended PAN ID. A border router that
// does not answer is neither enabled nor connected. It runs without the
// lock: the port is the border router, an HTTP round trip away.
func (n *ThreadNetworkCommissioning) probe(ctx context.Context, staging []byte) (enabled, connected bool) {
	on, err := n.br.InterfaceEnabled(ctx)
	enabled = on && err == nil
	staged, ok := extPANIDOf(staging)
	if !ok {
		return enabled, false
	}
	diag, err := n.br.Diagnostics(ctx)
	if err != nil || !diag.Role.Attached() {
		return enabled, false
	}
	active, err := n.br.Dataset(ctx, false)
	if err != nil {
		return enabled, false
	}
	current, ok := extPANIDOf(active)
	return enabled, ok && bytes.Equal(staged, current)
}

// extPANIDOf is the Extended PAN ID of a commissioned dataset
// (IsCommissioned and GetExtendedPanId, ThreadOperationalDataset.cpp:189-192,
// :229-235 at 043d5633).
func extPANIDOf(ds []byte) ([]byte, bool) {
	v, err := thread.NewDatasetView(ds)
	if err != nil || !v.IsCommissioned() {
		return nil, false
	}
	xp, err := v.ExtPANID()
	return xp, err == nil
}

// networksLocked implements netcommBackend: the staged network with its
// Extended PAN ID as the network id (GenericNetworkCommissioningThreadDriver.cpp:354-385).
func (n *ThreadNetworkCommissioning) networksLocked() spec.List[netcommdef.NetworkInfoStruct] {
	out := spec.List[netcommdef.NetworkInfoStruct]{}
	if xp, ok := extPANIDOf(n.staging); ok {
		out = append(out, netcommdef.NetworkInfoStruct{NetworkId: slices.Clone(xp), Connected: n.connected})
	}
	return out
}

// readOwnLocked implements netcommBackend.
func (n *ThreadNetworkCommissioning) readOwnLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case netcommdef.AttrSupportedThreadFeatures:
		return threadCapabilities, true
	case netcommdef.AttrThreadVersion:
		return n.threadVersion, true
	}
	return nil, false
}

// errThreadInterfaceEnabled refuses an InterfaceEnabled write: the
// border router's Thread interface is switched by the border router's
// own management, not through this cluster — chip's driver switches its
// in-process stack (SetEnabled, GenericNetworkCommissioningThreadDriver.cpp:252-266), and the module wraps no
// mutating border-router operation outside the fail-safe-guarded dataset
// path (ADR 0027 decision 4).
var errThreadInterfaceEnabled = errors.New("core: the border router's Thread interface is not switched through NetworkCommissioning")

// MatterWrite handles InterfaceEnabled: the value the border router already
// has is accepted, another refused with FAILURE
// ([errThreadInterfaceEnabled]).
func (n *ThreadNetworkCommissioning) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := n.writtenInterfaceEnabled(attrID, value)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if v != n.enabled {
		return nil, netcommStatus(contract.StatusFailure, "%v", errThreadInterfaceEnabled)
	}
	return nil, nil
}

// backupLocked is BackupConfiguration (GenericNetworkCommissioningThreadDriver.cpp:301-315): the staged network
// as it was when the fail-safe's first change came, once.
func (n *ThreadNetworkCommissioning) backupLocked() {
	if n.backup == nil {
		n.backup = append([]byte{}, n.staging...)
	}
}

// matchLocked is MatchesNetworkId (GenericNetworkCommissioningThreadDriver.cpp:284-299): NetworkIDNotFound for
// an uncommissioned staged network or another Extended PAN ID.
func (n *ThreadNetworkCommissioning) matchLocked(id []byte) netcommdef.NetworkCommissioningStatusEnum {
	xp, ok := extPANIDOf(n.staging)
	if !ok || !bytes.Equal(xp, id) {
		return netcommdef.NetworkCommissioningStatusNetworkIdNotFound
	}
	return netcommdef.NetworkCommissioningStatusSuccess
}

// scan implements netcommBackend for a border router, which has no radio
// scan to offer (ADR 0027 decision 3): one ThreadInterfaceScanResult of its
// active dataset — PAN ID, Extended PAN ID, Network Name, Channel — with its
// Thread version and extended address, status Success; the list is empty while no
// commissioned dataset is configured. A Wi-Fi SSID in the request is accepted, as
// connectedhomeip accepts it
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:351-359
// at 043d5633).
func (n *ThreadNetworkCommissioning) scan(ctx context.Context, req netcommdef.ScanNetworksRequest) (any, error) {
	results := []netcommdef.ThreadInterfaceScanResultStruct{}
	status := netcommdef.NetworkCommissioningStatusSuccess
	active, err := n.br.Dataset(ctx, false)
	if err != nil {
		status = netcommdef.NetworkCommissioningStatusUnknownError
	} else if r, ok := scanResult(active); ok {
		r.Version = uint8(min(n.threadVersion, 0xff)) //nolint:gosec // bounded by min
		if diag, err := n.br.Diagnostics(ctx); err == nil && len(diag.ExtAddress) == 8 {
			r.ExtendedAddress = slices.Clone(diag.ExtAddress)
		}
		results = append(results, r)
	}
	n.scanned(status, req.Breadcrumb)
	return netcommdef.ScanNetworksResponse{NetworkingStatus: status, ThreadScanResults: &results}, nil
}

// scanResult is the ThreadInterfaceScanResult of a commissioned active
// dataset, read through chip's view; its extended address is the
// border router's own (8 zero bytes until known).
func scanResult(ds []byte) (netcommdef.ThreadInterfaceScanResultStruct, bool) {
	v, err := thread.NewDatasetView(ds)
	if err != nil || !v.IsCommissioned() {
		return netcommdef.ThreadInterfaceScanResultStruct{}, false
	}
	pan, err1 := v.PANID()
	xp, err2 := v.ExtPANID()
	ch, err3 := v.Channel()
	name, err4 := v.NetworkName()
	if err := errors.Join(err1, err2, err3, err4); err != nil || name == "" {
		return netcommdef.ThreadInterfaceScanResultStruct{}, false
	}
	return netcommdef.ThreadInterfaceScanResultStruct{
		PanId: pan, ExtendedPanId: binary.BigEndian.Uint64(xp), NetworkName: name, Channel: ch,
		ExtendedAddress: make([]byte, 8),
	}, true
}

// add implements netcommBackend: AddOrUpdateThreadNetwork.
func (n *ThreadNetworkCommissioning) add(ctx context.Context, cmdID datatype.CommandID, fields any) (resp any, handled bool, err error) {
	if cmdID != netcommdef.CmdAddOrUpdateThreadNetwork {
		return nil, false, nil
	}
	resp, err = netcommRequest(ctx, "AddOrUpdateThreadNetwork", fields, n.addOrUpdate)
	return resp, true, err
}

// addOrUpdate stages a dataset (GenericNetworkCommissioningThreadDriver.cpp:156-176): one that does not frame or
// is not commissioned is OutOfRange; a staged network of another Extended
// PAN ID is BoundsExceeded, as there is room for one; otherwise the staged
// network is backed up and replaced.
func (n *ThreadNetworkCommissioning) addOrUpdate(ctx context.Context, req netcommdef.AddOrUpdateThreadNetworkRequest) (any, error) {
	const cmd = "AddOrUpdateThreadNetwork"
	window, err := n.admit(ctx, cmd)
	if err != nil {
		return nil, err
	}
	xp, ok := extPANIDOf(req.OperationalDataset)
	if !ok {
		return configResponse(netcommdef.NetworkCommissioningStatusOutOfRange, 0), nil
	}
	return n.change(cmd, window, req.Breadcrumb, func() (int, netcommdef.NetworkCommissioningStatusEnum) {
		if staged, commissioned := extPANIDOf(n.staging); commissioned && !bytes.Equal(staged, xp) {
			return 0, netcommdef.NetworkCommissioningStatusBoundsExceeded
		}
		n.backupLocked()
		n.staging = slices.Clone(req.OperationalDataset)
		n.connected = false
		return 0, netcommdef.NetworkCommissioningStatusSuccess
	})
}

// removeLocked implements netcommBackend (GenericNetworkCommissioningThreadDriver.cpp:178-191).
func (n *ThreadNetworkCommissioning) removeLocked(id []byte) (int, netcommdef.NetworkCommissioningStatusEnum) {
	status := n.matchLocked(id)
	if statusOK(status) {
		n.backupLocked()
		n.staging, n.connected = nil, false
	}
	return 0, status
}

// reorderLocked implements netcommBackend (GenericNetworkCommissioningThreadDriver.cpp:193-203): the one network
// has the index 0, and stays.
func (n *ThreadNetworkCommissioning) reorderLocked(id []byte, index int) netcommdef.NetworkCommissioningStatusEnum {
	status := n.matchLocked(id)
	if statusOK(status) && index != 0 {
		return netcommdef.NetworkCommissioningStatusOutOfRange
	}
	return status
}

// connectLocked implements netcommBackend (GenericNetworkCommissioningThreadDriver.cpp:205-250): the network is
// backed up and the border router attaches it. A failed attach is
// UnknownError with the error value 0; the staged network and its backup stay until the fail-safe ends.
func (n *ThreadNetworkCommissioning) connectLocked(id []byte) netcommJoin {
	if !statusOK(n.matchLocked(id)) {
		return nil
	}
	n.backupLocked()
	staged := slices.Clone(n.staging)
	return func(ctx, bounded context.Context) netcommJoined {
		if err := n.br.SetActiveDataset(bounded, staged); err != nil {
			return netcommJoined{status: netcommdef.NetworkCommissioningStatusUnknownError}
		}
		enabled, connected := n.probe(context.WithoutCancel(ctx), staged)
		return netcommJoined{
			status:       netcommdef.NetworkCommissioningStatusSuccess,
			settleLocked: func() { n.enabled, n.connected = enabled, connected },
		}
	}
}

// reattachReverted attaches the staged network the fail-safe's expiry
// restored once more, after a ConnectNetwork the expiry abandoned returned:
// its attach may have reached the border router after the expiry's revert.
// It does nothing when a later fail-safe has changed the staged network
// since (a backup exists again) or another expiry followed.
func (n *ThreadNetworkCommissioning) reattachReverted(ctx context.Context, window uint64) {
	n.mu.Lock()
	if n.backup != nil || n.expiries != window+1 {
		n.mu.Unlock()
		return
	}
	staging := slices.Clone(n.staging)
	n.mu.Unlock()
	_ = n.br.SetActiveDataset(ctx, staging) // as the expiry's own revert: attempted once
	enabled, connected := n.probe(ctx, staging)
	n.mu.Lock()
	var moved []datatype.AttributeID
	if n.backup == nil && n.expiries == window+1 {
		moved = n.setLinkLocked(enabled, connected)
	}
	n.mu.Unlock()
	n.changes.Notify(ctx, moved...)
}

// OnCommissioningComplete drops the fail-safe's backup
// (CommitConfiguration, NetworkCommissioningCluster.cpp:989-995;
// GenericNetworkCommissioningThreadDriver.cpp:101-110).
func (n *ThreadNetworkCommissioning) OnCommissioningComplete(_ context.Context, _ datatype.FabricIndex) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.backup = nil
}

// revertLocked implements netcommBackend (GenericNetworkCommissioningThreadDriver.cpp:112-154): the staged network
// is the backup again and the border router attaches it — an empty one
// clears the active dataset, as chip attaches an empty one. Without a backup
// nothing changed, and only the link is read again. The backup goes either
// way.
//
// The attach is tried once. When the border router refuses it or cannot be
// reached it stays on the rolled-back dataset, and Networks reads the
// restored network as not connected: connectedhomeip ignores the result of
// the revert and drops the backup too
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:1006
// at 043d5633, GenericNetworkCommissioningThreadDriver.cpp:150-153).
func (n *ThreadNetworkCommissioning) revertLocked(bool) (settle func(ctx context.Context) (moved func() []datatype.AttributeID)) {
	backup := n.backup
	n.backup = nil
	if backup != nil {
		n.staging = backup
	}
	staging, expiry := slices.Clone(n.staging), n.expiries
	return func(ctx context.Context) func() []datatype.AttributeID {
		if backup != nil {
			_ = n.br.SetActiveDataset(ctx, backup)
		}
		enabled, connected := n.probe(ctx, staging)
		return func() []datatype.AttributeID {
			// A later expiry, or a command of the next fail-safe, knows the
			// link better than this reading.
			if n.expiries != expiry || n.backup != nil {
				return nil
			}
			changed := enabled != n.enabled
			n.enabled, n.connected = enabled, connected
			if !changed {
				return nil
			}
			return []datatype.AttributeID{netcommAttrInterfaceEnabled}
		}
	}
}
