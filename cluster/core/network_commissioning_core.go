// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/moved"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp: the commands' checks and answers, and the expiry.

// netcommCore is the part of a radio's NetworkCommissioning server that
// does not depend on the radio: whose turn it is on the driver, the
// fail-safe a change needs and what its expiry overtakes, the Breadcrumb,
// the last networking result, and the order a ConnectNetwork and an expiry
// run in. The networks and the driver are the backend's
// ([netcommBackend]). [WiFiNetworkCommissioning] and
// [ThreadNetworkCommissioning] embed it, so its exported methods are
// theirs.
//
// matter.js has no server logic for the cluster
// (packages/node/src/behaviors/network-commissioning/NetworkCommissioningServer.ts
// at 2fc8945be is a generated subclass), so the checks, their order and the
// statuses are connectedhomeip's, whose one class serves both radios:
// src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp at
// 043d5633.
type netcommCore struct {
	// mu guards what follows, and the backend's networks.
	mu          sync.Mutex
	dataVersion contract.DataVersionTracker
	// changes reports what moves outside a command of the cluster
	// ([netcommCore.OnAttributeChange]).
	changes cluster.AttributeChanges

	// kind is "Wi-Fi" or "Thread" in an error's text; inst the definition
	// with that feature; backend and hooks the radio. Set once.
	kind    string
	inst    *specserver.Elements
	backend netcommBackend
	hooks   netcommHooks
	// clk measures how long the driver may take.
	clk clock.Clock
	// maxNetworks, scanMax and connectMax are the attributes of these names.
	maxNetworks, scanMax, connectMax uint8

	// failSafe and setBreadcrumb are the node's fail-safe
	// ([netcommCore.AttachFailSafe]); nil reads as disarmed, resp. writes
	// nothing.
	failSafe      func() (datatype.FabricIndex, bool)
	setBreadcrumb func(uint64)

	// busy: the driver is taken, by a command's scan or connect or by what
	// the backend runs on its own. busyGen names the holder, so a holder an
	// expiry relieved does not free the next one's turn.
	busy    bool
	busyGen uint64
	// expiries counts the expiries of the fail-safe: a command that finds it
	// moved since its check was admitted by a window that is gone.
	expiries uint64
	// connectCancel ends the driver call of the ConnectNetwork that runs,
	// nil while none does.
	connectCancel context.CancelFunc

	// enabled is InterfaceEnabled.
	enabled bool
	// lastStatus, lastNetworkID (empty for null) and lastConnectErr are the
	// result of the last networking operation.
	lastStatus     *uint8
	lastNetworkID  []byte
	lastConnectErr *int32
}

// netcommBackend is the radio behind a [netcommCore]: its networks and its
// driver. A method that ends in Locked is called under the core's mu and
// does not wait; the others are called without it.
type netcommBackend interface {
	// networksLocked is the staged list, as Networks reads it.
	networksLocked() spec.List[netcommdef.NetworkInfoStruct]
	// readOwnLocked serves the attributes of this radio alone.
	readOwnLocked(attrID datatype.AttributeID) (any, bool)
	// scan answers ScanNetworks; it reports its status through
	// [netcommCore.scanned].
	scan(ctx context.Context, req netcommdef.ScanNetworksRequest) (any, error)
	// add answers the AddOrUpdate command of this radio; handled is false
	// for any other command.
	add(ctx context.Context, cmdID datatype.CommandID, fields any) (resp any, handled bool, err error)
	// removeLocked takes the network id out of the staged list and answers
	// the index it had.
	removeLocked(id []byte) (index int, status netcommdef.NetworkCommissioningStatusEnum)
	// reorderLocked moves the network id to index.
	reorderLocked(id []byte, index int) netcommdef.NetworkCommissioningStatusEnum
	// connectLocked prepares the join of the staged network id, nil when
	// there is none.
	connectLocked(id []byte) netcommJoin
	// revertLocked puts the committed networks back in place at the
	// fail-safe's expiry; connecting says that a ConnectNetwork was
	// abandoned and still holds the driver. settle, when not nil, tells the
	// driver, without mu; what it returns then runs under mu again and sets
	// what the driver answered.
	revertLocked(connecting bool) (settle func(ctx context.Context) (applyLocked func()))
}

