// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// publishOperationalRecord publishes the operational `_matter._tcp` record via
// the configured advertiser once a real fabric identity exists: the instance
// name is the CompressedFabricID and the NodeID, which a node without a fabric
// does not have, so no `0000…0000` placeholder is published at boot. That such
// a placeholder made Apple Home abort a pairing is assumed (no record, no
// public source).
//
// The post-AddNOC `AnnounceFabric` path publishes the record with the
// real CompressedFabricID + NodeID so chip-tool's
// `FindOperationalForStayActive` query still resolves once a fabric
// is installed.
//
// Pre-fabric callers receive `nil` and a debug log so the no-op is
// observable in traces.
func (b *Bridge) publishOperationalRecord(ctx context.Context) error { //nolint:unparam // signature reserved for the actual publish path; AnnounceFabric will return non-nil once wired
	_ = ctx
	b.logger.DebugContext(ctx, "matter.mdns.operational.deferred",
		slog.String("hint", "no fabric installed yet — skipping `_matter._tcp` publish until AnnounceFabric"))
	return nil
}

// AnnounceFabric re-publishes the operational mDNS record with the
// supplied CompressedFabricID + NodeID so commissioners can resolve
// the bridge to its post-commissioning Matter identity (chip-tool's
// `FindOperationalForStayActive` queries `<compressed>-<node>._matter._tcp.local`).
//
// fabricIndex is the fabric the identity belongs to: the bridge records
// the published instance under it, and the "reconnect" and
// "retransmit" broadcast events of a session on that fabric reach this
// instance only.
//
// Idempotent — calling with the same values overwrites the prior
// publish. A publish the advertiser refuses is returned, as
// [Bridge.AnnounceCommissioning] returns it, and the instance is not
// recorded; the caller decides whether to log or retry. Without an
// advertiser nothing is published and the result is nil, nor once
// [Bridge.Stop] takes the bridge down; a Stop that returned having torn
// nothing down holds no announcement back.
//
// The announcement runs over the full broadcast schedule, and goes out once
// when a client of the fabric holds a subscription: it is connected, and
// the one broadcast is for its convenience. One still being established does
// not count, as matter.js adds a subscription to its session's when it is
// activated (activate, unless session.isClosing,
// packages/node/src/node/server/ServerSubscription.ts:415-425 at 2fc8945be). Mirrors matter.js
// DeviceAdvertiser #advertiseFabric (packages/protocol/src/protocol/
// DeviceAdvertiser.ts:363-391 at 2fc8945be: the return while closing
// :364-366, "startup" turned into "retransmit" :374-384).
func (b *Bridge) AnnounceFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedFabricID [8]byte, nodeID datatype.NodeID) error {
	if b.advertiser == nil || b.stop.tearsDown.Load() {
		return nil
	}
	pubCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	opCfg := mdns.OperationalServiceConfig{
		Logger:             b.logger,
		CompressedFabricID: compressedFabricID,
		NodeID:             nodeID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		// HostName empty → the advertiser's MAC-derived default (mdns defaultHostName) so the
		// SRV target resolves via macOS Bonjour / Linux avahi A/AAAA.
		HostName: "",
		// T key: matter.js ServerNetworkRuntime.ts:345 at 2fc8945be sets
		// supportedTransports {tcpClient: outgoing, tcpServer: incoming}
		// for the operational advertisement only (MdnsAdvertisement.ts:213-214).
		TCPClient: b.cfg.TCP.Outgoing,
		TCPServer: b.cfg.TCP.Incoming,
		// The node's reported intervals (DeviceAdvertiser.ts:368-371); the
		// record caps them (mdns capAdvertisedIntervals).
		SessionIdleInterval:    uint32(b.cfg.SessionIntervals.Idle.Milliseconds()),            //nolint:gosec // G115: node bounds it to uint32
		SessionActiveInterval:  uint32(b.cfg.SessionIntervals.Active.Milliseconds()),          //nolint:gosec // G115: node bounds it to uint32
		SessionActiveThreshold: uint32(b.cfg.SessionIntervals.ActiveThreshold.Milliseconds()), //nolint:gosec // G115: node bounds it to uint16
	}
	// An ICD governs its own advertised intervals: the ICD key, its
	// threshold as SAT, and no SII while LIT (DeviceAdvertiser.ts:368-371,
	// IcdManagementServer.ts:482-495).
	if a, ok := b.icdAdvertisement(); ok {
		mode := a.Mode
		opCfg.ICD = &mode
		opCfg.SessionActiveThreshold = uint32(a.ActiveThreshold.Milliseconds()) //nolint:gosec // G115: a uint16 of milliseconds
		opCfg.OmitSessionIdleInterval = a.OmitIdleInterval
	}
	svc := mdns.BuildOperationalService(opCfg)
	if err := b.advertiser.Publish(pubCtx, svc, b.operationalEvent(fabricIndex)); err != nil {
		return fmt.Errorf("bridge: announce fabric %s: %w", svc.InstanceName, err)
	}
	b.setOperationalInstance(fabricIndex, svc.InstanceName)
	b.signalDNSSD(fabricIndex, "published", svc.InstanceName)
	if b.advertiserIsNoop() {
		b.logger.WarnContext(ctx, "matter.mdns.fabric_not_advertised",
			slog.String("instance", svc.InstanceName),
			slog.String("hint", "mdns_advertise=noop suppresses the operational record — controllers cannot resolve the bridge after commissioning"))
		return nil
	}
	b.logger.InfoContext(ctx, "matter.mdns.fabric_published",
		slog.String("instance", svc.InstanceName))
	return nil
}

