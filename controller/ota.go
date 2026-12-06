// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// OTAConfig turns on the controller's OTA push — matter.js's
// SoftwareUpdateManager with the OtaSoftwareUpdateProviderServer on the
// controller's own node (packages/node/src/behavior/system/software-update/
// SoftwareUpdateManager.ts, packages/node/src/behaviors/
// ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts at
// 862ad75f; docs/OTA.md "Enable OTA Provider on Controller Creation").
//
// The controller serves the provider itself, under its one operational
// identity: [New] builds the update manager (controller/softwareupdate)
// and the device side's provider server (cluster/core.NewOTAProvider) over
// the manager's image source, consent and apply policy, mounts the server
// at [OTAProviderEndpoint] of the controller's endpoint tree (serve.go)
// and gives the manager the fabric's root node id and that endpoint as
// the provider it announces; the provider's BDX responder serves the
// downloads on the controller's own exchanges (ota_provider.go). Until
// phase 37 the provider ran on a second node the controller commissioned
// into its fabric; a database of that time is migrated on its next start
// (retireOwnNode), with or without OTAConfig. The provider is one implementation, the device-side
// one.
//
// The manager's consents are kept in [Config].DB under the settings key
// "controller.ota.consents" and restored when the controller comes back
// on it ([softwareupdate.ConsentStore], ahead of matter.js, which keeps
// them in memory: BD-Matter-OTAManager-ConsentsPersist); [Controller.Erase]
// removes them.
type OTAConfig struct {
	// Images is the image store and the ledger lookups; nil is an
	// in-memory store without ledgers, which finds only the images the
	// host stores in it — a local one is offered only with
	// AllowLocalImages, a test-net one only with AllowTestImages.
	Images *softwareupdate.Images
	// AllowTestImages, AllowLocalImages, UpdateCheck,
	// AnnounceAsDefaultProvider, AnnouncementInterval, MaxBDXBlockSize,
	// BDXAdditionalMrpDelay and ApplyDelay are the manager's
	// ([softwareupdate.Config]). AllowTestImages offers test-net images,
	// AllowLocalImages the images the host stored with
	// [softwareupdate.ModeLocal]; neither implies the other.
	AllowTestImages           bool
	AllowLocalImages          bool
	UpdateCheck               softwareupdate.CheckPolicy
	AnnounceAsDefaultProvider bool
	AnnouncementInterval      time.Duration
	MaxBDXBlockSize           uint16
	BDXAdditionalMrpDelay     *time.Duration
	ApplyDelay                time.Duration
	// DelegateConsentToRequestor is the manager's
	// ([softwareupdate.Config].DelegateConsentToRequestor, default off):
	// on, a node whose QueryImage says it can obtain the user's consent
	// itself is offered the newest applicable stored image without a
	// consent given to the manager, with UserConsentNeeded, and may apply
	// it.
	DelegateConsentToRequestor bool
	// RequestConsent, OnUpdateAvailable, OnUpdateApplying, OnUpdateDone,
	// OnUpdateFailed and OnStatus are the manager's hooks. OnStatus may run
	// on the receive path: a download's WaitForApply is reported when the
	// node's final BlockAckEof arrives, on that session's turn of the
	// controller's socket. It must not block and must not call back into
	// the controller synchronously; a blocking hook stalls the session's
	// datagrams.
	RequestConsent                                 func(ctx context.Context, p softwareupdate.Peer, req softwareupdate.QueryImageRequest, d softwareupdate.AvailableDetails) (softwareupdate.ConsentState, time.Duration)
	OnUpdateAvailable                              func(p softwareupdate.Peer, info softwareupdate.SoftwareUpdateInfo)
	OnUpdateApplying, OnUpdateDone, OnUpdateFailed func(p softwareupdate.Peer)
	OnStatus                                       func(p softwareupdate.Peer, status softwareupdate.Status, version uint32)
	// ScriptQueryImage, ScriptApplyUpdate and OnProviderExchange are the
	// manager's test-harness seam: they script the provider's answers and
	// report what it answered ([softwareupdate.Config]).
	ScriptQueryImage   func(p softwareupdate.Peer, req softwareupdate.QueryImageRequest) (softwareupdate.QueryImageScript, bool)
	ScriptApplyUpdate  func(p softwareupdate.Peer, req provdef.ApplyUpdateRequestRequest) (softwareupdate.ApplyUpdateScript, bool)
	OnProviderExchange func(x softwareupdate.ProviderExchange)
}

