// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/commissionbound"
)

// Fabric operations: commission and decommission through the registry.

// Peer-loss causes of the registry — matter.js PeerLeftError and
// PeerShutdownError (protocol/src/peer/PeerCommunicationError.ts:90-94,
// :72-76 at 2fc8945be), which client/peer and client/exchange do
// not declare. The cause an operational certificate update force-closes
// the peer's sessions with, matter.js FabricChangedError, is
// commissioner.ErrFabricChanged: the commissioner runs the update and
// cannot import this package.
var (
	// ErrPeerLeft: the peer left the fabric — the cause its sessions are
	// given up with after a decommission or a leave event.
	ErrPeerLeft = errors.New("client: peer has left the fabric")
	// ErrPeerShutdown: the peer reported a shutdown. It is transient
	// (errors.Is against exchange.ErrTransient), as matter.js's class
	// extends TransientPeerCommunicationError.
	ErrPeerShutdown error = peerShutdownError{}
	// ErrFabricRemoved: this node is no longer a member of the session's
	// fabric — matter.js FabricRemovedError
	// (protocol/src/peer/PeerCommunicationError.ts:96-103 at 2fc8945be), the
	// cause Fabric.delete force-closes the fabric's sessions with
	// (protocol/src/fabric/Fabric.ts:493-497). A host that drops its fabric
	// closes the peers' sessions with it (peer.Peer.Disconnect); a
	// RemoveFabric that went out and fails with it counts as delivered.
	ErrFabricRemoved = errors.New("client: our node has left the fabric")
)

type peerShutdownError struct{}

func (peerShutdownError) Error() string { return "client: peer reports shutdown" }

// Is makes the error match exchange.ErrTransient.
func (peerShutdownError) Is(target error) bool { return target == exchange.ErrTransient }

// inProgress refuses an operation of kind on n while running is one.
func inProgress(kind operationKind, n *Node, running operationKind) error {
	return fmt.Errorf("%w: cannot %s %s: a %s of it is running", ErrFabricOperationInProgress, kind.verb(), n.ID(), running)
}

func (n *Node) isClosing() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.closing
}

// AutoSubscribe is a commission's choice of the default subscription; the
// node keeps it with its settings, and [Node.SetAutoSubscribe] changes it.
type AutoSubscribe uint8

const (
	// AutoSubscribeDefault leaves the choice to this package: the node
	// subscribes — "unless disabled explicitly"
	// (CommissioningClient.ts:358-359 at 2fc8945be).
	AutoSubscribeDefault AutoSubscribe = iota
	// AutoSubscribeOn subscribes the node whatever the default is.
	AutoSubscribeOn
	// AutoSubscribeOff leaves the node without the default subscription.
	AutoSubscribeOff
)

func (a AutoSubscribe) on() bool { return a != AutoSubscribeOff }

