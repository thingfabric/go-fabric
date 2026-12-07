// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/core"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// generalCommissioningClusterID is the GeneralCommissioning cluster.
const generalCommissioningClusterID datatype.ClusterID = 0x0030

// failSafeSessionsClosed is the root's GeneralCommissioning's session
// closer ([contract.GeneralCommissioningServer]): it clears every PASE session open
// now, the ones AddNOC adopted onto a fabric included — the fail-safe
// ended without a CommissioningComplete, and what it covered is rolled
// back — and names them, so an arm for a PASE session opened after the
// close is not refused (review II, R2-P2-comm-11). Inside an interaction
// that arrived on one of those PASE sessions (ctx is the command's context
// — ArmFailSafe with expiry 0 or RevokeCommissioning over the PASE
// session) the sessions close once its response is out; otherwise — a
// command over CASE, or the fail-safe's timer, whose context belongs to an
// interaction long answered — at once. Needs a [SessionRegistry] that
// lists its sessions (the operational manager does); without one it
// closes nothing.
//
// Mirrors matter.js packages/protocol/src/common/FailsafeContext.ts:281-283
// at db91886c (rollback, step 1: "Terminate any open PASE secure session by
// clearing any associated Secure Session Context at the Server" →
// closePaseSession with the current exchange).
//
// The closer runs on every end of the fail-safe without commissioning —
// its timer, ArmFailSafe with expiry 0, an expiry by RevokeCommissioning,
// the removal of its fabric — and never on CommissioningComplete. Such an
// end is a failed commissioning attempt of the window the fail-safe was
// armed in, when that window is still open; one armed with no window open,
// or whose window closed or was replaced since, is not counted. Mirrors
// matter.js packages/protocol/src/protocol/DeviceCommissioner.ts:160-174 at
// b25ed960 (beginTimed: the window captured at the context's start, counted
// when the context is destroyed) and :181-184 (#countFailedAttempt returns
// when `this.#window !== window`). A successful commissioning is excluded by
// order there (FailsafeContext.ts:152 emits commissioned, which closes the
// window, before :159 closes the context); here the closer does not run on
// that path at all.
func (b *Bridge) failSafeSessionsClosed(ctx context.Context) []datatype.SessionID {
	closed := b.closePASESessions(ctx, nil)
	if armedIn := b.failSafeWindow.Swap(0); armedIn != 0 {
		if w := b.attemptWindow.Load(); w != nil {
			if generation, open := w.windowGeneration(); open && generation == armedIn {
				b.recordFailedAttempt(attemptFailSafeEnded)
			}
		}
	}
	return closed
}

// trackFailSafeAttempt is the root's GeneralCommissioning's attempt tracker
// (contract.CommissioningSessions.TrackFailSafeAttempt): when a fail-safe
// context starts it records the window open now (none: 0), and when the
// server closes it forgets the record, so the fail-safe the node's stop
// expires counts for no window — matter.js closes the window before the
// fail-safe at shutdown (DeviceCommissioner.ts:361-374 at db91886c). It runs
// under the server's lock and takes no lock of the bridge's.
func (b *Bridge) trackFailSafeAttempt(_ context.Context, started bool) {
	var armedIn uint64
	if started {
		if w := b.attemptWindow.Load(); w != nil {
			if generation, open := w.windowGeneration(); open {
				armedIn = generation
			}
		}
	}
	b.failSafeWindow.Store(armedIn)
}

// rootGeneralCommissioning returns the servers of GeneralCommissioning
// among servers, each through its [contract.GeneralCommissioningServer]
// capability — the root's server or a host's own alike. It fails closed:
// a server of the cluster without the capability is an error, before
// anything is wired. Before, the fail-safe's close was the host's call
// from its fail-safe-expiry hook (review II, R2-P0-sec-A03, owner
// decision 9), and the window's end and the completion's close reached
// only a *core.GeneralCommissioning; a host's own server without them left
// the PASE sessions or the window open (review of PR A, R2).
func rootGeneralCommissioning(servers []contract.ClusterServer) ([]contract.GeneralCommissioningServer, error) {
	var out []contract.GeneralCommissioningServer
	for _, s := range servers {
		if s.MatterDescribe().ID != generalCommissioningClusterID {
			continue
		}
		gc, ok := s.(contract.GeneralCommissioningServer)
		if !ok {
			return nil, fmt.Errorf("bridge: the root's GeneralCommissioning server %T lacks contract.GeneralCommissioningServer: it could not close the PASE sessions when a commissioning ends", s)
		}
		out = append(out, gc)
	}
	return out, nil
}

