// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/internal/controllerseam"
)

// The scripted provider (script.go) against matter.js's cert harness
// provider, RecordingOtaProviderServer
// (support/chip-testing/src/cert/InProcessControllerAdapter.ts:632-818 at
// effbe2151): which answers state the script directly, which run the
// provider's own path with the script laid over it, and that every answer
// is recorded.

var testOTAPeer = mattercore.OTAPeer{FabricIndex: testPeer.FabricIndex, NodeID: testPeer.NodeID}

func ptrTo[T any](v T) *T { return &v }

// scriptRig is a manager with the script hooks, the exchanges it reported
// and the provider's own handlers as fakes that count their calls.
type scriptRig struct {
	r         *managerRig
	exchanges []controllerseam.ProviderExchange
	queries   []controllerseam.QueryImageScript
	applies   []controllerseam.ApplyUpdateScript
	ownCalls  int
}

func newScriptRig(t *testing.T) *scriptRig {
	t.Helper()
	s := &scriptRig{}
	s.r = newManagerRig(t, func(c *Config) { c.ApplyDelay = 5 * time.Second })
	s.r.m.SetScript(controllerseam.OTAScript{
		OnExchange: func(x controllerseam.ProviderExchange) { s.exchanges = append(s.exchanges, x) },
		// One entry per command, in order; a spent list lets the provider
		// answer for itself (OtaProviderScript, controller-adapter.ts:618-621).
		QueryImage: func(exchange.PeerAddress, provdef.QueryImageRequest) (controllerseam.QueryImageScript, bool) {
			if len(s.queries) == 0 {
				return controllerseam.QueryImageScript{}, false
			}
			q := s.queries[0]
			s.queries = s.queries[1:]
			return q, true
		},
		ApplyUpdate: func(exchange.PeerAddress, provdef.ApplyUpdateRequestRequest) (controllerseam.ApplyUpdateScript, bool) {
			if len(s.applies) == 0 {
				return controllerseam.ApplyUpdateScript{}, false
			}
			a := s.applies[0]
			s.applies = s.applies[1:]
			return a, true
		},
	})
	return s
}

func (s *scriptRig) commands(t *testing.T) *ProviderCommands {
	t.Helper()
	c := s.r.m.ProviderConfig().Commands
	if c == nil {
		t.Fatal("a manager with script hooks hands the node no command wrappers")
	}
	return c
}

// ownQuery is the provider's own answer: UpdateAvailable.
func (s *scriptRig) ownQuery(context.Context) (provdef.QueryImageResponse, error) {
	s.ownCalls++
	return provdef.QueryImageResponse{Status: provdef.StatusUpdateAvailable, SoftwareVersion: ptrTo[uint32](2)}, nil
}

// ownApply is the provider's own answer as cluster/core's provider builds
// it: its apply delay (ProviderConfig.ApplyDelay, whole seconds), and the
// manager's apply table (providerPorts.ApplyUpdate) — Proceed after the
// delay, or Discontinue for two minutes.
func (s *scriptRig) ownApply(req provdef.ApplyUpdateRequestRequest) func(ctx context.Context) (provdef.ApplyUpdateResponse, error) {
	return func(ctx context.Context) (provdef.ApplyUpdateResponse, error) {
		s.ownCalls++
		delay := wholeSeconds(s.r.m.ProviderConfig().ApplyDelay)
		if !(providerPorts{s.r.m}).ApplyUpdate(ctx, testOTAPeer, req.UpdateToken, req.NewVersion, delay) {
			return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionDiscontinue, DelayedActionTime: 120}, nil
		}
		return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: uint32(delay / time.Second)}, nil
	}
}

