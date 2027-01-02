// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// This file is the requestor's query, download and apply flow, a port of
// matter.js packages/node/src/behaviors/ota-software-update-requestor/
// OtaSoftwareUpdateRequestorServer.ts:494-1329 at 2fc8945be.

// queryTimer is the update query timer (internal.updateQueryTimer, OtaSoftwareUpdateRequestorServer.ts:1451).
// A timer that fired stays set, no longer running, as matter.js's Timer
// does: #handleUpdatedDefaultOtaProviders tests for its absence (OtaSoftwareUpdateRequestorServer.ts:374),
// #scheduleUpdateQuery for running (OtaSoftwareUpdateRequestorServer.ts:505).
type queryTimer struct {
	timer   clock.Timer
	running bool
}

func (r *OTASoftwareUpdateRequestor) stopTimerLocked() {
	if r.timer != nil && r.timer.running {
		r.timer.timer.Stop()
		r.timer.running = false
	}
}

// scheduleUpdateQuery mirrors #scheduleUpdateQuery (OtaSoftwareUpdateRequestorServer.ts:494-531): a query
// after delay (nil: keep a running timer, else the regular interval) and,
// with provider, against that provider once. It reports whether a query is
// scheduled when it returns.
func (r *OTASoftwareUpdateRequestor) scheduleUpdateQuery(delay *time.Duration, reason scheduleReason, provider *otadef.ProviderLocation) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if provider != nil && r.queryFabricGone && provider.FabricIndex == r.queryFabric {
		return false // a Busy provider whose fabric was dropped is not asked again
	}
	if provider != nil {
		p := *provider
		r.selected = &p
		if reason == reasonBusy {
			r.providerRetries++
		}
	} else {
		r.providerRetries = 0
	}
	if r.timer != nil {
		if delay == nil && r.timer.running {
			return true // OtaSoftwareUpdateRequestorServer.ts:505-508, already scheduled
		}
		r.stopTimerLocked()
		r.timer = nil
	}
	if !r.updatePossible || len(r.active) == 0 || r.stopped {
		return false
	}
	if delay == nil && r.state != otadef.UpdateStateIdle {
		r.logger.Info("matter.ota.schedule_refused", slog.Int("state", int(r.state)))
		return false
	}
	d := r.cfg.UpdateQueryInterval
	if delay != nil {
		d = *delay
	}
	r.logger.Info("matter.ota.query_scheduled", slog.Duration("in", d), slog.String("reason", reason.String()))
	t := &queryTimer{running: true}
	t.timer = r.clock.AfterFunc(d, func() {
		r.mu.Lock()
		current := r.timer == t && t.running
		if current {
			t.running = false
		}
		r.mu.Unlock()
		if current {
			r.goRun(r.performUpdateQuery)
		}
	})
	r.timer = t
	return true
}

// chooseUpdateProvider mirrors #chooseUpdateProvider (OtaSoftwareUpdateRequestorServer.ts:534-559): a selected
// provider once, else the active provider queried longest ago — the list
// itself sorted, stable, by that timestamp, as matter.js sorts the state
// array in place.
func (r *OTASoftwareUpdateRequestor) chooseUpdateProvider() *otadef.ProviderLocation {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected != nil {
		p := *r.selected
		r.selected, r.queryFabric = nil, p.FabricIndex
		return &p
	}
	if len(r.active) == 0 {
		return nil
	}
	ts := func(a activeProvider) int64 {
		if a.PreviousQueryTimestamp == nil {
			return 0
		}
		return *a.PreviousQueryTimestamp
	}
	sort.SliceStable(r.active, func(i, j int) bool { return ts(r.active[i]) < ts(r.active[j]) })
	p := r.active[0].Location
	r.queryFabric = p.FabricIndex
	return &p
}

// performUpdateQuery mirrors #performUpdateQuery (OtaSoftwareUpdateRequestorServer.ts:577-591), then applies
// what the query prepared once it ended (#prepareApplyUpdate's onFinalize,
// OtaSoftwareUpdateRequestorServer.ts:1303).
func (r *OTASoftwareUpdateRequestor) performUpdateQuery(ctx context.Context) {
	r.mu.Lock()
	if r.queryRunning {
		r.mu.Unlock()
		r.logger.InfoContext(ctx, "matter.ota.query_still_running")
		return
	}
	r.queryRunning = true
	r.mu.Unlock()
	if pending := r.runUpdateQuery(ctx); pending != nil {
		r.applyPreparedUpdate(ctx, *pending)
	}
}

// runUpdateQuery runs queryForUpdate and clears queryRunning however it
// ends — a panic included, which would otherwise leave the flag set and
// every later timer skipping. Mirrors `try { await this.#queryForUpdate() }
// finally { this.internal.queryRunning = false }`
// (OtaSoftwareUpdateRequestorServer.ts:585-590 at 2fc8945be). It returns
// the update the query prepared, if any.
func (r *OTASoftwareUpdateRequestor) runUpdateQuery(ctx context.Context) (pending *pendingApply) {
	defer func() {
		r.mu.Lock()
		r.queryRunning, r.queryFabric, r.queryFabricGone = false, 0, false
		pending, r.pendingApply = r.pendingApply, nil
		announced := r.announcedDuringQuery
		r.announcedDuringQuery = nil
		r.mu.Unlock()
		// The announcements of the query's time, handled after it as
		// matter.js's wait for its transaction (MatterInvoke).
		for _, a := range announced {
			if err := r.announceOtaProvider(a.ctx, a.fabric, a.req); err != nil {
				r.logger.InfoContext(a.ctx, "matter.ota.announcement_failed", slog.Any("err", err))
			}
		}
	}()
	r.queryForUpdate(ctx)
	return nil
}

// queryOutcome is QueryOutcome (OtaSoftwareUpdateRequestorServer.ts:80-89).
type queryOutcome uint8

const (
	outcomeFinished queryOutcome = iota
	outcomeDelayed
	outcomeApplyPrepared
)

// queryForUpdate mirrors #queryForUpdate (OtaSoftwareUpdateRequestorServer.ts:593-651).
func (r *OTASoftwareUpdateRequestor) queryForUpdate(ctx context.Context) {
	r.mu.Lock()
	applying := r.state == otadef.UpdateStateApplying
	r.mu.Unlock()
	if applying {
		r.logger.InfoContext(ctx, "matter.ota.query_skipped_applying")
		return
	}

	// matter.js applies a valid file already downloaded without asking a
	// provider (OtaSoftwareUpdateRequestorServer.ts:600-618 at 2fc8945be); this requestor never applies an
	// image without the provider's Proceed (BD-Matter-OTARequestor-
	// NoApplyWithoutProceed): a file left over is dropped and the update
	// asked for again.
	r.dropDownloadedImage(ctx)

	r.setProgress(ctx, nil)

	provider := r.chooseUpdateProvider()
	if provider == nil {
		r.logger.InfoContext(ctx, "matter.ota.no_provider")
		r.mu.Lock()
		r.stopTimerLocked()
		r.timer = nil
		r.mu.Unlock()
		return
	}

	r.updateState(ctx, otadef.UpdateStateQuerying, otadef.ChangeReasonSuccess, nil)

	outcome, reason := outcomeFinished, otadef.ChangeReasonSuccess
	sess, err := r.connect(ctx, *provider)
	if err == nil {
		outcome, err = r.queryOtaProvider(ctx, sess, *provider)
	}
	if err != nil {
		// OtaSoftwareUpdateRequestorServer.ts:641-646 at 2fc8945be: handled as no update available, but
		// reported for what it is — matter.js returns to Idle with reason
		// Success (OtaSoftwareUpdateRequestorServer.ts:648-650), this requestor with Failure
		// (BD-Spec-OTARequestor-QueryFailureReason).
		reason = otadef.ChangeReasonFailure
		r.logger.WarnContext(ctx, "matter.ota.provider_failed", slog.Uint64("provider", uint64(provider.ProviderNodeId)), slog.Any("err", err))
		r.signal(pairsignal.Event{
			Kind: pairsignal.OTARequestorQuery, FabricIndex: uint8(provider.FabricIndex), PeerNodeID: uint64(provider.ProviderNodeId),
			Cause: pairsignal.OTAProviderUnreachable, Version: r.cfg.NodeInformation().SoftwareVersion, DebugText: err.Error(),
		})
		r.markActiveOtaProviderNoUpdate(ctx, *provider)
	}
	if outcome == outcomeFinished {
		r.resetStateToIdle(ctx, reason)
	}
}