// netcommJoin joins one network: bounded ends with the time a connect may
// take or with the fail-safe, ctx is the command's.
type netcommJoin func(ctx, bounded context.Context) netcommJoined

// netcommJoined is the driver's answer to a join. settleLocked records what
// it did to the link, once the core has found the fail-safe still the one
// that admitted the command.
type netcommJoined struct {
	status       netcommdef.NetworkCommissioningStatusEnum
	debugText    string
	errorValue   int32
	settleLocked func()
}

// netcommHooks are the points at which one radio does something the other
// does not; nil does nothing.
type netcommHooks struct {
	// yieldLocked asks what holds the driver, when it is no command, to give
	// it up, and answers the channel that closes once it has; nil when a
	// command holds it.
	yieldLocked func() (ended <-chan struct{})
	// freedLocked: a command the fail-safe expired under has given the
	// driver back.
	freedLocked func()
	// beforeConnect readies the interface, before the network is looked up.
	beforeConnect func(ctx context.Context) error
	// abandoned: the ConnectNetwork the expiry after window overtook has
	// returned from the driver, whose turn it still holds.
	abandoned func(ctx context.Context, window uint64)
}

func netcommStatus(code contract.Status, format string, args ...any) error {
	return spec.Errorf(code, "%s", fmt.Sprintf(format, args...))
}

func statusOK(s netcommdef.NetworkCommissioningStatusEnum) bool {
	return s == netcommdef.NetworkCommissioningStatusSuccess
}

func debugText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// configResponse is the NetworkConfigResponse of status, with the index the
// network has when it is a success.
func configResponse(status netcommdef.NetworkCommissioningStatusEnum, index int) netcommdef.NetworkConfigResponse {
	r := netcommdef.NetworkConfigResponse{NetworkingStatus: status}
	if statusOK(status) {
		i := uint8(index) //nolint:gosec // bounded by MaxNetworks
		r.NetworkIndex = &i
	}
	return r
}

// errWindowExpired is the FAILSAFE_REQUIRED of a command whose fail-safe
// expired after the command was admitted: what it staged would have no
// expiry left to revert it.
func errWindowExpired(cmd string) error {
	return netcommStatus(contract.StatusFailsafeRequired, "core: %s: the failsafe expired while the command ran", cmd)
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]. The
// bridge finds what a command changed on its own cluster by comparing it
// before and after; this names what moves without one: the revert at the
// fail-safe's expiry and what the radio does of itself.
//
// cb gets the context of the change, without its cancellation.
func (c *netcommCore) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return c.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (c *netcommCore) SettleChanges(ctx context.Context) { c.changes.SettleChanges(ctx) }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (c *netcommCore) MatterDataVersion() datatype.DataVersion {
	return c.dataVersion.Current()
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the subscribe-able attributes.
func (c *netcommCore) MatterDescribe() contract.ClusterDescription {
	d := c.inst.MatterDescribe()
	d.ID = netcommClusterID
	d.Reportable = []datatype.AttributeID{netcommAttrNetworks, netcommAttrInterfaceEnabled, netcommAttrLastNetworkingStatus, netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue}
	return d
}

// AttachFailSafe hands the server the node's fail-safe — armed, and for
// which fabric ([GeneralCommissioning.FailSafeFabric]) — and the writer of
// its Breadcrumb. The node calls it before it serves the endpoint; until
// then the fail-safe reads as disarmed and no Breadcrumb is written. The
// commands that change a network need the fail-safe of their accessing
// fabric ([FailSafeArmedFor]).
func (c *netcommCore) AttachFailSafe(failSafe func() (datatype.FabricIndex, bool), setBreadcrumb func(uint64)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failSafe, c.setBreadcrumb = failSafe, setBreadcrumb
}

// MatterRead implements [contract.ClusterServer].
func (c *netcommCore) MatterRead(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readLocked(attrID)
}

// valueLocked is what a read answers for attrID; mu is held.
func (c *netcommCore) valueLocked(attrID datatype.AttributeID) any {
	v, _ := c.readLocked(attrID)
	return v
}

// readLocked is MatterRead with mu held.
func (c *netcommCore) readLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case netcommAttrMaxNetworks:
		return c.maxNetworks, true
	case netcommAttrNetworks:
		return c.backend.networksLocked(), true
	case netcommAttrScanMaxTimeSeconds:
		return c.scanMax, true
	case netcommAttrConnectMaxTimeSeconds:
		return c.connectMax, true
	case netcommAttrInterfaceEnabled:
		return c.enabled, true
	case netcommAttrLastNetworkingStatus:
		if c.lastStatus == nil {
			return nil, true
		}
		return *c.lastStatus, true
	case netcommAttrLastNetworkID:
		if len(c.lastNetworkID) == 0 {
			return nil, true
		}
		return bytes.Clone(c.lastNetworkID), true
	case netcommAttrLastConnectErrorValue:
		if c.lastConnectErr == nil {
			return nil, true
		}
		return *c.lastConnectErr, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return c.inst.ReadGlobal(attrID)
	}
	return c.backend.readOwnLocked(attrID)
}

