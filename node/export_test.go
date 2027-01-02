// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"sync"
	"time"

	jointfabricadministrator "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/operational"
)

// WiFiLeaveTimeout is how long a factory reset waits for the radio.
const WiFiLeaveTimeout = wifiLeaveTimeout

// SetGroupSendAddr makes n's Start bind its group send socket at addr.
func SetGroupSendAddr(n *Node, addr string) { n.groupSendAddr = addr }

// SetAfterFailedReassembly runs f in a batch whose reassembly failed,
// before its work is parked.
func SetAfterFailedReassembly(a *Aggregator, f func()) { a.afterFailedReassembly = f }

// Reassemble reassembles the running node, as a batch does.
func Reassemble(ctx context.Context, a *Aggregator) error { return a.reassemble(ctx) }

// RemoveFabricBindings is the node's removal of a fabric's server state —
// its Binding entries among it — what OperationalCredentials' RemoveFabric
// runs first (fabricRemoved → dropFabricState).
func RemoveFabricBindings(n *Node, fabricIndex datatype.FabricIndex) {
	n.dropFabricState(context.Background(), fabricIndex)
}

// CommissionerReachSign drives the commissioner reach's
// SignVIDVerification of the node nodeID of fabric fabricIndex over n's
// client stack and returns the attestation challenges of every session the
// node holds to that peer once it returned, beside its own result.
func CommissionerReachSign(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID, signFabric uint8, clientChallenge []byte) (challenge []byte, sessions [][]byte, err error) {
	r := commissionerReach{n: n}
	_, challenge, err = r.SignVIDVerification(ctx, jointfabricadministrator.Peer{FabricIndex: fabricIndex, NodeID: nodeID}, datatype.FabricIndex(signFabric), clientChallenge)
	if pr, perr := n.connectedPeer(ctx, fabricIndex, nodeID); perr == nil {
		for _, s := range pr.Sessions() {
			sessions = append(sessions, s.AttestationChallenge())
		}
	}
	return challenge, sessions, err
}

// Reassemblies is the number of reassemblies the Aggregator completed.
func Reassemblies(a *Aggregator) int64 { return a.reassemblies.Load() }

// CommissionerReachReports drives the commissioner reach's reads of the
// node nodeID of fabric fabricIndex over n's client stack — its
// ReadAdministratorFabricIndex on adminEndpoint, ReadFabrics,
// ReadTrustedRootCertificates and ReadNOCs, in that order — and returns
// the report each received, with each read's error.
func CommissionerReachReports(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID, adminEndpoint uint16) (reports []*interaction.Report, errs []error) {
	r := commissionerReach{n: n, observe: func(rep *interaction.Report) { reports = append(reports, rep) }}
	p := jointfabricadministrator.Peer{FabricIndex: fabricIndex, NodeID: nodeID}
	_, _, err := r.ReadAdministratorFabricIndex(ctx, p, datatype.EndpointNumber(adminEndpoint))
	errs = append(errs, err)
	_, err = r.ReadFabrics(ctx, p)
	errs = append(errs, err)
	_, err = r.ReadTrustedRootCertificates(ctx, p)
	errs = append(errs, err)
	_, err = r.ReadNOCs(ctx, p)
	errs = append(errs, err)
	return reports, errs
}

// OnReopenCheck makes fn hear each check of a reopen after the last
// fabric's removal that left the own window closed, with whether a
// fail-safe was armed and how many sessions were active. It is set before
// the removal that starts the reopen.
func OnReopenCheck(n *Node, fn func(armed bool, sessions int)) { n.reopenChecked = fn }

// The fail-safe hooks a test can leave unwired (WithoutFailSafeHooks):
// CommissioningComplete's commit, a fresh fail-safe's start and the
// fail-safe's expiry, the three paths that clear OperationalCredentials'
// pending state.
const (
	FailSafeHookCommit   = failSafeHookCommit
	FailSafeHookStarting = failSafeHookStarting
	FailSafeHookExpiry   = failSafeHookExpiry
)

