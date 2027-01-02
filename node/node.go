// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/inflight"
	obs "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/sealseam"
	"thingfabric.dev/go-fabric/internal/serialqueue"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// ErrStopped is returned by [Node.Start] after [Node.Stop]: a node is not
// restarted; a host builds a new one on the same store. [Node.OpenOwnWindow],
// [Node.OpenBasicWindow] and [Node.CloseWindow] return it from the first
// Stop on.
var ErrStopped = errors.New("node: stopped")

// ErrStartIncomplete is returned, joined with each step's error, by a
// [Node.Start] that brought the node online while steps after the
// bridge's start failed closed: the stored fabrics could not be listed or
// a fabric's CASE identity did not load (the node is then not opened for
// commissioning, and a fabric whose identity did not load is not
// reachable over CASE; what the store only failed to return is read again
// with a growing pause while the node runs, and served then), the ICD did not enter active mode, or — with a
// Groups server assembled — the group send socket did not open
// ([groups.Manager.Sender] answers groups.ErrNoInterface; without one the
// failure is only logged). The node runs and counts as started — Stop
// takes it down; [Node.Run] logs the error and keeps running.
var ErrStartIncomplete = errors.New("node: start incomplete: the node runs, but steps failed closed")

// ErrStopIncomplete is wrapped by a [Node.Stop] whose context ended while
// something of the run had not returned: a handler (bridge.ErrStopIncomplete),
// or the host's own code, such as a queued callback, an [OTAApplier] or a participant of
// the fail-safe's rollback. The node is stopped: the controllers heard goodbye, and the
// socket is closed. A store it opened for [StorePath].Path stays open, which the error says;
// the next Stop waits for the host's code again and closes the store.
var ErrStopIncomplete = bridge.ErrStopIncomplete

// ErrNotStarted is returned by a call that needs the running node's
// assembled topology before [Node.Start] assembled it
// ([Aggregator.IncreaseConfigurationVersions]), and by
// [Node.OpenOwnWindow], [Node.OpenBasicWindow] and [Node.CloseWindow]
// before Start completed: a window needs the node's socket.
var ErrNotStarted = errors.New("node: not started")

// operationalTimes is when the operational time is persisted while the node runs,
// beside the stop's write: soon after a start, then hourly. The attribute counts
// hours, so a process that is killed loses less than half of its run and never more
// than an hour, and an idle node does not write to its medium every minute for good.
var operationalTimes = clock.RetrySchedule{InitialInterval: time.Minute, BackoffFactor: 2, MaximumInterval: time.Hour}

// stopTimeout bounds the Stop [Node.Run] performs once its context ends
// (the daemon's 5 s, main.go:422 at b4ea1f96^).
const stopTimeout = 5 * time.Second

// Node is a Matter node: the bridge, its root and Aggregator endpoints and
// every port [bridge] documents, wired in the documented order.
type Node struct {
	cfg    Config
	logger *slog.Logger
	st     StorePort
	// store is Config.Store resolved; openStores fills its DB, Credentials
	// and Endpoints.
	store storeSpec
	// storeNew: the database held no store of an earlier start.
	storeNew bool
	// ownedDB is the handle opened for a StorePath, closed (and
	// cleared) by Stop; nil for a host's own. keepOwnedDB keeps it open
	// across the stop a FactoryReset makes, which erases it afterwards.
	ownedDB     *sql.DB
	keepOwnedDB bool
	// builtCredentials and builtEndpoints are set when New built the
	// credential or the endpoint store on StoreDB.DB or StorePath.Path itself,
	// not taken from a host override: a FactoryReset after Stop rebuilds
	// exactly those on the reopened file and erases the overrides as they
	// are.
	builtCredentials, builtEndpoints bool

	groups    *groups.Manager
	assembler *endpoint.Assembler
	br        *Bridge
	root      *RootClusters
	agg       *Aggregator
	// aggServers are the Aggregator endpoint's servers ([Node.Surface]);
	// version is the profile of Config.Surface's Matter version, resolved
	// once in New and fixed from there.
	version *schema.VersionProfile
	// surfaceDigest is Config.Surface's digest, computed once.
	aggServers    []contract.ClusterServer
	surfaceDigest [32]byte
	// rootDecisions are the decisions on the root's candidates
	// (composeRoot, levelRootClusters); rootCandidates the candidates.
	rootDecisions  []surface.Decision
	rootCandidates []surface.Element
	// withheld are the endpoints the level withheld at Add or Replace,
	// by rendered key ([Node.Surface]).
	withheldMu sync.Mutex
	withheld   map[string]SurfaceReport
	// announceMu serialises the surface announcement (announceSurface);
	// changed are the changes it announced, the last maxChanged, under
	// changedMu ([Node.Surface]).
	announceMu sync.Mutex
	// versionRaised, under announceMu: this run raised the root's
	// ConfigurationVersion for its Matter version ([Node.announceVersion]).
	versionRaised bool
	// owed, under announceMu, is what the store refused of this run's
	// announcements.
	owed      owedSurfaces
	changedMu sync.Mutex
	changed   []SurfaceChange
	// deliverQ holds the announced changes deliverSurfaceChanges has not
	// yet handed to the OnSurfaceChanged observers; delivering is set
	// while one goroutine delivers. Both under deliverMu, which no
	// observer runs under.
	deliverMu  sync.Mutex
	deliverQ   []SurfaceChange
	delivering bool
	caseIDs    *caseIdentities
	sec        *security
	window     *commissioningHost
	// observers are the hooks Observe registered after
	// Config.Observers (observers.go).
	observers observerSet
	diagRing  *diagevent.Ring
	// callbacks is the node's serial goroutine of the `…Async` callbacks
	// it owns (OnDiagnosticEventAsync), running from Start to Stop.
	callbacks *serialqueue.Queue
	// queuedCalls counts the calls queued on callbacks (queued): an owed
	// fabric event whose hooks queued one is acknowledged behind them
	// (deliverOwedFabricEvents).
	queuedCalls atomic.Uint64
	// owedHooks is set while an owed fabric event's fabric hooks run
	// (owedHookCalls) — at start in deliverOwedFabricEvents, at run time in
	// owedFabricEvent: an ObserveAsync OnFabricRemoved or OnFabricUpdated
	// queued then is exempt from the callback queue's drop rule (queued).
	// owedRunning counts those fan-outs under owedMu, so one that ends does
	// not clear the mark of another that still runs.
	owedHooks   atomic.Bool
	owedMu      sync.Mutex
	owedRunning int
	advertiser  mdns.Advertiser
	// ownsAdvertiser is set when New built the advertiser (no
	// MDNSAdvertiser), so a failed New closes it.
	ownsAdvertiser bool
	// sessionEvents turns session and subscription changes into the
	// Observers' session hooks (sessions_events.go).
	sessionEvents sessionEvents
	// captures are the running pairing recorders the logger's handler
	// copies records to; reports keeps the diagnostic reports, pairRec
	// records the commissionee side (diagreport.go), reachRec each
	// fabric's reachability (diagreport_reach.go), compRec the
	// composition changes (diagreport_comp.go), cmdRec each endpoint's
	// commands and writes (diagreport_cmd.go).
	captures *diagrecord.Hub
	reports  *diagrecord.Keeper
	pairRec  *pairRecorder
	reachRec *reachRecorder
	compRec  *compRecorder
	cmdRec   *cmdRecorder
	// otaRec records the node's updates, as a requestor and as a
	// provider (diagreport_ota.go).
	otaRec *otaRecorder
	// startRec records the start from New to the end of Start, nil once
	// the start's report is cut (diagreport_startup.go); envHook replaces
	// the host's environment in a test, queryConn opens the name check's
	// query socket.
	startRec     *diagrecord.StartRecorder
	startObsStop func()
	envHook      func() diagreport.Environment
	queryConn    func() (mdns.QueryConn, error)
	// foreignSocket is whether the listener the host opened
	// (Network.OpenListener) is on a socket that is not the kernel's: the
	// host's routing table says nothing about it (diagreport_reach_report.go).
	foreignSocket atomic.Bool
	// healthListeners and otaStatusListeners are the host's On…
	// callbacks of the health probe and the OTA provider, in registration
	// order. Every node event follows the one callback rule (ADR 0025
	// principle 8): `On…` runs the callback inline on the event's
	// goroutine, `On…Async` queues it on the node's callback goroutine, and
	// both return the unsubscribe function — as matter.js's node events are
	// Observables a handler attaches to with `on` and detaches from with
	// `off` (packages/general/src/util/Observable.ts:55, :70 at 2fc8945be).
	// A callback's panic is contained and logged as observerPanic.
	healthListeners    obs.Listeners[healthEvent]
	otaStatusListeners obs.Listeners[otaProviderStatus]
	// attestationErr is the load error of an AttestationFromFiles under
	// its BlockCommissioningOnError (attestation.go).
	attestationErr error
	// health is the probe Start began (Config.Health); nil when none runs
	// (health.go).
	healthMu   sync.Mutex
	health     *healthProbe
	bootReason gendiagdef.BootReasonEnum
	persisted  persisted
	// endpoints is the endpoint-level persistence the facade's assembler
	// and Aggregator use: Config.EndpointState, else persisted.
	endpoints EndpointState
	// groupTx is the socket group messages leave through (groupsend.go).
	groupTx *groupSocket
	// groupSendAddr overrides the group send socket's bind address
	// (groupSendAddr) in a test; empty binds the default.
	groupSendAddr string
	client        *clientStack
	// peerClient is the peer path's own client stack when client is nil
	// (client.go, peerStack).
	peerClient peerClient
	// resolverNames is the DNS-SD cache the node opened at Start for its
	// operational resolver when no client stack brought one
	// (attachOperationalResolver); closed at Stop.
	resolverNames *discovery.Names
	bindings      *BindingManager
	bindSync      bindingSync
	// failSafe holds the topology's fail-safe participants (failsafe.go).
	failSafe failSafeParticipants
	// matterTime holds the topology's Matter time participants
	// (matter_time.go).
	matterTime matterTimeSync
	// userLabels keeps the bridged endpoints' UserLabel lists in the
	// store (user_labels.go).
	userLabels userLabelSync
	// nonVolatile stores and restores the nonvolatile attributes the
	// module holds (nonvolatile.go).
	nonVolatile *nonVolatile
	// bdx serves the BDX transfers peers open (the provider's images) and
	// otaProvider is the OTA Software Update Provider; both nil without
	// Config.OTAProvider (ota_provider.go).
	bdx         *bdx.Responder
	otaProvider *mattercore.OTAProvider
	// commissionerControl is the Aggregator's CommissionerControl server,
	// nil without Config.CommissionerControl (commissioner_control.go).
	commissionerControl *mattercore.CommissionerControl

	// life bounds the goroutines New and Start begin (subscription
	// engine, reapers, the operational-time keeper); Stop cancels it.
	life context.Context //nolint:containedctx // the node's lifetime, cancelled by Stop
	// handlers is the handler base: [Config].HandlerContext's result,
	// called once by New, without its cancellation — context.Background()
	// without a hook. The bridge's handlers and every client stack's
	// reports run under it, and a host callback no request caused gets it
	// ([Node.runValues]).
	handlers context.Context //nolint:containedctx // the host's values for the node's lifetime, never cancelled
	// reopenPending is set while a reopen after the last fabric waits for
	// the node to become idle (reopenWhenIdle).
	reopenPending atomic.Bool
	// reopenChecked, set by a test before the reopen starts
	// (export_test.go), hears each check of a pending reopen that left the
	// window closed: whether a fail-safe was armed and how many sessions
	// were active.
	reopenChecked func(armed bool, sessions int)
	// commissioned is matter.js's CommissioningServer state.commissioned
	// (CommissioningServer.ts:148-165 at 2fc8945be): true from a start
	// with stored fabrics and from a committed CommissioningComplete, false
	// once the last fabric of a commissioned node is removed. A fabric
	// that only a fail-safe added leaves it false, so the fail-safe's
	// rollback of that fabric decommissions nothing.
	commissioned atomic.Bool
	// reads is what the store did not return of the fabrics (fabric_load.go).
	reads fabricReads
	// later is what the store refused or did not return, tried again (later.go).
	later  laterWork
	cancel context.CancelFunc
	// keepers are the goroutines Stop waits for ([Node.goKeeper]).
	keepers serverlife.Life
	// rollback is the fail-safe's expiry at the stop ([Node.expireForStop]).
	rollback serverlife.Life
	// callbacksLeft is what the devices' queues and the node's own still had to
	// run when the stop ended them.
	callbacksLeft serialqueue.Drain
	// keeperMu orders the keepers a handler starts (goKeeper:
	// reopenWhenIdle's, leaveRadioWhenCommissioned's) against Stop:
	// stopLocked sets stopping under it before the teardown, and a keeper
	// is added to keepers — and a reopen opens the window — only under
	// it while stopping is clear. So none is missed by Stop's wait (a handler
	// can outlive br.Stop's bounded wait), no keeper starts once Stop
	// began, and no window opens after br.Stop stopped the window's timer.
	keeperMu sync.Mutex
	stopping bool
	// stopFlag is stopping for the readers that must take no lock
	// (stopBegan): stopParts sets it with stopping, under keeperMu, before
	// Stop closes the first session, and nothing clears it. keeperMu's own
	// takers keep reading stopping under the lock.
	stopFlag atomic.Bool
	// windowLife bounds the commissioning window's transitions — the
	// announce and the BLE advertisement of the transition hook — and a
	// reopen's (wireCommissioningWindow, reopenUnlessStopping). Stop
	// cancels it first, before it takes keeperMu, which a reopen holds
	// across the window's open: a reopen waiting on its context ends, and
	// Stop does not wait on the lock for a lifetime only it ends. No
	// transition is announced once Stop began.
	windowLife   context.Context //nolint:containedctx // a child of life that Stop cancels first
	cancelWindow context.CancelFunc

	// lifecycle serialises Start, Stop and FactoryReset: a slot of
	// capacity one, held across them, host callbacks included (the host's
	// Snapshotter), and taken by nothing else. Stop's wait for it ends
	// with Stop's ctx (enterLifecycle). started is atomic so a host's call
	// during either (SetCommissioningBlocked) never waits for it (ADR 0026
	// P6).
	lifecycle chan struct{}
	started   atomic.Bool
	// devicesLive is what the devices' host answers as Running
	// (node/lifecycle.go markDevicesLive): set before the bridge's start
	// takes its snapshot, cleared when that start fails.
	devicesLive atomic.Bool
	stopped     bool
	// stopBegun: a Stop took the node's own parts down; stopped is set
	// only once the bridge stopped too, so a Stop whose bridge stop gave
	// up is resumed by the next one.
	stopBegun bool
	// stopDone: nothing of the run is left ([Node.awaitStop]), and the store is
	// the host's to close or the next Stop's.
	stopDone bool
	// rolledBackReported: Start ran the fabric hooks the store owes
	// (deliverOwedFabricEvents); a Start after a failed one does not run
	// them again. Under lifecycle.
	rolledBackReported bool

	// announcedMu guards announced: the fabrics the host may know of —
	// stored when the node started, or installed in this process
	// (OnFabricAdded's hook ran). The row of an AddNOC that failed is in
	// neither, so its rollback does not reach the host's OnFabricRemoved.
	announcedMu sync.Mutex
	announced   map[datatype.FabricIndex]bool
}

