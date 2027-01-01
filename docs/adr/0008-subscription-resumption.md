# ADR 0008 — Server-side subscription persistence and re-establishment after restart

- **Status**: Accepted. Note (2026-10-13): the "one bounded exception" this
  ADR made to the no-controller rule is overtaken by
  [ADR 0020](./0020-commissioner-and-controller-role.md); once its stage 1
  lands, the initiator here becomes the first user of `controller/`'s
  session client. The behaviour this ADR specifies does not change.
  Note (2026-11-18): the
  `matter_persistent_subscriptions` API was removed in v0.3.0, not only
  deprecated (`store/schema.sql`, the table's comment). Re-establishment
  is exercised against chip-tool (`internal/chiptool/suite_test.go`, the
  `subscription-restart` leg) and against the matter.js controller
  (`internal/chiptool/matterjs_test.go`, `TestMatterJSController`).
  matter.js too drops a removed fabric's subscription rows at removal,
  not one restart later: the fabric's sessions close (`Fabric.ts:484-487`
  at `db021da0`), their subscriptions end (`Session.ts:331-335`,
  `NodeSession.ts:312-322`, `ServerSubscription.ts:768-770`, `:834`) and `SubscriptionsServer.ts:168-187`
  drops the rows.
  Amended 2027-01-01: a former subscription outlives an attempt that does not
  reach its peer, and one that ended for unanswered reports becomes a former one.
  See [Retries](#retries-amendment-of-2027-01-01).
- **Date**: 2026-10-04
- **Related**:
  [ADR 0003 — Sigma resumption extraction](./0003-sigma-resume-extraction.md),
  [ADR 0006 — Subscribe dispatch seam](./0006-subscribe-dispatch-seam.md),
  [`../matterjs-comparison.md`](../matterjs-comparison.md) §1 / §4,
  [`../../notes/parity/by_design.md`](../../notes/parity/by_design.md)
  (the retired `BD-Matter-SubscriptionResumption-Deferred` entry)

## Context

A restart drops every server subscription. The controller notices only when its
own liveness timer for the subscription expires — up to the negotiated
MaxInterval plus its slack — and the device looks unresponsive for that long.

`BD-Matter-SubscriptionResumption-Deferred` deferred the fix on the premise
that matter.js implements no subscription resumption. That premise is false at
matter.js HEAD. `SubscriptionsServer`
(`packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts`)
records every server subscription of a CASE session, persists it (enabled by
default, `persistenceEnabled`), and on the next start re-establishes it towards
the controller: it dials the peer, by CASE **as the initiator**, then
sends the priming report of the former subscription under its **old
SubscriptionId**, so the controller's still-waiting `ReadClient` resumes as if
nothing happened. Recent fixes keep it on that path: #4519 (persist the
subscriptions of a node commissioned while running), #4594 (re-establish after
`stop()`/`start()` too, and drop the volatile events of the former run so the
priming report does not replay a `ShutDown`), #4586 (keep-alive timing on the
monotonic clock).

The deferral named the real obstacles, and they are still the work:

1. `im/subscription.Manager` allocates the SubscriptionId itself; there was no
   restore-with-id path.
2. Report delivery is session-bound (`bridge/subscribe.go`, the `subTargets`
   table). After a restart no session exists, and go-fabric was a CASE
   responder only, with no way to find a controller on the network
   (`mdns/` only advertises).

## Decision

Build it the way matter.js does.

### What is mirrored