// CommissionOptions configure [Registry.Commission] — matter.js
// CommissioningClient.CommissioningOptions as far as the Go commissioner
// takes them.
type CommissionOptions struct {
	// Options are the commissioner's. Fabric nil is the registry's first
	// fabric; Addresses nil are the node's known addresses; DiscoveryData
	// nil is the node's record; CASEConnectionTiming nil is the tighter
	// timing matter.js applies after a commissioning
	// (defaultCaseConnectionTiming, CommissioningClient.ts:891-904 at
	// 2fc8945be).
	commissioner.Options
	// AutoSubscribe is whether the node keeps the default subscription
	// from its start on.
	AutoSubscribe AutoSubscribe
	// DefaultSubscription narrows the default subscription; nil is the
	// wildcard.
	DefaultSubscription *SubscribeOptions
	// NoInitialRead starts the node without the read that fills the image of
	// a newly commissioned one.
	NoInitialRead bool
	// OnboardingCode, when set, is the QR or manual pairing code the
	// passcode came from; it is kept with the node when the commissioning
	// succeeds ([Node.OnboardingCode], source [OnboardingPaired]) and the
	// device advertised Basic commissioning mode — not for an Enhanced
	// Commissioning Window, whose code ends with the window, and not
	// without an advertisement. It is kept before the node starts, so
	// also when Commission then returns the start's error. A plain
	// string, as the passcode in Options is: it is the caller's input,
	// and the stored value is a [SecretCode]. This module's; matter.js
	// keeps no pairing code.
	OnboardingCode string
	// CommissionTimeout, when positive, bounds the commissioning — PASE
	// and the commissioning flow — on the registry's clock, whether or not
	// ctx has a deadline. A commissioning that outlasts it is given up as
	// a caller's cancellation is — the fail-safe's expiry waited for at
	// most 2 s (matter.js CANCELED_EXPIRY_WAIT) — and ends with an error
	// that is context.DeadlineExceeded; once CommissioningComplete was
	// sent it no longer ends the commissioning (matter.js's commit
	// cut-off), nor the node's start that follows, as ctx does not.
	// matter.js calls
	// node.start() without the abort signal (CommissioningClient.ts:375 at
	// 2fc8945be). Zero (or less) sets none, as matter.js's commissionNode
	// sets no overall deadline
	// (CommissioningController.ts:465-511 at 2fc8945be). It is the bound of
	// controller.PairOptions.CommissionTimeout, one implementation
	// (go-fabric#675).
	CommissionTimeout time.Duration
}

// defaultCASEConnectionTiming is the timing of the operational CASE
// connection after commissioning unless the caller supplies one —
// CommissioningClient.ts:900-904.
var defaultCASEConnectionTiming = Timing{
	DelayBeforeNextAddress:               15 * time.Second,
	MaxDelayBetweenInitialContactRetries: 60 * time.Second,
	DelayAfterPeerError:                  2 * time.Minute,
}

// Commission commissions the node — ClientNode.commission
// (node/ClientNode.ts:186-190 at 2fc8945be) over CommissioningClient.commission
// (CommissioningClient.ts:218-378), as the node's fabric operation: a node
// with a peer address is [ErrAlreadyCommissioned] (:221-223); the fabric
// is the option's, else the first (:245-266), one of ours (:262-266); a
// node without an address is [ErrNotLocated] (:268-271); the commissioner
// commissions it over the addresses and the record's discovery data
// (:300-317, :338); the record takes the peer address, the commissioning
// time and our fabric index on the peer (:339-341) and the peer's
// descriptor (:344); the node is bound to its peer; the settings take the
// default subscription and AutoSubscribe (:356-362) and the node is marked
// newly commissioned (:362); record and settings are saved (:364) and the
// node started (:375) — an error of its initial read is returned and the
// node stays commissioned. A commissioner error leaves the node as it was.
//
// The store learns whom it is about to hold before the device is told that its
// commissioning is complete: when it cannot take that note, or the certificate
// authority cannot save its counter before, the commission ends with
// [ErrStoreRefused] and the device drops our fabric. An [ErrNotPersisted] is the
// error of a node that is commissioned. A host that stops
// from then on, or whose device does not answer any more
// ([*commissioner.UnconfirmedError]), has the node as
// [Node.CommissioningUnfinished] (by_design BD-Matter-CommissioningNote).
//
// ctx, its deadline too, ends the commission until the report
// commissioner.StepUncancelable, right before CommissioningComplete goes out.
// From then on only the registry's end does, for the wait for the device's
// answer, which leaves the node as [Node.CommissioningUnfinished], and for the
// node's start: what follows the answer runs to its end. The start has five minutes
// then ([ErrStartOverdue]). An error of it leaves the node commissioned, and
// with a default subscription the node comes up by itself once its device
// answers. With Options.FinalizeCommissioning nobody here sends
// CommissioningComplete and that report does not come: ctx ends the commission
// until FinalizeCommissioning returned nil, and has no effect from then on.
//
// The node's start is reported through o.Progress as the step
// commissioner.StepSubscribe 21.1 — started, then succeeded or failed with
// the start's error. It is never skipped: every commission that succeeds
// starts the node, and one that fails earlier reports nothing after its
// failed step, as matter.js reports nothing after a failure
// (ControllerCommissioningFlow.ts:468-493 at 2fc8945be).
func (r *Registry) Commission(ctx context.Context, n *Node, o CommissionOptions) error {
	err := r.runFabricOperation(ctx, n, opCommission, func(ctx context.Context, h *held) error { return r.commission(ctx, h, o) })
	tellUnfinished(ctx, n, err)
	return err
}

