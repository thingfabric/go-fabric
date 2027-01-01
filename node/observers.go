// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	obs "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/store"
)

// Observers are the host's callbacks on the node's fabric and
// commissioning events (issue #58). Each is optional, and each is chained
// after the facade's own handler for the same event: the facade's wiring
// runs first and unchanged, the observer runs once it has returned, and
// an observer's panic is logged, never returned to the handler — the
// event has already happened, so an observer returns nothing.
//
// The name follows matter.js, whose node events are Observables that
// observers attach to (packages/protocol/src/fabric/
// FabricManager.ts:61-68 `#events`); a failing observer is logged and the
// remaining observers still run (FabricManager.ts:434-440 `unhandled` at
// 2fc8945be, for the deletion of a fabric).
//
// They follow the node's one callback rule (ADR 0025 principle 8):
// [Config].Observers and [Node.Observe] run on the goroutine of the event
// — for the fabric events, inside the command that caused it and before
// its response is sent; for OnSurfaceChanged, after the assembly's locks
// are released, possibly on another goroutine's delivery (see its doc) —
// so an observer that may block registers with [Node.ObserveAsync], which
// queues it on the node's callback goroutine. An OnAttributeChanged or OnEvent hook
// that takes longer than half a second is left behind: its later calls wait for it,
// at most 1024 of them, and nothing else does.
//
// Every hook takes a context first (issue #811). A hook for a change a
// request made — a controller's AddNOC, RemoveFabric, write, command or
// subscription — gets that request's context without its cancellation
// (context.WithoutCancel): the hook may read the request's values (the
// accessing subject among them), and nothing it does ends the request's
// work. A hook for an event no request made — a session the node
// re-established, a fail-safe expiry, an assembly change, an owed fabric
// event delivered at Start — gets the node's run values:
// [Config].HandlerContext's result without its cancellation. A hook
// registered with [Node.ObserveAsync] gets the context captured when the
// event happened, entered (internal/hostcall.Enter): the host's values
// stay, the module's request values do not.
type Observers struct {
	// OnFabricAdded runs after an AddNOC installed a fabric and the
	// facade rebuilt the fabric's CASE identity and announced its
	// operational record. Mirrors matter.js FabricManager `events.added`
	// (FabricManager.ts:245 at 2fc8945be).
	OnFabricAdded func(ctx context.Context, info FabricInfo)
	// OnFabricRemoved runs after RemoveFabric (or the fail-safe rollback
	// of an AddNOC) deleted a fabric and the facade's cleanup ran — for a
	// fabric stored when the node started or reported by OnFabricAdded,
	// not for the row of an AddNOC that failed: the
	// fabric, its ACL and its keys are gone from the store, its CASE
	// identity and operational record are withdrawn, its sessions are
	// told and closed (the invoking one after the response). When it was
	// the last fabric the node's own window reopens afterwards, once the
	// node is idle — no fail-safe armed and no session left (matter.js
	// #resetWhenIdle); OnWindowTransition reports that. Mirrors
	// matter.js FabricManager `events.deleted` (FabricManager.ts:301 at
	// 2fc8945be).
	// The removal a fail-safe rollback owes is kept in the store until it
	// ran (store.OwedFabricEvent), so it reaches the host at least once:
	// after a crash between the rollback and this hook — or in the
	// moment after the hook — the next Start runs it, and a host may hear
	// the same removal twice. A hook registered with [Node.ObserveAsync]
	// counts as run once its queued call ran: the event is acknowledged
	// behind it on the callback queue, which never drops the hook's call
	// or the acknowledgement; an event delivered to a queue that no longer
	// runs stays owed for the next Start. One residual: a store upgraded
	// from a release before schema v8 that went down inside a fail-safe
	// window owes the removal of that window's AddNOC in memory only — it
	// reaches the host only if the first process on the upgraded store
	// starts.
	OnFabricRemoved func(ctx context.Context, info FabricInfo)
	// OnFabricUpdated runs after an UpdateNOC (or the fail-safe rollback
	// of one) changed a fabric's operational identity and the facade
	// moved the CASE identity and the operational record and closed the
	// fabric's other sessions, and after an UpdateFabricLabel or a
	// SetVIDVerificationStatement changed a fabric under the same
	// identity (nothing for the facade to move). Mirrors matter.js
	// FabricManager `events.replaced` (FabricManager.ts:265-278, :430),
	// which a fabric's persist emits too, and CommissioningServer's
	// fabricsChanged(index, "updated") (CommissioningServer.ts:118-141 at
	// 2fc8945be).
	// The revert a fail-safe rollback of an UpdateNOC owes is delivered at
	// least once, as OnFabricRemoved's removal is: a host may hear it
	// twice after a crash.
	OnFabricUpdated func(ctx context.Context, info FabricInfo)
	// OnCommissioningComplete runs after a successful
	// CommissioningComplete and the facade's own handling of it (pending
	// OperationalCredentials state cleared, the OTA requestor's query
	// scheduled), with the fabric the commissioning completed for. It
	// fires on every CommissioningComplete, whereas matter.js's
	// `commissioned` event fires when the fabric count crosses zero
	// (CommissioningServer.ts:143-157 #syncCommissioned).
	OnCommissioningComplete func(ctx context.Context, fabricIndex datatype.FabricIndex)
	// OnWindowTransition runs on every commissioning-window transition
	// (open, close, an administrator's AdminFabricIndex cleared), after
	// the facade switched the PASE acceptor and published or withdrew
	// the commissionable record.
	OnWindowTransition func(ctx context.Context, window WindowSnapshot)
	// OnSurfaceChanged runs after an assembly changed an endpoint's served
	// surface against the one persisted for its key — once the node has
	// raised the ConfigurationVersions, bumped the DataVersions, stored
	// the new surface and recorded the change ([Node.Surface] lists it
	// under Changed) — once per changed endpoint, with the change. The
	// announcement is this module's (by_design
	// BD-Matter-SurfaceChange-ConfigurationVersion); matter.js leaves the
	// raise to the application and has no event for a surface change, so
	// a host that mirrors one to its own pages (a stream event) observes
	// it here.
	//
	// It runs after the assembly's locks are released, with no node lock
	// held, so it may call back into the [Aggregator] (Add, Replace,
	// Remove, Batch). Changes are delivered one at a time in the order
	// they were announced, by one goroutine at a time: a change announced
	// while another goroutine delivers — an observer's own call back into
	// the Aggregator among them — is delivered by that goroutine once the
	// observer it is in returned. Such a change's observers may therefore
	// run after the call that caused it returned; with no delivery
	// running, they run before it returns.
	OnSurfaceChanged func(ctx context.Context, change SurfaceChange)
	// OnSessionOpened runs after a CASE session was established — by a
	// controller (the node as responder) or by the node re-establishing a
	// controller's subscription — with the session as [Node.SessionDiagnostics]
	// lists it. A PASE session is not reported. Mirrors matter.js
	// SessionsBehavior's `opened` event (packages/node/src/behavior/system/
	// sessions/SessionsBehavior.ts:58-65, declared at :130, at 2fc8945be).
	OnSessionOpened func(ctx context.Context, session SessionInfo)
	// OnSessionClosed runs after a session OnSessionOpened reported closed,
	// with its last state and no subscription: what it had ended with it,
	// which OnSubscriptionsChanged does not report. Mirrors SessionsBehavior's `closed` event
	// (SessionsBehavior.ts:67-74, :131 at 2fc8945be).
	//
	// Given in [Config] or through [Node.Observe], the hook runs on the
	// goroutine of the event; for a session replaced under its id by a new one, that is inside the session table's
	// establishment order ([thingfabric.dev/go-fabric/secure/operational.Manager.OnSessionSuperseded]):
	// it must not block on, or take a lock held across, anything that
	// establishes a CASE session on this node. [Node.ObserveAsync] has no such rule.
	OnSessionClosed func(ctx context.Context, session SessionInfo)
	// OnSubscriptionsChanged runs after a subscription was added to or
	// closed on a session OnSessionOpened reported, with the session and
	// its new Subscriptions count, except when the session itself closes
	// (OnSessionClosed). Mirrors SessionsBehavior's
	// `subscriptionsChanged` event (SessionsBehavior.ts:76-95, :132 at 2fc8945be).
	//
	// Given in [Config] or through [Node.Observe], the hook runs on the
	// goroutine of the event; for a subscription moved by a supersession (a newer session of the
	// same subject), that is inside the session table's
	// establishment order ([thingfabric.dev/go-fabric/secure/operational.Manager.OnSessionSuperseded]):
	// it must not block on, or take a lock held across, anything that
	// establishes a CASE session on this node. [Node.ObserveAsync] has no such rule.
	OnSubscriptionsChanged func(ctx context.Context, session SessionInfo)
	// OnAttributeChanged runs after a cluster server on any endpoint —
	// the root, the Aggregator, a bridged device or a part — reported an
	// attribute change and the subscriptions marked it for their next
	// report: a controller's write (contract.OriginControllerWrite), a
	// command's effect, a host's set. It says what moved, not the value:
	// Change.Values is always empty here, and Device.OnChanged and the typed
	// OnChanged of a device's server give the values of a change. It hears the servers that notify their own changes
	// (contract.AttributeChangeNotifier, every generated server among
	// them); a host port that only signals contract.ChangeNotifier is the
	// host's own and is not repeated here. matter.js has the same
	// node-wide path beside its per-behavior `$Changed` events:
	// ChangeNotificationService.change reports each state update with the
	// endpoint, the behavior, the data version and the property names, no
	// values (packages/node/src/node/integration/ChangeNotificationService.ts:79-94
	// at 2fc8945be). This hook is its counterpart, for a host that shows
	// every change.
	OnAttributeChanged func(ctx context.Context, change AttributeChange)
	// OnEvent runs after a cluster server on any endpoint emitted an
	// event and the node's event log recorded it ([Node.Events] holds it)
	// and the subscriptions were told, with the record: its number,
	// priority, path, time and payload. It runs on the emitter's
	// goroutine. matter.js emits each event on its endpoint's behavior and
	// broadcasts the occurrence node-wide through the
	// ChangeNotificationService (packages/node/src/behavior/Events.ts:221,
	// packages/node/src/node/integration/ChangeNotificationService.ts:97-113
	// at 2fc8945be) — this hook is that broadcast for a host.
	OnEvent func(ctx context.Context, event Event)
}