// TestScriptedProviderWithoutHooksIsUnwrapped: without a script each
// command goes to the provider's own handler and its answer is returned
// unchanged; a zero script set after one removes it again.
func TestScriptedProviderWithoutHooksIsUnwrapped(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	r.m.SetScript(controllerseam.OTAScript{OnExchange: func(controllerseam.ProviderExchange) { t.Error("an exchange was reported without a script") }})
	r.m.SetScript(controllerseam.OTAScript{})
	c := r.m.ProviderConfig().Commands
	ctx := context.Background()
	own := 0
	want := provdef.QueryImageResponse{Status: provdef.StatusBusy}
	got, err := c.QueryImage(ctx, testOTAPeer, provdef.QueryImageRequest{}, func(context.Context) (provdef.QueryImageResponse, error) { own++; return want, nil })
	if err != nil || own != 1 || got.Status != want.Status {
		t.Fatalf("QueryImage = %+v, %v after %d own calls, want the provider's answer once", got, err, own)
	}
	ack := provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionAwaitNextAction}
	if got, err := c.ApplyUpdate(ctx, testOTAPeer, provdef.ApplyUpdateRequestRequest{}, func(context.Context) (provdef.ApplyUpdateResponse, error) { own++; return ack, nil }); err != nil || got.Action != ack.Action || own != 2 {
		t.Fatalf("ApplyUpdate = %+v, %v after %d own calls", got, err, own)
	}
	if err := c.NotifyUpdateApplied(ctx, testOTAPeer, provdef.NotifyUpdateAppliedRequest{}, func(context.Context) error { own++; return nil }); err != nil || own != 3 {
		t.Fatalf("NotifyUpdateApplied = %v after %d own calls", err, own)
	}
}