// WithoutFailSafeHooks makes the node built from cfg leave hooks unwired.
func WithoutFailSafeHooks(cfg *Config, hooks failSafeHooks) { cfg.withoutFailSafeHooks = hooks }

// FailSafeHooksForTest is the set WithoutFailSafeHooks takes.
type FailSafeHooksForTest = failSafeHooks

// FailSafeOf is the control of the root's fail-safe, which the node's role
// holds (failSafeRole).
func FailSafeOf(root *RootClusters) *mattercore.FailSafeControl { return root.failSafe }

// ReopenPending reports whether a reopen after the last fabric's removal
// waits for the node to become idle (reopenWhenIdle).
func ReopenPending(n *Node) bool { return n.reopenPending.Load() }

// HasCASEIdentity reports whether the node answers CASE for fabricIndex.
func HasCASEIdentity(n *Node, fabricIndex datatype.FabricIndex) bool {
	_, ok := n.caseIDs.forFabric(fabricIndex)
	return ok
}

// FabricUpdated runs the node's UpdateNOC hook for fabricIndex
// (OperationalCredentials' OnFabricUpdated → fabricUpdated).
func FabricUpdated(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) {
	n.fabricUpdated(ctx, fabricIndex)
}

// BeforeStartBindingSync makes fn run in Start's attach of the Binding
// servers, after reassemblies began to sync and before Start's own sync.
func BeforeStartBindingSync(n *Node, fn func()) { n.bindSync.testBeforeStartSync = fn }

// AttachedBindings is the endpoints whose Binding server the binding
// manager listens to.
func AttachedBindings(n *Node) []datatype.EndpointNumber { return n.bindings.Attached() }

// FloodCallbacks queues k no-op callbacks on n's callback queue, as k
// ObserveAsync deliveries would.
func FloodCallbacks(n *Node, k int) {
	for range k {
		n.callbacks.Enqueue(context.Background(), func(context.Context) {})
	}
}

// CallbacksDropped is the number of callbacks n's queue dropped at its
// bound.
func CallbacksDropped(n *Node) uint64 { return n.callbacks.Dropped() }

// RollBackCredentials runs OperationalCredentials' part of the fail-safe's
// expiry through the node's control (FailSafeControl.RollBackCredentials),
// as the role does, for the tests that roll the pending state back without
// arming a fail-safe.
func RollBackCredentials(ctx context.Context, n *Node, fabricIndex datatype.FabricIndex) {
	n.root.failSafe.RollBackCredentials(ctx, fabricIndex)
}

// RecordDiagnostic records e in n's diagnostic ring, the log DiagnosticLogs
// serves.
func RecordDiagnostic(n *Node, e DiagnosticEvent) { n.diagRing.Record(context.Background(), e) }

// PairSignal hands e to n's pairing recorder, as the bridge and the core
// servers do.
func PairSignal(n *Node, e pairsignal.Event) { n.pairRec.signal(e) }

// PairCASEOpened and PairSubscribed report a CASE session and a
// subscription on fabric to n's pairing recorder, as sessionEvents does.
func PairCASEOpened(n *Node, fabric uint8) { n.pairRec.caseOpened(fabric) }

// PairSubscribed: see PairCASEOpened.
func PairSubscribed(n *Node, fabric uint8) { n.pairRec.subscribed(fabric) }

// PairFlush waits for the pairing recorder's queue to run what it holds.
func PairFlush(n *Node) {
	done := make(chan struct{})
	n.pairRec.queue.run(func() { close(done) })
	<-done
}

// PairRestarted runs the recorder's restart check, as New does at a start.
func PairRestarted(n *Node) { n.pairRec.restarted(context.Background()) }

// PairLog logs msg at Debug through n's logger, which the pairing
// recorder's capture wraps.
func PairLog(n *Node, msg string) { n.logger.Debug(msg) }

// ReachMDNSEvent hands the reachability recorder a responder event, as
// the node's own responder does.
func ReachMDNSEvent(n *Node, e mdns.ResponderEvent) { n.reachRec.mdnsEvent(e) }

