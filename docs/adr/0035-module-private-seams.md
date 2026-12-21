# ADR 0035 — Module-private seams: one form, four groups public

- **Status**: Accepted (owner, 2026-12-05 and 2026-12-07; wave v0.36.0,
  PR B — the seams verdict, the four groups of its migration sketch step 5,
  and the owner's decision on the stored order of 2026-12-07)
- **Date**: 2026-12-07
- **Related**: [ADR 0002](./0002-im-opcode-dispatch-seam.md) (rejects a
  seam that needs type erasure, `:117-119`),
  [ADR 0003](./0003-sigma-resume-extraction.md) (rejects test-only seams
  in security-critical code), [ADR 0026](./0026-architecture-principles.md)
  (principle 12: `client/` below the roles),
  [ADR 0033](./0033-cluster-spec-split-vocabulary-and-server-runtime.md)
  (decision 6: the crossing helpers, amendment of 2026-12-07: the keep
  step public), [ADR 0036](./0036-the-server-contract.md) (the same wave's
  contract half)

The measurements come from `notes/review/seams-verdict.md`, read at
`cb0801c49` (main, 2026-12-05); the state after the wave is read at
`a76c59c1f`. Nothing in this ADR is a statement about matter.js or
connectedhomeip: a seam is the Go module's own answer to Go's visibility
levels (`notes/review/plan-pr-b.md` §1.6).

## Context

Go has two visibility levels: exported to every importer, or private to
one package. This module has packages that must reach another package's
behaviour without making it public API — test support
(`bridge/bridgetest`, `fabrictest`, `surface/surfacetest`), the node facade
reaching the bridge and the root servers, the generated-cluster runtime
reaching the vocabulary. The answer grew as `internal/*seam` packages: a
package variable a lower package installs from its `init`, read by a
higher one.

At `cb0801c49` there were **76** exported seam variables in 14 packages;
**61** erased a type of the implementing package to `any`, each with its
own "not a X" branch, and most callers asserted the result back
(`seams-verdict.md`, Corrections). Only one of the 76 broke a real import
cycle (`specseam.LeaveSessionTurn`: `bridge` depends on `cluster/camera`);
the other 75 broke visibility only. No ADR decided the pattern: ADR 0002's
"seam" is a testable gate and rejects type erasure, ADR 0003 rejects
test-only seams on a security path, the reasons lived in the package docs.

The verdict sorted the 76 into three classes: (a) 6 that need no seam at
all, (b) 21 through which production code in `node`, `client/handshake`
and the `cluster/*` servers reached behaviour an embedder composing
`bridge`, `secure/operational` or `cluster/specserver` directly could not
— a two-class API — and (c) 49 that are legitimately module-private
(test support, steps that must not be callable alone), but in a form the
compiler did not check.

## Decision

1. **A seam is module-private, never a production door.** What a
   package of this module needs from another in production, an embedder
   composing the same packages needs too: it is public API, typed, on the
   implementing package. A seam stays only where the reader is test
   support, the facade's own composition, or a step that must not be
   callable alone (`internal/sealseam`, `seams-verdict.md` `:116-119`).
2. **One form per seam, the compiler checks everything past one line.**
   - **Form R — one resolver per subject type.** The seam package
     declares a view typed over lower packages and one resolver
     `Of func(x any) View`; the implementer installs an unexported
     adapter. A subject of another type is a build defect and panics in
     the resolver; there is no `ok` result and no re-assertion at the
     caller (`internal/bridgeseam`, `internal/fabrictestseam` 12 → 3,
     `internal/dclseam`).
   - **Form V — asserted once.** The hook is held as `any` because the
     seam cannot name the implementer's type (the back-edge would close a
     cycle); the consumer asserts the full function type into an
     unexported typed variable once, at package init, so a mismatch fails
     the first test that links it (`internal/coreseam`, `exchangeseam`,
     `facadeseam`, `nodeseam`, `sessionseam`, `surfaceseam`, `vocabseam`,
     `controllerseam`).
   - **Typed** where the seam can name every type
     (`internal/sealseam`; `internal/deviceseam`, whose `ep any` is real
     polymorphism over endpoint kinds, `seams-verdict.md` `:84`).
   Each package doc states its form and the direction of its edge.
