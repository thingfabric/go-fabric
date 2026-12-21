# Brief: #834 — the controller's link operation (Binding + ACL grant)

Branch `feature/834-link-operation` from `main` at 232c42c3d. Facts: `notes/reads/2026-12-21-834-link-fact.md`
(F1–F6; matter.js effbe2151, chip 6170af84 via `git -C ../connectedhomeip show`). An addition, no break, no
release. One implementing agent (Opus), units in order, no attribution trailer; every reference sentence in
code, `by_design.md` and docs comes from the fact note.

## Shape (D1, D2)

```go
package link // controller/link
type Endpoint struct{ Node datatype.NodeID; Endpoint datatype.EndpointNumber }
type Target   struct{ Endpoint; Clusters []datatype.ClusterID; AllClusters bool }
type Request  struct{ Source Endpoint; Targets []Target }
type Link     struct{ Source, Target Endpoint; Cluster *datatype.ClusterID } // nil: cluster-less
type State    struct{ Bindings []bindingdef.TargetStruct; ACL map[datatype.NodeID]NodeACL }
type NodeACL  struct{ Entries []acldef.AccessControlEntryStruct; Limits Limits }
func Plan(State, Request) (Plan, error)             // pure; Plan carries both diffs and the new lists
func PlanRemoval(State, Link) (Plan, error)         // pure
func Evaluate(State, source Endpoint) []Finding     // pure; Covered | Missing | Orphan | Skipped(group)
func (o *Operator) Read(ctx, source Endpoint, targets ...datatype.NodeID) (State, error)
func (o *Operator) Apply(ctx, Plan, func(Step)) (Result, error)
func (o *Operator) Remove(ctx, Link, func(Step)) (Result, error)
```

`link.New(Config{Nodes func(datatype.NodeID) (*client.Node, bool)})`; the facade adds
`Controller.Links() *Links` with `Links = link.Operator` in `controller/facade_types.go`, as `Groups` (`:53`).

## Units

- **U1 `internal/aclrule`** — the covering rule, moved out of `endpoint/dispatcher.go` (`aclSubjectMatches`
  `:2088`, `aclTargetMatches` `:2225`, `privilegeSet`/`grantedBy`/`grants` `:2246-2276`) onto
  `contract.ACLEntry`, the device-type lookup a `func(datatype.DeviceTypeID) bool`. `CheckACL` and
  `checkGroupACL` call it; no behaviour change, the existing ACL tests of `endpoint/` stay untouched and
  green, comments and citations move with the code (the citation guard of `make ci-net`); `make reachability`.
- **U2 `controller/link`, pure** — types, `Plan`, `PlanRemoval`, `Evaluate`, refusals. Tests (issue
  §Acceptance, no network): Administer and foreign entries unchanged in every field of the generated
  struct including `AuxiliaryType`, FabricIndex apart (`reflect.DeepEqual` per entry); a second link from
  one source extends its entry; target overflow adds an entry; full `AccessControlEntriesPerFabric`
  refused; create-then-remove restores both lists exactly; a grant another link needs stays; idempotence;
  covering: View/ProxyView no, Operate/Manage/Administer yes, wildcard subjects and targets yes, a
  multi-subject entry yes; no entry is ever planned with empty Targets.
- **U3 `controller/link`, applier** — `Operator`, `Read`, `Apply`, `Remove`, rollback, steps, `Controller.Links()`.
  Tests on a `fabrictest` site with two device nodes: ACL written before Binding; a Binding write failing
  after the ACL write → list restored, result names what stands; a DataVersion mismatch re-plans once, a
  second fails; `ErrStalePlan`; an ICD source reports the wait step and ends on cancel; `ErrBindingTableFull`.