// New builds the node: everything the reference daemon builds before
// bridge.Start (examples/reference-bridge/main.go:135-397 at b4ea1f96^), with every
// port of bridge/bridge.go's package doc attached in its documented order.
//
// Nothing is left as a noop except what the configuration omits on
// purpose: a nil Advertiser is the node's own (Zeroconf with the subtype
// responder, or Noop under MDNSOff), a nil OTA
// mounts no OTA requestor. The TestEventTrigger enable key is armed only
// by the host's [TestEventTriggers], and SetOnReassembled stays the bridge's nil-safe hook for the host (a
// fabric's installation is Config.Observers.OnFabricAdded).
//
// New opens and migrates the store, loads the group state and reads the
// store under ctx, so a host bounds or cancels the construction; it
// starts no goroutine of its own. The subscription engine, the session,
// PASE and CASE reapers and the DNS-SD subtype responder start in
// [Node.Start], so a node that is built and dropped leaks nothing but
// what the host handed it (ADR 0026 principle 5). The one exception is
// the opt-in client stack ([Config].Client), whose socket and discovery
// cache open here. [Node.Stop] releases what New opened, whether or not
// the node was started. ctx bounds New only: the node's lifetime is its
// own, ended by Stop. Mirrors matter.js ServerNode.create, the awaited
// construction (packages/node/src/node/ServerNode.ts:108-128).
func New(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	// The recorders' capture: while an attempt — or the start — runs,
	// every record of the node's logger down to Debug is copied to it,
	// whatever the host's level (internal/diagrecord, node/diagreport.go).
	captures := &diagrecord.Hub{}
	cfg.Logger = slog.New(diagrecord.NewHandler(cfg.Logger.Handler(), captures))
	// The start's report (diagreport_startup.go) records from here to the
	// end of Start; a New that fails carries it on its error.
	rec := newStartRecorder(cfg.Clock, captures, diagreport.TriggerStart)
	n, err := newNode(ctx, cfg, captures, rec)
	if err != nil {
		return nil, newFailed(rec, &cfg, err)
	}
	return n, nil
}

// newNode is New's composition, recorded by rec.
func newNode(ctx context.Context, cfg Config, captures *diagrecord.Hub, rec *diagrecord.StartRecorder) (*Node, error) { //nolint:funlen,gocyclo // the composition root: one sequential wiring pass, as main.go
	// The root's surface is decided before anything is opened or built.
	rootDecisions, rootCandidates, err := validateAndComposeRoot(&cfg)
	if err != nil {
		return nil, err
	}
	cfg.BasicInformation.defaultNodeLabel()
	begun := rec.Now()
	attestationErr, err := cfg.resolveAttestation()
	rec.Step(diagreport.StepAttestation, begun, cmp.Or(err, attestationErr), attestationKinds(cmp.Or(err, attestationErr))...)
	if err != nil {
		return nil, err
	}
	rec.Body(func(b *diagreport.Startup) { b.Attestation = attestationMaterial(&cfg, attestationErr) })
	cfg.Clock = clock.Or(cfg.Clock)
	handlers, err := handlerBase(cfg.HandlerContext)
	if err != nil {
		return nil, err
	}
	n := &Node{
		handlers: handlers,
		captures: captures, startRec: rec, queryConn: openQueryConn,
		cfg: cfg, logger: cfg.Logger, advertiser: hostAdvertiser(cfg.Network.MDNS), callbacks: newCallbackQueue(cfg.Clock, cfg.Logger), bootReason: cfg.BootReason,
		attestationErr: attestationErr, lifecycle: make(chan struct{}, 1),
		store: cfg.Store.spec(),
	}
	n.peerClient.template = cfg.PeerClient
	n.cfg.Observers, _ = n.paced(cfg.Observers)
	n.life, n.cancel = context.WithCancel(context.WithoutCancel(ctx))
	n.windowLife, n.cancelWindow = context.WithCancel(n.life)
	if n.version, err = cfg.Surface.Version.Profile(); err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	n.surfaceDigest = cfg.Surface.Digest()
	n.rootDecisions, n.rootCandidates = rootDecisions, rootCandidates
	ok := false
	defer func() {
		if !ok {
			n.abandon()
		}
	}()
	// A nil advertiser is the node's own (mdns.go), on the node's clock.
	n.resolveAdvertiser()

	// --- persistence (main.go:138-157 at b4ea1f96^, persist.go openDB) ---------------
	begun = rec.Now()
	err = n.openStores(ctx)
	n.storeStep(rec, begun, err)
	if err != nil {
		return nil, err
	}
	n.store.Credentials = n.st
	if err := n.finishFactoryReset(ctx); err != nil {
		return nil, err
	}
	// The kept diagnostic reports, and the report of an attempt a restart
	// interrupted under an armed fail-safe.
	if err := n.loadDiagnosticReports(ctx); err != nil {
		return nil, err
	}
	n.persisted = persisted{st: n.st, logger: n.logger, salt: uniqueIDRotationSalt(cfg.RotateUniqueIDs), saveLater: n.saveLater}
	n.nonVolatile = &nonVolatile{n: n}
	n.endpoints = cfg.endpointState(n.persisted)
	// The host's group manager when it supplies one (its assembler mounts
	// the Groups servers over it), else the facade's own.
	n.groups = cfg.Groups
	if n.groups == nil {
		if n.groups, err = groups.NewManager(n.st, n.logger); err != nil {
			return nil, fmt.Errorf("node: group state: %w", err)
		}
		n.groups.SetClock(n.cfg.Clock)
	}
	n.groups.SetInteractionModelRevision(n.version.InteractionModelRevision())

	// --- the topology assembler and the Aggregator (main.go:159-179 at b4ea1f96^) ----
	// A host with its own assembler supplies the bridge's Snapshotter
	// instead (Config.Snapshotter), as the daemon did before the facade.
	pd, bi := cfg.ProductDescription, cfg.BasicInformation
	snapshotter := cfg.Snapshotter
	if snapshotter == nil {
		n.assembler, err = endpoint.New(n.store.Endpoints, endpoint.Config{
			Version:     n.version,
			VendorID:    pd.VendorID,
			ProductID:   pd.ProductID,
			Groups:      n.groups,
			Persistence: n.endpoints,
			// The node's fabric list: every Binding server checks a
			// request's write against it.
			Fabrics: n.st,
			// The node's own conditions on the root: WiFi with a Wi-Fi
			// reporter (Network.WiFi).
			RootDeviceConditions: n.cfg.rootDeviceConditions(),
			// The bridged endpoints' Identify servers count down on the
			// node's clock.
			Clock: n.cfg.Clock,
			// The bridged endpoints' UniqueIDs rotate with the root's
			// (Config.RotateUniqueIDs).
			UniqueIDSalt: n.persisted.salt,
		}, n.logger)
		if err != nil {
			return nil, fmt.Errorf("node: endpoint assembler: %w", err)
		}
		n.agg = &Aggregator{n: n, reassembling: make(chan struct{}, 1), closeBudget: serverCloseBudget}
		snapshotter = n.agg.snapshot
	}
	// The binding manager reads the topology the bridge serves.
	snapshotter = n.observeTopology(snapshotter)

	// --- the bridge (main.go:181-218 at b4ea1f96^) -----------------------------------
	n.br, err = bridge.New(snapshotter, n.advertiser, bridge.Config{
		Version:      n.version,
		Listen:       cfg.Network.Listen,
		PreferIPv4:   cfg.Network.PreferIPv4,
		OpenListener: n.observeListener(cfg.Network.OpenListener),
		TCP:          cfg.Network.TCP,
		GATT:         cfg.Network.GATT,
		Clock:        n.cfg.Clock,
		// The invoke path refuses what BasicInformation does not advertise.
		MaxPathsPerInvoke: cfg.Limits.MaxPathsPerInvoke,
		// The operational record advertises the reported intervals.
		SessionIntervals: resolvedSessions(cfg.Sessions),
		// The host's values on every handler's context (issue 810): the
		// base New derived once, handed to every run unchanged.
		HandlerContext: n.handlerHook(), //nolint:contextcheck // the handler base New derived once, not New's call
	}, n.logger)
	if err != nil {
		return nil, fmt.Errorf("node: bridge: %w", err)
	}
	n.br.SetDeviceTypeValidation(cfg.DeviceTypeValidation)
	n.br.SetOnAttributeChange(n.attributeChanged)
	n.br.SetOnEvent(n.eventEmitted)

	// Access control fails closed without a lister; the stored ACL is what
	// a commissioner writes (main.go:220-223 at b4ea1f96^).
	if err := n.br.AttachACLLister(mattercore.StoredACL{Store: n.st}); err != nil {
		return nil, fmt.Errorf("node: ACL lister: %w", err)
	}
	// Group messaging and the auxiliary ACL, over the restored group state
	// (main.go:224-234 at b4ea1f96^).
	if err := n.groups.Load(ctx); err != nil {
		return nil, fmt.Errorf("node: group state: %w", err)
	}
	n.br.AttachGroupMessaging(n.groups) //nolint:contextcheck // the reconcile hook runs per group change, for the node's lifetime, not New's call
	n.br.AttachAuxiliaryACL(n.groups)
	// A bounded trace of the moments that explain a failed pairing
	// (main.go:235-239 at b4ea1f96^).
	n.diagRing = diagevent.NewRing(n.cfg.Diagnostics.Effective())
	n.diagRing.SetClock(n.cfg.Clock)
	n.br.AttachDiagnosticEvents(n.diagRing)
	// The named counters and gauges (metrics.go), before the bridge
	// opens a socket so its listeners' panic hook counts.
	n.br.AttachMetrics(n.cfg.Metrics) //nolint:contextcheck // a first attach zeroes nothing; a swap zeroes on the bridge's run values, not New's caller's
	// The spans (tracing.go), before the bridge serves its first request.
	n.br.AttachTracer(n.cfg.Tracer)

	// --- root + Aggregator endpoints (main.go:241-305 at b4ea1f96^) ------------------
	// UniqueID is pinned before the root is built: the host's value, or
	// the one the store keeps (persist.go uniqueID).
	if n.cfg.BasicInformation.UniqueID == "" {
		n.cfg.BasicInformation.UniqueID, err = n.persisted.uniqueID(ctx, func() string {
			return mattercore.DeriveUniqueID(pd.VendorID, pd.ProductID, bi.NodeLabel, bi.SerialNumber)
		})
		if err != nil {
			return nil, fmt.Errorf("node: unique id: %w", err)
		}
	}
	n.caseIDs = newCaseIdentities(n.logger, n.groups)
	n.caseIDs.clock = n.cfg.Clock
	n.caseIDs.resumptions = n.st
	n.caseIDs.oweKeys = n.oweIdentityKeys
	n.caseIDs.oweSweep = n.oweRecordSweep
	// A KeySetWrite or KeySetRemove reloads the fabric's group state; the
	// CASE identity follows key set 0 (matter.js Fabric.destinationIdsFor
	// reads the fabric's KeySets, which GroupKeyManagementServer.keySetWrite
	// replaced in place).
	n.groups.OnGroupcastChanged(n.caseIDs.refreshIPK)
	n.callbacks.OnPanic(n.panicRecovered)
	n.failSafe.contain = n.contain
	if err := n.buildRestoredRoot(ctx, rootDeps{
		version: n.version, cfg: &n.cfg, logger: n.logger, bootReason: n.bootReason, st: n.st, groups: n.groups, connector: peerPath{n},
		wifiDriver:              n.wifiDriver(),
		onWiFiConnected:         n.wifiConnected,
		onFabricInstalled:       n.observedFabricInstalled,
		onCommissioningComplete: n.commissioningCompleted,
		failSafe:                &n.failSafe,
		advertised:              n.advertisedInterfaces(),
		testEnableKey:           n.testEventTriggerConfig().EnableKey,
		testEventTriggers:       n.testEventTriggers(),
		logs:                    ringLogs{n.diagRing},
		saveLater:               n.saveLater,
	}); err != nil {
		return nil, err
	}
	n.bootReason = n.root.bootReason
	if err := n.br.AttachRootClusters(n.root.Servers()); err != nil { //nolint:contextcheck // before Start the attach reconciles nothing; on a running bridge it closes and starts servers on the run's context, which no request bounds
		return nil, err
	}
	if n.commissionerControl, err = n.buildCommissionerControl(); err != nil {
		return nil, err
	}
	aggExtra := cfg.AggregatorServers
	if n.commissionerControl != nil {
		aggExtra = append(slices.Clone(aggExtra), n.commissionerControl)
	}
	aggregatorServers, err := buildAggregatorClusters(ctx, n.version, n.st, n.logger, aggExtra, cfg.AggregatorIdentify, n.cfg.Clock)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if err := n.br.AttachAggregatorClusters(aggregatorServers); err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	n.aggServers = aggregatorServers
	// The OTA provider and its BDX responder (ADR 0021).
	if err := n.buildOTAProvider(); err != nil {
		return nil, err
	}

	// --- sessions, PASE, CASE (main.go:307-312 at b4ea1f96^) -------------------------
	cm := cfg.Commissioning
	n.sec, err = wireSecurity(n.life, n.version, n.br, n.st, n.caseIDs, responderSessionParams(n.version, cfg.Network.TCP, cfg.Limits.MaxPathsPerInvoke, cfg.Sessions), cfg.Limits, n.logger, &n.sessionEvents) //nolint:contextcheck // the handshake hooks run per session, for the node's lifetime, not New's call
	if err != nil {
		return nil, err
	}
	n.sessionEvents.n = n
	n.wirePairRecorder() //nolint:contextcheck // a kept report is written under the node's lifetime (keepReport), not a caller's context
	n.wireReachRecorder()
	n.wireOTARecorder()
	n.wireICD()

	// --- the commissioning window (main.go:313-340 at b4ea1f96^) ---------------------
	advert, err := n.advertisement()
	if err != nil {
		return nil, err
	}
	n.window = &commissioningHost{
		br: n.br, sessions: n.sec.sessions, root: n.root, logger: n.logger,
		passcode: cm.Passcode, iterations: int(cm.PBKDFIterations), advert: advert, observers: n.observerList, runValues: n.runValues,
		deviceType:      &commissionableDeviceType{topology: n.br.Topology},
		responderParams: n.sec.responderParams, life: n.life,
		ble: cfg.Network.hasBLE(), clk: clock.Or(n.cfg.Clock),
		onDemand: cm.WindowOnDemand, unlessStopping: n.unlessStopping,
	}
	n.window.retryBLE = func() {
		n.tryLater("ble", func(context.Context) bool {
			return n.window.settleBLE(n.windowLife, n.br.CommissioningWindow()) //nolint:contextcheck // the window's advertising outlives the attempt
		})
	}
	if rec := n.pairRec; rec != nil {
		h := n.window
		h.onWindow = func(w *bridge.CommissioningWindow, st bridge.WindowState) { rec.window(w, st, h) } //nolint:contextcheck // a kept report is written under the node's lifetime (keepReport), not a caller's context
	}
	if cm.RotatingDeviceID {
		n.window.rotatingID = (&rotatingDeviceID{st: n.st, logger: n.logger}).next
	}
	if err := wireCommissioningWindow(n.windowLife, n.window, n.st); err != nil { //nolint:contextcheck // the window lives as long as the node: windowLife, not New's ctx
		return nil, err
	}

	// Every CASE identity signs through the node's operational keystore.
	n.caseIDs.keys = n.root.OperationalCredentials.Keystore()

	// --- fabric hooks (main.go:342-385 at b4ea1f96^) ---------------------------------
	// The host's observers run after each (observers.go).
	n.root.OperationalCredentials.OnFabricLeaving(n.fabricLeaving)
	// The facade's callbacks are the server's first: the root is not yet
	// reachable by a host ([Node.Root] hands it out after New), so every
	// host callback registers after them, runs after them and cannot
	// remove them — the stops are dropped.
	n.root.OperationalCredentials.OnFabricRemoved(n.observedFabricRemoved)
	n.root.OperationalCredentials.OnFabricUpdated(n.observedFabricUpdated)
	// The node drops a removed fabric's state from every server itself
	// (dropFabricState); the bridge's own drop stands aside.
	ownFabricState(n.br)
	// A run-time rollback's owed event is acknowledged behind the
	// ObserveAsync hooks it queued, as one delivered at start.
	setOwedFabricEvent(n.root.OperationalCredentials, n.owedFabricEvent)
	setFabricStays(n.root.OperationalCredentials, n.sessionEvents.fabricStays)
	setRollbackOwed(n.root.OperationalCredentials, func(retry func(ctx context.Context) (done bool)) { n.tryLater("fabric rollback", retry) })
	n.root.OperationalCredentials.OnFabricChanged(n.observedFabricChanged)

	n.wireEventsUTC()

	// Event numbers continue across a reboot (main.go:387-397 at b4ea1f96^).
	// A ceiling the store cannot read fails New, as the reboot count does:
	// numbering from 1 would write a lower ceiling over the stored one and
	// hand out numbers a controller has seen.
	ceiling, found, err := n.st.GetMetadataCounter(ctx, store.MetadataKeyEventNumber)
	if err != nil {
		return nil, fmt.Errorf("node: event number ceiling: %w", err)
	}
	if found {
		n.br.EventLog().SeedNumber(datatype.EventNumber(ceiling))
	}
	// A refused ceiling stays unwritten in the log too, which writes it
	// again at the next event (im.EventLog.SetCeilingPersistence); without one the
	// node does. One warning stands for all that are refused in a row.
	var ceilingRefused atomic.Bool
	n.br.EventLog().SetCeilingPersistence(func(ceiling datatype.EventNumber) error { //nolint:contextcheck // runs per event-number ceiling, for the node's lifetime: under n.life's values, not New's call
		// The node's values, not its cancellation: a ceiling an event
		// during Stop raises is still written.
		life := context.WithoutCancel(n.life)
		err := n.st.SetMetadataCounter(life, store.MetadataKeyEventNumber, uint64(ceiling))
		if refused := err != nil; ceilingRefused.Swap(refused) != refused && refused {
			n.saveLater(life, "event number ceiling", err, func(context.Context) error { return n.br.EventLog().PersistCeiling() })
		}
		return err
	}, 0)

	// --- the client stack and the binding manager -------------
	if cfg.Client != nil {
		if n.client, err = n.newClientStack(*cfg.Client); err != nil { //nolint:contextcheck // the client stack runs for the node's lifetime, not New's call
			return nil, err
		}
		// The root's time client reads the trusted time source over the
		// client stack, as the commissioner reach does.
		if ts := n.root.TimeSynchronization; ts != nil {
			ts.AttachTimePeerReader(timePeerReader{n})
		}
	}
	n.watchMatterTime()
	if n.bindings, err = n.newBindings(); err != nil {
		if n.client != nil {
			n.client.close(ctx)
		}
		return nil, err
	}
	n.blockOnAttestationError(ctx)
	ok = true
	return n, nil
}

