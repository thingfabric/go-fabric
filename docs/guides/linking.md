# Linking a switch to a light

A unicast binding works only with a grant beside it: the Binding on the
switch's endpoint names the light, and the light's ACL must let the switch's
node Operate the bound cluster, or the light refuses every command the switch
sends. `controller/link` is the operation that writes both, checks existing
links and removes one without leaving debris. `Controller.Links()` is its
`Operator` over the controller's commissioned nodes.

## The flow

```go
links := ctl.Links()
source := link.Endpoint{Node: switchID, Endpoint: 1}
light := link.Endpoint{Node: lightID, Endpoint: 1}

st, err := links.Read(ctx, source, lightID) // the switch's Binding lists, the light's ACL and limits
if err != nil {
	return err
}
plan, err := link.PlanLinks(st, link.Request{Source: source, Targets: []link.Target{
	{Endpoint: light, Clusters: []datatype.ClusterID{onoffdef.ClusterID, levelcontroldef.ClusterID}},
}})
if err != nil {
	return err // a *link.Refusal: nothing was written
}
// plan.AddedBindings and plan.ACL[i].Added are what the caller approves.
res, err := links.Apply(ctx, plan, func(s link.Step) { log.Println(s.Kind, s.Node) })
```

`link.Evaluate(st, source)` reports each binding of the source endpoint as
`Covered` or `Missing` by its target's ACL, `Unread` when the state does not
carry the target's ACL, `Local` when it names the source's own node,
`Skipped` for a group binding, and each grant of the operation's shape that
no binding of the source node needs, and whose removal leaves every bound
pair covered, as an `Orphan`.
`Links().Remove(ctx, link.Link{Source: source, Target: light, Cluster: &onOff}, nil)`
reads, plans with `link.PlanRemoval` and applies.

The planner and the evaluator are pure: they take a `link.State` value and
touch no network, so a UI can show the plan before anything is written.

## What is written

- **One entry per source node** on each target node: Operate, CASE, the
  source node as the only subject, its targets the (endpoint, cluster)
  pairs of every link from that source onto the node. A further entry of
  the same shape is added only when `TargetsPerAccessControlEntry` is
  reached. connectedhomeip's `ContentAppPlatform::ManageClientAccess` (at
  `043d5633`) writes one CASE entry per subject in the same way, so that a subject can be
  removed without touching the others.
- **Every other entry round-trips untouched** — the administrator's entry,
  entries of other subjects or privileges, entries with several subjects, an
  `AuxiliaryType`, a device-type target. The operation edits only entries of
  its own shape (Operate, CASE, one subject, no `AuxiliaryType`, every
  target with an endpoint and without a device type).
- **A grant that already covers counts**: a CASE entry of any shape that names
  the source among its subjects (or has no subjects), covers the pair with
  its targets (or has none) and grants Operate, Manage or Administer. View
  and ProxyView do not. A CASE Authenticated Tag subject and a device-type
  target do not count either, because the state carries neither the
  source's tags nor the endpoints' device types. The rule is the one a
  go-fabric device enforces (`internal/aclrule`).
- **Idempotent**: a binding that is present and a grant that covers change
  nothing; planning the same request twice yields an empty plan.
- **A binding without a cluster** is `Target.AllClusters`: the binding names
  no cluster and the grant is endpoint-wide, the form chip's
  `ManageClientAccess` writes. A `Target` with neither clusters nor
  `AllClusters` is refused (`link.ErrNoClusters`), so the zero value never
  yields the widest grant.
- **Unicast only**: a `Target` cannot name a group. Group bindings on the
  source round-trip unchanged.
- **A target on the source's own node is a binding and no grant.** matter.js
  dispatches such a self-binding locally, with no session and no CASE, so
  there is no subject a grant could name (`BindingManager.ts:258`,
  `:306-311` at `effbe2151`); go-fabric's device does the same
  (`binding/resolve.go`). The plan writes no ACL for it and needs none in the
  state; `Evaluate` reports it `Local`. A source that sends a self-binding
  over CASE instead — connectedhomeip's `BindingManager` hands every unicast
  entry to a CASE session (`NotifyBoundClusterChanged`, `src/app/clusters/bindings/BindingManager.cpp:389-398`
  at `043d5633`) — is not granted by this operation. Whether such a node can
  open CASE to itself is not verified.

