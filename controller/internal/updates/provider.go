// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The provider side: the manager as the ports of node/'s OTA provider
// (cluster/core.OTAProvider) — what matter.js's
// OtaSoftwareUpdateProviderServer asks its SoftwareUpdateManager
// (packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts
// at effbe2151): checkUpdateAvailable → updateExistsFor
// (OtaSoftwareUpdateProviderServer.ts:402-421), the consent
// hook (OtaSoftwareUpdateProviderServer.ts:390-400) and the
// update attempts (beginQuery … updateApplied,
// OtaSoftwareUpdateProviderServer.ts:153-386), which the
// manager owns under its lock with its queue
// (SoftwareUpdateManager.ts:1733-2105 at effbe2151).

// ProviderConfig is what the OTA provider that serves the manager's
// updates runs with: the ports and hooks of node/'s provider
// (node.OTAProviderConfig, field by field), in cluster/core's types, so
// that this package stays below the node facade (ADR 0026 principle 1).
type ProviderConfig struct {
	ImageSource mattercore.OTAImageSource
	Consent     mattercore.OTAConsent
	// Manager is the manager as the provider's [mattercore.OTAUpdateManager]:
	// the update attempts, the admission of a query, the apply table and
	// the transfer options of a node.
	Manager mattercore.OTAUpdateManager
	// ApplyDelay is [Config].ApplyDelay, the provider's apply delay
	// (mattercore.OTAProviderConfig.ApplyDelay).
	ApplyDelay      time.Duration
	BDXMaxBlockSize uint16
	// Commands wraps the provider's command handlers with [Config]'s
	// script and exchange observer; nil without them (script.go).
	Commands *ProviderCommands
}

// ProviderConfig is the provider configuration that serves the manager's
// updates. The controller builds its provider from it
// (controller/ota_provider.go newOTAProvider). It fills Manager, through
// which the manager takes the statuses, judges a restart query and names
// the transfer options.
func (m *Manager) ProviderConfig() ProviderConfig {
	return ProviderConfig{
		ImageSource:     providerPorts{m},
		Consent:         providerPorts{m},
		Manager:         providerPorts{m},
		ApplyDelay:      m.cfg.ApplyDelay,
		BDXMaxBlockSize: m.cfg.MaxBDXBlockSize,
		Commands:        m.providerCommands(),
	}
}

// SetBDX gives the manager the provider's BDX responder, once the
// controller has built its provider (controller/ota.go openOTA). It may
// be called at any time; the manager reads it under its lock (review II,
// R2-P6-conc-1913).
//
// The manager follows the transfers of the responder's "ota" scope for
// [softwareupdate.UpdateTransferProgress] (progress.go); a responder set
// again replaces the one it followed.
func (m *Manager) SetBDX(r *bdx.Responder) {
	m.progress.follow(r, m.bdxSessionStarted, func() {
		m.mu.Lock()
		m.cfg.BDX = r
		m.mu.Unlock()
	})
}

func peerOf(p mattercore.OTAPeer) exchange.PeerAddress {
	return exchange.PeerAddress{FabricIndex: p.FabricIndex, NodeID: p.NodeID}
}

// providerPorts is the manager as the provider's ports. It adds no method
// to [Manager]: the provider reaches the manager through it only.
type providerPorts struct{ m *Manager }

var (
	_ mattercore.OTAUpdateManager = providerPorts{}
	_ contract.FabricScopedState  = providerPorts{}
)

