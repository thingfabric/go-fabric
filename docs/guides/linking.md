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

req := link.Request{Source: source, Targets: []link.Target{
	{Endpoint: light, Clusters: []datatype.ClusterID{onoffdef.ClusterID, levelcontroldef.ClusterID}},
}}
st, err := links.Read(ctx, req.Query(), nil) // the switch's Binding lists, the light's ACL and limits
if err != nil {
	return err
}
plan, err := link.PlanLinks(st, req)
if err != nil {
	return err // a *link.Refusal: nothing was written
}
// plan.AddedBindings and plan.ACL[i].Added are what the caller approves.
res, err := links.Apply(ctx, plan, func(s link.Step) { log.Println(s.Kind, s.Node) })
```

`links.Remove(ctx, link.Removal{Links: …}, progress)` reads, plans with
`link.PlanRemoval` and writes, for any number of links of one source endpoint.

The planner and the evaluator are pure: they take a `link.State` value and
touch no network, so a UI can show the plan before anything is written.

## The clusters to propose

`link.MatchClusters(version, clients, servers)` takes the Matter version of the
node with the clients (`client.Node.Version`), the source endpoint's Descriptor
ClientList and the target endpoint's ServerList and returns the clusters both
have. `Proposed` marks those a link should name unless the user says
otherwise: the application clusters (`schema.VersionProfile.ClusterClassification`) that the
schema does not mark as never directed by a Binding (`schema.VersionProfile.ClusterBindable`,
a mark of matter.js's own). A dimmer switch and a dimmable light so propose
OnOff and LevelControl, and ScenesManagement when the switch is a client of
it, but not Identify or Groups. It is the test matter.js makes of a client
cluster to tell whether its endpoint needs a Binding server
(`hasBindableApplicationClient`,
`packages/model/src/logic/device-types/ResolvedEndpoint.ts:136-146` at
`2fc8945be`). A cluster the schema does not classify, a manufacturer's own
for example, is matched and not proposed.

## The state: read or image

A `link.State` holds what is known of each node (`link.NodeState`): its
Binding lists, its ACL with the limits. It comes from one of two places:

- `links.Read(ctx, query, progress)` asks the nodes. `Request.Query()` and
  `Removal.Query()` name what their plans need. It waits for a sleeping LIT
  node, and reports that to `progress`.
- `links.Image()` takes the images the controller keeps of every node on its
  fabric, which their default subscriptions keep current. It sends nothing,
  so a page can list every link of a fabric whose switches sleep.
  `State.FromImage`, and `Plan.FromImage` of a plan made from it, mark it.

An image may be behind the node. `Apply` looks at the nodes again before it
writes (below), so a plan from an image that is behind is refused with
`link.ErrStalePlan` and never writes something wrong.

What is not known is not taken for empty. A node id the controller holds no
node of — it left the fabric, or another controller of the fabric has it — is
`NodeState.Unknown`; a node whose lists are not known has nil `Bindings` or
`ACL`, and an endpoint whose Binding list is missing stands in
`UnreadBindings`. A plan that would need one of them is refused:
`link.ErrUnknownNode`, `link.ErrNotRead`.

`link.Evaluate(st)` judges everything the state carries:

| Finding | What it is | What to do |
| --- | --- | --- |
| `Covered` | a binding its target's ACL covers | |
| `Local` | a binding onto the source's own node, which needs no grant | |
| `Missing` | a binding without a grant on its target | plan the same link again: only the grant is added |
| `TargetUnknown` | a binding onto a node the controller does not hold | `Removal.Links` |
| `Unread` | a binding whose target's ACL is not known | read the target |
| `Skipped` | a group binding, or one without node and endpoint | |
| `Orphan` | a grant of the operation's shape that no binding of its subject needs, the subject's lists all known | `Removal.Grants` |
| `SubjectUnknown` | such a grant for a subject the controller does not hold | `Removal.Grants`, after a look: another controller of the fabric may have the subject |
| `SubjectUnread` | such a grant for a subject whose lists are not all known | read the subject |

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
  `:306-311` at `2fc8945be`); go-fabric's device does the same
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
DataVersion. The entries go without their `FabricIndex`, as in every write of
the controller, and the node puts them on the controller's fabric; a list with
an entry that was reported without one is not written. A DATA_VERSION_MISMATCH
repeats the write once on a new read;
a second fails. A grant the caller did not see is never written.

Before the first write `Apply` reads the lists the plan rests on and would
not read again. For a creation those are the ones it leaves alone: the ACL of
a target that covers the link already, and the source's list when the binding
stands (a repair). For a removal they are the targets' ACLs and every Binding
list of the grants' subjects, and the whole removal is planned again on them.
A difference is `link.ErrStalePlan` in an `ApplyError` at `link.StageCheck`:
nothing was written. A removal looks at the source's lists, and those of the other
grants' subjects, once more right after its Binding write, which may have
waited long for a sleeping source: a
grant something needs by then stays, and the apply ends with `ErrStalePlan` at
`link.StageACL`, the Binding written.

One `Operator`, so one controller, runs one `Apply` or `Remove` at a time for a
source node (the subject of a removed grant counts as one): another waits
until it has ended, or until its own context does, and reports
`link.StepQueued` with the node. Two switches of one light do not wait for
each other, except for the moment the light's ACL is read and written. Nothing orders two
controllers of a fabric. What one of them changes in the list the other
writes is met by the recompute and the DataVersion; a binding it adds on the
source after the last look, and before its grant goes, is left without a
grant, and `Evaluate` reports it `Missing`. A grant too many is never written.

A Binding list goes as an empty list and one append per entry, in one
WriteRequest but not as one transaction, so a failed Binding write can leave
the source's list shorter than before. When the Binding write fails after it
went out, `Apply` reads the source's list again and, when it differs from
the list before the write, writes that list back, with the entries another
client added since. An entry another client deleted in that time comes back:
it cannot be told from one the failed write lost. `Apply` then withdraws the
grants it added — exactly its own diff, each only while its entry still has
the operation's shape, and not one that a binding of someone else on that
list needs (`link.ErrGrantNeeded` in its outcome). The rollback runs without the caller's cancellation,
bounded by `link.Config.RollbackTimeout`. The withdrawal runs also when the
Binding's outcome is `partial` or `unknown`, so a binding that did land may
be left without its grant; `Evaluate` reports it `Missing`. ACL entries carry
no owner: a target of exactly a withdrawn grant's pair, in an entry of the
operation's shape, that another administrator writes between the apply's
ACL write and its withdrawal is withdrawn too. The `*link.ApplyError` names the
stage and node that failed, the Binding's outcome (`unchanged`, `restored`,
`partial`, `unknown`) and, per grant, whether it still stands. After a
removal's ACL write that failed on the way, the node is looked at again for
that; when it cannot be, the grant's `Err` is `link.ErrNotConfirmed`. A retry is one
more `Read`, `PlanLinks` and `Apply`.

## Sleeping nodes

A request to a sleeping LIT node the controller is registered with is held
until it checks in. `Read`, `Apply` and `Remove` report `link.StepAwaitWake`
before it: `Step.CheckIn` is when the node is expected, zero when no Check-In
is due, and `Step.Deadline` when the wait gives up — the caller's
`client.WithICDAwaitTimeout` on the context, else the time to the next
Check-In. This is the moment to tell the user to press a button. A
registration that ends meanwhile ends the wait with
`*client.ICDPeerNotAwaitedError`, and the request is not sent.

matter.js holds only for such a peer, and so does this module. To any other
node that sleeps — an ICD in Short Idle Time mode, one the controller is not
registered with, a Thread sleepy end device — the request goes out at once,
and nothing tells when the node wakes. `link.StepSleepyNode` says so:
the node may answer late, and `Step.Deadline` is about when the attempt is
given up without an answer, computed from the node's session parameters
(`client.Node.Delivery`). It is not the time the node wakes, and a wait
behind the controller's other requests is not in it.

Cancelling the context ends the wait, and the rollback above still runs. A
removal waits for the source before its first write, so a cancel then
leaves everything as it was.

## Removal

`PlanRemoval` takes a `link.Removal`: links of one source endpoint, and
grants. It drops the links' bindings, then on each target the grants nothing
needs any more, judged once against all the bindings that stay, on any
endpoint of the source node. A link's grant is the target of its pair in an
entry of the operation's shape, and the endpoint-wide target it rested on; it
goes only while every pair still bound toward the node stays covered without
it, so a grant two links share goes with the second. An entry left without
targets is deleted, never written empty: an entry without targets grants the
whole node. ACL entries carry no owner, so a grant of exactly the operation's
shape that someone else wrote for the same pair is removed with the link. The
grant is dropped also when the link's binding is already gone, so a removal
that failed half-way is finished by asking for it again. A link onto the
source's own node removes the binding only.

A link onto a node the controller does not hold loses its binding. The node's
ACL cannot be looked at; the plan and the `Result` name the node in
`UnknownTargets`. `Result.Removed` are the grants that went.

A binding without a cluster whose target grants only single clusters works
through those: they stay while it stands, and are no `Orphan`.

`Removal.Grants` are grants without a binding, as `Evaluate` finds them. One a
binding still rests on is refused (`link.ErrGrantNeeded`), one whose subject's
Binding lists are not all known too (`link.ErrNotRead`). One whose subject the
controller does not hold is dropped as asked: nothing can tell whether it is
needed, and the subject may be a node of another controller of the fabric, so
show it before removing it. An entry of another shape, the administrator's
above all, is never touched, whatever the removal names.

## Compared

matter.js has no controller operation that writes a Binding and its grant
together; its Binding server leaves the grant to whoever wrote the binding.
chip-tool has none either. connectedhomeip's one compound is
`ContentAppPlatform::ManageClientAccess` (at `043d5633`), a device granting access to
itself: this operation follows its order and entry shape; merging into
existing entries, the limits, the rollback, the removal and the evaluation
are this module's own. The package is registered *Ahead of matter.js* in
`notes/parity/by_design.md`.

*Source: `controller/link/plan.go`, `controller/link/evaluate.go`, `controller/link/operator.go`, `controller/link/read.go`, `controller/link/clusters.go`, `controller/client/delivery.go`, `controller/links.go`, `internal/aclrule/aclrule.go`, `examples/reference-controller/cli/bind.go`, `examples/reference-controller/cli/links.go`.*
