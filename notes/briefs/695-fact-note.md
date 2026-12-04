# #695 fact note — one host set, one DataVersion advance (F-db91886c-10)

Fable read, 2026-12-04. go-fabric at main d9053248e; matter.js at the pin
db91886cbe742f28d2d6ae513dfc33988436bf02 (`parity/schema.json:7`, the
checkout's HEAD). Paths under `packages/` are matter.js. Everything not
cited is marked **unverified**. No test was run for this note; the +2 is
the finding's measurement, not re-measured here.

## 1. matter.js at the pin

**One `set` is one transaction, one commit, one advance per behavior.**

- `Endpoint.set` runs one `this.act(...)`, begins the context's
  transaction once and patches every named behavior's state inside it
  (`node/src/endpoint/Endpoint.ts:260-299`); its doc: "transactional … The
  endpoint will wait for exclusive access before applying changes"
  (`:251-252`). `setStateOf` is the same for one behavior (`:329-359`).
- `Endpoint.act` → `LocalActorContext.act` (`Endpoint.ts:902`), which opens
  one context per call and ends with `context.resolve(result)`
  (`node/src/behavior/context/server/LocalActorContext.ts:52-86`).
- `resolve` commits when the actor's result has settled
  (`general/src/transaction/Tx.ts:334-346`); `commit` runs the commit cycle
  (`:319-331`), phase one calls each participant's `commit1` once
  (`:933-946`).
- The Datasource reference is the participant
  (`node/src/behavior/state/managed/Datasource.ts:1558`); its `commit1`
  calls `#computeStoredChanges` (`:1424`, `:1444`), which loops over every
  value, notes each changed one (`:1662-1670`, `#noteIfChanged` `:1692-1711`,
  nothing for an equal value `:1695-1697`) and then, `if (changes)`, calls
  `advanceVersion()` once (`:1672-1673`); `advanceVersion` is `version++`
  with wrap (`:856-865`). No change, no advance (`:1654-1656`, `:1672`).
- Per-property `$Changed` notifications are still queued one per changed
  property (`:1700-1708`): one version, several property reports.

**Two separate sets** are two `act` calls, so two contexts, two commits:
+2 when each changes a value (same lines). Not run, read only.

**Inside one command:** the invoke path commits the session's transaction
once after the handler returned (`protocol/src/action/server/CommandInvokeResponse.ts:488-493`),
so a handler that assigns two attributes of its cluster advances that
cluster once. **Inside a reactor:** each reaction runs in its own
`LocalActorContext.act` (`node/src/behavior/internal/Reactors.ts:339`), so
one commit per reaction. Unverified: handlers that commit mid-way or
start further contexts (transitions) — those are further commits.

**Quieter:** the quiet emit advances only for a dynamic property
(`node/src/behavior/internal/ServerBehaviorBacking.ts:263-264`,
`advanceVersionFor` `Datasource.ts:845-854`).

## 2. go-fabric today

- The bridge's unit is the notification: every `contract.Change` a server
  fires outside a command or a controller's write is one advance —
  `reportServerChange` with `advance` (`bridge/subscribe.go:2694-2696`,
  `:2744-2746`) for a plain server, `quieterChanged` →
  `ep.BumpDataVersionOf` (`:2703-2705`, `:2806-2822`) for a server with a
  report view; the report view itself advances nothing (`:2706-2708`).
  The contract already states the unit: "reports every change at once …
  as the matter.js Datasource" (`contract/matter.go:1021-1040`).
- `levelcontrol.Server.SetAttributes` fires twice for one set: the plain
  attributes with `s.changes.NotifyFrom` (`cluster/levelcontrol/typed.go:97-99`)
  and then CurrentLevel through `observeLevel` → `s.changes.ChangedFrom`
  (`typed.go:100-103`, `cluster/levelcontrol/transitions.go:202-221`).
  LevelControl is a change and a report notifier (`transitions.go:241-252`),
  so both fires reach `quieterChanged`: +2. This attribution is by reading,
  not instrumented; it agrees with the measured +1 for either attribute
  alone. `TestSetAttributesReportsWhatChanged` pins the two fires
  (`cluster/levelcontrol/typed_test.go:285-289`).
- **Not general to the generic path:** `specserver.Server.SetAttributes`
  stores the whole patch in one `storeWith` and tells it with one
  notification — one `ChangedFrom` for all, `ReportFrom` for the plain
  ones, then the quieters (`cluster/specserver/server.go:634-640`,
  `:880-927`). Servers that forward to it inherit that
  (`specserver/selfheld.go:201` and the `s.srv.SetAttributes` forwards).
- **General by mechanism for self-held servers:** any `SetAttributes` that
  fires more than once gives +N. Candidates by a body scan, fire count per
  server **unverified** (their setters were not read): ColorControl
  (`cluster/light/colorcontrol_typed.go:83-88`, `report` then `NotifyFrom`),
  Thermostat (`cluster/thermo/thermostat_typed.go:111`, `:179`), OpState
  (`cluster/opstate/typed.go:95-114`, up to five public setters), closure
  (`cluster/closure/closurecontrol_typed.go:103-118`,
  `closuredimension_typed.go:52-73`), alarmbase (`typed.go:74-84`),
  servicearea (`typed.go:70-77`), boolcfg (`typed.go:110-115`), occupancy
  (`cluster/sensing/occupancy.go:517-527`), energy (`typed.go:97-131`,
  `:164-181`, `devicemanagement.go:1296-1301`), temperaturecontrol
  (`thermo/temperaturecontrol_typed.go:47-53`), camera avstream
  (`avstream.go:630-636`), threaddir (`netinfra/threaddir.go:613-639`).
- A root or aggregator server with its own tracker advances per store, not
  per fire (`bridge/subscribe.go:2657-2662`, `specserver/server.go:954-956`):
  a composite set there is outside what a notification window fixes.
  Which servers that concerns is **unverified**.

## 3. Design

**Seam: `cluster.AttributeChanges`** (`cluster/attribute_changes.go:28-34`),
the listener set behind both notifier interfaces of every self-held server
and of `specserver.Server` (`specserver/server.go:147`). The commit is the
server's knowledge; `contract.Change` already is the commit on the
contract; the bridge keeps one advance per `Change`. **No bridge code
changes, no contract change.**

- Add a commit window to `AttributeChanges`: while open, `NotifyFrom`,
  `ChangedFrom` and `ReportFrom` collect (change ids, report ids); closing
  tells the change listeners one `Change` (union, ascending, each once)
  and then the report listeners one `Change` of the report ids. Change
  listeners first, as `wireAttributeNotifiers` relies on
  (`bridge/subscribe.go:2699-2701`).
- Patterns to reuse: `storeWith`'s notify closure for the order and the
  change/report split (`specserver/server.go:914-927`); `writeCommit` for a
  window that collects what other calls change meanwhile and tells it once
  at the close (`specserver/server.go:187-190`, `:931-938`,
  `write_window.go:52-66`); `invokeCommitTable` for the same idea at the
  bridge (`bridge/receive_dispatch.go:1107-1133`).
- LevelControl: `SetAttributes` wraps its tail (`typed.go:97-103`) in the
  window; `quiet.Changed` stays, its report goes to the report ids.
  Per-attribute reports are unchanged: `OnAttributeReport` → dirty mark per
  attribute (`bridge/subscribe.go:2747-2752`), CurrentLevel by its throttle.
- Known approximation of an ambient window: a change another goroutine
  fires meanwhile joins the host's commit (as `writeCommit` and
  `invokeCommitTable.hold` already do); matter.js serialises instead
  (`Endpoint.ts:251-252`). An explicit handle threaded through the setters
  avoids it at the cost of restructuring every composite server.

