// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/clock"
	admincommdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// SetOnReassembled wires the post-Reassemble hook. The bridge calls
// the supplied closure with the freshly-assembled bridged-endpoint
// count (excluding the root and the aggregator) after every successful
// reassembly — initial Start, manual Reassemble, and any
// allowlist-driven re-build.
// Pass nil to detach. fn gets the context of the Start or the Reassemble
// that assembled the topology, without its cancellation and deadline:
// the topology is served by then, whatever fn does.
func (b *Bridge) SetOnReassembled(fn func(ctx context.Context, endpointCount int)) {
	b.mu.Lock()
	b.onReassembled = fn
	b.mu.Unlock()
}

// SetOnAttributeChange wires the attribute-change hook: fn hears every
// change a mounted cluster server reports through its
// [contract.AttributeChangeNotifier] (or its report view,
// [contract.AttributeReportNotifier]) on any endpoint, with the endpoint,
// the cluster and the change's attribute ids and origin after the
// subscriptions marked it dirty. Its [contract.Change].Values are always
// empty: a report view states none, so they would come from some servers and
// not from others. The change listeners of a server get them. It runs
// on the goroutine of the change; nil detaches. fn gets the change's
// context without its cancellation and deadline: a controller request's
// for a change a write or a command made, the host's for one it set,
// the run's values for one a timer made.
func (b *Bridge) SetOnAttributeChange(fn func(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change)) {
	if fn == nil {
		b.onAttributeChange.Store(nil)
		return
	}
	b.onAttributeChange.Store(&fn)
}

// SetOnEvent wires the event hook: fn hears every event a cluster server
// emits ([Bridge.EmitEvent]) with the record [Bridge.EventLog] holds — its
// number, priority, path, timestamp and payload — after the log recorded
// it and the subscriptions were told. It runs on the emitter's goroutine,
// outside the bridge's locks; nil detaches. fn gets the emitting work's
// context without its cancellation and deadline ([Bridge.EmitEvent]).
func (b *Bridge) SetOnEvent(fn func(ctx context.Context, rec im.EventRecord)) {
	if fn == nil {
		b.onEvent.Store(nil)
		return
	}
	b.onEvent.Store(&fn)
}

// hookContext is the context a host hook of a change or an event gets:
// ctx without its cancellation and deadline; a nil one, and the context
// of a change no request caused (internal/hostcall.NoRequest), as the
// run's values. The module's own work beside the hook never reads it.
func (b *Bridge) hookContext(ctx context.Context) context.Context {
	if ctx == nil || hostcall.IsNoRequest(ctx) {
		return b.runValues()
	}
	return context.WithoutCancel(ctx)
}

// matterEndpointReceiver is the optional capability a cluster server
// implements to learn the endpoint id it lives on
// ([contract.EndpointReceiver]).
type matterEndpointReceiver = contract.EndpointReceiver

// matterSwitchSubscribable is [contract.SwitchGestureSource]: the port is
// the contract's, so the host's method set and the bridge's assertion
// name the same parameter type (an interface re-declared here could never
// be satisfied, and no press would reach a commissioner — no compile
// error, no runtime error). The returned closure is retained in
// [changeWiring.switchUnsubscribers] and drained on the next reassemble.
type matterSwitchSubscribable = contract.SwitchGestureSource

// matterSwitchPositionReporter is [contract.SwitchPositionSource], for the
// reason [matterSwitchSubscribable] gives; its closure is drained the same
// way.
type matterSwitchPositionReporter = contract.SwitchPositionSource

// SetOnFabricRemoved wires the post-RemoveFabric hook, nil-safe. Used by the daemon's
// WS-event publisher; the operational + subscription manager
// cleanup runs separately on [core.OperationalCredentials.OnFabricRemoved].
// The servers' listeners hear what was dropped with the fabric after fn: fn
// returns soon and does not wait for one of them.
func (b *Bridge) SetOnFabricRemoved(fn func(fabricIndex datatype.FabricIndex)) {
	b.mu.Lock()
	b.onFabricRemoved = fn
	b.mu.Unlock()
}

