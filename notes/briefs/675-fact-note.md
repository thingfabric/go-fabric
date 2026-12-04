# Fact note: #675 / #554 — `CommissionTimeout` against matter.js

For the `by_design.md` entry. matter.js read at `db91886cb` (= `parity/schema.json`
`matter.sourceCommit`; the checkout's HEAD). go-fabric read in the working tree
of `feat/674-675-v0.34` (uncommitted #675 changes on `814af194a`). Paths below
without a prefix are under `../matter.js/packages/`.

## (1) No overall deadline — confirmed, citation holds

- `CommissioningController.commissionNode` is `matter.js/src/CommissioningController.ts:465-511`
  at the pin: no timer, no signal of its own; it awaits `controller.commission`
  (`:494`) and then the paired node (`:496-508`). The existing citation
  "`:465-511` at db021da0" is also right for the pin: the file differs between
  db021da0 and db91886cb in line 199 only (`git diff -U0`), and the function
  starts at `:465` in both. It may be re-stamped `db91886c` unchanged.
- `MatterController.commission` (`matter.js/src/MatterController.ts:512-`) sets
  none either; it passes the caller's `abort` on (`:563`).
- `CommissioningClient.commission` (`node/src/behavior/system/commissioning/CommissioningClient.ts:218-378`):
  none. Its `timeout` option is the PASE budget only — "Overall wall-clock
  budget for PASE establishment. Defaults to 30 seconds" (`:1299-1303`;
  `protocol/src/peer/ControllerCommissioner.ts:146-150`, default at `:282`,
  handed to `#establishPaseFromCandidates` at `:290-292`).
- The only other bound is the operational reconnect:
  `caseConnectionTimeout`, default `DEFAULT_CASE_CONNECTION_TIMEOUT = Seconds(255)`
  (`ControllerCommissioner.ts:108-125`).
- What a caller has instead is `abort?: AbortSignal`
  (`CommissioningClient.ts:1278-1287`, `ControllerCommissioner.ts:152-161`):
  the mechanism of a bound, without the option.

## (2) `CANCELED_EXPIRY_WAIT` and `#commitStarted`

All in `protocol/src/peer/ControllerCommissioningFlow.ts` at the pin:

- `const CANCELED_EXPIRY_WAIT = Seconds(2)` — `:323` (doc `:319-322`).
- Used in `#expireFailsafe`: the timer starts when the cancel arrives, also
  while it waits (`:1166-1173`; doc `:1147-1149`).
- `#commitStarted = false` — `:357`.
- `#requestAbort` returns `undefined` once it is set — `:557-559`.
- Set as the first statement of `#completeCommissioning` — `:2176`.
- A cancel decides the outcome of a failed step, also one that arrived during
  the cleanup: `:458`, `:480-486` (`throw asError(cancel.reason)`).

go-fabric's citations of these (`controller/commissioner/flow.go:49-58`,
`:377-390`, `:1553-1562`) match the pin.

## (3) After the commit the caller's cancel reaches nothing — including the node's start

- The signal goes into the commissioner's options only
  (`CommissioningClient.ts:308`); after `commissioner.commission` returns
  (`:338`) nothing reads it.
- State is committed (`:364`), `commissioned` emitted (`:373`), then
  `await node.start()` with no argument (`:375`).
- The start runs the initial read: `NetworkClient` reads a newly commissioned
  peer "before returning from startup" (`node/src/behavior/system/network/NetworkClient.ts:570-576`,
  `:144-153`); `#initializeState` takes no signal (`:304-317`).
- Stated contract: "Once CommissioningComplete is being sent the commissioning
  runs to its end" (`CommissioningClient.ts:1282`).
- An error of that read does surface from the commissioning call
  (`NetworkClient.ts:144-146`), with the node already commissioned — which
  `Registry.Commission`'s doc mirrors (`controller/client/fabricops.go:204-206`).

So in matter.js a caller's cancel after the commit ends neither the flow nor
the start/initial read.

## Verdicts

**Ordinary `by_design` entry, not an Ahead-of-matter.js row.** matter.js
models this path and implements the behaviour the option triggers (cancel →
fail-safe expiry with the 2 s wait → commit cut-off); what it lacks is a
duration option, and a caller gets the same from its `abort` signal. There is
no marker line "showing the gap" — the register needs one (`CLAUDE.md`
workflow step 5), and an absence in `commissionNode` is not a declined
feature. The entry records: the option is this module's (matter.js: `abort`
only, `:465-511` sets no deadline); its end is carried as a caller's cancel
and therefore mirrors (2); #554 (`PairOptions.CommissionTimeout`) and #675
(`CommissionOptions.CommissionTimeout`) are one implementation
(`internal/commissionbound/commissionbound.go:32-44`). Nearest existing entry
for placement: `BD-Matter-Commissioner-GivenUpPASEDisarmed`
(`notes/parity/by_design.md:7596`), which already cites `:323`.

**The bound should not reach the node's start.** Measured against (3), the
bounded ctx flowing into `n.Start(ctx)` (`fabricops.go:216-218`, `:295`) is a
difference from matter.js, and it contradicts the field's own doc: "once
CommissioningComplete was sent it no longer ends the commissioning … which a
ctx deadline would" (`fabricops.go:174-176`; `controller/controller.go:1151-1152`).
`TestRegistryCommissionTimeoutPastTheCommit`'s measurement (commissioned, yet
`context deadline exceeded`) is that contradiction observed. Mirror: the bound
covers PASE through the flow; the start gets the caller's ctx. Then "from PASE
to the node's start" (`fabricops.go:169-170`, `controller.go:1143-1144`) must
be reworded — the bound ends at CommissioningComplete. If the current
behaviour is kept instead, it is a second, deliberate divergence and needs its
own sentence and reason in the entry.

**Separate, not decided here:** the *caller's own* ctx also reaches
`n.Start` (`fabricops.go:295`), where matter.js's `abort` does not (3). That
predates #675 as far as the diff shows (the #675 diff of `fabricops.go` does
not touch that line); whether `by_design.md` already records it was not
checked beyond a grep for `CommissionTimeout`, `#554`, `commit cut-off` and
`commitStarted` (no entry found for those terms; `:3842` and `:7624` are the
only hits near the topic).

## Unverified

- `controller/controller.go`'s Pair path beyond `:1138-1160` (that it shares
  the start behaviour is the coordinator's statement, not read here).
- `MatterController.ts` beyond `:505-575`; `Peers.commission` (`node/client/Peers.ts`).
- Whether `node.start()` awaits `NetworkClient` startup in every
  configuration: taken from the doc comment `NetworkClient.ts:570-576`, the
  call chain from `ClientNode.start` was not traced.
- connectedhomeip: not read.