// AttributeChange is one change [Observers].OnAttributeChanged reports:
// the endpoint and cluster, and the change's attribute ids and origin
// (contract.Change, its Values empty).
type AttributeChange struct {
	Endpoint datatype.EndpointNumber
	Cluster  datatype.ClusterID
	Change   contract.Change
}

// FabricInfo names one fabric, as OperationalCredentials' AddNOC hook
// carries it (cluster/core OpcredsConfig.OnFabricInstalled: fabric index,
// fabric id, node id, root public key) plus the compressed fabric id the
// operational record is named by, and the vendor and label the fabric's
// administrator set — the fields of the store's record a host shows
// ([Node.FabricInfos]).
type FabricInfo struct {
	FabricIndex        datatype.FabricIndex
	FabricID           datatype.FabricID
	NodeID             datatype.NodeID
	RootPublicKey      []byte
	CompressedFabricID [8]byte
	// VendorID is the AdminVendorID AddNOC carried for the fabric.
	VendorID datatype.VendorID
	// Label is the fabric's label (UpdateFabricLabel); empty until an
	// administrator sets one.
	Label string
}

// fabricInfoOf is the FabricInfo of one stored fabric.
func fabricInfoOf(rec store.FabricRecord) FabricInfo {
	return FabricInfo{
		FabricIndex:        rec.FabricIndex,
		FabricID:           rec.FabricID,
		NodeID:             rec.NodeID,
		RootPublicKey:      append([]byte(nil), rec.RootPublicKey...),
		CompressedFabricID: rec.CompressedID,
		VendorID:           rec.VendorID,
		Label:              rec.Label,
	}
}

