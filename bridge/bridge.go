// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/session/NodeSession.ts (matter.js) — pin lifts are followed function by function.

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
// ServerNetworkRuntime.ts:211-232). Every message enters through one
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
//     a datagram's session id into its keys and describes the session: its
//     auth mode, fabric, peer
//     node and CATs and this node's id on the fabric, from one read of the
//     session ([SessionDescriptor]). A session it does not describe has no
//     subject, and every request on it is refused. [NewOperationalSessionLookup] is the
//     lookup over the module's session table.
//   - AttachCaseHandlerProvider — required
//     ([ErrCaseHandlerProviderMissing]). The provider gives each exchange
//     its own CaseAdapter, so parallel CASE sessions of one controller,
//     which Apple Home was observed to open
//     (docs/matter-ecosystem-observations.md), do not share one; the attach
//     registers [Bridge.ForgetSigma1Replied] as its eviction observer, and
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
//     CloseSession before the attach — and makes the bridge the registry's
//     owner ([SessionRegistry].Own), which sends the farewells, announces
//     the node again and keeps the idle sessions that carry a
//     subscription. Commissioning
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
//   - AttachPaseHandlerProvider — optional on purpose: a standing PASE
//     acceptor, for a bridge whose commissioning window has no
//     [PaseAcceptorSource]. The host attaches it while a window is open and
//     detaches it when the window closes; a window with a source, as
//     node's, does both itself. Without an acceptor the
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
//   - The PartsList of the root and the Aggregator is the bridge's: it
//     installs the live list of both endpoints itself, from its own
//     topology, on the cluster/core Descriptor each AttachRootClusters /
//     AttachAggregatorClusters call hands it — before Start or after it —
//     and at Start. There is no host override.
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
//     PASE handshake only while no PASE acceptor is attached. A host
//     without the node facade gives its window a [PaseAcceptorSource], and
//     the acceptor comes and goes with the window; a standing acceptor
//     ([Bridge.AttachPaseHandlerProvider]) keeps PASE open after it. The window
//     is attached once: the same window again is a no-op, another one or nil is
//     refused, and from Start on the call returns ErrRequiredPortFixed.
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
//     initiator, and re-sends the priming report. A controller that is not
//     reached is tried again after growing pauses, and so is one that left
//     a running subscription's reports unanswered. A skipped piece drops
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
//   - AttachTracer — silent. Without a tracer no span is begun
//     (contract.SpanNames); with one the bridge's behaviour is unchanged.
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
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/loglimit"
	"thingfabric.dev/go-fabric/internal/restticker"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/sessionparams"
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
	// ErrEndpointVersion: the topology Start or a Reassemble assembles holds
	// an endpoint — a part, the root and the Aggregator included — without a
	// Matter version, or at another than the bridge's ([Config].Version): its
	// Descriptor would be missing, or list device types at revisions the node
	// does not state elsewhere. The error names the endpoint.
	ErrEndpointVersion = errors.New("bridge: an endpoint is not at the bridge's Matter version")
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
// Every endpoint of the topology is at the bridge's Matter version
// ([Config].Version), as those of an assembler with the same
// [endpoint.Config].Version are; another topology is refused
// ([ErrEndpointVersion]).
//
// The topology must come from an [endpoint.Assembler] over the host's
// [endpoint.Spec]s: a host's "own assembler" is its own Spec producer, not
// its own [endpoint.Topology]. [endpoint.Endpoint] and [endpoint.Topology]
// are read-only to a host. What must survive a [Reassemble] — each
// cluster's DataVersion, the Identify, Groups and ScenesManagement
// servers, a written NodeLabel, the Aggregator role — lives in state only
// the assembler fills, so a hand-built topology hands every cluster a new
// DataVersion on each Reassemble (every controller re-primes) and loses
// the rest silently.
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
	// Version is the profile of the Matter version the node is built at;
	// required ([ErrNoVersion]). Every message the bridge sends states its
	// Interaction Model revision.
	Version *schema.VersionProfile

	// Listen is the UDP bind address. Empty defaults to ":5540" via
	// the udp package's MatterPort default.
	Listen string

	// PreferIPv4 forces an IPv4-only socket. Defaults to dual-stack
	// IPv6 (which also accepts IPv4 traffic).
	PreferIPv4 bool

	// OpenListener, when set, opens the UDP listener Start serves in
	// place of binding Listen: a socket the host bound itself, a
	// userspace one, or an in-memory network's (udp.NewFromConn). Start
	// calls it, and the bridge again whenever the socket failed for good:
	// it has closed the former one then and takes only one on the same
	// port; an error is tried again after a growing pause. Stop closes
	// what it returned last. nil binds Listen. It carries UDP only: with TCP.Incoming, whose listener
	// shares the bound port, New refuses it ([ErrOpenListenerWithTCP]).
	OpenListener func() (*udp.Listener, error)

	// TCP selects the Matter TCP transport: a listener on the UDP
	// socket's port for Incoming, and the T key of the operational
	// record for both roles. The zero value is TCP off. See [TCPConfig].
	TCP TCPConfig

	// GATT is the host's Bluetooth LE peripheral, on which the bridge
	// serves BTP and advertises a commissioning window between
	// [Bridge.StartBLE] and [Bridge.StopBLE] — matter.js `network.ble`
	// (NetworkServer.ts:34-40 at 2fc8945be) with the platform's peripheral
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
	// DeviceAdvertiser.ts:368-371, which advertises the session manager's
	// intervals unless the ICD provider governs them.
	SessionIntervals sessionparams.Intervals
	// HandlerContext, when set, derives the base context every handler
	// runs under — the Interaction Model and secure-channel handlers of
	// every transport, and through them each cluster server and host
	// sink an Invoke or a Write reaches — from context.Background(),
	// the base a nil HandlerContext leaves in place. It is called once
	// per run, by [Bridge.Start] before it binds a socket, as net/http's
	// Server.BaseContext is called once per listener: a host stamps
	// request-scoped values there (a surface tag, a logger, a trace
	// root) instead of in every handler it registers. Only the values
	// of what it returns count: the bridge derives its serve context
	// from context.WithoutCancel of it and cancels that itself at
	// [Bridge.Stop], so a cancellation or a deadline the hook sets
	// never ends serving. A hook that returns nil fails Start.
	HandlerContext func(context.Context) context.Context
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
	// 2fc8945be, advertisementForFabric). Guarded by mu.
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
	// aggregatorClusters carry the cluster servers attached to the Aggregator
	// endpoint (EP 1) — Descriptor (mandatory) + optional Identify. EP 1 hosts
	// the Aggregator device type and its Descriptor.PartsList enumerates the
	// bridged children. Mirrors matter.js's
	// `examples/device-bridge-onoff/src/BridgedDevicesNode.ts`.
	aggregatorClusters []contract.ClusterServer
	sessions           SessionLookup
	caseProvider       CaseHandlerProvider // required at Start; detached, every CASE opcode is refused
	// caseEvictStop removes [Bridge.ForgetSigma1Replied] from the attached
	// CASE provider's eviction observers; caseProviderGen counts the
	// attaches (see registryClose). Both guarded by mu.
	caseEvictStop   func()
	caseProviderGen uint64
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
	// obs holds the observation ports: metrics and tracing.
	obs observationPorts

	subManager *subscription.Manager // optional; when set Subscribe is fully wired

	// groupMessaging authenticates group messages and names the
	// multicast groups to join; noop until AttachGroupMessaging.
	groupMessaging GroupMessaging
	// groups is the multicast-membership reconciler ([groupMembership]),
	// a state component with its own lock.
	groups groupMembership

	// wiring is the wiring of the host's change notifiers to the
	// subscriptions ([changeWiring]), a state component.
	wiring      changeWiring
	serve       serveContexts // the run's handler context and its values
	serveCancel context.CancelFunc
	udpServe    udpServing         // the operational socket's receive loop, a state component
	pumpCancel  context.CancelFunc // optional; nil when no AckTracker wired
	pumpDone    chan struct{}
	// ackPump is the running ACK pump's ticker state (runAckPump), nil
	// while no pump runs; wakeAckPump wakes a resting one.
	ackPump atomic.Pointer[restticker.Ticker]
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
	// to re-send unacked entries per Matter §4.12.6.1. nil when no
	// AckTracker is wired (test paths).
	outboundReliable *outboundReliableTracker

	// icd is the ICD state of a node that is an ICD (icd.go): the MRP
	// pad, the inbound-activity hook and the advertisement source.
	icd icdPorts

	// sc is the SecureChannel router's state ([scRouter]): the CASE
	// responder's Sigma1 records, the single-active-PASE claim and the PASE
	// acceptor slot; a state component.
	sc scRouter

	// eventLog is the persistent (in-process lifetime) event buffer. Every call
	// to [Bridge.EmitEvent] appends to this log in addition to fanning out to
	// live subscriptions. Controllers that send a ReadRequest with
	// EventRequests (e.g. chip-tool `read-event-by-id`) get their answers from
	// here. Allocated at New time; never nil.
	eventLog *im.EventLog

	// reports is the per-subscription report state ([reporter]), a state
	// component.
	reports reporter

	// commissioningWindow tracks the live AdministratorCommissioning
	// (0x003C) window state. Optional; nil means the cluster on the
	// root endpoint reports BUSY for any incoming Open/Revoke command.
	// Wired via [AttachCommissioningWindow].
	commissioningWindow *CommissioningWindow

	// gate is the commissioning gate's state ([commissioningGate]): the
	// failed-attempt count and the PASE lockout, and the closes of the PASE
	// sessions the bridge schedules; a state component.
	gate commissioningGate
	// stopAdminEntry removes the bridge's admin-entry registration on the
	// root's OperationalCredentials (rootAdminEntryLink); guarded by mu.
	stopAdminEntry func()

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
	onReassembled func(ctx context.Context, endpointCount int)

	// onFabricRemoved, when non-nil, fires after the
	// OperationalCredentials cluster successfully drops a fabric
	// (post-RemoveFabric). Wired by the daemon to publish
	// `matter.fabric_removed` over the WebSocket hub. Nil safe.
	onFabricRemoved func(fabricIndex datatype.FabricIndex)

	// onAttributeChange, when set, hears every change a cluster server's
	// AttributeChangeNotifier reports (wireAttributeNotifiers).
	// Atomic: a change fires on its own goroutine, b.mu possibly held.
	onAttributeChange atomic.Pointer[func(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change)]

	// onEvent, when set, hears every event EmitEvent recorded
	// (SetOnEvent). Atomic: an event fires on the emitter's goroutine.
	onEvent atomic.Pointer[func(ctx context.Context, rec im.EventRecord)]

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
	// stop is how far a Stop has come.
	stop stopProgress
	// lifecycle runs Start and Stop one at a time: a Stop that arrives
	// while a Start is running waits for it and then stops the run,
	// instead of finding nothing started and letting the bridge come up
	// after it, or tearing down a run Start goes on to finish — an ACK
	// pump nobody cancels, the radio marked running (matter.js runs start
	// and stop on the lifecycle's mutex,
	// BD-Matter-Bridge-StartDuringStopRefused). Start takes it after its
	// claim, so a Start during a Stop is still refused at once. A one-slot
	// semaphore, so that the wait for it ends with the caller's context
	// ([Bridge.lifecycleSlot]); guarded by mu until made.
	lifecycle chan struct{}
	// assembly runs the assemblies one at a time, from the snapshot to the
	// swap ([Bridge.reassembleLocked]): a snapshot taken later is never
	// replaced by one taken before it. A one-slot semaphore, so that the
	// wait for it ends with the caller's context; guarded by mu until made.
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

	// sessionMissTracker counts decrypt-side session-id lookup misses per
	// source-address so the receive path can surface a single
	// operator-actionable log line instead of N debug rows. A controller may
	// keep sending on a session this node closed, after a RemoveFabric for
	// instance; that an iPhone does so until it is restarted is assumed (no
	// record, no public source). matter.js and chip both drop these datagrams
	// silently — go-fabric does the same on the wire, but a once-per-burst INFO
	// log makes the failure mode self-diagnosing.
	sessionMissTracker sessionMissBurst

	// rxLogs bounds the per-datagram lines of unauthenticated senders
	// ([Bridge.logPerDatagram]).
	rxLogs loglimit.Limiter

	// sessionRegistry is the seam to the operational session
	// manager, wired via [Bridge.AttachSessionRegistry]. The
	// Secure-Channel path uses it to close a session on an inbound
	// CloseSession StatusReport, and [Bridge.Stop] uses it to drain
	// every session with a graceful CloseSession farewell before the
	// listener goes away. nil when the daemon has not wired one (test
	// fixtures) — both paths degrade to no-ops.
	sessionRegistry SessionRegistry
	// registryClose is the bridge's observation ([Bridge.SessionClosed]) and
	// ownership of the attached registry ([SessionRegistry]). Guarded by mu.
	registryClose registryObserver

	// routes is the session route table ([sessionRoutes]): the reply
	// route of every secure session and of every connection, a state
	// component with its own lock.
	routes sessionRoutes

	// tcpListener accepts the inbound TCP connections when
	// Config.TCP.Incoming is set; nil otherwise. tcpServeDone closes
	// when its accept loop returned.
	tcpListener  *tcp.Listener
	tcpServeDone chan struct{}

	// ble is the BLE side while the bridge is on the radio of Config.GATT
	// (ble.go).
	ble bleRuntime

	// resumption holds subscription persistence and the re-establishment
	// of former subscriptions after a restart (docs/adr/0008). See
	// subscription_persistence.go and subscription_reestablish.go.
	resumption resumptionState

	// initiations holds what this node opens CASE sessions with, and the ones
	// under way (case_initiator.go).
	initiations caseInitiations

	// bdx routes the BDX exchanges peers open to the attached responder
	// (bdx_responder.go).
	bdx bdxRouting

	// requiredPortsUnchecked, set by tests only, lets Start run without
	// the required ports ([ErrPortMissing]). Guarded by mu.
	requiredPortsUnchecked bool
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
// New does NOT touch the network — call [Start] for that. A cfg without a
// Version is refused ([ErrNoVersion]).
func New(snap Snapshotter, advertiser mdns.Advertiser, cfg Config, logger *slog.Logger) (*Bridge, error) {
	if snap == nil {
		return nil, errors.New("bridge: snapshotter is required")
	}
	if cfg.Version == nil {
		return nil, ErrNoVersion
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
		groupMessaging: noopGroupMessaging{},
		eventLog:       im.NewEventLog(cfg.Version),
	}
	br.eventLog.SetClock(br.clock)
	br.sc.init()
	if err := br.seedCounters(); err != nil {
		return nil, err
	}
	return br, nil
}