**#692 overlap: none.** #695 touches `cluster/attribute_changes.go`,
`cluster/levelcontrol/{typed.go,typed_test.go}`, the other cluster servers
the guard finds, `bridge/levelcontrol_set_attributes_version_test.go`, and
comments in `bridge/subscribe.go` and `bridge/quieter_server_version_test.go`
— none of securechannel.go, handlers.go, receive.go, conn.go,
outbound_reliable.go, case_provider.go, node/security.go. Leave the same
old citation in `bridge/receive.go` and `receive_dispatch.go` alone.

## 4. Tests

- `bridge/levelcontrol_set_attributes_version_test.go`: both steps 2 → 1,
  rename (`…AdvancesOnce`), drop the "open gap" paragraph, cite
  `Datasource.ts:1672-1673` at db91886c. Add: two separate `SetAttributes`
  → +2; a set that changes nothing → +0; a subscription still gets both
  attributes reported.
- `cluster/levelcontrol/typed_test.go:285-289`: `reports` 2 → 1, order
  ascending in one `Change`.
- `cluster/attribute_changes` unit tests for the window: union, order,
  change before report, nested, empty, panic closes it.
- Guard over every `specserver.AttributeSetter`: one set changing two
  attributes fires one `OnAttributeChange`. This is the measurement the
  candidate list in §2 lacks.