// A script with a status is the whole answer, and the provider is not asked
// (InProcessControllerAdapter.ts:680-698). A scripted consent alone is laid
// over the provider's answer (withUserConsent,
// InProcessControllerAdapter.ts:948-953); a spent list leaves the answer to
// the provider.
func TestScriptedQueryImage(t *testing.T) {
	t.Parallel()
	s := newScriptRig(t)
	c := s.commands(t)
	ctx := context.Background()
	busy := provdef.QueryImageResponse{Status: provdef.StatusBusy, DelayedActionTime: ptrTo[uint32](1)}
	s.queries = []controllerseam.QueryImageScript{{Response: &busy}, {UserConsentNeeded: ptrTo(true)}}
	req := provdef.QueryImageRequest{VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: 1}

	got, err := c.QueryImage(ctx, testOTAPeer, req, s.ownQuery)
	if err != nil || got.Status != provdef.StatusBusy || *got.DelayedActionTime != 1 || s.ownCalls != 0 {
		t.Fatalf("scripted status: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	got, err = c.QueryImage(ctx, testOTAPeer, req, s.ownQuery)
	if err != nil || got.Status != provdef.StatusUpdateAvailable || got.UserConsentNeeded == nil || !*got.UserConsentNeeded || s.ownCalls != 1 {
		t.Fatalf("scripted consent: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	got, err = c.QueryImage(ctx, testOTAPeer, req, s.ownQuery)
	if err != nil || got.Status != provdef.StatusUpdateAvailable || got.UserConsentNeeded != nil || s.ownCalls != 2 {
		t.Fatalf("spent script: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	if len(s.exchanges) != 3 {
		t.Fatalf("%d exchanges recorded, want 3", len(s.exchanges))
	}
	for i, x := range s.exchanges {
		if x.QueryImage == nil || x.Peer != testPeer || x.QueryImage.Request.SoftwareVersion != 1 {
			t.Fatalf("exchange %d: %+v", i, x)
		}
	}
	if s.exchanges[0].QueryImage.Response.Status != provdef.StatusBusy {
		t.Fatalf("the record holds %+v, not the answer the requestor got", s.exchanges[0].QueryImage.Response)
	}
}

// AwaitNextAction is stated directly; Proceed runs the provider's path
// with the scripted delay in place of the configured one; Discontinue
// withdraws the consent of the token's version and lets the provider
// answer by its apply table — refused, two minutes, for an offer whose
// apply right went with the consent, Proceed for an update that applies
// already (InProcessControllerAdapter.ts:756-794 at effbe2151;
// OtaSoftwareUpdateProviderServer.ts:359-369).
func TestScriptedApplyUpdate(t *testing.T) {
	t.Parallel()
	s := newScriptRig(t)
	c := s.commands(t)
	ctx := context.Background()
	req := provdef.ApplyUpdateRequestRequest{UpdateToken: make([]byte, 8), NewVersion: 2}
	s.r.queue(2, nil)
	s.applies = []controllerseam.ApplyUpdateScript{
		{Action: provdef.ApplyUpdateActionAwaitNextAction, DelayedActionTime: ptrTo[uint32](60)},
		{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: ptrTo[uint32](180)},
		{Action: provdef.ApplyUpdateActionDiscontinue, DelayedActionTime: ptrTo[uint32](180)},
	}

	got, err := c.ApplyUpdate(ctx, testOTAPeer, req, s.ownApply(req))
	if err != nil || got != (provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionAwaitNextAction, DelayedActionTime: 60}) || s.ownCalls != 0 {
		t.Fatalf("AwaitNextAction: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	got, err = c.ApplyUpdate(ctx, testOTAPeer, req, s.ownApply(req))
	if err != nil || got != (provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: 180}) || s.ownCalls != 1 {
		t.Fatalf("Proceed: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	if a := (providerPorts{s.r.m}).AttemptFor(context.Background(), testOTAPeer, req.UpdateToken); a == nil || a.ApplyDelay() != 180*time.Second {
		t.Fatalf("the scripted Proceed's attempt applies with %v, want 180 s", a)
	}
	if !s.r.m.HasConsent(testPeer, 2) {
		t.Fatal("the consent is gone before the Discontinue")
	}
	// A scripted Discontinue under the token of an offer the node does not
	// apply yet removes the consent of the token's version, and the
	// provider refuses as its apply table does
	// (InProcessControllerAdapter.ts:769-776 at effbe2151).
	offered := deliverOffer(t, s.r, 2)
	known := provdef.ApplyUpdateRequestRequest{UpdateToken: offered.Token(), NewVersion: 2}
	got, err = c.ApplyUpdate(ctx, testOTAPeer, known, s.ownApply(known))
	if err != nil || got != (provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionDiscontinue, DelayedActionTime: 120}) || s.ownCalls != 2 {
		t.Fatalf("Discontinue: %+v %v, provider asked %d times", got, err, s.ownCalls)
	}
	if s.r.m.HasConsent(testPeer, 2) {
		t.Fatal("a scripted Discontinue left the update's consent")
	}
	// The refused token lost its apply right with the consent; a fresh
	// token (an apply after a restart) proceeds after the configured delay.
	fresh := provdef.ApplyUpdateRequestRequest{UpdateToken: []byte{1, 2, 3, 4, 5, 6, 7, 8}, NewVersion: 2}
	got, err = c.ApplyUpdate(ctx, testOTAPeer, fresh, s.ownApply(fresh))
	if err != nil || got != (provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: 5}) {
		t.Fatalf("spent script: %+v %v, want the configured apply delay", got, err)
	}
	if len(s.exchanges) != 4 || s.exchanges[2].ApplyUpdate == nil || s.exchanges[2].ApplyUpdate.Response.Action != provdef.ApplyUpdateActionDiscontinue {
		t.Fatalf("exchanges %+v", s.exchanges)
	}
	// A scripted Discontinue under the token of an update that applies
	// already proceeds, as a resent ApplyUpdateRequest
	// does (SoftwareUpdateManager.ts:1922 at effbe2151).
	s.applies = []controllerseam.ApplyUpdateScript{{Action: provdef.ApplyUpdateActionDiscontinue}}
	got, err = c.ApplyUpdate(ctx, testOTAPeer, req, s.ownApply(req))
	if err != nil || got.Action != provdef.ApplyUpdateActionProceed {
		t.Fatalf("Discontinue of an applying update: %+v %v, want Proceed", got, err)
	}
	if err := c.NotifyUpdateApplied(ctx, testOTAPeer, provdef.NotifyUpdateAppliedRequest{UpdateToken: req.UpdateToken, SoftwareVersion: 2}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := s.exchanges[len(s.exchanges)-1].NotifyUpdateApplied; n == nil || n.SoftwareVersion != 2 {
		t.Fatalf("NotifyUpdateApplied not recorded: %+v", s.exchanges[len(s.exchanges)-1])
	}
}