func (r *Registry) commission(ctx context.Context, h *held, o CommissionOptions) error {
	n := h.node
	unfinished := n.CommissioningUnfinished() && !n.isStarted()
	if n.IsCommissioned() && !unfinished {
		return fmt.Errorf("%w: %s", ErrAlreadyCommissioned, n.ID())
	}
	opts := o.Options
	if opts.Fabric == nil {
		opts.Fabric = r.cfg.Fabrics[0]
	} else if !slices.Contains(r.cfg.Fabrics, opts.Fabric) {
		return fmt.Errorf("%w: cannot commission %s into fabric %d, which is not ours", ErrForeignFabric, n.ID(), opts.Fabric.FabricIndex)
	}
	rec := n.Record()
	note := r.newCommissionNote(h, &o)
	opts.BeforeComplete = note.store(opts.BeforeComplete)
	former := rec.PeerAddress
	rec.PeerAddress = nil // the device is a commissionable one
	if opts.Addresses == nil {
		opts.Addresses = udpAddrs(rec.Addresses)
	}
	// A node found over BLE is located by its commissioning channel. In
	// matter.js its addresses hold the peripheral as a NetworkAddress of
	// type "ble" (CommissioningClient.ts:1020-1053 at 2fc8945be), which passes
	// the check above (:268-271); a Record's NetworkAddress is IP only, so the
	// channel stands for it.
	if len(opts.Addresses) == 0 && opts.Channel == nil {
		return fmt.Errorf("%w: cannot commission %s", ErrNotLocated, n.ID())
	}
	if opts.DiscoveryData == nil {
		opts.DiscoveryData = rec.device()
	}
	if opts.CASEConnectionTiming == nil {
		t := defaultCASEConnectionTiming
		opts.CASEConnectionTiming = &t
	}
	// CommissionTimeout bounds the commissioner's flow alone: past the
	// commit cut-off the flow hears neither it nor ctx, and what follows the
	// flow does not either: matter.js starts the node without the
	// commissioning's abort signal (CommissioningClient.ts:308, :375 at
	// 2fc8945be).
	if unfinished {
		// Its address may be asked for again.
		r.unbindPeer(h)
		r.deletePeer(ctx, n, *former)
	}
	bctx, cancel, ended := commissionbound.Context(ctx, r.clock, o.CommissionTimeout, "CommissionOptions.CommissionTimeout")
	res, err := r.cfg.Commissioner.Commission(commissionbound.WithLifetime(bctx, r.ctx), opts)
	cancel()
	if err != nil {
		return note.failed(ctx, ended(err))
	}
	ctx, end := r.pastTheCutOff(ctx)
	defer end()
	if r.leavingRegistry(h) {
		return r.commissionedGone(ctx, h, res.Address)
	}
	// The device carries our fabric now: the record takes its address
	// before the peer is looked up, so a lookup that fails leaves a node
	// that can still be reached and decommissioned. Mirrors matter.js
	// CommissioningClient.commission, which sets peerAddress and
	// commissionedAt (packages/node/src/behavior/system/commissioning/
	// CommissioningClient.ts:338-340 at 2fc8945be) before PeerSet.for
	// (:344). A save that fails does not stop the flow: the device is ours,
	// the node is bound and started, and [ErrNotPersisted] is returned at
	// the end so the caller knows a restart would lose the node.
	now := r.clock.Now()
	perr := n.saved(ctx, func(ctx context.Context) error {
		return n.updateRecord(ctx, func(rec *Record) {
			rec.commissionedAs(res)
			rec.CommissionedAt = now
			rec.commissioning = false
		})
	})
	p := r.cfg.Peers.Get(res.Address)
	if p == nil {
		//nolint:contextcheck // the peer's service resolves under the DNS-SD cache's context
		if p, err = r.cfg.Peers.AddKnownPeer(peer.Descriptor{Address: res.Address}); err != nil {
			return errors.Join(err, perr)
		}
	}
	d := p.Descriptor()
	perr = errors.Join(perr, n.saved(ctx, func(ctx context.Context) error {
		return n.updateRecord(ctx, func(rec *Record) { rec.applyPeer(d) })
	}))
	r.bindPeer(h, p) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	perr = errors.Join(perr, n.saved(ctx, func(ctx context.Context) error {
		return n.settingsSaved(ctx, n.newlyCommission(o.AutoSubscribe, o.DefaultSubscription, o.NoInitialRead))
	}))
	if o.OnboardingCode != "" {
		n.keepPairedCode(o.OnboardingCode, rec.CommissioningMode) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
	r.log.InfoContext(bctx, "matter.controller.client.registry.commissioned", slog.String("node", n.ID()), slog.String("peer", peerAddressString(res.Address)))
	fire(ctx, n, "commissioned", &n.on.commissioned, &n.all.commissioned, struct{}{})
	return errors.Join(r.startCommissioned(ctx, h, o.Progress, func() error { return r.commissionedGone(ctx, h, res.Address) }), perr)
}

// startCommissioned starts h's node after its commissioning, reported as the
// step commissioner.SubscribeStep. gone, when set, is the error of a node that
// was deleted meanwhile.
//
// The caller's cancel does not reach it, so it has a bound of its own,
// commissionedStartWait. The commissioning stands whatever becomes of it: a node
// whose first read failed or ran out of time comes up by itself
// ([Node.subscribeWithoutFirstRead]). One that did not get as far as the read,
// as a hook of the host's held its queue, is not started.
func (r *Registry) startCommissioned(ctx context.Context, h *held, progress func(context.Context, commissioner.Step), gone func() error) error {
	commissioner.SubscribeStep.Report(ctx, progress, commissioner.StepStarted, nil)
	n := h.node
	bound, cancel := clock.WithTimeoutCause(ctx, r.clock, commissionedStartWait, ErrStartOverdue)
	phase, err := commissioner.StepSucceeded, n.Start(bound)
	overdue := errors.Is(context.Cause(bound), ErrStartOverdue)
	cancel()
	if err != nil {
		phase = commissioner.StepFailed
		if overdue {
			// The text of err alone: its context's end is not the caller's.
			err = fmt.Errorf("%w: node %s, after %v: %v", ErrStartOverdue, n.ID(), commissionedStartWait, err) //nolint:errorlint // see above
		}
		if serr := n.subscribeWithoutFirstRead(ctx); serr != nil {
			err = errors.Join(err, serr)
		}
		if gone != nil && r.leavingRegistry(h) {
			err = gone()
		}
	}
	commissioner.SubscribeStep.Report(ctx, progress, phase, err)
	return err
}

// commissionedStartWait bounds the start of a node after its commissioning. The
// first read is most of it, and a device that is silent in it is no more worth
// waiting for than one that is silent in the requests before it, so it is their
// bound. A healthy device whose read takes longer loses nothing: its
// subscription reads on.
const commissionedStartWait = commissionbound.UncancelableWait

// ErrStartOverdue says that the node is commissioned and that its start, which
// no cancel of the caller's ends then, did not end in time. With a default subscription the
// node comes up by itself once its device answers, as any node whose device is
// off. The exception is a node that a hook of the host's held up, one that had
// not returned when the time was over: it is not started. Call [Node.Start] once
// the hook returned, which does nothing on a started node; the next
// [Registry.Start] starts it too.
var ErrStartOverdue = errors.New("client: the node is commissioned, and its start did not end in time")

// newlyCommission gives the node a commission's choices, which it saves with
// its settings, before the start that follows a commissioning.
func (n *Node) newlyCommission(auto AutoSubscribe, o *SubscribeOptions, noInitialRead bool) *storeWrite {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.defaultSubscription = o.clone()
	n.settings.autoSubscribe = auto.on()
	n.noInitialRead = noInitialRead
	n.newlyCommissioned = true
	return n.saveSettingsLocked()
}

// commissionedGone ends a commission whose node was deleted under it: the
// protocol peer the commissioning made goes.
func (r *Registry) commissionedGone(ctx context.Context, h *held, addr PeerAddress) error {
	r.unbindPeer(h)
	r.deletePeer(context.WithoutCancel(ctx), h.node, addr)
	return &NodeGoneError{Node: h.node.ID(), Address: addr}
}

// Decommission removes the node from its fabric and deletes it — matter.js
// ClientNode.decommission (packages/node/src/node/ClientNode.ts:200-210 at
// 2fc8945be) as the node's fabric operation: a commissioned node is
// decommissioned first (CommissioningClient.decommission,
// CommissioningClient.ts:388-492 at 2fc8945be), then the node is deleted
// (ClientNode.ts:208). A removal the peer refused, or one that was not
// confirmed, returns its error and keeps the node. After a refusal, and when
// nothing was sent to the peer, it is a commissioned node as before. After a
// RemoveFabric that went out and whose outcome is not known — the peer did
// not acknowledge it, or ctx ended before the answer — it is one with
// [Node.DecommissionUnfinished]. A node that failed to load
// is refused with its load error and nothing is erased (ClientNode.ts:175-178,
// assertNotGone); [Registry.Forget] drops it.
//
// The store learns of the removal before the device does: when it cannot
// take that note the decommission ends with [ErrStoreRefused], the device
// untouched. A host that stops from then on, before the device's answer is
// stored, finds the node again as [Node.DecommissionUnfinished]; so does one
// that closes the registry under the command. A store that fails after the
// device left does not stop the decommission; its error is returned joined
// with the delete's, when that failed too (by_design
// BD-Matter-DecommissionNote).
func (r *Registry) Decommission(ctx context.Context, n *Node) error {
	var dropped bool
	err := r.runFabricOperation(ctx, n, opDecommission, func(ctx context.Context, h *held) (err error) {
		var former *PeerAddress
		var unsaved error
		if n.IsCommissioned() {
			former, unsaved, err = r.decommission(ctx, h)
			if err != nil {
				return err
			}
		}
		dropped, err = r.deleteNode(ctx, n, former)
		if err != nil && unsaved != nil {
			return errors.Join(unsaved, err)
		}
		return err
	})
	if dropped {
		tellDeleted(ctx, n)
	}
	return err
}

// DecommissionUnfinished reports a node whose removal from the fabric began
// and whose end is not known: the host stopped while the device was told, a
// [Registry.Decommission] told the device and got no answer, or the device
// left and the node's delete failed. The node is commissioned as far as the
// registry knows and keeps its address and its peer, but [Registry.Start]
// leaves it alone. The host decides: [Registry.Decommission]
// asks the device again, [Registry.Forget] drops a node whose device is
// known to be off the fabric, and [Registry.KeepCommissioned] takes the
// removal back.
func (n *Node) DecommissionUnfinished() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.record.leaving && n.record.PeerAddress != nil && n.loadErr == nil
}