// AttachACLLister wires the Matter ACL source the IM dispatcher enforces
// against (Matter §9.10), a port [Bridge.Start] requires
// ([ErrACLListerMissing]). Production daemons must pass a store-backed
// lister — core.StoredACL over the store the AccessControl server writes,
// which lists the entries as contract.ACLEntry values — so operational
// (CASE) reads / writes / invokes are gated by the AccessControl cluster's
// stored entries; without
// one the dispatcher's CheckACL denies every operational request, so a
// bridge left unwired answers nothing rather than answering everything. The
// lister is applied to the dispatcher Start builds and to every one a
// [Reassemble] builds. From Start on the lister is fixed: the call returns
// [ErrRequiredPortFixed] and changes nothing.
//
// A setup that means to run without stored entries passes
// [endpoint.UnenforcedACL].
func (b *Bridge) AttachACLLister(l endpoint.ACLLister) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	if b.requiredPortFixedLocked() {
		b.mu.Unlock()
		return ErrRequiredPortFixed
	}
	if isNilPort(l) {
		l = nil
	}
	b.aclLister = l
	// The live dispatcher too (nil before the first assembly): before, a
	// lister replaced on a running bridge waited for a Reassemble that a
	// node with a fixed set of devices never runs.
	b.dispatcher.SetACLLister(l)
	b.mu.Unlock()
	return nil
}

// AttachAuxiliaryACL wires the auxiliary access control entries of the
// AccessControl cluster's Auxiliary feature into the dispatcher's access
// check: a group message is then evaluated against the stored entries plus
// the auxiliary ones, and a Group entry without targets no longer reaches
// endpoint 0. Pass the *groups.Manager the Groupcast server was built
// with — the server turns the feature on in AccessControl, this port makes
// the dispatcher enforce what that cluster reports. Applied at once to
// the dispatcher of a running bridge and to every one a [Reassemble]
// builds. nil (the default) keeps the feature off in the
// dispatcher: a Groupcast auxiliary grant is then not honoured, so group
// commands relying on it are dropped — fails closed, silently, since a
// group message is never answered. Mirrors matter.js AccessControlServer
// #applyFabricAcl, which installs a fabric's real entries followed by its
// auxiliary ones and sets FabricAccessControl.auxiliaryFeatureEnabled
// (packages/node/src/behaviors/access-control/AccessControlServer.ts:463-473
// at 2fc8945be).
func (b *Bridge) AttachAuxiliaryACL(src endpoint.AuxiliaryACLLister) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.auxACL = src
	b.dispatcher.SetAuxiliaryACL(src)
	b.mu.Unlock()
}

// Clock is the bridge's time source ([Config.Clock], or [clock.System]).
func (b *Bridge) Clock() clock.Clock { return b.clk() }

// clk is the bridge's clock; [clock.System] for a Bridge not built by
// [New] (white-box tests).
func (b *Bridge) clk() clock.Clock { return clock.Or(b.clock) }

