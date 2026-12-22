// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package controllerseam carries the controller's test seams: the scripted
// OTA provider a certification harness drives (UseOTAScript), and the
// stack below the role's API and the edit of the node registry's
// composition that fabrictest's controller is built with (StackOf,
// EditRegistry), and the keeper a camera report is kept in (KeepReport).
//
// A certification case needs the controller's OTA provider to answer a
// command as the case says, and to read back what it answered. matter.js
// keeps both in its cert harness, as the provider behavior it installs on
// the controller's node
// (support/chip-testing/src/cert/InProcessControllerAdapter.ts:632-818 at
// effbe2151, RecordingOtaProviderServer); a Go controller cannot subclass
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

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
)

// Stack is the part of a controller's stack below the role's API that
// package fabrictest reaches (its Controller.CA and the
// internal/fabrictestseam view of a site's controller): the components
// controller.New built, as they stood when StackOf read them. The role's
// own seams — the fabric, the peer set, the commissioner, the registry —
// are the controller's public methods and are not repeated here.
type Stack struct {
	// CA is the controller's certificate authority.
	CA *ca.CA
	// Exchanges is the exchange manager on the controller's socket.
	Exchanges *exchange.Manager
	// Names is the controller's DNS-SD cache.
	Names *discovery.Names
	// Subscriptions is the controller's client subscription registry.
	Subscriptions *interaction.Subscriptions
	// Resumption is the CASE resumption store of the peers and the CASE
	// responder, on the controller's database.
	Resumption handshake.ResumptionStore
}

// The resolvers, Form R (internal/fabrictestseam): each takes its subject
// as any — a *controller.Controller, a *controller.Config — since this
// package must not import controller, and panics on any other value. Set
// by package controller's init; nil until that package is linked.
var (
	// StackOf returns the stack of c, a *controller.Controller, read
	// under the controller's closed gate: the zero Stack once Close has
	// begun.
	StackOf func(c any) Stack
	// EditRegistry sets on cfg, a *controller.Config, the edit New makes
	// to the node registry's configuration before it builds the registry
	// (client.RegistryConfig: the store, the loggers, AutoStart), for
	// fabrictest's ControllerOptions.Registry; nil makes none. A program's
	// configuration has no such field.
	EditRegistry func(cfg any, edit func(*client.RegistryConfig))
)

// KeepReport is func(*controller.Controller, context.Context,
// *diagreport.Report): it completes a report a package beside controller
// recorded — the camera Service's camera reports — with the controller's
// fabric, environment and the host's sections, classifies it again over
// those sections, fits and keeps it in the controller's keeper, so
// Controller.DiagnosticReports lists it with the rest. After Close it does
// nothing. Set by package controller's init; a production seam, not a
// test one.
var KeepReport any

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
	QueryImage  func(p exchange.PeerAddress, req provdef.QueryImageRequest) (QueryImageScript, bool)
	ApplyUpdate func(p exchange.PeerAddress, req provdef.ApplyUpdateRequestRequest) (ApplyUpdateScript, bool)
	OnExchange  func(x ProviderExchange)
}

// QueryImageScript is a scripted answer to one QueryImage — matter.js
// OtaScriptedQueryAnswer (packages/testing/src/chip/cert/
// controller-adapter.ts:560-582 at effbe2151).
type QueryImageScript struct {
	// Response, when set, is answered as it stands and the provider is not
	// asked: its answer stages an in-progress entry and registers the peer
	// for BDX, which a status stated over it afterwards would leave behind
	// (InProcessControllerAdapter.ts:685-698 at effbe2151). A scripted UpdateAvailable
	// names an image the provider does not hold; its fields are the
	// script's to fill (#unheldUpdate, InProcessControllerAdapter.ts:731-749 at
	// effbe2151).
	Response *provdef.QueryImageResponse
	// UserConsentNeeded, without Response, is laid over the provider's own
	// answer (withUserConsent, InProcessControllerAdapter.ts:948-953 at
	// effbe2151).
	UserConsentNeeded *bool
}

// ApplyUpdateScript is a scripted answer to one ApplyUpdateRequest —
// matter.js OtaScriptedApplyAnswer (controller-adapter.ts:597-610 at
// effbe2151). Each
// action reaches the requestor the way matter.js routes it
// (InProcessControllerAdapter.ts:751-803 at effbe2151):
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
// at effbe2151). Exactly one of the three exchange fields is set. A command the
// provider rejected is not reported: an answer is recorded once it was
// produced (InProcessControllerAdapter.ts:626-628 at effbe2151).
type ProviderExchange struct {
	Peer exchange.PeerAddress
	// At is when the provider received the command, on the manager's
	// clock: only the difference between two exchanges means anything
	// (receivedAtMs, controller-adapter.ts:420-431 at effbe2151).
	At                  time.Time
	QueryImage          *QueryImageExchange
	ApplyUpdate         *ApplyUpdateExchange
	NotifyUpdateApplied *provdef.NotifyUpdateAppliedRequest
}

// QueryImageExchange is a QueryImage and the answer the provider gave.
type QueryImageExchange struct {
	Request  provdef.QueryImageRequest
	Response provdef.QueryImageResponse
}

// ApplyUpdateExchange is an ApplyUpdateRequest and the answer the provider
// gave.
type ApplyUpdateExchange struct {
	Request  provdef.ApplyUpdateRequestRequest
	Response provdef.ApplyUpdateResponse
}