// writtenInterfaceEnabled is the value of a write to InterfaceEnabled, the
// one attribute a controller writes; any other is refused.
func (c *netcommCore) writtenInterfaceEnabled(attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != netcommAttrInterfaceEnabled {
		_, err := c.inst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite(fmt.Errorf("core: NetworkCommissioning attribute 0x%04X is read-only", attrID), err)
	}
	v, ok := value.(bool)
	if !ok {
		return false, wrongWrittenType("InterfaceEnabled", "bool", value)
	}
	return v, nil
}

// MatterInvoke implements [contract.ClusterServer]: Busy while a command
// holds the driver, before anything of this one is looked at.
func (c *netcommCore) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	leave, err := c.enter(ctx, cmdID == netcommdef.CmdScanNetworks || cmdID == netcommdef.CmdConnectNetwork)
	if err != nil {
		return nil, err
	}
	defer leave()
	switch cmdID {
	case netcommdef.CmdScanNetworks:
		return netcommRequest(ctx, "ScanNetworks", fields, c.backend.scan)
	case netcommdef.CmdRemoveNetwork:
		return netcommRequest(ctx, "RemoveNetwork", fields, c.remove)
	case netcommdef.CmdConnectNetwork:
		return netcommRequest(ctx, "ConnectNetwork", fields, c.connect)
	case netcommdef.CmdReorderNetwork:
		return netcommRequest(ctx, "ReorderNetwork", fields, c.reorder)
	}
	if resp, handled, err := c.backend.add(ctx, cmdID, fields); handled {
		return resp, err
	}
	return nil, im.UnsupportedCommandf("core: NetworkCommissioning command 0x%02X not supported (%s)", cmdID, c.kind)
}

// netcommRequest hands fields to handle as the command's request;
// INVALID_COMMAND for another type.
func netcommRequest[T any](ctx context.Context, cmd string, fields any, handle func(ctx context.Context, req T) (any, error)) (any, error) {
	req, ok := fields.(T)
	if !ok {
		return nil, netcommStatus(contract.StatusInvalidCommand, "core: %s fields %T", cmd, fields)
	}
	return handle(ctx, req)
}

