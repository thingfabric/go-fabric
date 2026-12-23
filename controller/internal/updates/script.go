// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"math"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/internal/controllerseam"
)

// The scripted provider: a test harness has the controller's OTA provider
// answer a command as a certification case needs, and reads back what it
// answered. matter.js keeps both in its cert harness, as the provider
// behavior it installs on the controller's node
// (support/chip-testing/src/cert/InProcessControllerAdapter.ts:632-818 at
// effbe2151, RecordingOtaProviderServer); a Go controller cannot subclass
// its provider, so the seam is the test seam
// internal/controllerseam.UseOTAScript, which sets the manager's script
// ([Manager.SetScript]). [Manager.ProviderConfig] hands the controller its
// [ProviderCommands]; without a script they leave every answer to the
// provider.

// ProviderCommands wraps the provider's command handlers: each gets the
// requestor, the request and the provider's own handler, and answers in
// its place. The controller installs it on its provider
// (controller/ota_provider.go wrapProviderCommands).
type ProviderCommands struct {
	QueryImage          func(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest, own func(context.Context) (provdef.QueryImageResponse, error)) (provdef.QueryImageResponse, error)
	ApplyUpdate         func(ctx context.Context, p mattercore.OTAPeer, req provdef.ApplyUpdateRequestRequest, own func(context.Context) (provdef.ApplyUpdateResponse, error)) (provdef.ApplyUpdateResponse, error)
	NotifyUpdateApplied func(ctx context.Context, p mattercore.OTAPeer, req provdef.NotifyUpdateAppliedRequest, own func(context.Context) error) error
}

// providerCommands is the wrapper of the manager's script and exchange
// observer; each command goes to the provider unchanged while no script is
// set.
func (m *Manager) providerCommands() *ProviderCommands {
	return &ProviderCommands{QueryImage: m.scriptedQueryImage, ApplyUpdate: m.scriptedApplyUpdate, NotifyUpdateApplied: m.observedNotifyApplied}
}

// SetScript sets the provider's script and exchange observer, replacing
// the one set before; a zero script runs the provider unwrapped again.
// The test seam internal/controllerseam.UseOTAScript sets it on the
// controller's manager.
func (m *Manager) SetScript(s controllerseam.OTAScript) {
	if s.QueryImage == nil && s.ApplyUpdate == nil && s.OnExchange == nil {
		m.script.Store(nil)
		return
	}
	m.script.Store(&s)
}

func (m *Manager) record(s *controllerseam.OTAScript, x controllerseam.ProviderExchange) {
	if s.OnExchange != nil {
		s.OnExchange(x)
	}
}

// scriptedQueryImage is RecordingOtaProviderServer.queryImage
// (InProcessControllerAdapter.ts:680-723 at effbe2151).
func (m *Manager) scriptedQueryImage(ctx context.Context, op mattercore.OTAPeer, req provdef.QueryImageRequest, own func(context.Context) (provdef.QueryImageResponse, error)) (provdef.QueryImageResponse, error) {
	sc := m.script.Load()
	if sc == nil {
		return own(ctx)
	}
	at := m.clock.Now()
	p := peerOf(op)
	var script controllerseam.QueryImageScript
	scripted := false
	if fn := sc.QueryImage; fn != nil {
		script, scripted = fn(p, req)
	}
	var resp provdef.QueryImageResponse
	if scripted && script.Response != nil {
		resp = *script.Response
	} else {
		var err error
		if resp, err = own(ctx); err != nil {
			return resp, err
		}
		if scripted && script.UserConsentNeeded != nil {
			v := *script.UserConsentNeeded
			resp.UserConsentNeeded = &v
		}
	}
	m.record(sc, controllerseam.ProviderExchange{Peer: p, At: at, QueryImage: &controllerseam.QueryImageExchange{Request: req, Response: resp}})
	return resp, nil
}