// QueryImage implements mattercore.OTAImageSource: checkUpdateAvailable
// over [Manager.UpdateExistsFor]; when that offers nothing, the update
// queued for the node fails if it cannot be delivered
// (dropUndeliverableUpdate, C-5). A host's own image source decides itself
// whether to call the latter.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:402-421 at effbe2151
// (checkUpdateAvailable).
func (s providerPorts) QueryImage(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest) (mattercore.OTAImage, bool, error) {
	d, ok := s.m.UpdateExistsFor(ctx, peerOf(p), req)
	if !ok {
		s.m.dropUndeliverableUpdate(peerOf(p), req.SoftwareVersion)
		return mattercore.OTAImage{}, false, nil
	}
	return mattercore.OTAImage{
		FileDesignator: bdx.FileDesignator(d.Filename), SoftwareVersion: d.NewSoftwareVersion,
		SoftwareVersionString: d.NewSoftwareVersionString, ConsentRequired: d.ConsentRequired,
	}, true, nil
}

// Open implements mattercore.OTAImageSource: the stored image.
func (s providerPorts) Open(ctx context.Context, file string) (bdx.Blob, error) {
	return s.m.cfg.Images.Open(ctx, file)
}

// RequestConsent implements mattercore.OTAConsent:
// requestUserConsentForUpdate (OtaSoftwareUpdateProviderServer.ts:390-400
// at effbe2151), Unknown without a hook.
func (s providerPorts) RequestConsent(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest, img mattercore.OTAImage) (mattercore.OTAConsentState, time.Duration, error) {
	if s.m.cfg.RequestConsent == nil {
		return mattercore.OTAConsentUnknown, 0, nil
	}
	d := softwareupdate.AvailableDetails{
		NewSoftwareVersion: img.SoftwareVersion, NewSoftwareVersionString: img.SoftwareVersionString,
		Filename: string(img.FileDesignator), ConsentRequired: img.ConsentRequired,
	}
	state, delay := s.m.cfg.RequestConsent(ctx, peerOf(p), req, d)
	return state, delay, nil
}

// BeginQuery implements mattercore.OTAUpdateManager (beginQuery,
// SoftwareUpdateManager.ts:1733-1741 at effbe2151).
func (s providerPorts) BeginQuery(_ context.Context, p mattercore.OTAPeer) *mattercore.OTAUpdateAttempt {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.touchLocked(peerOf(p))
	return s.m.attempts.Begin(p)
}

// EndQuery implements mattercore.OTAUpdateManager (endQuery,
// SoftwareUpdateManager.ts:1782-1791 at effbe2151).
func (s providerPorts) EndQuery(_ context.Context, a *mattercore.OTAUpdateAttempt) {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.attempts.EndQuery(a)
}

// AdmitQuery implements mattercore.OTAUpdateManager: the admission table,
// with the queue's rows — an Applying attempt linked to the queued update
// of a node that queries below its target fails the update (row 2), and
// the startUp of a restart is suppressed only while the node has a queued
// update (rows 1a and 5). A transfer of a node with no attempt any more
// is cancelled and the query admitted (row 1a).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1801-1897 at effbe2151
// (admitQuery).
func (s providerPorts) AdmitQuery(_ context.Context, op mattercore.OTAPeer, sessionID datatype.SessionID, reportedVersion uint32) bool {
	m := s.m
	p := peerOf(op)
	transfer := m.admissionTransferOf(p)
	m.mu.Lock()
	ad := m.attempts.AdmitQuery(op, sessionID, transfer, nil, m.clock.Now())
	running := ad.Running
	if running != nil && ad.Admitted && running.Ended() {
		if e := m.linkedEntryLocked(running); e != nil && running.Status() == mattercore.OTAUpdateApplying &&
			reportedVersion < e.TargetSoftwareVersion {
			m.log.Warn("ota.manager.apply_failed_query", slog.String("node", peerString(p)),
				slog.Uint64("version", uint64(reportedVersion)), slog.Uint64("target", uint64(e.TargetSoftwareVersion)))
			m.signal(p, pairsignal.OTAAppliedBelowQuery, reportedVersion, e.TargetSoftwareVersion)
			m.failUpdateLocked(e) //nolint:contextcheck // the queue's work runs on the manager's lifetime
		}
	}
	if running != nil && !ad.Admitted && !ad.CancelTransfer {
		m.log.Info("ota.manager.query_busy", slog.String("node", peerString(p)), slog.String("attempt", running.String()))
	}
	m.unlock()
	if !ad.CancelTransfer {
		return ad.Admitted
	}
	if err := m.cancelTransferForRestart(p); err != nil {
		m.log.Warn("ota.manager.restart_cancel_failed", slog.String("node", peerString(p)), slog.Bool("orphaned", running == nil), slog.Any("err", err))
		return false
	}
	m.log.Info("ota.manager.transfer_cancelled", slog.String("node", peerString(p)), slog.Bool("orphaned", running == nil))
	m.mu.Lock()
	if running != nil {
		m.attempts.EndAttempt(running)
	}
	// The node may have lost its queued update while the transfer was
	// cancelled (SoftwareUpdateManager.ts:1887-1895 at effbe2151).
	if ad.NodeRestarted && m.indexOfLocked(p) >= 0 {
		m.startUpSuppress[p] = sessionID
		m.touchLocked(p)
	}
	m.unlock()
	return true
}