// operationalEvent is the broadcast event of an announcement of
// fabricIndex's operational service ([Bridge.AnnounceFabric]).
func (b *Bridge) operationalEvent(fabricIndex datatype.FabricIndex) mdns.BroadcastEvent {
	m := b.subscriptionManagerLocked()
	if m != nil && m.HasEstablished(fabricIndex) {
		return mdns.EventRetransmit
	}
	return mdns.EventStartup
}

// WithdrawFabric retracts the operational `_matter._tcp` instance for
// the given (compressedFabricID, nodeID) identity — the counterpart to
// [Bridge.AnnounceFabric] for RemoveFabric and for an UpdateNOC that
// changed the NodeID. A republish alone cannot retire the record: the
// advertiser re-announces what it still holds, so the stale
// <compressedID>-<nodeID> instance keeps answering until its TTL and
// commissioners resolve an identity that no longer exists. Mirrors
// matter.js DeviceAdvertiser.ts:87-114, :116-119 at 2fc8945be (close the fabric's
// advertisements on update/delete before re-advertising). fabricIndex
// is the fabric the identity belonged to: the bridge forgets the
// instance it recorded for it, so no broadcast event reaches it again,
// whether or not the advertiser's withdraw succeeds; a withdraw the
// advertiser refuses is returned. An instance the advertiser does not hold
// ([mdns.ErrServiceNotFound]) is withdrawn already and is no error. Without an
// advertiser nothing is withdrawn and the result is nil.
func (b *Bridge) WithdrawFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedFabricID [8]byte, nodeID datatype.NodeID) error {
	if b.advertiser == nil {
		return nil
	}
	wCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	svc := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		Logger:             b.logger,
		CompressedFabricID: compressedFabricID,
		NodeID:             nodeID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		HostName:           "",
		TCPClient:          b.cfg.TCP.Outgoing,
		TCPServer:          b.cfg.TCP.Incoming,
	})
	b.forgetOperationalInstance(fabricIndex, svc.InstanceName)
	b.signalDNSSD(fabricIndex, "withdrawn", svc.InstanceName)
	if err := b.advertiser.Withdraw(wCtx, svc.InstanceName, svc.ServiceType); err != nil {
		if errors.Is(err, mdns.ErrServiceNotFound) {
			return nil
		}
		return fmt.Errorf("bridge: withdraw fabric %s: %w", svc.InstanceName, err)
	}
	b.logger.InfoContext(ctx, "matter.mdns.fabric_withdrawn",
		slog.String("instance", svc.InstanceName))
	return nil
}

// setOperationalInstance records instance as fabricIndex's operational
// service; index 0 (no fabric) records nothing.
func (b *Bridge) setOperationalInstance(fabricIndex datatype.FabricIndex, instance string) {
	if fabricIndex == 0 {
		return
	}
	b.mu.Lock()
	if b.operationalByFabric == nil {
		b.operationalByFabric = make(map[datatype.FabricIndex]string)
	}
	b.operationalByFabric[fabricIndex] = instance
	b.mu.Unlock()
}

