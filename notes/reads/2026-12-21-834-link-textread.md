# Text read: #834 link operation — refactor, grant paths, reference sentences, D9

Fable, 2026-12-21. Branch `feature/834-link-operation` at `e45316e88`; matter.js `effbe2151` (HEAD verified);
connectedhomeip `6170af84` (`git show`). **M** read at the pin, **I** inferred, **U** unverified.

## A. `25ff15df4` — `CheckACL` after the move: OK, no semantic change
- M mechanical diff of the removed dispatcher lines against `internal/aclrule/aclrule.go` (comments stripped, the
  five renames applied): identical except (1) the per-entry chain, now `CASEGrant` — AuthMode, subjects, targets,
  privilege in the old order, `return 0` for `continue`; (2) `endpointHasDeviceType(ep, …)` behind the closure
  `hasDeviceTypeOn(ep)`, still called only for a device-type target, nil `ep` still false. CAT constants and
  `matchesCATSubject`, empty subjects/targets = wildcard, `GrantedBy`, `Grants` are byte-identical.
- M `checkGroupACL` keeps its own subject test and `aclTargetMatches` (now a wrapper); PASE branch untouched.

## B. Grant paths: no widening, no empty Targets, no foreign withdrawal — OK, three notes
- M written targets come only from `pair.target()` (`plan.go:44-52`, endpoint always set, device type null); they
  go into an `editable` entry (`:408`) or a new Operate/CASE/`[source]` entry with one target (`:415-418`).
- M empty Targets: `editable` refuses null/empty (`:289`); `withoutTarget` deletes the emptied entry (`:458-460`);
  no other path builds an entry. Non-editable entries pass through as read.
- M `withdrawOn` (`operator.go:517-531`) removes only `np.Added`, exact target (`pair.is`), only from editable
  entries of the source; `Apply` passes only nodes whose write went out (`:282-286`, `:293`). `granted` only reports.
- I why "exact" is "its own": a pair is added only when uncovered on the fresh read (`plan.go:393`, recomputed
  `operator.go:402-406`), and an editable entry holding the exact target would have covered it.
- Note 1 (residual, document): a same-shape target another admin writes between the apply's write and its
  withdrawal is withdrawn too — the guide's "ACL entries carry no owner" sentence (`linking.md:121`) covers
  removal only; add it to §Order, conditions and rollback.
- Note 2 (low, safe side): `dropGrants` (`plan.go:437`) blocks a drop when any `keep` pair is uncovered in the
  candidate — also one uncovered before. A `Missing` sibling link keeps an unneeded grant standing; test
  `covered(out, k) && !covered(candidate, k)` instead.
- Note 3 (low, availability): a removal's `keep` is the plan-time State; a binding to the same pair added on
  another endpoint between `Read` and the ACL write is not seen, and its grant goes. No widening.

## C. Reference sentences
- `controller/link/doc.go:39-42`: OK (F6). `linking.md:47-49` (ManageClientAccess quote): OK — M `ContentAppPlatform.cpp:705` one subject, `:708-712`
  "This organization was selected to make it easy to remove access (single ACL removal)".
- `linking.md:55-57` correction: "an entry of any shape that names the source" → "a **CASE** entry of any shape
  that names the source" (`aclrule.CASEGrant`; chip `AccessControl.cpp:452`).
- `linking.md:64-66`, `:86-87`: OK — M endpoint-only target `:773-774` with a cluster-less binding `:780`;
  `CreateEntry` `:843` before `WriteAttribute` `:851`.
- `linking.md:110-111` ("matter.js holds only for a LIT peer"): OK — M `IcdClient.ts:170`, `:784`;
  `ClientNodeInteraction.ts:329-331`.
- `linking.md:127-134` §Compared and `software-map.md:77`, `:251`: OK (F6; `BindingServer.ts:113-115`).
- `by_design.md:256` register row: OK (marker line `BindingServer.ts:114` M).
- `by_design.md` entry `BD-Matter-ControllerLinkOperation` (`:10536`), one correction: "the entry shape (one
  Operate/CASE entry per source node on each target" → "the entry shape (one CASE entry per source node on each
  target; the privilege is Operate, this module's choice — chip sets the vendor's privilege, `:680`, `:704`".
  Everything else OK; the pending marker `:10534` can go once this and D are in.

## D. D9 — same-node unicast binding
- M matter.js dispatches it locally: `BindingManager.ts:258` `isOurNode` (`#isOurNode` `:629-634`, the fabric's
  node id equals the entry's node); admitted when the endpoint exists and a named cluster is a server on it
  (`:267-280`); resolution `kind: "server"` on the node's own endpoint (`:306-311`), no peer, no CASE (only
  `kind === "client"` reaches `#establishClientKind`, `:327`). `BindingServer.ts:44-46`: "a 'self-binding',
  typical for bridges … commands invoked on it dispatch locally with no wire transport involved"; `:193-195`.
- M go-fabric's device mirrors it: `binding/resolve.go:94-96` `KindServer`; `binding/doc.go:22-23`.
- M chip has no local case: `BindingManager.cpp:165-171` sends every unicast entry to `EstablishConnection`
  (`:78-86`) → `CASESessionManager::FindOrEstablishSession` (`CASESessionManager.cpp:91-109`); the file's only
  `local` is the entry's local endpoint. I: the target would see the own node id as CASE subject and need an
  entry naming it. **U**: whether a chip node can establish CASE to itself; whether the local dispatch of
  matter.js or go-fabric consults the ACL — neither read nor run.
- **Verdict: support it, Binding only.** matter.js models the case and decides (authority 1): no session, so no
  subject a grant could name. The old CLI's entry with the own node as subject (`bind.go:121-124` at
  `232c42c3d`) was an unused grant on every matter.js or go-fabric source, which O1's reason excludes. Shape:
  `PlanLinks`/`PlanRemoval` plan the binding and no ACL change for `Target.Node == Source.Node` and need no
  `State.ACL` for it; `Evaluate` reports such a binding under a kind of its own (dispatched locally, no grant
  needed) — today it is `Unread`, or `Missing` when the source's ACL is in the State (`evaluate.go:28-35`), both
  wrong; a same-node target must never produce an `Orphan`-driven or `withdraw` write. Record in the guide and
  the entry: a source that sends a self-binding over CASE (chip, lines above) is not granted by this operation; U.
- If deferred out of #834: keep `ErrSameNode`, but as a recorded gap (`matter_behaviour_findings.md`), and
  `linking.md:69-71` and D9 say why: "not yet planned; matter.js resolves a self-binding locally
  (`BindingManager.ts:306-311`)" — never as a rule of the references. The CLI regression then stays in CHANGELOG.
