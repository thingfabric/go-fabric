# ADR 0005 — Matter `Bridge`: defer the CommissioningSession/IMEngine facade split

> **Provenance.** Moved here from OpenCCU-Loom, where this decision was
> recorded as ADR 0036 while the Matter stack still lived in that
> repository as `internal/north/matter/`. Paths have been rewritten to this
> module's root; the decision itself is unchanged.


- **Status**: accepted (defer with plan); amended 2026-12-11 — the
  decomposition is decided (owner decision E4 of the architecture review),
  see the amendment below; the original decision stays as history
- **Date**: 2026-06-15
- **Related**:
  `bridge/bridge.go`,
  the analysis item Area 7 [W2]/[P2] in
  [`notes/audits/architecture-analysis-2026-06-15.md`](https://github.com/SukramJ/openccu-loom/blob/main/notes/audits/architecture-analysis-2026-06-15.md) (OpenCCU-Loom),
  [matter.js as the Matter gold standard](../../CLAUDE.md)

## Amendment of 2026-12-11 — the decomposition is decided

Owner decision E4 of the architecture review
([`notes/review/architecture-review.md`](../../notes/review/architecture-review.md),
finding 61), review wave C, charge 5. The deferral below rested on three
premises; two of them no longer hold, and the step plan's mechanics are
replaced.

**The premises, measured again** (at `1f6c1747f`; a field is a name in
`type Bridge struct`, counted by `TestBridgeFieldCount`):

- 46 fields then, **121** now. The largest files of the package are
  `bridge.go` (3766 lines), `subscribe.go` (3591) and `securechannel.go`
  (3435).
- "The fields are largely references to already-separate types" no longer
  holds: 51 of the 121 fields are the Bridge's own state, in six cohesive
  groups, each touched mostly from one or two files and guarded by a lock
  of its own or by `b.mu` — not references.
- "Validation tooling is not available here" no longer holds: matter.js is
  checked out at the pin (`parity/schema.json` → `matter.sourceCommit`),
  and the chip-tool suite runs in CI
  ([`chiptool.yml`](../../.github/workflows/chiptool.yml)).

**The cut.** Not the two facades of the original proposal
(`CommissioningSession`, `IMEngine`), but six state components, each an
unexported type of package `bridge` held as one named field of the Bridge,
with its own lock and a method set:

| Component | State | Lock | matter.js counterpart |
| --- | --- | --- | --- |
| `groupMembership` | the eight `group…` fields of the multicast membership reconciler | its own mutex (the former `groupNetMu`) | `ServerGroupNetworking`, held by `ServerNetworkRuntime` |
| `sessionRoutes` | session → peer address, connection routes, route owners | its own mutex (the former `routeBindMu`) | the route belongs to the session (`Session.ts` `#channel`) |
| `reporter` | the per-subscription report state (report-counter and exchange owners, send-error counts, quiet terminations, subject access, the emit lock, the chunk timeout override, the subscription targets) | its leaf locks; no new lock | the report state lives in `ServerSubscription` (`#sendUpdateErrorCounter`, `#currentSendExchange`) |
| `changeWiring` | the host-listener wiring: unsubscribers, rewire and quiet-path state, listener generation and manager, the invoke-commit and write-hold tables | its own mutex for the three fields `b.mu` guarded; `rewireMu` and `quietMu` stay | the chain from a datasource commit to the node-wide `attrsChanged` observable (`ServerBehaviorBacking.ts:168-173` → `ProtocolService.ts:129-139`), which a `ServerSubscription` attaches itself to (`ServerSubscription.ts:752-756`) |
| `scRouter` | the CASE Sigma1 records, the PASE claim, the optional PASE provider slot | its own mutex | `SecureChannelProtocol` holding the PASE and CASE handlers; the running PASE's state in `PaseServer`. The Sigma1 records have no counterpart: matter.js's CASE server has no replay step |
| `commissioningGate` | the commissioning window, failed attempts and lockout, the PASE close maps | its own mutex for lockout and close maps; the attempt mutex and the atomics stay | `DeviceCommissioner` (window, fail-safe, the failed-attempt count on its window object); the timed lockout has no counterpart |

matter.js paths are under `packages/` at `db91886c`. The ports, the
lifecycle, the assembly and the advertisement stay with the Bridge: that
is the composition root's role, as `ServerNetworkRuntime` is matter.js's.

**Mechanics.** No embedded sub-struct with field promotion (step 1 of the
old plan): promotion keeps every call site unchanged, and with it the
access from everywhere — the opposite of the goal. A component is a named
field, and `TestBridgeComponentStateIsPrivate`
(`bridge/bridge_components_guard_test.go`) fails on a field access to a
component from outside the files listed for it, tests included. Each
component is moved in one commit (fields into the type, accesses through
it, lock unchanged) and, where its state was under `b.mu`, switched to its
own lock in a second commit; the two kinds are never mixed.

**Rules**, normative for every component:

1. Lock order is `b.mu` → component lock, never the reverse. A component
   lock is a leaf: nothing of the Bridge and no port is called under it,
   and component locks are not nested in one another.
2. Ports stay slots of the Bridge under `b.mu`. A component receives a
   port as an argument of the call or as a pointer set at `Start`, never
   through `b.mu` from inside its own lock; a required port is fixed from
   `Start` on, so reading the pointer and reading the component's state
   need not share a lock.
3. Calls back into the Bridge go through a narrow unexported interface per
   component, which the Bridge implements; the component calls it without
   holding its own lock.
4. The public surface does not change: public methods stay on `*Bridge`
   and delegate.

**Validation.** Instead of "the chip-tool brief after each step": every
commit builds and passes `go test -race` on `bridge`, `node` and the
reference bridge, `make lint`, `cover-check`, `reachability-check`,
`cite-check` and an empty `apidiff-check`; the lock-switching commits on
the secure-channel path run their tests with `-count=5`, and the chip-tool
suite runs on the pull request in CI. `TestBridgeFieldCount` and
`TestBridgeFileLines` hold the measured field count and largest file as
ratchets, lowered in the commit that moves them.

**Non-goals.** No new public surface, no split into packages in this
step (a later ADR), no change of behaviour.

## Context

The architecture analysis (Area 7 [W2]) flagged `Bridge` as a 46-field
god-object and proposed ([P2, L]) decomposing it into a
`CommissioningSession` (PASE/CASE/OpCreds/window/`sigma1Replied`) and an
`IMEngine` (subscriptions/event log/timed gates), leaving `Bridge` a
composing coordinator.

Examined against the code, the picture is more nuanced than "god-object
with inline logic".

## Finding

**`Bridge` already delegates its heavy logic to extracted collaborators.**
The 46 fields are largely *references* to already-separate types plus the
coordinator's own transport/lifecycle state, not inline implementation:

- Commissioning: `paseHandler PaseHandler`, `caseHandler CaseHandler`
  (interface-typed, separate implementations with their own providers),
  `commissioningWindow *CommissioningWindow` (own type), `sigma1Replied`
  map.
- IM: `subManager *subscription.Manager` (own package), `eventLog
  *im.EventLog` (own type), the timed-gate / status-response sync.Maps.
- Transport/MRP: `ackTracker *mrp.AckTracker`, `listener *udp.Listener`,
  `topology *endpoint.Topology`, `dispatcher *endpoint.TopologyDispatcher`,
  `assembler *endpoint.Assembler` — all own types.

So the proposed `CommissioningSession` / `IMEngine` would mostly be
**facades grouping references** to components that are already separated,
plus thin coordination methods. The genuine win (extracting the heavy
PASE/CASE/subscription/event-log logic into its own units) has **already
happened**.

**A facade split is high-churn on commissioning-critical code.** The
remaining fields are accessed pervasively across `receive.go`,
`subscribe.go`, the dispatch helpers, and `bridge.go` (`b.paseHandler`,
`b.subManager`, `b.timedDeadlines`, `b.sigma1Replied`, …). Moving them
behind `b.commissioning.*` / `b.im.*` renames a large number of call
sites in the most safety-critical Matter path — where a subtle slip
produces silent Apple/Google pairing aborts that, per CLAUDE.md, take
days to attribute back.

**Validation tooling for that risk is not available here.** matter.js is
not checked out in this environment (so the gold-standard cross-check the
CLAUDE.md workflow requires cannot run), and the decisive integration
signal — the chip-tool / Apple-pairing sweep — is a live-CCU, hardware
test, not part of unit CI. A big-bang facade move verified only by unit
tests would ship un-cross-checked.

## Decision

**Defer** the CommissioningSession/IMEngine facade split. The cost (a
large rename across commissioning-critical code) is not justified by the
benefit (grouping references to already-separated collaborators), and the
change cannot be validated here to the standard this code demands.

When pursued, the safe path is incremental, not big-bang, and gated on
the matter.js cross-check + a chip-tool sweep between steps:

1. Group the field *references* into named embedded sub-structs
   (`commissioning`, `im`) so field promotion keeps call sites unchanged
   — a pure grouping with no behaviour change — and land it on its own.
2. Migrate methods onto the sub-structs one cluster at a time (PASE/CASE,
   then subscriptions, then timed gates), running the chip-tool brief
   ([`notes/contributor/chip-tool-test-brief.md`](https://github.com/SukramJ/openccu-loom/blob/main/notes/contributor/chip-tool-test-brief.md), OpenCCU-Loom) after each.
3. Only then narrow `Bridge` to a composing coordinator.

## Alternatives considered

- **Full facade split now.** Rejected — high-churn on commissioning-
  critical code, marginal structural gain (logic already extracted), and
  unvalidatable here (no matter.js, no chip-tool in unit CI).
- **Field-cluster comments only.** Considered as a navigability aid but
  not landed: unlike the adapter package (ADR 0034), `Bridge`'s fields
  are already grouped and commented by concern in `bridge.go`; comment
  churn would add little.

## Consequences

- The Area 7 [W2] item is closed as "deferred with an incremental,
  validation-gated plan" rather than a big-bang refactor.
- The heavy-logic extraction the proposal targeted is already in place
  (`subscription.Manager`, `mrp.AckTracker`, `im.EventLog`,
  `CommissioningWindow`, the PASE/CASE handlers); `Bridge`'s remaining
  size is its inherent role as the transport/commissioning coordinator.
- A future incremental split starts from the documented step plan and
  runs under the gold-standard workflow once matter.js + chip-tool are
  available.