// openOTA builds the update manager and the provider server, which
// serveEndpoints mounts; startOTA runs the manager once the tree serves.
func (c *Controller) openOTA(ctx context.Context, cfg Config) error {
	o := cfg.OTA
	images := o.Images
	if images == nil {
		images = softwareupdate.NewImages(softwareupdate.ImagesConfig{Logger: c.log})
	}
	mgr, err := softwareupdate.New(softwareupdate.Config{
		Registry: c.reg, Images: images, FabricIndex: c.fabricIndex(), ProviderNodeID: c.fabric.RootNodeID, ProviderEndpoint: OTAProviderEndpoint,
		VendorID: c.fabric.RootVendorID, Armer: c.armer,
		SessionID: func(p softwareupdate.Peer) (datatype.SessionID, bool) {
			peers := c.live.peers.Load()
			if peers == nil {
				return 0, false
			}
			if pp := peers.Get(p); pp != nil {
				if s := pp.NewestSession(); s != nil {
					return s.ID(), true
				}
			}
			return 0, false
		},
		AllowTestImages: o.AllowTestImages, AllowLocalImages: o.AllowLocalImages, UpdateCheck: o.UpdateCheck,
		AnnounceAsDefaultProvider: o.AnnounceAsDefaultProvider, AnnouncementInterval: o.AnnouncementInterval,
		MaxBDXBlockSize: o.MaxBDXBlockSize, BDXAdditionalMrpDelay: o.BDXAdditionalMrpDelay, ApplyDelay: o.ApplyDelay,
		DelegateConsentToRequestor: o.DelegateConsentToRequestor,
		RequestConsent:             o.RequestConsent, OnUpdateAvailable: o.OnUpdateAvailable, OnUpdateApplying: o.OnUpdateApplying,
		OnUpdateDone: o.OnUpdateDone, OnUpdateFailed: o.OnUpdateFailed, OnStatus: c.traceOTAStatus(o.OnStatus),
		ScriptQueryImage: o.ScriptQueryImage, ScriptApplyUpdate: o.ScriptApplyUpdate, OnProviderExchange: o.OnProviderExchange,
		Consents: otaConsents{st: c.st},
		Clock:    c.clock, Logger: c.log,
	})
	if err != nil {
		return err
	}
	c.ota.Store(mgr)
	provider, err := c.newOTAProvider(ctx, mgr, o.BDXAdditionalMrpDelay)
	if err != nil {
		return err
	}
	c.otaProvider = provider
	mgr.SetBDX(provider.bdx)
	mgr.SetProvider(c.fabric.RootNodeID, OTAProviderEndpoint)
	return nil
}

// startOTA retires a former own node, seeds the address NodeDeleted gets
// for every node the registry holds (otaHandoffs.lastPeers) and starts the
// manager.
func (c *Controller) startOTA(ctx context.Context) error {
	if err := c.retireOwnNode(ctx, c.st, c.log); err != nil {
		return err
	}
	if r := c.registry.Load(); r != nil {
		for _, n := range r.Nodes() {
			if p, ok := n.PeerAddress(); ok {
				c.otaHandoffs.seed(n.ID(), p)
			}
		}
	}
	c.ota.Load().Start()
	return nil
}

func (c *Controller) fabricIndex() datatype.FabricIndex { return c.fabric.AddressOf(0).FabricIndex }