// WindowSnapshot is the commissioning window as the node serves it: what
// OnWindowTransition receives after a transition and [Node.Window] returns
// at any time. matter.js keeps the same state in DeviceCommissioner's
// window — its status, byAdministrator and its timer
// (packages/protocol/src/protocol/DeviceCommissioner.ts:378-384,
// :269-301 #openWindow at 2fc8945be) — and the advertised discriminator
// (`discriminator ?? commissioningConfig.discriminator`, :285).
type WindowSnapshot struct {
	// Open reports whether a window is open, whoever opened it.
	Open bool
	// Own reports whether it is the node's own window — the one an
	// uncommissioned node opens, [Node.OpenBasicWindow]'s, or one the
	// host opened through CommissioningWindow().OpenOwnWindow — rather
	// than an administrator's.
	Own bool
	// Administrator is the AdministratorCommissioning view of the
	// window: WindowStatus, AdminFabricIndex, AdminVendorId. The node's
	// own window reads WindowNotOpen there, as matter.js keeps those
	// attributes for administrator windows only.
	Administrator WindowStatus
	// CommissioningMode is the CM value of the commissionable record the
	// node publishes after the transition: 0 none, 1 a basic window, 2
	// an enhanced window with an administrator's verifier, 3 a joint
	// commissioning window (an enhanced one a Joint Fabric administrator
	// opened).
	CommissioningMode uint8
	// Discriminator is the published record's discriminator; 0 when
	// CommissioningMode is 0.
	Discriminator uint16
	// Kind is which window is open; [WindowNone] while none is.
	Kind WindowKind
	// OpenedAt is when the window opened (or the node restarted its own
	// window), and Deadline when its timer closes it, both on the node's
	// clock ([Node.Clock]); zero while no window is open.
	OpenedAt, Deadline time.Time
	// Timeout is the duration the window was opened for; 0 while no
	// window is open.
	Timeout time.Duration
	// Generation names the window this snapshot describes: it moves on
	// every open — an administrator's window, the node's own, a restart
	// of the node's own, the reopen after a basic window — and on nothing
	// else, so two windows opened at the same instant (OpenedAt equal)
	// still differ here. While no window is open it names the last one;
	// it is 0 only before the first. It is the bridge's identity of the
	// window, read under the same lock as Open, Own, Administrator and
	// the timing, as matter.js makes a new CommissioningWindow object on
	// each open (packages/protocol/src/protocol/DeviceCommissioner.ts
	// :274-299 at 2fc8945be).
	Generation uint64
}