// blockOnAttestationError refuses commissioning while the configured
// chain did not load (AttestationFromFiles.BlockCommissioningOnError).
func (n *Node) blockOnAttestationError(ctx context.Context) {
	if n.attestationErr == nil {
		return
	}
	n.logger.ErrorContext(ctx, "attestation.files", slog.Any("err", n.attestationErr),
		slog.String("hint", "new commissioning is refused until the files load; paired controllers keep working"))
	n.SetCommissioningBlocked(ctx, n.attestationErr)
}

// hostAdvertiser is the host's advertiser m names ([MDNSAdvertiser]); nil
// when the node builds its own.
func hostAdvertiser(m MDNS) Advertiser {
	if a, ok := m.(MDNSAdvertiser); ok {
		return a.Advertiser
	}
	return nil
}

// openStores resolves cfg.Store (n.store): the overrides, or the two stores on DB
// with their schemas applied (persist.go:95-110).
func (n *Node) openStores(ctx context.Context) error {
	if path := n.store.Path; path != "" {
		db, err := openStorePath(path, n.store.MustExist)
		if err != nil {
			return err
		}
		n.ownedDB = db
		n.store.DB = db
	}
	sc := n.store
	n.st = sc.Credentials
	if sc.DB != nil {
		found, err := applySchemas(ctx, sc.DB, sc.MustExist, n.logger)
		if err != nil {
			return err
		}
		n.storeNew = !found.Initialized
		if n.storeNew {
			n.logger.WarnContext(ctx, "matter.node.store.new", slog.String("path", found.Path),
				slog.String("detail", "the database held no store: the node starts new, paired with no controller. Right for a first start; otherwise the database is missing, empty or at another path: stop, put it back and start again"))
		}
		if n.st == nil {
			st, err := openCredentials(ctx, sc)
			if err != nil {
				return err
			}
			n.settleScrub(ctx, sc)
			n.st = st
			n.builtCredentials = true
		}
		if sc.Endpoints == nil {
			n.store.Endpoints = sqlitestore.New(sc.DB)
			n.builtEndpoints = true
		}
	}
	return nil
}

// applySchemas brings db to the schemas this release writes, store's and the endpoint
// numbers', and returns what db held before. store.Apply refuses a database of a newer
// release before the first write. With mustExist a database that holds no store is
// [store.ErrNoStore].
func applySchemas(ctx context.Context, db *sql.DB, mustExist bool, log *slog.Logger) (found store.State, err error) {
	if found, err = store.Inspect(ctx, db); err != nil {
		return found, fmt.Errorf("node: %w", err)
	}
	if mustExist && !found.Initialized {
		return found, fmt.Errorf("node: %w: %q", store.ErrNoStore, found.Path)
	}
	if err := store.Apply(ctx, db, log); err != nil {
		return found, fmt.Errorf("node: apply store schema: %w", err)
	}
	if err := sqlitestore.Apply(ctx, db); err != nil {
		return found, fmt.Errorf("node: apply endpoint schema: %w", err)
	}
	return found, nil
}

// settleScrub runs the scrub the file owes, of a factory reset or a sealing
// that did not finish it. One that does not finish now either (a full disk, a
// reader on the -wal) does not keep the node down: the rows are as they
// should be, the former bytes may remain in the file, which is said once
// here, and the next start tries again. Under a sealer openCredentials has
// run it (store.NewSealed).
func (n *Node) settleScrub(ctx context.Context, sc storeSpec) {
	settle := sealseam.StoreSettleScrub
	if sc.Sealer != nil {
		settle = func(ctx context.Context, db *sql.DB) (bool, error) { return store.New(db).ScrubOwed(ctx) }
	}
	if owed, err := settle(ctx, sc.DB); owed || err != nil {
		n.logger.WarnContext(ctx, "matter.store.seal_scrub_owed",
			slog.String("detail", "the former bytes of a secret that left the database may remain in its file until a later start scrubs it"),
			slog.Any("err", err))
	}
}

// openCredentials builds the credential store on sc.DB, sealed with
// sc.Sealer when one is set (store.NewSealed; the schema is applied).
func openCredentials(ctx context.Context, sc storeSpec) (*store.Store, error) {
	if sc.Sealer == nil {
		return store.New(sc.DB), nil
	}
	st, err := store.NewSealed(ctx, sc.DB, sc.Sealer)
	if err != nil {
		return nil, fmt.Errorf("node: open the sealed store: %w", err)
	}
	return st, nil
}

// buildRestoredRoot builds the root (buildLevelledRoot) and restores what
// the store keeps for it (restoreStored).
func (n *Node) buildRestoredRoot(ctx context.Context, d rootDeps) error {
	if err := n.buildLevelledRoot(ctx, d); err != nil {
		return err
	}
	return n.restoreStored(ctx)
}

// restoreStored is New's restore of what the store keeps for the node
// itself: the root's NodeLabel, Location and ConfigurationVersion
// (restoreRoot), and the forgets a refused write or a crash left half
// done, finished before the host adds anything.
func (n *Node) restoreStored(ctx context.Context) error {
	if err := n.persisted.restoreRoot(ctx, n.root.BasicInformation); err != nil {
		return err
	}
	if n.agg != nil {
		// One that the store refuses again stays recorded for the next New, and
		// its keys are freed by an Add of them as in the run it was made in.
		if err := n.agg.finishForgets(ctx); err != nil {
			n.logger.WarnContext(ctx, "aggregator.forget_unfinished", slog.Any("err", err))
		}
	}
	return nil
}

// abandon releases what a New that failed had begun: the node's
// lifetime, the advertiser it built and the store file it opened.
func (n *Node) abandon() {
	n.cancel()
	if n.ownsAdvertiser {
		_ = n.advertiser.Close()
	}
	n.closeOwnedDB()
}

// closeOwnedDB closes the handle the node opened for StorePath.Path; a no-op
// for a host's own handle.
func (n *Node) closeOwnedDB() {
	if n.ownedDB == nil || n.keepOwnedDB {
		return
	}
	if err := n.ownedDB.Close(); err != nil {
		n.logger.Warn("node.store.close", slog.Any("err", err))
	}
	n.ownedDB = nil
}

// advertisement is the commissionable record of the node's own window
// (main.go:313-333 at b4ea1f96^): CM=1, the configured discriminator, the product
// description's name and device type — zero when the host states none,
// which the window infers each time it advertises
// (commissionableDeviceType).
func (n *Node) advertisement() (bridge.CommissioningAdvertisement, error) {
	var instanceID [8]byte
	if _, err := rand.Read(instanceID[:]); err != nil {
		return bridge.CommissioningAdvertisement{}, fmt.Errorf("node: commissioning instance id: %w", err)
	}
	pd := n.cfg.ProductDescription
	name := n.cfg.advertisedName()
	return bridge.CommissioningAdvertisement{
		InstanceID:    instanceID,
		Discriminator: n.cfg.Commissioning.Discriminator,
		VendorID:      pd.VendorID,
		ProductID:     pd.ProductID,
		NodeLabel:     name,
		// RotatingID is set per advertised window
		// (commissioningHost.rotatingID, [Commissioning].RotatingDeviceID).
		CommissioningMode:  1, // §4.3.1.7 CM=1: standard commissioning window
		DeviceTypeID:       pd.DeviceType,
		Hints:              n.cfg.Commissioning.PairingHints,
		PairingInstruction: n.cfg.Commissioning.PairingInstruction,
	}, nil
}

// The Rotating Device Identifier's two values in the node's store: the
// unique id (hex, drawn once) as a secret setting — sealed under
// store.NewSealed: whoever reads it computes every RI the node
// advertises — and the lifetime
// counter as a metadata counter ([Commissioning].RotatingDeviceID).
const (
	settingRotatingIDUniqueID          store.SecretSetting = "commissioning.rotating_device_id.unique_id"
	metadataKeyRotatingLifetimeCounter string              = "rotating_device_id_lifetime_counter"
)

// rotatingDeviceID is the source of the commissionable record's RI. Follows
// connectedhomeip: the unique id is 16 bytes or longer
// (src/include/platform/CHIPDeviceConfig.h:380-384 at 043d5633); the
// lifetime counter advances once per start of a commissioning
// advertisement (GenericConfigurationManagerImpl.ipp:470-476, called from
// CommissioningWindowManager.cpp:545-550 StartAdvertisement), is persisted
// on every advance (src/lib/support/LifetimePersistedCounter.h:92-99) and
// enters the identifier as its low 16 bits
// (GenericConfigurationManagerImpl.ipp:589). Unlike connectedhomeip's
// generic platform, which keeps a compile-time unique id in RAM
// (GenericConfigurationManagerImpl.h:128-130), the unique id here is
// random and persisted, so no two nodes share it and it survives a
// restart. connectedhomeip starts its advertisement again after each
// failed PASE attempt inside a window (CommissioningWindowManager.cpp:171-189,
// :356) and advances the counter then too, where
// CHIP_ENABLE_ADDITIONAL_DATA_ADVERTISING is set (:547-550); here the counter
// advances once per advertised window (own, enhanced, basic) — this
// module's rule, the counter advanced and persisted before the window's
// record is published, as connectedhomeip advances before it advertises.
type rotatingDeviceID struct {
	st     Settings
	logger *slog.Logger
	// mu serialises next: two windows advertised at once take two
	// counter values.
	mu sync.Mutex
}