// SoftwareUpdates is the update manager — matter.js's SoftwareUpdateManager
// (docs/OTA.md "Triggering an Update", "Monitoring Update Progress" at
// 862ad75f): AddUpdateConsent, ForceUpdate, RemoveConsent, QueryUpdates,
// QueuedUpdates; nil without [Config].OTA and once Close has begun.
func (c *Controller) SoftwareUpdates() *softwareupdate.Manager {
	if _, ok := c.open(); !ok {
		return nil
	}
	return c.ota.Load()
}

// BDX is the provider's BDX responder, the transfers a node downloads an
// image through; nil without [Config.OTA] and once Close has begun.
func (c *Controller) BDX() *bdx.Responder {
	st, _ := c.open()
	return st.bdx
}

// otaNodeDeleted hands the update manager's NodeDeleted for p to a
// goroutine Close waits for, within its ctx (otaHandoffs); nothing once
// Close began to close the manager.
func (c *Controller) otaNodeDeleted(p softwareupdate.Peer) {
	m := c.ota.Load()
	if m == nil {
		return
	}
	o := c.otaHandoffs.start(p)
	if o == nil {
		return
	}
	go func() {
		defer c.otaHandoffs.done(p, o)
		m.NodeDeleted(p)
	}()
}

// armerContext is the reboot armer's view of the stack — matter.js's
// SessionManager and ClientSubscriptions (RebootResubscribeArmer.ts:72-78
// at db91886c).
func (c *Controller) armerContext() peer.RebootArmerContext {
	return peer.RebootArmerContext{
		Clock: c.clock, Logger: c.log,
		// The sessions registered before the returning one are given up,
		// as handlePeerShutdown with that session does
		// (RebootResubscribeArmer.ts:156-159, SessionManager.ts:722-735 at
		// db91886c) — whatever their creation times.
		ClosePeerSessionsRegisteredBefore: func(p exchange.PeerAddress, keep peer.ArmerSession) {
			mgr := c.live.mgr.Load()
			as, ok := keep.(armerSession)
			if mgr == nil || !ok {
				return
			}
			mgr.HandlePeerLossBefore(p, client.ErrPeerShutdown, as.s)
		},
		// The return's sessions: the returning one and every one
		// registered since (RebootResubscribeArmer.ts:149 at db91886c).
		SessionsRegisteredSince: func(s peer.ArmerSession) []peer.ArmerSession {
			mgr := c.live.mgr.Load()
			as, ok := s.(armerSession)
			if mgr == nil || !ok {
				return nil
			}
			var out []peer.ArmerSession
			for _, x := range mgr.SessionsRegisteredSince(as.s) {
				out = append(out, armerSession{s: x, c: c})
			}
			return out
		},
		// The armer's timers run on the clock's goroutines, which Close does
		// not wait for: each reads the component it reaches from live and
		// skips once Close cleared it (review II, R2-P6-conc-2305).
		PeerLost: func(p exchange.PeerAddress) {
			if mgr := c.live.mgr.Load(); mgr != nil {
				mgr.HandlePeerLossBefore(p, errRebootReturnTimeout, nil)
			}
		},
		CloseSubscriptions: func(p exchange.PeerAddress) {
			if subs := c.live.subs.Load(); subs != nil {
				subs.CloseForPeer(p)
			}
		},
	}
}

// initiated reports whether we initiated s's session, false once Close
// cleared the peer set (review II, R2-P6-conc-2305).
func (c *Controller) initiated(s *exchange.Session) bool {
	peers := c.live.peers.Load()
	return peers != nil && peers.Initiated(s)
}

// armerObserver sees the report sessions the reboot armer is fed — a test
// seam (export_ota_test.go), as matter.js's OtaTest listens on
// ClientSubscriptions.reportStarted (OtaTest.ts:919-921 at db021da0). It
// observes only; nil in production.
type armerObserver struct {
	ReportStarted func(s peer.ArmerSession)
}

// sessionAdded feeds a peer's new session to the armer
// (RebootResubscribeArmer.ts:133-164 at db91886c).
func (c *Controller) sessionAdded(p *peer.Peer, s *exchange.Session) {
	if c.armer != nil && s.IsSecure() {
		c.armer.SessionAdded(armerSession{s: s, c: c})
	}
}