// WindowKind names the open commissioning window by who opened it with
// which credentials.
type WindowKind uint8

const (
	// WindowNone is no window: none is open.
	WindowNone WindowKind = iota
	// WindowOwn is the node's own window with the configured credentials
	// ([Config].Commissioning): the one an uncommissioned node opens, or
	// one the host opened through CommissioningWindow().OpenOwnWindow —
	// matter.js's window with byAdministrator false
	// (DeviceCommissioner.ts:269-301 at 2fc8945be).
	WindowOwn
	// WindowBasic is the node's own window [Node.OpenBasicWindow] opened
	// with the host's credentials (a host extension; see there).
	WindowBasic
	// WindowEnhanced is an administrator's OpenCommissioningWindow with
	// its PAKE verifier — matter.js's EnhancedWindowOpen with
	// byAdministrator true.
	WindowEnhanced
	// WindowAdministratorBasic is an administrator's
	// OpenBasicCommissioningWindow (the Basic feature): the window the
	// AdministratorCommissioning cluster reports as BasicWindowOpen, opened
	// over the node's own setup passcode, which is the one a commissioner
	// enters (issue 539).
	WindowAdministratorBasic
)

// String names the kind.
func (k WindowKind) String() string {
	switch k {
	case WindowNone:
		return "none"
	case WindowOwn:
		return "own"
	case WindowBasic:
		return "basic"
	case WindowEnhanced:
		return "enhanced"
	case WindowAdministratorBasic:
		return "administrator-basic"
	default:
		return fmt.Sprintf("WindowKind(%d)", uint8(k))
	}
}

// Window returns the commissioning window as the node serves it now —
// the value OnWindowTransition receives, readable at any time.
func (n *Node) Window() WindowSnapshot {
	win := n.br.CommissioningWindow()
	if n.window == nil || win == nil {
		return WindowSnapshot{}
	}
	return n.window.snapshot(win)
}

// observerSet holds the observers [Node.Observe] registered, in
// registration order.
type observerSet struct {
	mu   sync.Mutex
	list []*Observers
}

// observerList is every observer of the node: [Config].Observers first,
// then the registered ones in registration order. A copy: an observer
// registered or unsubscribed while an event is dispatched takes effect
// from the next event.
func (n *Node) observerList() []Observers {
	n.observers.mu.Lock()
	defer n.observers.mu.Unlock()
	out := make([]Observers, 0, 1+len(n.observers.list))
	out = append(out, n.cfg.Observers)
	for _, o := range n.observers.list {
		out = append(out, *o)
	}
	return out
}

