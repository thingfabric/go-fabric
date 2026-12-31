// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package threadbr

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	tnd "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/thread"
)

// ThreadNetworkDiagnostics (0x0035) read from a border router. What each
// attribute reads follows connectedhomeip's
// src/app/clusters/thread-network-diagnostics-server/
// DirectThreadNetworkDiagnosticsProvider.cpp at 043d5633,
// which reads an in-process OpenThread instance; here the instance is the
// border router behind the [tbrm.BorderRouter] port, its active dataset and its
// own diagnostics record (ADR 0027 decision 3).

// DiagnosticsFeatures are the features the server serves: the MLE and MAC
// counts (decision 2 of ADR 0027), and PacketCounts and ErrorCounts as
// connectedhomeip serves them: no element of the cluster conforms to
// PacketCounts (thread-network-diagnostics.element.ts:25 at matter.js
// 2fc8945be), and ErrorCounts' OverrunCount is the constant 0 chip's
// provider reads (DirectThreadNetworkDiagnosticsProvider.cpp:178-182, the
// overrun count is not tracked) — a border router's REST record carries none
// either — with ResetCounts resetting it (:735-738 resets the stack's
// counters; the REST surface has no reset, so the MLE and MAC counts stay
// the border router's). chip's camera-app root serves the four
// (camera-app.matter, featureMap 0x000F).
const DiagnosticsFeatures = tnd.FeaturePacketCounts | tnd.FeatureErrorCounts | tnd.FeatureMleCounts | tnd.FeatureMacCounts

// ErrDiagnosticsFeature is a feature selection the server does not serve.
var ErrDiagnosticsFeature = errors.New("threadbr: ThreadNetworkDiagnostics serves PacketCounts, ErrorCounts, MleCounts and MacCounts only")

// mleCountAttrs are the MleCounts attributes
// (DirectThreadNetworkDiagnosticsProvider.cpp:325-371).
var mleCountAttrs = []datatype.AttributeID{
	tnd.AttrDetachedRoleCount, tnd.AttrChildRoleCount, tnd.AttrRouterRoleCount, tnd.AttrLeaderRoleCount,
	tnd.AttrAttachAttemptCount, tnd.AttrPartitionIdChangeCount, tnd.AttrBetterPartitionAttachAttemptCount,
	tnd.AttrParentChangeCount,
}

// macCountAttrs are the MacCounts attributes a border router's MAC Counters
// record answers one to one: the unicast and broadcast frames sent and
// received (DirectThreadNetworkDiagnosticsProvider.cpp:379-390, :481-492 read
// mTxUnicast, mTxBroadcast, mRxUnicast, mRxBroadcast; the record's
// ifOutUcastPkts, ifOutBroadcastPkts, ifInUcastPkts, ifInBroadcastPkts,
// tlv/diag/MacCounters.ts:17-27 at matter.js 2fc8945be). The other MacCounts
// attributes are optional under the feature ("[MACCNT]") and have no
// counterpart in the record; they are not served.
var macCountAttrs = []datatype.AttributeID{
	tnd.AttrTxUnicastCount, tnd.AttrTxBroadcastCount, tnd.AttrRxUnicastCount, tnd.AttrRxBroadcastCount,
}

// DiagnosticsConfig carries the ThreadNetworkDiagnostics server's
// construction parameters.
type DiagnosticsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// BorderRouter is the border router the server reads; required.
	BorderRouter tbrm.BorderRouter
	// Features is the FeatureMap selection, a subset of
	// [DiagnosticsFeatures] ([ErrDiagnosticsFeature] otherwise).
	Features tnd.Feature
	// Logger receives the refreshes that fail; slog.Default when nil.
	Logger *slog.Logger
}