// reportStarted feeds a report's session to the armer
// (RebootResubscribeArmer.ts:77, :179-193 at b25ed960).
func (c *Controller) reportStarted(s *exchange.Session) {
	if c.armer != nil {
		as := armerSession{s: s, c: c}
		if o := c.armerObs.Load(); o != nil && o.ReportStarted != nil {
			o.ReportStarted(as)
		}
		c.armer.ReportStarted(as)
	}
}

// errRebootReturnTimeout is the cause of a peer the armer gave up.
var errRebootReturnTimeout = errors.New("controller: no session after the expected reboot")

// armerSession is an exchange session as the armer sees it.
// armerSession is a session as the armer sees it: equal for the same
// session wherever it is handed over (peer.ArmerSession), so its role is
// read, not stored.
type armerSession struct {
	s *exchange.Session
	c *Controller
}

func (a armerSession) Peer() exchange.PeerAddress {
	return exchange.PeerAddress{FabricIndex: a.s.FabricIndex(), NodeID: a.s.PeerNodeID()}
}
func (a armerSession) Initiator() bool      { return a.c.initiated(a.s) }
func (a armerSession) CreatedAt() time.Time { return a.s.CreatedAt() }

// otaHooks feeds every node's hooks to the update manager before the
// program's — the manager is built after the registry, so each hook reads
// it when it runs.
func (c *Controller) otaHooks(user func(id string) client.Hooks) func(id string) client.Hooks {
	return func(id string) client.Hooks {
		var h client.Hooks
		if user != nil {
			h = user(id)
		}
		inner := h
		nodeOf := func() *client.Node {
			if r := c.registry.Load(); r != nil {
				return r.Get(id)
			}
			return nil
		}
		// lastPeer is the node's address as the last hook saw it: Deleted
		// runs once the registry no longer holds the node, so nodeOf is nil
		// there. A node no hook saw — restored and never started, or
		// unavailable — has it from startOTA's seed (otaHandoffs.lastPeers).
		lastPeer := c.otaHandoffs.track(id)
		seen := func(n *client.Node) {
			if p, ok := n.PeerAddress(); ok {
				lastPeer.Store(&p)
			}
		}
		h.Changed = func() {
			if m, n := c.ota.Load(), nodeOf(); m != nil && n != nil {
				seen(n)
				m.NodeChanged(n)
			}
			if inner.Changed != nil {
				inner.Changed()
			}
		}
		// The manager forgets a node that left the registry at once — its
		// consent and its queued update, the update without an event (review
		// II, R2-P6-bound-1914, decision 219; C-17). Deleted can run inside
		// the registry's fabric operation (Erase, a peer's leave), and
		// NodeDeleted's queue run may call the host's OnUpdateFailed for
		// another node: it runs on its own goroutine, after the hook
		// returned, so a host callback that starts a fabric operation does
		// not wait for the one running. Close waits for it within its ctx
		// (otaHandoffs).
		h.Deleted = func() {
			c.otaHandoffs.untrack(id, lastPeer)
			if p := lastPeer.Load(); p != nil {
				c.otaNodeDeleted(*p)
			}
			if inner.Deleted != nil {
				inner.Deleted()
			}
		}
		h.Event = func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e client.EventData, value any) {
			if m, n := c.ota.Load(), nodeOf(); m != nil && n != nil {
				seen(n)
				m.NodeEvent(n, endpoint, cluster, event, value)
			}
			if inner.Event != nil {
				inner.Event(endpoint, cluster, event, e, value)
			}
		}
		h.SubscriptionStatusChanged = func(active bool) {
			if m, n := c.ota.Load(), nodeOf(); m != nil && n != nil {
				seen(n)
				m.NodeSubscription(n, active)
			}
			if inner.SubscriptionStatusChanged != nil {
				inner.SubscriptionStatusChanged(active)
			}
		}
		return h
	}
}
