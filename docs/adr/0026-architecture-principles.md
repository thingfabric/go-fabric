# ADR 0026 — Architecture principles of the module

- **Status**: Accepted (2026-10-20; owner decision of the same day).
  Note (2026-11-02): principle 4's "three remain
  today" is past — `clock/noraw_test.go` fails on any raw time call in
  non-test code outside its exception list (one entry, the DNS-SD
  responder's socket read deadlines). Principle 8's "no second status type"
  holds inside the module; at the host boundary `contract.StatusError`
  (`contract/status.go`) is a second, host-facing status type, needed
  because `contract` imports the standard library only, and the servers
  map it to the wire status (`spec.CarriesStatus`).
  Note (2026-11-05, issue 410): the controller role composes an
  endpoint tree of its own from the layers below the roles (`endpoint`,
  `cluster/core`, `cluster/camera`) and serves it through the client
  stack's Interaction Model server (`client/interaction`, principle 12's
  role-neutral home) under its one operational identity — the OTA
  provider, the camera controller's requestor, the group sender. This is
  `controller/*` composing its role (principle 2), not a second facade:
  `node/controllernode` and the own node are gone (`layers.json` lost the
  entry), and `bridge` and `controller/...` stay peers.
  Note (2026-11-18): principle 3's
  `contract/devicetype_names_gen.go` was deleted in `2043f377` (#367).
  Principle 7: the persistence seam is `store.Port` (`store/port.go`) —
  `store.Store` is its SQLite implementation — and its second
  implementation is `store/memstore` (`e1b2bff8`); the two
  residues it names are still file-based (`cluster/core/ota_requestor_query.go`,
  `controller/dcl/snapshot/fetch.go`); both are open findings, to be fixed (see the findings register,
  `notes/parity/matter_behaviour_findings.md`). Principle 9: the metrics hook
  (`contract.Metrics`, `contract/metrics.go`) and the diagnostic event
  ring (`diagevent/`) exist.
- **Date**: 2026-10-20
- **Related**: [ADR 0025 — design principles of the facade](./0025-facade-design-principles.md),
  [ADR 0018 — the device layer and the node facade](./0018-device-layer-and-node-facade.md),
  [ADR 0020 — the commissioner and controller role](./0020-commissioner-and-controller-role.md),
  [ADR 0013 — generated cluster definitions](./0013-generated-cluster-definitions.md),
  `docs/architecture.md`, `docs/guides/concurrency.md`, `docs/guides/persistence.md`,
  `docs/matter-parity-contract.md`

## Context

ADR 0025 holds the host-facing surface to a standard. The owner set the
same standard for everything behind it on 2026-10-20: "It is not only
about the facade. The whole architecture must be excellent and coherent."
A facade is only as coherent as the layers it stands on; two concurrency
models, a seam that leaks, or generated and hand-written code under
different rules fail that bar even when every guard is green.

What the module has today, measured on `main` at `v0.9.0` with
`go list -deps` reduced to top-level directories: a layered graph with
no upward import between its areas except one — `binding` (device side)
imports `controller/exchange`, `controller/handshake`,
`controller/interaction` and `controller/peer`, the client stack the node
borrows from the controller role. Other edges the first
audit has to judge rather than accept: every cluster server imports `im`
(for the status errors and the fabric filter); `cluster/core` imports
`groups` while `groups` imports `cluster/spec` (a cycle at the directory
level, not at the package level, because `cluster/spec` is a model
package living under a server directory); `controller/client` imports
`device` and `endpoint`; `time.Now()` survives in three non-test places
(`transport/mrp`, `store`, `mdns`) beside the `clock` port that every
other package reads. None of these is wrong by itself; each is a
question the principles below answer, one way or the other, with the
reason written down.

## Decision

Twelve principles for every layer, each checkable; a rule a guard can
hold gets the guard (principle 11).

1. **Layers and direction.** The module is layered, bottom up:
   foundation (`clock`, `tlv`, `schema`, `parity`); transport
   (`transport/*`, `mdns`); security and storage (`secure/*`,
   `commissioning`, `store`, `bdx/*`, `diagevent`); model and
   protocol (`im/*`, `groups`, `cluster/spec/*`, `cluster/wire`,
   `contract`, `eligibility`, and the client machinery both roles share,
   `client/*` — exchanges, the CASE/PASE initiators, the client
   interaction, the peer set, discovery — moved there from `controller/`
   on 2026-10-21); servers (`cluster/*` except `spec` and
   `wire`, `binding`); composition of endpoints (`endpoint/*`,
   `device/*`); the two roles (`bridge`, `controller/*`); the facade
   (`node`); and test support, examples and scripts above everything. A
   package imports only its own layer or a lower one; the archcheck
   ratchet carries no layer exception since BX4 resolved `binding` →
   `controller/*` by the `client/*` move (principle 12). `cluster/spec/*` and
   `cluster/wire` are model packages under the servers' directory;
   archcheck assigns them to the model layer (the exact pattern wins) and
   they stay where they are: a move to `spec/` would rename 119 public
   packages for no host gain (decided at gate 1, 2026-10-20).
2. **One composition root per role.** `bridge` composes the device side
   and `node` is the facade over it; `controller/*` composes the
   controller role. No other package wires ports; a package that needs a
   collaborator receives it (constructor argument, `Config` field, or an
   `Attach…`/`Set…` call documented in the composition root's package
   doc), never reaches for a global.
3. **Generated code has one source and one generator.** The matter.js
   snapshot (`parity/schema.json`) is the source; `schema/`,
   `cluster/spec/*`, `device/*_gen.go` and `contract/devicetype_names_gen.go`
   are its outputs, each with a test that holds the committed file to the
   snapshot. Generated files are regenerated, never edited; a generated
   package is public API under the same rules as a hand-written one; the
   generator's template is reviewed as code.
4. **Time and randomness are injected.** Every package that waits, times
   out, retries or stamps reads the `clock` port; `time.Now()` and
   `time.After` in non-test code are defects (three remain today and are
   findings). Randomness comes from `crypto/rand` directly; a declared
   seam (a function field or parameter) exists only where a test needs
   determinism (changed at gate 1, 2026-10-20: the module reads
   `crypto/rand` in 33 files and has seams where SPAKE2, MRP, the group
   counters and the controller's jitter need them; one seam per package
   bought nothing).
5. **Every goroutine has an owner.** The owner starts it, hands it a
   context or a done channel, waits for it on stop, and stop is
   synchronous and idempotent. No goroutine outlives its owner;
   `fabrictest`'s quiet check (no work in progress once a site settled)
   is the proof, and a timer is a goroutine for this rule.
6. **Locks are few, named and ordered.** One mutex per type with a
   comment naming what it protects; where two types nest, the order is
   written at the outer one; a lock is never held while calling host
   code, a callback, or the network, and never across a `clock` wait
   (`docs/guides/concurrency.md` states this for servers; it holds
   everywhere). A command queue (`op`) that serialises one server's
   commands, writes and ticks and that the host never takes may span that
   server's own host call; a state mutex (`mu`) never does, and a host
   port's call path never waits on a lock the library holds across host
   code (gate 1, 2026-10-21). `make race` is a release gate
   because of this principle.
7. **Persistence is one seam.** `store.Store` (credentials, fabrics, ACL,
   groups, subscriptions, settings), `endpoint.Store` (endpoint numbers)
   and the controller's client store are the three interfaces; SQLite is
   the shipped implementation, and a second implementation proves the seam. Four file-based seams stand beside it, each behind
   one path a host configures (named at gate 1, 2026-10-20): the OTA
   download and applied-image directories (`node/ota.go`,
   `cluster/core/ota_requestor_query.go`), the DCL file store
   (`dcl/store.go`), the controller's CA key file
   (`controller/ca/keyfile`) and the attestation chain files
   (`secure/attestation/files.go`). No package opens a file or keeps
   state across a restart by any other path — two residues named at
   gate 2 (2026-10-22) until they move behind a seam: the OTA
   requestor's downloaded image (`cluster/core/ota_requestor_query.go`)
   and the DCL snapshot fetch (`controller/dcl/snapshot/fetch.go`).
8. **Errors are values with one style.** A sentinel or typed error per
   condition, its message prefixed with the package name, wrapped with
   `%w` on the way up; a wire status (an Interaction Model status code) is
   carried by one typed error and mapped to the wire in one place (the
   dispatcher), so a server names the condition and never formats the
   status itself. A server spells its status through `im` (`spec.Errorf`,
   `im.UnsupportedCommandf`): `im` is the model-and-protocol layer below
   the servers, the edge is downward, and no second status type is
   introduced (decided at gate 2, 2026-10-22).
9. **Observability is `slog` with injected loggers.** Every component
   takes a `*slog.Logger` (nil = `slog.Default()`), events are named
   `area.event` in dotted lower case (`ota.provider.apply_version_adjusted`),
   attributes are typed (`slog.Uint64`, never a formatted string of a
   number); nothing prints. A metrics hook and the diagnostic event ring follow the same rule.
10. **Tests are part of the architecture.** A parity test proves a port
    line by line against the matter.js test at the pin; a unit test
    proves a package's contract; `fabrictest` proves behaviour across
    packages without hardware; chip-tool and the families prove the
    device side against the reference tool. A change ships with the test
    that would catch its regression, and a guard that is a ratchet
    (coverage floors, reachability, test parity, citations, archcheck)
    moves only in the commit that explains why.
11. **A structural rule is a guard.** Principle 1 is held by
    `script/archcheck` (layers and allowed direction as data, exceptions
    as a ratchet with a reason each); generated code by the snapshot
    tests; citations by `cite-check`; the public API by `apidiff` (ADR
    0025). A principle without a guard is named as such here and checked
    at the architecture gates until it has one. Since the amendment of
    2026-12-09, `make principles-check` holds 5, 8, 9 and the rule on anonymous interfaces where a syntax tree sees them; open are principle 6
    (not machine-checkable — `make race` is its evidence), principle
    2's "no global, no second composition root" beyond the bridge's
    required ports, and the parts of 5 and of the rule on anonymous interfaces named there.
12. **The two roles share only role-neutral packages.** What both roles
    need (the CASE initiator, exchanges, the client interaction, the peer
    set) lives under a name that says what it is, not under the role
    that first needed it; `binding` and `node` importing `controller/*`
    is the measure of what still has to move. ADR 0020's rule — nothing
    outside `controller/` changes for the controller role until a stage
    lands — stays; this principle is about where shared code lives, not
    about scope.
    The controller's reading of a peer's device types and composition
    (`controller/client/endpoint.go`, `conformance.go`) uses `device.Type`
    and `endpoint.DeviceTypeTree`: role-neutral by content, in `endpoint`
    by history, a downward edge in the layer order; a later change moves the
    validator to a role-neutral package when it touches that reading
    (gate 2, 2026-10-22).

**Gates.** The architecture review at each gate (ADR 0025)
audits the whole tree against these twelve principles, one section per
principle, a finding per violation with its package and line; findings
are fixed in their own wave before the next facade wave. The first
audit's known questions are the edges named in the context above.

## Consequences

- `script/archcheck` is built as a Go test (so `go test ./...` and the
  CI test job run it without a new required check), with
  `script/archcheck/layers.json` as the rule file and an exception list
  that may only shrink.
- The first audit (2026-10-20) judged the
  questions above: the two remaining raw `time.Now` sites are kernel
  socket deadlines and stay; the `im` import of every server is the
  status vocabulary and holds; `cluster/spec` stays; the client stack
  moves to a role-neutral `client/` tree (wave BX4); `controller/client`'s
  imports of `device` and `endpoint` are read in that wave.
- A principle that proves wrong is changed in this ADR with the date and
  the reason, never worked around in a wave.

## Amendment of 2026-12-07 — principle 2 fails at Start, principle 5 is a capability

- **Principle 2.** A composition root refuses to run without its required
  collaborators. `bridge.Bridge.Start` fails before it binds a socket when
  one of the six required ports is missing — the ACL lister (or an
  explicit `endpoint.UnenforcedACL`), the session lookup with its subject
  resolver, the session registry, the ack tracker, the subscription
  manager and the CASE handler provider, and group messaging when a
  Groups server is assembled — each with its own error wrapping
  `ErrPortMissing`; from `Start` on an `Attach…` of a required port
  returns `ErrRequiredPortFixed`. The PASE provider stays a per-window
  attachment of the facade. The old reasoning that a port may arrive after
  `Start` is reversed; no known consumer relied on it.
- **Principle 5.** "Stop is synchronous" is enforced, not documented per
  server: a cluster server with work beyond a request implements
  `contract.Lifecycle` (`MatterStart`, `MatterClose`), the bridge calls it
  as servers enter and leave the topology, and an unfinished wait is
  `ErrStopIncomplete` at the host; `node.Node.Start` and `Stop` report
  incomplete work as `ErrStartIncomplete` / `ErrStopIncomplete`, and a
  node whose stop was incomplete keeps its own store open until the next
  `Stop` closes it (owner, 2026-12-07). Every type with a `Close` takes a
  context, waits for its own work and reports what stayed open
  ([ADR 0036](./0036-the-server-contract.md) decision 4).
  `script/quiescecheck` holds the servers with timers to it.

## Amendment of 2026-12-09 — principles 5, 8 and 9 and the rule on anonymous interfaces are guards

Each guard is a
Go test under `script/`, with a negative case over a fixture under its
`testdata/`, run by `make principles-check` (a prerequisite of `make
ci`) and by the vet job of `ci.yml`; `make race` runs them too.

- **Principle 8 — `script/statuscheck`.** Type-checked: no named type
  under `cluster/` outside `cluster/spec` (a function's local type and an
  embedding included) has `MatterStatusCode` in its method set, and no
  `spec.Errorf` / `spec.ClusterErrorf` in the module formats an error with
  `%v` or `%s`. It starts without exceptions: the 54 private status types
  under `cluster/**` (#119) and the two of `bridge` and `controller`
  became `spec.Errorf`, and a cluster-specific status travels in the same
  type (`spec.ClusterErrorf`, `StatusError.ClusterStatus`,
  `im.MatterClusterStatusError` reporting `(uint8, bool)`). Not a server's
  status type and so not held: the client stack's record of a status a
  peer answered (`bridge`'s `invokeStatusError`, `node`'s
  `peerStatusError`) and the host-facing `contract.StatusError` (note of
  2026-11-02).
- **Principle 9 — `script/slogcheck`.** `slog.Default()` stands only as
  the nil default of an injected logger — `if x == nil { x =
  slog.Default() }`, `cmp.Or(x, slog.Default())`, or a logger accessor
  after `if x != nil { return x }`. Six calls are exceptions with their
  reasons, each a package function or hook without a component to inject
  into; the list may only shrink. The servers that carried no logger
  (alarm, fan, lock, pump, valve, the thermostat UI configuration,
  `ScenesState`) take one. The attribute keys stay `script/slogkeys`'.
- **Principle 9, the passing half — `script/loggercheck`**. A component that holds a logger hands it to what it
  builds: on the type-checked tree, a composite literal of a struct with a
  `Logger *slog.Logger` field keys it, or the function that binds it to a
  variable assigns `v.Logger`; the result of a call of a function that
  itself builds one without a logger (a default such as
  `thermo.DefaultThermostatConfig`) is held to the same. The servers of
  the line above took a logger and `device.New` built them without one;
  it passes the device's now, as the endpoint, the controller and the
  test kits pass theirs. Seven literals are exceptions with their
  reasons (two defaults, a constructor shortcut, two translations, a
  value built only to validate, the zero value after `tb.Fatal`); the
  list may only shrink.
- **Principle 5 — `script/quiescecheck` and `script/closecheck`.**
  quiescecheck holds every server with a timer to `MatterClose`
  (amendment of 2026-12-07). closecheck holds what a syntax tree sees of
  [ADR 0036](./0036-the-server-contract.md) decision 4: a type one of
  whose methods starts a goroutine and that has a `Close` takes a context
  in it. The decision's full sentence — every `Close` takes a context —
  does not hold for the tree (80 types with a `Close` on 2026-12-09: 10
  take a context, 48 take none and start no goroutine in a method, 22
  take none and start one); the 22 are exceptions that may only shrink,
  each marked as measured, not read. Whether a `Close` waits, and a
  goroutine a constructor starts, stay with the gates and with
  `fabrictest`'s quiet check. `fabrictest`'s helpers return their result
  over a channel, no longer through a variable an fn `Site.Run` gave up
  on could still write (#155); `Run` still leaves that fn running (ADR
  0028 decision 3).
- **Principle 6 — no guard.** Which mutex a comment names, which order
  nests, whether a lock spans host code: a syntactic guard would assert
  the rule, not check it. `make race`, a release gate,
  is the evidence, and the gates read the rest.
- **Principle 2.** The bridge's refusal of a missing required port at
  `Start` and their fixing from `Start` on (amendment of 2026-12-07) are
  held by `bridge/required_ports_test.go` and
  `bridge/required_ports_fixed_test.go`, port by port; the direction of
  the composition roots by archcheck. "No other package wires ports …
  never reaches for a global" has no guard and stays with the gates.
- **Anonymous interfaces — `script/assertcheck`.** A type assertion or
  type-switch case on an anonymous interface finds a capability no named
  interface documents — the form a wrapper loses silently. Each is
  flagged per function, the error chain's `Unwrap` interfaces and
  package-internal (unexported) methods excepted; the ten probes found
  when the guard was built became a method of their port or a named
  capability, and the exception list, which may only shrink, is empty.
  Whether the absence of a named
  interface fails visibly is not syntax and stays with the gates.

## Amendment of 2026-12-09 — principle 7: the secret is a property of the value, and every nonvolatile attribute persists

Principle 7's one seam
stays; two things it left to lists move onto the values themselves.

- **A secret is declared at its key.** A setting's key has one of two
  kinds, `store.Setting` and `store.SecretSetting`, declared where the key
  is declared — a cluster server, the node, the controller's CA, a host.
  A store made by `store.NewSealed` seals every `SecretSetting`, a host's
  as much as the module's, and keeps no list of its consumers' secrets;
  `store.AdoptSecretSetting` is a host's upgrade step for a key it
  declares secret after keeping it in clear. The node's operational key
  is the one secret outside the settings: it sits behind
  `contract.OperationalKeystore` ([ADR 0038](./0038-operational-keystore-port.md)),
  in the store's identity rows by default. matter.js writes the
  operational key pair with the fabric's configuration
  (`packages/protocol/src/fabric/Fabric.ts:158-163`, `:172` at
  `db91886c`; `FabricManager.ts:216-228`); its one key at rest is the
  DoorLock's, a nonvolatile field of the same State as the data it
  encrypts (`DoorLockServer.ts:153-164`, `:1574-1578`), and it keeps the
  ICD keys as a nonvolatile state field in clear
  (`IcdManagementServer.ts:777-792`, `icdKeys` `:790-791`). That matter.js
  protects none of these is inferred from these lines — no encryption is
  to be seen there — not quoted.
- **Every nonvolatile attribute persists.** The node persists every
  nonvolatile attribute of a server it built, not only the writable ones,
  and hands each back through the server's `specserver.Restorer` (or its
  setter) before the attribute is served; the attributes a store of their
  own keeps or the configuration states at every start are left out
  (`node/nonvolatile.go`, `keptElsewhere`). matter.js starts a Datasource
  from `{...defaults, ...storedValues}`
  (`packages/node/src/behavior/state/managed/Datasource.ts:746-749`; its
  options replace the defaults of the state class and yield to a stored
  value, `:337-339`) and stores a field once it changes
  in a transaction and is one of `storeFields` (`:1662-1667`). The
  divergences — the configuration over the store for some attributes, a
  restored value judged by the server — are
  `notes/parity/by_design.md` BD-Matter-NonVolatile-ConfigurationOverStore
  and BD-Matter-NonVolatile-RestoreChecked, with the unverified parts
  marked there.

## Amendment of 2026-12-28 — principle 13: a vendor's product is the host's

13. **Knowledge about a single vendor's products lives in the host.** The
    module owns the standard model and generic mechanisms; the host brings the
    definition, rule or value a product needs.

**Why.** Which product needs a treatment of its own is device knowledge, the far
side of the boundary `contract/` draws for the device role. In the module a new
vendor would need a release of it, and a rule that a firmware update made
obsolete would stay in every host. matter.js has no such definitions either:
they are in matterjs-server, the host.

**Decided cases.** The definitions of `cluster/custom` move to go-fabric-server
(#896); `cluster/custom/unittesting`, the test cluster, stays. The attribute
refresh has rules for the standard model alone, and the rule for Eve's cluster
is the server's (#893). Two defaults of `controller/camera` chosen for a tested
camera become settings of the service (#896).

**What stays.** Data about controllers that several hosts share, which warns or
names and never changes the protocol: `eligibility`, the `surface` profiles, the
ecosystem names in `diagreport`. `client.TrustedEcosystemVendors` mirrors
matter.js and is a default the host can replace.

**The guard.** `script/archcheck` `TestNoVendorsProducts`: outside the tests no
package states a cluster, attribute, command or event id under a vendor's
prefix, and only the packages `layers.json` lists state a vendor's id.

**The cost.** An embedder with a controller of its own brings the vendor
definitions it needs, or takes them from go-fabric-server.
