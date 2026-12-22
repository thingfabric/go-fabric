// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/internal/updates"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/interactionseam"
)

// ArmerObserver is the reboot armer's test seam (armerObserver, ota.go).
type ArmerObserver = armerObserver

// ObserveArmer installs o on c's reboot armer.
func ObserveArmer(c *Controller, o *ArmerObserver) { c.armerObs.Store(o) }

// SessionActivity is what c gives its update manager as a session's activity.
func SessionActivity(c *Controller, id datatype.SessionID) (time.Time, bool) {
	return c.sessionActivity(id)
}

// Armer is c's reboot armer; nil without a provider.
func Armer(c *Controller) *peer.RebootResubscribeArmer { return c.armer }

// ArmerSessionOf is the exchange session an observed armer session wraps.
func ArmerSessionOf(s peer.ArmerSession) *exchange.Session {
	if a, ok := s.(armerSession); ok {
		return a.s
	}
	return nil
}

// PeerSessions are c's live sessions with p (SessionManager.sessions of
// the peer).
func PeerSessions(c *Controller, p exchange.PeerAddress) []*exchange.Session {
	if pp := c.peers.Get(p); pp != nil {
		return pp.Sessions()
	}
	return nil
}

// OnQueryImage has every QueryImage that reaches c's provider tell fn its
// context, request and the provider's own answer to it, before the provider
// answers.
func OnQueryImage(c *Controller, fn func(ctx context.Context, own func(context.Context) (provdef.QueryImageResponse, error))) {
	srv := c.otaProvider.server
	_ = srv.Handle(provdef.CmdQueryImage, func(ctx context.Context, fields any) (any, error) {
		req, err := fieldsAs[provdef.QueryImageRequest](fields)
		if err != nil {
			return nil, err
		}
		own := func(ctx context.Context) (provdef.QueryImageResponse, error) { return srv.QueryImage(ctx, req) }
		fn(ctx, own)
		return own(ctx)
	})
}

// HoldBDXReceive installs fn on c's OTA provider: every BDX exchange it
// serves calls fn on the flow's goroutine with each message it hands the
// flow, before the flow takes it. nil removes it.
func HoldBDXReceive(c *Controller, fn func(context.Context, bdx.Message)) {
	if fn == nil {
		c.otaProvider.receiveHook.Store(nil)
		return
	}
	c.otaProvider.receiveHook.Store(&fn)
}

// OTAProviderDone is closed once c's OTA provider stopped (its transfers'
// context ended); nil without a provider. Read it before Close, which
// drops the provider.
func OTAProviderDone(c *Controller) <-chan struct{} {
	if c.otaProvider == nil {
		return nil
	}
	return c.otaProvider.ctx.Done()
}

// ServedRequestsBlocked reports whether c's client stack no longer
// dispatches requests for the endpoints c serves. Take it before Close,
// which drops the subscriptions.
func ServedRequestsBlocked(c *Controller) func() bool {
	blocked := interactionseam.Blocked.(func(*interaction.Subscriptions) bool) //nolint:forcetypeassert // the seam's type
	return func() bool { return blocked(c.subs) }
}

// UpdateManager is c's update manager, beside the host's facade
// (SoftwareUpdates): a test reads what the provider asks it.
func UpdateManager(c *Controller) *updates.Manager { return c.ota.Load() }