// AttachCommissioningWindow attaches the bridge-side [CommissioningWindow]
// tracker: [Bridge.CommissioningWindow] hands it back, the bridge becomes
// its session owner (a revoke closes the PASE sessions), its state changes
// reach the subscribers of AdministratorCommissioning's WindowStatus,
// AdminFabricIndex and AdminVendorId, and it is wired into the root's
// GeneralCommissioning: the bridge's CommissioningSessions port reads the
// window attached when the server asks. Callers must also attach the
// AdministratorCommissioning cluster server (with the window as its
// WindowController) to the root endpoint via [AttachRootClusters], and
// drive the mDNS side through [Bridge.AnnounceCommissioning] /
// [Bridge.WithdrawCommissioning], which take their parameters as
// arguments rather than from this tracker.
//
// The window is attached once, as GeneralCommissioning's
// CommissioningSessions port is: the same window again is a no-op that
// touches nothing, another window — or nil — is refused
// ([ErrCommissioningWindowAttached], [ErrNilCommissioningWindow]) and the
// first stays. So is a window with a [PaseAcceptorSource] while the host's
// standing acceptor is attached ([ErrStandingPaseAcceptor]). From [Bridge.Start] on every call returns
// [ErrRequiredPortFixed] and changes nothing. So no caller that reaches
// the bridge replaces or detaches the window GeneralCommissioning's
// CASE-steal guard, the end of the window after CommissioningComplete,
// the attempt count and AdministratorCommissioning read, and a refused call never takes the session
// owner from the window attached already.
func (b *Bridge) AttachCommissioningWindow(w *CommissioningWindow) error {
	b.mu.RLock()
	fixed := b.requiredPortFixedLocked()
	attached := b.commissioningWindow
	b.mu.RUnlock()
	switch {
	case fixed:
		return ErrRequiredPortFixed
	case w == nil:
		return ErrNilCommissioningWindow
	case attached == w:
		return nil
	case attached != nil:
		return ErrCommissioningWindowAttached
	}
	// Wire the window before it is published, so no reader of the bridge
	// sees it without its clock, logger and session owner. A call that
	// loses the claim below undoes this only on a window that is not the
	// attached one, as read under the lock.
	w.SetClock(b.clk())
	w.setLogger(b.logger)
	// The bridge owns the sessions: a revoke of its window closes the
	// PASE sessions, whether or not the host wired a [PaseSessionCloser]
	// (pase_close.go).
	w.setSessionOwner(b.closePASESessionsOnRevoke, b.closePASESessionsOf)
	w.setAcceptorSlot(b.setPaseAcceptor, b.sc.hasStandingPase)
	// A window that opens, times out, is revoked or ends with a
	// commissioning changes WindowStatus, AdminFabricIndex and
	// AdminVendorId; subscribers learn of it like of any attribute change
	// (matter.js AdministratorCommissioningServer sets the state, whose
	// $Changed reports it). TC-CADMIN-1.3 step 9 waits for WindowStatus to
	// fall back to WindowNotOpen on its subscription.
	w.setStateChanged(func() {
		mgr := b.subscriptionManagerLocked()
		if mgr == nil {
			return
		}
		for _, attr := range []uint32{0x0000, 0x0001, 0x0002} {
			mgr.OnAttributeChanged(im.ConcreteAttributePath{
				Endpoint: 0, Cluster: admincommdef.ClusterID, Attribute: datatype.AttributeID(attr),
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
			})
		}
	})
	b.mu.Lock()
	// same is read under the lock: a concurrent attach of this window may
	// have won since the check above, and Start may have fixed the ports
	// after it. The window is then the attached one, and its wiring stays,
	// whichever error the call returns.
	same := b.commissioningWindow == w
	var err error
	switch {
	case b.requiredPortFixedLocked():
		err = ErrRequiredPortFixed // Start began since the check above
	case same:
		// A concurrent attach of the same window won: nothing to undo.
		b.mu.Unlock()
		return nil
	case b.commissioningWindow != nil:
		err = ErrCommissioningWindowAttached
	case w.ownsAcceptor() && b.sc.hasStandingPase():
		err = ErrStandingPaseAcceptor
	default:
		b.commissioningWindow = w
		b.gate.setAttemptWindow(w)
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	if same {
		// Refused only because Start fixed the ports after this window was
		// attached: it keeps the bridge as its session owner.
		return err
	}
	// w is not the attached window: undo the wiring on it alone.
	w.setSessionOwner(nil, nil)
	w.setAcceptorSlot(nil, nil)
	w.setStateChanged(nil)
	return err
}

// CommissioningWindow returns the attached window tracker or nil
// when none was wired. Useful for tests + the daemon's
// AdministratorCommissioning cluster construction.
func (b *Bridge) CommissioningWindow() *CommissioningWindow {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.commissioningWindow
}

// AttachDiagnosticEvents wires the ring the bridge records pairing and
// session moments into. Passing nil detaches it.
//
// Safe to call while the bridge serves: the receive path loads the ring
// atomically, and a nil ring drops the record rather than panicking, so a
// datagram in flight during an attach or a detach either records into the
// old ring or into the new one.
func (b *Bridge) AttachDiagnosticEvents(ring *diagevent.Ring) {
	if b == nil {
		return
	}
	b.diagEvents.Store(ring)
}

// DiagnosticEvents returns the recorded trace, newest first. Empty when
// no ring is attached.
func (b *Bridge) DiagnosticEvents() []diagevent.Event {
	return b.diagRing().Snapshot()
}

// diagRing loads the attached diagnostics ring. A nil result is usable —
// every [diagevent.Ring] method tolerates a nil receiver — so callers on
// the receive path record unconditionally.
func (b *Bridge) diagRing() *diagevent.Ring {
	return b.diagEvents.Load()
}
