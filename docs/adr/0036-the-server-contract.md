# ADR 0036 — The server contract: one write, one description, capabilities by rule

- **Status**: Accepted (owner, 2026-12-05 and 2026-12-06; wave v0.36.0,
  PR B — review findings E3, E7, E10, E11 and E21, owner decisions B-O2,
  B-O3 and B-O4 of `notes/review/plan-pr-b.md`)
- **Date**: 2026-12-07
- **Amends**: [ADR 0014](./0014-transitions-optional-per-endpoint.md)
  decision 4 and [ADR 0017](./0017-generated-default-cluster-server.md)
  Decision (the optional contract interfaces), both by amendment of
  2026-12-07; [ADR 0026](./0026-architecture-principles.md) principle 5
  (now enforced by a capability); [ADR 0032](./0032-the-device-sides-peer-path.md)
  (the request facts its context carried)
- **Related**: [ADR 0035](./0035-module-private-seams.md) (the seam half of
  the same wave), [ADR 0025](./0025-facade-design-principles.md)
  principle 8, `notes/parity/by_design.md`
  `BD-Matter-MissingSubjectIsNoOne`, `BD-Matter-NonPASEZeroNodeIsNoOne`,
  `BD-chip-WildcardReadSkipsFailedAttribute`

Reference lines come from `notes/review/plan-pr-b.md` §1.3 (matter.js
`db91886c`, connectedhomeip `6170af84`) and from the Fable readings
`notes/review/fact-w4-b6.md` and `fact-w5-b7.md`; E3, E7, E11 and E21 have
no reference share (`plan-pr-b.md` §1.6) and are this module's own form.

## Context

`contract.ClusterServer` is the product for the unknown embedder: a host's
server lies outside `cluster/`, so outside every guard this module runs on
its own servers. Before this wave the contract was three methods plus
about 21 optional interfaces the dispatcher, the bridge and the node found
by type assertion — attribute, command and event listers, three privilege
maps, the timed-command list, `SelfReportedAttributeLister`,
`ClusterQuiescer`, `FabricScopedReader`, `ReadAccessDeclarer`, a second
write method that named its changes, and more. A type that wrapped a
server — for logging, metrics, a test — lost every capability it did not
forward, and nothing said so; inside the module that had already happened
(`device/queue.go`, `deviceClock`; review finding E21). The same pattern sat on
the ports (`clock.Clock` without a monotonic reading, `PeerVerifier`
beside three extractor interfaces, broadcast events outside
`mdns.Advertiser`).

The request's facts — accessing fabric, authentication mode, peer node,
CATs, timed, large message, the fabric filter — reached the IM gates and
the servers as 14 separate context stamps (`im/fabric_context.go` and its
siblings) and type assertions at 18 places in `im/` and 11 in `bridge/`
(`plan-pr-b.md` §1.3). A gate a third caller forgot to stamp saw the zero
value of a stamp, and what that meant differed by stamp.

A server with background work — a transition, a timer, a goroutine — had a
documented duty to stop it (ADR 0026 principle 5) and an optional
`MatterQuiesce` to do it through; the bridge called what it found.

## Decision

1. **One rule for every optional capability of a public port (E21).** A
   capability whose absence silently changes behaviour belongs in the
   interface, with an embeddable base that states the default visibly; a
   capability stays a separately named interface only when its absence
   fails visibly. Applied: `clock.Clock.Monotonic()`, `sigma.PeerVerifier`
   with `Verify(noc, icac) (PeerIdentity, error)`, the broadcast events in
   `mdns.Advertiser`, `attestation.PAAStore.IsRevoked` with
   `attestation.NoRevocationCheck`, and the server contract below.
2. **One description (E11).** `ClusterServer.MatterDescribe()
   ClusterDescription` states the server whole as a value: its cluster,
   attributes, accepted and generated commands, events, the attributes it
   reports and those it reports by itself (`SelfReported`), privilege
   raises, timed commands, fabric scopes, `ReadAccess`, `FilteredRead`,
   `KeepInstance`. Every list is authoritative: an element left out does
   not exist on the cluster — a path to it answers UNSUPPORTED_ATTRIBUTE,
   UNSUPPORTED_COMMAND or UNSUPPORTED_EVENT before the server is called
   (A18). A privilege entry can only raise the data model's privilege,
   never lower it (A19). A wrapper carries the description or states its
   own; it cannot lose a part without the compiler saying so.
   `MatterClusterID` is gone (`ClusterDescription.ID`, A16), and
   `cluster/specserver.Elements` builds the description from the
   generated definition at run time (A17).
3. **One read, one write (E11, E7).** `MatterRead(ctx, attrID) (any,
   bool)`: the read takes the reader's context and the fabric-scoped read
   is the same read (`FabricScopedReader` is gone, owner decision B-O2);
   it answers from memory. `MatterWrite(ctx, attrID, value) (changed
   []datatype.AttributeID, err error)`: the write names what it changed,
   the written attribute and any it moves with it, decided inside the
   write (owner decision B-O3); an empty `changed` stored nothing and
   advances no version, a non-nil error changed nothing. The second
   write method is gone. `contract.ServerBase` answers UNSUPPORTED_WRITE
   and UNSUPPORTED_COMMAND for a server without writable attributes or
   commands (A22).