// UnfinishedDecommissions are the nodes with [Node.DecommissionUnfinished].
// A host asks once after [NewRegistry].
func (r *Registry) UnfinishedDecommissions() []*Node {
	var out []*Node
	for _, n := range r.Nodes() {
		if n.DecommissionUnfinished() {
			out = append(out, n)
		}
	}
	return out
}

// KeepCommissioned takes an unfinished decommission of n back: the node is
// an ordinary commissioned one again, which the caller starts. It does not
// ask the device. A store that refuses the change is [ErrStoreRefused] and
// the decommission stays unfinished. Without an unfinished decommission it
// does nothing.
func (r *Registry) KeepCommissioned(ctx context.Context, n *Node) error {
	return r.runFabricOperation(ctx, n, opKeepCommissioned, func(ctx context.Context, _ *held) error {
		if !n.DecommissionUnfinished() {
			return nil
		}
		err := n.noted(ctx, func(rec *Record) { rec.leaving = false })
		if err != nil {
			n.warnUnsaved(n.updateRecord(ctx, func(rec *Record) { rec.leaving = true }))
		}
		return err
	})
}

// NodeGoneError ends a commissioning that succeeded on the device while its
// node was deleted ([Registry.Erase], [Registry.Forget]): the device is on
// our fabric at Address and the registry has no node for it.
// [Registry.ForAddress] makes one, to use the device or to decommission it.
// errors.Is(err, [ErrClosed]) holds for it.
type NodeGoneError struct {
	// Node is the deleted node's local id.
	Node string
	// Address is the device's peer address.
	Address PeerAddress
}