// connect mirrors #connectOtaProviderFor (OtaSoftwareUpdateRequestorServer.ts:562-574).
func (r *OTASoftwareUpdateRequestor) connect(ctx context.Context, p otadef.ProviderLocation) (OTAProviderSession, error) {
	if r.cfg.Connector == nil {
		return nil, errors.New("core: OTA requestor has no provider connector")
	}
	return r.cfg.Connector.ConnectOTAProvider(ctx, p.FabricIndex, p.ProviderNodeId)
}

// updateDetails is what a provider offers (imageUri to delayedActionTime, OtaSoftwareUpdateRequestorServer.ts:763-770).
type updateDetails struct {
	imageURI              string
	softwareVersion       uint32
	softwareVersionString string
	updateToken           []byte
	userConsentNeeded     bool
	delayedActionTime     uint32
}

// updateAvailableFromProvider mirrors #updateAvailableFromProvider
// (OtaSoftwareUpdateRequestorServer.ts:659-771): QueryImage, and every answer but UpdateAvailable handled
// here. It returns the offered update, or nil with the outcome.
func (r *OTASoftwareUpdateRequestor) updateAvailableFromProvider(ctx context.Context, query provdef.QueryImageRequest, sess OTAProviderSession, loc otadef.ProviderLocation) (*updateDetails, queryOutcome, error) {
	node, err := sess.Invoke(ctx, loc.Endpoint, provdef.ClusterID, provdef.CmdQueryImage, query)
	if err != nil {
		return nil, outcomeFinished, err
	}
	if node == nil {
		return nil, outcomeFinished, errors.New("core: QueryImage answered without a QueryImageResponse")
	}
	resp, err := spec.DecodeStruct[provdef.QueryImageResponse](*node)
	if err != nil {
		return nil, outcomeFinished, err
	}
	var delayed uint32
	if resp.DelayedActionTime != nil {
		delayed = *resp.DelayedActionTime
	}
	answered := pairsignal.Event{
		Kind: pairsignal.OTARequestorQuery, FabricIndex: uint8(loc.FabricIndex), PeerNodeID: uint64(loc.ProviderNodeId),
		HasStatus: true, Status: uint8(resp.Status), Seconds: delayed, HasDelay: resp.DelayedActionTime != nil,
		Version: query.SoftwareVersion, CanConsent: query.RequestorCanConsent != nil && *query.RequestorCanConsent,
	}
	if resp.SoftwareVersion != nil {
		answered.TargetVersion = *resp.SoftwareVersion
	}
	r.signal(answered)

	switch resp.Status {
	case provdef.StatusBusy, provdef.StatusNotAvailable:
		// OtaSoftwareUpdateRequestorServer.ts:678-699: a Busy provider is asked again, up to three times,
		// after its delay floored to the minimum query interval.
		if resp.Status == provdef.StatusBusy {
			r.mu.Lock()
			retries := r.providerRetries
			r.mu.Unlock()
			d := max(time.Duration(delayed)*time.Second, r.cfg.MinimumQueryInterval)
			if retries < otaMaxBusyRetries && r.scheduleUpdateQuery(&d, reasonBusy, &loc) {
				r.updateState(ctx, otadef.UpdateStateDelayedOnQuery, otadef.ChangeReasonDelayByProvider, nil)
				return nil, outcomeDelayed, nil
			}
		}
		r.markActiveOtaProviderNoUpdate(ctx, loc)
		r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
		return nil, outcomeFinished, nil
	case provdef.StatusUpdateAvailable:
	case provdef.StatusDownloadProtocolNotSupported:
		// OtaSoftwareUpdateRequestorServer.ts:700-707: this provider is not asked again.
		r.logger.InfoContext(ctx, "matter.ota.provider_removed_no_protocol", slog.Uint64("provider", uint64(loc.ProviderNodeId)))
		r.signalCause(pairsignal.OTARefusedProtocol, 0, "")
		r.removeOtaProvider(ctx, loc)
		r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
		return nil, outcomeFinished, nil
	}

	return r.offeredUpdate(ctx, resp, delayed, query, loc)
}

// The length of an update token, in bytes (UpdateToken in the generated
// definitions of ApplyUpdateRequest and NotifyUpdateApplied).
const (
	otaMinUpdateToken = 8
	otaMaxUpdateToken = 32
)

// offeredUpdate holds an UpdateAvailable answer to the checks of
// #updateAvailableFromProvider (imageUri to userConsentNeeded, OtaSoftwareUpdateRequestorServer.ts:710-770).
func (r *OTASoftwareUpdateRequestor) offeredUpdate(ctx context.Context, resp provdef.QueryImageResponse, delayed uint32, query provdef.QueryImageRequest, loc otadef.ProviderLocation) (*updateDetails, queryOutcome, error) {
	// OtaSoftwareUpdateRequestorServer.ts:710-720, from imageUri to updateToken: the mandatory fields of an UpdateAvailable answer.
	if resp.ImageUri == nil || resp.SoftwareVersion == nil || resp.SoftwareVersionString == nil || resp.UpdateToken == nil {
		r.logger.InfoContext(ctx, "matter.ota.response_incomplete")
		r.signalCause(pairsignal.OTARefusedIncomplete, 0, "")
		r.markActiveOtaProviderNoUpdate(ctx, loc)
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return nil, outcomeFinished, nil
	}
	// The token goes back to the provider with ApplyUpdateRequest and
	// NotifyUpdateApplied, which take none of another length, and is kept across
	// the restart; one that cannot is refused before the download. Nothing else
	// held it to that: it is a received value ([spec.Received]).
	if l := len(*resp.UpdateToken); l < otaMinUpdateToken || l > otaMaxUpdateToken {
		return nil, outcomeFinished, fmt.Errorf("core: QueryImageResponse with an update token of %d bytes, not %d to %d", l, otaMinUpdateToken, otaMaxUpdateToken)
	}
	uri := *resp.ImageUri
	// OtaSoftwareUpdateRequestorServer.ts:722-735: a BDX URI names the provider itself.
	if strings.HasPrefix(uri, "bdx://") {
		_, source, err := bdx.ParseBdxURI(uri)
		if err != nil {
			return nil, outcomeFinished, err
		}
		if source != loc.ProviderNodeId {
			r.logger.InfoContext(ctx, "matter.ota.uri_node_mismatch", slog.Uint64("uri_node", uint64(source)), slog.Uint64("provider", uint64(loc.ProviderNodeId)))
			r.signalCause(pairsignal.OTARefusedURINode, 0, "")
			r.markActiveOtaProviderNoUpdate(ctx, loc)
			r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
			return nil, outcomeFinished, nil
		}
	}
	// OtaSoftwareUpdateRequestorServer.ts:737-745: only a newer version.
	if *resp.SoftwareVersion <= query.SoftwareVersion {
		r.logger.InfoContext(ctx, "matter.ota.version_not_newer", slog.Uint64("offered", uint64(*resp.SoftwareVersion)), slog.Uint64("current", uint64(query.SoftwareVersion)))
		r.signalCause(pairsignal.OTARefusedVersion, *resp.SoftwareVersion, "")
		r.markActiveOtaProviderNoUpdate(ctx, loc)
		r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
		return nil, outcomeFinished, nil
	}
	consent := resp.UserConsentNeeded != nil && *resp.UserConsentNeeded
	if consent {
		// OtaSoftwareUpdateRequestorServer.ts:747-761.
		if !r.cfg.CanConsent {
			r.logger.InfoContext(ctx, "matter.ota.consent_impossible")
			r.signalCause(pairsignal.OTARefusedNoConsent, *resp.SoftwareVersion, "")
			r.markActiveOtaProviderNoUpdate(ctx, loc)
			r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
			return nil, outcomeFinished, nil
		}
		if r.cfg.NodeInformation().LocalConfigDisabled {
			r.logger.InfoContext(ctx, "matter.ota.consent_local_config_disabled")
			r.signalCause(pairsignal.OTARefusedNoConsent, *resp.SoftwareVersion, "local configuration disabled")
			r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
			return nil, outcomeFinished, nil
		}
	}
	return &updateDetails{
		imageURI: uri, softwareVersion: *resp.SoftwareVersion, softwareVersionString: *resp.SoftwareVersionString,
		updateToken: *resp.UpdateToken, userConsentNeeded: consent, delayedActionTime: delayed,
	}, outcomeFinished, nil
}