// DiagnosticsServer implements [contract.ClusterServer] for
// ThreadNetworkDiagnostics: the mandatory attributes (the provisional
// ExtAddress and Rloc16 among them) and, with the features, the MLE counts
// and the MAC counts the border router's record carries, read from the
// [tbrm.BorderRouter] at construction and at every [DiagnosticsServer.Refresh].
// With the ErrorCounts feature it accepts ResetCounts, which reads
// OverrunCount 0 again ([DiagnosticsServer] resetCounts); it emits no
// event.
type DiagnosticsServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's write veto and SetAttributes over srv.
	specserver.SelfHeld

	srv      *specserver.Server
	br       tbrm.BorderRouter
	features tnd.Feature
	logger   *slog.Logger
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*DiagnosticsServer)(nil)
	_ contract.ClusterDataVersion      = (*DiagnosticsServer)(nil)
	_ contract.AttributeChangeNotifier = (*DiagnosticsServer)(nil)
	_ specserver.AttributeSetter       = (*DiagnosticsServer)(nil)
)

// NewDiagnostics builds the ThreadNetworkDiagnostics server over
// cfg.BorderRouter and reads it once; a border router that does not answer
// starts the server with the values of an unconfigured node
// (DirectThreadNetworkDiagnosticsProvider.cpp:65-92), and the error is
// logged.
func NewDiagnostics(ctx context.Context, cfg DiagnosticsConfig) (*DiagnosticsServer, error) {
	if err := versiondef.Check(cfg.Version, "threadbr.DiagnosticsConfig"); err != nil {
		return nil, err
	}
	if cfg.BorderRouter == nil {
		return nil, ErrNoBorderRouter
	}
	if cfg.Features&^DiagnosticsFeatures != 0 {
		return nil, fmt.Errorf("%w: 0x%X", ErrDiagnosticsFeature, uint32(cfg.Features))
	}
	s := &DiagnosticsServer{br: cfg.BorderRouter, features: cfg.Features, logger: cfg.Logger}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	// The provisional ExtAddress and Rloc16 ("P, M") are optional to the
	// conformance (cluster/spec/conformance.go); chip serves both in its
	// mandatory range (ThreadNetworkDiagnosticsCluster.cpp:80-83).
	optional := []datatype.AttributeID{tnd.AttrExtAddress, tnd.AttrRloc16}
	if cfg.Features&tnd.FeatureMleCounts != 0 {
		optional = append(optional, mleCountAttrs...)
	}
	if cfg.Features&tnd.FeatureMacCounts != 0 {
		optional = append(optional, macCountAttrs...)
	}
	initial, err := s.read(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "threadbr.diagnostics.refresh_failed", slog.Any("err", err))
	}
	var handlers map[datatype.CommandID]specserver.CommandHandler
	if cfg.Features&tnd.FeatureErrorCounts != 0 {
		handlers = map[datatype.CommandID]specserver.CommandHandler{tnd.CmdResetCounts: s.resetCounts}
	}
	srv, err := specserver.New(tnd.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features), Attributes: optional}, specserver.Config{
		Initial:  initial,
		Handlers: handlers,
	})
	if err != nil {
		return nil, fmt.Errorf("threadbr: %w", err)
	}
	s.Elements, s.SelfHeld, s.srv = srv.Elements, specserver.NewSelfHeld(srv), srv
	return s, nil
}

// resetCounts is ResetCounts (ThreadNetworkDiagnosticsCluster.cpp hands it to
// the provider, DirectThreadNetworkDiagnosticsProvider.cpp:735-738):
// OverrunCount reads 0 again, which it always does here.
func (s *DiagnosticsServer) resetCounts(ctx context.Context, _ any) (any, error) {
	return nil, s.srv.SetAttributes(ctx, specbase.Values{tnd.AttrOverrunCount: uint64(0)})
}

// Refresh reads the border router again and reports what moved; a border
// router that does not answer reads as an unconfigured node and the error
// is returned.
func (s *DiagnosticsServer) Refresh(ctx context.Context) error {
	values, err := s.read(ctx)
	if setErr := s.srv.SetAttributes(ctx, specbase.Values(values)); setErr != nil {
		return errors.Join(err, setErr)
	}
	return err
}