| matter.js | go-fabric |
| --- | --- |
| `SubscriptionsServer.#addSubscription` (`SubscriptionsServer.ts:134-166`) — record a subscription its session gained (`subscriptionAdded`, `:55`); `SessionsBehavior` skips a PASE session (`SessionsBehavior.ts:75-83`) | `Bridge.persistSubscription`, called after the SubscribeResponse (and after a re-established priming report) |
| `#subscriptionCancelled` (`SubscriptionsServer.ts:168-187`) — drop the record when the subscription is **terminated**, keep it otherwise. Every close but the shutdown's terminates: a peer's cancel (`handlePeerCancel`, `ServerSubscription.ts:259-261`), a report answered with an error status, `InvalidSubscription` and `Failure` among them (`:976-985`), and the close of the subscription's session, which closes its subscriptions with `close` (`closeSubscriptions`, `NodeSession.ts:390-402`; `flushViaSession` in `ServerSubscription.ts:788-790`). Only `closeForShutdown` keeps the record (`:792-794`) | the subscription's state is told how it ended (`subscription.End`): for good (`Close`, `ClosePeer`, `CloseFabric`, replace-on-resubscribe, eviction at the quota), with its session (`CloseSession`, `CloseWithSession`, `CloseFabricExcept`), at the shutdown (the same after `Manager.BeginShutdown`, which `Bridge.Stop` and `Node.Stop` call before the first session closes), or released before it became active (`Release`). The first two drop the record |
| `beginRun` (`SubscriptionsServer.ts:223-234`) — the stored list becomes the *former* subscriptions, the store is cleared and recording restarts from empty | `Bridge.Start` loads the store into the former set. **Not mirrored since 2027-01-01:** the rows stay until each one's fate is known |
| `reestablishFormerSubscriptions` (`SubscriptionsServer.ts:252-376`) — group by peer (`:274-284`), connect with `REESTABLISH_SUBSCRIPTIONS_TIMEOUT` = 2 s (`:38`, `:306-309`), skip a peer that already began a normal subscribe (`subscriptionEstablishmentStarted` block-list, `:268-272`), walk a peer's subscriptions newest first (`:323-325`), stop the peer's loop on a transport failure or `InvalidSubscription` (`:349-360`), then put the records back into creation order (`#restoreCreationOrder`, `:193-204`, called at `:371`) | `Bridge.ReestablishFormerSubscriptions` — same grouping, timeout, block-list and break rules; newest first, and the creation order restored afterwards (`Bridge.restoreCreationOrder`) — the store keeps the save order exactly (`save_seq`, schema `v8`) |
| `InteractionServer.establishFormerSubscription` (`InteractionServer.ts:857-943`) — new `ServerSubscription` with the old id and the stored `maxInterval`/`sendInterval` (`:888-901`), priming report on a device-initiated exchange (`:864`) with status responses suppressed (`:906-910`) and no SubscribeResponse, then `activate()` (`:911`) | `subscription.Manager.Restore` + `Bridge.establishFormerSubscription` |
| `Peer.connect` → `PeerConnection` → `IpService` discovery (SRV/TXT query for `<CFID>-<NodeID>._matter._tcp.local`, A/AAAA for an SRV target without addresses, `DnssdSolicitor.DefaultRetries`) → `CaseClient.pair` | `mdns.OperationalResolver` → `Bridge` CASE dial over its own UDP socket → `sigma.Initiator` |
| `CaseClient.pair` — Sigma1 with resumption when a record exists, Sigma2 verification incl. peer node-id / fabric-id checks, Sigma3, or Sigma2Resume | `sigma.NewPeerInitiator`, `Initiator.ProcessSigma2Bytes`, `Initiator.ProcessSigma2Resume` |
| `EventsBehavior` clears a volatile event store when the node goes offline, keeping the numbering (`EventsBehavior.ts:23`, `:47-52`; #4594) | `Bridge.Stop` drops the buffered events, keeping the numbering — after it reported what the subscriptions owe, the ShutDown event among it |
| `SessionManager.closeAllSessions` at shutdown (`SessionManager.ts:1197-1230`) — per session `closeSubscriptionsForShutdown`, which flushes what its subscriptions owe and closes them unterminated (`:1208`, `NodeSession.ts:404-407`), then `initiateForceClose` (`SessionManager.ts:1213`), which marks the peer lost so that no CloseSession is sent (`NodeSession.ts:457-460`, `:497-503`) | `Bridge.Stop` reports what every subscription owes (the flush), then closes the sessions; the close is non-terminating, so the records stay. **Not mirrored:** each session ends with a CloseSession — a recorded divergence, `BD-Matter-Shutdown-CloseSessionKept` (owner decision) |

The line numbers are matter.js at `db021da0`, read on 2026-11-14, when the rows were held against the pin and the tree; the two rows
without line numbers were not re-read then. The row of `#subscriptionCancelled` is at `2fc8945be`.

### Retries (amendment of 2027-01-01)

A former subscription is not dropped because its peer was not reached, and a
subscription the node gives up after the third unanswered report becomes a
former one. Otherwise an outage of a minute ended it for good while the
controller held it for up to another hour and showed old values, and after a
power cut a node that started before its controller had forgotten every
subscription.

- The row stays in the store until the subscription runs again, the controller
  answers that it does not know it, the controller subscribes by itself, its
  fabric is removed, or the last attempt failed. A crash during the
  re-establishment loses nothing.
- The pauses are those of connectedhomeip
  (`ComputeTimeSecondsTillNextSubscriptionResumption`,
  `src/app/InteractionModelEngine.cpp:2238-2254`, and
  `CHIP_CONFIG_SUBSCRIPTION_TIMEOUT_RESUMPTION_MAX_RETRY_INTERVAL_SECS`,
  `CHIPConfig.h:1832-1859` at `043d5633`): five minutes × (1 + Fibonacci(n)) after n retries, with
  Fibonacci(0) = 0, and six hours once n is above 10. The twelfth failed retry is
  the last (`HandleDeviceConnectionFailure`,
  `src/app/SubscriptionResumptionSessionEstablisher.cpp:128-165`), about
  19 hours after the first pause began; the attempt at a start is not counted. They
  count per peer and begin anew with each start of the node; connectedhomeip
  stores the count with the record and has one pause counter for all.
- An attempt is the same as the one at the start. It takes a session the
  controller used since the reports went unanswered, or opens one.
- `Bridge.Stop` ends the attempts and leaves the rows to the next run.
- A node without persistence, such as an intermittently connected device, keeps
  nothing and tries nothing.

### What is persisted

One row per active CASE subscription, keyed by SubscriptionId, carrying
matter.js's `PeerSubscription` shape: SubscriptionId, peer (FabricIndex,
NodeId), attribute and event paths, `isFabricFiltered`, MinIntervalFloor,
MaxIntervalCeiling, the negotiated MaxInterval and the send interval. Data
version and event filters are not persisted (matter.js does not either), so the
priming report carries full data. The rows live in the new
`matter_server_subscriptions` table; the old, never-wired
`matter_persistent_subscriptions` API is deprecated.

