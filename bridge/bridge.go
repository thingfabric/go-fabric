// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package bridge orchestrates the Matter bridge runtime: endpoint
// topology assembly, IM dispatcher wiring, UDP listener, and mDNS
// advertisement. The bridge is the single composition unit a host
// starts (node.Node starts it for a host that uses the facade).
//
// Layering: bridge depends on every other Matter sub-package
// (endpoint, transport/udp, mdns, im) but on no daemon-internal
// types — the assembled endpoint topology is supplied via the
// [Snapshotter] callback, so the host keeps ownership of its device
// model and this package imports none of it.
//
// Lifecycle: [New] → [Start] → (optional) [Reassemble] → [Stop].
// A second Start returns [ErrAlreadyStarted].
// Stop is idempotent and safe to call after a failed Start. A bridge is
// single-run, as node.Node is: Start after Stop returns [ErrStopped], and
// a host that comes back builds a new bridge.
//
// Transports: Start binds the UDP socket and, when [Config].TCP.Incoming
// is set, a TCP listener on the same port (matter.js
// ServerNetworkRuntime.ts:203-214). Every message enters through one
// transport-neutral receive path and every reply leaves on the
// connection the request arrived on (conn.go). Over TCP, MRP is off,
// PASE and CASE are served on the connection like any other message,
// a dropped connection closes every session bound to it, and the
// connection closes when its last session goes. Config.TCP is
// configuration, not a port: the zero value is TCP off and the bridge
// behaves exactly as without it.
//
// BLE: with [Config].GATT (the host's contract.GATTPeripheral) the bridge
// serves the Matter GATT service between [Bridge.StartBLE] and
// [Bridge.StopBLE] ([Bridge.WithdrawBLE] ends only the advertisement),
// one central at a time, each central's BTP session
// (transport/btp.Accept) one more connection of the same receive path —
// MRP off, the sessions evicted when the central goes, the connection
// kept when its last session goes (matter.js closes only a TCP channel
// then) — and advertises the commissioning window on matter.js's
// schedule (ble.go). Whoever announces the window drives it; the node
// facade does so for an uncommissioned node only. A nil Config.GATT never
// touches a radio, and StartBLE refuses.
//
// # Bring-up sequence
//
// [New] takes only a [Snapshotter], an [mdns.Advertiser] and a
// [Config]; every other collaborator arrives through an Attach / Set
// call afterwards. That keeps the constructor free of the daemon's
// chicken-and-egg cycles (the operational session manager needs the
// bridge's listener, the bridge needs the manager).
//
// Each port below is either required — [Start] fails without it, before
// it assembles the topology or binds a socket, with the port's own error
// (all of them wrap [ErrPortMissing], every missing one is named) — or
// optional, and then the entry says what a skip costs. node.New wires
// every required port;
// [thingfabric.dev/go-fabric/bridge/bridgetest.AttachRequiredPortsUnenforcedACL]
// wires them for a test, with access control off. The list is ordered as a host should call it.
//
// Required — read at Start, or feeding a component Start constructs, so
// they are attached before it. From the moment Start begins they are
// fixed: an Attach of one, a replacement or a removal (nil), returns
// [ErrRequiredPortFixed] and changes nothing; a Start that failed gives
// them back:
//
//   - AttachACLLister — required ([ErrACLListerMissing]). The lister is
//     what TopologyDispatcher.CheckACL grants an operational (CASE) request
//     from; a deployment that means to run unguarded passes
//     [endpoint.UnenforcedACL] — the explicit spelling of no enforcement.
//   - AttachSessionLookup — required ([ErrSessionLookupMissing]). It turns
//     a datagram's session id into its keys. It must resolve a session's
//     fabric ([SessionFabricResolver]; [ErrSessionFabricResolverMissing]),
//     a CASE session's peer node and CATs ([SessionSubjectResolver];
//     [ErrSessionSubjectResolverMissing]) and whether a session is PASE
//     ([SessionPASEResolver]; [ErrSessionPASEResolverMissing]) as well:
//     without the fabric no session has a subject, without the peer node a
//     session that is not PASE is no one, and without the PASE mode no
//     commissioning session is one — every request on such a session is
//     refused.
//   - AttachCaseHandlerProvider — required
//     ([ErrCaseHandlerProviderMissing]). The provider gives each exchange
//     its own CaseAdapter, so the parallel CASE sessions Apple Home opens
//     from two addresses at once do not share one; the attach registers
//     [Bridge.ForgetSigma1Replied] as its eviction observer, and
//     [Bridge.Stop] removes it (so does a replacing attach or a detach
//     before Start).
//   - AttachAckTracker — required ([ErrAckTrackerMissing]). It also
//     constructs the outbound reliability tracker: the bridge emits
//     standalone ACKs and retransmits its own reliable messages through
//     it (reply.go, sendReply's `needsAck := reliable && tracker != nil &&
//     usesMRP`).
//   - AttachSubscriptionManager — required
//     ([ErrSubscriptionManagerMissing]). The attach is the manager's whole
//     report wiring: it installs the bridge's report sender
//     (subscription.Manager.SetReportSender), through which the ongoing
//     reports, their events, the keep-alives and the flush before a
//     fabric leaves go out.
//   - AttachSessionRegistry — required ([ErrSessionRegistryMissing]). The
//     registry closes a session on an inbound CloseSession, and [Stop]
//     tears the sessions down with the CloseSession farewell through it.
//     The attach registers [Bridge.SessionClosed] as an observer of every
//     session close ([SessionCloseObservable]) — in the registry's
//     registration order, so a host registers the subscription manager's
//     CloseSession before the attach — and self-wires the optional reverse
//     hooks a registry has: the graceful-close notifier, the mDNS
//     reannounce trigger, the PASE close hook and the idle reaper's
//     exemption ([GracefulCloseNotifierSetter], [ReannounceTriggerSetter],
//     [PASECloseNotifierSetter], [ReapExemptionSetter]). Commissioning
//     needs three of its methods: AttestationChallengeFor (without a
//     challenge AttestationRequest, CSRRequest and
//     SignVIDVerificationRequest answer FAILURE), AdoptFabricIndex (moves
//     a PASE session onto the fabric an AddNOC on it installed, through
//     the contract.CommissioningSession the dispatcher hands a command of
//     OperationalCredentials on endpoint 0 — addressed by a concrete path
//     or by a wildcard endpoint that resolves to endpoint 0, and no other
//     command) and Sessions (how the bridge clears the PASE sessions when
//     a commissioning ends — when the root's GeneralCommissioning
//     completes a CommissioningComplete and when that server's fail-safe
//     ends without one, the two closers AttachRootClusters wires into it
//     through contract.GeneralCommissioningServer, refusing a server
//     without the capability, and when the attached commissioning window
//     is revoked). The bridge does the last by itself; the first two are
//     the server's calls — a host's own GeneralCommissioning server that
//     has the capability but does not call a closer leaves the PASE
//     session open after the commissioning ends (silent). The optional
//     capabilities a registry may add are listed at [SessionRegistry].
//
// Optional, before [Start]:
//
//   - AttachAckHandler — optional, silent and narrow: a port told of every
//     inbound piggybacked ACK on the Secure Channel (securechannel.go);
//     the bridge acknowledges through the AckTracker whether or not one
//     is wired.
//   - AttachSubscriptionStore — optional, silent. Start loads the previous
//     run's subscriptions from it and clears it; each subscription of a
//     CASE session is written when it becomes active and deleted when it
//     is terminated (docs/adr/0008). Without one nothing survives a
//     restart: every controller waits out its own subscription liveness
//     timeout before it re-subscribes, and the device looks unresponsive
//     for that long. Every store.Port satisfies the port.
//     SetSubscriptionPersistence (false) switches recording and
//     re-establishment off altogether — matter.js's `persistenceEnabled`;
//     on by default.
//   - AttachPaseHandlerProvider — optional on purpose: it accepts PASE,
//     so a host attaches it while a commissioning window is open and
//     detaches it when the window closes; node does so. Without one the
//     noop returns ErrPaseHandlerMissing for all three PASE opcodes, so
//     no commissioning begins.
//
// Cluster surface — order matters within this group, but not relative
// to [Start]: attaching clusters republishes them onto the live
// topology immediately as well as on the next [Reassemble]:
//
//   - AttachRootClusters, then AttachAggregatorClusters. Skipping either
//     leaves that endpoint with no servers. AttachRootClusters FAILS
//     CLOSED: it returns an error and attaches and wires nothing when a
//     GeneralCommissioning server lacks contract.GeneralCommissioningServer
//     (its fail-safe and its CommissioningComplete could not close the
//     PASE sessions), or when OperationalCredentials and AccessControl are
//     both served and either lacks contract.AdminEntrySource /
//     contract.AdminEntryReporter
//     (the Administer entry AddNOC installs would never be reported). A
//     GeneralCommissioning server the snapshot puts on the root comes
//     through it too: Start and a Reassemble refuse a root that serves one
//     no AttachRootClusters set replaced
//     ([ErrRootGeneralCommissioningUnattached]). A concrete-endpoint read
//     then returns UnsupportedCluster, but a wildcard read — what a
//     commissioner actually sends — silently skips the endpoint
//     (endpoint/dispatcher.go, readAt: a wildcard endpoint without the
//     cluster is skipped), so the bridge reads as present
//     and empty rather than broken.
//   - AttachRootPartsListProvider and AttachAggregatorPartsListProvider
//     are overrides: without them the bridge installs the live PartsList
//     of both endpoints itself, from its own topology, on the Descriptor
//     each AttachRootClusters / AttachAggregatorClusters call hands it —
//     before Start or after it — and at Start. When used,
//     each MUST follow its AttachRootClusters / AttachAggregatorClusters
//     call: it walks the already-attached slice for the Descriptor
//     cluster (0x001D) and installs the provider on it. Called first, or
//     with no Descriptor mounted, it returns false and wires nothing —
//     check the bool. Once installed, the override holds: a later
//     AttachRootClusters / AttachAggregatorClusters hands its new
//     Descriptor the host's provider again.
//   - AttachCommissioningWindow — optional, silent, and fails open on one check.
//     The window is wired into the root's GeneralCommissioning by
//     whichever of this call and AttachRootClusters comes second: a
//     CommissioningComplete ends the window, and ArmFailSafe over CASE
//     answers BusyWithOtherAdmin while the window is open. The bridge
//     also becomes the window's session owner, so a revoke closes the
//     PASE sessions, and reports WindowStatus, AdminFabricIndex and
//     AdminVendorId changes to subscribers. Without it the window stays
//     open after a commissioning completes, until its timeout; ArmFailSafe
//     over CASE is not refused while a window is open; a revoke closes
//     the PASE sessions only through a host-wired [PaseSessionCloser];
//     and those attribute changes reach no subscriber. The mDNS
//     commissionable record does not depend on it:
//     [Bridge.AnnounceCommissioning] publishes it from its own argument.
//     The window by itself gates no PASE: the bridge refuses a
//     PASE handshake only while no PASE acceptor is attached, so a host
//     without the node facade detaches its acceptor when its window
//     closes, or PASE stays open after the window (review II,
//     R2-P6-doc-0311).
//     The window is attached once: the same window again is a no-op,
//     another one or nil is refused, and from Start on the call returns
//     ErrRequiredPortFixed.
//
// Group communication — needed by any node with a Groups server, which
// a node with lights or plugs has:
//
//   - AttachGroupMessaging — required once the topology Start or a
//     [Bridge.Reassemble] assembles serves a Groups cluster
//     ([ErrGroupMessagingMissing]; a refused Reassemble keeps the served
//     topology); optional without one. Pass the *groups.Manager GroupKeyManagement and the
//     assembler (endpoint.Config.Groups) were given. Without it every
//     group message is dropped, no multicast group is joined, a fabric
//     removal leaves the group state behind and GroupTable changes reach
//     no subscriber; since a group message is never answered, a
//     controller sees a group command that did nothing. The memberships
//     are joined once both the port and the socket exist. The same port
//     carries each group message's outcome to the Groupcast server's
//     GroupcastTesting.
//   - AttachAuxiliaryACL — optional, fails closed, silently; needed once the root
//     mounts the Groupcast server (core.NewGroupcast), which turns on
//     AccessControl's Auxiliary feature. Pass the same *groups.Manager.
//     Without it the dispatcher keeps the feature off: the auxiliary
//     Operate grants a JoinGroup / ConfigureAuxiliaryAcl with
//     UseAuxiliaryAcl creates are listed in AccessControl.AuxiliaryAcl
//     but not enforced, so a group command relying on one is dropped
//     like any other unauthorised group message — unanswered.
//
// Optional — a skip costs exactly the named feature:
//
//   - AttachCaseInitiatorProvider and AttachOperationalResolver, then a
//     call to [Bridge.ReestablishFormerSubscriptions] once the host's CASE
//     identities are loaded (before it announces its operational
//     records) — silent. Together they re-establish the former
//     subscriptions under their old ids: the bridge resolves each
//     controller's operational instance, opens CASE to it as the
//     initiator, and re-sends the priming report. A skipped piece drops
//     every former subscription; the controllers then recover through
//     their liveness timeout, as without a store. The bridge's own
//     initiator serves this re-establishment (docs/adr/0008) alone; a
//     node establishes every other peer session on its client stack and
//     reuses this bridge's live ones through [Bridge.LivePeerSession],
//     which never starts a handshake (docs/adr/0032).
//   - AttachBDXResponder — fails closed. The responder (a *bdx.Responder)
//     serves the BDX exchanges a peer opens on a secure session — an OTA
//     requestor's ReceiveInit for the image a provider offered — on the
//     session the *Init arrived on. Without one such an exchange is
//     acknowledged and dropped as a protocol without a handler
//     ([ErrUnknownProtocol]), and a requestor's download fails.
//   - AttachDiagnosticEvents makes [Bridge.DiagnosticEvents] non-empty.
//   - AttachMetrics — silent. Without a port the named counters and
//     gauges (contract.MetricNames) are recorded nowhere; the bridge's own
//     readers (DeviceLoad, RecoveredPanics) count on.
//   - SetSubscriptionPersistence — on by default. Off on purpose, nothing
//     is recorded or loaded and ReestablishFormerSubscriptions does
//     nothing; controllers recover through their liveness timeout.
//   - SetFabricCounter — silent. Without it the chunk waits are bounded
//     per session only; with it each fabric is also held to its share
//     once the waits reach half the dispatch budget.
//
// An ICD (Intermittently Connected Device) wires three more, all silent —
// skipped, the node's operational record and MRP behave as a non-ICD's:
//
//   - SetICDAdvertisement — the ICD part of every operational record
//     (the ICD key, an LIT's omitted SII, the threshold); without it the
//     record carries none and a controller treats the node as always on.
//   - SetLocalFixedMRPBackoff — the fast-poll pad on every retransmission
//     wait; without it a sleepy node's retransmissions come too early.
//   - SetOnInboundActivity — feeds every authenticated inbound message to
//     the ICD's mode machine; without it the active window is not
//     extended and the node goes idle mid-exchange.
//   - SetOnReassembled, SetOnFabricRemoved, SetOnAttributeChange and
//     SetOnEvent are nil-safe observer hooks. A fabric's installation is observed on the node
//     (node.Observers.OnFabricAdded); the bridge installs no fabric.
//   - SetDeviceTypeValidation — visible either way. Start and every
//     Reassemble judge the topology against its device types; the
//     default, matter.js's warn mode, logs each new violation once
//     ("matter.devicetype.violation") and refuses only a misplaced
//     singleton, strict refuses any new violation, off judges nothing but
//     singleton placement. [Bridge.DeviceTypeViolations] returns what the
//     installed topology violates (docs/adr/0016).
package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	admincommdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// Errors.
var (
	// ErrNotStarted surfaces when methods that require a running bridge
	// are called before [Start] (or after [Stop]).
	ErrNotStarted = errors.New("bridge: not started")
	// ErrAlreadyStarted surfaces from a second [Start] call on the
	// same bridge instance.
	ErrAlreadyStarted = errors.New("bridge: already started")
	// ErrStopped is returned by [Bridge.Start] after [Bridge.Stop]: a
	// bridge is not restarted; a host builds a new one. Its commissioning
	// window's opens return it too once Stop has stopped the window.
	ErrStopped = errors.New("bridge: stopped")
	// ErrStopIncomplete is returned, joined with each wait's error, by a
	// [Bridge.Stop] that tore the run down but whose bounded waits — the
	// serve loops and their handlers, the BLE handlers, the ACK pump, the
	// BDX responders — ended before what they waited for: a goroutine of
	// the run may still be running. The bridge is stopped all the same; a
	// host that closes or erases a store the handlers write decides
	// knowing that.
	ErrStopIncomplete = errors.New("bridge: stop incomplete: a goroutine of the run may still be running")

	// ErrPortMissing is what every required port's error wraps: [Bridge.Start]
	// refuses a bridge without a port it cannot serve correctly without,
	// before it binds a socket, and returns one error per missing port,
	// joined. errors.Is matches the port's own error and this one. A typed
	// nil pointer passed as a port counts as no port.
	ErrPortMissing = errors.New("bridge: a required port is not attached")
	// ErrACLListerMissing: no [Bridge.AttachACLLister]. Without it every
	// operational request is denied; a deployment that means to run
	// unguarded attaches [endpoint.UnenforcedACL].
	ErrACLListerMissing = fmt.Errorf("%w: AttachACLLister", ErrPortMissing)
	// ErrSessionLookupMissing: no [Bridge.AttachSessionLookup]. Without it
	// every encrypted datagram is dropped.
	ErrSessionLookupMissing = fmt.Errorf("%w: AttachSessionLookup", ErrPortMissing)
	// ErrSessionSubjectResolverMissing: the attached session lookup does not
	// resolve a session's subject ([SessionSubjectResolver]; for an
	// [OperationalSessionLookup], no [OperationalSessionLookup.WithSubjectResolver]).
	// Without it no CASE session names its peer node, and every request on
	// one is refused as from no one.
	ErrSessionSubjectResolverMissing = fmt.Errorf("%w: AttachSessionLookup with a SessionSubjectResolver", ErrPortMissing)
	// ErrSessionFabricResolverMissing: the attached session lookup does not
	// resolve a session's fabric ([SessionFabricResolver]; for an
	// [OperationalSessionLookup], no [OperationalSessionLookup.WithFabricResolver]).
	// Without it no session has a subject, and every request is refused.
	ErrSessionFabricResolverMissing = fmt.Errorf("%w: AttachSessionLookup with a SessionFabricResolver", ErrPortMissing)
	// ErrSessionPASEResolverMissing: the attached session lookup does not
	// say whether a session is PASE ([SessionPASEResolver]; for an
	// [OperationalSessionLookup], no [OperationalSessionLookup.WithPASEResolver]).
	// Without it no commissioning session has a subject, and commissioning
	// fails.
	ErrSessionPASEResolverMissing = fmt.Errorf("%w: AttachSessionLookup with a SessionPASEResolver", ErrPortMissing)
	// ErrSessionRegistryMissing: no [Bridge.AttachSessionRegistry].
	// Without it no session closes on CloseSession, the bridge learns of no
	// close, and commissioning stops at the attestation step.
	ErrSessionRegistryMissing = fmt.Errorf("%w: AttachSessionRegistry", ErrPortMissing)
	// ErrAckTrackerMissing: no [Bridge.AttachAckTracker]. Without it the
	// bridge neither acknowledges nor retransmits.
	ErrAckTrackerMissing = fmt.Errorf("%w: AttachAckTracker", ErrPortMissing)
	// ErrSubscriptionManagerMissing: no [Bridge.AttachSubscriptionManager].
	// Without it a Subscribe primes and no report ever follows.
	ErrSubscriptionManagerMissing = fmt.Errorf("%w: AttachSubscriptionManager", ErrPortMissing)
	// ErrCaseHandlerProviderMissing: no [Bridge.AttachCaseHandlerProvider].
	// Without it every CASE handshake is refused.
	ErrCaseHandlerProviderMissing = fmt.Errorf("%w: AttachCaseHandlerProvider", ErrPortMissing)
	// ErrGroupMessagingMissing: no [Bridge.AttachGroupMessaging] while the
	// topology Start or a Reassemble assembles serves a Groups cluster.
	// Without it every group message is dropped, unanswered. Required
	// only with a Groups server.
	ErrGroupMessagingMissing = fmt.Errorf("%w: AttachGroupMessaging (a Groups server is assembled)", ErrPortMissing)
	// ErrRootGeneralCommissioningUnattached: the topology Start or a
	// Reassemble assembles serves a GeneralCommissioning server on the root
	// that did not come through [Bridge.AttachRootClusters] — the snapshot
	// published it — so it holds no [contract.CommissioningSessions] port of
	// this bridge. Without it the fail-safe's end closes no PASE session (the
	// implicit Administer grant outlives the fail-safe), CommissioningComplete
	// ends neither the window nor the PASE sessions, and a CASE arm is not
	// refused while a window is open.
	ErrRootGeneralCommissioningUnattached = fmt.Errorf("%w: AttachRootClusters (a GeneralCommissioning server is assembled on the root)", ErrPortMissing)
	// ErrRequiredPortFixed is returned by the Attach call of a required
	// port — AttachACLLister, AttachSessionLookup, AttachSessionRegistry,
	// AttachAckTracker, AttachSubscriptionManager,
	// AttachCaseHandlerProvider — once [Bridge.Start] has begun: the run
	// keeps the port Start checked, neither replaced nor removed; the call
	// changes nothing. A failed Start gives the ports back to the host.
	// [Bridge.AttachCommissioningWindow] answers it too: the window is
	// optional, but fixed from Start on like a required port.
	ErrRequiredPortFixed = errors.New("bridge: a required port cannot be replaced or removed once Start has begun")

	// ErrCommissioningWindowAttached is what
	// [Bridge.AttachCommissioningWindow] answers for a window other than
	// the one attached already; the attached one stays.
	ErrCommissioningWindowAttached = errors.New("bridge: a commissioning window is attached already; it is not replaced")

	// ErrNilCommissioningWindow is what [Bridge.AttachCommissioningWindow]
	// answers for nil: an attached window is not detached.
	ErrNilCommissioningWindow = errors.New("bridge: AttachCommissioningWindow: nil window")

	// ErrOpenListenerWithTCP is returned by [New] for a [Config] with both
	// OpenListener and TCP.Incoming: the TCP listener binds the UDP
	// socket's port, which a listener the host opened does not give it.
	ErrOpenListenerWithTCP = errors.New("bridge: Config.OpenListener serves UDP only; TCP.Incoming binds its own sockets")
)