// read is every served attribute's value now.
func (s *DiagnosticsServer) read(ctx context.Context) (map[datatype.AttributeID]any, error) {
	diag, diagErr := s.br.Diagnostics(ctx)
	ds, dsErr := s.br.Dataset(ctx, false)
	var view thread.DatasetView
	commissioned := false
	if dsErr == nil && ds != nil {
		if v, err := thread.NewDatasetView(ds); err == nil {
			view, commissioned = v, v.IsCommissioned()
		}
	}
	values := unconfigured()
	if diagErr == nil {
		values[tnd.AttrRoutingRole] = routingRole(diag)
		values[tnd.AttrNeighborTable] = neighborTable(diag)
		values[tnd.AttrRouteTable] = routeTable(diag)
	}
	if commissioned {
		datasetValues(view, values)
	}
	if commissioned && diagErr == nil {
		values[tnd.AttrPartitionId] = diag.LeaderData.PartitionID
		values[tnd.AttrWeighting] = uint16(diag.LeaderData.Weighting)
		values[tnd.AttrDataVersion] = uint16(diag.LeaderData.DataVersion)
		values[tnd.AttrStableDataVersion] = uint16(diag.LeaderData.StableDataVersion)
		values[tnd.AttrLeaderRouterId] = diag.LeaderData.LeaderRouterID
		values[tnd.AttrExtAddress] = extAddress(diag.ExtAddress)
		values[tnd.AttrRloc16] = diag.Rloc16
	}
	if s.features&tnd.FeatureMleCounts != 0 {
		var c thread.MleCounters
		if diag.Self != nil && diag.Self.MleCounters != nil {
			c = *diag.Self.MleCounters
		}
		values[tnd.AttrDetachedRoleCount] = c.DetachedRole
		values[tnd.AttrChildRoleCount] = c.ChildRole
		values[tnd.AttrRouterRoleCount] = c.RouterRole
		values[tnd.AttrLeaderRoleCount] = c.LeaderRole
		values[tnd.AttrAttachAttemptCount] = c.AttachAttempts
		values[tnd.AttrPartitionIdChangeCount] = c.PartitionIDChanges
		values[tnd.AttrBetterPartitionAttachAttemptCount] = c.BetterPartitionAttachAttempts
		values[tnd.AttrParentChangeCount] = c.ParentChanges
	}
	if s.features&tnd.FeatureErrorCounts != 0 {
		values[tnd.AttrOverrunCount] = uint64(0) // the overrun count is not tracked
	}
	if s.features&tnd.FeatureMacCounts != 0 {
		var c thread.MacCounters
		if diag.Self != nil && diag.Self.MacCounters != nil {
			c = *diag.Self.MacCounters
		}
		values[tnd.AttrTxUnicastCount] = c.IfOutUcastPkts
		values[tnd.AttrTxBroadcastCount] = c.IfOutBroadcastPkts
		values[tnd.AttrRxUnicastCount] = c.IfInUcastPkts
		values[tnd.AttrRxBroadcastCount] = c.IfInBroadcastPkts
	}
	var errs []error
	if diagErr != nil {
		errs = append(errs, fmt.Errorf("threadbr: Diagnostics: %w", diagErr))
	}
	if dsErr != nil {
		errs = append(errs, fmt.Errorf("threadbr: Dataset: %w", dsErr))
	}
	return values, errors.Join(errs...)
}