// SubscriptionRecorded reports whether the reachability and the
// composition recorder hold subscription id. The device records it once
// its SubscribeResponse went out, so the subscriber may know it earlier.
func SubscriptionRecorded(n *Node, id uint32) bool {
	n.reachRec.mu.Lock()
	_, reach := n.reachRec.subs[id]
	n.reachRec.mu.Unlock()
	n.compRec.mu.Lock()
	defer n.compRec.mu.Unlock()
	_, comp := n.compRec.subs[id]
	return reach && comp
}

// ReachEvicted hands the reachability recorder a session table eviction.
func ReachEvicted(n *Node, id datatype.SessionID, cause operational.EvictionCause) {
	n.reachRec.evicted(id, cause)
}

// ReachSessionClosed hands the reachability recorder a session's close.
func ReachSessionClosed(n *Node, info SessionInfo) { n.reachRec.sessionClosed(info) }

// HoldCommandQueue holds n's command recorder's queue until release is
// called: signals handed to it meanwhile wait, as on a slow machine.
func HoldCommandQueue(n *Node) (release func()) {
	ch := make(chan struct{})
	n.cmdRec.queue.run(func() { <-ch })
	return sync.OnceFunc(func() { close(ch) })
}

// CommandSignal hands e to n's command recorder, as the bridge does.
func CommandSignal(n *Node, e pairsignal.Event) { n.cmdRec.signal(e) }

// CommandBudget is the controller's budget n's command recorder judges a
// handler by, for a controller that stated peerActive for its session.
func CommandBudget(n *Node, peerActive time.Duration) time.Duration {
	return n.cmdRec.budget(peerActive)
}

// CompositionSignal hands e to n's composition recorder, as the bridge
// does.
func CompositionSignal(n *Node, e pairsignal.Event) { n.compRec.signal(e) }

// SettleOTAReports waits until the signals n's OTA recorder queued
// before the call have run, ctx ends or the recorder stops.
func SettleOTAReports(ctx context.Context, n *Node) { n.otaRec.queue.settle(ctx) }

// CommandWatches is how many target attributes n's command recorder
// watches, once the signals before the call ran.
func CommandWatches(ctx context.Context, n *Node) int {
	n.cmdRec.queue.settle(ctx)
	n.cmdRec.mu.Lock()
	defer n.cmdRec.mu.Unlock()
	return len(n.cmdRec.watches)
}

// SetServerCloseBudget has a's reassemblies wait d for the servers they take off the
// wire.
func SetServerCloseBudget(a *Aggregator, d time.Duration) { a.closeBudget = d }

// ResumesFrom reports whether a peer that presents id resumes its session.
func ResumesFrom(n *Node, id []byte) bool {
	l := n.caseIDs.lookup(context.Background())
	rec, err := l.GetByID(id)
	return err == nil && rec != nil
}

// ClientResumesFrom reports whether n's client stack resumes its session with the
// peer.
func ClientResumesFrom(n *Node, fabricIndex datatype.FabricIndex, peer datatype.NodeID) bool {
	_, ok, err := n.client.resumption.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: fabricIndex, NodeID: peer})
	return ok && err == nil
}

// DestinationKeys counts the keys a Sigma1 may address fabricIndex under.
func DestinationKeys(n *Node, fabricIndex datatype.FabricIndex) int {
	f, _ := n.caseIDs.forFabric(fabricIndex)
	if f == nil {
		return 0
	}
	return len(f.ipks)
}

// FabricListOwed reports whether the stored fabrics are still to be listed.
func FabricListOwed(n *Node) bool {
	n.reads.mu.Lock()
	defer n.reads.mu.Unlock()
	return n.reads.list
}

// CountsAsCommissioned reports whether the removal of the last fabric would reopen
// the node's own window.
func CountsAsCommissioned(n *Node) bool { return n.commissioned.Load() }

// ForgetGroupKeys drops what the group manager holds of fabricIndex, as a change of
// its key sets that the manager could not read back does.
func ForgetGroupKeys(n *Node, fabricIndex datatype.FabricIndex) { n.groups.ForgetFabric(fabricIndex) }