// Snapshotter supplies the endpoint topology the bridge serves.
//
// The bridge consumes a topology; it does not build one. Assembly —
// walking a device model, deciding which sources are exposed, mapping
// them onto clusters — is the host's job, and keeping it there is what
// lets this package stay free of the daemon's model packages. A host
// closure composes its own walk with the [endpoint.Assembler] it owns:
//
//	func(ctx context.Context) (*endpoint.Topology, error) {
//	    return assembler.AssemblePending(ctx, walkTheRegistry(ctx)) // []endpoint.Snapshot
//	}
//
// The bridge commits the topology ([endpoint.Topology.Commit]) when it
// swaps it in, so one it refuses — a device-type refusal, a Stop meanwhile
// — leaves the assembler's per-key state as the served topology's. A
// topology from [endpoint.Assembler.Assemble] is committed already.
//
// The topology must come from an [endpoint.Assembler] over the host's
// [endpoint.Spec]s: a host's "own assembler" is its own Spec producer, not
// its own [endpoint.Topology]. [endpoint.Endpoint] and [endpoint.Topology]
// are read-only to a host. What must survive a [Reassemble] — each
// cluster's DataVersion, the Identify, Groups and ScenesManagement
// servers, a written NodeLabel, the Aggregator role — lives in state only
// the assembler fills, so a hand-built topology hands every cluster a new
// DataVersion on each Reassemble (every controller re-primes) and loses
// the rest silently. Review 2026-11 W2-api-04.
//
// The bridge calls Snapshotter once at [Start] and on every
// [Reassemble]; it never caches the result — every call gets a freshly
// assembled topology. Returning a nil topology without an error is a
// programming error and is rejected as one.
type Snapshotter func(ctx context.Context) (*endpoint.Topology, error)

// Config bundles the bridge's listener and protocol parameters. The zero
// value is valid.
//
// It carries no node identity: VendorID, ProductID and NodeLabel are
// served by the root's BasicInformation server (cluster/core), and the
// commissionable record takes its discriminator, VID, PID and name from
// the [CommissioningAdvertisement] each window opens with.
//
// It carries nothing that governs topology assembly — which sources are
// exposed, whether measurements become endpoints, how labels are
// resolved. Those belong to whoever builds the topology behind the
// [Snapshotter], and holding a second copy of them here would be a
// setting that looks live and changes nothing.
type Config struct {
	// Listen is the UDP bind address. Empty defaults to ":5540" via
	// the udp package's MatterPort default.
	Listen string

	// PreferIPv4 forces an IPv4-only socket. Defaults to dual-stack
	// IPv6 (which also accepts IPv4 traffic).
	PreferIPv4 bool

	// OpenListener, when set, opens the UDP listener Start serves in
	// place of binding Listen: a socket the host bound itself, a
	// userspace one, or an in-memory network's (udp.NewFromConn). It is
	// called by Start; Stop closes what it returned. nil binds
	// Listen. It carries UDP only: with TCP.Incoming, whose listener
	// shares the bound port, New refuses it ([ErrOpenListenerWithTCP]).
	OpenListener func() (*udp.Listener, error)

	// TCP selects the Matter TCP transport: a listener on the UDP
	// socket's port for Incoming, and the T key of the operational
	// record for both roles. The zero value is TCP off. See [TCPConfig].
	TCP TCPConfig

	// GATT is the host's Bluetooth LE peripheral, on which the bridge
	// serves BTP and advertises a commissioning window between
	// [Bridge.StartBLE] and [Bridge.StopBLE] — matter.js `network.ble`
	// (NetworkServer.ts:28-34 at db91886c) with the platform's peripheral
	// installed. Its service registration [Bridge.StartBLE] answers before
	// it advertises. nil is no BLE: the bridge never touches a radio.
	GATT contract.GATTPeripheral

	// AdvertiseTimeout caps the per-call timeout for mDNS publish /
	// withdraw operations. Defaults to 5 seconds when zero. Each
	// individual call is given its own context derived from the
	// caller's; no global ticker is involved.
	AdvertiseTimeout time.Duration
	// Clock is the bridge's time source: the acknowledgement pump, MRP
	// stamps, the TimedRequest window, PASE lockout, the subscription
	// reports' timers and every other interval of the device side. nil is
	// [clock.System]. A [thingfabric.dev/go-fabric/node] hands its
	// own clock in here.
	Clock clock.Clock
	// MaxPathsPerInvoke is the most commands one InvokeRequest may carry;
	// a larger batch is refused with InvalidAction. 0 is
	// [im.DefaultMaxPathsPerInvoke]. The host advertises the same value
	// (BasicInformation MaxPathsPerInvoke, the CASE and PASE session
	// parameters); [thingfabric.dev/go-fabric/node] sets all three.
	// Mirrors matter.js InteractionServer.ts:198, which takes it from the
	// node's BasicInformation state.
	MaxPathsPerInvoke uint16
	// SessionIntervals are the MRP intervals the operational DNS-SD record
	// advertises (SII, SAI, SAT); a zero field is the Matter default. The
	// host reports the same values in its session parameters;
	// [thingfabric.dev/go-fabric/node] sets both. An ICD's record
	// replaces the threshold and, while LIT, omits SII
	// ([Bridge.SetICDAdvertisement]). Mirrors matter.js
	// DeviceAdvertiser.ts:361-364, which advertises the session manager's
	// intervals unless the ICD provider governs them.
	SessionIntervals sessionparams.Intervals
}