- matter.js test to port by meaning: none located (not searched —
  **unverified**).

## 5. Registers and citations

- F-db91886c-10 (`notes/parity/matter_behaviour_findings.md:513`) closes
  for LevelControl; it closes whole only when the guard covers the others.
- `by_design.md`: no row for the fix. Candidate only if the ambient window
  is chosen: a concurrent change joins a host set's commit.
- CHANGELOG `### Changed`: a host's `OnAttributeChange` listener hears one
  `Change` per `SetAttributes`; the DataVersion advances once.
- `Datasource.ts:1456-1457 at db021da0` is correct at db021da0 (the
  `if (changes) { advanceVersion()` lines, read with `git show`); at the pin
  the construct is `:1672-1673`. `:679-688` (advanceVersionFor) is
  `:845-854` at the pin; `ServerBehaviorBacking.ts:258-261` is `:263-264`.
  Recommend moving the three named places (`bridge/subscribe.go:2789`,
  `:2805`, `bridge/quieter_server_version_test.go:43`) with their sibling
  ranges in the same comments. The citation stands in about 40 files; a
  tree-wide move is its own mechanical pull request, after #692.
- `cluster/levelcontrol/typed.go:79-80` cites `:1476-1481 at db021da0`
  (#noteIfChanged); pin `:1692-1697`.

## 6. Decisions for the owner

1. **Where the commit is grouped.** Recommended: the window on
   `cluster.AttributeChanges`. Best architecture: the server owns its
   commit as a matter.js behavior's Datasource does, the contract's unit
   stays one `Change`, the bridge and `contract/` do not move. Alternative:
   a host-commit marker in the bridge like `invokeCommitTable` — a second
   place that guesses the commit, and a new contract interface.
2. **Ambient window or explicit handle.** Recommended: ambient, the form
   `writeCommit` and `invokeCommitTable` already have; composite servers
   need one wrapping call. The explicit handle is the stricter model but
   rewrites every composite `SetAttributes`; not the better cut before the
   guard shows how many need it.
3. **Scope.** Recommended: LevelControl plus the guard over every
   `AttributeSetter` in this wave, and every server it catches fixed with
   the same wrap. LevelControl alone would close a finding whose cause is
   shared.
4. **Root servers with their own tracker** (per-store advance): measure in
   the guard; fix here only if it is the same wrap, otherwise a new
   finding.

## Owner decisions (2026-12-04)

1. Grouping: a commit window on `cluster.AttributeChanges`. No change to `contract/`, none in the bridge.
2. Ambient window, as `writeCommit`/`invokeCommitTable` already are. A concurrent change joins the commit; record that as a by_design entry.
3. Scope: LevelControl, plus a guard over every `specserver.AttributeSetter`; every server the guard catches is fixed in this wave.
4. Root/Aggregator servers with their own tracker are measured in the guard. If the same wrap is enough they are fixed here; otherwise a new finding and issue.
5. #695 goes into the combined PR.

### Owner decision 2026-12-04 (supersedes decision 2)

2. **Explicit, call-scoped collector, not the ambient window.** Mirroring a
   matter.js transaction (one `act` is one Tx, `Endpoint.ts:260-299` at
   db91886c): `SetAttributes` creates a collector on its own stack, passes it
   to the internal setters and closes it once at the end — one `Change` to the
   change listeners (ids ascending), then one to the report listeners.
   Concurrent notifications (commands, timers, writes, the device side) are
   never held; they are told at once as before. No shared mutable window state
   on the server: `cluster.AttributeChanges` loses its window, `specserver`
   its `hostDepth`/`hostBump`. `Commit` is not public: the exported `Commit`
   methods go, the collector and its constructor are module-internal, one
   shape across all servers. specserver's own tracker advances once per close
   that changed something. The CHANGELOG "Added: Commit methods" entry goes;
   "Changed: one Change per set" stays. `BD-Matter-HostSet-AmbientCommit` is
   retired or rewritten — the divergence it recorded no longer exists.