// sleep waits d unless ctx ends first (matter.js Time.sleep with the
// cancellable internal.updateDelayPromise, OtaSoftwareUpdateRequestorServer.ts:816-821, OtaSoftwareUpdateRequestorServer.ts:1351).
func (r *OTASoftwareUpdateRequestor) sleep(ctx context.Context, d time.Duration) error {
	done := make(chan struct{})
	t := r.clock.AfterFunc(d, func() { close(done) })
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	}
}

// validateApplyUpdate mirrors #validateApplyUpdate (OtaSoftwareUpdateRequestorServer.ts:776-846):
// ApplyUpdateRequest, then Proceed (after the delay the provider names,
// capped at 24 h), AwaitNextAction (ask again after the delay floored to
// the minimum apply delay, capped at 24 h) or Discontinue.
//
// waited is how long AwaitNextAction held this update already. At 24 h in all
// a further one ends it as a failed request does, and the provider counts as
// asked: the node has one requestor, and matter.js, which asks without an end
// (OtaSoftwareUpdateRequestorServer.ts:810-823, #validateApplyUpdate at 2fc8945be), would let one provider keep every other fabric's
// from being asked (BD-Matter-OTARequestor-NoApplyWithoutProceed).
func (r *OTASoftwareUpdateRequestor) validateApplyUpdate(ctx context.Context, req provdef.ApplyUpdateRequestRequest, sess OTAProviderSession, loc otadef.ProviderLocation, waited time.Duration) bool {
	r.setProgress(ctx, nil)
	v := req.NewVersion
	r.updateState(ctx, otadef.UpdateStateApplying, otadef.ChangeReasonSuccess, &v)

	node, err := sess.Invoke(ctx, loc.Endpoint, provdef.ClusterID, provdef.CmdApplyUpdateRequest, req)
	var resp provdef.ApplyUpdateResponse
	if err == nil {
		if node == nil {
			err = errors.New("core: ApplyUpdateRequest answered without an ApplyUpdateResponse")
		} else {
			resp, err = spec.DecodeStruct[provdef.ApplyUpdateResponse](*node)
		}
	}
	applied := pairsignal.Event{Kind: pairsignal.OTARequestorApply, FabricIndex: uint8(loc.FabricIndex), PeerNodeID: uint64(loc.ProviderNodeId), Version: req.NewVersion}
	if err != nil {
		applied.DebugText = err.Error()
	} else {
		applied.HasStatus, applied.Status, applied.Seconds, applied.HasDelay = true, uint8(resp.Action), resp.DelayedActionTime, true
	}
	r.signal(applied)
	if err != nil {
		// matter.js keeps the file (OtaSoftwareUpdateRequestorServer.ts:795-798 at 2fc8945be) and applies it at
		// the next query; this requestor drops it, so the next query asks
		// and downloads again (BD-Matter-OTARequestor-NoApplyWithoutProceed).
		r.logger.InfoContext(ctx, "matter.ota.apply_request_failed", slog.Any("err", err))
		r.dropDownloadedImage(ctx)
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return false
	}

	switch resp.Action {
	case provdef.ApplyUpdateActionDiscontinue:
		if err := os.Remove(r.downloadPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.logger.WarnContext(ctx, "matter.ota.file_delete_failed", slog.Any("err", err))
		}
		r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
		return false
	case provdef.ApplyUpdateActionAwaitNextAction:
		if waited >= otaMaxDelay {
			r.logger.InfoContext(ctx, "matter.ota.apply_never_released", slog.Duration("after", waited))
			r.dropDownloadedImage(ctx)
			r.markActiveOtaProviderNoUpdate(ctx, loc)
			r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
			return false
		}
		r.updateState(ctx, otadef.UpdateStateDelayedOnApply, otadef.ChangeReasonDelayByProvider, nil)
		d := min(max(time.Duration(resp.DelayedActionTime)*time.Second, r.cfg.MinimumApplyDelay), otaMaxDelay)
		if r.sleep(ctx, d) != nil {
			return false
		}
		return r.validateApplyUpdate(ctx, req, sess, loc, waited+d)
	case provdef.ApplyUpdateActionProceed:
	default:
		r.logger.InfoContext(ctx, "matter.ota.apply_action_unknown", slog.Int("action", int(resp.Action)))
		r.dropDownloadedImage(ctx)
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return false
	}
	if resp.DelayedActionTime > 0 {
		r.updateState(ctx, otadef.UpdateStateDelayedOnApply, otadef.ChangeReasonDelayByProvider, nil)
		if r.sleep(ctx, min(time.Duration(resp.DelayedActionTime)*time.Second, otaMaxDelay)) != nil {
			return false
		}
	}
	return true
}