func (e *NodeGoneError) Error() string {
	return fmt.Sprintf("%v: node %s was deleted while its device was commissioned, which is on the fabric at %s", ErrClosed, e.Node, peerAddressString(e.Address))
}

// Is reports target as [ErrClosed].
func (e *NodeGoneError) Is(target error) bool { return target == ErrClosed }

// CertificateUpdateOptions configure [Registry.UpdateOperationalCertificate]
// — matter.js CommissioningClient.OperationalCertificateUpdateOptions
// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts:931-941
// at 2fc8945be); the abort is the call's context.
type CertificateUpdateOptions struct {
	// Failsafe arms the node's fail-safe for the update, which takes in the
	// reconnect under the new certificate; 0 is
	// [commissioner.DefaultCertificateUpdateFailsafe]. 30 s to 65535 s are
	// accepted. A node with a lower MaxCumulativeFailsafeSeconds lets it run
	// out at that.
	Failsafe time.Duration
}

// UpdateOperationalCertificate renews the operational key pair and
// certificate of a commissioned node, as its fabric operation; the node stays
// who it is on the fabric.
// [commissioner.Commissioner.UpdateOperationalCertificate] runs it and
// documents the steps, the failures and what ctx ends. Mirrors matter.js
// CommissioningClient.updateOperationalCertificate
// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts:519-571
// at 2fc8945be), reached through Peers.runOperationalCertificateUpdate
// (packages/node/src/node/client/Peers.ts:630-632).
//
// A node without a peer address is [ErrNotCommissioned]. The fabric index the
// node reported at the start becomes [Record].FabricIndexOnPeer, with a
// warning when that held another one. A failed update stores it too, when its
// [*commissioner.CertificateUpdateError] carries one; the update's error is
// returned as it is, except that one of a certificate authority that could not
// save its counter is an [ErrStoreRefused] around it, and a save that fails
// beside it is logged. Another
// fabric operation of the node meanwhile is [ErrFabricOperationInProgress].
func (r *Registry) UpdateOperationalCertificate(ctx context.Context, n *Node, o CertificateUpdateOptions) error {
	return r.runFabricOperation(ctx, n, opCertificateUpdate, func(ctx context.Context, _ *held) error {
		addr, ok := n.commissionedAddress()
		if !ok {
			return fmt.Errorf("%w: %s has no operational certificate to renew", ErrNotCommissioned, n.ID())
		}
		var fabric *commissioner.Fabric
		for _, f := range r.cfg.Fabrics {
			if f.FabricIndex == addr.FabricIndex {
				fabric = f
				break
			}
		}
		if fabric == nil {
			return fmt.Errorf("%w: the certificate of %s belongs to fabric %d, which is not ours", ErrForeignFabric, n.ID(), addr.FabricIndex)
		}
		res, err := r.cfg.Commissioner.UpdateOperationalCertificate(ctx, commissioner.CertificateUpdateOptions{Address: addr, Fabric: fabric, Failsafe: o.Failsafe})
		if err != nil {
			var ue *commissioner.CertificateUpdateError
			if errors.As(err, &ue) && ue.FabricIndexOnPeer != 0 {
				n.warnUnsaved(r.storeReportedFabricIndex(ctx, n, ue.FabricIndexOnPeer))
			}
			return uncounted(n, err)
		}
		return r.storeReportedFabricIndex(ctx, n, res.FabricIndexOnPeer)
	})
}

