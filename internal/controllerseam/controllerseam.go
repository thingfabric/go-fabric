// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package controllerseam carries the controller's test seams: the scripted
// OTA provider a certification harness drives (UseOTAScript).
//
// A certification case needs the controller's OTA provider to answer a
// command as the case says, and to read back what it answered. matter.js
// keeps both in its cert harness, as the provider behavior it installs on
// the controller's node
// (support/chip-testing/src/cert/InProcessControllerAdapter.ts:628-814 at
// b25ed960, RecordingOtaProviderServer); a Go controller cannot subclass
// its provider, so the harness sets an [OTAScript] through this seam. The
// production configuration (controller.OTAConfig) carries none of it.
//
// Direction of the edge: package controller installs UseOTAScript from its
// init; a test asserts its function type once, at its own package
// initialisation. This package must not import controller (that package
// imports it), so the hook is held as any and carries its function type
// in its comment.
package controllerseam

import (
	"time"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// UseOTAScript is func(*controller.Controller, OTAScript): it sets the
// script of the controller's OTA provider, replacing the one set before;
// a zero OTAScript runs the provider unwrapped again, and a controller
// without OTA ignores it. Set by package controller's init.
var UseOTAScript any

// OTAScript scripts the controller's OTA provider and observes what it
// answers. QueryImage and ApplyUpdate, when set, are asked before the
// provider answers a QueryImage or an ApplyUpdateRequest; ok has the
// provider answer as the script says, and not ok leaves the answer to the
// provider. OnExchange is told each command the provider answered, with
// its answer.
type OTAScript struct {
	QueryImage  func(p softwareupdate.Peer, req softwareupdate.QueryImageRequest) (QueryImageScript, bool)
	ApplyUpdate func(p softwareupdate.Peer, req provdef.ApplyUpdateRequestRequest) (ApplyUpdateScript, bool)
	OnExchange  func(x ProviderExchange)
}

// QueryImageScript is a scripted answer to one QueryImage — matter.js
// OtaScriptedQueryAnswer (packages/testing/src/chip/cert/
// controller-adapter.ts:560-582 at b25ed960).
type QueryImageScript struct {
	// Response, when set, is answered as it stands and the provider is not
	// asked: its answer stages an in-progress entry and registers the peer
	// for BDX, which a status stated over it afterwards would leave behind
	// (InProcessControllerAdapter.ts:681-694 at b25ed960). A scripted UpdateAvailable
	// names an image the provider does not hold; its fields are the
	// script's to fill (#unheldUpdate, InProcessControllerAdapter.ts:727-745 at
	// b25ed960).
	Response *provdef.QueryImageResponse
	// UserConsentNeeded, without Response, is laid over the provider's own
	// answer (withUserConsent, InProcessControllerAdapter.ts:944-949 at
	// b25ed960).
	UserConsentNeeded *bool
}

// ApplyUpdateScript is a scripted answer to one ApplyUpdateRequest —
// matter.js OtaScriptedApplyAnswer (controller-adapter.ts:597-610 at
// b25ed960). Each
// action reaches the requestor the way matter.js routes it
// (InProcessControllerAdapter.ts:747-799 at b25ed960):
//
//   - AwaitNextAction is stated directly, with DelayedActionTime (0 when
//     nil); the provider is not asked, so the requestor's next request
//     finds the transfer and the image it already downloaded.
//   - Discontinue withdraws the consent of the version the update token
//     applies (the manager's RemoveConsent), when the token names one, and the
//     provider answers by its apply table: a known token whose attempt does
//     not apply yet is refused, an applying one proceeds, an unknown token
//     with a version above 0 proceeds as a new attempt, version 0 under an
//     unknown token is refused; DelayedActionTime is not laid over it.
//   - Proceed runs the provider's own path with DelayedActionTime in place
//     of the manager's ApplyDelay; the provider still refuses an update it holds
//     no consent for, and the delay is not laid over that refusal.
type ApplyUpdateScript struct {
	Action            provdef.ApplyUpdateActionEnum
	DelayedActionTime *uint32
}

// ProviderExchange is one command the provider answered, with the answer —
// one entry of matter.js OtaProviderExchanges (controller-adapter.ts:481-485
// at b25ed960). Exactly one of the three exchange fields is set. A command the
// provider rejected is not reported: an answer is recorded once it was
// produced (InProcessControllerAdapter.ts:622-624 at b25ed960).
type ProviderExchange struct {
	Peer softwareupdate.Peer
	// At is when the provider received the command, on the manager's
	// clock: only the difference between two exchanges means anything
	// (receivedAtMs, controller-adapter.ts:420-431 at b25ed960).
	At                  time.Time
	QueryImage          *QueryImageExchange
	ApplyUpdate         *ApplyUpdateExchange
	NotifyUpdateApplied *provdef.NotifyUpdateAppliedRequest
}

// QueryImageExchange is a QueryImage and the answer the provider gave.
type QueryImageExchange struct {
	Request  softwareupdate.QueryImageRequest
	Response provdef.QueryImageResponse
}

// ApplyUpdateExchange is an ApplyUpdateRequest and the answer the provider
// gave.
type ApplyUpdateExchange struct {
	Request  provdef.ApplyUpdateRequestRequest
	Response provdef.ApplyUpdateResponse
}