// scriptedApplyUpdate is RecordingOtaProviderServer.applyUpdateRequest
// (InProcessControllerAdapter.ts:751-803 at effbe2151).
func (m *Manager) scriptedApplyUpdate(ctx context.Context, op mattercore.OTAPeer, req provdef.ApplyUpdateRequestRequest, own func(context.Context) (provdef.ApplyUpdateResponse, error)) (provdef.ApplyUpdateResponse, error) {
	sc := m.script.Load()
	if sc == nil {
		return own(ctx)
	}
	at := m.clock.Now()
	p := peerOf(op)
	var script controllerseam.ApplyUpdateScript
	scripted := false
	if fn := sc.ApplyUpdate; fn != nil {
		script, scripted = fn(p, req)
	}
	var resp provdef.ApplyUpdateResponse
	switch {
	case scripted && script.Action == provdef.ApplyUpdateActionAwaitNextAction:
		resp = provdef.ApplyUpdateResponse{Action: script.Action}
		if script.DelayedActionTime != nil {
			resp.DelayedActionTime = *script.DelayedActionTime
		}
	default:
		// A scripted Discontinue removes the consent of the version the
		// token applies, when it names one, and the provider answers by its
		// apply table (F-b25ed960-C3).
		//
		// Mirrors matter.js support/chip-testing/src/cert/InProcessControllerAdapter.ts:769-776 at effbe2151
		// (applyUpdateRequest, the scripted Discontinue).
		if scripted && script.Action == provdef.ApplyUpdateActionDiscontinue {
			m.mu.Lock()
			version, ok := m.attempts.AppliedVersionOf(op, req.UpdateToken, req.NewVersion)
			m.mu.Unlock()
			if ok {
				// A closed manager (ErrClosed) keeps nothing to remove.
				_ = m.RemoveConsent(p, version) //nolint:contextcheck // as matter.js, the consent change is not bound to the command
			}
		}
		if scripted && script.Action == provdef.ApplyUpdateActionProceed && script.DelayedActionTime != nil {
			ctx = context.WithValue(ctx, applyOverrideKey{}, applyOverride{delay: time.Duration(*script.DelayedActionTime) * time.Second, set: true})
		}
		var err error
		if resp, err = own(ctx); err != nil {
			return resp, err
		}
		// The provider answers with its own apply delay; a scripted
		// Proceed's delay, which the manager recorded with Applying,
		// replaces it (the scripted state.applyDelay,
		// InProcessControllerAdapter.ts:779-793 at effbe2151).
		if scripted && script.Action == provdef.ApplyUpdateActionProceed && script.DelayedActionTime != nil &&
			resp.Action == provdef.ApplyUpdateActionProceed {
			resp.DelayedActionTime = min(*script.DelayedActionTime, uint32(maxApplyDelay/time.Second))
		}
	}
	m.record(sc, controllerseam.ProviderExchange{Peer: p, At: at, ApplyUpdate: &controllerseam.ApplyUpdateExchange{Request: req, Response: resp}})
	return resp, nil
}

// observedNotifyApplied is RecordingOtaProviderServer.notifyUpdateApplied
// (InProcessControllerAdapter.ts:805-817 at effbe2151).
func (m *Manager) observedNotifyApplied(ctx context.Context, op mattercore.OTAPeer, req provdef.NotifyUpdateAppliedRequest, own func(context.Context) error) error {
	sc := m.script.Load()
	if sc == nil {
		return own(ctx)
	}
	at := m.clock.Now()
	if err := own(ctx); err != nil {
		return err
	}
	r := req
	m.record(sc, controllerseam.ProviderExchange{Peer: peerOf(op), At: at, NotifyUpdateApplied: &r})
	return nil
}

// applyOverride is what a scripted ApplyUpdateRequest asks of the
// manager's apply ([providerPorts.ApplyUpdate]): a delay in place of
// [Config].ApplyDelay (the scripted Proceed's state.applyDelay,
// InProcessControllerAdapter.ts:779-793 at effbe2151).
type applyOverride struct {
	delay time.Duration
	set   bool
}

type applyOverrideKey struct{}

// ModuleRequestKey marks applyOverrideKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (applyOverrideKey) ModuleRequestKey() {}

func applyOverrideFrom(ctx context.Context) (applyOverride, bool) {
	o, ok := ctx.Value(applyOverrideKey{}).(applyOverride)
	return o, ok
}

// wholeSeconds is a delay as the response carries it: whole seconds rounded
// up, at most a day (OtaSoftwareUpdateProviderServer.ts:353-358 at
// effbe2151).
func wholeSeconds(d time.Duration) time.Duration {
	return min(maxApplyDelay, max(0, time.Duration(math.Ceil(d.Seconds()))*time.Second))
}