// queryOtaProvider mirrors #queryOtaProvider (OtaSoftwareUpdateRequestorServer.ts:851-966).
func (r *OTASoftwareUpdateRequestor) queryOtaProvider(ctx context.Context, sess OTAProviderSession, loc otadef.ProviderLocation) (queryOutcome, error) {
	info := r.cfg.NodeInformation()
	hw, location := info.HardwareVersion, info.Location
	query := provdef.QueryImageRequest{
		VendorId:           info.VendorID,
		ProductId:          info.ProductID,
		SoftwareVersion:    info.SoftwareVersion,
		ProtocolsSupported: slices.Clone(r.cfg.TransferProtocols), // OtaSoftwareUpdateRequestorServer.ts:861
		HardwareVersion:    &hw,
		Location:           &location,
	}
	if r.cfg.CanConsent && !info.LocalConfigDisabled {
		yes := true
		query.RequestorCanConsent = &yes // OtaSoftwareUpdateRequestorServer.ts:864
	}
	details, outcome, err := r.updateAvailableFromProvider(ctx, query, sess, loc)
	if err != nil || details == nil {
		return outcome, err
	}

	now := r.clock.Now()
	if details.userConsentNeeded {
		// OtaSoftwareUpdateRequestorServer.ts:889-908.
		r.updateState(ctx, otadef.UpdateStateDelayedOnUserConsent, otadef.ChangeReasonSuccess, nil)
		ok, err := r.requestUserConsent(ctx, details.softwareVersion, details.softwareVersionString)
		if err != nil {
			r.logger.WarnContext(ctx, "matter.ota.consent_failed", slog.Any("err", err))
			r.markActiveOtaProviderNoUpdate(ctx, loc)
			r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
			return outcomeFinished, nil
		}
		if !ok {
			r.markActiveOtaProviderNoUpdate(ctx, loc)
			r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
			return outcomeFinished, nil
		}
	}

	// OtaSoftwareUpdateRequestorServer.ts:911-927: what is left of the provider's delay after the consent.
	if details.delayedActionTime > 0 {
		left := time.Duration(details.delayedActionTime)*time.Second - r.clock.Now().Sub(now)
		if left > 0 {
			r.updateState(ctx, otadef.UpdateStateDelayedOnQuery, otadef.ChangeReasonDelayByProvider, nil)
			if err := r.sleep(ctx, min(left, otaMaxDelay)); err != nil {
				return outcomeFinished, err
			}
		}
	}

	// OtaSoftwareUpdateRequestorServer.ts:929-947: download.
	file, err := r.handleDownload(ctx, sess, details.imageURI, details.softwareVersion)
	var rejected *otaFetchRejected
	if errors.As(err, &rejected) {
		// fetch rejects with a TypeError, no MatterError: MatterError.accept
		// rethrows it (OtaSoftwareUpdateRequestorServer.ts:934) to #queryForUpdate's handler (OtaSoftwareUpdateRequestorServer.ts:641-646), which
		// treats the provider as having no update.
		return outcomeFinished, err
	}
	if err != nil {
		r.logger.InfoContext(ctx, "matter.ota.download_failed", slog.Any("err", err))
		var de *otaDownloadError
		if errors.As(err, &de) {
			r.emitDownloadErrorEvent(ctx, details.softwareVersion, de.bytesTransferred, de.code)
		}
		reason := otadef.ChangeReasonFailure
		if de != nil && de.timedOut {
			// BD-Spec-OTARequestor-BDXIdleTimeOut: a transfer the
			// provider stopped answering ends in TimeOut, not Failure; so
			// does one that took otaMaxDownloadTime.
			reason = otadef.ChangeReasonTimeOut
		}
		if errors.Is(err, errOtaDownloadOverdue) {
			// The provider had its day: the next query asks another one.
			r.markActiveOtaProviderNoUpdate(ctx, loc)
		}
		r.resetStateToIdle(ctx, reason)
		if err := os.Remove(r.downloadPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.logger.WarnContext(ctx, "matter.ota.partial_delete_failed", slog.Any("err", err))
		}
		return outcomeFinished, nil
	}

	// OtaSoftwareUpdateRequestorServer.ts:949-962.
	if !r.validateApplyUpdate(ctx, provdef.ApplyUpdateRequestRequest{UpdateToken: details.updateToken, NewVersion: details.softwareVersion}, sess, loc, 0) {
		return outcomeFinished, nil
	}
	l := loc
	if !r.prepareApplyUpdate(ctx, details.softwareVersion, file, &l, details.updateToken) {
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return outcomeFinished, nil
	}
	return outcomeApplyPrepared, nil
}

func (r *OTASoftwareUpdateRequestor) requestUserConsent(ctx context.Context, version uint32, versionString string) (bool, error) {
	if r.cfg.Applier == nil {
		// OtaSoftwareUpdateRequestorServer.ts:1345-1347, the unimplemented default.
		return false, errors.New("core: CanConsent is set and no applier is there to ask the user, the update is declined")
	}
	r.signalCause(pairsignal.OTAConsentAsked, version, "")
	ok, err := r.cfg.Applier.RequestUserConsent(ctx, version, versionString)
	if err == nil && !ok {
		r.signalCause(pairsignal.OTAConsentDenied, version, "")
	}
	return ok, err
}

// otaDownloadError is OtaDownloadError (OtaSoftwareUpdateRequestorServer.ts:99-109 at 2fc8945be): a platform
// code — nil when the failure has none, which the DownloadError event
// reports as null — and how far the download came.
type otaDownloadError struct {
	code             *int64
	msg              string
	bytesTransferred uint64
	cause            error
	// timedOut: the provider stopped answering and the BDX idle window
	// ran out before the attempts did (BD-Spec-OTARequestor-BDXIdleTimeOut),
	// or the download took otaMaxDownloadTime.
	timedOut bool
}

func (e *otaDownloadError) Error() string {
	if e.code == nil {
		return "OTA Download Error: " + e.msg
	}
	return fmt.Sprintf("OTA Download Error %d: %s", *e.code, e.msg)
}

func (e *otaDownloadError) Unwrap() error { return e.cause }

// otaCode is a platform code of an otaDownloadError.
func otaCode(v int64) *int64 { return &v }

// handleDownload mirrors matter.js #handleDownload
// (OtaSoftwareUpdateRequestorServer.ts:1116-1159 at 2fc8945be): a bdx:// or
// https:// URI whose protocol the requestor announces moves to
// Downloading and is fetched, within [otaMaxDownloadTime]; any other URI — http:// among them — is
// refused (:1150); the file is then validated against the offered version
// (:1153) and progress set to 100. The URI is the provider's as sent, of any
// length: nothing holds it to the model's 256.
func (r *OTASoftwareUpdateRequestor) handleDownload(ctx context.Context, sess OTAProviderSession, uri string, version uint32) (string, error) {
	v := version
	switch {
	case strings.HasPrefix(uri, "bdx://"):
		if !slices.Contains(r.cfg.TransferProtocols, provdef.DownloadProtocolBdxSynchronous) {
			return "", errors.New("core: BDX Synchronous not supported") // OtaSoftwareUpdateRequestorServer.ts:1122-1127
		}
		r.updateState(ctx, otadef.UpdateStateDownloading, otadef.ChangeReasonSuccess, &v)
		fd, _, err := bdx.ParseBdxURI(uri)
		if err != nil {
			return "", err
		}
		if err := r.withinDownloadTime(ctx, func(ctx context.Context) error { return r.handleBdxDownload(ctx, sess, fd) }); err != nil {
			return "", err
		}
	case strings.HasPrefix(uri, "https://"):
		if !slices.Contains(r.cfg.TransferProtocols, provdef.DownloadProtocolHttps) {
			return "", errors.New("core: HTTPS not supported") // OtaSoftwareUpdateRequestorServer.ts:1139-1140
		}
		r.updateState(ctx, otadef.UpdateStateDownloading, otadef.ChangeReasonSuccess, &v)
		if err := r.withinDownloadTime(ctx, func(ctx context.Context) error { return r.handleHTTPSDownload(ctx, uri) }); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("core: unsupported download URI: %s", uri)
	}
	if _, err := r.validateUpdateFile(&version); err != nil {
		return "", err
	}
	full := uint8(100)
	r.setProgress(ctx, &full)
	return r.downloadPath(), nil
}

// errOtaDownloadOverdue is a download that took [otaMaxDownloadTime].
var errOtaDownloadOverdue = errors.New("core: the OTA download did not end in time")

// withinDownloadTime runs download, all its attempts, for at most
// [otaMaxDownloadTime] on the requestor's clock. A download the time ended is an
// otaDownloadError that timed out, with what the download received.
func (r *OTASoftwareUpdateRequestor) withinDownloadTime(ctx context.Context, download func(context.Context) error) error {
	bounded, cancel := clock.WithTimeoutCause(ctx, r.clock, otaMaxDownloadTime, errOtaDownloadOverdue)
	defer cancel()
	err := download(bounded)
	if err == nil || !errors.Is(context.Cause(bounded), errOtaDownloadOverdue) {
		return err
	}
	overdue := &otaDownloadError{msg: errOtaDownloadOverdue.Error(), cause: errOtaDownloadOverdue, timedOut: true}
	var de *otaDownloadError
	if errors.As(err, &de) {
		overdue.code, overdue.bytesTransferred = de.code, de.bytesTransferred
	}
	return overdue
}

