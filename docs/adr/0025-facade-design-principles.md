# ADR 0025 — Design principles of the facade

- **Status**: Accepted (2026-10-20; concept v6, owner decisions of the same day)
- **Date**: 2026-10-20
- **Related**: [ADR 0018 — the device layer and the node facade](./0018-device-layer-and-node-facade.md),
  [ADR 0016 — device type validation](./0016-device-type-validation.md),
  [ADR 0014 — transitions optional per endpoint](./0014-transitions-optional-per-endpoint.md),
  [concept v6](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v6-embedding-layer.md),
  `README.md` §API stability, `docs/guides/concurrency.md`,
  `notes/parity/by_design.md` (`BD-Matter-Node-ObserversSynchronous`)

## Context

Milestone 4 of the roadmap sets a goal about embedding, not about Matter
semantics: simpler to embed and operate, with the same Matter
semantics. The semantics have a gold standard (matter.js at the pin) and
guards that hold it. The embedding has had none: ADR 0018 named the three
packages (`node/`, `device/`, `contract/`) and a target shape, `README.md`
the deprecation window, `CLAUDE.md` the stdlib-only rule for `contract/`,
and the rest lived in reviews. Phase 20 builds the facade out (the routes
for every symbol a host reaches below `node/`, the generated typed cluster
layer, the declaration form of the device kit, the apidiff guard), and the
owner set the standard it is built to on 2026-10-20:

> The facade is the developer's view of go-fabric. Everything that happens
> behind it must work, but the facade is the representation to the
> outside. Convenience is no standard: the internal code is held to the
> same architectural and stylistic bar.

This ADR writes that standard down as principles a review can check, so
that a wave is judged against them before it merges, and an architecture
review at the two gates of phase 20 (after the facade and typed-layer
waves, before the declaration; and before `v0.10.0`) has a list to judge
by. matter.js is not the reference here: its host surface is behaviors,
agents and transactions, which this module deliberately does not ask of a
host (`BD-Matter-Node-ObserversSynchronous` and the behaviour-layer row of
the comparison record the idiom translation).

## Decision

The facade is `node/`, `device/`, `contract/`, the generated typed cluster
packages under `cluster/spec/<cluster>/` as reached through `device/`, and
on the controller side `controller/` (every public surface a host program
reaches; the controller's is reviewed against this ADR in milestone 5, the
second gate of phase 20 already includes it). Twelve principles, each
checkable:

1. **The facade is the product.** A facade change is judged as API design,
   not as plumbing: what a host reads in `go doc ./node ./device
   ./contract` is the deliverable, and the docs start there.
2. **One shape.** One typed hull for every cluster server (`Get`, `Set`,
   `OnChanged`, typed command handlers, typed events), whatever server
   stands behind it; one declaration form for a device, in code and as
   data; one lifecycle (add, reachable, rename, replace, remove); one
   error style. A second form for a special case is a defect, not an
   option.
3. **No leaked types.** Every type in a facade signature belongs to the
   facade: its own type, or an alias the facade owns and documents. A
   lower package's type reaches a host only through the advanced seams.
4. **Advanced seams are not the facade.** What stays public below the
   facade (`bridge`, `endpoint`, `store`, `mdns`, `groups`, `secure/*`,
   `im/subscription`, `diagevent`) is listed in
   `docs/guides/advanced-seams.md` with what it gives, when a host needs
   it and what it costs. It is public API under the same deprecation
   window as the facade (owner, 2026-10-20) — without the product claim:
   the docs lead to the facade first.
5. **Vocabulary.** What the Matter specification names keeps its name
   (cluster, attribute, command, event, fabric, endpoint, device type,
   commissioning window); what the host decides is named from the host's
   side (device, name, reachable, stable key). matter.js's internal terms
   (behavior, agent, transaction, backing) do not appear in the facade
   (owner, 2026-10-20). A host reads the facade without the matter.js
   source; `// Mirrors` comments are for maintainers.
6. **Semantics from matter.js, embedding from these principles.** A facade
   decision never changes what is on the wire; where a convenient facade
   would, the wire wins and the divergence is a `by_design` entry with
   its citation (the parity contract is unchanged by this ADR).
7. **Errors are values.** Sentinel errors compared with `errors.Is`,
   typed errors for structured outcomes (`ConformanceError` and its
   violations), wrapped with the operation that failed; never a string a
   host must parse, never a status code a host must know Matter to read.
8. **Callbacks run inline, with an asynchronous option.** Observers,
   `OnChanged` and handlers run on the event's goroutine, before the
   response, as matter.js emits them and as `docs/guides/concurrency.md`
   documents; a host that may block chooses the queued variant the facade
   offers (`…Async`) rather than the facade guessing (owner, 2026-10-20).
   The rule is one sentence in the docs and the same for every callback.