// next advances the lifetime counter, persists it and returns the RI for
// the window being advertised; "" (no RI in the record) when the store
// fails, logged.
func (r *rotatingDeviceID) next(ctx context.Context) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	uid, err := r.uniqueID(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "commissioning.rotating_id", slog.Any("err", err))
		return ""
	}
	counter, _, err := r.st.GetMetadataCounter(ctx, metadataKeyRotatingLifetimeCounter)
	if err != nil {
		r.logger.WarnContext(ctx, "commissioning.rotating_id", slog.Any("err", fmt.Errorf("node: read the RI lifetime counter: %w", err)))
		return ""
	}
	counter++
	if counter > 1<<62 { // the store's counter bound; the RI takes the low 16 bits only
		counter = 1
	}
	if err := r.st.SetMetadataCounter(ctx, metadataKeyRotatingLifetimeCounter, counter); err != nil {
		r.logger.WarnContext(ctx, "commissioning.rotating_id", slog.Any("err", fmt.Errorf("node: persist the RI lifetime counter: %w", err)))
		return ""
	}
	return mdns.GenerateRotatingID(uid, uint16(counter)) //nolint:gosec // G115: the identifier carries the counter's low 16 bits
}

// uniqueID is the persisted unique id, drawn and stored at its first use.
func (r *rotatingDeviceID) uniqueID(ctx context.Context) ([]byte, error) {
	v, ok, err := r.st.GetSetting(ctx, settingRotatingIDUniqueID)
	if err != nil {
		return nil, fmt.Errorf("node: read the RI unique id: %w", err)
	}
	if ok {
		uid, err := hex.DecodeString(v)
		if err != nil || len(uid) < mdns.RotatingIDUniqueIDLength {
			return nil, fmt.Errorf("node: the stored RI unique id is not %d hex-encoded bytes or more", mdns.RotatingIDUniqueIDLength)
		}
		return uid, nil
	}
	uid := make([]byte, mdns.RotatingIDUniqueIDLength)
	if _, err := rand.Read(uid); err != nil {
		return nil, fmt.Errorf("node: draw the RI unique id: %w", err)
	}
	if err := r.st.SetSetting(ctx, settingRotatingIDUniqueID, hex.EncodeToString(uid)); err != nil {
		return nil, fmt.Errorf("node: persist the RI unique id: %w", err)
	}
	return uid, nil
}

// fabricInstalled is OperationalCredentials' OnFabricInstalled: the CASE
// identity is rebuilt from the new fabric and its operational record
// published — the only publish a freshly commissioned fabric gets
// (main.go:253-275 at b4ea1f96^).
func (n *Node) fabricInstalled(ctx context.Context, fabricIndex datatype.FabricIndex, _, _ uint64, _ []byte) {
	n.invalidateFabricCount()
	if err := n.caseIDs.load(ctx, n.st, fabricIndex); err != nil {
		n.logger.WarnContext(ctx, "case.identity.reload_failed", slog.Any("err", err))
		n.oweIdentity(fabricIndex, err)
		return
	}
	if !n.announceInstalled(ctx, fabricIndex) {
		n.logger.WarnContext(ctx, "case.identity.announce_skipped", slog.Int("fabric_index", int(fabricIndex)))
	}
}

// invalidateFabricCount drops the kept fabric count
// ([fabricCountCache]): a fabric was installed or removed.
func (n *Node) invalidateFabricCount() {
	if n.window != nil {
		n.window.fabrics.invalidate()
	}
}

// announceInstalled publishes fabricIndex's operational record from the
// fabric's loaded CASE identity, and reports false for a fabric without
// one. A removal or an UpdateNOC that forgot or replaced the identity
// while the record was being published withdrew a record that was not
// yet out; the record is withdrawn again once it is, so a removed
// fabric's record does not stay published. The withdraw and the publish
// of one fabric are ordered by the identity: a removal forgets it before
// it withdraws ([Node.fabricRemoved]).
func (n *Node) announceInstalled(ctx context.Context, fabricIndex datatype.FabricIndex) bool {
	compressedID, nodeID, ok := n.caseIDs.announceIdentity(fabricIndex)
	if !ok {
		return false
	}
	n.announceFabric(ctx, fabricIndex, compressedID, nodeID)
	if c, id, still := n.caseIDs.announceIdentity(fabricIndex); !still || c != compressedID || id != nodeID {
		n.withdrawFabric(ctx, fabricIndex, compressedID, nodeID)
	}
	return true
}