// The bounds of an HTTPS download that matter.js's fetch does not set
// (BD-Matter-OTARequestor-HTTPS); each fails the download.
var (
	errOtaHTTPSStalled        = errors.New("core: OTA HTTPS download stalled")
	errOtaHTTPSTooLarge       = errors.New("core: OTA HTTPS download exceeds the size cap")
	errOtaHTTPSRedirectScheme = errors.New("core: OTA HTTPS download redirected to a target other than https://")
)

// otaDefaultHTTPClient is the client of a requestor without
// [OTARequestorConfig].HTTPClient: guarded ([destguard.Default]), which connects
// to public addresses only, and a redirect followed to an https:// target only —
// fetch follows any (BD-Matter-OTARequestor-HTTPS), to any address.
func otaDefaultHTTPClient(guarded *http.Client) *http.Client {
	c := *guarded
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errOtaHTTPSRedirectScheme
		}
		return guarded.CheckRedirect(req, via)
	}
	return &c
}

// otaFetchRejected is a GET that got no response: matter.js's fetch
// rejects (OtaSoftwareUpdateRequestorServer.ts:1033) with an error that is no OtaDownloadError.
type otaFetchRejected struct{ cause error }

func (e *otaFetchRejected) Error() string { return "core: OTA HTTPS download: " + e.cause.Error() }
func (e *otaFetchRejected) Unwrap() error { return e.cause }

// otaIdleTimer fires when it is not re-armed within d. One goroutine, the
// download's, arms and halts it.
type otaIdleTimer struct {
	clock clock.Clock
	d     time.Duration
	fire  func()
	timer clock.Timer
}

func (t *otaIdleTimer) arm() {
	t.halt()
	t.timer = t.clock.AfterFunc(t.d, t.fire)
}

func (t *otaIdleTimer) halt() {
	if t.timer != nil {
		t.timer.Stop()
	}
}

// handleHTTPSDownload mirrors matter.js #handleHttpsDownload
// (OtaSoftwareUpdateRequestorServer.ts:1032-1106 at 2fc8945be): a GET of the
// URI; a status outside 2xx is an OtaDownloadError carrying it
// (:1034-1036); the body streams into the download location with progress
// from Content-Length (:1037-1092); a failure while streaming is an
// OtaDownloadError with the status and the bytes received (:1093-1105).
// The GET runs on the [OTAHTTPClient]. As matter.js (:1043-1050,
// :1069-1076 at 2fc8945be), a Content-Length above MaxDownloadSize ends the
// download before the body is read, and a body that passes it ends the
// download at the read that would pass it, which is not written; both are
// an otaDownloadError without a code. Beyond fetch, the download ends when
// it receives nothing for HTTPSIdleTimeout on the requestor's clock, and
// when the module's client refuses a redirect to a target other than
// https://: each is an otaDownloadError whose code is the status of the
// last response — the redirect's for a refused redirect — or none before a
// response, as the BDX path reports a failure without a BDX status.
func (r *OTASoftwareUpdateRequestor) handleHTTPSDownload(ctx context.Context, uri string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := &otaIdleTimer{clock: r.clock, d: r.cfg.HTTPSIdleTimeout, fire: func() { cancel(errOtaHTTPSStalled) }}
	idle.arm()
	defer idle.halt()
	stalled := func() bool { return errors.Is(context.Cause(ctx), errOtaHTTPSStalled) }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, http.NoBody)
	if err != nil {
		return &otaFetchRejected{cause: err}
	}
	res, err := r.cfg.HTTPClient.Do(req)
	if err != nil {
		var code *int64
		switch {
		case errors.Is(err, errOtaHTTPSRedirectScheme):
			if res != nil { // net/http returns the redirect, its body closed
				code = otaCode(int64(res.StatusCode))
			}
			return &otaDownloadError{code: code, msg: err.Error(), cause: errOtaHTTPSRedirectScheme}
		case stalled():
			return &otaDownloadError{code: code, msg: errOtaHTTPSStalled.Error(), cause: errOtaHTTPSStalled}
		}
		return &otaFetchRejected{cause: err}
	}
	defer func() { _ = res.Body.Close() }()
	idle.arm()
	status := int64(res.StatusCode)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		text := strings.TrimSpace(strings.TrimPrefix(res.Status, strconv.Itoa(res.StatusCode)))
		return &otaDownloadError{code: otaCode(status), msg: "HTTP Download error: " + text}
	}
	// OtaSoftwareUpdateRequestorServer.ts:1039-1042: a missing or non-positive Content-Length is no size.
	var total *uint64
	if res.ContentLength > 0 {
		t := uint64(res.ContentLength)
		total = &t
	}
	limit := uint64(r.cfg.MaxDownloadSize) //nolint:gosec // positive, defaulted in the constructor
	if total != nil && *total > limit {
		// OtaSoftwareUpdateRequestorServer.ts:1043-1050 at 2fc8945be: refused before the body is read and
		// before the progress is set; no file is made.
		return &otaDownloadError{msg: fmt.Sprintf("HTTP download of %dbytes exceeds maxDownloadSize of %dbytes", *total, limit), cause: errOtaHTTPSTooLarge}
	}
	zero := uint8(0)
	r.setProgress(ctx, &zero) // OtaSoftwareUpdateRequestorServer.ts:1052 at 2fc8945be
	w := &otaHTTPSWriter{
		sink: bdx.NewFileSink(r.downloadPath()), limit: limit,
		total: total, progress: func(n uint64, total *uint64) { r.updateProgress(ctx, n, total) }, idle: idle,
	}
	_, err = io.Copy(w, res.Body)
	if err != nil && stalled() {
		err = errOtaHTTPSStalled
	}
	if cerr := w.sink.Close(err); err == nil {
		err = cerr
	}
	if errors.Is(err, errOtaHTTPSTooLarge) {
		return &otaDownloadError{msg: fmt.Sprintf("HTTP download exceeds maxDownloadSize of %dbytes", limit), bytesTransferred: w.n, cause: err}
	}
	if err != nil {
		return &otaDownloadError{code: otaCode(status), msg: err.Error(), bytesTransferred: w.n, cause: err}
	}
	r.logger.InfoContext(ctx, "matter.ota.https_download_finished", slog.Uint64("bytes", w.n))
	return nil
}

// otaHTTPSWriter writes an HTTPS download into its sink, counting the bytes
// for #updateProgress and re-arming the idle timer; a read that would pass
// the size cap is refused whole, none of it written (OtaSoftwareUpdateRequestorServer.ts:1069-1076 at
// 2fc8945be).
type otaHTTPSWriter struct {
	sink     *bdx.FileSink
	n, limit uint64
	total    *uint64
	progress func(uint64, *uint64)
	idle     *otaIdleTimer
}

func (w *otaHTTPSWriter) Write(p []byte) (int, error) {
	if uint64(len(p)) > w.limit-w.n {
		return 0, errOtaHTTPSTooLarge
	}
	w.idle.arm()
	n, err := w.sink.Write(p)
	w.n += uint64(n) //nolint:gosec // a write count is not negative
	w.progress(w.n, w.total)
	return n, err
}