// attributeChanged runs every observer's OnAttributeChanged for one
// change the bridge heard (bridge.Bridge.SetOnAttributeChange), on the
// change's goroutine.
// ctx is the change's, without its cancellation: the bridge's notify
// seam stripped it.
func (n *Node) attributeChanged(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, change contract.Change) {
	ac := AttributeChange{Endpoint: endpoint, Cluster: cluster, Change: change}
	for _, o := range n.observerList() {
		if fn := o.OnAttributeChanged; fn != nil {
			observe(n.logger, "attribute_changed", func() { fn(ctx, ac) })
		}
	}
}

// eventEmitted runs every observer's OnEvent for one event the bridge
// recorded (bridge.Bridge.SetOnEvent), on the emitter's goroutine, under
// the emitter's ctx, which the bridge stripped of its cancellation.
func (n *Node) eventEmitted(ctx context.Context, rec im.EventRecord) {
	e := n.eventOf(rec)
	for _, o := range n.observerList() {
		if fn := o.OnEvent; fn != nil {
			observe(n.logger, "event", func() { fn(ctx, e) })
		}
	}
}

// Observe registers o's hooks on a running (or not yet started) node:
// each hook o sets runs after [Config].Observers' hook for the same event
// and after the hooks registered before it, under the same rules — on
// the event's goroutine, after the facade's own handling, an error or a
// panic logged and never returned. The returned unsubscribe removes them;
// it is idempotent, and an event already being dispatched may still reach
// them. A host that mounts a handler after [Node.Start] (a web UI) learns
// of commissionings and fabric changes this way.
//
// matter.js's node events are Observables a handler attaches to and
// detaches from at any time (packages/general/src/util/Observable.ts:55
// `on`, :70 `off` at 2fc8945be — the FabricManager events of
// packages/protocol/src/fabric/FabricManager.ts:61-68 among them);
// Config.Observers is the attach at construction, Observe the attach later.
func (n *Node) Observe(o Observers) (unsubscribe func()) {
	o, done := n.paced(o)
	stop := n.register(o)
	return func() {
		stop()
		done()
	}
}

// observerPatience is how long a change or an event waits for one observer. What is
// told there stands inside the telling of a server's change, so it gives up before
// that does (internal/changetx's listenerPatience) and leaves the wire alone.
const observerPatience = 500 * time.Millisecond

// paced is o with the hooks the wire's reports stand beside on lanes of their own: a
// hook that does not return holds up its own later calls alone. done ends the lanes.
func (n *Node) paced(o Observers) (_ Observers, done func()) {
	changed, endChanged := pacedHook(n, "attribute_changed", o.OnAttributeChanged)
	event, endEvent := pacedHook(n, "event", o.OnEvent)
	o.OnAttributeChanged, o.OnEvent = changed, event
	return o, func() {
		endChanged()
		endEvent()
	}
}

func pacedHook[T any](n *Node, event string, fn func(context.Context, T)) (paced func(context.Context, T), done func()) {
	if fn == nil {
		return nil, func() {}
	}
	type call struct {
		ctx context.Context //nolint:containedctx // the event's, until it is told
		v   T
	}
	lane := &outbox.Lane[call]{
		Listener: func(c call) { observe(n.logger, event, func() { fn(c.ctx, c.v) }) },
		Patience: observerPatience, Event: event,
		Log: func(_ call, f func(*slog.Logger)) { f(n.logger) },
	}
	return func(ctx context.Context, v T) { lane.Tell(call{ctx, v}) }, lane.Close
}

// register adds o as it is.
func (n *Node) register(o Observers) (unsubscribe func()) {
	entry := &o
	n.observers.mu.Lock()
	n.observers.list = append(n.observers.list, entry)
	n.observers.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			n.observers.mu.Lock()
			n.observers.list = slices.DeleteFunc(n.observers.list, func(e *Observers) bool { return e == entry })
			n.observers.mu.Unlock()
		})
	}
}

// observe runs one observer after the facade's handler, a panic logged
// under event.
func observe(logger *slog.Logger, event string, fn func()) {
	obs.Contain(logger, observerPanic, event, fn)
}