// commissioningSessions is the bridge's [contract.CommissioningSessions]
// port: it clears the PASE sessions when a fail-safe ends without
// commissioning and counts that end as a failed commissioning attempt
// ([Bridge.failSafeSessionsClosed] with [Bridge.trackFailSafeAttempt]),
// ends the attached commissioning window after a CommissioningComplete
// and says whether it is open — the window read when asked, so the order
// of [Bridge.AttachRootClusters] and [Bridge.AttachCommissioningWindow]
// does not matter — and clears the PASE sessions when a
// CommissioningComplete succeeds
// ([Bridge.closePASESessionsOnCommissioningComplete]). Values for the same
// bridge are equal, so attaching it again is a no-op.
type commissioningSessions struct{ b *Bridge }

func (p commissioningSessions) CloseFailSafeSessions(ctx context.Context) []datatype.SessionID {
	return p.b.failSafeSessionsClosed(ctx)
}

func (p commissioningSessions) TrackFailSafeAttempt(ctx context.Context, started bool) {
	p.b.trackFailSafeAttempt(ctx, started)
}

// EndCommissioning ends the window after a successful
// CommissioningComplete, as matter.js DeviceCommissioner does on
// failsafeContext.commissioned (DeviceCommissioner.ts:164 at db91886c).
func (p commissioningSessions) EndCommissioning() {
	if w := p.b.attemptWindow.Load(); w != nil {
		w.EndCommissioning()
	}
}

// CommissioningWindowOpen: ArmFailSafe over CASE answers
// BusyWithOtherAdmin while a window is open and the fail-safe is not
// armed — matter.js GeneralCommissioningServer.#armFailSafe consults
// commissioner.windowStatus (GeneralCommissioningServer.ts:82-88 at
// db91886c; introduced by 9397828d, #4602). It reads the window
// without the bridge's lock: the server asks under its own.
func (p commissioningSessions) CommissioningWindowOpen() bool {
	w := p.b.attemptWindow.Load()
	return w != nil && w.IsOpen()
}

func (p commissioningSessions) CloseCommissioningSessions() {
	p.b.closePASESessionsOnCommissioningComplete()
}

// attachGeneralCommissioning attaches the bridge's port
// ([commissioningSessions]) to each of the root's GeneralCommissioning
// servers. A server that holds another port already refuses it, and the
// error is returned: the root is not attached.
func (b *Bridge) attachGeneralCommissioning(servers []contract.GeneralCommissioningServer) error {
	for _, gc := range servers {
		if err := gc.AttachCommissioningSessions(commissioningSessions{b}); err != nil {
			return fmt.Errorf("bridge: the root's GeneralCommissioning server: %w", err)
		}
	}
	return nil
}

// AdminEntrySource is the capability of an OperationalCredentials server
// the bridge wires on the root: AddNOC runs the registered callbacks with
// the default Administer entry it installed for CaseAdminSubject. A
// registration adds to the others and is removed only by its stop.
type AdminEntrySource interface {
	OnAdminEntryInstalled(fn func(entry store.ACLEntry)) (stop func())
}

// AdminEntryReporter is the capability of an AccessControl server the
// bridge wires on the root: it reports the entry AddNOC installed as an
// ACL change (DataVersion and AccessControlEntryChanged), as matter.js's
// AccessControlServer does for the entry it adds on fabric creation, and
// settles what the fabric index owes before the new fabric uses it.
//
// Both capabilities name store.ACLEntry, which package contract cannot
// import, so they are the bridge's ports rather than contract's.
type AdminEntryReporter interface {
	NotifyAdminEntryInstalled(entry store.ACLEntry)
}