- **U4 consumers of the operation and the records** — `examples/reference-controller/cli/bind.go` unicast
  path through `Links()` (`--group` keeps `bindGroup`); `docs/guides/linking.md` + `mkdocs.yml`, a pointer in
  `docs/getting-started/controller.md`; `docs/reference/software-map.md` row; `CHANGELOG.md` `### Added`
  (package, facade method) and `### Changed` (the CLI's `bind`: ACL first, no duplicate entry, rollback);
  `by_design.md` *Ahead of matter.js* row: marker file `packages/node/src/behaviors/binding/BindingServer.ts`,
  presence marker `"Reads, writes, and invocations may be rejected by the peer; handle errors at"`, source
  followed chip `ContentAppPlatform.cpp:668-853` (F6), plus the entry; `make ahead-check`.
- Guards: `make ci`, `make ci-net` before the pull request. Skipped: the chip-tool fixture run (the daemon's
  composition does not move). Parity tests: none to port for the compound (F6); U1 keeps its parity cases.

## Decisions (choice — why it is the best architecture — cost of reversing)

- **D1 Package: `controller/link`, not `controller/client`.** `client` is the image of *one* node; a link
  is a policy over two clusters on several nodes. Its own package keeps the pure planner importable without
  a session, as `controller/camera`, `softwareupdate`, `topology`. Better than before (an example nobody can
  import) and than matter.js/chip (F6: none; chip's is device-local). Cut: the module owns the rule, the UI
  wording and flow, the host nothing. Reversal: a package move before v1.0.
- **D2 Pure core, thin applier; the written diff is the approved diff.** `Plan`/`Evaluate` take a `State`
  value; `Apply` runs each write through `client.UpdateFabricScopedList`, recomputes inside the callback on
  the fresh read and writes only when the fresh diff equals the plan's, else `ErrStalePlan`; on
  `DATA_VERSION_MISMATCH` once more, then the error. A grant the caller did not see is never written.
- **D3 Entry shape: one Operate/CASE entry per source node on each target node** (`Subjects=[source]`),
  targets the links' (endpoint[, cluster]) pairs; a further entry only past `TargetsPerAccessControlEntry`.
  chip's `ManageClientAccess` chose the same (F6, `:708-713`). *Editable* means exactly: Operate, CASE, one
  subject = the source, no `AuxiliaryType`, every target with an endpoint and without a device type.
  Everything else round-trips untouched. Reversal: a migration of written entries — expensive after release.
- **D4 One covering rule, shared with the device side (U1).** `Evaluate` and the device's `CheckACL` call
  `internal/aclrule`, so health cannot disagree with what a go-fabric device enforces. CAT subjects and
  device-type targets cover only when `State` carries the source's CATs and the endpoint's device types —
  absent input is "not covered", never a guess. A grant the operation does not edit still covers (issue
  4). The alternative, a copy in `link` held by a cross-test, drifts. Reversal: cheap.
- **D5 Removal** as issue 5: keep the pairs the remaining bindings need, drop the rest, delete an entry whose
  targets would become empty (F1: empty = whole node). A manual grant of the editable shape for the same pair
  goes with the link — stated in the guide and the godoc.
- **D6 Limits are read, never assumed.** `Read` fetches 0x0002–0x0004 with the ACL; a target that does not
  report them is `ErrLimitsUnknown`, not the specification minimum. Binding has no attribute (F3): its write's
  `ResourceExhausted` is `ErrBindingTableFull`; the ACL write's, despite the pre-check, `ErrACLFull`.
- **D7 Rollback** (see the wizard): after a failed Binding write the source's list is **re-read** (F4:
  its state is not known) and, when it differs from the pre-image, the pre-image is written back,
  conditional. The ACL targets this apply added — its own diff, never re-derived — are then withdrawn, each
  only while its entry still has the editable shape. `*ApplyError{Stage, Node, Err, Binding:
  Unchanged|Restored|Partial|Unknown, Grants []GrantOutcome}`.
- **D8 ICD.** The bound is the caller's `client.WithICDAwaitTimeout` on `ctx`; `Apply` emits `StepAwaitWake`
  before a write to a node whose `ICD().Wakefulness().RequiresAwait()`; a SIT source needs none (F5).
- **D9 Unicast only by type.** `Target` cannot name a group, so `Plan` has nothing to refuse — stronger
  than the issue's typed error; group bindings on the source round-trip unchanged and `Evaluate` reports
  them `Skipped`. Source node = target node: refused at first (`ErrSameNode`), reversed by A17 after the
  read against the references — a binding and no grant.
- **D10 Cluster-less binding: explicit, and granted as it reads.** `Target.AllClusters` plans a binding
  without a cluster and an endpoint-wide target (`Cluster` null) — the scope the binding states, the form
  chip writes (F6), today's `bind.go:104-106`. Empty `Clusters` without it is refused (`ErrNoClusters`): the
  zero value never yields the widest grant; the UI's default names the clusters from ClientList. Expanding
  to ClientList ∩ ServerList was rejected: binding and grant would differ in scope and go stale with a
  firmware update. Kept because of F3's chip validation. `Covered` only by an endpoint-wide or wider grant.
- **D11 Errors.** Sentinels for `errors.Is` (`ErrStalePlan`, `ErrACLEntriesExhausted`, `ErrLimitsUnknown`,
  `ErrBindingTableFull`, `ErrACLFull`, `ErrNoClusters`, `ErrUnknownNode`; `ErrSameNode` removed by A17), wrapped by `*Refusal{Node,
  Needed, Limit}` at plan time and `*ApplyError` at apply time; the device's status stays reachable (`errors.As`).
- **D12 Order** as issue 2 and chip (F6): grants on every target, then the Binding; removal reversed.

Security path: the operation writes ACLs. No decision loosens a property or diverges from a reference:
only Operate/CASE single-subject entries are written, no Administer or foreign entry is touched, no empty
targets, no unseen diff. U1 moves the device's access decision unchanged; D10's endpoint-wide grant
exists today and becomes opt-in.

## Review before the pull request, consumers

Fable, bounded: U1's diff against `endpoint/dispatcher.go` at 232c42c3d (moved, not changed) with F1's
lines; the editable-entry predicate and the never-empty-targets path; the rollback's withdrawal condition;
every reference sentence in the guide and the `by_design` entry against the fact note. Consumers: no
identifier changes; go-fabric-ui#161 builds on `Controller.Links()`; the grep over the four names the commits.

## Angenommene Entscheidungen

(Coordinator: D1–D6, D8–D12 in the plan's form, plus what the implementation decides on the way.)

Taken by the implementing agent (question — options — choice — reason — cost of reversing):

- **A1 Name of the planner.** Go forbids a function and a type both named `Plan`. — `PlanLinks`/`Plan`, `NewPlan`, `Plan`/`Changes`. — `PlanLinks(State, Request) (Plan, error)` beside `PlanRemoval`. — Symmetric verbs, the value keeps the noun. — A rename before v1.0.
- **A2 State carries every endpoint's Binding.** — the source endpoint's list only (brief shape), or all endpoints of the source node. — `State.Bindings map[EndpointNumber][]TargetStruct`, `Read` reads Binding on the wildcard endpoint. — The grant's subject is the node: removal and `Orphan` would otherwise drop a grant another endpoint's binding needs. — Cheap (type change before v1.0).
- **A3 A target the State did not read.** — `Missing`, `Skipped`, a kind of its own. — `Unread`. — Missing would claim a fact not measured (global rule: report what is measured). — Cheap.
- **A4 `AllClusters` together with `Clusters`.** — take one, or refuse. — Refused, `ErrConflictingClusters`. — Ambiguous input on a security path is refused, not resolved. — Cheap.
- **A5 Unknown limits.** — refuse at Read, or at plan time only where a write is needed. — Zero `Limits` is "not reported"; `ErrLimitsUnknown` only when the node's ACL must change. — A covered link needs no limit; `Evaluate` works on such a node. — Cheap.
- **A6 Binding identity.** — a cluster-less binding satisfies a cluster link, or exact match. — Exact field match (Node, Group, Endpoint, Cluster). A grant, by contrast, covers by the ACL rule (an endpoint-wide grant covers a cluster link). — The Binding names what the client sends on; the ACL is what the target allows. — Cheap.
- **A7 Removal of a wider target.** — drop the link's target always, or only while the remaining links stay covered. — Only while every pair still bound toward the node stays covered without it (an endpoint-wide target that also covers a later OnOff link stays). — Removal must never break a remaining link. — Cheap.
- **A8 Withdrawal scope (extends O1).** — only after a Binding failure, or after any failed creation. — After any failure of a creation, on the nodes whose write went out; a write refused before it went out (stale diff, failed read, refusal) is not withdrawn and its grants are not listed. — O1's reason (no unused grant outlives a failed operation) holds for an ACL-stage failure too; withdrawing a grant this apply did not write would remove someone else's. — Cheap.
- **A9 Rollback context.** — the caller's ctx, or ctx without cancellation and a bound. — `context.WithoutCancel(ctx)` bounded by `Config.RollbackTimeout` (default `DefaultRollbackTimeout`, 30 s). — A cancelled apply must still withdraw what it wrote; context values (the ICD bound) carry over. — Cheap.
- **A10 `StepAwaitWake` condition.** — `RequiresAwait()` (brief), or `RequiresAwait() && !Awake()`. — The latter, the condition `HoldUntilICDPeerAwake` waits on. — An awake LIT peer is sent to at once; reporting a wait would be false. — Cheap.
- **A11 Failed ACL write of a removal.** — re-add the Binding, or leave it removed. — Left removed (`BindingWritten`), the remaining grants listed `Stands: true`. — A grant without a binding is harmless and `Evaluate` reports it `Orphan`; re-adding is a second write that can fail. — Cheap.
- **A12 When a failed Binding write is re-read.** — always, or only when the write went out. — Only when the recompute passed and the write was sent; a DATA_VERSION_MISMATCH counts as nothing written (the REPLACE is refused and its ADDs carry its status, `client/interaction/write.go:89-94`). — No needless read of a sleeping source. — Cheap.
- **A13 The reference CLI's same-node bind.** — keep the old path for it, or follow D9. — Follows D9: `bind <n> <ep> --to <n>/…` on one node is refused (`link.ErrSameNode`); `examples/reference-controller/cli/main_test.go` now asserts the refusal and no longer exercises a successful unicast bind (its harness is one node). — One rule for CLI and hosts. **Superseded by A17:** the CLI's same-node bind succeeds again, with no grant. — Cheap.
- **A14 Read and the client's cached versions.** — default read, or `IncludeKnownVersions`. — `IncludeKnownVersions: true`, as `UpdateFabricScopedList` reads. — A known DataVersion must not let the peer omit the list. — Cheap.
- **A15 Facade node lookup.** — scan `Nodes()`, or `Registry.GetByAddress(Fabric.AddressOf(id))`. — The latter, the CLI's existing lookup (`examples/reference-controller/cli/stack.go:330`). — The existing caller is the specification. — Cheap.
- **A16 ICD test.** — a real LIT device on a fake clock, or a seam on the await check. — The seam (`export_test.go` `SetAwaits`); the hold itself is client's and tested there. — The operation's contract is the step and the cancel. **Open:** no end-to-end LIT run of `Apply`. — Cheap.
- **A17 Same-node link (D9 reversed, coordinator 2026-12-21).** — keep refusing (`ErrSameNode`, recorded as a gap), or support it. — Supported, Binding only: `PlanLinks`/`PlanRemoval` plan the binding and no ACL change for `Target.Node == Source.Node` and need no `State.ACL` for it (`Read` still reads a node it is asked for); `Evaluate` reports the binding `Local` and never judges an `Orphan` on the source's own node; `ErrSameNode` removed (new on this branch, unreleased). — matter.js decides (authority 1): it dispatches a self-binding locally without CASE (`BindingManager.ts:258`, `:267-280`, `:306-311`, `#isOurNode` `:629-634`; `BindingServer.ts:44-46`), go-fabric's device mirrors it (`binding/resolve.go:94-96`); no session, so no subject a grant could name (`notes/reads/2026-12-21-834-link-textread.md` §D). A chip-style source that sends a self-binding over CASE is not granted (guide, `by_design.md`). The CLI's `bind --to` onto its own node works again and its test exercises the unicast success path. — Cheap (an error value and a kind before v1.0).
- **A18 Removal of a link whose binding is absent.** — skip the ACL drop when `RemovedBindings` is empty, or drop all the same. — Drop all the same: a grant of the operation's shape for the pair that no remaining binding needs goes, so `Remove` clears the `Orphan` `Evaluate` reports; documented on `PlanRemoval` and in the guide. — The grant serves no link either way, and the evaluation would otherwise name a debris no operation removes. — Cheap.

## Owner wizard — one critical decision

**W1 (D7): what stands on the target after the Binding write failed.** Critical: it decides which grants
remain on a security path, and the recommendation departs from the issue's wording ("offer to undo").
1. **Recommended: withdraw automatically.** `Apply` removes exactly the targets it added and reports it; an
   unused grant does not outlive a failed operation (least privilege, one shape). A retry is one idempotent `Apply`.
2. As the issue: leave them, name them in the result, the caller calls `Undo`. Cheaper to retry when the
   source was only asleep; leaves an unused Operate grant when the caller never follows up.
Best architecture: 1. Reversing later changes the default of an operation hosts rely on — a break.

## Owner-Entscheidungen

- **O1 (W1/D7), 2026-12-21:** "Automatisch zurückziehen (Recommended)" — after a failed Binding write,
  `Apply` withdraws exactly the ACL targets it added and reports it; no `Undo` offer.