// admissionTransferOf is the node's running "ota" transfer, as an untyped
// nil when none runs.
func (m *Manager) admissionTransferOf(p exchange.PeerAddress) admissionTransfer {
	return m.deps.admissionOf(p)
}

// responderAdmission is admissionTransferOf from the BDX responder
// (liveDeps).
func (m *Manager) responderAdmission(p exchange.PeerAddress) admissionTransfer {
	r := m.bdxResponder()
	if r == nil {
		return nil
	}
	t := r.SessionFor(bdx.Peer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}, "ota")
	if t == nil {
		return nil // no typed nil in the interface
	}
	return t
}

// cancelTransferForRestart cancels the node's transfer for its restart, or
// one the node has no attempt for any more
// (SoftwareUpdateManager.ts:1878-1884 at effbe2151), outside m.mu.
func (m *Manager) cancelTransferForRestart(p exchange.PeerAddress) error {
	return m.deps.disablePeer(p)
}

// responderDisable disables p for the "ota" scope and closes its transfer
// on the BDX responder (liveDeps).
func (m *Manager) responderDisable(p exchange.PeerAddress) error {
	if r := m.bdxResponder(); r != nil {
		return r.DisablePeerForScope(bdx.Peer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}, "ota", true)
	}
	return nil
}

// MayDelegateConsentTo implements mattercore.OTAUpdateManager
// ([Manager.mayDelegateConsentTo]).
func (s providerPorts) MayDelegateConsentTo(_ context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest) bool {
	return s.m.mayDelegateConsentTo(peerOf(p), req)
}

// ReportAttemptStatus implements mattercore.OTAUpdateManager
// (reportAttemptStatus, SoftwareUpdateManager.ts:2022-2035 at effbe2151).
func (s providerPorts) ReportAttemptStatus(_ context.Context, a *mattercore.OTAUpdateAttempt, status mattercore.OTAUpdateStatus, unless ...mattercore.OTAUpdateStatus) bool {
	s.m.mu.Lock()
	defer s.m.unlock()
	if a.Ended() || slices.Contains(unless, a.Status()) {
		return false
	}
	s.m.reportAttemptStatusLocked(a, status, 0)
	return true
}

// OfferUpdate implements mattercore.OTAUpdateManager (offerUpdate,
// SoftwareUpdateManager.ts:1743-1761 at effbe2151).
func (s providerPorts) OfferUpdate(_ context.Context, a *mattercore.OTAUpdateAttempt, token []byte, version uint32) bool {
	s.m.mu.Lock()
	defer s.m.unlock()
	return s.m.attempts.OfferUpdate(a, token, version)
}

// OfferAnswered implements mattercore.OTAUpdateManager: the attempt is
// answered, ends the node's attempts it replaces, and is linked to the
// node's queued update when it offers the update's target.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1763-1780 at effbe2151
// (offerAnswered).
func (s providerPorts) OfferAnswered(_ context.Context, a *mattercore.OTAUpdateAttempt) {
	m := s.m
	m.mu.Lock()
	defer m.unlock()
	if a.Ended() {
		return
	}
	m.attempts.AnswerAttempt(a)
	if !m.suppress {
		m.linkAttemptLocked(a)
	}
}