// Bridge owns the live Matter runtime: the assembled topology, the
// dispatcher routing IM Read/Write/Invoke into cluster servers, the
// UDP listener accepting Matter datagrams, and the mDNS advertiser
// announcing the bridge to commissioners.
//
// Concurrency: Bridge is safe for concurrent use after Start. The
// topology / dispatcher pair is swapped atomically on [Reassemble]
// so in-flight IM dispatches see a consistent view.
type Bridge struct {
	// clock is cfg.Clock resolved; it never changes after New.
	clock clock.Clock
	// groupRx serialises the group-message receive path: decode, replay
	// check, dispatch and the GroupcastTesting outcome of one datagram
	// complete before the next group datagram is looked at. See
	// [Bridge.dispatch].
	groupRx sync.Mutex

	// load counts the Interaction Model traffic GeneralDiagnostics'
	// DeviceLoadStatus reports (see device_load.go).
	load deviceLoadCounters

	// deviceTypes judges every assembled topology against its device types
	// (devicetype_validation.go); nil until first used, then matter.js's
	// default mode, warn.
	deviceTypes *endpoint.DeviceTypeValidator

	cfg Config
	// There is deliberately no endpoint.Store here. The bridge consumes an
	// assembled topology through [Snapshotter] and never reads endpoint
	// records itself; the store belongs to whoever builds that topology
	// (typically an endpoint assembler the host owns). A field held here
	// would be a collaborator that looks wired and is never called.
	aclLister endpoint.ACLLister // ACL source for the dispatcher's CheckACL; nil denies every operational request
	// auxACL supplies the AccessControl Auxiliary feature's entries to
	// the dispatcher; nil keeps the feature off. See AttachAuxiliaryACL.
	auxACL      endpoint.AuxiliaryACLLister
	snapshotter Snapshotter
	logger      *slog.Logger
	advertiser  mdns.Advertiser

	// mu guards the bridge's mutable state: the listener, topology and
	// dispatcher, the attached collaborators and cluster servers, the
	// unsubscribe lists, the serve and pump lifecycle (started and the
	// cancel/done pairs), the PASE lockout and in-flight handshake, the
	// commissioning window and its instance name, deviceTypes, groupMessaging
	// and the onReassembled / onFabricRemoved hooks. Start
	// takes it only to commit, so readers do not wait for the listener's bind.
	mu         sync.RWMutex
	listener   *udp.Listener
	topology   *endpoint.Topology
	dispatcher *endpoint.TopologyDispatcher

	// operationalByFabric maps a fabric index to the instance name of the
	// operational `_matter._tcp` service [Bridge.AnnounceFabric] published
	// for it, so the broadcast events reach the session's fabric only
	// (matter.js packages/protocol/src/advertisement/Advertiser.ts:69-75 at
	// db91886c, advertisementForFabric). Guarded by mu.
	operationalByFabric map[datatype.FabricIndex]string

	// rootClusters carry the cluster servers the daemon attached to
	// endpoint 0 (BasicInformation, GeneralCommissioning, …). Held on
	// the bridge so [Bridge.Reassemble] can re-stamp them onto each
	// freshly assembled root endpoint without the daemon re-attaching.
	rootClusters []contract.ClusterServer
	// fabricStateByNode: the node facade drops a removed fabric's
	// contract.FabricScopedState itself (internal/facadeseam), so the
	// bridge's fabric removal does not (dropFabricState).
	fabricStateByNode atomic.Bool
	// rootPartsByHost and aggregatorPartsByHost record that the host
	// attached its own PartsList provider (AttachRootPartsListProvider,
	// AttachAggregatorPartsListProvider), rootPartsHost and
	// aggregatorPartsHost keep it, so every later AttachRootClusters /
	// AttachAggregatorClusters hands the new Descriptor the host's
	// provider again (review II, R2-C2-api-0601); without one, Start and
	// the attach calls install the bridge's own
	// (installDefaultPartsListProviders).
	rootPartsByHost, aggregatorPartsByHost bool
	rootPartsHost, aggregatorPartsHost     func() []datatype.EndpointNumber
	// aggregatorClusters carry the cluster servers attached to the
	// Aggregator endpoint (EP 1) — Descriptor (mandatory) + optional
	// Identify. Apple-bridge topology fix: EP 1 hosts the
	// Aggregator device type and its Descriptor.PartsList enumerates
	// the bridged children. Mirrors matter.js's
	// `examples/device-bridge-onoff/src/BridgedDevicesNode.ts`.
	aggregatorClusters []contract.ClusterServer
	sessions           SessionLookup
	paseProvider       PaseHandlerProvider // optional; without one every PASE opcode is refused
	caseProvider       CaseHandlerProvider // required at Start; detached, every CASE opcode is refused
	// caseEvictStop removes [Bridge.ForgetSigma1Replied] from the attached
	// CASE provider's eviction observers; caseProviderGen counts the
	// attaches (see registryCloseStop). Both guarded by mu.
	caseEvictStop   func()
	caseProviderGen uint64
	ackHandler      AckHandler
	ackTracker      *mrp.AckTracker // optional; when set the pump goroutine runs
	// diagEvents records the moments that explain a failed pairing.
	// Optional: a nil ring drops every record, which is what keeps the
	// receive path safe when nothing wired one.
	//
	// Atomic because the record calls sit on the per-datagram receive
	// path, which runs concurrently with every attach: a plain field
	// would be a data race the moment a ring is attached to a serving
	// bridge, and taking b.mu per datagram would put the whole receive
	// path behind the bridge's topology lock.
	diagEvents atomic.Pointer[diagevent.Ring]
	// metrics is the attached metrics port ([Bridge.AttachMetrics]); nil
	// records nothing. sessionCount is the session registry's counter
	// for the sessions.open gauge. Both atomic for the same reason as
	// diagEvents.
	metrics      atomic.Pointer[metricsPort]
	sessionCount atomic.Pointer[sessionCounterRef]

	subManager *subscription.Manager // optional; when set Subscribe is fully wired

	// groupMessaging authenticates group messages and names the
	// multicast groups to join; noop until AttachGroupMessaging.
	groupMessaging GroupMessaging
	// groupNetMu serialises the multicast-membership reconciler over
	// groupMember (the started socket), groupJoined (addresses joined),
	// groupJoinFailed (addresses whose join failed and is retried) and
	// groupJoinRetry (the pending retry after a failed join).
	groupNetMu  sync.Mutex
	groupMember multicastMember
	groupJoined map[string]net.IP
	// groupJoinFailed are the wanted addresses whose last join failed: a
	// failure streak logs at info once, its repeats at debug.
	groupJoinFailed map[string]struct{}
	groupJoinRetry  clock.Timer

	// measurementUnsubscribers holds the unsubscribe closures returned
	// by [contract.ChangeNotifier.OnMatterValueChanged] for
	// every bridged endpoint whose source pushes value changes. Called
	// and cleared at each reassemble + when a fresh subscription manager
	// is attached, then re-populated — and called at Stop — by
	// [Bridge.rewireMeasurementListeners], outside b.mu. Without
	// re-wiring on reassemble the listeners would either leak (no
	// cleanup) or point at stale topology entries (cleanup but no
	// re-bind).
	measurementUnsubscribers []func()
	// rewireMu runs the wirings of the host's value listeners one after
	// the other ([Bridge.rewireMeasurementListeners]); rewireQueuedForTest,
	// set by this package's tests only, is called when a wiring waits for
	// another.
	rewireMu            sync.Mutex
	rewireQueuedForTest func()
	// listenerWiring is the wiring measurementUnsubscribers detach: its
	// memory of the notifiers' last values, which a controller's write
	// brings up to date ([Bridge.settleWrite]).
	listenerWiring *listenerSet
	// quietParked holds the quiet paths a torn-down wiring parked for the
	// next one to take up ([Bridge.parkQuietPath]); guarded by quietMu, a
	// leaf lock.
	quietMu     sync.Mutex
	quietParked map[im.ConcreteAttributePath]*quietPath
	// listenerGeneration counts the wirings of the host's notifiers; a
	// wiring that finds it moved while it registered was overtaken and
	// detaches what it registered ([Bridge.rewireMeasurementListeners]).
	listenerGeneration uint64
	// listenerManager is the subscription manager the latest wiring read
	// ([Bridge.rewireMeasurementListeners]); Start wires again when the
	// manager attached since its initial assembly is another one.
	listenerManager *subscription.Manager
	// switchUnsubscribers holds the unsubscribe closures returned by a
	// gesture source's WireMatterSwitchHandler (contract.SwitchGestureSource)
	// and by a position source's WireMatterSwitchPositions
	// (contract.SwitchPositionSource) for every
	// bridged GenericSwitch endpoint. Drained at the start of each reassemble:
	// the wiring registers update hooks on the underlying press DP(s),
	// and without teardown the hooks would accumulate across
	// reassembles — every physical press would then emit one duplicate
	// Matter event per prior topology rebuild.
	switchUnsubscribers []func()
	handlerCtx          context.Context // cancelled at Stop so in-flight IM handlers unwind
	serveCancel         context.CancelFunc
	serveDone           chan struct{}
	pumpCancel          context.CancelFunc // optional; nil when no AckTracker wired
	pumpDone            chan struct{}
	// ackPump is the running ACK pump's ticker state (runAckPump), nil
	// while no pump runs; wakeAckPump re-arms an idle one.
	ackPump atomic.Pointer[ackPumpTicker]
	started bool
	// reannounces is the session re-announce goroutines
	// (triggerSessionReannounce), added under mu while started and waited
	// for by Stop before the advertiser closes.
	reannounces sync.WaitGroup
	// rolloverCloses is the goroutines that end a secure session whose
	// outbound counter nears exhaustion (endSessionAtRollover), added
	// under mu while started and waited for by Stop.
	rolloverCloses sync.WaitGroup

	// routing bundles the exchange-src / timed-deadline / sub-target /
	// status-response-wait tables the receive, ack-pump, and subscribe
	// pipelines share. See [exchangeRouting] for the per-table
	// semantics and lifecycle.
	routing exchangeRouting

	// outboundReliable bookkeeps reliable outbound messages we sent
	// (subscription reports today; future command responses
	// tomorrow). Inbound HasAck=true datagrams clear the matching
	// counter; the ACK pump goroutine ticks the tracker periodically
	// to re-send unacked entries per Matter §4.12.6. nil when no
	// AckTracker is wired (test paths).
	outboundReliable *outboundReliableTracker

	// icd is the ICD state of a node that is an ICD (icd.go): the MRP
	// pad, the inbound-activity hook and the advertisement source.
	icd icdPorts

	// sigma1Replied tracks the SHA-256 hash of the Sigma1 payload we
	// already produced a Sigma2 reply for, keyed by the handshake
	// (initiator node id and exchange id, [HandshakeKey]). Apple
	// iOS multicasts the same Sigma1 onto IPv4 + IPv6-LL + IPv6-Global
	// simultaneously, so the same exchange receives 5 identical Sigma1
	// datagrams in rapid succession. Bug A (sigma.Responder mutex +
	// equality cache) ensures every parallel handler invocation returns
	// byte-identical Sigma2 bytes — but `sendReply` still fires for
	// every invocation, putting 5 Sigma2 datagrams on the wire. Apple
	// processes the first, advances to AwaitingStatusReport, sends
	// Sigma3, and then receives our late Sigma2 copies in state 3 with
	// `CASESession.cpp:2507: CHIP Error 0x0000002A: Invalid message
	// type` → commissioning aborts with "General error: 42".
	//
	// This map gates `sendReply` in the SC-router's Sigma1 branch: the
	// first Sigma1 arrival on an exchange records its payload hash and
	// fires the reply; subsequent arrivals on the same exchange with
	// matching hash log + drop. Sigma3 receive forgets the exchange so
	// re-use under the same exchange-id-after-rollover stays correct —
	// for a completed handshake, once its record ends
	// ([Bridge.sigma3Handled]).
	// The gate is this module's own: matter.js's CASE server has no
	// replay step (its entry points are onNewExchange and #handleSigma1,
	// packages/protocol/src/session/case/CaseServer.ts:61-63, :102-146
	// at db021da0). A retransmitted Sigma1 meets its exchange layer,
	// where a duplicate is acknowledged
	// (packages/protocol/src/protocol/MessageExchange.ts:501-511; the
	// retransmission sent in the acknowledgement's place is for BDX
	// alone, :580-583), and a message whose id the pending reply
	// acknowledges gets that reply again (:512-520).
	sigma1Replied map[HandshakeKey]sigma1Record
	// sigma1Seq numbers the Sigma1 records in the order they were made,
	// for the oldest to lose its place past [maxCaseHandshakes]; guarded
	// by mu.
	sigma1Seq uint64

	// reportCounterOwner maps the outbound-reliable MessageCounter of an
	// ongoing report's last message ([reportCounterKey]) to what the
	// report owes its subscription, while its reporter waits for the
	// peer's StatusResponse ([Bridge.deliverOngoingReport]). The peer's
	// acknowledgement drops it ([Bridge.releaseReportCounter]); the ACK
	// pump's [mrp.ErrMaxRetransmissionsReached] takes it as a failed
	// update and ends the wait ([Bridge.noteReportUndelivered]).
	reportCounterOwner sync.Map // map[uint64]*owedReport

	// subSendErrorCount tracks how many consecutive send failures the
	// ongoing report path has accumulated per subscription. matter.js's
	// ServerSubscription.ts retries an ongoing report up to 2 times
	// before cancelling; this counter implements the same back-off so
	// a transient send error (e.g. a momentary socket-write hiccup or
	// fabric reload race) does not immediately reap an otherwise-healthy
	// subscription. Reset by a delivered update: a report the peer
	// answered with a Success StatusResponse. Subs that never reach 0
	// again — peer truly gone — exceed the cap and get closed via the
	// existing eviction path.
	subSendErrorCount sync.Map // map[uint32]int  (subscriptionID → consecutive failures)
	// quietTerminations names the subscriptions a refused flush report is
	// terminating at this moment ([Bridge.closeRefusedFlush]): their
	// terminated hook forgets the persisted record but starts no
	// re-announce.
	quietTerminations sync.Map // map[uint32]struct{}
	// subUpdateMu guards every change of subSendErrorCount
	// ([Bridge.noteSubscriptionSendError], [Bridge.resetFailedUpdates]):
	// the reporter, the ACK pump and a subscription's release change a
	// subscription's count from their own goroutines. A leaf lock:
	// nothing is called while it is held.
	subUpdateMu sync.Mutex

	// subAccess remembers, per subscription, what [Bridge.subjectReadsNothing]
	// last found: the ACL and topology the subject last read a path
	// under, and the ACL and topology of a first refusing observation.
	subAccess sync.Map // map[uint32]*subjectAccess (subscriptionID → state)

	// eventLog is the persistent (in-process lifetime) event buffer.
	// Every call to [Bridge.EmitEvent] appends to this log in addition
	// to fanning out to live subscriptions. Controllers that send a
	// ReadRequest with EventRequests (e.g. chip-tool `read-event-by-id`,
	// Apple MTRDevice liveness checks) get their answers from here.
	// Allocated at New time; never nil.
	eventLog *im.EventLog
	// emitMu makes an event's append and its subscription fan-out one
	// step ([Bridge.EmitEvent]), so subscriptions learn of events in
	// number order: a subscription keeps only the lowest number it owes
	// and reads the rest from eventLog when its report is due.
	emitMu sync.Mutex

	// commissioningWindow tracks the live AdministratorCommissioning
	// (0x003C) window state. Optional; nil means the cluster on the
	// root endpoint reports BUSY for any incoming Open/Revoke command.
	// Wired via [AttachCommissioningWindow].
	commissioningWindow *CommissioningWindow

	// failedAttempts counts the failed commissioning attempts — PASE
	// pairings that failed, fail-safes that ended without commissioning in
	// the window they were armed in — so the bridge closes the window at
	// [paseMaxErrors], as matter.js counts a window's failedAttempts
	// (packages/protocol/src/protocol/DeviceCommissioner.ts:181-199 at
	// db91886c). Reset when a window opens (failedAttemptsWindow), when a
	// new PASE acceptor is installed and when the cap fires. See
	// [Bridge.recordFailedAttempt].
	failedAttempts atomic.Int32
	// failedAttemptsMu guards failedAttemptsWindow: the generation of the
	// window the count belongs to ([CommissioningWindow.windowGeneration]).
	failedAttemptsMu     sync.Mutex
	failedAttemptsWindow uint64
	// attemptWindow is commissioningWindow for the attempt count, read
	// without b.mu: the fail-safe's start is recorded, and the window asked
	// for, under the GeneralCommissioning server's lock
	// (contract.CommissioningSessions).
	attemptWindow atomic.Pointer[CommissioningWindow]
	// failSafeWindow is the generation of the window open when the fail-safe
	// in force started, 0 when none was open (or the server closed); its end
	// counts as a failed attempt iff that window is still open
	// ([Bridge.failSafeSessionsClosed]).
	failSafeWindow atomic.Uint64
	// stopAdminEntry removes the bridge's admin-entry registration on the
	// root's OperationalCredentials (rootAdminEntryLink); guarded by mu.
	stopAdminEntry func()

	// paseLockoutUntil / paseLockoutStreak implement the timed half of
	// the brute-force cap: reaching [paseMaxErrors] refuses PASE until
	// paseLockoutUntil, and each further lockout without an operator
	// intervention doubles the cooldown up to [paseLockoutMaxCooldown].
	// The cooldown is what makes the refusal recoverable — an
	// uncommissioned bridge keeps its configured-passcode acceptor armed
	// with no window open, so a permanent latch would let any LAN host
	// disable pairing for the daemon's lifetime. Guarded by b.mu; a zero
	// paseLockoutUntil means "never locked out". See
	// [Bridge.recordFailedAttempt] and [Bridge.paseLockedOut].
	paseLockoutUntil  time.Time
	paseLockoutStreak int

	// preserveLockoutOnReset makes [Bridge.resetPaseFailures] keep an
	// in-force lockout instead of clearing it. It is raised only while
	// [Bridge.recordFailedAttempt] drives the cap's own RevokeWindow — that
	// revoke runs the window's restore closure synchronously, which
	// re-attaches the configured PASE acceptor and would otherwise clear
	// the lockout microseconds after it was engaged (the guessing then
	// continues at full rate). An operator-initiated fresh window open
	// leaves the flag clear and still starts with a clean budget.
	preserveLockoutOnReset atomic.Bool

	// paseInFlight / paseInFlightSince implement the
	// single-active-PASE invariant (Matter §4.13.1): while one PASE
	// handshake is in progress the bridge SHALL NOT accept another —
	// otherwise a second commissioner's PBKDFParamRequest silently
	// replaces the first one's in-flight verifier state. Guarded by
	// b.mu; zero key + zero time = idle. The claim names the handshake
	// — initiator and exchange — so a message of another initiator on the
	// same exchange id is not the claimed handshake. An abandoned handshake
	// self-expires after [pasePairingTimeout] so a crashed
	// commissioner cannot lock pairing out for the whole window.
	// Mirrors matter.js PaseServer.ts:80-86 onNewExchange (reject
	// while a pairing messenger / timer is active) + :127 the 60 s
	// pairing timer.
	paseInFlight      HandshakeKey
	paseInFlightSince time.Time
	// paseBusyRecorded is set once a PBKDFParamRequest refused for the
	// current claim was recorded into the diagnostics ring
	// ([Bridge.firstBusyOfClaim]); claimPase clears it when it hands the
	// slot to a new claim. Guarded by b.mu. R3-bound-3451.
	paseBusyRecorded bool

	// paseClosing names the PASE sessions whose close the bridge has
	// scheduled and not yet run ([Bridge.paseSessionsCloser]): they are
	// closing, and do not keep a new PASE exchange out
	// ([Bridge.paseSessionExists]). Guarded by b.mu.
	paseClosing map[datatype.SessionID]struct{}
	// paseDeferred holds the graceful close of each revoked PASE session
	// that waits for the session to become idle
	// ([Bridge.closePASESessionsOnRevoke]); paseDeferredN counts it for the
	// receive path's fast check. Guarded by b.mu.
	paseDeferred  map[datatype.SessionID]*paseDeferredClose
	paseDeferredN atomic.Int32
	// sessionTurns counts the handler turns running per secure session
	// ([Bridge.enterSessionTurn]): session id → *atomic.Int32, the entry
	// dropped when the session closes ([Bridge.SessionClosed]).
	sessionTurns sessionMap
	// advertiserClosed: [Bridge.Stop] withdrew the advertiser's records and
	// closed it ([Bridge.closeAdvertiser]); a second Stop does not again.
	// Guarded by b.mu.
	advertiserClosed bool

	// unsecuredWindows holds a per-source-node-id [mrp.Window] duplicate
	// detector for unsecured (SessionID==0, PASE and CASE) traffic, so a
	// retransmitted handshake message is acked without re-invoking the
	// handshake handler. A window lives as long as the handshake it serves
	// — see [unsecuredWindowTable]. Mirrors matter.js UnsecuredSession's
	// MessageReceptionState.
	unsecuredWindows unsecuredWindowTable

	// invokeCommits holds the changes cluster servers report while a
	// command runs against their cluster, so the command advances the
	// cluster's DataVersion once ([invokeCommitTable]).
	invokeCommits invokeCommitTable

	// writeHolds holds the changes a host's notifier reports while a
	// controller's write is applied to their endpoint, so the write
	// advances each cluster's DataVersion once ([writeHoldTable]).
	writeHolds writeHoldTable

	// commissioningInstanceName remembers the mDNS instance name the
	// bridge published via [Bridge.AnnounceCommissioning] so the
	// matching [Bridge.WithdrawCommissioning] call can target the
	// right record. Empty means "no commissioning record outstanding".
	// commissioningService is that record as published, what a closed
	// PASE session announces again (triggerCommissioningReannounce).
	commissioningInstanceName string
	commissioningService      mdns.Service

	// onReassembled, when non-nil, is invoked at the end of every
	// successful Reassemble with the bridged-endpoint count (excluding
	// the root). Wired by the daemon to publish
	// `matter.endpoint_assembled` over the WebSocket hub. Nil safe.
	onReassembled func(endpointCount int)

	// onFabricRemoved, when non-nil, fires after the
	// OperationalCredentials cluster successfully drops a fabric
	// (post-RemoveFabric). Wired by the daemon to publish
	// `matter.fabric_removed` over the WebSocket hub. Nil safe.
	onFabricRemoved func(fabricIndex datatype.FabricIndex)

	// onAttributeChange, when set, hears every change a cluster server's
	// AttributeChangeNotifier reports (wireAttributeNotifiers).
	// Atomic: a change fires on its own goroutine, b.mu possibly held.
	onAttributeChange atomic.Pointer[func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change)]

	// onEvent, when set, hears every event EmitEvent recorded
	// (SetOnEvent). Atomic: an event fires on the emitter's goroutine.
	onEvent atomic.Pointer[func(im.EventRecord)]

	// unsecuredCounter generates monotonic MessageCounter values for
	// SessionID==0 replies (PASE / commissioning chatter pre-CASE).
	// Encrypted sessions get their counters from the underlying
	// channel.Session. Atomic so the receive goroutine can fan out
	// without blocking on the bridge's mutex. New seeds it with a random
	// 28-bit value plus one — see [seedUnsecuredCounter].
	unsecuredCounter atomic.Uint32

	// outboundExchangeID allocates exchange identifiers for
	// server-initiated exchanges (subscribe ongoing reports, CASE
	// re-establishment, check-ins, the OTA provider link): the full
	// 16-bit space, starting at a random value New seeds — see
	// [Bridge.nextOutboundExchangeID]. Only the low 16 bits are used.
	outboundExchangeID atomic.Uint32

	// startClaim is the race-free entry guard for [Bridge.Start].
	// CAS-claimed at entry; reset on failure paths. Distinct from
	// [Bridge.started] (which signals "fully started" under b.mu)
	// because the start sequence opens a UDP listener — if we held
	// b.mu across that, concurrent reads (Topology, Dispatcher)
	// would block on the listener's bind latency.
	startClaim atomic.Bool
	// stopBegun: a Stop was called; Start is refused from then on with
	// ErrStopped — the bridge is single-run (review II, R2-P2-stop-05).
	stopBegun atomic.Bool
	// lifecycle runs Start and Stop one at a time: a Stop that arrives
	// while a Start is running waits for it and then stops the run,
	// instead of finding nothing started and letting the bridge come up
	// after it, or tearing down a run Start goes on to finish — an ACK
	// pump nobody cancels, the radio marked running (review II,
	// R2-P1-req2-05; matter.js runs start and stop on the lifecycle's
	// mutex, BD-Matter-Bridge-StartDuringStopRefused). Start takes it after
	// its claim, so a Start during a Stop is still refused at once. A
	// one-slot semaphore, so that the wait for it ends with the caller's
	// context ([Bridge.lifecycleSlot]); guarded by mu until made.
	lifecycle chan struct{}
	// assembly runs the assemblies one at a time, from the snapshot to the
	// swap ([Bridge.reassembleLocked]): a snapshot taken later is never
	// replaced by one taken before it (review II, R2-P6-conc-0603). A
	// one-slot semaphore, so that the wait for it ends with the caller's
	// context; guarded by mu until made.
	assembly chan struct{}
	// runGen counts the runs Stop ended; guarded by mu. A Reassemble that
	// started in one run installs nothing once it is over
	// ([Bridge.Reassemble]).
	runGen uint64
	// servedTopology is the topology whose servers run: the one the last
	// swap installed, nil once Stop ended the run; servedGen counts its
	// changes. Both guarded by mu ([Bridge.reconcileQuiescers]).
	servedTopology *endpoint.Topology
	servedGen      uint64

	// sessionMissTracker counts decrypt-side session-id lookup misses
	// per source-address so the receive path can surface a single
	// operator-actionable warning (with the "iPhone reboot" remediation
	// hint) instead of N debug rows. The Apple iPhone holds a stale
	// CHIP SecureSession in MTRDeviceController after a RemoveFabric;
	// subsequent pair attempts from the same iPhone re-emit the old
	// session-id and only an iPhone reboot clears the cache. matter.js
	// and chip both drop these datagrams silently — go-fabric does
	// the same on the wire, but a once-per-burst INFO log makes the
	// failure mode self-diagnosing.
	sessionMissTracker sessionMissBurst

	// rxWarns bounds the per-datagram Warn lines of unauthenticated
	// senders ([Bridge.warnPerDatagram]).
	rxWarns rxWarnLimiter

	// sessionRegistry is the seam to the operational session
	// manager, wired via [Bridge.AttachSessionRegistry]. The
	// Secure-Channel path uses it to close a session on an inbound
	// CloseSession StatusReport, and [Bridge.Stop] uses it to drain
	// every session with a graceful CloseSession farewell before the
	// listener goes away. nil when the daemon has not wired one (test
	// fixtures) — both paths degrade to no-ops.
	sessionRegistry SessionRegistry
	// registryCloseStop removes the bridge's [Bridge.SessionClosed]
	// observer from the attached registry ([SessionRegistry.OnSessionClose]);
	// nil when none is registered. registryGen counts the attaches, so an
	// attach that lost a race to a later one removes its own observer
	// instead of storing it. Both guarded by mu.
	registryCloseStop func()
	registryGen       uint64

	// sessionPeerAddrs remembers the last authenticated UDP source
	// address per secure session (sessionID → *net.UDPAddr), fed by
	// the receive pipeline for every datagram with a new message counter
	// that decrypts under the session. The outbound CloseSession sender
	// and the ongoing subscription reporters route on it; matter.js keeps
	// the equivalent association on the session itself via its
	// MessageChannel (packages/protocol/src/session/Session.ts,
	// `get channel()`) and refreshes it from a non-duplicate initiator
	// message that opens a new exchange (ExchangeManager.ts:480-486 at
	// db021da0; by_design BD-chip-SessionRouteByNewCounter).
	// Entries are dropped on an inbound CloseSession and on every
	// graceful close the operational manager notifies. Teardown paths
	// that skip that notifier (fabric removal, NOC rotation, manager
	// shutdown) leave the entry behind until the id is reused: the
	// id space is uint16 and the next session that draws the same id
	// overwrites it on its first authenticated datagram, so the map
	// stays bounded and cannot outlive a reuse.
	sessionPeerAddrs sessionMap

	// connRoutes maps each connection a message arrived on (a
	// transport.Conn other than the UDP adapter) to its one reply route,
	// so the sessions bound to it can be found when it drops
	// (conn.go evictConn).
	connRoutes sync.Map

	// sessionRouteOwners remembers, per session id, the session object
	// its sessionPeerAddrs entry was bound under, so a reused id is
	// told apart from the session that still holds it
	// (conn.go bindSessionRoute).
	sessionRouteOwners sessionMap

	// routeBindMu serialises the session-route bindings with the
	// per-connection session counts they keep (conn.go
	// bindSessionRoute, unbindSessionRoute).
	routeBindMu sync.Mutex

	// tcpListener accepts the inbound TCP connections when
	// Config.TCP.Incoming is set; nil otherwise. tcpServeDone closes
	// when its accept loop returned.
	tcpListener  *tcp.Listener
	tcpServeDone chan struct{}

	// ble is the BLE side while the bridge is on the radio of Config.GATT
	// (ble.go).
	ble bleRuntime

	// reportExchangeOwner maps the bridge-initiated exchange an ongoing
	// subscription report currently rides ([mrp.ExchangeKey] with
	// Initiator=true, the bridge's role) to the owning subscription ID,
	// so the peer's IM StatusResponse on that exchange can be attributed
	// back to the subscription. subReportExchange is the reverse map
	// (subID → key) that keeps the table at one entry per live
	// subscription: a new report replaces the previous exchange, and
	// every reap path drops both halves. matter.js keeps the same
	// association as ServerSubscription.#currentSendExchange.
	//
	// map[mrp.ExchangeKey]uint32 / map[uint32]mrp.ExchangeKey
	reportExchangeOwner sync.Map
	subReportExchange   sync.Map

	// resumption holds subscription persistence and the re-establishment
	// of former subscriptions after a restart (docs/adr/0008). See
	// subscription_persistence.go and subscription_reestablish.go.
	resumption resumptionState

	// bdx routes the BDX exchanges peers open to the attached responder
	// (bdx_responder.go).
	bdx bdxRouting

	// requiredPortsUnchecked, set by tests only, lets Start run without
	// the required ports ([ErrPortMissing]). Guarded by mu.
	requiredPortsUnchecked bool

	// chunkStatusResponseTimeoutOverride pins the per-chunk
	// StatusResponse wait bound ([Bridge.chunkStatusResponseTimeout])
	// for tests that must not sit through the derived MRP worst case;
	// zero (production) derives it.
	chunkStatusResponseTimeoutOverride time.Duration
}

// New constructs a Bridge. The snapshotter is required; when advertiser
// is nil the bridge falls back to [mdns.NewNoop], useful for tests and
// headless boot phases. When logger is nil the bridge uses
// [slog.Default].
//
// It takes no [endpoint.Store]: the topology arrives fully assembled
// from snap, so the bridge has nothing to look up. A host still needs a
// store — to build that topology — but it passes it to its assembler,
// not here.
//
// New does NOT touch the network — call [Start] for that.
func New(snap Snapshotter, advertiser mdns.Advertiser, cfg Config, logger *slog.Logger) (*Bridge, error) {
	if snap == nil {
		return nil, errors.New("bridge: snapshotter is required")
	}
	if cfg.TCP.MaxInboundConnections < 0 {
		return nil, fmt.Errorf("bridge: TCP.MaxInboundConnections %d is negative", cfg.TCP.MaxInboundConnections)
	}
	if cfg.OpenListener != nil && cfg.TCP.Incoming {
		return nil, ErrOpenListenerWithTCP
	}
	if cfg.AdvertiseTimeout == 0 {
		cfg.AdvertiseTimeout = 5 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	if advertiser == nil {
		advertiser = mdns.NewNoop()
	}

	br := &Bridge{
		clock:          clock.Or(cfg.Clock),
		cfg:            cfg,
		snapshotter:    snap,
		logger:         logger.With(slog.String("subsystem", "matter.bridge")),
		advertiser:     advertiser,
		sessions:       noopSessionLookup{},
		ackHandler:     noopAckHandler{},
		groupMessaging: noopGroupMessaging{},
		eventLog:       im.NewEventLog(),
		sigma1Replied:  make(map[HandshakeKey]sigma1Record),
	}
	br.eventLog.SetClock(br.clock)
	if err := br.seedCounters(); err != nil {
		return nil, err
	}
	return br, nil
}

// isNilPort reports whether a port an interface carries is absent: a nil
// interface, or a typed nil — a nil pointer, map, slice, func or channel
// such as (*operational.Manager)(nil) — which an Attach treats as no port
// rather than calling into it.
func isNilPort(port any) bool {
	if port == nil {
		return true
	}
	switch v := reflect.ValueOf(port); v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return v.IsNil()
	default:
		return false
	}
}