// ErrNoVersion refuses a [Config] without a Version.
var ErrNoVersion = errors.New("bridge: no Matter version")

// Version is the Matter version the bridge serves, that of its Config: a port
// built for it is built at the same one.
func (b *Bridge) Version() *schema.VersionProfile { return b.cfg.Version }

// imRevision is the node's Interaction Model revision, which every message
// the bridge sends states.
func (b *Bridge) imRevision() datatype.InteractionModelRevision {
	return b.cfg.Version.InteractionModelRevision()
}

// definitions are the cluster definitions of the bridge's Matter version:
// every payload it decodes, checks or redacts is described by them.
func (b *Bridge) definitions() *spec.Definitions { return spec.DefinitionsOf(b.cfg.Version) }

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

// EmitFabricLeavingContext flushes the subscriptions of a fabric that is
// about to be removed — what they owe goes to the wire now, before the
// fabric's rows and with them its ACL go — so the Leave event the node
// emits first still reaches its subscribers, those of the session
// carrying the RemoveFabric command (ctx is the command's context)
// included: the command hands that session's turn on first, so the
// peer's answer to the flushed report is not queued behind it (matter.js's
// leave closes the fabric's sessions one after another and excepts none, the
// invoking one included — Fabric.ts:459-463 at 2fc8945be, each one's shutdown
// logic awaited at packages/protocol/src/session/Session.ts:313). Mirrors
// matter.js packages/protocol/src/fabric/Fabric.ts:456-466 at 2fc8945be
// `leave`: the leaving event (BasicInformationServer's Leave,
// BasicInformationServer.ts:175, :186-188), then every session of the fabric
// runs closeSubscriptions with a flush (NodeSession.ts:390-402,
// closeSubscriptions). The fabric's delete follows. Each subscription's flush
// is one report carrying its events and attributes (the bridge's report sender,
// a [subscription.Report] with Flush set), and it waits for the peer's
// StatusResponse before the flush returns, as the matter.js flush awaits its
// update (ServerSubscription.ts:773-783, #flush) — within 500 ms, as
// matter.js's closed subscription waits (InteractionMessenger.ts:858 at
// 2fc8945be) — so the CloseSession that follows cannot overtake the report. A
// refused flush report terminates the subscription
// ([Bridge.closeRefusedFlush]). Needs the subscription manager attached;
// without it there is nothing to flush.
//
// The whole step ends after [fabricLeavingBudget], whatever the leaving
// fabric's peers do: a report under way that its peer leaves unanswered, or
// a connection that takes nothing, ends the flush of that subscription, not
// the removal. The fabric's sessions and subscriptions close right after
// ([Bridge.EmitFabricRemoved]), which ends what is still under way.
func (b *Bridge) EmitFabricLeavingContext(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.signalFabricClosing(fabricIndex, "removed")
	m := b.subscriptionManagerLocked()
	if m == nil {
		return
	}
	if invoking := mattercore.InvokeSessionIDFromContext(ctx); invoking != 0 && m.CountBySession()[invoking] > 0 {
		sessionturn.Leave(ctx)
	}
	ctx, cancel := clock.WithTimeout(ctx, b.clk(), fabricLeavingBudget)
	defer cancel()
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		b.contain("fabric_leaving", func() { m.FlushFabric(ctx, fabricIndex, 0) })
	}()
	select {
	case <-flushed:
	case <-ctx.Done():
		// A report in the middle of a blocking send does not see ctx end.
		b.logger.InfoContext(ctx, "matter.fabric.leaving_flush_cut",
			slog.Int("fabric_index", int(fabricIndex)),
			slog.Duration("budget", fabricLeavingBudget))
	}
}