// forgetOperationalInstance drops fabricIndex's record when it still
// names instance — a later AnnounceFabric for the same fabric (an
// UpdateNOC that changed the identity) is not undone by the withdraw of
// the old one.
func (b *Bridge) forgetOperationalInstance(fabricIndex datatype.FabricIndex, instance string) {
	b.mu.Lock()
	if b.operationalByFabric[fabricIndex] == instance {
		delete(b.operationalByFabric, fabricIndex)
	}
	b.mu.Unlock()
}

// operationalInstanceFor is the one lookup the broadcast events use: the
// instance name of fabricIndex's operational service. Index 0 (a session
// without a fabric) and an index with no announced service report false,
// and the event does nothing — matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:171-186 at 2fc8945be
// returns when the session has no fabric, and
// packages/protocol/src/advertisement/Advertiser.ts:69-75 at 2fc8945be
// (advertisementForFabric) finds no advertisement for a fabric that has
// none.
func (b *Bridge) operationalInstanceFor(fabricIndex datatype.FabricIndex) (string, bool) {
	if fabricIndex == 0 {
		return "", false
	}
	b.mu.RLock()
	instance, ok := b.operationalByFabric[fabricIndex]
	b.mu.RUnlock()
	return instance, ok
}

// CommissioningAdvertisement describes the parameters the bridge
// publishes on `_matterc._udp` while a commissioning window is open.
// All fields are stamped from the configured / ephemeral
// commissioning state held by the [CommissioningWindow] and the
// daemon's setup payload — the bridge itself does not know about
// passcodes.
type CommissioningAdvertisement struct {
	Discriminator     uint16
	VendorID          datatype.VendorID
	ProductID         uint16
	NodeLabel         string
	CommissioningMode uint8
	DeviceTypeID      datatype.DeviceTypeID
	// Hints is the record's pairing hint bitmap (`PH`,
	// [mdns.CommissionableServiceConfig].Hints); zero sends the default.
	Hints              mdns.PairingHints
	PairingInstruction string
	InstanceID         [8]byte

	// RotatingID is the optional Rotating Device Identifier, as
	// connectedhomeip generates it (generateRotatingDeviceIdAsBinary,
	// src/setup_payload/AdditionalDataPayloadGenerator.cpp:81 at
	// 043d5633; matter.js advertises no RI key,
	// packages/protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts:85-92
	// at 2fc8945be) — 36 uppercase-hex characters when present, empty to
	// suppress the `RI` TXT key. Callers compute it via
	// [mdns.GenerateRotatingID] from a persisted UniqueID + LifetimeCounter
	// pair; the bridge merely forwards the precomputed value into the mDNS
	// service config.
	RotatingID string
}