// assembleWithRequiredPorts is the part of [Bridge.Start] before any
// socket is bound: the required-port check and the initial topology
// assembly, which refuses a Groups server without group messaging
// ([Bridge.missingGroupMessaging]).
func (b *Bridge) assembleWithRequiredPorts(ctx context.Context) error {
	// The required ports (ErrPortMissing), before anything is assembled
	// or bound: a bridge without one would bind its socket, publish and
	// answer — wrongly. The PASE provider is not among them: it is
	// attached while a commissioning window is open and detached when it
	// closes, so a commissioned node starts without one on purpose.
	if err := b.missingRequiredPorts(); err != nil {
		return err
	}

	// The live PartsList of the root and the Aggregator, unless the host
	// attached its own (review II, R2-P5-apinode-13).
	b.installDefaultPartsListProviders()

	// --- Topology assembly ---
	// Group messaging is required once the assembled topology serves a
	// Groups cluster; the assembly refuses it, still before the socket is
	// bound.
	if err := b.reassembleLocked(ctx, nil); err != nil {
		return fmt.Errorf("bridge: initial topology: %w", err)
	}
	return nil
}

// requiredPortFixedLocked reports whether the required ports are fixed:
// from the moment a [Bridge.Start] claims the bridge until that Start
// failed or a [Bridge.Stop] finished, unless a test lifted the check
// (requiredPortsUnchecked). The caller holds b.mu.
func (b *Bridge) requiredPortFixedLocked() bool {
	return !b.requiredPortsUnchecked && (b.started || b.startClaim.Load())
}

// missingRequiredPorts returns, joined, the error of every required port
// not attached: the ACL lister ([endpoint.UnenforcedACL] counts as one),
// the session lookup and its fabric, subject and PASE resolvers, the
// session registry, the ACK tracker, the
// subscription manager and the CASE handler provider. nil when all are.
func (b *Bridge) missingRequiredPorts() error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.requiredPortsUnchecked {
		return nil
	}
	var missing []error
	if b.aclLister == nil {
		missing = append(missing, ErrACLListerMissing)
	}
	if _, detached := b.sessions.(noopSessionLookup); b.sessions == nil || detached {
		missing = append(missing, ErrSessionLookupMissing)
	} else {
		if !fabricResolutionWired(b.sessions) {
			missing = append(missing, ErrSessionFabricResolverMissing)
		}
		if !subjectResolutionWired(b.sessions) {
			missing = append(missing, ErrSessionSubjectResolverMissing)
		}
		if !paseResolutionWired(b.sessions) {
			missing = append(missing, ErrSessionPASEResolverMissing)
		}
	}
	if b.sessionRegistry == nil {
		missing = append(missing, ErrSessionRegistryMissing)
	}
	if b.ackTracker == nil {
		missing = append(missing, ErrAckTrackerMissing)
	}
	if b.subManager == nil {
		missing = append(missing, ErrSubscriptionManagerMissing)
	}
	if b.caseProvider == nil {
		missing = append(missing, ErrCaseHandlerProviderMissing)
	}
	return errors.Join(missing...)
}

// missingGroupMessaging returns [ErrGroupMessagingMissing] when topo —
// the topology an assembly is about to serve, at Start and at every
// Reassemble — serves a Groups cluster on some endpoint and no group
// messaging is attached; nil otherwise.
func (b *Bridge) missingGroupMessaging(topo *endpoint.Topology) error {
	b.mu.RLock()
	_, detached := b.groupMessaging.(noopGroupMessaging)
	attached := b.groupMessaging != nil && !detached
	unchecked := b.requiredPortsUnchecked
	b.mu.RUnlock()
	if attached || unchecked || topo == nil {
		return nil
	}
	for _, ep := range topo.Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv != nil && srv.MatterDescribe().ID == groupsdef.ClusterID {
				return ErrGroupMessagingMissing
			}
		}
	}
	return nil
}

// unattachedRootGeneralCommissioning returns
// [ErrRootGeneralCommissioningUnattached] when topo's root serves a
// GeneralCommissioning server and attached is false — no
// [Bridge.AttachRootClusters] set replaced the snapshot's root servers, so
// the server holds no port of this bridge; nil otherwise, and nil while a
// test lifted the required-port check.
func (b *Bridge) unattachedRootGeneralCommissioning(topo *endpoint.Topology, attached bool) error {
	b.mu.RLock()
	unchecked := b.requiredPortsUnchecked
	b.mu.RUnlock()
	if attached || unchecked || topo == nil {
		return nil
	}
	root := topo.FindByID(0)
	if root == nil {
		return nil
	}
	for _, srv := range endpoint.ClusterServers(root) {
		if srv != nil && srv.MatterDescribe().ID == generalCommissioningClusterID {
			return ErrRootGeneralCommissioningUnattached
		}
	}
	return nil
}

// seedCounters starts the unsecured message counter and the exchange-id
// counter at random values, as both references start them, so a process
// restart does not replay the same numbers from 1.
//
// The unsecured counter starts at a random 28-bit value plus one, the
// first message taking the next: matter.js
// packages/protocol/src/protocol/MessageCounter.ts:60
// `this.messageCounter = (crypto.randomUint32 >>> 4) + 1;`, the global
// unencrypted counter of SessionManager.ts:305; connectedhomeip
// src/transport/MessageCounter.h:57, :65 (a random 28-bit initial value).
// The exchange ids start at a random 16-bit value: matter.js
// ExchangeManager.ts:794-808 (`ExchangeCounter`, seeded with
// entropy.randomUint16); connectedhomeip src/messaging/ExchangeMgr.cpp:67
// `mNextExchangeId = chip::Crypto::GetRandU16();`.
func (b *Bridge) seedCounters() error {
	var seed [6]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return fmt.Errorf("bridge: counter seed: %w", err)
	}
	b.unsecuredCounter.Store(binary.BigEndian.Uint32(seed[:4])>>4 + 1)
	b.outboundExchangeID.Store(uint32(binary.BigEndian.Uint16(seed[4:])))
	return nil
}

// Start brings the bridge online: assembles the initial topology,
// constructs the dispatcher and opens the UDP listener. It publishes
// no operational mDNS record: that waits for a fabric identity, which
// [Bridge.AnnounceFabric] publishes (publishOperationalRecord only logs
// the deferral).
//
// Start blocks only on the synchronous setup steps; the receive loop
// runs in a background goroutine. Returns immediately when the
// listener is bound and the goroutine is running. ctx bounds those setup
// steps only: the receive loop and the handlers run under the bridge's
// own context, which [Bridge.Stop] ends — call Stop to tear everything
// down.
//
// Calling Start a second time on the same instance returns
// [ErrAlreadyStarted]. A bridge is single-run: from the first
// [Bridge.Stop] on, Start returns [ErrStopped] — Stop closes what the
// bridge holds, the advertiser among them, and a host that comes back
// builds a new bridge. A Start that failed leaves the bridge startable,
// and leaves nothing of its assembly installed: [Bridge.Topology] and
// [Bridge.Dispatcher] return nil, the servers it assembled are quiesced,
// and the device-type validation judges the next Start's topology as the
// first (review II, R2-P6-api-0606).
//
//nolint:contextcheck // serve/ack-pump goroutines run in a fresh context torn down explicitly via the stored serveCancel (Stop); rooting them in the caller ctx would race listener teardown
func (b *Bridge) Start(ctx context.Context) error {
	// Claim the started flag atomically so two concurrent Starts
	// can't both pass the check + race ahead to bind the same UDP
	// port. If any downstream step fails, the deferred reset gives
	// the caller a chance to retry without a stale flag blocking it.
	release, err := b.claimStart(ctx)
	if err != nil {
		return err
	}
	defer release()
	committed := false
	defer func() {
		if !committed {
			// The initial assembly may have wired the host's listeners;
			// a Start that failed after it leaves none behind (review II,
			// R2-P1-req2-06) — Stop on a bridge that never started does
			// not detach them. Nor does it leave what the assembly
			// installed (review II, R2-P6-api-0606).
			b.detachHostListeners()
			b.clearFailedAssembly(ctx)
			b.startClaim.Store(false)
		}
	}()

	// The required ports and the initial assembly, before anything is
	// bound.
	if err := b.assembleWithRequiredPorts(ctx); err != nil {
		return err
	}

	// --- UDP listener, and the TCP listener on its port ---
	listener, tcpListener, err := b.openTransports()
	if err != nil {
		return fmt.Errorf("bridge: udp: %w", err)
	}
	// A recovered panic counts in the listener and, through the hook, in
	// the attached metrics port (panics.recovered).
	listener.OnPanicRecovered(b.panicRecovered)
	if tcpListener != nil {
		tcpListener.OnPanicRecovered(b.panicRecovered)
	}

	// The previous run's subscriptions become the former ones before any
	// subscription of this run can be established — the serve loop below
	// is what admits the first — and only once nothing can fail Start any
	// more, so a failed Start leaves the store untouched. Mirrors matter.js
	// ServerNetworkRuntime running SubscriptionsServer.beginRun ahead of
	// installing the InteractionServer.
	b.beginSubscriptionRun()

	serveCtx, cancel := context.WithCancel(context.Background())
	// Before the serve goroutines start: the first datagram they hand to
	// a handler runs under the serve context, not under the fallback
	// that never ends (review II, W2-conc-09).
	b.mu.Lock()
	b.handlerCtx = serveCtx
	b.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := listener.ServeOrdered(serveCtx, message.SessionOrderKey, b.handleOrderedDatagram); err != nil {
			// The listener's own close ends Serve with nil, so an error
			// here means the socket is gone or failed every read: the node
			// no longer receives, which the operator must see.
			b.logger.Warn("matter.udp.serve.exit", slog.Any("err", err))
		}
	}()

	// The TCP accept loop runs under the same context: Stop's cancel
	// ends both. Every message goes through the transport-neutral
	// receive entry; a dropped connection evicts its sessions.
	var tcpDone chan struct{}
	if tcpListener != nil {
		tcpDone = make(chan struct{})
		go func() {
			defer close(tcpDone)
			// Serve retries a failed accept and returns nil on its close,
			// so an error means TCP is not served: the operator must see
			// it (review II, R2-P3-ctl-lan-04).
			if err := tcpListener.Serve(serveCtx, b.handleTCPMessage, b.handleTCPClose); err != nil {
				b.logger.Warn("matter.tcp.serve.exit", slog.Any("err", err))
			}
		}()
	}

	b.mu.Lock()
	b.listener = listener
	b.tcpListener = tcpListener
	b.tcpServeDone = tcpDone
	b.serveCancel = cancel
	b.serveDone = done
	b.started = true
	committed = true
	// A manager attached while Start ran found the run not started and
	// left the wiring to it; the initial assembly wired the manager it
	// saw then (review II, R2-P2-dr-req-05). An attach from here on finds
	// the run started and wires by itself.
	rewire, run := b.subManager != b.listenerManager, b.runGen
	// Spawn the ACK pump only when an AckTracker has been wired
	// (daemon's [Bridge.AttachAckTracker] call). Test setups that
	// skip the wiring leave the pump dormant, which is fine — the
	// bridge still answers individual datagrams; peers just see
	// retransmits instead of timely standalone ACKs.
	pumpTracker := b.ackTracker
	b.mu.Unlock()
	b.setBLERunning(true)
	if pumpTracker != nil {
		b.startAckPump()
	}
	if rewire {
		b.rewireListenersOfRun(run)
	}

	// Join the multicast group of every group with a member endpoint, and
	// follow membership changes from here on (ServerGroupNetworking).
	b.startGroupNetworking(listener)

	b.logger.Info(
		"matter.bridge.started",
		slog.String("listen", listener.LocalAddr().String()),
		slog.Int("endpoints", b.endpointCount()),
	)
	if tcpListener != nil {
		b.logger.Info("matter.tcp.listening",
			slog.String("listen", tcpListener.Addr().String()),
			slog.Bool("incoming", b.cfg.TCP.Incoming),
			slog.Bool("outgoing", b.cfg.TCP.Outgoing))
	}

	// --- mDNS advertise ---
	if err := b.publishOperationalRecord(ctx); err != nil {
		// Advertise failure is non-fatal — the bridge is live and a
		// commissioner can still find it via direct addressing. Log
		// loudly so operators know to investigate.
		b.logger.Warn("matter.mdns.publish",
			slog.Any("err", err),
			slog.String("hint", "bridge is operational; commissioners may need a direct address until DNS-SD recovers"))
	}

	return nil
}

// Reassemble re-runs the topology assembly against a fresh snapshot.
// Call after the model registry sees changes (device added / removed,
// channel configuration changed, …). The new topology and a fresh
// dispatcher swap in atomically so in-flight IM dispatches see a
// consistent view at every point.
//
// Returns [ErrNotStarted] when the bridge has not been [Start]ed, and
// [ErrGroupMessagingMissing] when the new topology serves a Groups
// cluster and no group messaging is attached, and
// [ErrRootGeneralCommissioningUnattached] when its root serves a
// GeneralCommissioning server that did not come through
// [Bridge.AttachRootClusters]; the served topology stays then.
//
// Concurrent Reassembles run one at a time from the snapshot to the swap:
// the one whose snapshot is taken later is installed later, so the live
// topology is always the newest snapshot the Snapshotter returned, and
// [Bridge.DeviceTypeViolations] describes it. A Reassemble waits for the
// one in progress until ctx ends, and returns ctx's error then (review
// II, R2-P6-conc-0603). The Snapshotter and the registration and
// unregistration of the host's notifiers run inside it: neither may wait
// for a Reassemble. One that waited across a [Bridge.Stop] returns
// [ErrNotStarted] without calling the Snapshotter.
//
// A Reassemble that overlaps a [Bridge.Stop] — it passed this check
// before the Stop ran — swaps nothing in and leaves no host listener
// registered once the run it began in is over; it returns
// [ErrNotStarted] (review II, R2-P1-req2-06).
func (b *Bridge) Reassemble(ctx context.Context) error {
	b.mu.RLock()
	started, run := b.started, b.runGen
	b.mu.RUnlock()
	if !started {
		return ErrNotStarted
	}
	return b.reassembleLocked(ctx, &run)
}

// clearFailedAssembly takes back what the initial assembly of a Start that
// failed installed: the topology and its dispatcher (a failed Start serves
// nothing), the servers' event emitters and transitions
// ([Bridge.reconcileQuiescers]), and the device-type validator's record of
// a topology that was never served — the next Start judges its own as the
// first and reports every violation it finds. Called with the lifecycle
// slot held, so no Reassemble or Stop runs beside it.
func (b *Bridge) clearFailedAssembly(ctx context.Context) {
	b.mu.Lock()
	assembled := b.topology
	b.topology = nil
	b.dispatcher = nil
	b.servedTopology = nil
	b.servedGen++
	if v := b.deviceTypes; v != nil {
		b.deviceTypes = endpoint.NewDeviceTypeValidator(v.Mode())
	}
	b.mu.Unlock()
	b.logLifecycle(b.reconcileQuiescers(ctx, assembled))
}

// logLifecycle logs what a reconcile outside Stop could not start or
// close: the topology it served stands, and the server's work ends or
// starts with its next use.
func (b *Bridge) logLifecycle(err error) {
	if err != nil {
		b.logger.Warn("matter.bridge.server_lifecycle_failed", slog.Any("err", err))
	}
}

// claimStart takes the start claim — [ErrAlreadyStarted] when a run or
// a Stop holds it — and then the lifecycle slot; the claim is given back
// when the slot cannot be had.
func (b *Bridge) claimStart(ctx context.Context) (release func(), err error) {
	if b.stopBegun.Load() {
		return nil, ErrStopped
	}
	if !b.startClaim.CompareAndSwap(false, true) {
		return nil, ErrAlreadyStarted
	}
	release, err = b.enterLifecycle(ctx)
	if err != nil {
		b.startClaim.Store(false)
		return nil, err
	}
	// A Stop that began while this Start waited for the lifecycle slot.
	if b.stopBegun.Load() {
		release()
		b.startClaim.Store(false)
		return nil, ErrStopped
	}
	return release, nil
}

// startAckPump runs the ACK pump of the run Start is bringing up until
// Stop cancels it.
//
//nolint:contextcheck // the pump runs in a fresh context torn down explicitly via the stored pumpCancel (Stop)
func (b *Bridge) startAckPump() {
	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		b.runAckPump(pumpCtx)
	}()
	b.mu.Lock()
	b.pumpCancel = pumpCancel
	b.pumpDone = pumpDone
	b.mu.Unlock()
}

// enterLifecycle waits for the lifecycle slot ([Bridge.lifecycle]) until
// ctx ends and returns its release. A free slot is always taken, whatever
// ctx's state: only the wait for a Start or Stop in progress is bounded by
// ctx, so a Stop with a context already done still tears the run down
// (review II, R2-P1-dr-req-01) — a select over both would pick ctx.Done()
// at random.
func (b *Bridge) enterLifecycle(ctx context.Context) (release func(), err error) {
	b.mu.Lock()
	if b.lifecycle == nil {
		b.lifecycle = make(chan struct{}, 1)
	}
	slot := b.lifecycle
	b.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("bridge: waiting for a start or stop in progress: %w", ctx.Err())
	}
}

// enterAssembly waits for the assembly slot ([Bridge.assembly]) until ctx
// ends and returns its release, which may be called more than once. A free
// slot is always taken, whatever ctx's state, as [Bridge.enterLifecycle]
// takes its own.
func (b *Bridge) enterAssembly(ctx context.Context) (release func(), err error) {
	b.mu.Lock()
	if b.assembly == nil {
		b.assembly = make(chan struct{}, 1)
	}
	slot := b.assembly
	b.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { <-slot }) }
	select {
	case slot <- struct{}{}:
		return release, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("bridge: waiting for an assembly in progress: %w", ctx.Err())
	}
}

// runEndedLocked reports whether the run a Reassemble began in (run, nil
// for Start's own assembly) is over. Caller holds b.mu.
func (b *Bridge) runEndedLocked(run *uint64) bool {
	return run != nil && (!b.started || b.runGen != *run)
}

// rewireListenersOfRun wires the host's value listeners onto the attached
// subscription manager for run, and detaches them again when a Stop ended
// run meanwhile — the wiring a Stop that set in before it missed.
func (b *Bridge) rewireListenersOfRun(run uint64) {
	generation := b.rewireMeasurementListeners()
	b.mu.RLock()
	ended := b.runEndedLocked(&run)
	b.mu.RUnlock()
	if ended {
		b.detachListenersOfGeneration(generation)
	}
}