// AttemptFor implements mattercore.OTAUpdateManager (attemptFor,
// SoftwareUpdateManager.ts:1793-1800 at effbe2151).
func (s providerPorts) AttemptFor(_ context.Context, p mattercore.OTAPeer, token []byte) *mattercore.OTAUpdateAttempt {
	s.m.mu.Lock()
	defer s.m.unlock()
	return s.m.attempts.Find(p, token)
}

// ApplyUpdate implements mattercore.OTAUpdateManager: the apply table, and
// the status it records — Applying with the delay, or Cancelled — moves
// the queued update linked to the attempt. A scripted Proceed's delay
// (script.go) arrives in ctx and replaces the provider's.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1937-1959 at effbe2151
// (applyUpdate).
func (s providerPorts) ApplyUpdate(ctx context.Context, p mattercore.OTAPeer, token []byte, newVersion uint32, applyDelay time.Duration) bool {
	m := s.m
	m.mu.Lock()
	defer m.unlock()
	m.touchLocked(peerOf(p)) // an unknown token begins an attempt
	if o, ok := applyOverrideFrom(ctx); ok && o.set {
		applyDelay = wholeSeconds(o.delay)
	}
	a, allowed := m.attempts.ApplyUpdate(p, token, newVersion)
	switch {
	case allowed:
		m.reportAttemptStatusLocked(a, mattercore.OTAUpdateApplying, applyDelay) //nolint:contextcheck // the queue's work runs on the manager's lifetime
	case a != nil:
		m.reportAttemptStatusLocked(a, mattercore.OTAUpdateCancelled, 0) //nolint:contextcheck // the queue's work runs on the manager's lifetime
	default:
		m.log.InfoContext(ctx, "ota.manager.apply_version_zero_unknown_token", slog.String("node", peerString(peerOf(p))))
		m.signal(peerOf(p), pairsignal.OTAUnknownTokenVersion0, 0, 0)
	}
	return allowed
}

// UpdateApplied implements mattercore.OTAUpdateManager (updateApplied,
// SoftwareUpdateManager.ts:1974-1984 at effbe2151).
func (s providerPorts) UpdateApplied(_ context.Context, p mattercore.OTAPeer, token []byte, softwareVersion uint32) {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.updateAppliedLocked(p, token, softwareVersion)
}

// BDXTransferOptionsFor implements mattercore.OTAUpdateManager: the
// options [Manager.TransferOptionsFor] names (bdxTransferOptionsFor,
// SoftwareUpdateManager.ts:1526-1536 at effbe2151).
func (s providerPorts) BDXTransferOptionsFor(_ context.Context, p mattercore.OTAPeer) bdx.ScopeConfig {
	o := s.m.TransferOptionsFor(peerOf(p))
	out := bdx.ScopeConfig{AdditionalMrpDelay: o.AdditionalMrpDelay}
	if o.MaxBlockSize != nil {
		out.MaxBlockSize = *o.MaxBlockSize
	}
	return out
}

// MatterDropFabric implements contract.FabricScopedState: the removed
// fabric's attempts end — the queued updates that followed them are reset
// — and its nodes lose their transfer scope (owner decision 167).
func (s providerPorts) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	m := s.m
	m.mu.Lock()
	peers := m.attempts.DropFabric(fabricIndex)
	m.unlock()
	for _, p := range peers {
		m.closeTransfer(peerOf(p))
	}
	return nil
}

// MatterHeldFabrics implements contract.FabricScopedState: the fabrics of
// the running attempts.
func (s providerPorts) MatterHeldFabrics() []datatype.FabricIndex {
	s.m.mu.Lock()
	defer s.m.unlock()
	return s.m.attempts.Fabrics()
}