// unconfigured is a node without a configured dataset
// (DirectThreadNetworkDiagnosticsProvider.cpp:65-92): the nullable attributes
// null, RoutingRole Unspecified, the lists empty (:699-702 serve them empty
// without a Thread stack).
func unconfigured() map[datatype.AttributeID]any {
	values := map[datatype.AttributeID]any{
		tnd.AttrRoutingRole:             tnd.RoutingRoleUnspecified,
		tnd.AttrNeighborTable:           spec.List[tnd.NeighborTableStruct]{},
		tnd.AttrRouteTable:              spec.List[tnd.RouteTableStruct]{},
		tnd.AttrActiveNetworkFaultsList: []any{},
	}
	for _, id := range []datatype.AttributeID{
		tnd.AttrChannel, tnd.AttrNetworkName, tnd.AttrPanId, tnd.AttrExtendedPanId, tnd.AttrMeshLocalPrefix,
		tnd.AttrPartitionId, tnd.AttrWeighting, tnd.AttrDataVersion, tnd.AttrStableDataVersion,
		tnd.AttrLeaderRouterId, tnd.AttrSecurityPolicy, tnd.AttrChannelPage0Mask,
		tnd.AttrOperationalDatasetComponents, tnd.AttrExtAddress, tnd.AttrRloc16,
	} {
		values[id] = nil
	}
	return values
}

// datasetValues sets the attributes chip's provider answers from the active
// dataset (DirectThreadNetworkDiagnosticsProvider.cpp:98-176, :606-664), in
// chip's forms: ExtendedPanId is a big-endian integer, and MeshLocalPrefix
// begins with the prefix length. A sub-TLV the dataset does not carry in
// chip's size keeps its attribute null.
func datasetValues(v thread.DatasetView, values map[datatype.AttributeID]any) {
	if ch, err := v.Channel(); err == nil {
		values[tnd.AttrChannel] = ch
	}
	if name, err := v.NetworkName(); err == nil {
		values[tnd.AttrNetworkName] = name
	}
	if pan, err := v.PANID(); err == nil {
		values[tnd.AttrPanId] = pan
	}
	if xp, err := v.ExtPANID(); err == nil {
		values[tnd.AttrExtendedPanId] = binary.BigEndian.Uint64(xp)
	}
	if mlp, err := v.MeshLocalPrefix(); err == nil {
		// OT_IP6_PREFIX_BITSIZE (64) is the octet string's first byte.
		values[tnd.AttrMeshLocalPrefix] = append([]byte{thread.MeshLocalPrefixLen * 8}, mlp...)
	}
	if sp, err := v.SecurityPolicy(); err == nil {
		values[tnd.AttrSecurityPolicy] = tnd.SecurityPolicy{RotationTime: sp.RotationTime, Flags: sp.Flags}
	}
	values[tnd.AttrChannelPage0Mask] = channelPage0Mask(v)
	values[tnd.AttrOperationalDatasetComponents] = tnd.OperationalDatasetComponents{
		ActiveTimestampPresent:  v.Has(thread.TLVActiveTimestamp),
		PendingTimestampPresent: v.Has(thread.TLVPendingTimestamp),
		MasterKeyPresent:        v.Has(thread.TLVNetworkKey),
		NetworkNamePresent:      v.Has(thread.TLVNetworkName),
		ExtendedPanIdPresent:    v.Has(thread.TLVExtPANID),
		MeshLocalPrefixPresent:  v.Has(thread.TLVMeshLocalPrefix),
		DelayPresent:            v.Has(thread.TLVDelayTimer),
		PanIdPresent:            v.Has(thread.TLVPANID),
		ChannelPresent:          v.Has(thread.TLVChannel),
		PskcPresent:             v.Has(thread.TLVPSKc),
		SecurityPolicyPresent:   v.Has(thread.TLVSecurityPolicy),
		ChannelMaskPresent:      v.Has(thread.TLVChannelMask),
	}
}

// channelPage0Mask is the four-byte mask of channel page 0, the most
// significant bit of its first byte channel 0
// (DirectThreadNetworkDiagnosticsProvider.cpp:624-641, which bit-swaps
// OpenThread's mChannelMask back into that order). The dataset's Channel Mask
// sub-TLV already carries it so: entries of [page][length] [mask], the mask
// most significant bit first (Thread spec §8.10.1.18). A mask of another
// length is cut or zero-filled to four bytes; a dataset without one for page
// 0 reads all zeros, as chip's mask of no channel.
func channelPage0Mask(v thread.DatasetView) []byte {
	out := make([]byte, 4)
	entries, err := v.ChannelMask()
	if err != nil {
		return out
	}
	for i := 0; i+2 <= len(entries); {
		page, n := entries[i], int(entries[i+1])
		end := min(i+2+n, len(entries))
		if page == 0 {
			copy(out, entries[i+2:end])
			return out
		}
		i = end
	}
	return out
}

