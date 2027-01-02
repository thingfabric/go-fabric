# Concurrency

The module is concurrent by construction: a host's cluster servers are
called from many goroutines at once, and the session, subscription and MRP
paths run side by side. This page lists the goroutines a running node
owns, what a host callback may do, the ordering the module guarantees, and
how shutdown ends it all. The race detector run (`make race`) is a release
gate for these paths.

## The goroutines of a running node

| Goroutine | Started by | Cadence | Stopped by |
| --- | --- | --- | --- |
| UDP read loop (one) | `bridge.Start` | per datagram | `bridge.Stop` (context cancel, socket close) |
| Datagram handlers | the read loop | one per datagram, or per session (below) | returns; `bridge.Stop` waits for them, bounded by its context |
| TCP accept loop and one reader per connection | `bridge.Start` with `Network.TCP` | per message | `bridge.Stop` (readers and their handler calls waited for, bounded by its context) |
| ACK pump | `bridge.Start`, when an ACK tracker is attached | at most 50 ms after the first deadline of an owed acknowledgement, a tracked message or a timed exchange; asleep while there is none, woken by new work | `bridge.Stop` |
| Subscription engine tick | `Node.Start` | at most 250 ms after the first subscription has something due; a change, an event or a new subscription wakes it; asleep without a subscription | `Node.Stop` |
| One report per due subscription | the engine tick | at most one at a time per subscription | returns |
| Session reaper | `Node.Start` | sweep every minute; evicts sessions idle for 5 minutes | `Node.Stop` (and waited for) |
| PASE and CASE handler reapers | `Node.Start` | sweep every 30 s; evict handlers idle for a minute | `Node.Stop` |
| Operational-time keeper | `Node.Start` | after a minute, then twice as long each time, up to an hour | `Node.Stop` (and waited for) |
| DNS-SD broadcast schedule | the first `Publish` of the node's `mdns.Responder` (timers, no goroutine; the two receive loops start with the sockets) | 1 s doubling to 90 s, until a CASE connection or two days | `Node.Stop` (the advertiser's `Close`) |
| Session-triggered re-announce | a session teardown or a terminated subscription | once, bounded by the advertise timeout | `bridge.Stop` (cancelled and waited for) |
| BDX transfer | a peer's BDX init on a secure session | one per exchange | `bridge.Stop` (cancelled and waited for, bounded by its context) |
| BDX log transfer | a RetrieveLogsRequest answered over BDX | one at a time | `bridge.Stop` (DiagnosticLogs' `MatterClose` cancels it and waits) |
| A server's work after its answer | a ThreadBorderRouterManagement activation, a JointFabricDatastore command's pushes and refreshes, a WebRTC provider's End of a refused offer | per request | the server's `MatterClose` (the bridge's `Stop` or a reassembly that drops the server: cancelled and waited for, bounded by its context) |
| Binding manager | the first binding work (`Node.Start` registers the entries) | on change | `Node.Stop` |
| Client stack socket | `node.New` with a non-nil `Config.Client` | per datagram, in arrival order per secure session (below) | `Node.Stop` |

`node.New` starts no goroutine of its own (only the opt-in client stack
opens its socket there): a node built and dropped leaks nothing it began.
Call `Stop` on every node `New` returned all the same, even one you never
started — it closes the store file a `StorePath` opened.

Every cadence in the table runs on one clock: `node.Config.Clock`
(`bridge.Config.Clock` for a host that builds the bridge itself), a
[`clock.Clock`](https://github.com/thingfabric/go-fabric/blob/main/clock/clock.go)
— the module's one time port, `clock.System` when unset. No production
code outside the `clock` package reads the time package's clock
(`clock/noraw_test.go` fails the build on one), so a test that passes a
[`clocktest.Fake`](https://github.com/thingfabric/go-fabric/blob/main/clock/clocktest/fake.go)
moves the ACK pump, the engine tick, the reapers, the commissioning window
and the cluster timers only when it calls `Advance`. `AfterFunc` callbacks
run in their own goroutine on either clock. The node's assembler hands the
same clock to the Identify server of every bridged endpoint
(`endpoint.Config.Clock`) and to the Aggregator's; a device the host builds
with the device layer takes it when the Aggregator adds the device.

[`fabrictest`](https://github.com/thingfabric/go-fabric/tree/main/fabrictest)
runs whole nodes and the module's controller on one `clocktest.Fake` and an
in-memory network, and moves the clock only while no datagram is in flight,
no host holds counted work in hand and no goroutine of the process is
working — the
[Testing in process](testing-in-process.md) guide.

*Source: `transport/udp/listener.go` (`Listener.Serve`), `bridge/bridge_lifecycle.go` (`Bridge.Start`, `startAckPump`), `bridge/ackpump.go` (`ackPumpInterval`, `runAckPump`), `im/subscription/manager.go` (`DefaultTickInterval`, `Manager.Start`), `im/subscription/engine.go` (`Manager.tick`), `secure/operational/manager.go` (`SessionIdleTimeout`, `Manager.StartReaper`), `node/security.go` (`security.start`), `bridge/pase_provider.go` and `bridge/case_provider.go` (`StartReaper`), `node/node.go` (`operationalTimes`, `ErrStopped`), `node/node.go` (`Node.observedFabricRemoved`), `node/reannounce.go`, `mdns/announce.go`, `bridge/reannounce.go` (`triggerSessionReannounce`), `bridge/bdx_responder.go` (`goResponder`), `binding/manager.go` (`Manager.startWorker`), `node/client.go` (`newClientStack`), `node/node.go` (the `Node` struct), `clock/clock.go`, `node/config.go` (`Config.Clock`), `endpoint/assembler.go` (`Config.Clock`), `node/root.go` (`buildAggregatorClusters`), `device/device.go` (`deviceClock`), `fabrictest/site.go` (`Run`).*

## Dispatch and ordering

The read loop copies each datagram and hands it on without blocking.

**Messages of one secure unicast session are handled in order, never two at once.** The listener keys them by their session id and queues
them, so a Read sent right behind an Invoke sees the Invoke's effect. A
handler that sends and then waits for the peer's answer on the same session
releases its turn first, so the answer is not queued behind it. Examples
are a chunked report waiting for its StatusResponse and the subscription
priming loop. The TCP transport keeps the same contract per connection.
The client stack — a controller's socket and a node's opt-in
`Config.Client` — keys its datagrams the same way
(`message.SessionOrderKey`), so a request on a later exchange cannot
overtake the message that finished an earlier one: the BlockAckEof that
completes an OTA download is handled before the ApplyUpdateRequest sent
after it.

The order ends where a handler does not come back. A command or a write that
has run for 5 seconds loses its turn: the session's next message, or the next
group message, is handled beside it, the reports of what its cluster changes
go out again, and it no longer counts against the datagrams the node handles
at once. A part of a chunked write that another part follows keeps its turn.

**Unsecured messages of one initiator are handled in arrival order too.**
The PASE and CASE handshakes run on session id 0; the listener keys them by
the node id of the handshake's initiator (the destination node id of a
response, else the source node id of a request), so one initiator's message
counters reach its duplicate window in the order they arrived. Messages of
different initiators run concurrently.

**Group messages are one stream, and unicast messages wait for it.** The
node takes the group messages of all groups singly, in the order they
arrived. A unicast message read after a group message starts once that one was handled,
so a Read a controller sends right behind a group command sees what the
command did. The wait is one-sided, since a group message never waits for a
unicast one, and it is bounded: 250 ms after its own arrival a unicast
message is handled anyway, however many group messages are still ahead. A
group command whose handler blocks therefore delays the messages of every
session that arrive in its first 250 ms, by at most that much each; later ones
no longer wait for it. A host callback that a group command
runs and that waits for a peer's answer on the same socket gets the answer
with that delay; hand such work to a goroutine of your own. The order holds
on the UDP socket, where group messages arrive; a message on a TCP or BLE
connection does not wait for them.

**A datagram without a stream runs concurrently:** an unsecured message that
names no node id, and one too short for its header. It waits for no group
message either. Concurrent unordered
handlers are bounded at 1024. A datagram that arrives when every slot is
taken is dropped, and the peer's MRP retransmits it. Per session, at most
256 datagrams queue, and at most 64 group messages; beyond that a datagram
is dropped too. A dropped group message is lost, because nobody sends it
again, and nothing waits for it.

Between sessions there is no ordering. Two controllers act on the same
server concurrently.

*Source: `bridge/session_order.go` (`handleOrderedDatagram`), `internal/sessionturn/sessionturn.go` (`Leave`), `transport/message/message.go` (`SessionOrderKey`), `controller/controller.go` (`Controller.openNetwork`), `node/client.go` (`newClientStack`), `transport/udp/ordered.go` (`Listener.ServeOrdered`, `maxOrderedBacklog`, `maxBarrierBacklog`, `maxBarrierWait`), `bridge/receive.go` (`Bridge.dispatch`), `transport/udp/listener.go` (`maxConcurrentDispatch`, `Listener.Serve`), `transport/tcp/doc.go` (the package doc).*

## What a host callback may do

The module calls host code from its handler goroutines.

**The rule, for every facade callback** — `OnChanged` (typed and
`device.Device.OnChanged`), `OnWrite`, `Handle<Command>` and a
declaration's host ports: it runs inline and before a controller's response
leaves, on the goroutine of the event — a change callback on the one that is
telling the server's changes already, when there is one; the `…Async` variant (`OnChangedAsync`)
queues it on the device's own goroutine instead, in order, drained when
the node removes the device or stops, for as long as the caller's context lasts. A veto, a handler and a port answer
the request, so they have no queued form: one that may block hands its
work to the host's own goroutine and answers.

**Host code that panics** costs the one thing it was called for, never the
process. There is one rule:

- A cluster server whose host port or store panics puts its own state back and frees
  what it held, as after an error, and hands the panic on: raised again, or as an error
  that carries it. It asks the host to take back what may have begun: Messages calls
  `CancelMessage` for a message whose presentation panicked, DeviceEnergyManagement
  cancels the adjustment or the pause with the cause Fault, LevelControl and OnOff
  ask their `Sink` for Off.
- The dispatcher ends the panic where it serves the command, the write or the read.
  That one is answered `FAILURE`, the others of the same message are served as usual.
  The log has the value and the stack of the code that raised it
  (`matter.endpoint.panic`), and `panics.recovered` counts it. A cluster server of
  the host's own needs no `recover`.
- A goroutine the module started contains a panic at its root, and one that
  serves several hosts or participants contains each of them, so the next one runs.
- A call whose outcome does not change the answer is logged, with the stack, and ends
  there: a clean-up, an undo, the save of what an earlier command could not save.
- A panic in a session's Read, Write, Invoke or Subscribe outside such a call, in the
  access check or in a server's `MatterDescribe`, fails the whole message: it is
  answered `FAILURE`, or only acknowledged when it suppresses its response (`matter.bridge.panic`). One in
  the hook that takes a CASE session fails the handshake as an error of the hook does.
- A group command is never answered, panic or not.
- The listeners' own recovery is the last net: any other message that panics is dropped
  there.

What a panic leaves open stays open. A port that panicked may have done its work
first. DoorLock treats a failed save, a panic or an error, as one that may have been
written: it goes on with the records from before the command and saves them again
with the next command that commits. A command that changes no record itself keeps its
own outcome while that save goes on failing: the door locks and answers `SUCCESS`.
Until such a save succeeds, a restart may find what was refused, such as a new PIN.
The TLS clusters do the same with their certificates and endpoints, and save again with
the next command whether or not it changes anything; until then a restart may find a
root certificate that was refused. A store that fails a fabric's removal after the
fabric's row went has removed the fabric: its sessions close as after any removal. While
the store cannot say whether the row is there, the fabric's index stays taken, and the
next removal finishes the work.

**Cluster servers** (`MatterRead`, `MatterWrite`, `MatterInvoke`). No
dispatcher lock is held while a server is called. A call runs on its
session's turn, so a slow `MatterInvoke` delays that session's next
message, for 5 seconds at most, and other sessions go on. Past that the
call is overdue: the node logs `matter.endpoint.call.overdue` at Warn with the
`endpoint`, the `cluster` and the `command` or `attribute`, and lets it run on,
since what it does at the host cannot be taken back. When it returns,
its answer is sent, its change is reported, and
`matter.endpoint.call.returned` says how long it took. With 8 overdue calls of
one server a further command or write of that server is answered BUSY and does
not reach it. While a call runs, the ACK pump sends a
standalone acknowledgement for the request once the standalone-ACK delay
(200 ms) has passed, so the controller does not retransmit. Reads also run on the
subscription engine's report goroutines, at the same time as commands on
other sessions. A server must therefore be safe for concurrent use. The
`ctx` passed to the server ends when the bridge stops, and the one of a
controller's command or write about 5 minutes after it began, at most 5 seconds
earlier, whether the server has returned or not. Pass it
on to what may block, so that a host port that hears nothing gives up; work
that may take longer than that runs under a context of its own, or under
`context.WithoutCancel(ctx)`. A read has no bound of its own: answer it from
what the server holds.

**OnOff's `Sink`** runs with no lock held that `Server.Set` or a read
takes. It may confirm through `Set`, from its own goroutine or another.
Commands, writes and countdown ticks of that server wait behind it, and so
does a LevelControl command or transition step that switches it. A `Sink`, a
level source, a level writer and a colour writer therefore send no command to
the servers of their endpoint. They may read those servers and call `Set` on
them. A level or a colour that is set while its writer runs, other than the one
the writer was given, stands.

A level writer and a colour writer get the context of the command that changes the
value at once, so a command that is given up ends their call. The `Sink`'s call that
switches off again after a refused level does not end with the command, but after
5 seconds. A transition step comes after its command was answered: its context has
the values a host put there
(`HandlerContext`), no deadline and no cancellation.

**A wait behind a host port ends with the context.** A command or a write of
OnOff, LevelControl and ColorControl, and a command of DoorLock and
ClosureControl, that waits for a running one gives up
when its request ends, and the `MatterClose` of the lights' servers and of
DoorLock waits for a port until its own `ctx` ends. A port that never returns holds up its server, not
`Node.Stop` or a reassembly.
When a device is removed while a port of it does not return, the new device set
is served at once and the change of the set waits at most 5 s for the server to
close; the log line `matter.bridge.server_lifecycle_failed` names it. Another
change of the set that waits meanwhile ends with its own `ctx`, and what it
changed is served by the next one.

**The other host ports** — DeviceEnergyManagement's `DemManager` hooks,
the media servers' ports, Messages' `MessagePresenter`, SoilMeasurement's
source — run the same way: with the server's state lock released, so they
may call that server's setters and reads. Commands of the server wait
behind a port that runs, so a port must not issue one; what the command
records after the port returns stands over what the port set meanwhile.
DeviceEnergyManagement's `SetOptOutState` waits with the commands: from
inside a `DemManager` hook both are refused with `energy.ErrInCommand`.
WindowCovering's `Mover` and MicrowaveOvenControl's `Oven` run behind the
command queue alike.
TimeSynchronization's `DSTOffsetsFor` is asked before SetTimeZone changes
anything, with no lock held.

**`node.Config.Observers`**, and the hooks `Node.Observe` registers after
them, run synchronously on the event's goroutine. For
fabric events, that is inside the command that caused the event, before
its response is sent, so a blocking observer delays the response.
`Node.ObserveAsync` queues the same hooks on the node's callback
goroutine instead. An observer returns nothing; its panic is logged and the next observer still runs.
The same holds for a callback queued with `…Async`, and for the steps of a
fabric's removal and of a fail-safe's end that call a host's server or
participant: the next one runs.
The `On…(fn) (stop func())` registrations of the root's servers
(`OperationalCredentials.OnFabricRemoved`, `OnFabricUpdated`,
`OnFabricLeaving`, `GeneralCommissioning.OnCommissioningComplete`, the
window's `OnTransition`) keep the same rule: inline, in registration order,
the facade's own registered first at construction, a panic logged and the
next one run; `stop` is idempotent.
An `OnSurfaceChanged` observer runs after the reassembly that announced
the change has released its locks, so it may call the Aggregator (`Add`,
`Replace`, `Remove`, `Batch`); the change such a call causes is delivered
after the observer returns, in announcement order. Changes are delivered by
one goroutine at a time: when another goroutine is delivering, a change's
observers run on that goroutine and may run after the call that caused
the change returned.

**`device.Device.OnChanged` callbacks** run on the server's own change
notification, with the change's origin (`contract.Change.Origin`: the
host's `Set`, a controller's write, a command) and the values it states.
A server that states its values tells its changes in the order it stored
them, one after the other: the value a change replaced is the one the change
before it stored, and the last one delivered is the state the server is in. For
that, one goroutine tells at a time:

- A `Set` while another goroutine is telling leaves its change to that one. It
  may return before the callbacks ran for it.
- A callback that takes longer than a second is told the later changes when it
  returns, in their order; the other callbacks and the wire do not wait for it, and
  a warning says so (`matter.callbacks.late`). Past 1024 changes that wait, the
  newest two become one, from the value the first replaced to the one the second
  stored. An `OnAttributeChanged` or `OnEvent` observer of the node has half a
  second; past 1024 the oldest is dropped (`matter.callbacks.dropped`).
- A controller's write or command waits for its own changes to be told before it
  is answered, for at most 2 seconds in all (the processing time a peer grants a
  request, `DefaultExpectedProcessingTime`). A callback that blocks therefore
  delays the requests to that server, whoever made the change it was told, until it
  is late. For
  the first 250 milliseconds the request keeps its session's turn (the time a
  message waits for a group message, `maxBarrierWait`); then the session's next
  message is handled beside the rest of the request. A group message, and a part
  of a chunked write that another follows, keeps the turn and waits those 250
  milliseconds only. A command that is answered before its change was told advances
  the cluster's `DataVersion` for itself and once more when the change is told, so a
  subscriber may see two advances for one command; it misses no change.
- The events of AccessControl, which say who changed the Acl or the Extension, leave
  through the same order, and the wait of a request covers them. Behind an event hook
  that blocks, the response to a write leaves before its event once that time is
  over; the event follows. An `OnAttributeChange` callback of AccessControl that
  blocks withholds the later events in the same way, and none is lost.
- When a fabric is removed, the `OnAttributeChange` callbacks of AccessControl,
  GroupKeyManagement and the other servers built on `cluster.AttributeChanges` hear
  of what was dropped once the fabric's sessions are closed; those of the TLS, camera
  and joint fabric servers hear of it before. The session the removal came over closes after
  its response. At the end of a fail-safe a callback that blocks there still holds
  up the rest of the rollback: the close of the PASE sessions and the networks.
- The events of BooleanState and of the energy servers have their place in the same
  order, each behind the change it goes with, and the wait of a request covers them.
  Behind a hook that blocks, the response leaves before its event once that time is
  over. A hook that panics is logged and is not the caller's.
- A change a callback makes to the server that tells it is told after every
  callback heard the running one, not inside it.
- A callback may send a command to the server that tells it: what a command
  changed, and what its host port set with the context it was given, is told once
  the server takes the next command. A port that waits for such a change to be told
  waits for good.
- What the device reports or another controller writes while a host port runs does
  not wait for the port: it is told on a goroutine of its own, and with it what the
  command changed before the port was called. A port that sets the server with a
  context of its own is such another caller, and its change is told while it runs;
  pass the context you were given on to `Set` to have it told with the command. A
  controller's request that waits for its changes to be told does not wait for the
  port either: what is queued is then told beside it. A
  callback told meanwhile that sends the server a command waits for the port, and the
  later changes wait for that callback.
- The alarm clusters, DoorLock and Groupcast,
  and a valve whose device reports from inside `Open` or `Close`, still tell
  inside their command: a callback of theirs sends them a command from a goroutine
  of its own. So does one of DeviceEnergyManagement, WaterHeaterManagement,
  MicrowaveOvenControl, the media and the camera clusters when their host port
  calls `Set`.
- A host set of several attributes is one change, unless another goroutine
  stores into the same server between two of them; then the changes around that
  one are told apart. The set holds back every change of the server until it is
  done, so one that calls a host port between its setters delays the callbacks,
  and the answers to requests, for as long as the port takes.

A callback that waits for an answer from the network belongs on a goroutine of
its own, above all for one from the controller whose command may be waiting for
that callback. Keep the callbacks short — the
quickstart only logs — or use `OnChangedAsync`.

**Controller `SubscribeRequest.Updated`** runs on the goroutine that reads
the report, inside the report's exchange. The priming report is delivered
inside `Subscribe`, before it returns. The reference controller hands each
report to a channel.

**`client/discovery`** keeps the cache, its services, searches and
queries under one lock per `Names`; every method may be called from any
goroutine. A call, a received packet and the timers due at one time are one step each.
What a step sends or tells — query packets, `Names.Watch`'s callback, a
solicitation's `AssociatedNames` — leaves after the lock is released, one
at a time and in the order it was decided, on the goroutine whose step
caused it or on the one that is delivering already. So a slow callback or
send holds up the packets and callbacks behind it, and the next received
packet, but no read of the cache. A callback may call every method, the
function that stops its watch included, except `Names.Close`, which waits
for the callback in progress. A call that waits for an answer from the
network belongs in a goroutine of its own: its query leaves only after the
callback returned. A `log/slog` handler is no callback: it may run with
the lock held and must not call the cache.

*Source: `endpoint/dispatcher.go` (`TopologyDispatcher.Read`, `Write`, `Invoke`), `endpoint/host_panic.go` (`OnPanicRecovered`), `endpoint/settle_changes.go` (`settleGrace`, `settleBound`), `endpoint/overdue_call.go` (`callTurn`, `callLimit`, `maxOverdueCalls`), `internal/sessionturn/sessionturn.go` (`Leave`, `Keep`, `Overdue`), `bridge/receive.go`, `bridge/ackpump.go` (`owedInboundAck`, `refreshAckCounter`), `transport/mrp/ack.go` (`DefaultStandaloneAckDelay`), `im/subscription/engine.go` (`Manager.tick`), `cluster/onoff/server.go` (`Sink`, `Server.Set`), `internal/opqueue/opqueue.go` (`Queue`, the order of an endpoint's queues), `node/observers.go` (`Observers`), `cluster/core/operational_credentials.go` (`OnFabricRemoved`), `cluster/core/general_commissioning.go` (`OnCommissioningComplete`), `bridge/commissioning_window.go` (`OnTransition`), `node/surface_stability.go` (`deliverSurfaceChanges`), `device/lifecycle.go` (`OnChanged`, `OnChangedAsync`), `device/queue.go`, `client/interaction/handler.go` (`Subscriptions.handleReport`), `client/interaction/subscribe.go` (`SubscribeRequest.Updated`), `examples/reference-controller/cli/interact.go` (`cmdSubscribe`), `client/discovery/names.go` (`Names`, `receive`, `Close`), `client/discovery/turn.go` (`turn`), `internal/outbox/outbox.go` (`Queue`).*

## Changing the topology

`Aggregator.Add` and `Remove` reassemble a running node. Each reassembly
takes a fresh snapshot of the set and swaps the new topology in
atomically, so an in-flight request always sees one consistent topology.

Reassemblies run one after the other, and each takes its snapshot after the
one before it was installed. `Add`, `Remove`, `Replace`, `Forget` and `Batch`
may therefore be called from several goroutines at once: the topology served
last has every change. The order in which waiting calls run is not defined, so
calls about the same key whose order matters belong in one goroutine or one
`Batch`.

A device that is not part of the change goes on as before. A value it changes
and a button it presses while the node reassembles are reported, once.

The `Snapshotter` of a host with its own topology is called at `Start` and
on every `Reassemble`, and its result is never cached.

*Source: `node/aggregator.go` (`Aggregator.Add`, `Remove`, `reassembling`), `node/reserve.go` (`Aggregator.Forget`), `bridge/bridge.go` (`Snapshotter`), `bridge/bridge_lifecycle.go` (`Bridge.Reassemble`), `bridge/subscribe_wiring.go` (`tellMissedChanges`, `toldListener`), `bridge/switch_hooks.go`.*

## Contexts and shutdown

| Call | Context use |
| --- | --- |
| `node.New(ctx, cfg)` | bounds the store open and migration, the group load and the store reads. The node's lifetime is its own: a `ctx` that ends after `New` returned ends nothing, `Stop` does |
| `Node.Start(ctx)` | used for the start-up work (assembly, loading the stored fabrics). A cancelled `ctx` fails `Start`, and a failed `Start` leaves the node startable. A step after the bridge's start that fails closed (the stored fabrics, a fabric's CASE identity, the ICD's active mode, the group send socket with a Groups server assembled) does not fail it: the node runs, counts as started, and `Start` returns `node.ErrStartIncomplete` joined with each step's error. What the store only failed to return of the fabrics is read again while the node runs (after 1 s, then doubling to 5 min) and served then, without a restart |
| `Node.Run(ctx)` | starts, waits for `ctx` to end, then stops with a fresh 5-second budget |
| `Node.Stop(ctx)` | bounds the bridge's wait for its read loop and for the answers to the subscriptions' final reports. It stops the engine and reapers, reports what each subscription owes, closes the sessions with a CloseSession each, withdraws the mDNS records and closes the advertiser. A wait cut short returns `node.ErrStopIncomplete` (the bridge's `ErrStopIncomplete`, joined with a server's `MatterClose` error): the node is stopped, the store file it opened for a `StorePath` stays open, and the next `Stop` closes it. So does one whose context ended while the host's own code still ran (below) |

`Stop` waits for the read loop and the datagram handlers it dispatched,
the TCP loop with its connection readers and their handler calls, the
handler calls of messages delivered over BLE, the ACK pump, the session re-announce, the BDX responders, the reapers and the
node's own background work. It also waits for the host's code that runs outside a
request: the queued `…Async` callbacks of the devices and the node, an OTA
applier, a time source, a `ReverseCommissioner`, and the participants of the
rollback of an armed fail-safe.

Every one of these waits is bounded by `ctx`, and the controllers' sessions are closed
before the waits for the host's code. Work in progress has its context cancelled first; a
queued callback keeps its context until `ctx` ends, so that it can finish, and
loses it then. What does not return is left running: `Stop` returns
`node.ErrStopIncomplete`, the node is down, a value the store had refused is written once
more, and the next `Stop` waits again. A `ctx` that has ended already
still leaves half a second for what the stop itself ends. Close the
database only after your own code has returned, or make it tolerate
a closed handle.

A deadline the stack sets for its own work — a store write, an mDNS
publish, a CASE connect, a subscription's re-establishment, `Node.Run`'s
stop budget — runs on the node's clock (`clock.WithTimeout`): on the system
clock it is `context.WithTimeout`, under a test's fake clock it expires when
the fake is advanced.

*Source: `node/node.go` (`New`), `node/node.go` (`Node.Start`, `ErrStartIncomplete`), `node/node.go` (`Node.Stop`, `ErrStopIncomplete`), `bridge/bridge.go` (`Bridge.Stop`), `transport/udp/listener.go` (`Listener.Serve`).*
