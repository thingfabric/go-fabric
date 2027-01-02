// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

package updates

import (
	"context"
	"log/slog"
	"maps"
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
// at 2fc8945be): checkUpdateAvailable → updateExistsFor
// (OtaSoftwareUpdateProviderServer.ts:402-421), the consent
// hook (OtaSoftwareUpdateProviderServer.ts:390-400) and the
// update attempts (beginQuery … updateApplied,
// OtaSoftwareUpdateProviderServer.ts:153-386), which the
// manager owns under its lock with its queue
// (SoftwareUpdateManager.ts:1733-2105 at 2fc8945be).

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
// be called at any time; the manager reads it under its lock.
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

// QueryImage implements mattercore.OTAImageSource: checkUpdateAvailable over
// [Manager.UpdateExistsFor]; when that offers nothing, the update queued for
// the node fails if it cannot be delivered (dropUndeliverableUpdate). Stored
// images that could not be read are no such answer: the query fails, and the
// queued update waits for the node's next one. With a
// host's own image source the host calls dropUndeliverableUpdate, or does
// not.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:402-421
// at 2fc8945be (checkUpdateAvailable).
func (s providerPorts) QueryImage(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest) (mattercore.OTAImage, bool, error) {
	d, ok, err := s.m.UpdateExistsFor(ctx, peerOf(p), req)
	if err != nil {
		s.m.log.WarnContext(ctx, "ota.manager.query_failed", slog.String("node", peerString(peerOf(p))), slog.Any("err", err))
		return mattercore.OTAImage{}, false, err
	}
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
// at 2fc8945be), Unknown without a hook.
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
// SoftwareUpdateManager.ts:1733-1741 at 2fc8945be).
func (s providerPorts) BeginQuery(_ context.Context, p mattercore.OTAPeer) *mattercore.OTAUpdateAttempt {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.touchLocked(peerOf(p))
	return s.m.attempts.Begin(p)
}

// EndQuery implements mattercore.OTAUpdateManager (endQuery,
// SoftwareUpdateManager.ts:1782-1791 at 2fc8945be).
func (s providerPorts) EndQuery(_ context.Context, a *mattercore.OTAUpdateAttempt) {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.attempts.EndQuery(a)
}

// AdmitQuery implements mattercore.OTAUpdateManager by
// [mattercore.OTAUpdateAttempts.AdmitQuery], with what the queue has to do with it: a
// node whose applying attempt, linked to its queued update, ends for a query that
// reports a version below the update's target did not apply it, and the update
// fails; and the startUp a restart announces is suppressed on the query's
// session while the node has a queued update, read again after the cancel.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1849-1859, :1887-1895
// at 2fc8945be (admitQuery, the queue's part).
func (s providerPorts) AdmitQuery(_ context.Context, op mattercore.OTAPeer, sessionID datatype.SessionID, reportedVersion uint32) bool {
	m := s.m
	p := peerOf(op)
	node := slog.String("node", peerString(p))
	return m.attempts.AdmitQuery(op, sessionID, mattercore.OTAQueryAdmission{
		Lock: m.mu.Lock, Unlock: m.unlock, SessionActivity: m.cfg.SessionActivity,
		Transfer: func() mattercore.OTATransfer { return m.bdxSessionForLocked(p) },
		Cancel: func() error {
			err := m.deps.disablePeer(p)
			if err != nil {
				m.log.Warn("ota.manager.restart_cancel_failed", node, slog.Any("err", err))
			}
			return err
		},
		Decided: func(d mattercore.OTAAdmission) {
			switch {
			case d.Admitted && d.Running != nil:
				if e := m.linkedEntryLocked(d.Running); e != nil && d.Running.Status() == mattercore.OTAUpdateApplying &&
					reportedVersion < e.TargetSoftwareVersion {
					m.log.Warn("ota.manager.apply_failed_query", node,
						slog.Uint64("version", uint64(reportedVersion)), slog.Uint64("target", uint64(e.TargetSoftwareVersion)))
					m.signal(p, pairsignal.OTAAppliedBelowQuery, reportedVersion, e.TargetSoftwareVersion)
					m.failUpdateLocked(e)
				}
			case !d.Admitted && !d.CancelTransfer:
				m.log.Info("ota.manager.query_busy", node)
			}
		},
		Cancelled: func(d mattercore.OTAAdmission) {
			m.log.Info("ota.manager.transfer_cancelled", node, slog.Bool("orphaned", d.Running == nil))
			if d.NodeRestarted && m.indexOfLocked(p) >= 0 {
				m.startUpSuppress[p] = sessionID
				m.touchLocked(p)
			}
		},
	})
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
// (reportAttemptStatus, SoftwareUpdateManager.ts:2022-2035 at 2fc8945be).
func (s providerPorts) ReportAttemptStatus(_ context.Context, a *mattercore.OTAUpdateAttempt, status mattercore.OTAUpdateStatus, unless ...mattercore.OTAUpdateStatus) bool {
	s.m.mu.Lock()
	defer s.m.unlock()
	previous, recorded := s.m.attempts.ReportStatus(a, status, unless...)
	if recorded {
		s.m.statusRecordedLocked(a, previous, status)
	}
	return recorded
}

// OfferUpdate implements mattercore.OTAUpdateManager (offerUpdate,
// SoftwareUpdateManager.ts:1743-1761 at 2fc8945be).
func (s providerPorts) OfferUpdate(_ context.Context, a *mattercore.OTAUpdateAttempt, token []byte, version uint32) bool {
	s.m.mu.Lock()
	defer s.m.unlock()
	return s.m.attempts.OfferUpdate(a, token, version)
}

// OfferAnswered implements mattercore.OTAUpdateManager. From here the attempt
// is the node's current one, and the queue follows it if it is about the
// queued version.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1763-1780
// at 2fc8945be (offerAnswered).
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
// SoftwareUpdateManager.ts:1793-1800 at 2fc8945be).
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
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1937-1959 at 2fc8945be
// (applyUpdate).
func (s providerPorts) ApplyUpdate(ctx context.Context, p mattercore.OTAPeer, token []byte, newVersion uint32, applyDelay time.Duration) bool {
	m := s.m
	m.mu.Lock()
	defer m.unlock()
	m.touchLocked(peerOf(p)) // an unknown token begins an attempt
	if o, ok := applyOverrideFrom(ctx); ok && o.set {
		applyDelay = wholeSeconds(o.delay)
	}
	d := m.attempts.ApplyUpdate(p, token, newVersion, applyDelay)
	switch {
	case d.Allowed:
		m.statusRecordedLocked(d.Attempt, d.Previous, mattercore.OTAUpdateApplying) //nolint:contextcheck // the queue's work runs on the manager's lifetime
	case d.Attempt != nil:
		m.statusRecordedLocked(d.Attempt, d.Previous, mattercore.OTAUpdateCancelled) //nolint:contextcheck // the queue's work runs on the manager's lifetime
	default:
		m.log.InfoContext(ctx, "ota.manager.apply_version_zero_unknown_token", slog.String("node", peerString(peerOf(p))))
		m.signal(peerOf(p), pairsignal.OTAUnknownTokenVersion0, 0, 0)
	}
	return d.Allowed
}

// UpdateApplied implements mattercore.OTAUpdateManager (updateApplied,
// SoftwareUpdateManager.ts:1974-1984 at 2fc8945be).
func (s providerPorts) UpdateApplied(_ context.Context, p mattercore.OTAPeer, token []byte, softwareVersion uint32) {
	s.m.mu.Lock()
	defer s.m.unlock()
	s.m.updateAppliedLocked(p, token, softwareVersion)
}

// BDXTransferOptionsFor implements mattercore.OTAUpdateManager: the
// options [Manager.TransferOptionsFor] names (bdxTransferOptionsFor,
// SoftwareUpdateManager.ts:1526-1536 at 2fc8945be).
func (s providerPorts) BDXTransferOptionsFor(_ context.Context, p mattercore.OTAPeer) bdx.ScopeConfig {
	o := s.m.TransferOptionsFor(peerOf(p))
	out := bdx.ScopeConfig{AdditionalMrpDelay: o.AdditionalMrpDelay}
	if o.MaxBlockSize != nil {
		out.MaxBlockSize = *o.MaxBlockSize
	}
	return out
}

// MatterDropFabric implements contract.FabricScopedState: what the manager keeps
// by a node of the removed fabric goes — its consent, the update found for it, its
// queued update and its attempts — and the node loses its transfer scope, so a
// later fabric on the index inherits none of it.
func (s providerPorts) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	m := s.m
	m.mu.Lock()
	peers := m.forgetFabricLocked(fabricIndex)
	m.unlock()
	for _, p := range peers {
		if m.cfg.Armer != nil {
			m.cfg.Armer.Disarm(p)
		}
		m.closeTransfer(p)
	}
	return nil
}

// MatterHeldFabrics implements contract.FabricScopedState: the fabrics of the nodes
// the manager keeps anything by, which a drop would take.
func (s providerPorts) MatterHeldFabrics() []datatype.FabricIndex {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	fabrics := map[datatype.FabricIndex]bool{}
	for p := range s.m.keptPeersLocked() {
		fabrics[p.FabricIndex] = true
	}
	return slices.Sorted(maps.Keys(fabrics))
}