3. **The four (b) groups become public API.**
   - **Observers.** The facade's slots on the root servers become
     subscriptions, `On…(fn) (stop func())` on the server, built on
     `internal/observe` (panic contained per callback, registration
     order): `GeneralCommissioning.OnCommissioningComplete`,
     `OperationalCredentials.OnFabricRemoved` / `OnFabricUpdated` /
     `OnFabricLeaving`; the facade's own subscriber runs first and cannot
     be replaced. The local ACL write becomes one narrow, idempotent
     operation, `(*core.AccessControl).EnsureEntry(ctx, entry) (added
     bool, err error)` (owner decision B-O7): no callback runs under the
     AccessControl lock.
   - **Socket.** `udpseam` and the node's listener hooks give way to a
     factory, `bridge.Config.OpenListener` and `node.ClientConfig.OpenListener`,
     and `udp.NewFromConn` for a host-owned `PacketConn`.
   - **Establishing sessions.** `(*operational.Manager).OpenEstablishing(stake, …)`,
     `CompleteEstablishment(*Entry) bool` and
     `(*bridge.CaseAdapter).SetOnEstablishmentCompletion(fn)`, so a host on
     `bridge` and `secure/operational` without `node` builds the CASE
     responder; the behaviour is unchanged (`plan-pr-b.md` §1.1 states
     the reference lines the methods' docs carry).
   - **The specserver transaction.** `(*specserver.Server).Begin() *Tx`
     (`SetAttributes(origin, Patch)`, `MarkChanged`, `MarkQuietChanged`,
     `Commit`), the keep step `Server.SetAttributesKept` /
     `Tx.SetAttributesKept` (owner, 2026-12-07; ADR 0033 amendment) and
     the reaction around every store, `specserver.Config.AroundStore`
     (A78). `internal/specseam` is removed.
4. **The uncontentious (b) readers are plain methods.**
   `(*bridge.Bridge).CaseHandshakeLifetime()`,
   `(*bridge.Bridge).OperationalResolverAttached()` (owner decision
   B-O6), `(*bridge.CommissioningWindow).Snapshot()`,
   `(*operational.Manager).CloseEntry(*Entry) bool`,
   `exchange.SendOptions.OnTransmitted`.
5. **The one real cycle and the leaf helpers leave the seams.**
   `internal/sessionturn` (the session turn `cluster/camera` leaves) and
   `internal/dclguard` (the response-body bound and the "destination
   refused" sentinel) are shared internals, not seams; `internal/specbase`
   carries the module-internal map form of a patch (A69).

## Compared with the others and with before, the right cut

- **Than matter.js and connectedhomeip**: not a comparison of shape.
  The seam answers Go's two visibility levels, a question of this
  module's language (`plan-pr-b.md` §1.6: no reference share), and this
  ADR claims to mirror neither reference. What the decision takes from the
  module's own rule for the reference is the reader: the public API is
  designed for the unknown embedder of a general Matter implementation
  (CLAUDE.md, "Where the host's obligation begins"), so a door only the
  module's own facade can open is a defect of that API, not a detail.
- **Than before**: 76 seam variables, 61 type-erased, each with its own
  failure branch, become 36 in 13 packages at `a76c59c1f` (an AST count
  of the exported package variables of `internal/*seam`, test files
  excluded), of which the erased ones are asserted once or resolved once;
  no caller re-asserts a result, and no resolver has an `ok` result
  (`deviceseam.Attach` keeps its `ok`: false is "not a device", one of
  the endpoint kinds a node holds). Production code reaches nothing an embedder cannot: the
  establishing-session install, the observers, the socket and the
  transaction are public and documented. `udpseam` and `specseam` are
  gone.
- **The cut**: a seam's reader is test support, the facade's composition
  or a step that must not stand alone; every other need is an exported
  method on the implementing package. The alternative the verdict
  weighed — a sealed public method taking an internal token type — gives
  full typing but puts uncallable methods into every public godoc, which
  the architecture standard excludes (`seams-verdict.md`,
  Recommendation 5).

## Consequences

- `README.md` §API stability lists `internal/sessionturn`,
  `internal/dclguard`, `internal/specbase`, `internal/observe` and
  `internal/serverlife` among the shared internals and no longer names
  `specseam` or `udpseam`; `script/docscheck` holds the list to the tree,
  `script/archcheck/layers.json` the layers.
- The public additions and removals are breaks or additions in
  `CHANGELOG.md` (wave v0.36.0), each with its migration.
- `notes/review/2026-11-13/phase-6a-register.md` decision 160
  (`CloseEntry` inside the seam) is reversed by decision 4.
- A new seam is reviewed against decision 1 first: a production reader
  that an embedder would need makes it public API instead.
- Remaining (c) seams carry their form in their package doc; a form
  change is internal and needs no CHANGELOG line.