// enter admits a command: Busy while another holds the driver, else, for one
// that uses the driver itself, the driver is its own until leave. The check
// and the claim are one hold, so two commands never both pass. What the
// backend runs of itself gives way: the command waits for it to end, and is
// Busy only when ctx ends first.
func (c *netcommCore) enter(ctx context.Context, driver bool) (leave func(), err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.busy {
		var ended <-chan struct{}
		if c.hooks.yieldLocked != nil {
			ended = c.hooks.yieldLocked()
		}
		if ended == nil || !c.awaitLocked(ctx, ended) {
			return nil, netcommStatus(contract.StatusBusy, "core: NetworkCommissioning is busy")
		}
	}
	if !driver {
		return func() {}, nil
	}
	c.busy = true
	c.busyGen++
	gen, window := c.busyGen, c.expiries
	return func() { c.leave(gen, window) }, nil
}

// awaitLocked waits for ended without mu; false when ctx ends first.
func (c *netcommCore) awaitLocked(ctx context.Context, ended <-chan struct{}) bool {
	c.mu.Unlock()
	defer c.mu.Lock()
	select {
	case <-ended:
		return true
	case <-ctx.Done():
		return false
	}
}

// leave gives the driver back at the end of the command that took it as gen
// while window was the count of expiries.
func (c *netcommCore) leave(gen, window uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busyGen != gen {
		return
	}
	c.busy = false
	if c.expiries != window && c.hooks.freedLocked != nil {
		c.hooks.freedLocked()
	}
}

// admit is the check of a command that changes the networks: the fail-safe
// must be armed for its accessing fabric
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:155-163
// at 043d5633). window is the count of expiries from before the check; the
// hold that writes compares it again ([netcommCore.change]).
func (c *netcommCore) admit(ctx context.Context, cmd string) (window uint64, err error) {
	c.mu.Lock()
	window, failSafe := c.expiries, c.failSafe
	c.mu.Unlock()
	if !FailSafeArmedFor(failSafe, contract.SubjectOf(ctx)) {
		return 0, netcommStatus(contract.StatusFailsafeRequired, "core: %s needs an armed failsafe", cmd)
	}
	return window, nil
}

// change runs apply, the change of the networks by the command cmd that was
// admitted in window, under mu, and answers its NetworkConfigResponse. A
// success writes the Breadcrumb crumb.
func (c *netcommCore) change(cmd string, window uint64, crumb *uint64, apply func() (index int, status netcommdef.NetworkCommissioningStatusEnum)) (any, error) {
	index, status, err := func() (int, netcommdef.NetworkCommissioningStatusEnum, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.expiries != window {
			return 0, 0, errWindowExpired(cmd)
		}
		index, status := apply()
		if statusOK(status) {
			c.dataVersion.Bump()
		}
		return index, status, nil
	}()
	if err != nil {
		return nil, err
	}
	if statusOK(status) {
		c.breadcrumb(crumb)
	}
	return configResponse(status, index), nil
}

// remove answers RemoveNetwork: an unknown network is NetworkIDNotFound, and
// with the last network goes the last networking result.
func (c *netcommCore) remove(ctx context.Context, req netcommdef.RemoveNetworkRequest) (any, error) {
	window, err := c.admit(ctx, "RemoveNetwork")
	if err != nil {
		return nil, err
	}
	return c.change("RemoveNetwork", window, req.Breadcrumb, func() (int, netcommdef.NetworkCommissioningStatusEnum) {
		index, status := c.backend.removeLocked(req.NetworkId)
		if statusOK(status) {
			c.clearLastLocked()
		}
		return index, status
	})
}

// reorder answers ReorderNetwork, which needs no fail-safe
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:712-729
// at 043d5633). The backend advances the DataVersion when the list moved.
func (c *netcommCore) reorder(_ context.Context, req netcommdef.ReorderNetworkRequest) (any, error) {
	c.mu.Lock()
	status := c.backend.reorderLocked(req.NetworkId, int(req.NetworkIndex))
	c.mu.Unlock()
	if statusOK(status) {
		c.breadcrumb(req.Breadcrumb)
	}
	return configResponse(status, int(req.NetworkIndex)), nil
}