// reassembleLocked is the shared implementation behind initial
// assembly (Start) and re-assembly (Reassemble). The locking is
// intentionally narrow — the snapshot+assemble work happens off b.mu,
// and only the swap into b.topology / b.dispatcher takes the write
// lock — but the assemblies themselves run one at a time, from the
// snapshot to the swap and the listener wiring that follows it
// ([Bridge.assembly]): a Reassemble whose snapshot was taken first is
// installed first, and a later one replaces it, never the other way
// round (review II, R2-P6-conc-0603). What follows the wiring — the
// superseded hooks drained, the quiescers reconciled, the PartsList
// changes announced, the host's hook — runs outside it, so a host hook
// that reassembles again does not wait for itself. run is the run a
// Reassemble began in ([Bridge.runEndedLocked]); nil for Start's
// assembly.
func (b *Bridge) reassembleLocked(ctx context.Context, run *uint64) error { //nolint:gocognit,gocyclo,funlen // single-purpose bridge topology reassembly with many endpoint/cluster branches
	releaseAssembly, err := b.enterAssembly(ctx)
	if err != nil {
		return err
	}
	defer releaseAssembly()
	// A Reassemble that waited for the slot across a Stop takes no
	// snapshot of the host's for a run that is over.
	b.mu.RLock()
	queuedPastStop := b.runEndedLocked(run)
	b.mu.RUnlock()
	if queuedPastStop {
		return ErrNotStarted
	}
	topology, err := b.snapshotter(ctx)
	if err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// A nil topology would surface much later as a nil dereference deep
	// in the dispatcher, on whichever commissioner request arrived first.
	// Fail where the mistake was made instead.
	if topology == nil {
		return errors.New("bridge: snapshotter returned a nil topology")
	}
	// Reattach the daemon-supplied root cluster servers to the fresh
	// root endpoint so reads on endpoint 0 (BasicInformation,
	// GeneralCommissioning, OperationalCredentials, …) keep resolving
	// after a Reassemble. Without this every Reassemble would clear
	// the root attribute surface and any in-flight commissioning
	// would fall through to UnsupportedCluster.
	//
	// Both sets are read under one lock so the fresh topology cannot mix
	// a root set from before an [Bridge.AttachRootClusters] with an
	// aggregator set from after the paired
	// [Bridge.AttachAggregatorClusters].
	b.mu.RLock()
	rootClusters := append([]contract.ClusterServer(nil), b.rootClusters...)
	aggregatorClusters := append([]contract.ClusterServer(nil), b.aggregatorClusters...)
	b.mu.RUnlock()
	if root := topology.FindByID(0); root != nil && len(rootClusters) > 0 {
		root.PublishClusterServers(rootClusters)
	}
	// Reattach the daemon-supplied Aggregator cluster servers to the
	// fresh Aggregator so its reads (Descriptor) keep resolving after a
	// Reassemble. Onto the endpoint with the Aggregator role only: a
	// topology without one mounts nothing, and a host endpoint numbered 1
	// keeps its own clusters (review 2026-11 W2-api-03).
	if agg := topology.Aggregator(); agg != nil && len(aggregatorClusters) > 0 {
		agg.PublishClusterServers(aggregatorClusters)
	}
	// A Groups server without group messaging: at Start as at a
	// Reassemble that brings the first one (the usual case of a bridge
	// whose devices appear after Start), the topology is refused and the
	// served one stays (C3 L5).
	if err := b.missingGroupMessaging(topology); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	// A GeneralCommissioning server the snapshot put on the root, not
	// AttachRootClusters: it holds no commissioning-sessions port, so the
	// topology is refused as one without group messaging is.
	if err := b.unattachedRootGeneralCommissioning(topology, len(rootClusters) > 0); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	if err := b.validateDeviceTypes(topology); err != nil {
		return fmt.Errorf("bridge: assemble: %w", err)
	}
	dispatcher := endpoint.NewTopologyDispatcher(topology)
	// Wire ACL enforcement onto the fresh dispatcher (Matter §9.10). A nil
	// lister leaves CheckACL denying every operational request — production
	// daemons attach a store-backed lister via AttachACLLister.
	b.mu.RLock()
	aclLister := b.aclLister
	auxACL := b.auxACL
	b.mu.RUnlock()
	dispatcher.SetACLLister(pinnableACL(aclLister))
	dispatcher.SetAuxiliaryACL(auxACL)
	// The response check after each server judges a cluster/core server's
	// hand-written response as the InvokeResponse carries it: through the
	// writer that encodes it (decision 343).
	dispatcher.SetResponseWriter(defaultCommandFieldsWriter)

	// Wire MatterEventReceiver-aware cluster servers so they can fire
	// events through the bridge's event emitter pipeline. The
	// materialised cluster slice is the authoritative set; walk every
	// endpoint (root + bridged) and inject ourselves as the emitter
	// on each receiver. Sources that implement the model-side wiring
	// helper (the per-channel button group's WireMatterSwitchHandler)
	// are subscribed to the cluster's Fire* surface so HM-pushed press
	// events flow through to subscribed Matter commissioners.
	//
	// Each wiring below registers an update hook on the underlying
	// press DP(s). The PREVIOUS topology's hooks are exchanged and
	// drained inside the swap section further down (under b.mu), not
	// here: two concurrent reassembles both wire fresh hooks off-lock,
	// and only the swap decides whose list survives — draining the
	// swapped-out list there guarantees every superseded hook set is
	// torn down exactly once (the loser's hooks are removed by the
	// winner's swap), so no stale hook keeps firing through its old
	// cluster instance and no physical press emits duplicate events.
	var switchUnsubs []func()
	for _, ep := range topology.Endpoints {
		if ep == nil {
			continue
		}
		// Root endpoint carries singleton clusters (BasicInformation,
		// GeneralDiagnostics, AccessControl) that emit StartUp /
		// ShutDown / BootReason / AccessControlEntryChanged events.
		// Bridged endpoints carry per-device clusters (GenericSwitch,
		// BridgedDeviceBasicInformation) that emit press / Reachable
		// events.
		//
		// ClusterServers resolves all three cases: the published set on
		// the root / aggregator, the materialised set everywhere else.
		for _, srv := range endpoint.ClusterServers(ep) {
			recv, ok := srv.(contract.EventReceiver)
			if !ok {
				continue
			}
			recv.SetMatterEventEmitter(b)
			if endpointSetter, ok := srv.(matterEndpointReceiver); ok {
				endpointSetter.SetEndpoint(ep.ID)
			}
			// If the cluster server exposes the GenericSwitch Fire*
			// surface and the endpoint's measurement source implements
			// the model-side wiring helper, subscribe so HM press
			// updates fan out as Matter events. The unsubscribe is
			// retained so the next reassemble tears the hook down.
			if !ep.IsRoot() {
				if emitter, ok := srv.(contract.SwitchEventEmitter); ok {
					if subscriber, ok := ep.Measurement.(matterSwitchSubscribable); ok {
						switchUnsubs = append(switchUnsubs, subscriber.WireMatterSwitchHandler(emitter))
					}
				}
				// A source that reports positions instead of gestures gets
				// the server's position input (cluster/switch), with the
				// same teardown on the next reassemble.
				if sink, ok := srv.(contract.SwitchPositionSink); ok {
					if reporter, ok := ep.Measurement.(matterSwitchPositionReporter); ok {
						switchUnsubs = append(switchUnsubs, reporter.WireMatterSwitchPositions(sink))
					}
				}
			}
		}
	}

	b.mu.Lock()
	if b.runEndedLocked(run) {
		// Stop ran while this was assembled: nothing is swapped into the
		// stopped bridge, and the switch hooks wired for it go again. The
		// SetEndpoint above re-armed a server a quiesce had stopped; the
		// reconcile quiesces it again unless a later run serves it
		// (review II, R2-P1-rw-04).
		b.mu.Unlock()
		runUnsubscribers(switchUnsubs)
		b.logLifecycle(b.reconcileQuiescers(ctx, topology))
		return ErrNotStarted
	}
	prevTopology := b.topology
	b.topology = topology
	b.servedTopology = topology
	b.servedGen++
	// The sources once more, under the lock of the swap: an Attach… that
	// ran since they were read above applied to the dispatcher this one
	// replaces.
	dispatcher.SetACLLister(pinnableACL(b.aclLister))
	dispatcher.SetAuxiliaryACL(b.auxACL)
	b.dispatcher = dispatcher
	staleSwitchUnsubs := b.switchUnsubscribers
	b.switchUnsubscribers = switchUnsubs
	hook := b.onReassembled
	b.mu.Unlock()
	// The topology is served: its assembly's commit runs now, before the
	// next assembly can take a snapshot. Outside b.mu: releasing a removed
	// key's state closes its Identify, which waits for a countdown whose
	// listeners may re-enter the bridge.
	topology.Commit()

	// The value listeners follow the swap, outside the lock: the host's
	// notifiers are called to unregister and to register, and their
	// callbacks re-enter the bridge (review II, W2-conc-07).
	generation := b.rewireMeasurementListeners()
	// A Stop that set in after the swap detaches what it finds; one that
	// set in before this wiring was installed missed it, so the wiring
	// goes again here — this wiring only: a Stop and the next Start that
	// ran meanwhile wired the new run's listeners, which stay (review II,
	// R2-P1-dr-req-05). The switch hooks need nothing here: the swap
	// installed them under the lock, so a Stop after it finds them and one
	// before it was refused above.
	b.mu.RLock()
	ended := b.runEndedLocked(run)
	b.mu.RUnlock()
	if ended {
		b.detachListenersOfGeneration(generation)
	}
	// The next assembly may take its snapshot now: this one is installed
	// and wired.
	releaseAssembly()

	// Drain the swapped-out press-DP hooks now that the new topology
	// is live. Doing this after the swap (instead of before wiring)
	// keeps concurrent reassembles safe: whichever swap runs last
	// drains its predecessor's list, so superseded hooks never leak
	// and never double-fire.
	for _, unsub := range staleSwitchUnsubs {
		if unsub != nil {
			unsub()
		}
	}

	// A server the new topology no longer carries stops whatever it runs
	// on its own (a transition), as matter.js closes a removed endpoint's
	// behaviors. Judged against the topology served when it runs, not this
	// one: a concurrent Reassemble may have swapped in after this one
	// (review II, R2-P1-rw-04).
	b.logLifecycle(b.reconcileQuiescers(ctx, prevTopology, topology))

	// A removed endpoint ends no subscription: the paths that name it
	// select nothing from then on, and the subscription's other paths go
	// on being reported. Mirrors matter.js
	// packages/node/src/node/integration/ProtocolService.ts:225-229 at
	// b25ed960 (deleteEndpoint drops the endpoint from the protocol
	// collections and nothing else; called at :323).

	// Notify active subscribers that Descriptor.PartsList has changed
	// on the endpoints that list the parts that moved. Mirrors
	// matter.js packages/node/src/behaviors/descriptor/
	// DescriptorServer.ts:27 — `this.reactTo(this.agent.get(IndexBehavior)
	// .events.change, this.#updatePartsList)` which writes
	// `this.state.partsList = numbers` on every topology mutation and
	// the reactive state engine automatically marks the attribute dirty
	// for all active subscriptions.
	//
	// In go-fabric the state is not reactive (Go structs have no
	// observable fields), so we call OnAttributeChanged explicitly after
	// the topology swap. The manager propagates the dirty mark to every
	// wildcard or concrete subscription that covers
	// (endpoint, 0x001D, 0x0003); the next Tick flushes the report.
	// Covers both the ADD case (new endpoint appeared) and the REMOVE case
	// (endpoint vanished) — any topology change triggers the notification.
	// chip equivalent: src/app/clusters/descriptor/descriptor.cpp +
	// emberAfSetDynamicEndpoint which calls
	// MatterReportingAttributeChangeCallback for Descriptor.PartsList.
	//
	// The endpoints marked are the root, the Aggregator by its role — not
	// endpoint 1 — and every endpoint whose own parts changed, with its
	// ancestors (review II, R2-P1-req2-13).
	if m := b.subscriptionManagerLocked(); m != nil {
		for _, epID := range partsListOwnersChanged(prevTopology, topology) {
			m.OnAttributeChanged(im.ConcreteAttributePath{
				Endpoint:     epID,
				Cluster:      0x001D, // Descriptor
				Attribute:    0x0003, // PartsList
				HasEndpoint:  true,
				HasCluster:   true,
				HasAttribute: true,
			})
		}
	}

	// An endpoint the new topology adds announces every attribute of its
	// clusters as changed, so a subscription that covers it reports the
	// endpoint's data, not only the PartsList that names it — and so does
	// an endpoint whose number stays but whose instance is new (a same-key
	// Replace, a Remove and an Add of the key in one batch: its clusters
	// are at new DataVersions, endpoint.Endpoint.SameInstance; issue #589,
	// decisions 592, 595). Judged once per reassembly, against the topology
	// this one replaces. Mirrors matter.js
	// packages/node/src/node/integration/ProtocolService.ts:290-296 at
	// db91886c (addCluster: "Cluster added, emit all attributes as
	// changed", the readable attributes without changes-omitted ones —
	// OnAttributeChanged drops those).
	if prevTopology != nil {
		b.announceNewEndpoints(ctx, prevTopology, topology, dispatcher)
	}

	// Topology.Bridged() is the authoritative bridged set: the assembler
	// always seeds root (EP 0) AND aggregator (EP 1), so any arithmetic
	// on len(Endpoints) drifts the moment a structural tier is added or
	// removed. The count leaves the daemon as the SPA-facing
	// `matter.endpoint_assembled` payload, so an off-by-one shows up as
	// a bridged device that does not exist.
	count := len(topology.Bridged())
	b.logger.Info("matter.bridge.reassembled",
		slog.Int("bridged_endpoints", count),
		slog.Int("total_endpoints", len(topology.Endpoints)))

	if hook != nil {
		hook(count)
	}
	return nil
}

// partsListOwnersChanged names the endpoints whose Descriptor.PartsList a
// reassembly from prev to next may have moved: the root and the
// Aggregator always, and every endpoint whose direct parts — the
// endpoints that name it as their parent — differ, with its ancestors in
// next, whose PartsList lists descendants. prev may be nil.
func partsListOwnersChanged(prev, next *endpoint.Topology) []datatype.EndpointNumber {
	out := []datatype.EndpointNumber{0}
	if agg := next.Aggregator(); agg != nil && agg.ID != 0 {
		out = append(out, agg.ID)
	}
	directParts := func(t *endpoint.Topology) map[datatype.EndpointNumber][]uint16 {
		parts := map[datatype.EndpointNumber][]uint16{}
		if t == nil {
			return parts
		}
		for _, ep := range t.Endpoints {
			if ep != nil && ep.HasParentEndpointID && ep.ParentEndpointID != ep.ID {
				parts[ep.ParentEndpointID] = append(parts[ep.ParentEndpointID], uint16(ep.ID))
			}
		}
		for id := range parts {
			slices.Sort(parts[id])
		}
		return parts
	}
	before, after := directParts(prev), directParts(next)
	parentOf := map[datatype.EndpointNumber]uint16{}
	for _, ep := range next.Endpoints {
		if ep != nil && ep.HasParentEndpointID {
			parentOf[ep.ID] = uint16(ep.ParentEndpointID)
		}
	}
	seen := map[datatype.EndpointNumber]bool{}
	for _, id := range out {
		seen[id] = true
	}
	mark := func(id datatype.EndpointNumber) {
		for !seen[id] {
			seen[id] = true
			out = append(out, id)
			parent, ok := parentOf[id]
			if !ok {
				return
			}
			id = datatype.EndpointNumber(parent)
		}
	}
	owners := make([]uint16, 0, len(before)+len(after))
	for id := range before {
		owners = append(owners, uint16(id))
	}
	for id := range after {
		owners = append(owners, uint16(id))
	}
	slices.Sort(owners)
	for _, id := range slices.Compact(owners) {
		if !slices.Equal(before[datatype.EndpointNumber(id)], after[datatype.EndpointNumber(id)]) && next.FindByID(datatype.EndpointNumber(id)) != nil {
			mark(datatype.EndpointNumber(id))
		}
	}
	return out
}

// announceNewEndpoints marks every attribute of each endpoint in next
// that prev does not hold — by number, or by instance
// ([endpoint.Endpoint.SameInstance]) — changed on the subscription
// manager; see the call in reassembleLocked.
//
// The attributes are listed by a read under ctx without its values
// ([withoutValues]): ctx is the reassembly caller's, and a caller that
// reassembles from a command handler hands over the handler's ctx, whose
// request — its access check, its fabric filter — must not decide what
// every subscriber is told; each subscription's report is read under its
// own identity (R5-par-5106).
func (b *Bridge) announceNewEndpoints(ctx context.Context, prev, next *endpoint.Topology, dispatcher im.Dispatcher) {
	m := b.subscriptionManagerLocked()
	if m == nil || dispatcher == nil {
		return
	}
	ctx = withoutValues{ctx}
	known := make(map[datatype.EndpointNumber]*endpoint.Endpoint, len(prev.Endpoints))
	for _, ep := range prev.Endpoints {
		if ep != nil {
			known[ep.ID] = ep
		}
	}
	for _, ep := range next.Endpoints {
		if ep == nil {
			continue
		}
		if old, ok := known[ep.ID]; ok && ep.SameInstance(old) {
			continue
		}
		for _, rr := range dispatcher.Read(ctx, contract.InternalSubject(), im.ConcreteAttributePath{Endpoint: ep.ID, HasEndpoint: true}) { //nolint:contextcheck // ctx is the caller's without its values (withoutValues): its deadline and cancellation are inherited, its request is not (R5-par-5106)
			if rr.Status == im.StatusSuccess {
				m.OnAttributeChanged(rr.Path)
			}
		}
	}
}

// withoutValues is a context that keeps its parent's deadline and
// cancellation and carries none of its values.
type withoutValues struct{ context.Context }

// Value implements [context.Context]: no value.
func (withoutValues) Value(any) any { return nil }

// SetOnReassembled wires the post-Reassemble hook. The bridge calls
// the supplied closure with the freshly-assembled bridged-endpoint
// count (excluding the root and the aggregator) after every successful
// reassembly — initial Start, manual Reassemble, and any
// allowlist-driven re-build.
// Pass nil to detach.
func (b *Bridge) SetOnReassembled(fn func(endpointCount int)) {
	b.mu.Lock()
	b.onReassembled = fn
	b.mu.Unlock()
}