// routingRole maps the border router's role as
// DirectThreadNetworkDiagnosticsProvider.cpp:104-145 maps otDeviceRole:
// disabled Unspecified, detached Unassigned, router Router, leader Leader. A
// child is a SleepyEndDevice when its record's Mode is not rx-on-when-idle, an
// EndDevice when it is not a full Thread device, otherwise Reed. chip asks its
// own stack, otThreadIsRouterEligible(), for the router eligibility (:129-137);
// the record has no such field, so a full Thread device counts as eligible, and
// so does a child without a Mode (BD-Thread-TND-FromBorderRouter).
func routingRole(d thread.NodeDiagnostics) tnd.RoutingRoleEnum {
	switch d.Role {
	case thread.RoleDisabled:
		return tnd.RoutingRoleUnspecified
	case thread.RoleDetached:
		return tnd.RoutingRoleUnassigned
	case thread.RoleRouter:
		return tnd.RoutingRoleRouter
	case thread.RoleLeader:
		return tnd.RoutingRoleLeader
	case thread.RoleChild:
		if d.Self != nil && d.Self.Mode != nil {
			switch {
			case !d.Self.Mode.RxOnWhenIdle:
				return tnd.RoutingRoleSleepyEndDevice
			case !d.Self.Mode.FullThreadDevice:
				return tnd.RoutingRoleEndDevice
			}
		}
		return tnd.RoutingRoleReed
	}
	return tnd.RoutingRoleUnspecified
}

// rloc16Of is a router's RLOC16, its router id in the upper six bits
// (Thread spec §5.2.1).
func rloc16Of(routerID uint8) uint16 { return uint16(routerID) << 10 }

// invalidRouterID is OpenThread's kInvalidRouterId, the next hop of a
// router without a link to it.
const invalidRouterID = 63

// meshExtAddress is the extended address the mesh's records give rloc16,
// 0 when none does.
func meshExtAddress(d thread.NodeDiagnostics, rloc16 uint16) uint64 {
	for i := range d.Mesh {
		r := &d.Mesh[i]
		if r.Rloc16 != nil && *r.Rloc16 == rloc16 && len(r.ExtMACAddress) == 8 {
			return binary.BigEndian.Uint64(r.ExtMACAddress)
		}
	}
	return 0
}

// routeTable is RouteTable
// (DirectThreadNetworkDiagnosticsProvider.cpp:242-293, one entry per
// allocated router) from the border router's own Route64 record: a router's
// RLOC16 is its id shifted, its extended address the one the mesh's record
// for that RLOC16 names, the path cost the route cost and the link qualities
// the record's; a link is established where both qualities are non-zero, and
// such a router is its own next hop, any other the invalid router id. The
// record carries no age; it reads 0.
func routeTable(d thread.NodeDiagnostics) spec.List[tnd.RouteTableStruct] {
	out := spec.List[tnd.RouteTableStruct]{}
	if d.Self == nil || d.Self.Route64 == nil {
		return out
	}
	for _, e := range d.Self.Route64.Entries {
		linked := e.LinkQualityIn > 0 && e.LinkQualityOut > 0
		next := uint8(invalidRouterID)
		if linked {
			next = e.RouterID
		}
		out = append(out, tnd.RouteTableStruct{
			ExtAddress: meshExtAddress(d, rloc16Of(e.RouterID)), Rloc16: rloc16Of(e.RouterID),
			RouterId: e.RouterID, NextHop: next, PathCost: e.RouteCost,
			LqiIn: e.LinkQualityIn, LqiOut: e.LinkQualityOut, Allocated: true, LinkEstablished: linked,
		})
	}
	return out
}