// connect answers ConnectNetwork. An overlong id is a ConstraintError before
// the fail-safe is asked
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:639-644
// at 043d5633); an unknown one is NetworkIDNotFound, which like the driver's
// answer becomes the last networking result. The driver has
// ConnectMaxTimeSeconds; the expiry of the fail-safe ends its call.
//
// When the fail-safe expired meanwhile, the networks are the committed ones
// again: the result touches nothing and the command is answered with
// nothing at all
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:848-862
// at 043d5633).
func (c *netcommCore) connect(ctx context.Context, req netcommdef.ConnectNetworkRequest) (any, error) {
	if len(req.NetworkId) > maxNetworkIDLength {
		return nil, netcommStatus(contract.StatusConstraintError, "core: ConnectNetwork network id of %d bytes", len(req.NetworkId))
	}
	window, err := c.admit(ctx, "ConnectNetwork")
	if err != nil {
		return nil, err
	}
	if c.hooks.beforeConnect != nil {
		if err := c.hooks.beforeConnect(ctx); err != nil {
			return nil, err
		}
	}
	bounded, cancel := clock.WithTimeout(ctx, c.clk, time.Duration(c.connectMax)*time.Second)
	defer cancel()
	c.mu.Lock()
	if c.expiries != window {
		c.mu.Unlock()
		return nil, errWindowExpired("ConnectNetwork")
	}
	join := c.backend.connectLocked(req.NetworkId)
	if join != nil {
		c.connectCancel = cancel
	}
	c.mu.Unlock()

	joined := netcommJoined{status: netcommdef.NetworkCommissioningStatusNetworkIdNotFound}
	if join != nil {
		returned := false
		defer func() {
			if !returned { // the driver panicked: nothing is joining any longer
				c.mu.Lock()
				c.connectCancel = nil
				c.mu.Unlock()
			}
		}()
		joined = join(ctx, bounded)
		returned = true
	}

	c.mu.Lock()
	c.connectCancel = nil
	if c.expiries != window {
		c.mu.Unlock()
		if c.hooks.abandoned != nil {
			c.hooks.abandoned(context.WithoutCancel(ctx), window)
		}
		return im.NoResponse{}, nil
	}
	before := c.observedLocked()
	if joined.settleLocked != nil {
		joined.settleLocked()
	}
	resp := netcommdef.ConnectNetworkResponse{NetworkingStatus: joined.status, DebugText: debugText(joined.debugText), ErrorValue: spec.Nullable[int32]{Null: true}}
	if !statusOK(joined.status) {
		resp.ErrorValue = spec.ValueOf(joined.errorValue)
	}
	c.setLastLocked(joined.status, req.NetworkId, joined.errorValue)
	c.countLocked(before)
	c.mu.Unlock()
	if statusOK(joined.status) {
		c.breadcrumb(req.Breadcrumb)
	}
	return resp, nil
}

// scanned records the end of a scan as the last networking status; a
// success writes the Breadcrumb crumb.
func (c *netcommCore) scanned(status netcommdef.NetworkCommissioningStatusEnum, crumb *uint64) {
	c.mu.Lock()
	before := c.observedLocked()
	c.setStatusLocked(status)
	c.countLocked(before)
	c.mu.Unlock()
	if statusOK(status) {
		c.breadcrumb(crumb)
	}
}

// breadcrumb writes crumb, when the command carried one. It runs without
// mu: the write reaches the listeners of GeneralCommissioning, which may
// read this server.
func (c *netcommCore) breadcrumb(crumb *uint64) {
	c.mu.Lock()
	set := c.setBreadcrumb
	c.mu.Unlock()
	if crumb != nil && set != nil {
		set(*crumb)
	}
}

// observedLocked is what a networking operation moves, as it reads.
func (c *netcommCore) observedLocked() []contract.AttributeValue {
	return changetx.Snapshot(netcommObserved, c.valueLocked)
}