// ObserveAsync is [Node.Observe] with every hook of o queued on the node's
// callback goroutine: the event's value is taken when it happens, and the
// hook runs later, one call after the other and in event order, while the
// node runs (between [Node.Start] and [Node.Stop]; Stop waits for every
// queued call until its context ends, and the calls' contexts end then). An
// event while the node does not run is not delivered. A hook must not stop the node. The one callback rule of the
// facade (ADR 0025 principle 8), as [Node.OnDiagnosticEventAsync].
func (n *Node) ObserveAsync(o Observers) (unsubscribe func()) {
	return n.register(o.queuedOn(n))
}

// queuedOn returns o with each hook queued on n's callback goroutine.
func (o Observers) queuedOn(n *Node) Observers {
	o.OnFabricAdded = queuedHook(n, "fabric_added", o.OnFabricAdded)
	o.OnFabricRemoved = queuedHook(n, eventFabricRemoved, o.OnFabricRemoved)
	o.OnFabricUpdated = queuedHook(n, eventFabricUpdated, o.OnFabricUpdated)
	o.OnCommissioningComplete = queuedHook(n, "commissioning_complete", o.OnCommissioningComplete)
	o.OnWindowTransition = queuedHook(n, "window_transition", o.OnWindowTransition)
	o.OnSurfaceChanged = queuedHook(n, "surface_changed", o.OnSurfaceChanged)
	o.OnSessionOpened = queuedHook(n, "session_opened", o.OnSessionOpened)
	o.OnSessionClosed = queuedHook(n, "session_closed", o.OnSessionClosed)
	o.OnSubscriptionsChanged = queuedHook(n, "subscriptions_changed", o.OnSubscriptionsChanged)
	o.OnAttributeChanged = queuedHook(n, "attribute_changed", o.OnAttributeChanged)
	o.OnEvent = queuedHook(n, "event", o.OnEvent)
	return o
}

// The events of the fabric hooks an owed fabric event runs (queued).
const (
	eventFabricRemoved = "fabric_removed"
	eventFabricUpdated = "fabric_updated"
)

// queuedHook wraps one hook to run on n's callback goroutine; nil stays
// nil. The queued call gets the event's ctx entered
// (internal/hostcall.Enter): the queue owns the delivery, the ended
// request's module values are not kept alive by it.
func queuedHook[T any](n *Node, event string, fn func(context.Context, T)) func(context.Context, T) {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, v T) {
		ctx = hostcall.Enter(ctx)
		n.queued(ctx, event, func(ctx context.Context) { fn(ctx, v) })
	}
}

// fabricInfo reads a fabric's identity from the store; ok is false when
// the fabric is not (or no longer) there.
func (n *Node) fabricInfo(ctx context.Context, fabricIndex datatype.FabricIndex) (FabricInfo, bool) {
	rec, err := n.st.GetFabric(ctx, fabricIndex)
	if err != nil {
		return FabricInfo{FabricIndex: fabricIndex}, false
	}
	info := fabricInfoOf(rec)
	info.FabricIndex = fabricIndex
	return info, true
}

// handlerBase is the node's handler base ([Config].HandlerContext):
// context.Background(), or what hook derives from it with its
// cancellation and deadline stripped (context.WithoutCancel). New calls
// it once. A hook that returns nil is [ErrInvalidConfig], as the
// controller's is its configuration error.
func handlerBase(hook func(context.Context) context.Context) (context.Context, error) {
	base := context.Background()
	if hook == nil {
		return base, nil
	}
	derived := hook(base)
	if derived == nil {
		return nil, fmt.Errorf("%w: HandlerContext returned a nil context", ErrInvalidConfig)
	}
	return context.WithoutCancel(derived), nil
}

// handlerHook is the bridge's HandlerContext: the handler base New
// derived, the same for every run, so the host's hook is called once per
// node rather than once per Start; nil without a host hook.
func (n *Node) handlerHook() func(context.Context) context.Context {
	if n.cfg.HandlerContext == nil {
		return nil
	}
	handlers := n.handlers
	return func(context.Context) context.Context { return handlers }
}

// runValues is the context of a host callback no request caused — a
// session the node re-established, an owed fabric event, an assembly
// change, a fail-safe expiry: the handler base, the host's values without
// a cancellation. context.Background() on a node New did not finish.
//
//nolint:contextcheck // the node's run values, never a caller's: a node New did not finish has none
func (n *Node) runValues() context.Context {
	if n == nil || n.handlers == nil {
		return context.Background()
	}
	return n.handlers
}