// storeReportedFabricIndex makes fabricIndex the node's FabricIndexOnPeer,
// with a warning when another one was stored; a save failure is returned
// as [ErrNotPersisted]. Mirrors matter.js CommissioningClient
// .#storeReportedFabricIndex (CommissioningClient.ts:557-571 at 2fc8945be).
func (r *Registry) storeReportedFabricIndex(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) error {
	var known datatype.FabricIndex
	perr := n.updateRecord(ctx, func(rec *Record) {
		known = rec.FabricIndexOnPeer
		rec.FabricIndexOnPeer = fabricIndex
	})
	if known != 0 && known != fabricIndex {
		r.log.Warn("matter.controller.client.registry.fabric_index_replaced", slog.String("node", n.ID()),
			slog.Int("reported", int(fabricIndex)), slog.Int("stored", int(known)))
	}
	return perr
}

// decommission is CommissioningClient.decommission
// (CommissioningClient.ts:388-492 at 2fc8945be): without an OperationalCredentials
// cluster in the image, or without our fabric index on the peer, the
// CurrentFabricIndex is read with the cache's fabric filter (:397-417); the
// leave latch is armed before RemoveFabric goes out
// (:423-437); a non-Ok status fails whatever the leave event says
// (:442-450, :464-466); an error is a confirmed removal when the leave was
// seen or the session was lost to the removal (:451-463), here only once
// the command had gone out (removalConfirmedBy); then the peer's
// sessions are given up (:468-473) and the record's commissioning fields
// cleared — not the addresses (:475-479). It returns the former address,
// and what the store refused after the device had left (unsaved).
func (r *Registry) decommission(ctx context.Context, h *held) (former *PeerAddress, unsaved, err error) {
	n := h.node
	addr, ok := n.commissionedAddress()
	if !ok {
		return nil, nil, ErrNotCommissioned
	}
	peerName := peerAddressString(addr)
	rec := n.Record()
	oc := n.opCreds()
	current := currentFabricIndex(oc)
	if oc == nil || (rec.FabricIndexOnPeer == 0 && current == 0) {
		// The read has the cache's fabric filter (CommissioningClient.ts:406-409
		// at 2fc8945be).
		n.mu.RLock()
		noFilter := !n.s.cacheFabricFiltered()
		n.mu.RUnlock()
		rep, err := n.Read(ctx, ReadRequest{
			Attributes:     []AttributePath{{Endpoint: 0, Cluster: opCredsCluster, Attribute: opCredsAttrCurrentFabricIndex, HasEndpoint: true, HasCluster: true, HasAttribute: true}},
			NoFabricFilter: noFilter,
		})
		if err != nil {
			return nil, nil, err
		}
		if v, ok := rep.Value(0, opCredsCluster, opCredsAttrCurrentFabricIndex); ok {
			current, _ = decodeFabricIndex(v)
		}
	}
	fabricIndex := rec.FabricIndexOnPeer
	if fabricIndex == 0 {
		fabricIndex = current
	}
	if fabricIndex == 0 {
		return nil, nil, fmt.Errorf("client: removing node %s: the peer's fabric index is unknown", peerName)
	}
	latch, stop := r.watchLeave(h, fabricIndex)
	defer stop()
	r.log.DebugContext(ctx, "matter.controller.client.registry.removing_fabric", slog.String("node", n.ID()), slog.String("peer", peerName), slog.Int("fabric_index", int(fabricIndex)))
	// kept stores what the note says after an attempt that ended with err,
	// and returns err.
	kept := func(leaving bool, err error) error {
		// Also when ctx is what ended the attempt.
		bound, cancel := n.storeBound(ctx)
		defer cancel()
		// Logged only, as the decommission did not take effect, which
		// ErrNotPersisted would say. The save is made again.
		n.warnUnsaved(n.updateRecord(bound, func(rec *Record) { rec.leaving = leaving }))
		return err
	}
	noted := rec.leaving
	if err := n.noted(ctx, func(rec *Record) { rec.leaving = true }); err != nil {
		return nil, nil, kept(noted, err)
	}
	n.mu.RLock()
	out := n.requests
	n.mu.RUnlock()
	res, err := out.removeFabric(ctx, n, fabricIndex)
	if err == nil {
		nr, derr := nocResponseOf(res)
		if derr != nil {
			return nil, nil, derr // neither done nor refused: the note stays
		}
		if nr.StatusCode != operationalcredentials.NodeOperationalCertStatusOk {
			var text string
			if nr.DebugText != nil {
				text = *nr.DebugText
			}
			return nil, nil, kept(false, fmt.Errorf("client: removing node %s failed with status %d %q", peerName, nr.StatusCode, text))
		}
	} else {
		seen := latch.seen.Load()
		if !seen && !removalConfirmedBy(err) {
			var unsent *notSentError
			var refused *interaction.StatusError
			switch {
			case errors.As(err, &unsent):
				return nil, nil, kept(noted, unsent.error)
			case errors.As(err, &refused) && refused.Received:
				return nil, nil, kept(false, err)
			}
			// The command went out and nothing tells what came of it — no
			// acknowledgement, no answer before ctx ended, the registry
			// closed under it: the note stays.
			return nil, nil, err
		}
		reason := "session closed"
		if seen {
			reason = "leave event"
		}
		r.log.InfoContext(ctx, "matter.controller.client.registry.removal_confirmed_without_response", slog.String("node", n.ID()), slog.String("peer", peerName), slog.String("by", reason))
	}
	r.mu.Lock()
	h.op.left = true
	r.mu.Unlock()
	if p := n.peer(); p != nil {
		p.Disconnect(ctx, ErrPeerLeft)
	}
	unsaved = n.updateRecord(ctx, (*Record).decommissioned)
	r.log.InfoContext(ctx, "matter.controller.client.registry.decommissioned", slog.String("node", n.ID()), slog.String("formerly", peerName))
	// The cleared peer address is lifecycle.decommissioned
	// (CommissioningClient.ts:767-769).
	if n.icd != nil {
		unsaved = errors.Join(unsaved, n.icd.onDecommissioned(ctx))
	}
	fire(ctx, n, "decommissioned", &n.on.decommissioned, &n.all.decommissioned, struct{}{})
	return &addr, unsaved, nil
}