// SetOnAttributeChange wires the attribute-change hook: fn hears every
// change a mounted cluster server reports through its
// [contract.AttributeChangeNotifier] (or its report view,
// [contract.AttributeReportNotifier]) on any endpoint, with the endpoint,
// the cluster and the change as reported — its attribute ids and
// origin, no value — after the subscriptions marked it dirty. It runs
// on the goroutine of the change; nil detaches.
func (b *Bridge) SetOnAttributeChange(fn func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change)) {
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
// outside the bridge's locks; nil detaches.
func (b *Bridge) SetOnEvent(fn func(im.EventRecord)) {
	if fn == nil {
		b.onEvent.Store(nil)
		return
	}
	b.onEvent.Store(&fn)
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
// [Bridge.switchUnsubscribers] and drained on the next reassemble.
type matterSwitchSubscribable = contract.SwitchGestureSource

// matterSwitchPositionReporter is [contract.SwitchPositionSource], for the
// reason [matterSwitchSubscribable] gives; its closure is drained the same
// way.
type matterSwitchPositionReporter = contract.SwitchPositionSource

// SetOnFabricRemoved wires the post-RemoveFabric hook, nil-safe. Used by the daemon's
// WS-event publisher; the operational + subscription manager
// cleanup runs separately on [core.OperationalCredentials.OnFabricRemoved].
func (b *Bridge) SetOnFabricRemoved(fn func(fabricIndex datatype.FabricIndex)) {
	b.mu.Lock()
	b.onFabricRemoved = fn
	b.mu.Unlock()
}

// EmitFabricLeavingContext flushes the subscriptions of a fabric that is
// about to be removed — what they owe goes to the wire now, before the
// fabric's rows and with them its ACL go — so the Leave event the node
// emits first still reaches its subscribers, those of the session
// carrying the RemoveFabric command (ctx is the command's context)
// included: the command hands that session's turn on first, so the
// peer's answer to the flushed report is not queued behind it (review
// II, R2-P1-req2-04; matter.js's leave closes the fabric's sessions one
// after another and excepts none, the invoking one included —
// Fabric.ts:459-463 at db91886c, each one's shutdown logic awaited at
// packages/protocol/src/session/Session.ts:313). Mirrors matter.js
// packages/protocol/src/fabric/Fabric.ts:456-466 at b25ed960 `leave`: the
// leaving event (BasicInformationServer's Leave, BasicInformationServer.ts:175,
// :186-188), then every session of the fabric runs closeSubscriptions
// with a flush (NodeSession.ts:383-395, closeSubscriptions). The fabric's
// delete follows. Each subscription's flush is one report carrying its
// events and attributes (the bridge's report sender, a
// [subscription.Report] with Flush set), and it
// waits for the peer's StatusResponse before the flush returns, as the
// matter.js flush awaits its update (ServerSubscription.ts:773-783,
// #flush) — within 500 ms, as matter.js's closed subscription waits
// (InteractionMessenger.ts:844 at b25ed960) — so the CloseSession that
// follows cannot overtake the report. A refused flush report terminates
// the subscription ([Bridge.closeRefusedFlush]).
// Needs the subscription manager attached; without it there is nothing
// to flush.
func (b *Bridge) EmitFabricLeavingContext(ctx context.Context, fabricIndex datatype.FabricIndex) {
	m := b.subscriptionManagerLocked()
	if m == nil {
		return
	}
	if invoking := mattercore.InvokeSessionIDFromContext(ctx); invoking != 0 && m.CountBySession()[invoking] > 0 {
		sessionturn.Leave(ctx)
	}
	m.FlushFabric(ctx, fabricIndex, 0)
}

// EmitFabricRemovedContext is [Bridge.EmitFabricRemoved] for a removal
// the host learns about inside the RemoveFabric command (ctx is the
// command's context): it also ends every secure session of the removed
// fabric. Every session but the one carrying the command is told with a
// CloseSession and closed at once; the invoking session, which must still
// carry the NOCResponse, is closed once the command's response is out,
// without a CloseSession. Outside a command every session of the fabric
// is told and closed at once. Without the close a controller whose fabric
// is gone kept being answered on it (TC-CADMIN-1.15 step 12). The close
// runs through [SessionRegistry.CloseFabric]; without an attached
// registry there is no session to close.
//
// Mirrors matter.js packages/protocol/src/fabric/Fabric.ts:447-457 at
// db021da0 `leave(currentExchange)` (OperationalCredentialsServer.ts:425
// `fabric.leave(this.context.exchange)`): each session of the fabric runs
// `initiateClose` — a session without active exchanges closes at once and
// its close emits gracefulClose (NodeSession.ts:367-377, :414-425 at db021da0), which the
// ExchangeManager answers with a CloseSession on a fresh exchange
// (ExchangeManager.ts:767, :790-800 at b25ed960 #sendCloseSession); the session of the
// current exchange defers its close until that exchange ends
// (NodeSession.ts:372-375, :384-392; Session.ts:315-317). `delete` →
// `#closeSessions` (Fabric.ts:464-488) then force-closes what is left with
// the current exchange: `NodeSession.initiateForceClose` marks the
// session peer-lost (NodeSession.ts:379-382), so the deferred close of the
// invoking session emits no gracefulClose — it closes after its exchange
// without a CloseSession.
func (b *Bridge) EmitFabricRemovedContext(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.emitFabricRemoved(ctx, fabricIndex)
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return
	}
	invoking := mattercore.InvokeSessionIDFromContext(ctx)
	b.closeFabricSessionsGracefully(reg, fabricIndex, invoking)
	closeNow := func() {
		reg.CloseFabric(fabricIndex)
		// An event of a session that closed itself while the response
		// was out (the peer's CloseSession, a TCP drop) was recorded
		// with the removed index after emitFabricRemoved forgot it
		// (review II, R3-sec-3403, decision 578).
		b.diagRing().ForgetFabric(fabricIndex)
	}
	if !im.DeferAfterResponse(ctx, closeNow) {
		closeNow()
	}
}

// CloseFabricSessionsExcept ends every secure session of fabricIndex but
// exceptSessionID (0: none is kept), telling each peer with a
// CloseSession before its keys go. The host calls it after UpdateNOC
// rotated the fabric's operational identity, with the session that
// carried the command as exceptSessionID so the NOCResponse still
// reaches the wire. The close runs through
// [SessionRegistry.CloseFabricExcept]; without an attached registry there
// is no session to close.
//
// Mirrors matter.js packages/protocol/src/fabric/Fabric.ts:432-439 at
// db021da0 `replaced(currentExchange)` (OperationalCredentialsServer.ts:373):
// each session of the fabric runs `initiateClose`, whose close emits
// gracefulClose and so a CloseSession (NodeSession.ts:367-377, :414-425 at db021da0;
// ExchangeManager.ts:767, :790-800 at b25ed960), before `initiateForceClose`. The
// invoking session is kept open here, where matter.js closes it after its
// exchange without a CloseSession (the force close marks it peer-lost,
// NodeSession.ts:379-382, and spares the invoking exchange,
// Session.ts:336-340); keeping it is the existing rule of
// operational.Manager.CloseFabricExcept, which this does not change.
func (b *Bridge) CloseFabricSessionsExcept(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return
	}
	b.notifyFabricSessionsClosing(fabricIndex, exceptSessionID)
	reg.CloseFabricExcept(fabricIndex, exceptSessionID)
}

// CloseFabricSessionsAfterUpdate is the session teardown of UpdateNOC:
// every other session of fabricIndex is told with a CloseSession and
// closed at once ([Bridge.CloseFabricSessionsExcept]), and the session
// that carried UpdateNOC — named by ctx — is closed after its response,
// without a CloseSession. Mirrors matter.js Fabric.replaced
// (Fabric.ts:432-439): every session of the fabric runs
// initiateForceClose, the invoking one included, which closes once its
// exchange ends and, marked peer-lost, sends nothing
// (NodeSession.ts:379-382, :419-425). The controller reconnects with
// CASE under the new NOC.
//
// A CASE handshake on fabricIndex that has not finished is aborted first,
// one this node answers ([Bridge.abortFabricHandshakes]) and one it opened
// ([Bridge.abortFabricInitiations]): it would complete under the replaced
// NOC. connectedhomeip aborts a pending establishment on the updated
// fabric in either role (src/protocols/secure_channel/CASESession.h:149-153,
// CASESession.cpp:423-433 at 6170af84); matter.js has no listener that
// ends a handshake in flight (review II, R2-P6-sec-2412, owner decision
// 233).
func (b *Bridge) CloseFabricSessionsAfterUpdate(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.abortFabricHandshakes(fabricIndex)
	b.abortFabricInitiations(fabricIndex)
	invoking := mattercore.InvokeSessionIDFromContext(ctx)
	b.CloseFabricSessionsExcept(fabricIndex, invoking)
	if invoking == 0 {
		return
	}
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return
	}
	closeNow := func() { _ = reg.Close(invoking) }
	if !im.DeferAfterResponse(ctx, closeNow) {
		closeNow()
	}
}

// closeFabricSessionsGracefully tells every live session of fabricIndex
// but invoking with a CloseSession and closes them at once
// ([SessionRegistry.CloseFabricExcept]); with no invoking session they
// close with the rest of the fabric in the caller's CloseFabric.
func (b *Bridge) closeFabricSessionsGracefully(reg SessionRegistry, fabricIndex datatype.FabricIndex, invoking datatype.SessionID) {
	b.notifyFabricSessionsClosing(fabricIndex, invoking)
	if invoking == 0 {
		return // the caller's CloseFabric closes them all at once
	}
	reg.CloseFabricExcept(fabricIndex, invoking)
}

// notifyFabricSessionsClosing sends a CloseSession on every live secure
// session of fabricIndex the bridge has a route for, except
// exceptSessionID, while its keys are still live. A session the bridge
// never routed a message of has no address to tell; it closes silently.
// The fabric of a session is read from the [SessionLookup]'s
// [SessionFabricResolver]; without one nothing is sent.
func (b *Bridge) notifyFabricSessionsClosing(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	resolver, ok := lookup.(SessionFabricResolver)
	if !ok || fabricIndex == 0 {
		return
	}
	var sids []datatype.SessionID
	b.sessionPeerAddrs.Range(func(sid datatype.SessionID, _ any) bool {
		if sid != datatype.UnsecuredSessionID && sid != exceptSessionID {
			sids = append(sids, sid)
		}
		return true
	})
	slices.Sort(sids)
	for _, sid := range sids {
		if fi, known := resolver.FabricFor(sid); !known || fi != fabricIndex {
			continue
		}
		sess, live := lookup.Lookup(sid)
		if !live || sess == nil {
			continue
		}
		b.sendCloseSessionReport(sid, sess)
	}
}

// EmitFabricRemoved is the bridge-side dispatch helper the daemon
// invokes inside its [core.OperationalCredentials.OnFabricRemoved]
// callback. Forwards to whatever closure the daemon wired via
// [SetOnFabricRemoved]; nil-safe. It drops the removed fabric's index from
// the diagnostics ring once, at the call, and closes none of the fabric's
// sessions: an event a session of the fabric records afterwards carries the
// index again. A host that ends those sessions itself calls
// [Bridge.EmitFabricRemovedContext] instead, which forgets the index again
// after it closed them through a [SessionRegistry] that can close by fabric
// (review II, R3-sec-3403, decision 584).
func (b *Bridge) EmitFabricRemoved(fabricIndex datatype.FabricIndex) {
	b.emitFabricRemoved(context.Background(), fabricIndex)
}

// emitFabricRemoved is [Bridge.EmitFabricRemoved] under ctx, which bounds
// the persisted-subscription cleanup (its cancellation does not: the
// cleanup outlives the command that removed the fabric).
func (b *Bridge) emitFabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	// A removed fabric's subscriptions can never be re-established.
	b.forgetFabricSubscriptions(ctx, fabricIndex)
	// A window it opened no longer has an admin fabric.
	if win := b.CommissioningWindow(); win != nil {
		win.FabricRemoved(fabricIndex)
	}
	// Its groups go with it: keys, group table, reception state and the
	// multicast memberships only it used.
	b.groupMessagingPort().ForgetFabric(fabricIndex)
	// Its index leaves the diagnostics ring's events: the index is
	// allocated again, and its next holder must not read the removed
	// fabric's sessions as its own (review II, R3-sec-3403, decision
	// 578).
	b.diagRing().ForgetFabric(fabricIndex)
	// And its scenes (fabric-scoped scene table entries).
	if topo := b.Topology(); topo != nil {
		for _, ep := range topo.Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				ep.ForgetFabricScenes(fabricIndex) //nolint:contextcheck // parts included; a removal's consequence, which no request bounds (store/doc.go, store errors)
				// The state a device's cluster server keeps for the
				// fabric (the Thermostat's atomic writes, the TLS
				// tables): contract.FabricScopedState, the one removal
				// path — the node's fan-out when the node runs the
				// bridge, here for a host that runs it without the node
				// (review II, R2-P5-apidev-09).
				if !b.fabricStateByNode.Load() {
					b.dropFabricState(context.WithoutCancel(ctx), ep, fabricIndex)
				}
			}
		}
	}
	b.mu.RLock()
	hook := b.onFabricRemoved
	b.mu.RUnlock()
	if hook != nil {
		hook(fabricIndex)
	}
}

// dropFabricState drops fabricIndex from every server of ep that holds
// state by fabric ([contract.FabricScopedState]); a server whose
// persistence refused is logged — the next reconcile drops what it kept.
func (b *Bridge) dropFabricState(ctx context.Context, ep *endpoint.Endpoint, fabricIndex datatype.FabricIndex) {
	for _, srv := range endpoint.ClusterServers(ep) {
		if s, ok := srv.(contract.FabricScopedState); ok {
			if err := s.MatterDropFabric(ctx, fabricIndex); err != nil {
				b.logger.Warn("matter.fabric.drop_state",
					slog.Int("endpoint", int(ep.ID)), slog.Uint64("cluster", uint64(srv.MatterDescribe().ID)),
					slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
			}
		}
	}
}

// AttachACLLister wires the Matter ACL source the IM dispatcher enforces
// against (Matter §9.10), a port [Bridge.Start] requires
// ([ErrACLListerMissing]). Production daemons MUST pass a store-backed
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
	// node with a fixed set of devices never runs (review II, W2-api-10).
	b.dispatcher.SetACLLister(pinnableACL(l))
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
// #applyFabricAcl installing `[...realAcl, ...auxiliary]` and
// FabricAccessControl.auxiliaryFeatureEnabled.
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
// first stays. From [Bridge.Start] on every call returns
// [ErrRequiredPortFixed] and changes nothing. So no caller that reaches
// the bridge replaces or detaches the window GeneralCommissioning's
// CASE-steal guard, the end of the window after CommissioningComplete,
// the attempt count and AdministratorCommissioning read (Fable W6 H2,
// W7 C6 H2'), and a refused call never takes the session owner from the
// window attached already (Fable W7 C6 N1).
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
	w.setSessionOwner(b.closePASESessionsOnRevoke)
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
	default:
		b.commissioningWindow = w
		b.attemptWindow.Store(w)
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
	w.setSessionOwner(nil)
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

// AttachRootClusters wires the cluster servers the dispatcher answers
// for endpoint 0. Pass nil to clear (root endpoint reverts to no
// cluster servers — every read returns UnsupportedCluster). The
// supplied slice is defensively copied; subsequent mutations by the
// caller do not affect the bridge.
//
// Calling this after [Bridge.Start] swaps in the new servers on the
// next [Bridge.Reassemble] *and* on the live topology immediately —
// chip-tool that has already established a session and started
// reading must see the cluster set without waiting for a topology
// re-roll.
//
// The root's Descriptor among servers gets the bridge's live PartsList, as
// [Bridge.Start] installs it, unless the host attached its own provider
// ([Bridge.AttachRootPartsListProvider]) — before Start and after it alike
// (review II, R2-P6-api-0604). Then it gets the host's provider: an
// override holds for every later attach until the bridge stops (review II,
// R2-C2-api-0601).
//
// A server of GeneralCommissioning among servers must implement
// [contract.GeneralCommissioningServer]: the bridge attaches its
// [contract.CommissioningSessions] port, through which the server's
// fail-safe and its CommissioningComplete close the PASE sessions, its
// fail-safe counts a failed commissioning attempt, and — with a
// commissioning window attached ([Bridge.AttachCommissioningWindow],
// before this call or after it) — its CommissioningComplete ends the
// window. Without that the commissioning channel's implicit Administer
// grant would outlive the commissioning. One that does not is an error.
// The server keeps the first port attached: attaching it again from this
// bridge is a no-op, and a server that holds another bridge's port is
// refused with [contract.ErrCommissioningSessionsAttached]. With
// OperationalCredentials and AccessControl both among servers, they must
// implement [contract.AdminEntrySource] and [contract.AdminEntryReporter], which the bridge
// connects so the Administer entry AddNOC installs is reported as an ACL
// change — one registration of the bridge's, replaced by a later attach;
// one that does not is an error too. On an error no server is published:
// every capability check runs before the first server is touched, and the
// port is attached before anything else is wired. With several
// GeneralCommissioning servers among servers the port is attached to each
// in turn, so a refusal by a later one leaves the earlier ones holding
// the port (Fable W6 R2).
func (b *Bridge) AttachRootClusters(servers []contract.ClusterServer) error {
	cp := append([]contract.ClusterServer(nil), servers...)
	gcs, err := rootGeneralCommissioning(cp)
	if err != nil {
		return err
	}
	connectAdminEntry, err := rootAdminEntryLink(cp)
	if err != nil {
		return err
	}
	if err := b.attachGeneralCommissioning(gcs); err != nil {
		return err
	}
	// The bridge's admin-entry registration is its own: a second attach
	// replaces it, so the change is reported once.
	var stopAdminEntry func()
	if connectAdminEntry != nil {
		stopAdminEntry = connectAdminEntry()
	}
	b.mu.Lock()
	previousAdminEntry := b.stopAdminEntry
	b.stopAdminEntry = stopAdminEntry
	b.mu.Unlock()
	if previousAdminEntry != nil {
		previousAdminEntry()
	}
	b.wireDeviceLoad(cp)
	b.mu.Lock()
	b.rootClusters = cp
	if b.rootPartsByHost {
		setPartsListProvider(cp, b.rootPartsHost)
	} else {
		setPartsListProvider(cp, b.rootPartsList)
	}
	var replaced []contract.ClusterServer
	running := b.servedTopology != nil
	runCtx := b.handlerCtx
	if b.topology != nil {
		if root := b.topology.FindByID(0); root != nil {
			replaced = root.AttachedClusterServers()
			root.PublishClusterServers(cp)
		}
	}
	b.mu.Unlock()
	// On a running bridge the servers this attach took off the root are
	// closed and the ones it put there started, as a Reassemble that swaps
	// them does ([Bridge.reconcileQuiescers]): a replaced server's timer
	// would otherwise run on past Stop, which closes only what the
	// topology serves. Before Start, Start reconciles; after Stop nothing
	// runs. No ctx reaches this call: it runs on the run's context without
	// its cancellation, so the closes wait for their servers' own work as
	// long as it takes, as the attach did not bound them before either.
	if running && runCtx != nil {
		b.logLifecycle(b.reconcileWith(context.WithoutCancel(runCtx), reconcilable(replaced, 0), b.Topology()))
	}
	return nil
}

// PartsListProviderSetter is the duck-typed surface a root-endpoint
// Descriptor cluster (`0:0x001D`) implements so the daemon can wire a
// closure that returns the live bridged-endpoint set on every read.
// Defined here (instead of importing the cluster/core package
// directly) to avoid a bridge → core import cycle.
type PartsListProviderSetter interface {
	SetPartsListProvider(func() []datatype.EndpointNumber)
}

// AttachRootPartsListProvider walks the attached root clusters and
// installs the live PartsList provider on the Descriptor cluster
// (cluster ID 0x001D). Returns true when the provider was wired,
// false when no Descriptor is mounted. It is an override: without it,
// [Bridge.AttachRootClusters] and [Bridge.Start] install the bridge's own
// provider, every endpoint of the live topology but the root.
func (b *Bridge) AttachRootPartsListProvider(provider func() []datatype.EndpointNumber) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !setPartsListProvider(b.rootClusters, provider) {
		return false
	}
	b.rootPartsByHost, b.rootPartsHost = true, provider
	return true
}

// setPartsListProvider installs provider on the Descriptor (0x001D) among
// servers; false when none is mounted.
func setPartsListProvider(servers []contract.ClusterServer, provider func() []datatype.EndpointNumber) bool {
	for _, s := range servers {
		if s.MatterDescribe().ID == 0x001D {
			if setter, ok := s.(PartsListProviderSetter); ok {
				setter.SetPartsListProvider(provider)
				return true
			}
		}
	}
	return false
}

// installDefaultPartsListProviders gives the root's and the Aggregator's
// Descriptor the live PartsList — both full-family, computed from the
// bridge's own topology on every read — unless the host attached a
// provider of its own. The Aggregator's list leaves out the root's other
// children (an endpoint whose parent is the root, such as an OTA
// provider's), which are the root's parts, not its. A Descriptor that is
// not mounted gets nothing.
func (b *Bridge) installDefaultPartsListProviders() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.rootPartsByHost {
		setPartsListProvider(b.rootClusters, b.rootPartsList)
	}
	if !b.aggregatorPartsByHost {
		setPartsListProvider(b.aggregatorClusters, b.aggregatorPartsList)
	}
}

// rootPartsList is the root Descriptor's default PartsList
// ([Bridge.installDefaultPartsListProviders]): every endpoint of the live
// topology but the root.
func (b *Bridge) rootPartsList() []datatype.EndpointNumber {
	return b.liveEndpointIDs(func(ep *endpoint.Endpoint) bool { return !ep.IsRoot() })
}

// aggregatorPartsList is the Aggregator Descriptor's default PartsList
// ([Bridge.installDefaultPartsListProviders]): every endpoint of the live
// topology but the root, the Aggregator and the root's other children.
func (b *Bridge) aggregatorPartsList() []datatype.EndpointNumber {
	return b.liveEndpointIDs(func(ep *endpoint.Endpoint) bool {
		return !ep.IsRoot() && !ep.IsAggregator() && (!ep.HasParentEndpointID || ep.ParentEndpointID != 0)
	})
}