Rows are also deleted when a fabric is removed. matter.js reaches the same end
state one restart later (the re-establishment of a removed fabric fails and the
row is not written back); deleting at removal time is the cheaper route to it.

### Scope boundary — the narrow initiator

The module's non-goal "no controller / commissioner role" stands. This ADR adds
exactly two capabilities, both used **only** by `ReestablishFormerSubscriptions`:

- a CASE **initiator** towards a peer that is already on one of this node's
  fabrics and already held a subscription here, and
- operational address resolution for that one peer: an mDNS query for its
  operational instance (no browsing, no commissionable discovery, no cache).

There is no API that opens a session to an arbitrary node, no PASE initiator,
no commissioning, no reading or invoking on other nodes. A change that wants
any of those is a different decision, not an extension of this one.

### Failure behaviour

Every failure is local to the peer it concerns and costs only the
re-establishment: the controller then recovers exactly as it did before this
ADR (its liveness timeout, then a fresh subscribe). Nothing fails `Start`.

- No resolver / initiator attached: the peer's former subscriptions are dropped.
- Resolution or CASE does not finish within 2 s: the peer is skipped and tried
  again ([Retries](#retries-amendment-of-2027-01-01)).
- Priming report rejected with `InvalidSubscription`: the controller no longer
  knows the subscription; the remaining subscriptions of that peer are skipped.
- Transport failure while priming: the peer's subscriptions that do not run yet
  are tried again (in matter.js too, a failed report does not make the peer lost).
- The node itself cannot establish one now (the fabric is at its subscription
  quota, no subscription manager is attached yet): tried again as well.
- Any other error: that subscription is dropped, the next one is tried.

### How a host controls it

- `Bridge.AttachSubscriptionStore` — where rows go. `*store.Store` satisfies
  it. Unattached: a noop store, nothing is persisted (silent).
- `Bridge.SetSubscriptionPersistence(false)` — the `persistenceEnabled = false`
  switch: nothing is recorded and nothing is re-established. Default on, as in
  matter.js.
- `Bridge.AttachCaseInitiatorProvider` and `Bridge.AttachOperationalResolver`
  — the two collaborators re-establishment needs. Unattached: every former
  subscription is dropped (silent).
- `Bridge.ReestablishFormerSubscriptions(ctx)` — the host calls it once its
  CASE identities are loaded, before announcing its operational records
  (matter.js runs it before `enterOperationalMode`).

## Consequences

- A restart no longer costs each controller a liveness timeout.
- The module gains initiator-side code it previously did not have; the scope
  boundary above is what keeps that from becoming a controller role.
- Nothing here has been exercised against a real controller in CI. The
  controller-side assumptions — a chip `ReadClient` accepts a report for a
  subscription it still holds on a session the device opened, and answers an
  unknown one with `InvalidSubscription` — are matter.js's and chip's, not
  verified by this module's suite.