// removalConfirmedBy reports whether an error of RemoveFabric means the
// command was delivered: matter.js causedBy(PeerMessageMissingError,
// PeerLeftError, FabricRemovedError, PeerInitiatedCloseError)
// (CommissioningClient.ts:452-455 at 2fc8945be). PeerMessageMissingError and
// PeerInitiatedCloseError are client/exchange's
// [*exchange.PeerMessageMissingError] and [*exchange.PeerInitiatedCloseError];
// PeerLeftError is [ErrPeerLeft]; FabricRemovedError is [ErrFabricRemoved].
//
// A command that never went out is not confirmed by any of them
// (BD-Matter-DecommissionNote): the peer may close its session, for a reason
// of its own, before the command is sent.
func removalConfirmedBy(err error) bool {
	var unsent *notSentError
	if errors.As(err, &unsent) {
		return false
	}
	var missing *exchange.PeerMessageMissingError
	var closed *exchange.PeerInitiatedCloseError
	return errors.As(err, &missing) || errors.As(err, &closed) || errors.Is(err, ErrPeerLeft) || errors.Is(err, ErrFabricRemoved)
}

// udpAddrs is a list of addresses as the commissioner takes them.
func udpAddrs(as []NetworkAddress) []*net.UDPAddr {
	out := make([]*net.UDPAddr, 0, len(as))
	for _, a := range as {
		out = append(out, a.UDPAddr())
	}
	return out
}