## Limits

`Read` fetches `SubjectsPerAccessControlEntry`,
`TargetsPerAccessControlEntry` and `AccessControlEntriesPerFabric` with the
ACL. A plan that would exceed the entries is refused before any write
(`link.ErrACLEntriesExhausted`, with the entries needed and allowed in the
`*link.Refusal`); a target that did not report its limits is
`link.ErrLimitsUnknown` — no specification minimum is assumed. Binding has
no limit attribute, so a full binding table is known only from the write:
`link.ErrBindingTableFull` when the source answers RESOURCE_EXHAUSTED.

## Order, conditions and rollback

`Apply` writes the grants on every target first, then the Binding on the
source — the order chip's `ManageClientAccess` uses; a removal goes the
other way. Each write is `client.UpdateFabricScopedList`: the list is read
fresh, the plan's diff recomputed on it and written only when it equals the
plan's (`link.ErrStalePlan` otherwise), conditional on the read's
DataVersion. A DATA_VERSION_MISMATCH repeats the write once on a new read;
a second fails. A grant the caller did not see is never written.

A Binding list goes as an empty list and one append per entry, in one
WriteRequest but not as one transaction, so a failed Binding write can leave
the source's list shorter than before. When the Binding write fails after it
went out, `Apply` reads the source's list again and, when it differs from
the list before the write, writes that list back. It then withdraws the
grants it added — exactly its own diff, each only while its entry still has
the operation's shape. The rollback runs without the caller's cancellation,
bounded by `link.Config.RollbackTimeout`. The withdrawal runs also when the
Binding's outcome is `partial` or `unknown`, so a binding that did land may
be left without its grant; `Evaluate` reports it `Missing`. ACL entries carry
no owner: a target of exactly a withdrawn grant's pair, in an entry of the
operation's shape, that another administrator writes between the apply's
ACL write and its withdrawal is withdrawn too. The `*link.ApplyError` names the
stage and node that failed, the Binding's outcome (`unchanged`, `restored`,
`partial`, `unknown`) and, per grant, whether it still stands. A retry is one
more `Read`, `PlanLinks` and `Apply`.

## Sleeping sources

A write to a sleeping LIT node is held until it checks in; the bound is the
caller's `client.WithICDAwaitTimeout` on the context, and `Apply` reports
`link.StepAwaitWake` before the write. matter.js holds only for a LIT peer;
a node that is not long-idle-time operating is sent to at once. Cancelling
the context ends the wait, and the rollback above still runs.

## Removal

`PlanRemoval` drops the binding, then on the target the targets of the
operation's shape for the link's pair that no remaining binding of the
source node needs — on any of its endpoints — and only while every pair
still bound toward the node stays covered without them. An entry left
without targets is deleted, never written empty: an entry without targets
grants the whole node. ACL entries carry no owner, so a grant of exactly
the operation's shape for the same pair that someone else wrote is removed
with the link. The grant is dropped also when the link's binding is already
gone, so removing the link of an `Orphan` clears it. A link onto the
source's own node removes the binding only.

## Compared

matter.js has no controller operation that writes a Binding and its grant
together; its Binding server leaves the grant to whoever wrote the binding.
chip-tool has none either. connectedhomeip's one compound is
`ContentAppPlatform::ManageClientAccess` (at `043d5633`), a device granting access to
itself: this operation follows its order and entry shape; merging into
existing entries, the limits, the rollback, the removal and the evaluation
are this module's own. The package is registered *Ahead of matter.js* in
`notes/parity/by_design.md`.

*Source: `controller/link/plan.go`, `controller/link/evaluate.go`, `controller/link/operator.go`, `controller/links.go`, `internal/aclrule/aclrule.go`, `examples/reference-controller/cli/bind.go`.*