// netcommObserved are the attributes a networking operation moves, all of
// them held under mu.
var netcommObserved = []datatype.AttributeID{
	netcommAttrNetworks, netcommAttrInterfaceEnabled, netcommAttrLastNetworkingStatus,
	netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue,
}

// countLocked advances the DataVersion when an attribute moved since before,
// and answers those that did, with their values.
func (c *netcommCore) countLocked(before []contract.AttributeValue) []contract.AttributeValue {
	changed := changetx.Changed(before, c.valueLocked)
	if len(changed) > 0 {
		c.dataVersion.Bump()
	}
	return changed
}

func (c *netcommCore) setStatusLocked(s netcommdef.NetworkCommissioningStatusEnum) {
	v := uint8(s)
	c.lastStatus = &v
}

// setLastLocked is the result of a join of the network id: the connect error
// is null after a success.
func (c *netcommCore) setLastLocked(status netcommdef.NetworkCommissioningStatusEnum, id []byte, errorValue int32) {
	c.setStatusLocked(status)
	c.lastNetworkID = bytes.Clone(id)
	c.lastConnectErr = nil
	if !statusOK(status) {
		c.lastConnectErr = &errorValue
	}
}

// clearLastLocked drops the last networking result once no network is left,
// and answers its attributes when there was one.
func (c *netcommCore) clearLastLocked() []datatype.AttributeID {
	if len(c.backend.networksLocked()) > 0 {
		return nil
	}
	held := c.lastStatus != nil || len(c.lastNetworkID) > 0 || c.lastConnectErr != nil
	c.lastStatus, c.lastNetworkID, c.lastConnectErr = nil, nil, nil
	if !held {
		return nil
	}
	return []datatype.AttributeID{netcommAttrLastNetworkingStatus, netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue}
}

// OnFailSafeExpired reverts what the commissioning did to the networks. A
// ConnectNetwork that runs is abandoned: its driver call ends, and it keeps
// the driver's turn until it has returned. Networks is told after every
// revert, and the last networking result as a whole when it is dropped,
// whether each value moved or not; any other attribute when it moved. What the
// driver's own revert moves is a change of its own, behind it, with an advance
// of the DataVersion of its own: the server is free while the driver works, and
// another change may come between. This call tells its changes once the
// driver is through (another goroutine that is telling may tell the first one
// earlier), so that no listener keeps the node on the networks of the failed
// commissioning. connectedhomeip:
// src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:997-1019
// at 043d5633. The node calls it after it rolled the credentials back.
//
// ctx is the expiry's — the fail-safe's timer or the command that ended it
// —, and the listeners see it.
func (c *netcommCore) OnFailSafeExpired(ctx context.Context, _ datatype.FabricIndex) {
	c.mu.Lock()
	st := c.changes.Locked(&c.mu)
	before := c.observedLocked()
	c.expiries++
	connecting := c.connectCancel != nil
	if connecting {
		c.connectCancel()
	}
	settle := c.backend.revertLocked(connecting)
	told := append([]datatype.AttributeID{netcommAttrNetworks}, c.clearLastLocked()...)
	var changed []contract.AttributeValue
	for _, b := range before {
		v := c.valueLocked(b.ID)
		if slices.Contains(told, b.ID) || !moved.Equal(v, b.New) {
			changed = append(changed, contract.AttributeValue{ID: b.ID, New: v, Old: b.New, HasOld: true})
		}
	}
	c.dataVersion.Bump()
	st.NotifyValues(ctx, contract.OriginUnknown, changed)
	c.mu.Unlock()
	if settle == nil {
		st.Unlock()
		return
	}
	apply := settle(ctx)
	st.Unlock()
	st = c.changes.Lock(&c.mu)
	defer st.Unlock()
	before = c.observedLocked()
	apply()
	st.NotifyValues(ctx, contract.OriginUnknown, c.countLocked(before))
}