9. **Every break is announced before it ships.** The apidiff guard
   compares the public API with the last tag and fails unless
   `CHANGELOG.md` `[Unreleased]` names the identifier under `Changed`,
   `Removed` or `Deprecated` (or names the entry as a parity correction or
   a security fix, the two bypasses of `README.md`); the deprecation
   window of `README.md` applies as written.
10. **The same bar inside.** The code behind the facade — the generator
    templates, the hulls, the routes, the mounting — is held to the same
    architectural and stylistic standard. "It was simpler" is not a
    reason for a second form, a leaked type or a shortcut; a clean form
    that needs a small refactor gets the refactor, named in the report.
11. **Provable without hardware.** Every facade feature has a `fabrictest`
    proof (an in-process controller commissions a node of the facade and
    observes it), and a host can test its own device mapping the same
    way; chip-tool and the certification families remain the device-side
    guard, not the facade's only proof.
12. **Few dependencies, one binary.** The module builds with
    `CGO_ENABLED=0` into a static binary; a module or tool dependency is
    a decision (licence, `THIRD-PARTY-NOTICES.md`), never a convenience,
    and `go.mod`'s direct list is the record.

**How the principles are enforced.** Every pull request that touches a
facade package names, in its report's Decisions section, which principle
a non-obvious choice follows. The architecture review at a gate is a
report under `notes/briefs/reports/` with one section per principle and a
finding per violation; findings are fixed in their own wave before the
next facade wave starts. One of the gate's readers is an agent without
prior context that receives only `go doc` of the facade and the docs and
is asked to write a bridge: what it stumbles over is a finding against
principle 1 or 5.

## Consequences

- A review has a list; "well, it works" stops being an argument for a
  facade shape, and "it was simpler" stops being one for an internal one.
- The generated typed layer is held to one hull over every server
  (principle 2), which costs a generalisation of the generator in phase 20
  rather than a special case per self-held server.
- The seams page becomes part of the public documentation, and apidiff
  watches the seams as it watches the facade (principle 4, 9).
- A principle that proves wrong is changed here, with the date and the
  reason, not worked around in a wave.

## Amendment of 2026-12-07 — principle 3 is a checked rule, principle 8 holds below the facade

Wave v0.36.0, review findings E1 and E20, owner decision C-O3.

- **Principle 3, sharpened.** An exported alias of another package's type
  exists only in the four packages that own a role's vocabulary — `node`,
  `controller`, and beside them `device` (the product package, principle
  1) and `controller/client`; everywhere else a type has one name, the
  declaring package's, and the lower packages' forwarding aliases are
  removed. A signature of `node` or `controller` names only the facade's
  vocabulary — `node/...`, `controller`, `controller/client`,
  `device/...`, `contract`, `datatype`, `cluster/spec/...` — and a lower
  type, an advanced seam's included, reaches it under a name the facade
  owns. `script/archcheck` holds both (`layers.json` `aliases` and
  `facade_signatures`, no exceptions); value re-exports (`var Err… =`,
  `const`) are not held by it — sentinel re-exports are principle 7's.
  Since #722 a third entry, `value_reexports`, holds them: a constant or
  variable that only renames another package's value lives in `node`,
  `controller` or `controller/client`, or is an exception with its reason.
- **Principle 8, below the facade.** The callback rule is the same for
  every observer of the module, not only the facade's: an observer is
  registered with `On…(fn) (stop func())`, may be added by several
  parties, runs in registration order and is removed by its `stop`; a
  panic in one is contained and logged and the others run
  (`internal/observe`). The root servers (`GeneralCommissioning`,
  `OperationalCredentials`), `secure/operational.Manager`'s session-close
  observers, `controller/client`, `client/exchange`, `client/peer`,
  `controller.SoftwareUpdates` and `cluster.AttributeChanges` follow it; a single replaceable slot or a
  `Hooks` struct fixed at construction is a defect under principle 2.
  The containment of a panic is the module's own rule
  (`docs/guides/concurrency.md`), not a statement about how matter.js
  handles an observer's error.

## Amendment of 2026-12-09 — the deprecation window is suspended until `v1.0.0`

PR D, review K8. Principles 4 and 9 name the deprecation window as if it
were in force: the advanced seams are public API "under the same
deprecation window as the facade", and "the deprecation window of
`README.md` applies as written". Since the owner's decision of 2026-12-04
(`README.md` §The deprecation window, "Suspended until `v1.0.0`") it does
not apply before `v1.0.0`: a replaced identifier of the facade or of an
advanced seam is removed in the release that replaces it, without a
`Deprecated:` paragraph or a forwarding name, and announced under
`### Changed` or `### Removed` with its migration. The rest of both
principles stands: the seams are public API that apidiff watches like the
facade, and no break ships unannounced — `script/apidiff -check` reads the
`Changed`, `Removed` and `Deprecated` sections of `[Unreleased]`
(`script/apidiff/check.go`). From `v1.0.0` both sentences apply as written.