4. **One lifecycle (E3).** `contract.Lifecycle` — `MatterStart(ctx)` and
   `MatterClose(ctx)`, both returning `error` — is the capability of a
   server that owns work beyond a request. The bridge calls `MatterStart`
   when the server enters the topology it serves and `MatterClose` when
   it leaves it and on `Stop`; `MatterClose` ends the work and waits for
   it until `ctx` is done, and an unfinished wait reaches the host as
   `ErrStopIncomplete` (A25). The names avoid a host's own `Close(ctx)
   error` being called by accident (A23). `MatterQuiesce` is gone. The
   rule reaches past cluster servers: every type of the module with a
   `Close` takes a context, waits for its own work and reports what stayed
   open (#151, #153, #154, #156). `script/quiescecheck` holds every
   server with a timer to `MatterClose`, wrappers that lose
   `contract.Lifecycle` through a named field included (A33, A35).
   A capability that stays a named interface fails visibly when absent:
   `contract.Lifecycle` (no work to stop), the notifiers,
   `EventReceiver`, `ClusterDataVersion` (A21).
5. **One subject (E10).** `contract.Subject` — `AuthMode` (`None`,
   `Internal`, `PASE`, `CASE`, `Group`), `Fabric`, `NodeID`, `CATs`,
   `Group`, `LocalNodeID`, `FabricFiltered`, `Timed`, `LargeMessage`,
   `MaxPayload` — is an explicit parameter of `im`'s handlers, of
   `im.Dispatcher` and of `ACLChecker` (owner decision B-O4). It reaches
   a cluster server once, as `contract.SubjectOf(ctx)`, stamped by the
   endpoint dispatcher. The zero value is no one and fails closed at every
   gate; the node's own access is stated, `contract.InternalSubject()`,
   and refused at every IM gate (A44, A45); `Timed` and `LargeMessage`
   are always stated (A46). A server reads the accessing fabric through
   one method, `Subject.AccessingFabric()`, which answers for a peer only
   (A76), and the fabric-scoped view through `Subject.FabricView`.
   `im.Dispatcher` embeds its required capabilities; a group message to a
   dispatcher without the group capability is a compile error (A52).

## Compared with the others and with before, the right cut

- **Than matter.js**: the subject carries the members of matter.js's
  `RemoteActorSession` — the accessing fabric, the subject, the fabric
  filter, timed, large message
  (`packages/protocol/src/action/server/AccessControl.ts:162-201` at
  `db91886c`; `plan-pr-b.md` §1.3). Two differences, both recorded: a
  request whose subject was never stated is no one here, where matter.js
  serves it as a local actor that bypasses access control (`:206-209`;
  `BD-Matter-MissingSubjectIsNoOne`), and a non-PASE session without a
  peer node is no one (`BD-Matter-NonPASEZeroNodeIsNoOne`). The read side
  is matter.js's: an attribute the cluster does not have answers
  UNSUPPORTED_ATTRIBUTE before any state is read
  (`AttributeReadResponse.ts:263-266`), and a listed attribute whose read
  fails answers FAILURE, as matter.js and connectedhomeip do, matter.js for
  the interaction and connectedhomeip and this module for the path
  (`notes/review/fact-w4-b6.md` §2, A27, A34); a wildcard read skips a
  failed attribute as matter.js does
  (`BD-chip-WildcardReadSkipsFailedAttribute`, A39). The description,
  the single write and the lifecycle are the module's own port form
  (`plan-pr-b.md` §1.6) and claim to mirror nothing.
- **Than connectedhomeip**: the subject is connectedhomeip's
  `SubjectDescriptor` with its authentication modes, the internal device
  access included (`src/access/SubjectDescriptor.h:30-49`,
  `src/access/AuthMode.h:28-35` at `043d5633`); a PASE session's implicit
  Administer comes from its mode, as in `src/access/AccessControl.cpp:434-440`.
- **Than before**: three methods and ~21 assertions become four methods
  and a value; a wrapper that forgets a capability no longer compiles, or
  fails visibly. Fourteen stamps and 29 assertions become one parameter
  checked by the compiler at the gates and one typed stamp at the
  servers. A stop that leaves work running is an error the host sees,
  not a log line. The price is the largest break of the wave: every
  `ClusterServer` implementation, about 490 test stamps and the hosts'
  servers migrate (`CHANGELOG.md`, wave v0.36.0).
- **The cut**: `contract` stays standard library plus `datatype`; the
  description is a value of `contract`, built by `cluster/specserver` for
  generated servers and stated by hand by a host's own. Access decisions
  stay at the gates: a server reads who asks, never decides whether the
  request is allowed (owner decision B-O4 (a), against a subject
  parameter on every server method).

## Consequences

- ADR 0014 decision 4 and ADR 0017's Decision name capabilities that are
  now fields of the description or `contract.Lifecycle` (their
  amendments of 2026-12-07). ADR 0026 principle 5 is enforced by
  `contract.Lifecycle` and `script/quiescecheck`. ADR 0032's request
  facts in the context are the subject's fields.
- `endpoint.TopologyDispatcher` reads the description on every request:
  a server builds it once or from fields it holds (A36).
- A host that reads a fabric-scoped attribute of its own node directly
  stamps `contract.WithSubject(ctx, contract.InternalSubject())`; without
  it the read sees what a request without a fabric sees (A44; CHANGELOG
  migration).
- `script/fabricscopecheck` and `script/quiescecheck` hold the module's
  own servers to the contract; a host's server outside `cluster/` is held
  by the compiler (the four methods) and by the dispatcher's reading of
  its description, not by these guards.