// announceFabric publishes the operational record of fabricIndex's
// identity through the bridge. It returns no error: when the advertiser
// refuses, the log says so, the fabric stays committed and the next
// announcement publishes it; a failed AddNOC would not be repeated.
func (n *Node) announceFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedID [8]byte, nodeID datatype.NodeID) {
	if err := n.br.AnnounceFabric(ctx, fabricIndex, compressedID, nodeID); err != nil {
		n.logger.WarnContext(ctx, "matter.mdns.fabric_publish_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// withdrawFabric retracts the operational record of an identity
// fabricIndex held; a withdraw the advertiser refuses is logged, as
// [Node.announceFabric] logs a publish.
func (n *Node) withdrawFabric(ctx context.Context, fabricIndex datatype.FabricIndex, compressedID [8]byte, nodeID datatype.NodeID) {
	if err := n.br.WithdrawFabric(ctx, fabricIndex, compressedID, nodeID); err != nil {
		n.logger.WarnContext(ctx, "matter.mdns.fabric_withdraw_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// fabricLeaving is the cluster's OnFabricLeaving hook: the Leave event,
// then the flush of the fabric's subscriptions, both while the store
// still holds the fabric. Mirrors matter.js Fabric.leave
// (packages/protocol/src/fabric/Fabric.ts:456-466 at 2fc8945be, leave):
// the leaving event BasicInformationServer answers with Leave
// (BasicInformationServer.ts:175, :186-188), then every session's
// closeSubscriptions(true), then the delete. A fail-safe's revert
// deletes without leaving (FailsafeContext.ts:275-278) and emits none.
func (n *Node) fabricLeaving(ctx context.Context, fabricIndex datatype.FabricIndex) {
	n.contain("leave_event", func() { n.root.BasicInformation.EmitLeave(ctx, fabricIndex) })
	n.br.EmitFabricLeavingContext(ctx, fabricIndex)
}

// fabricRemoved is OperationalCredentials' OnFabricRemoved
// (main.go:342-363 at b4ea1f96^), the one function that runs every
// consequence of a fabric's removal once the store no longer holds it:
// first every server's state for the fabric, through the removal
// contract on the root, the Aggregator and every endpoint
// ([Node.dropFabricState]); then what is no cluster server's state — the
// CASE identity and record, the bridge's subscriptions, window, groups,
// scenes, sessions and the host's hook, the event log, the
// terms-and-conditions acceptance and the node's own window once the
// last fabric is gone. A step that panics is logged and the next still runs
// ([Node.contain]). The Leave event went out in [Node.fabricLeaving].
//
// The servers drop their state first, and no listener of what they tell under the
// context of the drop holds up the close of the fabric's sessions: it is the host's
// code and may take its time. A server that is telling already on another goroutine
// goes on, and one that sets itself as a host does tells at once
// ([changetx.Postpone]).
func (n *Node) fabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if n.reachRec != nil {
		n.reachRec.fabricGone(fabricIndex)
	}
	n.compRec.fabricGone(fabricIndex)
	n.cmdRec.fabricGone(fabricIndex)
	n.otaRec.fabricGone(fabricIndex)
	n.invalidateFabricCount()
	n.dropStateThenClose(ctx, fabricIndex)
	// The removed fabric's fabric-sensitive events leave the log
	// (FabricScopedDataHandler.ts:111-159 at 2fc8945be), and one that a
	// server still emits is not taken (BD-Matter-Event-GoneFabric).
	if log := n.br.EventLog(); log != nil {
		n.contain("drop_fabric_events", func() { log.DropFabric(fabricIndex) })
	}
	// The last fabric's removal resets the terms-and-conditions acceptance
	// (GeneralCommissioningCluster.cpp:357-374 at 043d5633).
	if srv := n.root.GeneralCommissioning; srv != nil {
		// A fail-safe armed for the removed fabric expires with its
		// rollback; one the rollback itself removed the fabric of is disarmed
		// already.
		n.contain("fail_safe_fabric_removed", func() { n.root.failSafe.FabricRemoved(ctx, fabricIndex) })
		n.contain("terms_reset", func() {
			switch fabrics, err := n.st.ListFabrics(ctx); {
			case err != nil:
				n.logger.WarnContext(ctx, "node.terms.reset", slog.Any("err", err))
			case len(fabrics) == 0:
				if err := n.root.failSafe.LastFabricRemoved(ctx); err != nil {
					n.logger.WarnContext(ctx, "node.terms.reset", slog.Any("err", err))
				}
			}
		})
	}
	n.reopenIfDecommissionedWhenIdle(ctx)
}

// dropStateThenClose is the part of [Node.fabricRemoved] from the servers' drop to
// the end of the fabric's sessions; the servers' listeners hear of the drop after it.
func (n *Node) dropStateThenClose(ctx context.Context, fabricIndex datatype.FabricIndex) {
	held, tell := changetx.Postpone(ctx)
	defer tell()
	n.dropFabricState(held, fabricIndex)
	compressedID, nodeID, hadIdentity := n.caseIDs.forget(fabricIndex)
	// The client stacks' peers of the fabric, after its identity went: no
	// handshake starts for the fabric from here on, and the sweep ends one
	// that started before.
	n.contain("forget_client_peers", func() { n.forgetClientPeers(ctx, fabricIndex) })
	if hadIdentity {
		n.contain("withdraw_fabric", func() { n.withdrawFabric(ctx, fabricIndex, compressedID, nodeID) })
	}
	n.br.EmitFabricRemoved(ctx, fabricIndex)
}

// reopenIfDecommissionedWhenIdle reopens the own window after the removal
// of a commissioned node's last fabric (reopenWhenIdle). A fabric that
// only the fail-safe added — a first commissioning rolled back — does not
// decommission the node: matter.js's #syncCommissioned sees no change
// for it (commissioned was never set, CommissioningServer.ts:148-152 at
// 2fc8945be; a deletion is synced at once, :118-134) and starts no reset
// (:136-140), so the window stays as the commissioning left it.
func (n *Node) reopenIfDecommissionedWhenIdle(ctx context.Context) {
	if !n.commissioned.Load() {
		return
	}
	if fabrics, err := n.st.ListFabrics(ctx); err != nil || len(fabrics) > 0 {
		return
	}
	n.commissioned.Store(false)
	n.reopenWhenIdle()
}

// reopenPollInterval is how often a pending reopen after the last fabric's
// removal checks whether the node has become idle.
const reopenPollInterval = 250 * time.Millisecond

// reopenWhenIdle reopens the node's own commissioning window once the last
// fabric is gone and the node is idle: no fail-safe armed and no session
// left — the session that carried RemoveFabric closes after its response.
// A fabric that exists by then (a commissioning completed under the
// fail-safe) cancels it. Mirrors matter.js CommissioningServer
// #resetWhenIdle (CommissioningServer.ts:175-200); the erase that follows
// there is not mirrored (BD-Matter-LastFabricReopenWithoutErase). One
// pending reopen at a time, bounded by the node's lifetime.
func (n *Node) reopenWhenIdle() {
	if !n.reopenPending.CompareAndSwap(false, true) {
		return
	}
	started := n.goKeeper(func() {
		defer n.reopenPending.Store(false)
		tick := n.cfg.Clock.NewTicker(reopenPollInterval)
		defer tick.Stop()
		for {
			armed := n.root.GeneralCommissioning != nil && n.root.GeneralCommissioning.FailSafeArmed()
			sessions := n.sec.sessions.Active()
			if !armed && sessions == 0 {
				n.resetLocationIfDecommissioned()
				n.reopenUnlessStopping()
				return
			}
			if checked := n.reopenChecked; checked != nil {
				checked(armed, sessions)
			}
			select {
			case <-n.life.Done():
				return
			case <-tick.C():
			}
		}
	})
	if !started {
		n.reopenPending.Store(false)
	}
}

// resetLocationIfDecommissioned returns BasicInformation's Location, which
// a commissioner's SetRegulatoryConfig may have set, to the node's own once
// the last fabric is gone and the node idle. matter.js erases the whole node
// there (CommissioningServer.ts:200-201 at 2fc8945be, #endPendingReset and erase); the rest of what it
// erases stays (BD-Matter-LastFabricReopenWithoutErase). A fabric that
// exists by now keeps the Location. A stopping node does too, and resets it when
// it starts again (settleLocation).
func (n *Node) resetLocationIfDecommissioned() {
	if n.stopBegan() || n.root.BasicInformation == nil {
		return
	}
	if fabrics, err := n.st.ListFabrics(n.windowLife); err != nil || len(fabrics) > 0 {
		return
	}
	n.resetLocation(n.windowLife)
}

// resetLocation is the reset of resetLocationIfDecommissioned. The mark that it
// is due goes after it, so one that fails or is cut short is made at the next
// start.
func (n *Node) resetLocation(ctx context.Context) {
	err := n.root.BasicInformation.ResetLocation(ctx)
	if err == nil {
		err = n.st.DeleteSettings(ctx, store.Setting(rootLocationCommissionedKey))
	}
	if err != nil {
		n.logger.WarnContext(ctx, "node.location.reset", slog.Any("err", err))
	}
}

// settleLocation is what a start does about the Location of a node that holds
// fabrics or none: with one it is marked as the commissioning's, without one it
// is reset when it still is, as the node stopped before it was idle.
func (n *Node) settleLocation(ctx context.Context, fabrics int) {
	if n.root.BasicInformation == nil {
		return
	}
	if fabrics > 0 {
		n.persisted.markLocation(ctx)
		return
	}
	switch due, err := n.persisted.locationCommissioned(ctx); {
	case err != nil:
		n.logger.WarnContext(ctx, "node.location.reset", slog.Any("err", err))
	case due:
		n.resetLocation(ctx)
	}
}

// reopenUnlessStopping is reopenWhenIdle's reopen, which a Stop that began
// cancels: under keeperMu, so it either opens the window before stopLocked
// set stopping — and br.Stop then stops the window's timer — or not at all
// (TestReopenPendingAtStopArmsNoWindow). It runs on windowLife, which Stop
// cancels before it waits for keeperMu (TestStopEndsAReopenWaitingOnTheLifetime).
func (n *Node) reopenUnlessStopping() {
	n.unlessStopping(func() { n.window.reopenIfDecommissioned(n.windowLife, n.st, false) })
}

// unlessStopping runs fn under keeperMu unless a Stop began, so Stop's
// teardown begins after fn returned or fn does not run.
func (n *Node) unlessStopping(fn func()) {
	n.keeperMu.Lock()
	defer n.keeperMu.Unlock()
	if !n.stopping {
		fn()
	}
}

// stopBegan reports whether a Stop began: the keepers' gate (stopping),
// which the host's window calls share, read lock-free (stopFlag) — it
// takes no keeperMu, so a caller under another lock adds no edge to it.
func (n *Node) stopBegan() bool {
	return n.stopFlag.Load()
}

// goKeeper runs fn on a goroutine Stop waits for (keepers), unless Stop
// began; it reports whether it started one. A handler that outlives
// br.Stop's bounded wait starts nothing (TestLateHandlerKeeperDoesNotRaceStop).
func (n *Node) goKeeper(fn func()) bool {
	n.keeperMu.Lock()
	defer n.keeperMu.Unlock()
	if n.stopping {
		return false
	}
	return n.keepers.Go(func() { n.contain("keeper", fn) }) == nil
}

// oweRecordSweep has the resumption records of fabricIndex removed once the store
// takes it, which refused with err.
func (n *Node) oweRecordSweep(fabricIndex datatype.FabricIndex, err error) {
	n.saveLater(n.life, fmt.Sprintf("the removal of the resumption records of fabric %d", fabricIndex), err, func(ctx context.Context) error {
		return n.caseIDs.sweepRecords(ctx, n.st, fabricIndex)
	})
}

// fabricUpdated is OperationalCredentials' OnFabricUpdated
// (main.go:365-385 at b4ea1f96^): UpdateNOC moves the CASE identity and the
// operational record, and ends the fabric's other sessions, each told
// with a CloseSession (Bridge.CloseFabricSessionsExcept). The fabric's
// resumption records go with the replaced identity, so no peer resumes a
// session established under the old NOC, and so do the client stack's
// sessions and records towards the fabric's peers
// ([Node.closeClientFabricSessions]). Mirrors matter.js
// packages/protocol/src/common/FailsafeContext.ts:171-174 (replaceFabric →
// SessionManager.deleteResumptionRecordsForFabric, SessionManager.ts:591);
// the sessions close by the command itself,
// `await timedOp.associatedFabric.replaced(this.context.exchange)`
// (packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:373-374
// at 2fc8945be).
func (n *Node) fabricUpdated(ctx context.Context, fabricIndex datatype.FabricIndex) {
	// Before the identity moves: no handshake under the new one resumes from a
	// record of the old one, however long the store takes to remove it.
	n.caseIDs.markRecords(fabricIndex)
	oldCompressed, oldNode, hadOld := n.caseIDs.announceIdentity(fabricIndex)
	loadErr := n.caseIDs.load(ctx, n.st, fabricIndex)
	if loadErr != nil {
		// The identity the store holds could not be read: the one in
		// memory is not the committed one any more (the replaced NOC, or
		// after a rolled-back update the new one), so it answers no
		// Sigma1 and is no longer advertised until a later load succeeds
		// (oweIdentity below).
		// connectedhomeip deletes the fabric when the commit of its
		// pending data fails in storage, on an update as well
		// (FabricTable.cpp:2064-2070 at 043d5633); the stored fabric is
		// kept here, a failed read being one a later read may serve
		// (judgement).
		if c, nd, ok := n.caseIDs.forget(fabricIndex); ok {
			n.withdrawFabric(ctx, fabricIndex, c, nd)
		}
	}
	// The identity moved first: a handshake from here on runs under the
	// new NOC, a handshake in flight that began under the old one admits
	// no session (caseIdentities.admitSessionAt, handshakeStake.of), and
	// the sweep below takes every record and session made under the old
	// one; the bridge's CloseFabricSessionsAfterUpdate is where a pending
	// handshake of the fabric is aborted.
	n.closeClientFabricSessions(ctx, fabricIndex)
	// After the client stack's handshakes ended, so that none of their records is
	// left behind it, and also for a command whose context has ended.
	if err := n.caseIDs.sweepRecords(context.WithoutCancel(ctx), n.st, fabricIndex); err != nil {
		n.oweRecordSweep(fabricIndex, err)
	}
	// The groups manager holds the fabric's node id for the source node
	// id of the group messages it sends and the local node id of those it
	// receives; an UpdateNOC with another node id rewrote the fabric row
	// (cluster/core UpdateFabricNodeID), so the manager reads the node id
	// again, whether or not the CASE identity loaded — only the node id:
	// no group state moved, so no Groupcast observer runs under the NOC
	// lock and no DataVersion moves. matter.js reads the node id through
	// the fabric manager on every access
	// (packages/protocol/src/session/GroupSession.ts:235-237 at 2fc8945be).
	if err := n.groups.ReloadNodeID(ctx, fabricIndex); err != nil {
		n.logger.WarnContext(ctx, "groups.fabric.node_id_reload_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
	if loadErr != nil {
		// The new identity could not be read; what the update replaced is
		// gone all the same: the fabric's pending handshakes are aborted
		// and its sessions end, as on a reload that succeeds. Nothing is
		// announced under an identity the node does not hold.
		n.logger.WarnContext(ctx, "case.identity.reload_failed", slog.Any("err", loadErr))
		n.br.CloseFabricSessionsAfterUpdate(ctx, fabricIndex)
		n.oweIdentity(fabricIndex, loadErr)
		return
	}
	if newCompressed, newNode, ok := n.caseIDs.announceIdentity(fabricIndex); ok && (!hadOld || newCompressed != oldCompressed || newNode != oldNode) {
		if hadOld {
			n.withdrawFabric(ctx, fabricIndex, oldCompressed, oldNode)
		}
		n.announceFabric(ctx, fabricIndex, newCompressed, newNode)
	}
	n.br.CloseFabricSessionsAfterUpdate(ctx, fabricIndex)
}

// observedFabricInstalled is the facade's fabricInstalled, then the
// host's OnFabricAdded with what the AddNOC hook carries.
func (n *Node) observedFabricInstalled(ctx context.Context, fabricIndex datatype.FabricIndex, fabricID datatype.FabricID, nodeID datatype.NodeID, rootPublicKey []byte) {
	// An index handed out again (the counter wrapped, or an explicit
	// index) starts without what a server still holds for the removed
	// fabric of that index: no controller wrote for the new fabric yet,
	// so whatever is held for the index is the old one's.
	n.dropFabricState(ctx, fabricIndex)
	// The bridge admits the index to the event log when the root reports the
	// administrator's entry, before this hook; a root without that report is
	// admitted here.
	if log := n.br.EventLog(); log != nil {
		log.AdmitFabric(fabricIndex)
	}
	n.fabricInstalled(ctx, fabricIndex, uint64(fabricID), uint64(nodeID), rootPublicKey)
	n.setAnnounced(fabricIndex, true)
	list := n.observerList()
	if !slices.ContainsFunc(list, func(o Observers) bool { return o.OnFabricAdded != nil }) {
		return
	}
	info := FabricInfo{FabricIndex: fabricIndex, FabricID: fabricID, NodeID: nodeID, RootPublicKey: append([]byte(nil), rootPublicKey...)}
	if stored, ok := n.fabricInfo(ctx, fabricIndex); ok {
		info.CompressedFabricID = stored.CompressedFabricID
	}
	octx := context.WithoutCancel(ctx)
	for _, o := range list {
		if fn := o.OnFabricAdded; fn != nil {
			observe(n.logger, "fabric_added", func() { fn(octx, info) })
		}
	}
}

// observedFabricRemoved is the facade's fabricRemoved, then the host's
// OnFabricRemoved. The store no longer holds the fabric when the hook
// fires, so its identity is read from the CASE identity the facade holds
// until its own handler forgets it.
func (n *Node) observedFabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if !n.setAnnounced(fabricIndex, false) {
		// The rolled-back row of an AddNOC that failed: the host never
		// saw it added, so it is not told of a removal; the facade's
		// cleanup runs all the same.
		n.fabricRemoved(ctx, fabricIndex)
		return
	}
	info := FabricInfo{FabricIndex: fabricIndex}
	if f, ok := n.caseIDs.forFabric(fabricIndex); ok {
		info.FabricID = f.identity.FabricID
		info.NodeID = f.identity.NodeID
		info.CompressedFabricID = f.identity.CompressedFabricID
		info.RootPublicKey = append([]byte(nil), f.rootPublicKey...)
	}
	n.fabricRemovedWith(ctx, info)
}

// setAnnounced records whether the host may know of fabricIndex and
// returns whether it could before.
func (n *Node) setAnnounced(fabricIndex datatype.FabricIndex, known bool) bool {
	n.announcedMu.Lock()
	defer n.announcedMu.Unlock()
	was := n.announced[fabricIndex]
	if known {
		if n.announced == nil {
			n.announced = map[datatype.FabricIndex]bool{}
		}
		n.announced[fabricIndex] = true
	} else {
		delete(n.announced, fabricIndex)
	}
	return was
}

// deliverOwedFabricEvents runs, once, the fabric hooks the store owes
// (store.Fabrics.OwedFabricEvents) and acknowledges each after its hooks
// ran, so a process that ends between the two runs them again at its next
// start: at least once. An event is owed by every rollback
// (store.Fabrics.RollbackFabric records it in the rollback's own write):
// the ones OperationalCredentials made at construction, of a row the
// previous run left pending, and a run-time rollback whose process ended
// before its hooks ran — a run-time rollback that reached its hooks
// acknowledged its event itself.
//
// For a removed fabric — an AddNOC that no CommissioningComplete committed
// — the node runs its fabric-removed fan-out and the host's
// OnFabricRemoved with the identity the row carried, before it serves:
// the run that added it announced it (OnFabricAdded), and the
// commissioner may have written fabric-scoped state for it outside the
// rows its removal cascades — a binding, a trusted time source, an
// Extension entry. connectedhomeip does the same after its start-up
// rollback: FabricTable::Init remembers the deleted index
// (src/credentials/FabricTable.cpp:1129-1140) and Server::Init schedules
// the fail-safe cleanup for it once everything is initialised
// (src/app/server/Server.cpp:672-695 at 043d5633). A removed fabric whose
// index the table holds again — its event outlived a refused
// acknowledgement and the index was handed out anew — is acknowledged
// without running anything: the new fabric's add dropped what the node
// held for the index (observedFabricInstalled). The removal runs only when
// the store answers that the index holds no fabric
// ([store.ErrFabricNotFound]); a lookup that fails otherwise runs nothing
// and leaves the event owed for the next start.
//
// For a reverted fabric — an UpdateNOC that no CommissioningComplete
// committed — the node runs what the rollback at run time runs through
// the OnFabricUpdated hook (observedFabricUpdated): the client stack's
// sessions of the fabric close and the host hears the fabric reverted;
// the resumption records made under the uncommitted identity went with
// the rollback's write. The CASE identity and the operational record are
// not moved here: nothing is announced and no session exists before the
// bridge starts, and Start loads and announces the identity as the store
// holds it again.
//
// A fabric removed for the pending marker of a release before schema v8
// is OperationalCredentials' in-memory record
// (core.OperationalCredentials.RolledBackFabrics, owed no event); its
// removal runs here too. The lifecycle slot is held.
func (n *Node) deliverOwedFabricEvents(ctx context.Context) {
	if n.rolledBackReported {
		return
	}
	n.rolledBackReported = true
	owed, err := n.st.OwedFabricEvents(ctx)
	if err != nil {
		n.logger.WarnContext(ctx, "fabric.owed_events.list_failed", slog.Any("err", err))
	}
	removed := map[datatype.FabricIndex]bool{}
	for i := range owed {
		ev := &owed[i]
		idx := ev.Fabric.FabricIndex
		queued := n.queuedCalls.Load()
		switch ev.Kind {
		case store.FabricPendingAdd:
			removed[idx] = true
			_, err := n.st.GetFabric(ctx, idx)
			if err == nil {
				n.logger.WarnContext(ctx, "fabric.owed_removal.superseded", slog.Int("fabric_index", int(idx)))
				break
			}
			if !errors.Is(err, store.ErrFabricNotFound) {
				// The store could not say whether the index is free: the
				// removal waits, owed, for the next start.
				n.logger.WarnContext(ctx, "fabric.owed_removal.lookup_failed", slog.Int("fabric_index", int(idx)), slog.Any("err", err))
				continue
			}
			n.logger.WarnContext(ctx, "fabric.rolled_back_at_start", slog.Int("fabric_index", int(idx)))
			n.owedHookCalls(func() { n.fabricRemovedWith(ctx, fabricInfoOf(ev.Fabric)) })
		case store.FabricPendingUpdate:
			n.logger.WarnContext(ctx, "fabric.update_rolled_back_at_start", slog.Int("fabric_index", int(idx)))
			n.closeClientFabricSessions(ctx, idx)
			n.owedHookCalls(func() { n.notifyFabricUpdated(ctx, idx) })
		default:
			n.logger.WarnContext(ctx, "fabric.owed_event.unknown_kind", slog.Int("fabric_index", int(idx)), slog.String("kind", ev.Kind.String()))
		}
		n.ackBehindQueued(ctx, queued, func(ctx context.Context) {
			if err := n.st.AckOwedFabricEvent(ctx, ev.ID); err != nil {
				n.logger.WarnContext(ctx, "fabric.owed_event.ack_failed", slog.Int("fabric_index", int(idx)), slog.Any("err", err))
			}
		})
	}
	recs := n.root.OperationalCredentials.RolledBackFabrics()
	for i := range recs {
		if removed[recs[i].FabricIndex] {
			continue
		}
		n.logger.WarnContext(ctx, "fabric.rolled_back_at_start", slog.Int("fabric_index", int(recs[i].FabricIndex)))
		n.fabricRemovedWith(ctx, fabricInfoOf(recs[i]))
	}
}

// ackBehindQueued runs ack, an owed fabric event's acknowledgement, once
// the event's hooks ran: at once when they queued nothing since queued
// (queuedCalls), else behind them on the callback queue. An ObserveAsync
// hook only queued its call, so the event is acknowledged behind it on
// the same queue, once it ran. The hook's call and the acknowledgement
// are exempt from the queue's drop rule: a full queue drops other
// callbacks, never these, so the hook runs in this process and the
// acknowledgement after it. A queue that no longer runs takes neither, and a
// stop whose context ends first leaves the acknowledgement out: the event stays
// owed for the next start.
func (n *Node) ackBehindQueued(ctx context.Context, queued uint64, ack func(context.Context)) {
	if n.queuedCalls.Load() == queued {
		ack(ctx)
		return
	}
	n.queuedExempt(ctx, "owed_fabric_event_ack", func(ctx context.Context) {
		if ctx.Err() == nil { // the stop that gave up on the hook ended its context
			ack(ctx)
		}
	})
}

// owedFabricEvent is the facade's delivery of an owed fabric event that
// OperationalCredentials' run-time rollback landed
// (internal/facadeseam.SetOwedFabricEvent): hooks, the rollback's fabric
// hooks, run with the ObserveAsync hooks they queue exempt from the drop
// rule, and ack runs once those ran (ackBehindQueued) — the rule
// deliverOwedFabricEvents applies at start. A call another goroutine
// queues meanwhile only moves the acknowledgement behind it; a fabric
// hook it queues meanwhile is exempt too, bounded by the fabrics removed
// or updated in that time.
func (n *Node) owedFabricEvent(ctx context.Context, hooks, ack func(context.Context)) {
	queued := n.queuedCalls.Load()
	n.owedHookCalls(func() { hooks(ctx) })
	n.ackBehindQueued(ctx, queued, ack)
}

// owedHookCalls runs fn, an owed fabric event's hook fan-out, with the
// ObserveAsync fabric hooks it queues exempt from the callback queue's
// drop rule (owedHooks, queued).
func (n *Node) owedHookCalls(fn func()) {
	n.owedMu.Lock()
	n.owedRunning++
	n.owedHooks.Store(true)
	n.owedMu.Unlock()
	defer func() {
		n.owedMu.Lock()
		n.owedRunning--
		n.owedHooks.Store(n.owedRunning > 0)
		n.owedMu.Unlock()
	}()
	fn()
}

// fabricRemovedWith is the facade's fabricRemoved for info's fabric, then
// the host's OnFabricRemoved with info.
func (n *Node) fabricRemovedWith(ctx context.Context, info FabricInfo) {
	n.fabricRemoved(ctx, info.FabricIndex)
	octx := context.WithoutCancel(ctx)
	for _, o := range n.observerList() {
		if fn := o.OnFabricRemoved; fn != nil {
			observe(n.logger, "fabric_removed", func() { fn(octx, info) })
		}
	}
}

// observedFabricUpdated is the facade's fabricUpdated, then the host's
// OnFabricUpdated with the fabric as the store now holds it.
func (n *Node) observedFabricUpdated(ctx context.Context, fabricIndex datatype.FabricIndex) {
	n.fabricUpdated(ctx, fabricIndex)
	n.notifyFabricUpdated(ctx, fabricIndex)
}

// observedFabricChanged is the host's OnFabricUpdated after UpdateFabricLabel
// or SetVIDVerificationStatement changed a fabric under the same
// operational identity: the facade has nothing to move (no CASE identity,
// no operational record, no session), the host sees the fabric as the
// store now holds it. matter.js reports these as an "updated" fabric, the
// fabric's persist emitting its replaced event (FabricManager.ts:265-278 at
// 2fc8945be), which the node hands on as fabricsChanged
// (CommissioningServer.ts:118-141 at 2fc8945be).
func (n *Node) observedFabricChanged(ctx context.Context, fabricIndex datatype.FabricIndex) {
	n.notifyFabricUpdated(ctx, fabricIndex)
}

// commissioningCompleted runs the host's OnCommissioningComplete; the
// root's CommissioningComplete hook calls it after its own body
// (root.go).
func (n *Node) commissioningCompleted(ctx context.Context, fabricIndex datatype.FabricIndex) {
	n.failSafe.completed(ctx, fabricIndex)
	n.commissioned.Store(true)
	n.persisted.markLocation(context.WithoutCancel(ctx))
	n.leaveRadioWhenCommissioned() //nolint:contextcheck // the stop outlives the CommissioningComplete request on purpose (its response must not wait for the radio); it is bounded by the node's lifetime, n.life
	// Matter §11.10.7.6 step 4, the PASE sessions cleared after the
	// response, is the bridge's: it reads the command's response on its
	// invoke path (bridge/pase_close.go), for a host without this facade
	// too.
	// The host's GrantFabric decides there; what it does not decide is not
	// granted.
	n.contain("ota_provider_acl", func() { n.ensureOTAProviderACL(ctx) })
	n.contain("webrtc_requestor_acl", func() { n.ensureRequestorACL(ctx) })
	octx := context.WithoutCancel(ctx)
	for _, o := range n.observerList() {
		if fn := o.OnCommissioningComplete; fn != nil {
			observe(n.logger, "commissioning_complete", func() { fn(octx, fabricIndex) })
		}
	}
}

// leaveRadioWhenCommissioned takes a node with a BLE radio off it once its
// commissioning is committed — matter.js endUncommissionedMode on the
// commissioned event (ServerNetworkRuntime.ts:294-308, wired at :386, at
// 2fc8945be), which a fabric added under a fail-safe raises only once the
// fail-safe ended in its commit (CommissioningServer.ts:118-127, :148-158).
// matter.js hands the deletion of the advertiser and the transport to the
// runtime (:300-307); here it runs on a goroutine of its own, so the
// CommissioningComplete response does not wait for the radio, and Stop
// waits for it.
func (n *Node) leaveRadioWhenCommissioned() {
	if !n.cfg.Network.hasBLE() {
		return
	}
	n.goKeeper(func() {
		ctx, cancel := clock.WithTimeout(n.life, clock.Or(n.cfg.Clock), bleStopTimeout)
		defer cancel()
		if err := n.br.StopBLE(ctx); err != nil {
			n.logger.WarnContext(ctx, "commissioning.ble.stop", slog.Any("err", err))
		}
	})
}

// notifyFabricUpdated runs every OnFabricUpdated with the fabric as the
// store now holds it.
func (n *Node) notifyFabricUpdated(ctx context.Context, fabricIndex datatype.FabricIndex) {
	list := n.observerList()
	if !slices.ContainsFunc(list, func(o Observers) bool { return o.OnFabricUpdated != nil }) {
		return
	}
	info, _ := n.fabricInfo(ctx, fabricIndex)
	octx := context.WithoutCancel(ctx)
	for _, o := range list {
		if fn := o.OnFabricUpdated; fn != nil {
			observe(n.logger, "fabric_updated", func() { fn(octx, info) })
		}
	}
}

// Start brings the node online: the bridge starts, and the daemon's
// post-start sequence runs (main.go:402-485 at b4ea1f96^) — the diagnostic-log
// provider, the StartUp and BootReason events, the operational-time
// keeper, the PartsList providers, the CASE identities of the fabrics a
// previous run installed, the re-establishment of their subscriptions,
// the OTA requestor, their operational records, and the node's own
// commissioning window when no fabric exists. Start is idempotent, as
// matter.js Node.start (Node.ts:114-130); after Stop it is [ErrStopped].
//
// The node counts as started once Start completed. A Start that fails
// leaves the node startable, as matter.js's Node.start does — it sets the
// target state back to "offline" and rethrows (Node.ts:124-126 at
// 2fc8945be): the node is not started, a later Start runs the whole start
// path again, and what New opened (the store file of StorePath.Path) stays
// open until Stop.
// Every step that can fail — the DataModelTest check, the PartsList
// providers, the bridge's start (topology, sockets) — runs before
// anything is started, and the bridge's start undoes its own partial
// work (bridge.Bridge.Start), so a failed Start leaves no goroutine, no
// socket and no open window behind. A host that gives up calls Stop;
// [Node.Run] does.
//
// Start waits for a Stop or [Node.FactoryReset] in progress until ctx
// ends, and then returns an error wrapping ctx.Err() without starting.
//
// An uncommissioned node's own window closes after 48 h and nothing
// reopens it: the node is then not commissionable until the host calls
// [Node.OpenOwnWindow] or restarts it; [Observers].OnWindowTransition
// reports the close. With [Commissioning].WindowOnDemand Start opens no
// window at all.
//
// A step after the bridge's start that fails closed does not fail Start:
// the node runs and counts as started, and Start returns
// [ErrStartIncomplete] joined with each step's error, so the host decides
// visibly whether a degraded node may run.
func (n *Node) Start(ctx context.Context) error {
	if err := n.enterLifecycle(ctx); err != nil {
		return err
	}
	defer n.leaveLifecycle()
	switch {
	case n.stopped || n.stopBegun:
		return ErrStopped
	case n.started.Load():
		return nil
	}
	if n.startRec == nil {
		// A Start after a failed one records afresh.
		n.startRec = newStartRecorder(n.cfg.Clock, n.captures, diagreport.TriggerStart)
	}
	rec := n.startRec
	incomplete, err := n.startLocked(ctx, rec)
	if err != nil {
		return n.finishStart(ctx, rec, err)
	}
	n.started.Store(true)
	if n.version.Preview() {
		n.logger.WarnContext(ctx, "matter version is a preview: neither complete nor stable", slog.String("version", n.version.Line()))
	}
	_ = n.finishStart(ctx, rec, nil)
	if len(incomplete) > 0 {
		return errors.Join(append([]error{ErrStartIncomplete}, incomplete...)...)
	}
	return nil
}

// reestablishFormerSubscriptions re-establishes the former subscriptions;
// work, Start's count, is paused while it waits on the controllers.
func (n *Node) reestablishFormerSubscriptions(ctx context.Context, work *countedWork) {
	work.pause()
	n.br.ReestablishFormerSubscriptions(ctx)
	work.resume()
}

// startLocked is Start's work; the lifecycle slot is held. It fails only before it has
// started anything (see Start): every fallible step comes first. A step
// after the bridge's start that fails closed is returned in incomplete.
//
//nolint:funlen // the start sequence; its order is the contract
func (n *Node) startLocked(ctx context.Context, rec *diagrecord.StartRecorder) (incomplete []error, err error) {
	// The start is work in hand of the node's in-flight group but for its
	// wait on the controllers of re-established subscriptions: a
	// fabrictest site does not move its clock under the start's own work,
	// and does move it for the start's peer waits (internal/inflight).
	work := countWork(n.cfg.Clock, inflight.NodeStart)
	defer work.pause()
	// The DataModelTest feature against the node's MaxPathsPerInvoke, before
	// anything goes online. Mirrors matter.js
	// packages/node/src/behaviors/general-diagnostics/GeneralDiagnosticsServer.ts
	// #online (:414-415) → #assertDataModelTest (:186-204 at 2fc8945be):
	// without the feature a MaxPathsPerInvoke above one fails the node's
	// start, with it a limit of one is logged.
	if err := n.checkDataModelTest(); err != nil {
		return nil, err
	}
	// The root's and the Aggregator's live PartsList are the bridge's own
	// (bridge.Bridge.Start installs both providers).
	// The fabric hooks the store owes run before anything is served, and
	// the callback queue runs before them: a delivery acknowledges the
	// event in the store, so an ObserveAsync hook handed to a queue not yet
	// running would never hear it. A failed bridge start stops the queue
	// again, after the owed callbacks ran.
	n.callbacks.Start()
	n.startReachRecorder(ctx)
	n.deliverOwedFabricEvents(ctx)
	// The bridge's start is the last step that can fail; it leaves
	// nothing bound or published when it does (bridge.Bridge.Start).
	// The devices count as served before the bridge's snapshot, so no
	// part moves between that snapshot and Start's end.
	n.markDevicesLive(true)
	n.observeStart(rec)
	begun := rec.Now()
	err = n.br.Start(ctx)
	n.networkStep(rec, begun, err)
	if err != nil {
		n.markDevicesLive(false)
		if err := n.callbacks.Stop(ctx).Wait(ctx); err != nil {
			n.logger.WarnContext(ctx, "node.start.callbacks_run_on", slog.Any("err", err))
		}
		return nil, fmt.Errorf("node: bridge start: %w", err)
	}
	// The goroutines New leaves unstarted (ADR 0026 principle 5): the
	// subscription engine, the session, PASE and CASE reapers — all
	// bounded by the node's lifetime, and started only
	// once the start can no longer fail, so a failed Start leaves none
	// running (the engine cannot be restarted once stopped).
	n.sec.start(n.life) //nolint:contextcheck // the engine and the reapers run for the node's lifetime, not the call's
	// The assembled surface against the one a previous run persisted: a
	// change raises the ConfigurationVersions (surface_stability.go).
	n.announceSurface(ctx)
	n.compRec.assembled(ctx)
	n.deliverSurfaceChanges() //nolint:contextcheck // the observers get the node's run values: the delivering goroutine may not be the one whose assembly made the change
	if n.agg != nil {
		n.agg.setStarted()
	}
	begun = rec.Now()
	if err := n.startGroupSender(); err != nil {
		rec.Step(diagreport.StepServices, begun, err)
		incomplete = append(incomplete, err)
	}
	n.startHealthProbe()

	// BasicInformation StartUp, then GeneralDiagnostics BootReason, the
	// order matter.js emits them in (main.go:402-419 at b4ea1f96^).
	n.root.BasicInformation.EmitStartUp(ctx)
	n.root.GeneralDiagnostics.EmitBootReason(ctx)
	// The keeper's store is read here, under the start's lock, not when its
	// goroutine first runs: a port set after Start is not its store.
	st := n.st
	_ = n.keepers.Go(func() { // never closed: Go refuses nothing
		n.contain("operational_time", func() {
			keepOperationalTime(n.life, n.cfg.Clock, st, n.root.GeneralDiagnostics, operationalTimes, n.logger)
		})
	})

	n.ensureOTAProviderACL(ctx)
	n.camerasOnline(ctx)
	// Fabrics of a previous run: their CASE identities, then — behind the Wi-Fi
	// join — the subscriptions their controllers held, then their operational
	// records: matter.js re-establishes before entering operational mode
	// (main.go:447-473 at b4ea1f96^). They are read ahead of the join, which may
	// outlast ctx. What the store does not return is read again while the node
	// runs (tryLater).
	begun = rec.Now()
	fabrics, err := n.st.ListFabrics(ctx)
	stored := len(fabrics)
	var loaded []store.FabricRecord
	var failed []error
	if err != nil {
		n.logger.WarnContext(ctx, "fabrics.list_failed", slog.Any("err", err))
		incomplete = append(incomplete, fmt.Errorf("node: list the stored fabrics: %w; the node is not opened for commissioning", err))
		n.oweFabricList()
	} else {
		loaded, failed = n.adoptStoredFabrics(ctx, fabrics)
	}
	n.fabricsStep(rec, begun, fabrics, loaded, failed, err)
	incomplete = append(incomplete, failed...)
	// The committed Wi-Fi network is rejoined before the fabrics'
	// subscriptions and records go out ([Network].WiFi's Driver): chip's
	// link comes back with the device (WiFiNetworkCommissioning.Start). A
	// rejoin that fails is retried for the node's lifetime. Start waits for
	// the first one no longer than ctx; that one goes on as well.
	if wifi := n.root.WiFiNetworkCommissioning; wifi != nil {
		work.pause()
		wifi.Start(ctx, n.life)
		work.resume()
	}

	// The operational resolver is attached before anything that reaches a
	// peer: the former subscriptions, an ICD check-in, a CASE initiator.
	n.attachOperationalResolver() //nolint:contextcheck // the resolver runs for the node's lifetime, not the call's
	// Without the list nobody knows whose subscriptions they are: they wait for
	// it (listFabricsAgain).
	if err == nil {
		n.reestablishFormerSubscriptions(ctx, work)
	}
	if n.root.OTARequestor != nil {
		if err := n.root.OTARequestor.Start(ctx); err != nil {
			n.logger.WarnContext(ctx, "ota.requestor_start", slog.Any("err", err))
		}
	}
	// A fabric removed since its identity loaded is not announced, and
	// one removed while its record went out is withdrawn again.
	for i := range loaded {
		n.announceInstalled(ctx, loaded[i].FabricIndex)
	}
	// The server is ready: without a time the root's TimeSynchronization
	// asks the trusted time source, then the default NTP server
	// (OnPlatformEventFn, TimeSynchronizationCluster.cpp:558-571 at
	// 043d5633), for the node's lifetime.
	if ts := n.root.TimeSynchronization; ts != nil {
		ts.Start(n.life) //nolint:contextcheck // the time client runs for the node's lifetime, not the call's
	}
	begun = rec.Now()
	if err := n.startICD(ctx); err != nil {
		rec.Step(diagreport.StepServices, begun, err)
		incomplete = append(incomplete, err)
	}
	// The Binding servers register their entries once the node is online
	// and its CASE identities are loaded (BindingManager.ts:65-78: the
	// queue flushes on the node's online event).
	n.startBindings()
	// An uncommissioned node opens its own window (main.go:475-485 at b4ea1f96^;
	// matter.js CommissioningServer.ts:275-287 at 2fc8945be, which asks,
	// before enterCommissionableMode, whether the fabric table is empty —
	// not whether its identities loaded). A node with stored fabrics none
	// of which loaded is a broken commissioned node, not a new one: advertising
	// it as commissionable would invite a stranger onto a bridge its owners
	// still administer. A store that cannot list its fabrics fails closed the
	// same way. With Commissioning.WindowOnDemand the host opens it
	// (CommissioningServer.ts:266-273 at 2fc8945be, `enabled: false`).
	switch {
	case err != nil:
	case stored == 0 && n.window.onDemand:
		n.logger.InfoContext(ctx, "commissioning.window_on_demand", slog.String("hint", "the node has no fabric and opens no window until the host calls OpenOwnWindow"))
	case stored == 0:
		if err := n.br.CommissioningWindow().OpenOwnWindow(ctx, 0); err != nil {
			n.logger.WarnContext(ctx, "commissioning.own_window", slog.Any("err", err))
		}
	case len(loaded) == 0:
		n.logger.ErrorContext(ctx, "commissioning.no_fabric_loaded",
			slog.Int("stored_fabrics", stored),
			slog.String("hint", "every stored fabric failed to load its CASE identity; the node is not opened for commissioning"))
		incomplete = append(incomplete, fmt.Errorf("node: none of the %d stored fabrics loaded its CASE identity; the node is not opened for commissioning", stored))
	}
	n.beginLater()
	return incomplete, nil
}

// Stop takes the node offline and releases what New and Start began, in
// the daemon's shutdown order (main.go:421-436 at b4ea1f96^): an armed
// fail-safe expired and rolled back (a fabric an unfinished commissioning
// added goes, and [Observers].OnFabricRemoved runs before Stop returns),
// the OTA requestor, the
// operational time stored once more, BasicInformation ShutDown (when the
// node was started), the PASE providers, the CASE reaper, the session
// table's idle reaper, the subscription engine, the re-announce loop, the health probe, the
// bridge, the advertiser and the store the node opened for StorePath.Path.
// Stop is idempotent
// (matter.js Node.stop, Node.ts:193) and safe without Start. Stop waits
// for the start report's probes when they are still running — the name
// check's wait (up to 1.5 s) ends at once when Stop cancels it, and the
// report is kept with that probe marked as not run. A context
// already done cuts short only Stop's waits, and not before what Stop itself ended
// had half a second to return. Stop returns an error only
// when the bridge did not stop (a bridge Start or Stop the host runs
// itself held it until ctx ended, or a Start of the node's own was still
// running when ctx ended), and then the node is not stopped yet: it keeps
// its store and the next Stop finishes the work; or when something of the run
// had not returned when ctx ended ([ErrStopIncomplete]) — a handler, or the host's
// own code: a queued callback, whose context ends then, an [OTAApplier], a
// participant of the fail-safe's rollback, a [ReverseCommissioner]. Then
// the node is stopped and a value its store had refused is written once more, but a
// store it opened for [StorePath].Path stays open, which the error says, and
// the next Stop waits again and closes it. Start is refused from the first Stop on.
func (n *Node) Stop(ctx context.Context) error {
	if err := n.enterLifecycle(ctx); err != nil {
		return err
	}
	defer n.leaveLifecycle()
	return n.stopLocked(ctx)
}

// enterLifecycle takes the lifecycle slot, waiting for a Start, Stop or
// FactoryReset in progress until ctx ends (Start, Stop and FactoryReset
// all take it here). A free slot is taken whatever ctx's state, so a Stop with
// a context already done still stops an idle node. The shape of
// bridge.Bridge.enterLifecycle.
func (n *Node) enterLifecycle(ctx context.Context) error {
	select {
	case n.lifecycle <- struct{}{}:
		return nil
	default:
	}
	select {
	case n.lifecycle <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("node: waiting for a start, stop or factory reset in progress: %w", ctx.Err())
	}
}

// leaveLifecycle releases the lifecycle slot.
func (n *Node) leaveLifecycle() { <-n.lifecycle }

// stopGrace is how long a Stop whose context has ended, before it or early in it,
// still waits for what it ended itself to return: work that honours its context
// needs no more than to be scheduled. Real time, as rollbackWait: what is waited for
// is code that runs, and a node's clock may stand still.
const stopGrace = 500 * time.Millisecond

// rollbackWait bounds how long the rest of a stop waits for a fail-safe's rollback.
// The credentials' part, the fabric the host hears is gone among it, runs first; the
// host's participants behind it may take their time, and the farewell to the
// controllers does not wait for them.
const rollbackWait = time.Second

// graced is ctx for the waits of a stop: it ends with ctx, but not before
// [stopGrace].
func graced(ctx context.Context) (context.Context, context.CancelFunc) {
	waits, cancel := context.WithCancel(context.WithoutCancel(ctx))
	grace := clock.System{}.NewTimer(stopGrace)
	go func() {
		defer cancel()
		defer grace.Stop()
		select {
		case <-grace.C():
		case <-waits.Done():
			return
		}
		select {
		case <-ctx.Done():
		case <-waits.Done():
		}
	}()
	return waits, cancel
}

// stopLocked is Stop's work; the lifecycle slot is held. It takes the node down
// whatever the host's code does, and waits for that code last ([Node.awaitStop]):
// what still runs when ctx ends leaves the store open and the next Stop to wait for
// it again. When the bridge does not stop (its Stop waited for a bridge Start or
// Stop in progress until ctx ended), the node is not stopped: the advertiser, the
// lifetime context and the store stay, and the next Stop resumes at the bridge.
func (n *Node) stopLocked(ctx context.Context) error {
	if n.stopDone {
		// A store an incomplete stop left open closes now: the host
		// asked again.
		n.closeOwnedDB()
		return nil
	}
	// The stop is work in hand of the node's in-flight group but for the
	// client stack's close, which waits on its peers (see Start).
	work := countWork(n.cfg.Clock, inflight.NodeStop)
	defer work.pause()
	// A node stopped before it started cuts no start report.
	if n.startRec != nil {
		n.stopObserving()
		n.startRec.Abandon()
		n.startRec = nil
	}
	waits, cancel := graced(ctx)
	defer cancel()
	if !n.stopBegun {
		n.stopBegun = true
		n.stopParts(waits, work)
	}
	var brErr error
	if !n.stopped {
		if brErr = n.br.Stop(waits); brErr != nil && !errors.Is(brErr, bridge.ErrStopIncomplete) {
			return fmt.Errorf("node: bridge stop: %w", errors.Join(brErr, ctx.Err()))
		}
		// The bridge's stop closed the window and told nobody. Not before it:
		// until then a basic window reads as one, and an open that runs beside
		// the stop would store its credentials again.
		n.window.basic.Store(nil)
		n.stopped = true
		// The devices are unbound once no controller reaches them.
		if n.agg != nil {
			n.callbacksLeft = n.agg.detachAll(waits)
		}
		n.callbacksLeft = append(n.callbacksLeft, n.callbacks.Stop(waits)...)
		// The queued callbacks run while the node's lifetime lasts, which ends
		// with this wait.
		_ = n.callbacksLeft.Wait(waits)
		_ = n.advertiser.Close()
		n.cancel()
	}
	if err := n.awaitStop(waits); err != nil {
		// The store stays open under what still runs, which may write to it;
		// what it writes until then is stored as long as the process lives.
		n.nonVolatile.writeOwed(ctx)
		return fmt.Errorf("node: %w: %w%s", ErrStopIncomplete, errors.Join(err, brErr, ctx.Err()), n.storeLeftOpen())
	}
	// A nonvolatile change the store refused is written once more.
	n.nonVolatile.stop(ctx)
	n.stopDone = true
	if brErr != nil {
		// The bridge stopped, but a wait of its teardown was cut short: a
		// handler of the run may still write to the store, so a store the
		// node opened stays open until the next Stop, and the error says
		// so instead of closing it under that handler.
		return fmt.Errorf("node: bridge stop: %w%s", brErr, n.storeLeftOpen())
	}
	n.closeOwnedDB()
	return nil
}

// storeLeftOpen is what an incomplete stop's error says about the store the node
// opened; nothing for a host's own.
func (n *Node) storeLeftOpen() string {
	if n.ownedDB == nil || n.keepOwnedDB {
		return ""
	}
	return "; the store stays open until the next Stop"
}

// awaitStop waits until nothing of the run is left that the host's code can hold up,
// or ctx ends, which is the error with each wait it cut: the fail-safe's rollback
// with the host's participants, an OTA applier, the time sources, a reverse
// commissioning, a Check-In pass, the queued callbacks and the node's keepers. Each
// was ended before; each wait can be made again.
func (n *Node) awaitStop(ctx context.Context) error {
	errs := []error{n.rollback.Wait(ctx), n.root.failSafe.Close(ctx)}
	if r := n.root.OTARequestor; r != nil {
		errs = append(errs, r.Stop(ctx))
	}
	if ts := n.root.TimeSynchronization; ts != nil {
		errs = append(errs, ts.Stop(ctx))
	}
	if gd := n.root.GeneralDiagnostics; gd != nil {
		errs = append(errs, gd.Stop(ctx))
	}
	if n.commissionerControl != nil {
		errs = append(errs, n.commissionerControl.Close(ctx))
	}
	if srv := n.root.ICDManagement; srv != nil {
		errs = append(errs, srv.Stop(ctx))
	}
	errs = append(errs, n.callbacksLeft.Wait(ctx))
	if err := n.keepers.Wait(ctx); err != nil {
		errs = append(errs, fmt.Errorf("background work of the node still runs: %w", err))
	}
	return errors.Join(errs...)
}

// stopParts is the part of Stop before the bridge's, run once; work is
// stopLocked's count. It ends what runs and waits for none of the host's code but
// the fail-safe's rollback, for [rollbackWait]: [Node.awaitStop] waits for it.
func (n *Node) stopParts(ctx context.Context, work *countedWork) {
	// No keeper starts and no reopen opens the window from here on
	// (keeperMu); a reopen in progress, which holds it, has its waits
	// ended first (windowLife).
	n.cancelWindow()
	n.keeperMu.Lock()
	n.stopping = true
	n.stopFlag.Store(true)
	n.keeperMu.Unlock()
	n.window.cancelReopen()
	// An armed fail-safe expires now, with the rollback its timeout runs:
	// a fabric an unfinished commissioning added goes, and the host hears
	// OnFabricRemoved before Stop returns, instead of at the next start
	// on this store — or never, when none follows. Mirrors matter.js
	// packages/protocol/src/protocol/DeviceCommissioner.ts:361-374 at
	// 2fc8945be (close closes the fail-safe context), which the node's stop
	// reaches (packages/node/src/behavior/system/network/
	// ServerNetworkRuntime.ts:446, `await env.close(DeviceCommissioner)`),
	// and packages/protocol/src/common/FailsafeContext.ts:198-207 (a close
	// with the fail-safe armed rolls back). No reopen follows: stopping
	// is set. The server is closed first, so no arm — an administrator's
	// over CASE above all — takes the fail-safe again between the expiry
	// and the store's close (facade residual 2a); a Close that ctx ends is
	// Close's error again in stopLocked.
	n.expireForStop(ctx)
	// The rest of the host's work ends here as well: its context is over, and
	// nothing below depends on its return.
	over, cancel := context.WithCancel(ctx)
	cancel()
	if r := n.root.OTARequestor; r != nil {
		_ = r.Stop(over)
	}
	n.unwatchMatterTime()
	if ts := n.root.TimeSynchronization; ts != nil {
		_ = ts.Stop(over)
	}
	if gd := n.root.GeneralDiagnostics; gd != nil {
		_ = gd.Stop(over)
	}
	if n.commissionerControl != nil {
		_ = n.commissionerControl.Close(over)
	}
	if srv := n.root.ICDManagement; srv != nil {
		_ = srv.Stop(over)
	}
	// A nonvolatile change the store refused is written now: a host that gives
	// up on the waits, or is killed in them, does not lose it.
	n.nonVolatile.writeOwed(ctx)
	n.saveDue(ctx)
	if n.started.Load() {
		if err := storeOperationalTime(ctx, n.st, n.root.GeneralDiagnostics); err != nil {
			n.logger.WarnContext(ctx, "gendiag.operational_hours.persist", slog.Any("err", err))
		}
		n.root.BasicInformation.EmitShutDown(ctx)
	}
	// Every live binding is removed before the client stack goes
	// (BindingServer.ts:52, :160-163).
	n.bindings.Close()
	// The client stacks close their sessions before the bridge closes its own:
	// the subscriptions on them end at the shutdown too, their records kept.
	n.sec.subs.BeginShutdown()
	n.closeClientStacks(ctx, work)
	if n.resolverNames != nil {
		_ = n.resolverNames.Close()
	}
	// After the fail-safe's expiry above: an attempt still running ends as
	// shut down, and its report is kept while the store is open.
	n.pairRec.stop() //nolint:contextcheck // a kept report is written under the node's lifetime (keepReport), not a caller's context
	n.reachRec.stop()
	n.compRec.stop()
	n.cmdRec.stop()
	n.otaRec.stop()
	n.sec.casep.StopReaper()
	n.sec.sessions.StopReaper()
	n.sec.subs.Stop()
	n.stopGroupSender()
	if n.bdx != nil {
		n.bdx.Close()
	}
	n.stopHealthProbe()
}

// expireForStop ends the fail-safe for good and, when one is armed, undoes it on a
// goroutine of its own, the host's hooks being part of that; it waits for it, and
// for a rollback that ran already, no longer than [rollbackWait].
func (n *Node) expireForStop(ctx context.Context) {
	ctx, cancel := clock.WithTimeout(ctx, clock.System{}, rollbackWait)
	defer cancel()
	if err := n.root.failSafe.Close(ctx); err == nil && !n.root.failSafe.FailSafeArmed() {
		return
	}
	expiry := context.WithoutCancel(ctx)
	_ = n.rollback.Go(func() { // never closed: Go refuses nothing
		obs.Contain(n.logger, observerPanic, "fail_safe_expiry", func() { n.root.failSafe.ExpireFailSafe(expiry) })
	})
	_ = n.rollback.Wait(ctx)
}

// countedWork is one unit of a node's work in hand on the in-flight group
// its clock carries (internal/inflight), paused around a wait on peers.
type countedWork struct {
	g    *inflight.Group
	name string
	held bool
}

// countWork counts one unit of name on the group clk carries.
func countWork(clk Clock, name string) *countedWork {
	w := &countedWork{g: inflight.Of(clk), name: name}
	w.resume()
	return w
}

// pause stops counting the unit; a no-op when it is not counted.
func (w *countedWork) pause() {
	if w.held {
		w.held = false
		w.g.Leave(w.name)
	}
}

// resume counts the unit again; a no-op when it is counted.
func (w *countedWork) resume() {
	if !w.held {
		w.held = true
		w.g.Enter(w.name)
	}
}

// newCallbackQueue is the node's own `…Async` callback queue; a callback
// counts as work of the in-flight group clk carries until it returned
// (internal/inflight DeviceCallbacks). Its warnings (a dropped callback,
// the end of an overflow) go to the host's logger.
func newCallbackQueue(clk Clock, log *slog.Logger) *serialqueue.Queue {
	q := serialqueue.New()
	q.SetLogger(log)
	g := inflight.Of(clk)
	q.CountIn(func() *inflight.Group { return g })
	return q
}

// Run starts the node, waits for ctx to end and stops it — matter.js
// Node.run (Node.ts:183-186). A Start that fails is followed by Stop, so
// Run releases what New opened either way. Either Stop is bounded by 5 s;
// one that does not finish in time leaves the node as [Node.Stop]
// describes, and Run returns its error.
func (n *Node) Run(ctx context.Context) error {
	if err := n.Start(ctx); err != nil {
		if !errors.Is(err, ErrStartIncomplete) {
			return errors.Join(err, n.boundedStop(ctx))
		}
		// The node runs degraded; the host of Run sees it in the log.
		n.logger.WarnContext(ctx, "node.start_incomplete", slog.Any("err", err))
	}
	<-ctx.Done()
	return n.boundedStop(ctx)
}

// boundedStop is Run's Stop: detached from ctx, bounded by stopTimeout.
func (n *Node) boundedStop(ctx context.Context) error {
	stopCtx, cancel := clock.WithTimeout(context.WithoutCancel(ctx), n.cfg.Clock, stopTimeout)
	defer cancel()
	return n.Stop(stopCtx)
}

// Bridge returns the bridge, for a host that needs a port the facade does
// not cover (ADR 0018 decision 5). The ports the facade wires are fixed
// from [Node.Start] on: an Attach… of a required port answers
// bridge.ErrRequiredPortFixed, and the root's GeneralCommissioning keeps
// the bridge's CommissioningSessions port for its lifetime.
func (n *Node) Bridge() *Bridge { return n.br }

// LocalAddr returns the bound `host:port` of the node's operational UDP
// listener — empty before [Node.Start] and after [Node.Stop]
// (bridge.Bridge.LocalAddr). It is what the health probe checks.
func (n *Node) LocalAddr() string { return n.br.LocalAddr() }

// Root returns the root endpoint's servers, for a host to read them and
// register its own callbacks beside the facade's (ADR 0018 decision 5):
// each On… adds to the facade's registration, runs after it and cannot
// remove it. The fail-safe is not among what a host can replace or
// drive: its rollback is the node's role, given to GeneralCommissioning at
// construction (mattercore.FailSafeContext); its operations — the arms,
// the expiries, the watcher's close and OperationalCredentials' start,
// commit and rollback of the pending state — are its control
// (mattercore.FailSafeControl), which the node keeps; the bridge's
// CommissioningSessions port and AdministratorCommissioning's window
// controller are attached once, and the commissioning window's link to
// the fail-safe is its construction's. No server of the root offers a
// setter that replaces a fail-safe hook the facade wired.
func (n *Node) Root() *RootClusters { return n.root }

// Aggregator returns the Aggregator endpoint's bridged-device set — nil
// when the host assembles its own topology ([Config].Snapshotter).
func (n *Node) Aggregator() *Aggregator { return n.agg }

// Sessions returns the secure-session manager, for a host's diagnostics
// (operational.Manager.Sessions, Occupancy): which peers hold a PASE or
// CASE session, on which fabric, and when each was last active. The
// facade owns its lifecycle; a host reads it and leaves closing to the
// node.
func (n *Node) Sessions() *SessionManager { return n.sec.sessions }

// Subscriptions returns the subscription manager, for a host's
// diagnostics: Snapshot lists every active subscription with its paths
// and intervals as copies ([SubscriptionInfo]), CountBySession and Active
// count them. The facade owns its lifecycle; a host reads it and leaves
// closing to the node.
func (n *Node) Subscriptions() *SubscriptionManager { return n.sec.subs }

// RemoveFabric removes a fabric without a commissioner — a host's revoke
// or factory reset — exactly as the RemoveFabric command does: the
// fabric's rows go, and the same fan-out runs (the Leave event, the OTA
// providers, the CASE identity and the operational record, the sessions
// and subscriptions, the group state, the node's own window once the last
// fabric is gone) followed by the host's OnFabricRemoved observer. matter.js
// reaches it the same way from the host, Fabric.leave() (Fabric.ts:456-466),
// the call the command itself makes (OperationalCredentialsServer.ts:426).
// An unknown index is [ErrFabricNotFound].
//
// It is a host call: ctx is entered (internal/hostcall.Enter), so a ctx
// the host got from a request's observer neither cancels the removal
// nor gives it a share in that request — its invoking session is not
// spared, the session close does not wait for its response, and its
// session turn is not released. The RemoveFabric command takes the
// command's own path.
func (n *Node) RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	return n.root.OperationalCredentials.RemoveFabric(hostcall.Enter(ctx), fabricIndex)
}

// SetCommissioningBlocked refuses every new commissioning while err is
// non-nil — the node's own window (at Start and after the last fabric is
// removed), [Node.OpenBasicWindow], the host's opener and both
// AdministratorCommissioning commands of a paired controller, which
// answer FAILURE — and ends a commissioning under way, as
// RevokeCommissioning does: the PASE sessions close, the fail-safe armed
// over PASE expires and an open window is revoked, whether or not a window
// is still open; controllers already paired keep working. nil lifts the block and, on a node without a
// fabric, reopens its own window at once (not with
// [Commissioning].WindowOnDemand, which leaves that to the host). A host that cannot serve the
// attestation chain it was configured with calls it before [Node.Start].
// See [bridge.CommissioningWindow.SetBlocked]; matter.js has no
// counterpart (BD-Matter-CommissioningBlocked).
func (n *Node) SetCommissioningBlocked(ctx context.Context, err error) {
	n.br.CommissioningWindow().SetBlocked(ctx, err)
	if err != nil {
		return
	}
	// Lock-free: a host may call this from a callback that runs inside
	// Start or Stop, which hold the lifecycle slot (a Snapshotter, say).
	if n.started.Load() && n.window != nil && n.st != nil {
		n.window.reopenIfDecommissioned(ctx, n.st, false)
	}
}

// FabricInfos returns the installed fabrics in the store's order (by
// fabric index): index, fabric and node id, root public key, compressed
// fabric id, vendor and label.
func (n *Node) FabricInfos(ctx context.Context) ([]FabricInfo, error) {
	recs, err := n.st.ListFabrics(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]FabricInfo, 0, len(recs))
	for i := range recs {
		out = append(out, fabricInfoOf(recs[i]))
	}
	return out, nil
}

// UniqueID returns the BasicInformation UniqueID the node serves: the
// host's [BasicInformation].UniqueID, else the value the node pinned in
// its store at the first boot (or, with [Config].RotateUniqueIDs, this
// boot's value).
func (n *Node) UniqueID() string { return n.cfg.BasicInformation.UniqueID }

// advertisedInterfaces are the interfaces the node's own advertiser is
// restricted to, GeneralDiagnostics' operational interfaces; nil, every
// interface, for a host's advertiser, which restricts nothing the node
// knows of.
func (n *Node) advertisedInterfaces() []string {
	if m, ok := responderOf(n.cfg.Network.MDNS); n.ownsAdvertiser && ok {
		return m.Interfaces
	}
	return nil
}

// BootReason returns the GeneralDiagnostics BootReason the node was built
// with — the value [Node.Start]'s EmitBootReason reports: [Config].BootReason,
// or SoftwareUpdateCompleted for a start into the update the node's OTA
// requestor recorded. A host passes it to a lighting OnOff server it builds
// (onoff.Config.BootReason), which skips StartUpOnOff after a software
// update (OnOffServer.ts:33-39, :325-330 at 2fc8945be).
func (n *Node) BootReason() gendiagdef.BootReasonEnum { return n.bootReason }

// Store returns the credential store the node runs on.
func (n *Node) Store() StorePort { return n.st }

// EndpointState is the endpoint-level state (scene tables, bridged
// NodeLabels) the facade's assembler uses: [Config].EndpointState when
// set, else the facade's own over [Node.Store] — what a host with its own
// assembler ([Config].Snapshotter) hands that assembler as
// endpoint.Config.Persistence (issue #117).
func (n *Node) EndpointState() EndpointState { return n.endpoints }

// Groups returns the group state the node runs on — [Config].Groups, or
// the manager the facade built. A host that assembles its own topology
// binds it into its assembler (endpoint.Config.Groups), so the endpoints'
// Groups servers, the bridge's group-message routing and the root's
// GroupKeyManagement share one state.
func (n *Node) Groups() *Groups { return n.groups }

// wireEventsUTC stamps the events' EpochTimestamp with the node's UTC,
// the root TimeSynchronization's, when it is mounted (issue 445).
func (n *Node) wireEventsUTC() {
	if ts := n.root.TimeSynchronization; ts != nil {
		n.br.EventLog().SetUTCClock(ts.UTC)
	}
}

// ringLogs serves DiagnosticLogs RetrieveLogsRequest from the diagnostic
// event ring, one line per event (the daemon's ringLogs,
// wiring.go:1045-1074 at b4ea1f96^); CrashLogs answers NoLogs.
//
// The request is Operate on any fabric, and the ring is the node's: it
// records every fabric's and every PASE peer's sessions and pairing
// attempts. A line therefore carries the event's time, kind and message
// and the details in [ringLogsDetail], none of which names a peer; the
// peer address and the session id ([ringLogsOwnDetail]) only on a session
// event the bridge attributed to the accessing fabric (its detail
// "fabric_index", bridge sessionEventDetail). Another fabric's event, an
// event with no fabric (a PASE commissioner's) and a request with no
// accessing fabric or fabric 0 get neither; they stay in the host's trace
// ([Node.DiagnosticEvents]) and the logs. An event of a removed fabric
// carries no "fabric_index" ([diagevent.Ring.ForgetFabric]), so it is no
// fabric's own — not the next holder's of the index either.
type ringLogs struct{ ring *diagevent.Ring }

// ringLogsDetail is the event details a retrieved log carries: the
// node-scoped ones. A detail key not listed here is left out, so a new
// one recorded later reaches no controller until it is judged
// node-scoped.
var ringLogsDetail = map[string]bool{
	// The PASE lockout (bridge/securechannel.go, pairing locked).
	"max_errors":       true,
	"lockout_duration": true,
}

// ringLogsOwnDetail is the event details a retrieved log carries only
// for an event of the accessing fabric's own session.
var ringLogsOwnDetail = map[string]bool{
	diagevent.DetailPeer:      true,
	diagevent.DetailSessionID: true,
}

// Logs implements [mattercore.LogProvider].
func (r ringLogs) Logs(ctx context.Context, intent diaglogsdef.IntentEnum) ([]byte, error) {
	if intent == diaglogsdef.IntentCrashLogs {
		return nil, nil
	}
	accessing := ""
	if idx, _ := contract.SubjectOf(ctx).AccessingFabric(); idx != 0 {
		accessing = strconv.Itoa(int(idx))
	}
	var b strings.Builder
	for _, e := range r.ring.Snapshot() {
		fmt.Fprintf(&b, "%s %s %s", e.At.UTC().Format(time.RFC3339), e.Kind, e.Message)
		own := accessing != "" && e.Detail[diagevent.DetailFabricIndex] == accessing
		for _, k := range slices.Sorted(maps.Keys(e.Detail)) {
			if !ringLogsDetail[k] && (!own || !ringLogsOwnDetail[k]) {
				continue
			}
			fmt.Fprintf(&b, " %s=%s", k, e.Detail[k])
		}
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		b.WriteString("no diagnostic events recorded\n")
	}
	return []byte(b.String()), nil
}

// checkDataModelTest holds the DataModelTest feature against the node's
// MaxPathsPerInvoke (GeneralDiagnosticsServer.ts #assertDataModelTest,
// :186-204 at 2fc8945be).
func (n *Node) checkDataModelTest() error {
	maxPaths := n.cfg.Limits.MaxPathsPerInvoke
	if maxPaths == 0 {
		maxPaths = im.DefaultMaxPathsPerInvoke
	}
	if err := n.root.GeneralDiagnostics.CheckDataModelTest(maxPaths, n.logger); err != nil {
		return fmt.Errorf("node: %w", err)
	}
	return nil
}