// rootAdminEntryLink finds the root's OperationalCredentials and
// AccessControl through [AdminEntrySource] and [AdminEntryReporter] — the
// root's servers or a host's own alike — and returns what connects them
// ([AdminEntrySource.OnAdminEntryInstalled] with
// [AdminEntryReporter.NotifyAdminEntryInstalled]) and returns the
// registration's stop, wiring nothing itself.
// It fails closed: with both clusters served, a server lacking its
// capability is an error, because without the link the ACL change is
// never reported and what the fabric index owes is not settled before the
// new fabric uses it. With either cluster absent there is nothing to
// connect, and the result is nil.
func rootAdminEntryLink(servers []contract.ClusterServer) (connect func() (stop func()), err error) {
	var source contract.ClusterServer
	var reporter contract.ClusterServer
	for _, s := range servers {
		switch s.MatterDescribe().ID {
		case opcredsdef.ClusterID:
			source = s
		case acdef.ClusterID:
			reporter = s
		}
	}
	if source == nil || reporter == nil {
		return nil, nil
	}
	src, ok := source.(AdminEntrySource)
	if !ok {
		return nil, fmt.Errorf("bridge: the root's OperationalCredentials server %T lacks bridge.AdminEntrySource: the Administer entry AddNOC installs would never be reported", source)
	}
	rep, ok := reporter.(AdminEntryReporter)
	if !ok {
		return nil, fmt.Errorf("bridge: the root's AccessControl server %T lacks bridge.AdminEntryReporter: the Administer entry AddNOC installs would never be reported", reporter)
	}
	return func() func() { return src.OnAdminEntryInstalled(rep.NotifyAdminEntryInstalled) }, nil
}

// notifySessionsClosing sends a CloseSession on each of ids that is still
// live and that the bridge has a route for ([Bridge.sendCloseSessionReport],
// best-effort); one without either closes silently.
func (b *Bridge) notifySessionsClosing(ids []datatype.SessionID) {
	if len(ids) == 0 {
		return
	}
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if lookup == nil {
		return
	}
	for _, sid := range ids {
		if sess, live := lookup.Lookup(sid); live && sess != nil {
			b.sendCloseSessionReport(sid, sess)
		}
	}
}

// closePASESessionsOnCommissioningComplete clears the PASE sessions open
// now — the one AddNOC adopted onto the fabric included — when the root's
// GeneralCommissioning completed a CommissioningComplete (Matter
// §11.10.6.6 step 4): the server calls it as the completion's session
// closer the bridge wired ([contract.GeneralCommissioningServer]) inside
// its handling, before the response goes out — at once and silently (no CloseSession). The
// response cannot need the PASE session: the command is CASE-only
// (cluster/core/general_commissioning.go refuses it over PASE and closes
// nothing). The session is marked closed with no timer on the path
// (matter.js packages/protocol/src/session/NodeSession.ts:450-453,
// Session.ts:331-344, NodeSession.ts:485-504 at db91886c). Before, the
// bridge closed after the response plus a 100 ms grace, inside which a
// request on the PASE session was still served with the commissioning
// channel's implicit Administer grant.
//
// It logs the ids it closes (matter.session.pase_close,
// reason=commissioning_complete) as they close: the line a test harness
// reads for "Commissioning channel … is terminated" (TC-DD-3.5 step 15),
// where matter.js logs "Session ended" for the PASE session and chip
// "Released - Type:1 LSID" (matter.js
// support/chip-testing/test/cert/TC-DD-3.5.test.ts:71-74 at db021da0).
func (b *Bridge) closePASESessionsOnCommissioningComplete() {
	closeNow, ids := b.paseSessionsCloser()
	if closeNow == nil {
		return
	}
	named := make([]string, len(ids))
	for i, id := range ids {
		named[i] = strconv.Itoa(int(id))
	}
	b.logger.Info("matter.session.pase_close",
		slog.String("reason", "commissioning_complete"),
		slog.String("ids", strings.Join(named, ",")))
	closeNow()
}