// liveEndpointIDs returns the ids of the live topology's endpoints that
// pass keep, ascending; nil before the first assembly.
func (b *Bridge) liveEndpointIDs(keep func(*endpoint.Endpoint) bool) []datatype.EndpointNumber {
	topology := b.Topology()
	if topology == nil {
		return nil
	}
	ids := make([]datatype.EndpointNumber, 0, len(topology.Endpoints))
	for _, ep := range topology.Endpoints {
		if ep != nil && keep(ep) {
			ids = append(ids, ep.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// AttachAggregatorClusters wires the cluster servers the dispatcher
// answers for endpoint 1 (Aggregator). Bug C topology fix: matter.js's
// bridge pattern always lands the Aggregator on its own endpoint with
// Descriptor (mandatory) + optionally Identify. Apple Home walks
// RootNode.PartsList → Aggregator → Aggregator.PartsList → bridged
// devices; without a dedicated Aggregator endpoint the HAP service
// mapper renders the bridge as empty.
//
// Pass nil to clear. Calling this after [Bridge.Start] swaps in the
// new servers on the next [Bridge.Reassemble] and on the live topology
// immediately.
//
// The Aggregator's Descriptor among servers gets the bridge's live
// PartsList, as [Bridge.Start] installs it, unless the host attached its
// own provider ([Bridge.AttachAggregatorPartsListProvider]) — before Start
// and after it alike (review II, R2-P6-api-0604). Then it gets the host's
// provider: an override holds for every later attach (review II,
// R2-C2-api-0601).
func (b *Bridge) AttachAggregatorClusters(servers []contract.ClusterServer) {
	cp := append([]contract.ClusterServer(nil), servers...)
	b.mu.Lock()
	b.aggregatorClusters = cp
	if b.aggregatorPartsByHost {
		setPartsListProvider(cp, b.aggregatorPartsHost)
	} else {
		setPartsListProvider(cp, b.aggregatorPartsList)
	}
	if b.topology != nil {
		if agg := b.topology.Aggregator(); agg != nil {
			agg.PublishClusterServers(cp)
		}
	}
	b.mu.Unlock()
}

// AttachAggregatorPartsListProvider walks the attached aggregator
// clusters and installs the live PartsList provider on the Aggregator's
// Descriptor cluster (cluster ID 0x001D on endpoint 1). Returns true
// when the provider was wired, false when no Descriptor is mounted on
// the Aggregator. It is an override: without it,
// [Bridge.AttachAggregatorClusters] and [Bridge.Start] install the bridge's
// own provider, every bridged endpoint of the live topology.
func (b *Bridge) AttachAggregatorPartsListProvider(provider func() []datatype.EndpointNumber) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !setPartsListProvider(b.aggregatorClusters, provider) {
		return false
	}
	b.aggregatorPartsByHost, b.aggregatorPartsHost = true, provider
	return true
}

// Stop tears down the bridge: reports what every subscription owes,
// gracefully closes every secure session (best-effort CloseSession
// StatusReport per peer; each step capped by [stopSessionCloseBudget]),
// closes the UDP listener, withdraws
// every published mDNS record, and waits up to ctx's deadline for
// the serve goroutine to exit. Idempotent — a second call is a
// no-op. Safe to call after a failed [Start], and on a bridge never
// started: it withdraws and closes the advertiser and closes the
// commissioning window there too, so neither a record nor an open window
// outlives a bridge that can no longer start (review II,
// R2-P6-fsm-0605). The bridge is single-run:
// from the first Stop on, [Bridge.Start] returns [ErrStopped].
// A Stop that overlaps a Start waits for it, until ctx ends, and then
// stops its run; when that wait ends first Stop returns its error and has
// torn nothing down. A Stop with a context already done when no Start or
// Stop is running tears the run down all the same and cuts short only the
// waits ctx bounds; a wait cut short — by ctx or by its own budget —
// makes Stop return [ErrStopIncomplete] joined with the wait's error,
// after the whole teardown ran (review #109).
//
//nolint:funlen,gocyclo // one teardown sequence; its order is the contract, and split up it is no longer visible in one place
func (b *Bridge) Stop(ctx context.Context) error {
	// A Start still running finishes first; Stop then stops its run
	// (review II, R2-P1-req2-05). No Start is let in from here on.
	b.stopBegun.Store(true)
	release, err := b.enterLifecycle(ctx)
	if err != nil {
		return err
	}
	defer release()
	// The bridge's observer of the session registry goes once the
	// sessions are torn down below: the shutdown's closes still reach
	// [Bridge.SessionClosed], a close after Stop does not.
	defer b.releaseRegistryCloseObserver()
	defer b.releaseCaseEvictObserver()
	// Session farewell FIRST, while the listener can still ship the
	// CloseSession StatusReports — without it controllers keep stale
	// CASE sessions and show the bridge unresponsive for minutes after
	// a restart. The order is matter.js's at db021da0: the runtime's
	// stop() (ServerNetworkRuntime.ts:427-498) ends the sessions
	// (:456-459 prepareRuntimeShutdown → SessionManager.ts:1097-1113
	// closeAllSessions) before the exchanges and the transports close
	// (:475-490). The CloseSession is this module's: closeAllSessions
	// force-closes each session without one (the comment of
	// operational.Manager.CloseAllGraceful; owner decision 49). What the
	// subscriptions owe goes out before the sessions close.
	b.flushSubscriptionsForShutdown(ctx)
	// A revoked PASE session's deferred close ends here: the shutdown
	// closes every session next, and no deferral timer outlives Stop.
	b.dropPASECloses()
	b.closeSecureSessionsForShutdown()
	// Off the radio before the transports go: the advertisement stops,
	// the central is disconnected and the GATT service unregistered.
	b.stopBLEForShutdown(ctx)
	b.mu.Lock()
	if !b.started {
		b.mu.Unlock()
		// No run to end — none began, or Start failed and took its own
		// assembly back ([Bridge.clearFailedAssembly]) — but what the host
		// attached and published before goes as at the end of a run.
		b.closeAdvertiser() //nolint:contextcheck // shutdown path: each withdraw runs on a fresh timeout ctx, as at the end of a run
		b.stopCommissioningWindow()
		return nil
	}
	// Going offline loses the buffered events, as a real restart does; the
	// numbering continues. Without this the priming report of a
	// subscription re-established after Stop/Start replays the former
	// run's events (matter.js #4594: EventsBehavior clears a volatile
	// store when the node goes offline).
	b.eventLog.DropBuffered()
	listener := b.listener
	tcpListener := b.tcpListener
	tcpDone := b.tcpServeDone
	cancel := b.serveCancel
	done := b.serveDone
	pumpCancel := b.pumpCancel
	pumpDone := b.pumpDone
	b.listener = nil
	b.tcpListener = nil
	b.tcpServeDone = nil
	b.serveCancel = nil
	b.serveDone = nil
	// handlerCtx stays: the serve context, cancelled below. A handler
	// the ordered pool still dispatches after this point runs under a
	// cancelled context instead of one that never ends.
	b.pumpCancel = nil
	b.pumpDone = nil
	b.started = false
	b.runGen++
	b.servedTopology = nil
	b.servedGen++
	b.mu.Unlock()
	// The start claim is given back when this Stop has finished, not
	// here: what follows — the wait for the handlers in flight, the
	// host's listeners, the advertiser, the servers' transitions, the
	// commissioning window's timer — takes the run apart, and a
	// [Bridge.Start] let in before it is done had the run it had just
	// wired taken apart with it (review II, R2-P0-rv-A06: it served
	// without its value and switch listeners). Until then Start returns
	// [ErrAlreadyStarted].
	defer b.startClaim.Store(false)

	// Leave the multicast groups while the socket is still open.
	b.stopGroupNetworking()

	// Cancel first so the serve loop unwinds; Close as belt-and-braces
	// in case the listener wraps the context-cancel in its own way.
	if cancel != nil {
		cancel()
	}
	if pumpCancel != nil {
		pumpCancel()
	}
	if listener != nil {
		_ = listener.Close()
	}
	if tcpListener != nil {
		_ = tcpListener.Close()
	}
	// Each bounded wait that ends before what it waits for is reported:
	// the teardown goes on, and Stop returns ErrStopIncomplete with it.
	incomplete := b.waitServeStopped(ctx, listener, tcpListener, done, tcpDone)
	if err := b.waitBLEHandlers(ctx); err != nil {
		incomplete = append(incomplete, err)
	}
	if err := b.waitPumpStopped(pumpDone); err != nil {
		incomplete = append(incomplete, err)
	}

	// The host's notifiers are detached once nothing is served: a value
	// change no longer marks paths dirty on a stopped engine or emits
	// into the event log. Start's reassemble wires them again.
	b.detachHostListeners()

	// A session re-announce still running publishes on the advertiser;
	// the serve context's cancel above ends it, and it is gone before the
	// advertiser closes.
	b.reannounces.Wait()
	b.rolloverCloses.Wait()
	// A BDX responder (an OTA image transfer) runs under the handler
	// context the cancel above ended; it is gone before Stop returns.
	if !b.waitBDXResponders(ctx) {
		b.logger.Warn("matter.bridge.stop.bdx_responder_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: BDX responders: %w", ctx.Err()))
	}

	b.closeAdvertiser() //nolint:contextcheck // shutdown path: each withdraw runs on a fresh timeout ctx, not the cancelled serve ctx

	// A timer still running — a transition stepping a device, an Identify
	// countdown — acts for a node nobody can reach any more; end it. Stop
	// is terminal, so its matter.js counterpart is Node.close
	// (packages/node/src/node/Node.ts:237-257 at db91886c), which destroys
	// every endpoint's behaviors and so runs each one's
	// [Symbol.asyncDispose] (LevelControlServer.ts:765-770,
	// ColorControlServer.ts:1918-1923, IdentifyServer.ts:117-120) — not
	// Node.stop (:193-196), which takes the node offline and disposes none.
	if err := b.reconcileQuiescers(ctx, b.Topology()); err != nil {
		b.logger.Warn("matter.bridge.stop.server_close_incomplete", slog.Any("err", err))
		incomplete = append(incomplete, err)
	}

	// A CASE handshake answered in the run is over with it: its record's
	// deadline does not outlive Stop ([Bridge.endSigma1RecordsForStop]).
	b.endSigma1RecordsForStop()

	b.stopCommissioningWindow()

	if len(incomplete) > 0 {
		return errors.Join(append([]error{ErrStopIncomplete}, incomplete...)...)
	}
	return nil
}

// stopCommissioningWindow ends the attached commissioning window with the
// bridge: its expiry timer stops, so no timer stays armed on its clock
// after Stop (ADR 0026 P5), and it opens no more ([ErrStopped]).
func (b *Bridge) stopCommissioningWindow() {
	if w := b.CommissioningWindow(); w != nil {
		w.stopTimer()
	}
}

// closeAdvertiser withdraws every record the advertiser holds and closes
// it, once: a second [Bridge.Stop] finds it closed. Best effort — errors
// are logged but don't block teardown; an mDNS that cannot be reached on
// shutdown is no worse than one that was never published.
func (b *Bridge) closeAdvertiser() {
	if b.advertiser == nil {
		return
	}
	b.mu.Lock()
	closed := b.advertiserClosed
	b.advertiserClosed = true
	b.operationalByFabric = nil
	b.mu.Unlock()
	if closed {
		return
	}
	active := b.advertiser.Active()
	for i := range active {
		svc := &active[i]
		withdrawCtx, withdrawCancel := clock.WithTimeout(context.Background(), b.clk(), b.cfg.AdvertiseTimeout)
		//nolint:contextcheck // shutdown path: mDNS withdraw must run on a fresh timeout ctx, not the cancelled serve ctx
		if err := b.advertiser.Withdraw(withdrawCtx, svc.InstanceName, svc.ServiceType); err != nil {
			b.logger.Debug("matter.mdns.withdraw",
				slog.String("instance", svc.InstanceName),
				slog.Any("err", err))
		}
		withdrawCancel()
	}
	if err := b.advertiser.Close(); err != nil {
		b.logger.Debug("matter.mdns.close", slog.Any("err", err))
	}
}

// flushSubscriptionsForShutdown reports what every subscription owes —
// the pending events, the ShutDown event the node emitted a moment before
// among them, and the dirty attributes — before [Bridge.Stop] closes the
// sessions, one fabric's subscriptions beside the other's
// ([subscription.Manager.FlushFabric], each report waiting for its
// answer), bounded by ctx and by [stopSessionCloseBudget]. The
// subscriptions stay open; they close with their sessions right after,
// not terminated, so they stay persisted for the re-establishment on the
// next start (ADR 0008). A subscription engine the node stopped before
// still flushes; without a subscription manager or its flush reporter, or
// on a bridge that is not started, nothing is sent (review II,
// R2-P2-sess-03).
//
// Mirrors the flush of matter.js's shutdown at db021da0:
// ServerNode.ts:152-155 prepareRuntimeShutdown → SessionManager.ts:1097-1113
// closeAllSessions, which runs each session's closeSubscriptionsForShutdown
// (NodeSession.ts:326-329, a flush through the session; the subscription
// is closed without being terminated, ServerSubscription.ts:772-774) before
// the session ends.
func (b *Bridge) flushSubscriptionsForShutdown(ctx context.Context) {
	b.mu.RLock()
	started := b.started
	m := b.subManager
	b.mu.RUnlock()
	if !started || m == nil {
		return
	}
	fabrics := map[datatype.FabricIndex]struct{}{}
	for _, info := range m.Snapshot() {
		fabrics[info.FabricIndex] = struct{}{}
	}
	if len(fabrics) == 0 {
		return
	}
	ctx, cancel := clock.WithTimeout(ctx, b.clk(), stopSessionCloseBudget)
	defer cancel()
	var wg sync.WaitGroup
	for fabricIndex := range fabrics {
		wg.Go(func() { m.FlushFabric(ctx, fabricIndex, 0) })
	}
	wg.Wait()
}

// waitServeStopped waits, bounded by ctx, for the UDP and TCP serve loops
// to end and then for the handlers the UDP and TCP listeners dispatched
// (the TCP one's connection readers and close notifications too), so no
// cluster server or host port still runs once [Bridge.Stop] returns (the
// handler context was cancelled before, so a handler that honours it
// ends promptly). It returns one error per wait ctx ended first.
func (b *Bridge) waitServeStopped(ctx context.Context, listener *udp.Listener, tcpListener *tcp.Listener, done, tcpDone <-chan struct{}) []error {
	var incomplete []error
	if done != nil && !closedBefore(ctx, done) {
		b.logger.Warn("matter.bridge.stop.serve_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: UDP serve loop: %w", ctx.Err()))
	}
	if listener != nil {
		if err := listener.WaitIdle(ctx); err != nil {
			b.logger.Warn("matter.bridge.stop.handlers_timeout", slog.Any("err", err))
			incomplete = append(incomplete, fmt.Errorf("bridge: UDP handlers: %w", err))
		}
	}
	if tcpDone != nil && !closedBefore(ctx, tcpDone) {
		b.logger.Warn("matter.bridge.stop.tcp_serve_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: TCP serve loop: %w", ctx.Err()))
	}
	if tcpListener != nil {
		if err := tcpListener.WaitIdle(ctx); err != nil {
			b.logger.Warn("matter.bridge.stop.tcp_handlers_timeout", slog.Any("err", err))
			incomplete = append(incomplete, fmt.Errorf("bridge: TCP handlers: %w", err))
		}
	}
	return incomplete
}

// closedBefore waits, bounded by ctx, for ch to close and reports whether
// it did; a ch closed already counts as closed whatever ctx's state, so a
// Stop with a done context does not report a wait it did not need.
func closedBefore(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// reconcileQuiescers brings the servers with a [contract.Lifecycle] and
// the event-emitting ones of the topologies in touched in line with the
// topology the bridge serves now — none once Stop ended the run. A server
// it does not carry is closed (MatterClose) and loses its event emitter
// (SetMatterEventEmitter(nil), [contract.EventReceiver]), so an event it
// emits afterwards reaches no event log. One it carries is started
// (MatterStart; idempotent, so a server already running is not disturbed);
// one that takes events gets the emitter back, and one with a lifecycle
// its endpoint again (SetEndpoint), which re-arms a server a close stopped
// (cluster/energy EvseServer, cluster/thermo ThermostatServer) and stamps
// the number it serves at. Both calls take ctx; it returns their errors
// joined, each naming its cluster and endpoint.
//
// Reassembles are not serialised and each SetEndpoints the servers of its
// topology before it swaps it in, so a quiesce or a re-arm decided from
// one Reassemble's own topology goes wrong when another swaps in after it
// or a Stop ends the run meanwhile (review II, R2-P1-rw-04). This decides
// from the topology served when it runs, acts without a lock — a server
// may call back into the bridge — and decides again when the served
// topology changed while it acted: whichever swap or Stop changed it last
// leaves each server it touched as that topology serves it.
func (b *Bridge) reconcileQuiescers(ctx context.Context, touched ...*endpoint.Topology) error {
	return b.reconcileWith(ctx, nil, touched...)
}

// reconcileWith is [Bridge.reconcileQuiescers] over extra as well — servers
// no topology holds any more, such as the root servers an
// [Bridge.AttachRootClusters] replaced on the live topology — judged first.
func (b *Bridge) reconcileWith(ctx context.Context, extra []reconciledServer, touched ...*endpoint.Topology) error {
	var errs []error
	for {
		b.mu.RLock()
		served, gen := b.servedTopology, b.servedGen
		b.mu.RUnlock()
		at := map[contract.ClusterServer]uint16{}
		for _, srv := range reconciled(served) {
			at[srv.server] = uint16(srv.endpoint)
		}
		done := map[contract.ClusterServer]bool{}
		lists := make([][]reconciledServer, 0, 1+len(touched))
		lists = append(lists, extra)
		for _, topo := range touched {
			lists = append(lists, reconciled(topo))
		}
		for _, list := range lists {
			for _, r := range list {
				srv := r.server
				if done[srv] {
					continue
				}
				done[srv] = true
				id, serves := at[srv]
				errs = append(errs, b.reconcileServer(ctx, r, id, serves)...)
			}
		}
		b.mu.RLock()
		moved := b.servedGen != gen
		b.mu.RUnlock()
		if !moved {
			return errors.Join(errs...)
		}
	}
}

// reconcileServer is [Bridge.reconcileQuiescers]' step for one server
// r: closed and cut from the event log when the served topology does not
// carry it (serves false), else started, given the emitter back and, with
// a lifecycle, its endpoint id. It returns the start's or close's error.
func (b *Bridge) reconcileServer(ctx context.Context, r reconciledServer, id uint16, serves bool) []error {
	srv := r.server
	recv, receives := srv.(contract.EventReceiver)
	life, lives := srv.(contract.Lifecycle)
	var errs []error
	if !serves {
		if lives {
			if err := life.MatterClose(ctx); err != nil {
				errs = append(errs, fmt.Errorf("bridge: close the cluster 0x%04X server of endpoint %d: %w", uint32(srv.MatterDescribe().ID), r.endpoint, err))
			}
		}
		if receives {
			recv.SetMatterEventEmitter(nil)
		}
		return errs
	}
	if lives {
		if err := life.MatterStart(ctx); err != nil {
			errs = append(errs, fmt.Errorf("bridge: start the cluster 0x%04X server of endpoint %d: %w", uint32(srv.MatterDescribe().ID), r.endpoint, err))
		}
	}
	if !receives {
		return errs
	}
	recv.SetMatterEventEmitter(b)
	if !lives {
		return errs
	}
	if e, ok := srv.(matterEndpointReceiver); ok {
		e.SetEndpoint(datatype.EndpointNumber(id))
	}
	return errs
}

// reconciledServer is one server [Bridge.reconcileQuiescers] keeps in
// line, with the endpoint it is on.
type reconciledServer struct {
	server   contract.ClusterServer
	endpoint datatype.EndpointNumber
}

// reconciled lists the servers of topo that implement
// [contract.Lifecycle] or [contract.EventReceiver] and can be told
// apart: a value that can be compared — every pointer server. It judges
// the value, not its type: a server of a comparable type whose interface
// field holds a slice panics as a map key (review II, R4-api-4753,
// decision 618).
func reconciled(topo *endpoint.Topology) []reconciledServer {
	if topo == nil {
		return nil
	}
	var out []reconciledServer
	for _, ep := range topo.Endpoints {
		if ep == nil {
			continue
		}
		out = append(out, reconcilable(endpoint.ClusterServers(ep), ep.ID)...)
	}
	return out
}

// reconcilable lists the servers among servers, on endpoint id, that
// [reconciled] lists.
func reconcilable(servers []contract.ClusterServer, id datatype.EndpointNumber) []reconciledServer {
	var out []reconciledServer
	for _, srv := range servers {
		_, lives := srv.(contract.Lifecycle)
		_, receives := srv.(contract.EventReceiver)
		if (lives || receives) && comparableValue(srv) {
			out = append(out, reconciledServer{srv, id})
		}
	}
	return out
}

// lifecycles lists the servers of topo that implement
// [contract.Lifecycle] and can be told apart ([reconciled]).
func lifecycles(topo *endpoint.Topology) []contract.Lifecycle {
	var out []contract.Lifecycle
	for _, r := range reconciled(topo) {
		if q, ok := r.server.(contract.Lifecycle); ok {
			out = append(out, q)
		}
	}
	return out
}

// Topology returns the currently assembled topology. Returns nil
// before [Bridge.Start] and after a Start that failed (it takes its
// assembly back); after [Bridge.Stop], the topology the run served last.
// Safe to call concurrently with [Reassemble].
//
// It is the live tree, not a copy: the dispatcher serves requests from
// the same [endpoint.Topology] and its endpoints. Read it; do not
// append to Endpoints or change an endpoint's fields — that races
// every dispatch. The topology changes through the Snapshotter and
// [Reassemble] alone, which installs a new tree; a pointer kept across
// a Reassemble is the superseded one.
func (b *Bridge) Topology() *endpoint.Topology {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.topology
}

// Dispatcher returns the currently active IM dispatcher. Returns nil
// before [Bridge.Start] and after a Start that failed; after
// [Bridge.Stop], the dispatcher of the topology the run served last.
func (b *Bridge) Dispatcher() im.Dispatcher {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dispatcher == nil {
		return nil
	}
	return b.dispatcher
}

// EventLog returns the bridge's persistent event buffer. Callers
// (e.g. the IM ReadRequest handler) query it to answer historical
// event read requests (Matter §10.6.6, chip-tool `read-event-by-id`).
// Never nil.
func (b *Bridge) EventLog() *im.EventLog {
	return b.eventLog
}

// LocalAddr returns the effective UDP bind address — useful when
// Listen=":0" lets the OS pick the port. Returns nil when not started.
func (b *Bridge) LocalAddr() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.listener == nil {
		return ""
	}
	return b.listener.LocalAddr().String()
}