// fabricLeavingBudget is the longest a fabric's removal waits for the last
// reports to the leaving fabric's subscribers: this module's judgement, the
// time [Bridge.Stop] gives the same flush ([stopSessionCloseBudget]). A peer
// that answers needs a fraction of it, one that does not is waited for
// 500 ms per report ([flushStatusResponseTimeout]). matter.js's leave has no
// bound of its own: it awaits the update under way
// (packages/node/src/node/server/ServerSubscription.ts:796-808, #close at 2fc8945be),
// which its response time ends — its own retransmission schedule plus 7 s
// (packages/protocol/src/protocol/MRP.ts:94-109, maxPeerResponseTimeOf).
const fabricLeavingBudget = 2500 * time.Millisecond

// EmitFabricRemoved runs the bridge's consequences of a fabric's removal:
// the host calls it inside its [core.OperationalCredentials.OnFabricRemoved]
// callback (ctx is the RemoveFabric command's context), and it forwards to
// the closure wired via [Bridge.SetOnFabricRemoved]. It forgets the
// fabric's subscriptions, window, groups, scenes and fabric-scoped state,
// drops its index from the diagnostics ring, and ends every secure session
// of the removed fabric (the one form; the former ctx-free EmitFabricRemoved closed no session).
// Every session but the one carrying the command is told with a CloseSession and closed at once; the
// invoking session, which must still carry the NOCResponse, is closed once the command's response is
// out, without a CloseSession. Outside a command every session of the fabric is told and closed at
// once. Without the close a controller whose fabric is gone kept being answered on it (TC-CADMIN-1.15
// step 12). The close runs through [SessionRegistry.CloseFabric]; without an attached registry there
// is no session to close.
//
// Mirrors matter.js packages/protocol/src/fabric/Fabric.ts:456-466 at
// 2fc8945be `leave(currentExchange)` (OperationalCredentialsServer.ts:426
// `fabric.leave(this.context.exchange)`): each session of the fabric runs
// `initiateClose` — a session without active exchanges closes at once and its
// close emits gracefulClose (NodeSession.ts:445-455, :492-503), which the
// ExchangeManager answers with a CloseSession on a fresh exchange
// (ExchangeManager.ts:767, :790-800, #sendCloseSession); a session with active
// exchanges — the invoking one among them — defers its close until they end
// (NodeSession.ts:450-453, :462-470; Session.ts:315-317).
// `delete` → `#closeSessions` (Fabric.ts:473-497) then force-closes what is
// left with the current exchange: `NodeSession.initiateForceClose` marks the
// session peer-lost (NodeSession.ts:457-460), so the deferred close of the
// invoking session emits no gracefulClose — it closes after its exchange
// without a CloseSession.
func (b *Bridge) EmitFabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.signalFabricClosing(fabricIndex, "removed")
	// The sessions close whatever a step before them runs into: the host's
	// servers, store and hook are asked there.
	b.contain("fabric_removed", func() { b.emitFabricRemoved(ctx, fabricIndex) })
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
		// with the removed index after emitFabricRemoved forgot it.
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
// Mirrors matter.js packages/protocol/src/fabric/Fabric.ts:441-448 at
// 2fc8945be `replaced(currentExchange)` (OperationalCredentialsServer.ts:374):
// each session of the fabric runs `initiateClose`, whose close emits
// gracefulClose and so a CloseSession (NodeSession.ts:445-455, :492-503;
// ExchangeManager.ts:767, :790-800), before `initiateForceClose`. The invoking
// session is kept open here, where matter.js closes it after its exchange
// without a CloseSession (the force close marks it peer-lost,
// NodeSession.ts:457-460, and spares the invoking exchange,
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
// (Fabric.ts:441-448 at 2fc8945be): every session of the fabric runs
// initiateForceClose, the invoking one included, which closes once its
// exchange ends and, marked peer-lost, sends nothing
// (NodeSession.ts:457-460, :497-503). The controller reconnects with
// CASE under the new NOC.
//
// A CASE handshake on fabricIndex that has not finished is aborted first,
// one this node answers ([Bridge.abortFabricHandshakes]) and one it opened
// ([Bridge.abortFabricInitiations]): it would complete under the replaced
// NOC. connectedhomeip aborts a pending establishment on the updated
// fabric in either role (src/protocols/secure_channel/CASESession.h:149-153,
// CASESession.cpp:454-464 at 043d5633); matter.js has no listener that
// ends a handshake in flight.
func (b *Bridge) CloseFabricSessionsAfterUpdate(ctx context.Context, fabricIndex datatype.FabricIndex) {
	b.signalFabricClosing(fabricIndex, "noc-updated")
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
// The fabric of a session is the one its descriptor names. No farewell
// starts later than [fabricLeavingBudget] after the first.
func (b *Bridge) notifyFabricSessionsClosing(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if fabricIndex == 0 {
		return
	}
	var sids []datatype.SessionID
	b.routes.rangePeers(func(sid datatype.SessionID, _ peerRoute) bool {
		if sid != datatype.UnsecuredSessionID && sid != exceptSessionID {
			sids = append(sids, sid)
		}
		return true
	})
	slices.Sort(sids)
	until := b.clk().Now().Add(fabricLeavingBudget)
	for _, sid := range sids {
		if !b.clk().Now().Before(until) {
			// The farewells' share is used up: the sessions left close
			// without one, as the shutdown's do past its deadline.
			return
		}
		if d, known := describeSessionWith(lookup, sid); !known || d.Fabric != fabricIndex {
			continue
		}
		sess, live := lookup.Lookup(sid)
		if !live || sess == nil {
			continue
		}
		b.sendCloseSessionReport(sid, sess)
	}
}

// emitFabricRemoved is the part of [Bridge.EmitFabricRemoved] that is no
// session's: ctx bounds the persisted-subscription cleanup (its
// cancellation does not: the cleanup outlives the command that removed
// the fabric).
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
	// fabric's sessions as its own.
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
				// bridge, here for a host that runs it without the node.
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
		b.contain("fabric_removed_hook", func() { hook(fabricIndex) })
	}
}