// closePASESessions clears the PASE sessions open now, including the ones
// AddNOC adopted onto a fabric (they stay PASE sessions,
// operational.Manager.AdoptFabricIndex), once the response of the
// interaction ctx belongs to has been sent when that interaction arrived
// on one of them, and at once otherwise: over another session (a CASE
// session), with no interaction, or after its response. The sessions are
// named when this is called and closed by id: a PASE session a new
// commissioning establishes before the response is out is not this
// fail-safe context's and stays (matter.js closes the PASE session it
// finds when the hook runs, FailsafeContext.ts:191-196 at db91886c,
// closePaseSession). closing, when set, runs with the named ids just
// before they close. It returns the named ids.
//
// The deferral is matter.js's force close with the current exchange:
// packages/protocol/src/common/FailsafeContext.ts:283 at db91886c
// (rollback → closePaseSession with currentExchange) reaches
// packages/protocol/src/session/Session.ts:336-342 at db91886c
// (initiateForceClose: deferredClose only for the current exchange among
// the PASE session's own exchanges, the others closed), and
// Session.ts:315-317 at db91886c holds the close only then. matter.js tests whether
// the command's exchange is one of the PASE session's own; here that is
// whether the interaction's session id is one of the named ids — exact,
// not "is PASE":
// two PASE sessions coexist while a closing one admits a new handshake
// ([Bridge.paseSessionExists]). Before, the close waited for the response
// of a command over CASE as well, and a request on the PASE session in
// that window was served with the commissioning channel's implicit
// Administer grant (F-b25ed960-54).
func (b *Bridge) closePASESessions(ctx context.Context, closing func(ids []datatype.SessionID)) []datatype.SessionID {
	closeNow, ids := b.paseSessionsCloser()
	if closeNow == nil {
		return nil
	}
	if closing != nil {
		closeIDs := closeNow
		closeNow = func() {
			closing(ids)
			closeIDs()
		}
	}
	invoking := core.InvokeSessionIDFromContext(ctx)
	if !slices.Contains(ids, invoking) || !im.DeferAfterResponse(ctx, closeNow) {
		closeNow()
	}
	return ids
}

// listPASESessions names the PASE sessions open now, those whose graceful
// close is deferred left out: they are closing, and a close finds only a
// PASE session that is not — matter.js's getPaseSession skips a closing
// session (packages/protocol/src/session/SessionManager.ts:660-664 at
// db91886c), so neither the fail-safe's rollback nor CommissioningComplete
// force-closes a session a revoke closes gracefully, and a second revoke
// does not close it again (Session.ts:305-307 at db91886c). Empty without
// a [SessionRegistry].
func (b *Bridge) listPASESessions() []datatype.SessionID {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return nil
	}
	var ids []datatype.SessionID
	for _, s := range reg.Sessions() {
		if s.IsPASE && !b.paseCloseDeferred(s.SessionID) {
			ids = append(ids, s.SessionID)
		}
	}
	return ids
}

// paseSessionsCloser names the PASE sessions open now
// ([Bridge.listPASESessions]) and returns what closes exactly those, by
// id, with the ids; nil when there is none, or without a
// [SessionRegistry].
func (b *Bridge) paseSessionsCloser() (closeNow func(), ids []datatype.SessionID) {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	ids = b.listPASESessions()
	if len(ids) == 0 {
		return nil, nil
	}
	// Named for closing, the sessions are closing: no new PASE exchange
	// waits for the response their close follows ([Bridge.paseSessionExists]).
	b.mu.Lock()
	if b.paseClosing == nil {
		b.paseClosing = make(map[datatype.SessionID]struct{})
	}
	for _, id := range ids {
		b.paseClosing[id] = struct{}{}
	}
	b.mu.Unlock()
	return func() {
		for _, id := range ids {
			_ = reg.Close(id) // gone already: nothing to clear
		}
		b.mu.Lock()
		for _, id := range ids {
			delete(b.paseClosing, id)
		}
		b.mu.Unlock()
	}, ids
}