// effectiveUDPPort returns the port the UDP listener is actually bound
// to, falling back to the configured (or default) port before Start.
//
// `Config.Listen: ":0"` is a valid configuration — the OS then
// assigns an ephemeral port, and advertising the 5540 default instead
// points every commissioner's SRV lookup at a port nothing listens on.
// Mirrors matter.js packages/node/src/behavior/system/network/
// ServerNetworkRuntime.ts:243 at db91886c (`addTransports` writes the
// bound `ipv6Interface.port` into `network.operationalPort`) which
// ServerNetworkRuntime.ts:90 then reads when it constructs the
// MdnsAdvertiser.
func (b *Bridge) effectiveUDPPort() int {
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	if listener != nil {
		if addr := listener.LocalAddr(); addr != nil && addr.Port > 0 {
			return addr.Port
		}
	}
	return udpPort(b.cfg.Listen)
}

// endpointCount returns the count of bridged endpoints (excludes the
// root and the aggregator). Used only for logging.
func (b *Bridge) endpointCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.topology == nil {
		return 0
	}
	return len(b.topology.Bridged())
}

// handleDatagram is the inbound path for every Matter UDP datagram.
// Drives the full receive pipeline (header decode → session lookup
// → decryption → protocol dispatch → IM/SC handler call → reply
// send) via [Bridge.dispatch]. Errors at any layer are logged
// inside dispatch; the handler discards the result so the receive
// loop never stalls.
//
// Cancellation: dispatch runs under [Bridge.handlerCtx] which the
// serve goroutine derives from its own context at Start. A Stop()
// cancels handlerCtx so any blocked IM handler unwinds promptly.
func (b *Bridge) handleDatagram(buf []byte, src *net.UDPAddr) {
	ctx := b.handlerContext()
	_ = b.receive(ctx, buf, b.udpConn(src))
}

// udpConn is the UDP adapter of [transport.Conn] for a datagram from
// src: the bridge's listener plus the peer address. Built without a
// listener too (test paths that never Start); the reply path sends a
// UDP route through the listener snapshot it takes itself.
func (b *Bridge) udpConn(src *net.UDPAddr) *udp.Conn {
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	return listener.Conn(src)
}

// waitPumpStopped waits for the ACK pump's goroutine (pumpDone; nil
// without one) on its own bounded budget. If Stop's ctx already expired
// waiting for the serve loop, the pump still gets a fresh window —
// pumpCancel fired before, so the goroutine should already be unwinding.
// Without this, a slow serve-loop teardown burns the entire ctx and the
// pump select falls through immediately while the goroutine is still
// alive — that's the leak the original "Same context" branch was hiding.
// It returns an error when the grace ended first.
func (b *Bridge) waitPumpStopped(pumpDone chan struct{}) error {
	if pumpDone == nil {
		return nil
	}
	pumpStopCtx, pumpStopCancel := clock.WithTimeout(context.Background(), b.clk(), pumpStopGrace)
	defer pumpStopCancel()
	select {
	case <-pumpDone:
		return nil
	case <-pumpStopCtx.Done():
		b.logger.Warn("matter.bridge.stop.pump_timeout", slog.Duration("grace", pumpStopGrace))
		return fmt.Errorf("bridge: ACK pump not stopped within %v: %w", pumpStopGrace, pumpStopCtx.Err())
	}
}

// handlerContext returns the context every IM/SC handler call runs
// under: the serve context of the current run, set before the serve
// goroutines start and left in place — cancelled — by Stop. Returns
// context.Background for a bridge that was never started (no receive
// loop runs then; the default avoids a nil deref).
func (b *Bridge) handlerContext() context.Context {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.handlerCtx != nil {
		return b.handlerCtx
	}
	return context.Background()
}

// publishOperationalRecord publishes the operational `_matter._tcp`
// record via the configured advertiser once a real fabric identity
// exists. Apple's MatterSupport reads operational records to detect
// already-paired bridges; emitting a `0000…0000` placeholder
// (CompressedFabricID + NodeID both zero) at boot makes Apple think a
// stale bridge is on the network and silently aborts the new pairing.
//
// The post-AddNOC `AnnounceFabric` path publishes the record with the
// real CompressedFabricID + NodeID so chip-tool's
// `FindOperationalForStayActive` query still resolves once a fabric
// is installed.
//
// Pre-fabric callers receive `nil` and a debug log so the no-op is
// observable in traces.
func (b *Bridge) publishOperationalRecord(ctx context.Context) error { //nolint:unparam // signature reserved for the actual publish path; AnnounceFabric will return non-nil once wired
	_ = ctx
	b.logger.Debug("matter.mdns.operational.deferred",
		slog.String("hint", "no fabric installed yet — skipping `_matter._tcp` publish until AnnounceFabric"))
	return nil
}

// AnnounceFabric re-publishes the operational mDNS record with the
// supplied CompressedFabricID + NodeID so commissioners can resolve
// the bridge to its post-commissioning Matter identity (chip-tool's
// `FindOperationalForStayActive` queries `<compressed>-<node>._matter._tcp.local`).
//
// fabricIndex is the fabric the identity belongs to: the bridge records
// the published instance under it, and the "reconnect" and
// "retransmit" broadcast events of a session on that fabric reach this
// instance only.
//
// Idempotent — calling with the same values overwrites the prior
// publish. Errors fall back to a debug log; the advertiser itself
// reports its failure modes.
func (b *Bridge) AnnounceFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedFabricID [8]byte, nodeID datatype.NodeID) {
	if b.advertiser == nil {
		return
	}
	pubCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	opCfg := mdns.OperationalServiceConfig{
		Logger:             b.logger,
		CompressedFabricID: compressedFabricID,
		NodeID:             nodeID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		// HostName empty → the advertiser's MAC-derived default (mdns defaultHostName) so the
		// SRV target resolves via macOS Bonjour / Linux avahi A/AAAA.
		HostName: "",
		// T key: matter.js ServerNetworkRuntime.ts:345 at db021da0 sets
		// supportedTransports {tcpClient: outgoing, tcpServer: incoming}
		// for the operational advertisement only (MdnsAdvertisement.ts:205-206).
		TCPClient: b.cfg.TCP.Outgoing,
		TCPServer: b.cfg.TCP.Incoming,
		// The node's reported intervals (DeviceAdvertiser.ts:361-364); the
		// record caps them (mdns capAdvertisedIntervals).
		SessionIdleInterval:    uint32(b.cfg.SessionIntervals.Idle.Milliseconds()),            //nolint:gosec // G115: node bounds it to uint32
		SessionActiveInterval:  uint32(b.cfg.SessionIntervals.Active.Milliseconds()),          //nolint:gosec // G115: node bounds it to uint32
		SessionActiveThreshold: uint32(b.cfg.SessionIntervals.ActiveThreshold.Milliseconds()), //nolint:gosec // G115: node bounds it to uint16
	}
	// An ICD governs its own advertised intervals: the ICD key, its
	// threshold as SAT, and no SII while LIT (DeviceAdvertiser.ts:361-364,
	// IcdManagementServer.ts:482-495).
	if a, ok := b.icdAdvertisement(); ok {
		mode := a.Mode
		opCfg.ICD = &mode
		opCfg.SessionActiveThreshold = uint32(a.ActiveThreshold.Milliseconds()) //nolint:gosec // G115: a uint16 of milliseconds
		opCfg.OmitSessionIdleInterval = a.OmitIdleInterval
	}
	svc := mdns.BuildOperationalService(opCfg)
	if err := b.advertiser.Publish(pubCtx, svc); err != nil {
		b.logger.Debug("matter.mdns.fabric_publish",
			slog.String("instance", svc.InstanceName),
			slog.Any("err", err))
		return
	}
	b.setOperationalInstance(fabricIndex, svc.InstanceName)
	if b.advertiserIsNoop() {
		b.logger.Warn("matter.mdns.fabric_not_advertised",
			slog.String("instance", svc.InstanceName),
			slog.String("hint", "mdns_advertise=noop suppresses the operational record — controllers cannot resolve the bridge after commissioning"))
		return
	}
	b.logger.Info("matter.mdns.fabric_published",
		slog.String("instance", svc.InstanceName))
}

// WithdrawFabric retracts the operational `_matter._tcp` instance for
// the given (compressedFabricID, nodeID) identity — the counterpart to
// [Bridge.AnnounceFabric] for RemoveFabric and for an UpdateNOC that
// changed the NodeID. A republish alone cannot retire the record: the
// advertiser re-announces what it still holds, so the stale
// <compressedID>-<nodeID> instance keeps answering until its TTL and
// commissioners resolve an identity that no longer exists. Mirrors
// matter.js DeviceAdvertiser.ts:80-107, :109-112 at db021da0 (close the fabric's
// advertisements on update/delete before re-advertising). fabricIndex
// is the fabric the identity belonged to: the bridge forgets the
// instance it recorded for it, so no broadcast event reaches it again.
func (b *Bridge) WithdrawFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedFabricID [8]byte, nodeID datatype.NodeID) {
	if b.advertiser == nil {
		return
	}
	wCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	svc := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		Logger:             b.logger,
		CompressedFabricID: compressedFabricID,
		NodeID:             nodeID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		HostName:           "",
		TCPClient:          b.cfg.TCP.Outgoing,
		TCPServer:          b.cfg.TCP.Incoming,
	})
	b.forgetOperationalInstance(fabricIndex, svc.InstanceName)
	if err := b.advertiser.Withdraw(wCtx, svc.InstanceName, svc.ServiceType); err != nil {
		b.logger.Debug("matter.mdns.fabric_withdraw",
			slog.String("instance", svc.InstanceName),
			slog.Any("err", err))
		return
	}
	b.logger.Info("matter.mdns.fabric_withdrawn",
		slog.String("instance", svc.InstanceName))
}

// setOperationalInstance records instance as fabricIndex's operational
// service; index 0 (no fabric) records nothing.
func (b *Bridge) setOperationalInstance(fabricIndex datatype.FabricIndex, instance string) {
	if fabricIndex == 0 {
		return
	}
	b.mu.Lock()
	if b.operationalByFabric == nil {
		b.operationalByFabric = make(map[datatype.FabricIndex]string)
	}
	b.operationalByFabric[fabricIndex] = instance
	b.mu.Unlock()
}

// forgetOperationalInstance drops fabricIndex's record when it still
// names instance — a later AnnounceFabric for the same fabric (an
// UpdateNOC that changed the identity) is not undone by the withdraw of
// the old one.
func (b *Bridge) forgetOperationalInstance(fabricIndex datatype.FabricIndex, instance string) {
	b.mu.Lock()
	if b.operationalByFabric[fabricIndex] == instance {
		delete(b.operationalByFabric, fabricIndex)
	}
	b.mu.Unlock()
}

// operationalInstanceFor is the one lookup the broadcast events use: the
// instance name of fabricIndex's operational service. Index 0 (a session
// without a fabric) and an index with no announced service report false,
// and the event does nothing — matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:164-179 at db021da0
// returns when the session has no fabric, and
// packages/protocol/src/advertisement/Advertiser.ts:69-75 at db91886c
// (advertisementForFabric) finds no advertisement for a fabric that has
// none.
func (b *Bridge) operationalInstanceFor(fabricIndex datatype.FabricIndex) (string, bool) {
	if fabricIndex == 0 {
		return "", false
	}
	b.mu.RLock()
	instance, ok := b.operationalByFabric[fabricIndex]
	b.mu.RUnlock()
	return instance, ok
}

// CommissioningAdvertisement describes the parameters the bridge
// publishes on `_matterc._udp` while a commissioning window is open.
// All fields are stamped from the configured / ephemeral
// commissioning state held by the [CommissioningWindow] and the
// daemon's setup payload — the bridge itself does not know about
// passcodes.
type CommissioningAdvertisement struct {
	Discriminator     uint16
	VendorID          datatype.VendorID
	ProductID         uint16
	NodeLabel         string
	CommissioningMode uint8
	DeviceTypeID      datatype.DeviceTypeID
	// Hints is the record's pairing hint bitmap (`PH`,
	// [mdns.CommissionableServiceConfig].Hints); zero sends the default.
	Hints              mdns.PairingHints
	PairingInstruction string
	InstanceID         [8]byte

	// RotatingID is the optional Rotating Device Identifier, as
	// connectedhomeip generates it (generateRotatingDeviceIdAsBinary,
	// src/setup_payload/AdditionalDataPayloadGenerator.cpp:81 at
	// 6170af84; matter.js advertises no RI key,
	// packages/protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts:85-92
	// at db91886c) — 36 uppercase-hex characters when present, empty to
	// suppress the `RI` TXT key. Callers compute it via
	// [mdns.GenerateRotatingID] from a persisted UniqueID + LifetimeCounter
	// pair; the bridge merely forwards the precomputed value into the mDNS
	// service config.
	RotatingID string
}

// AnnounceCommissioning publishes the `_matterc._udp` record (with
// `_L<long>`, `_S<short>`, `_V<vendor>` subtypes per Matter §4.3.1.4)
// so commissioners discover the bridge by service-type filter while
// the window is open. Idempotent — a second call replaces the prior
// publish. A pairing hint and pairing instruction that do not belong
// together ([mdns.CommissionableServiceConfig.Validate]) are an error
// wrapping [mdns.ErrInvalidService], and nothing is published.
//
// The instance name is remembered on the bridge so
// [Bridge.WithdrawCommissioning] can withdraw the right record on
// window close.
func (b *Bridge) AnnounceCommissioning(ctx context.Context, params CommissioningAdvertisement) error {
	if b == nil || b.advertiser == nil {
		return nil
	}
	pubCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	cfg := mdns.CommissionableServiceConfig{
		Logger:             b.logger,
		InstanceID:         params.InstanceID,
		Discriminator:      params.Discriminator,
		VendorID:           params.VendorID,
		ProductID:          params.ProductID,
		CommissioningMode:  params.CommissioningMode,
		DeviceTypeID:       params.DeviceTypeID,
		DeviceName:         params.NodeLabel,
		Hints:              params.Hints,
		PairingInstruction: params.PairingInstruction,
		RotatingID:         params.RotatingID,
		Port:               uint16(b.effectiveUDPPort()), //nolint:gosec // the bound / parsed port is ≤ 65535; see #20
		// HostName empty → the advertiser's MAC-derived default (mdns defaultHostName) so the
		// SRV target resolves via macOS Bonjour / Linux avahi A/AAAA.
		HostName: "",
	}
	// A pairing hint and instruction that do not belong together are
	// refused, not advertised — matter.js throws in the advertisement's
	// constructor ([mdns.CommissionableServiceConfig.Validate]).
	if err := cfg.Validate(); err != nil {
		b.logger.Warn("matter.mdns.commissioning_invalid", slog.Any("err", err))
		return fmt.Errorf("matter.mdns.commissioning_publish: %w", err)
	}
	svc := mdns.BuildCommissionableService(cfg)
	if err := b.advertiser.Publish(pubCtx, svc); err != nil {
		b.logger.Warn("matter.mdns.commissioning_publish_err",
			slog.String("instance", svc.InstanceName),
			slog.Any("err", err))
		return fmt.Errorf("matter.mdns.commissioning_publish: %w", err)
	}
	b.mu.Lock()
	b.commissioningInstanceName = svc.InstanceName
	b.commissioningService = svc
	b.mu.Unlock()
	// The noop advertiser accepts every Publish without emitting a
	// single multicast packet. Logging "published" then sends an
	// operator hunting network problems while the record never left the
	// process — commissioners report "device not found" against a QR
	// code that is perfectly valid. Say what actually happened.
	if b.advertiserIsNoop() {
		b.logger.Warn("matter.mdns.commissioning_not_advertised",
			slog.String("instance", svc.InstanceName),
			slog.Int("discriminator", int(params.Discriminator)),
			slog.String("hint", "mdns_advertise=noop suppresses the commissionable record — commissioners cannot discover the bridge; set the host's mDNS advertiser (node.MDNSAdvertiser or Bridge.New's advertiser) to the mDNS responder (or leave it unset) for pairing"))
		return nil
	}
	b.logger.Info("matter.mdns.commissioning_published",
		slog.String("instance", svc.InstanceName),
		slog.String("host", svc.HostName),
		slog.Int("discriminator", int(params.Discriminator)))
	return nil
}

// advertiserIsNoop reports whether the wired advertiser puts nothing on
// the network ([mdns.Advertiser].Enabled false, mdns.Noop or a wrapper of
// it) — i.e. Publish calls succeed without any record reaching a
// controller.
func (b *Bridge) advertiserIsNoop() bool { return !mdns.IsEnabled(b.advertiser) }

// WithdrawCommissioning withdraws the most recent
// [Bridge.AnnounceCommissioning] publish so commissioners no longer
// discover the bridge once the window has closed. No-op when no
// publish is on record.
func (b *Bridge) WithdrawCommissioning(ctx context.Context) {
	b.mu.Lock()
	instance := b.commissioningInstanceName
	b.commissioningInstanceName = ""
	b.commissioningService = mdns.Service{}
	advertiser := b.advertiser
	b.mu.Unlock()
	if instance == "" || advertiser == nil {
		return
	}
	withdrawCtx, cancel := clock.WithTimeout(ctx, b.clk(), b.cfg.AdvertiseTimeout)
	defer cancel()
	if err := advertiser.Withdraw(withdrawCtx, instance, mdns.ServiceTypeCommissionable); err != nil {
		b.logger.Debug("matter.mdns.commissioning_withdraw",
			slog.String("instance", instance),
			slog.Any("err", err))
		return
	}
	b.logger.Info("matter.mdns.commissioning_withdrawn",
		slog.String("instance", instance))
}

// udpPort extracts the port from a "host:port" listen string. Returns
// the Matter default (5540) when the string is empty or malformed —
// the listener has already validated the bind, so this fallback only
// affects the advertised SRV record.
func udpPort(listen string) int {
	if listen == "" {
		return udp.MatterPort
	}
	for i := len(listen) - 1; i >= 0; i-- {
		if listen[i] == ':' {
			port := 0
			for _, c := range listen[i+1:] {
				if c < '0' || c > '9' {
					return udp.MatterPort
				}
				port = port*10 + int(c-'0')
			}
			if port == 0 {
				return udp.MatterPort
			}
			return port
		}
	}
	return udp.MatterPort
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

// ControllerRTT summarises how long paired Matter controllers are taking to
// acknowledge this bridge's reliable messages. Diagnostic only — see
// [mrpRTTWindow] for why this stays off the cluster surface.
//
// Safe on a nil bridge (Matter disabled), which reports an empty summary.
func (b *Bridge) ControllerRTT() MRPRTTStats {
	if b == nil {
		return MRPRTTStats{}
	}
	return b.outboundReliable.RTTStats()
}