// handleBdxDownload mirrors #handleBdxDownload (OtaSoftwareUpdateRequestorServer.ts:968-1029 at 2fc8945be):
// up to three attempts of a receiver-driven transfer into the download
// location, in 8192-byte blocks over TCP and 1024-byte blocks otherwise
// ([bdxMaxBlockSize]), bounded by MaxDownloadSize (OtaSoftwareUpdateRequestorServer.ts:982-991). An image
// larger than MaxDownloadSize — this node's own BDX LengthTooLarge, which
// it reports to the provider — would fail each attempt alike and
// ends them at once (OtaSoftwareUpdateRequestorServer.ts:1007-1010); a provider's status, LengthTooLarge too,
// is retried at once. The last failure becomes an otaDownloadError with
// this node's BDX status code, the provider's protocol status, or no code
// for any other error, and with the bytes the attempt transferred
// (OtaDownloadError, OtaSoftwareUpdateRequestorServer.ts:1011-1026).
//
// One departure, BD-Spec-OTARequestor-BDXIdleTimeOut (Core §11.20.3.5,
// an idle BDX transfer is given at least five minutes; ADR 0037): matter.js
// gives up after the third attempt whatever ended it (OtaSoftwareUpdateRequestorServer.ts:1007-1027), so a
// provider that stops answering costs the transfer in the time three
// unacknowledged messages take. Here the idle window
// ([bdx.TransferIdleTimeout]) opens at the first attempt that ends with the
// provider silent — no BDX status from either side, no local storage
// failure, the context still live — after the last block received, and a
// block or a provider status received later closes it again. Inside it the next attempt waits
// for its share of the window: the second half the window after it
// opened, the third the whole window. A silent last attempt waits out what
// is left of the window and then gives up with the idle time-out, reported
// as TimeOut; its DownloadError counts the bytes of the attempt that last
// received a block. The window is measured on the clock's monotonic
// reading, and no wait is longer than the window.
func (r *OTASoftwareUpdateRequestor) handleBdxDownload(ctx context.Context, sess OTAProviderSession, fd bdx.FileDesignator) error {
	// heard is the monotonic reading of the last block received; silentSince
	// that of the silent failure that opened the window, -1 while it is closed.
	var heard atomic.Int64
	heard.Store(int64(r.clock.Monotonic()))
	silentSince := int64(-1)
	var heardBytes uint64 // the bytes of the attempt that last received a block
	// waitUntil sleeps until the window's offset d, at most the window.
	waitUntil := func(d time.Duration) error {
		wait := min(time.Duration(silentSince)+d-r.clock.Monotonic(), bdx.TransferIdleTimeout)
		if wait <= 0 {
			return nil
		}
		return r.sleep(ctx, wait)
	}
	for attempt := 1; ; attempt++ {
		zero := uint8(0)
		r.setProgress(ctx, &zero)
		transferred, err := r.bdxAttempt(ctx, sess, fd, func() { heard.Store(int64(r.clock.Monotonic())) })
		if err == nil {
			r.signal(pairsignal.Event{Kind: pairsignal.OTADownload, Count: attempt, Cause: pairsignal.OTADownloadFinished})
			return nil
		}
		if transferred > 0 {
			heardBytes = transferred
		}
		r.logger.InfoContext(ctx, "matter.ota.bdx_attempt_failed", slog.Int("attempt", attempt), slog.Any("err", err))
		r.signalDownload(attempt, err)
		own, isOwn := bdx.AsError(err)
		exceedsMaxDownloadSize := isOwn && own.Code == bdx.StatusLengthTooLarge
		silent := ctx.Err() == nil && otaProviderSilent(err)
		var spoke *bdx.StatusResponseError
		if errors.As(err, &spoke) {
			// The provider answered with a status: it is not silent, so a
			// later silence opens a window of its own.
			silentSince = -1
		}
		if silent && (silentSince < 0 || heard.Load() > silentSince) {
			silentSince = int64(r.clock.Monotonic())
		}
		failed := func(timedOut bool) error {
			var code *int64
			var sre *bdx.StatusResponseError
			switch {
			case isOwn:
				code = otaCode(int64(own.Code))
			case errors.As(err, &sre):
				code = otaCode(int64(sre.ProtocolStatus))
			}
			bytes := transferred
			if timedOut && heardBytes > 0 {
				bytes = heardBytes
			}
			return &otaDownloadError{code: code, msg: fmt.Sprintf("the BDX download of the image failed, attempt %d the last: %v", attempt, err), bytesTransferred: bytes, cause: err, timedOut: timedOut}
		}
		if silent {
			// Attempt n+1 starts n/(attempts-1) of the window after it
			// opened; the last waits out the window, then gives up.
			share := bdx.TransferIdleTimeout * time.Duration(min(attempt, otaBdxDownloadAttempts-1)) / (otaBdxDownloadAttempts - 1)
			if waitUntil(share) != nil {
				return failed(false)
			}
			if attempt < otaBdxDownloadAttempts {
				continue
			}
			return failed(true)
		}
		if attempt >= otaBdxDownloadAttempts || ctx.Err() != nil || exceedsMaxDownloadSize {
			return failed(false)
		}
	}
}

// otaProviderSilent reports whether a failed BDX attempt ended because the
// provider did not answer: neither side's BDX status (the provider spoke;
// this node refused), nor this node's storage failing, but the transport or
// the wait for the provider's next message.
func otaProviderSilent(err error) bool {
	if _, own := bdx.AsError(err); own {
		return false
	}
	var sre *bdx.StatusResponseError
	var pe *fs.PathError
	return !errors.As(err, &sre) && !errors.As(err, &pe)
}

// bdxAttempt is one attempt of handleBdxDownload; it returns the bytes the
// transfer moved, also when it failed (BdxSession.transferredBytes).
// heard runs on every block the provider sends.
func (r *OTASoftwareUpdateRequestor) bdxAttempt(ctx context.Context, sess OTAProviderSession, fd bdx.FileDesignator, heard func()) (uint64, error) {
	ex, err := sess.OpenExchange(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = ex.Close() }()
	res, err := bdx.Receive(ctx, bdx.NewMessenger(ex, r.clock, 0), bdx.ReceiveOptions{
		TransferFileDesignator: fd,
		Sink:                   bdx.NewFileSink(r.downloadPath()),
		PreferredDriverModes:   []bdx.DriverMode{bdx.ReceiverDrive},
		MaxBlockSize:           bdxMaxBlockSize(ex),
		MaxTransferSize:        uint64(r.cfg.MaxDownloadSize), //nolint:gosec // positive, defaulted in the constructor
		Progress: func(pctx context.Context, n uint64, total *uint64) {
			heard()
			r.updateProgress(pctx, n, total)
		},
	})
	return res.Transferred, err
}

// bdxMaxBlockSize is the block size the requestor asks for on ex:
// OTA_BDX_MAX_BLOCK_SIZE_TCP when the exchange's channel is TCP,
// OTA_BDX_MAX_BLOCK_SIZE_NON_TCP otherwise (OtaSoftwareUpdateRequestorServer.ts:986-989). The transfer still
// caps it at what one message of the exchange carries (bdx).
func bdxMaxBlockSize(ex bdx.Exchange) uint16 {
	if re, ok := ex.(reliableExchange); ok && re.Reliable() {
		return otaBdxMaxBlockSizeTCP
	}
	return otaBdxMaxBlockSizeNonTCP
}

// updateProgress mirrors #updateProgress (OtaSoftwareUpdateRequestorServer.ts:1108-1114): 0-99 % while
// downloading.
func (r *OTASoftwareUpdateRequestor) updateProgress(ctx context.Context, downloaded uint64, total *uint64) {
	var p uint8
	if total != nil && *total > 0 {
		p = uint8(downloaded * 99 / *total) //nolint:gosec // at most 99
	} else {
		// OtaSoftwareUpdateRequestorServer.ts:1112, an approximation without a known size.
		p = uint8(99 * (1 - math.Exp(-float64(downloaded)/1_000_000)))
	}
	r.setProgress(ctx, &p)
}