// AnnounceCommissioning publishes the `_matterc._udp` record (with
// `_L<long>`, `_S<short>`, `_V<vendor>` subtypes per Matter §4.3.1.3)
// so commissioners discover the bridge by service-type filter while
// the window is open. Idempotent — a second call replaces the prior
// publish. A pairing hint and pairing instruction that do not belong
// together ([mdns.CommissionableServiceConfig.Validate]) are an error
// wrapping [mdns.ErrInvalidService], and nothing is published.
//
// The instance name is remembered on the bridge so
// [Bridge.WithdrawCommissioning] can withdraw the right record on
// window close.
func (b *Bridge) AnnounceCommissioning(ctx context.Context, params CommissioningAdvertisement) error {
	if b == nil || b.advertiser == nil {
		return nil
	}
	pubCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	cfg := mdns.CommissionableServiceConfig{
		Logger:             b.logger,
		InstanceID:         params.InstanceID,
		Discriminator:      params.Discriminator,
		VendorID:           params.VendorID,
		ProductID:          params.ProductID,
		CommissioningMode:  params.CommissioningMode,
		DeviceTypeID:       params.DeviceTypeID,
		DeviceName:         params.NodeLabel,
		Hints:              params.Hints,
		PairingInstruction: params.PairingInstruction,
		RotatingID:         params.RotatingID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		// HostName empty → the advertiser's MAC-derived default (mdns defaultHostName) so the
		// SRV target resolves via macOS Bonjour / Linux avahi A/AAAA.
		HostName: "",
	}
	// A pairing hint and instruction that do not belong together are
	// refused, not advertised — matter.js throws in the advertisement's
	// constructor ([mdns.CommissionableServiceConfig.Validate]).
	if err := cfg.Validate(); err != nil {
		b.logger.WarnContext(ctx, "matter.mdns.commissioning_invalid", slog.Any("err", err))
		return fmt.Errorf("matter.mdns.commissioning_publish: %w", err)
	}
	svc := mdns.BuildCommissionableService(cfg)
	if err := b.advertiser.Publish(pubCtx, svc, mdns.EventStartup); err != nil {
		b.logger.WarnContext(ctx, "matter.mdns.commissioning_publish_err",
			slog.String("instance", svc.InstanceName),
			slog.Any("err", err))
		return fmt.Errorf("matter.mdns.commissioning_publish: %w", err)
	}
	b.mu.Lock()
	b.commissioningInstanceName = svc.InstanceName
	b.commissioningService = svc
	b.mu.Unlock()
	// The noop advertiser accepts every Publish without emitting a
	// single multicast packet. Logging "published" then sends an
	// operator hunting network problems while the record never left the
	// process — commissioners report "device not found" against a QR
	// code that is perfectly valid. Say what actually happened.
	if b.advertiserIsNoop() {
		b.logger.WarnContext(ctx, "matter.mdns.commissioning_not_advertised",
			slog.String("instance", svc.InstanceName),
			slog.Int("discriminator", int(params.Discriminator)),
			slog.String("hint", "mdns_advertise=noop suppresses the commissionable record — commissioners cannot discover the bridge; set the host's mDNS advertiser (node.MDNSAdvertiser or Bridge.New's advertiser) to the mDNS responder (or leave it unset) for pairing"))
		return nil
	}
	b.logger.InfoContext(ctx, "matter.mdns.commissioning_published",
		slog.String("instance", svc.InstanceName),
		slog.String("host", svc.HostName),
		slog.Int("discriminator", int(params.Discriminator)))
	return nil
}

// advertiserIsNoop reports whether the wired advertiser puts nothing on
// the network ([mdns.Advertiser].Enabled false, mdns.Noop or a wrapper of
// it) — i.e. Publish calls succeed without any record reaching a
// controller.
func (b *Bridge) advertiserIsNoop() bool { return !mdns.IsEnabled(b.advertiser) }

// WithdrawCommissioning withdraws the most recent
// [Bridge.AnnounceCommissioning] publish so commissioners no longer
// discover the bridge once the window has closed. No-op when no
// publish is on record.
func (b *Bridge) WithdrawCommissioning(ctx context.Context) {
	b.mu.Lock()
	instance := b.commissioningInstanceName
	b.commissioningInstanceName = ""
	b.commissioningService = mdns.Service{}
	advertiser := b.advertiser
	b.mu.Unlock()
	if instance == "" || advertiser == nil {
		return
	}
	withdrawCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	if err := advertiser.Withdraw(withdrawCtx, instance, mdns.ServiceTypeCommissionable); err != nil {
		b.logger.DebugContext(ctx, "matter.mdns.commissioning_withdraw",
			slog.String("instance", instance),
			slog.Any("err", err))
		return
	}
	b.logger.InfoContext(ctx, "matter.mdns.commissioning_withdrawn",
		slog.String("instance", instance))
}

// udpPort extracts the port from a "host:port" listen string. Returns
// the Matter default (5540) when the string is empty or malformed —
// the listener has already validated the bind, so this fallback only
// affects the advertised SRV record.
func udpPort(listen string) int {
	if listen == "" {
		return udp.MatterPort
	}
	for i := len(listen) - 1; i >= 0; i-- {
		if listen[i] == ':' {
			port := 0
			for _, c := range listen[i+1:] {
				if c < '0' || c > '9' {
					return udp.MatterPort
				}
				port = port*10 + int(c-'0')
			}
			if port == 0 {
				return udp.MatterPort
			}
			return port
		}
	}
	return udp.MatterPort
}