// dropFabricState drops fabricIndex from every server of ep that holds
// state by fabric ([contract.FabricScopedState]); a server whose
// persistence refused is logged — the next reconcile drops what it kept.
func (b *Bridge) dropFabricState(ctx context.Context, ep *endpoint.Endpoint, fabricIndex datatype.FabricIndex) {
	for _, srv := range endpoint.ClusterServers(ep) {
		if s, ok := srv.(contract.FabricScopedState); ok {
			err := errors.New("bridge: MatterDropFabric panicked")
			b.contain("drop_fabric_state", func() { err = s.MatterDropFabric(ctx, fabricIndex) })
			if err != nil {
				b.logger.WarnContext(ctx, "matter.fabric.drop_state",
					slog.Int("endpoint", int(ep.ID)), slog.Uint64("cluster", uint64(srv.MatterDescribe().ID)),
					slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
			}
		}
	}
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

// EventLog returns the bridge's persistent event buffer. Never nil.
// Its [im.EventLog.Query] is host-local and checks no access; a peer's
// Read and a subscription's priming report read the buffer through
// [im.NewEventReports], which applies the ACL verdict, and the
// subscription's change reports judge each event with
// [im.AuthorizeEventReports].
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
// ServerNetworkRuntime.ts:243 at 2fc8945be (`addTransports` writes the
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
// Cancellation: dispatch runs under [serveContexts].handler which the
// serve goroutine derives from its own context at Start. A Stop()
// cancels it so any blocked IM handler unwinds promptly.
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

// serveContexts is the context of the current run, a state component
// (ADR 0005): handler, the serve context every IM/SC handler call runs
// under — set before the serve goroutines start, guarded by Bridge.mu,
// cancelled at Stop so in-flight handlers unwind and left in place — and
// values, handler without its cancellation, stored with it so
// [Bridge.runValues] reads it without Bridge.mu: a metrics count or a
// notification under the bridge's lock cannot wait on it.
type serveContexts struct {
	handler context.Context
	values  atomic.Pointer[context.Context]
}