func (r *OTASoftwareUpdateRequestor) setProgress(ctx context.Context, p *uint8) {
	st := r.changes.Lock(&r.mu)
	defer st.Unlock()
	r.storeLocked(ctx, st, contract.OriginUnknown, otadef.AttrUpdateStateProgress, func() {
		r.progress = nil
		if p != nil {
			v := *p
			r.progress = &v
		}
	})
}

// validateUpdateFile mirrors validateUpdateFile (OtaSoftwareUpdateRequestorServer.ts:1168-1202): the file's
// header parses, its payload has the size and the digest the header states, and
// its version is the offered one — or, without one, newer than the running
// version. matter.js computes the whole file's checksum in this pass and leaves
// the payload digest (BD-Matter-OTARequestor-OnSpecInstance).
func (r *OTASoftwareUpdateRequestor) validateUpdateFile(newSoftwareVersion *uint32) (otaimage.Header, error) {
	f, err := os.Open(r.downloadPath())
	if err != nil {
		return otaimage.Header{}, &otaDownloadError{code: otaCode(int64(otadef.UpdateStateUnknown)), msg: "Downloaded OTA file is invalid: " + err.Error(), cause: err}
	}
	defer func() { _ = f.Close() }()
	var size uint64
	if fi, err := f.Stat(); err == nil {
		size = uint64(fi.Size()) //nolint:gosec // a file size is not negative
	}
	header, err := otaimage.ValidateFile(f, otaimage.FileOptions{SkipFullChecksum: true})
	if err == nil {
		switch {
		case newSoftwareVersion == nil:
			if current := r.cfg.NodeInformation().SoftwareVersion; header.SoftwareVersion <= current {
				err = fmt.Errorf("%w: the image has software version %d, the node runs %d", otaimage.ErrInvalid, header.SoftwareVersion, current)
			}
		case header.SoftwareVersion != *newSoftwareVersion:
			err = fmt.Errorf("%w: the image has software version %d, offered was %d", otaimage.ErrInvalid, header.SoftwareVersion, *newSoftwareVersion)
		}
	}
	if err != nil {
		r.signalCause(pairsignal.OTAImageInvalid, 0, err.Error())
		return otaimage.Header{}, &otaDownloadError{code: otaCode(int64(otadef.UpdateStateUnknown)), msg: "Downloaded OTA file is invalid: " + err.Error(), bytesTransferred: size, cause: err}
	}
	return header, nil
}

// updateState mirrors #updateState (OtaSoftwareUpdateRequestorServer.ts:1208-1248): a change emits
// StateTransition; TargetSoftwareVersion is carried only into Downloading,
// Applying and RollingBack; Idle schedules the next query.
func (r *OTASoftwareUpdateRequestor) updateState(ctx context.Context, newState otadef.UpdateStateEnum, reason otadef.ChangeReasonEnum, target *uint32) {
	carries := newState == otadef.UpdateStateDownloading || newState == otadef.UpdateStateApplying || newState == otadef.UpdateStateRollingBack
	if !carries {
		target = nil
	} else if target == nil {
		panic(fmt.Sprintf("core: OTA requestor: state %d without its target software version", newState))
	}
	told := r.changes.Lock(&r.mu)
	previous := r.state
	transition := newState != previous
	if transition {
		ev := otadef.StateTransitionEvent{PreviousState: previous, NewState: newState, Reason: reason, TargetSoftwareVersion: spec.Nullable[uint32]{Null: true}}
		if target != nil {
			ev.TargetSoftwareVersion = spec.Nullable[uint32]{Value: *target}
		}
		told.Then(func() { r.emit(ctx, otadef.EventStateTransition, ev) })
		r.storeLocked(ctx, told, contract.OriginUnknown, otadef.AttrUpdateState, func() { r.state = newState })
	}
	told.Unlock()
	if transition {
		st := pairsignal.Event{Kind: pairsignal.OTAState, From: uint8(previous), To: uint8(newState), Cause: changeReasonName(reason)}
		if target != nil {
			st.TargetVersion = *target
		}
		r.signal(st)
	}
	if newState == otadef.UpdateStateIdle || newState == otadef.UpdateStateUnknown {
		r.scheduleUpdateQuery(nil, reasonNewQuery, nil)
		r.setProgress(ctx, nil)
	} else {
		r.mu.Lock()
		reset := r.progress != nil
		r.mu.Unlock()
		if reset {
			zero := uint8(0)
			r.setProgress(ctx, &zero)
		}
	}
}

func (r *OTASoftwareUpdateRequestor) resetStateToIdle(ctx context.Context, reason otadef.ChangeReasonEnum) {
	r.updateState(ctx, otadef.UpdateStateIdle, reason, nil)
}

// emitDownloadErrorEvent mirrors #emitDownloadErrorEvent (OtaSoftwareUpdateRequestorServer.ts:1266-1276).
func (r *OTASoftwareUpdateRequestor) emitDownloadErrorEvent(ctx context.Context, version uint32, bytes uint64, platformCode *int64) {
	r.mu.Lock()
	progress := spec.Nullable[uint8]{Null: true}
	if r.progress != nil {
		progress = spec.Nullable[uint8]{Value: *r.progress}
	}
	r.mu.Unlock()
	r.emit(ctx, otadef.EventDownloadError, otadef.DownloadErrorEvent{
		SoftwareVersion: version, BytesDownloaded: bytes, ProgressPercent: progress,
		PlatformCode: otaNullableCode(platformCode),
	})
	var code *int64
	if platformCode != nil {
		c := *platformCode
		code = &c
	}
	r.signal(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: pairsignal.OTADownloadError, Version: version, Bytes: bytes, PlatformCode: code})
}

// otaNullableCode is a platform code as the event carries it: null for
// none (`platformCode ?? null`, OtaSoftwareUpdateRequestorServer.ts:1266-1276 at 2fc8945be).
func otaNullableCode(c *int64) spec.Nullable[int64] {
	if c == nil {
		return spec.Nullable[int64]{Null: true}
	}
	return spec.Nullable[int64]{Value: *c}
}

// signalCause hands the ota recorder what the requestor did with an
// answer, or an event of its own (the pairsignal.OTARequestorEvent
// causes).
func (r *OTASoftwareUpdateRequestor) signalCause(cause string, version uint32, text string) {
	r.signal(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: cause, Version: version, DebugText: text})
}

// signalDownload hands the ota recorder a failed download attempt: the
// BDX status the provider sent or this node sent, the bytes the session
// counted, an idle timeout, or a write that failed — this node's storage.
func (r *OTASoftwareUpdateRequestor) signalDownload(attempt int, err error) {
	e := pairsignal.Event{Kind: pairsignal.OTADownload, Count: attempt, Cause: pairsignal.OTADownloadFailed, DebugText: err.Error()}
	var sre *bdx.StatusResponseError
	var pe *fs.PathError
	switch {
	case errors.As(err, &sre):
		e.HasStatus, e.Code, e.General = true, uint16(sre.ProtocolStatus), uint16(sre.GeneralStatus)
	case errors.Is(err, bdx.ErrPeerMessageMissing) || errors.Is(err, context.DeadlineExceeded):
		e.Cause = pairsignal.OTADownloadTimeout
	case errors.As(err, &pe):
		r.signalCause(pairsignal.OTAStorageFailed, 0, err.Error())
	}
	if be, ok := bdx.AsError(err); ok {
		e.Bytes, e.Length = be.BytesTransferred, be.TotalBytesLength
		if !e.HasStatus {
			e.Extended, e.Code = true, uint16(be.Code)
		}
	}
	r.signal(e)
}