// neighborTable is NeighborTable
// (DirectThreadNetworkDiagnosticsProvider.cpp:184-240) from the border
// router's own record: each child of its Child Table (RLOC16 the border
// router's with the child id, the mode bits its record's, IsChild) and each
// router its Route64 record has a link to (a full Thread device, rx-on, full
// network data). The record carries neither frame counters, error rates nor
// RSSI: they read 0 and null.
func neighborTable(d thread.NodeDiagnostics) spec.List[tnd.NeighborTableStruct] {
	out := spec.List[tnd.NeighborTableStruct]{}
	if d.Self == nil {
		return out
	}
	null := spec.Nullable[int8]{Null: true}
	for _, c := range d.Self.ChildTable {
		rloc16 := d.Rloc16&0xfc00 | c.ChildID&0x03ff
		out = append(out, tnd.NeighborTableStruct{
			ExtAddress: meshExtAddress(d, rloc16), Rloc16: rloc16, Lqi: c.IncomingLinkQuality,
			AverageRssi: null, LastRssi: null,
			RxOnWhenIdle: c.Mode.RxOnWhenIdle, FullThreadDevice: c.Mode.FullThreadDevice,
			FullNetworkData: c.Mode.FullNetworkData, IsChild: true,
		})
	}
	if d.Self.Route64 != nil {
		for _, e := range d.Self.Route64.Entries {
			if e.LinkQualityIn == 0 || e.LinkQualityOut == 0 {
				continue
			}
			out = append(out, tnd.NeighborTableStruct{
				ExtAddress: meshExtAddress(d, rloc16Of(e.RouterID)), Rloc16: rloc16Of(e.RouterID), Lqi: e.LinkQualityIn,
				AverageRssi: null, LastRssi: null, RxOnWhenIdle: true, FullThreadDevice: true, FullNetworkData: true,
			})
		}
	}
	return out
}

// extAddress is the border router's extended address as a big-endian integer
// (DirectThreadNetworkDiagnosticsProvider.cpp:672-686), null when it is not 8
// bytes.
func extAddress(b []byte) any {
	if len(b) != 8 {
		return nil
	}
	return binary.BigEndian.Uint64(b)
}

// SetAttributes implements [specserver.AttributeSetter]: every attribute is the
// border router's ([specserver.ErrNotHeld] for a value other than the one
// served); [DiagnosticsServer.Refresh] reads them again.
func (s *DiagnosticsServer) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		cur, _ := s.srv.Value(id)
		if !sameValue(cur, values[id]) {
			return fmt.Errorf("%w: threadbr: attribute 0x%04X follows the border router (Refresh)", specserver.ErrNotHeld, id)
		}
	}
	return nil
}

// --- plumbing -------------------------------------------------------------

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *DiagnosticsServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier].
//
// cb gets the context of the change, without its cancellation.
func (s *DiagnosticsServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *DiagnosticsServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead implements [contract.ClusterServer].
func (s *DiagnosticsServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite implements [contract.ClusterServer]: every attribute is
// read-only, which the definition answers.
//
// It names the attributes the generated server's write changed.
func (s *DiagnosticsServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke implements [contract.ClusterServer]: with the ErrorCounts
// feature the server registers ResetCounts
// (ThreadNetworkDiagnosticsCluster.cpp:241-254 hands it to the provider),
// without it the definition answers; a host's handler runs in its place
// ([specserver.SelfHeld.Handle]).
func (s *DiagnosticsServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// The host methods the typed server's Host returns.
var _ tnd.Host = (*DiagnosticsServer)(nil)

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] DiagnosticsServer wraps, whose lifecycle a type assertion on DiagnosticsServer
// would not otherwise find.
func (s *DiagnosticsServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] DiagnosticsServer wraps, so its quieter attributes' timers end
// with the server.
func (s *DiagnosticsServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