// changeReasonName is a ChangeReasonEnum's name, as the ota report spells
// it.
func changeReasonName(r otadef.ChangeReasonEnum) string {
	switch r {
	case otadef.ChangeReasonSuccess:
		return "success"
	case otadef.ChangeReasonFailure:
		return "failure"
	case otadef.ChangeReasonTimeOut:
		return "time-out"
	case otadef.ChangeReasonDelayByProvider:
		return "delay-by-provider"
	case otadef.ChangeReasonUnknown:
		return "unknown"
	}
	return "unknown"
}

// dropDownloadedImage deletes the downloaded image, if there is one: an
// image the provider has not released with Proceed is never applied
// (BD-Matter-OTARequestor-NoApplyWithoutProceed).
func (r *OTASoftwareUpdateRequestor) dropDownloadedImage(ctx context.Context) {
	err := os.Remove(r.downloadPath())
	switch {
	case err == nil:
		r.logger.InfoContext(ctx, "matter.ota.file_dropped")
	case !errors.Is(err, os.ErrNotExist):
		r.logger.WarnContext(ctx, "matter.ota.file_delete_failed", slog.Any("err", err))
	}
}

// prepareApplyUpdate records the update and has it applied once the query ended;
// the state is Applying from here. It reports false, and nothing is applied, when the
// provider's fabric was dropped meanwhile or the record could not be stored: without
// it nobody would learn after the restart whether the update runs. matter.js records
// and changes the state in the query's transaction, which a refused store rolls back
// with the apply (OtaSoftwareUpdateRequestorServer.ts:1284-1315 at 2fc8945be).
func (r *OTASoftwareUpdateRequestor) prepareApplyUpdate(ctx context.Context, version uint32, file string, loc *otadef.ProviderLocation, token []byte) bool {
	r.mu.Lock()
	if r.queryFabricGone && loc != nil && loc.FabricIndex == r.queryFabric {
		r.mu.Unlock()
		r.logger.InfoContext(ctx, "matter.ota.apply_fabric_removed", slog.Uint64("version", uint64(version)))
		return false
	}
	r.inProgress = &updateInProgress{NewSoftwareVersion: version, Location: loc, UpdateToken: slices.Clone(token)}
	r.mu.Unlock()
	if err := r.persistOwing(ctx, 0, false); err != nil {
		r.mu.Lock()
		r.inProgress = nil
		r.mu.Unlock()
		return false
	}
	r.mu.Lock()
	r.pendingApply = &pendingApply{version: version, file: file, hasProvider: loc != nil}
	r.mu.Unlock()
	v := version
	r.updateState(ctx, otadef.UpdateStateApplying, otadef.ChangeReasonSuccess, &v)
	return true
}

// applyPreparedUpdate mirrors #applyPreparedUpdate (OtaSoftwareUpdateRequestorServer.ts:1306-1329).
//
// The update of a provider whose fabric was dropped since it released it is not
// applied: from here on the host has it.
func (r *OTASoftwareUpdateRequestor) applyPreparedUpdate(ctx context.Context, p pendingApply) {
	version, file := p.version, p.file
	r.mu.Lock()
	prepared := r.state == otadef.UpdateStateApplying && r.inProgress != nil && r.inProgress.NewSoftwareVersion == version
	dropped := prepared && p.hasProvider && r.inProgress.Location == nil
	if dropped {
		r.inProgress = nil
	}
	r.mu.Unlock()
	if dropped {
		r.logger.InfoContext(ctx, "matter.ota.apply_fabric_removed", slog.Uint64("version", uint64(version)))
		r.persist(ctx)
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return
	}
	if !prepared {
		r.logger.InfoContext(ctx, "matter.ota.apply_not_prepared", slog.Uint64("version", uint64(version)))
		r.scheduleUpdateQuery(nil, reasonNewQuery, nil)
		return
	}
	var err error
	if r.cfg.Applier == nil {
		err = errors.New("core: no applier is configured, the update is not applied")
	} else {
		err = errors.New("core: the applier panicked")
		observe.Contain(r.logger, "matter.ota.panic", "apply", func() { err = r.cfg.Applier.ApplyUpdate(ctx, version, file) })
	}
	if err != nil {
		r.logger.ErrorContext(ctx, "matter.ota.apply_failed", slog.Uint64("version", uint64(version)), slog.Any("err", err))
		r.mu.Lock()
		r.inProgress = nil
		r.mu.Unlock()
		r.persist(ctx)
		r.resetStateToIdle(ctx, otadef.ChangeReasonFailure)
		return
	}
	r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
}

// handlePreviousUpdateOnStart mirrors #handlePreviousUpdateOnStart
// (OtaSoftwareUpdateRequestorServer.ts:264-322): running the new version is VersionApplied and Applying → Idle
// (Success), then NotifyUpdateApplied to the provider that offered it; a
// node still on another version reports Applying → Idle (Failure) and asks
// that provider again 2-12 minutes later, like a Busy one.
func (r *OTASoftwareUpdateRequestor) handlePreviousUpdateOnStart(ctx context.Context, d updateInProgress) {
	info := r.cfg.NodeInformation()
	if d.NewSoftwareVersion != info.SoftwareVersion {
		r.logger.WarnContext(ctx, "matter.ota.update_not_running", slog.Uint64("expected", uint64(d.NewSoftwareVersion)), slog.Uint64("running", uint64(info.SoftwareVersion)))
		r.signal(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: pairsignal.OTAVersionNotTaken, Version: info.SoftwareVersion, TargetVersion: d.NewSoftwareVersion})
		r.emit(ctx, otadef.EventStateTransition, otadef.StateTransitionEvent{
			PreviousState: otadef.UpdateStateApplying, NewState: otadef.UpdateStateIdle,
			Reason: otadef.ChangeReasonFailure, TargetSoftwareVersion: spec.Nullable[uint32]{Null: true},
		})
		delay := time.Duration(r.rnd(599)+120) * time.Second
		r.scheduleUpdateQuery(&delay, reasonBusy, d.Location)
		return
	}
	r.emit(ctx, otadef.EventVersionApplied, otadef.VersionAppliedEvent{SoftwareVersion: info.SoftwareVersion, ProductId: info.ProductID})
	r.signal(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: pairsignal.OTAVersionApplied, Version: info.SoftwareVersion, TargetVersion: d.NewSoftwareVersion})
	r.emit(ctx, otadef.EventStateTransition, otadef.StateTransitionEvent{
		PreviousState: otadef.UpdateStateApplying, NewState: otadef.UpdateStateIdle,
		Reason: otadef.ChangeReasonSuccess, TargetSoftwareVersion: spec.Nullable[uint32]{Null: true},
	})
	if d.Location == nil || d.UpdateToken == nil {
		return // OtaSoftwareUpdateRequestorServer.ts:301-304, nothing to notify
	}
	sess, err := r.connect(ctx, *d.Location)
	if err == nil {
		_, err = sess.Invoke(ctx, d.Location.Endpoint, provdef.ClusterID, provdef.CmdNotifyUpdateApplied,
			provdef.NotifyUpdateAppliedRequest{SoftwareVersion: d.NewSoftwareVersion, UpdateToken: d.UpdateToken})
	}
	if err != nil {
		// OtaSoftwareUpdateRequestorServer.ts:317-321: the call is not mandatory.
		r.logger.InfoContext(ctx, "matter.ota.notify_applied_failed", slog.Any("err", err))
		return
	}
	r.logger.InfoContext(ctx, "matter.ota.notified_applied", slog.Uint64("version", uint64(d.NewSoftwareVersion)))
}
