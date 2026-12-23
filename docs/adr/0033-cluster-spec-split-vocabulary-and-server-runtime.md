# ADR 0033 — `cluster/spec` split: the model vocabulary stays, the server runtime moves to `cluster/specserver`

- **Status**: Accepted (owner, 2026-12-04)
- **Date**: 2026-12-04
- **Related**: [ADR 0013 — generated cluster definitions](./0013-generated-cluster-definitions.md),
  [ADR 0026 — architecture principles](./0026-architecture-principles.md),
  [#674](https://github.com/thingfabric/go-fabric/issues/674) (specjson lookup by ids);
  closes [#678](https://github.com/thingfabric/go-fabric/issues/678);
  steps [#682](https://github.com/thingfabric/go-fabric/issues/682) (cleanup wave: every
  deprecated identifier removed, pre-1.0 policy) and
  [#683](https://github.com/thingfabric/go-fabric/issues/683) (the move)

The measurements below come from the decision brief
`notes/briefs/678-cluster-spec-split.md`, read at go-fabric `45d819500` and
matter.js `db91886cb` (parity/schema.json:7 at 45d819500). Consumers were read at
openccu-loom `299ca47b` (main), go-ha2fabric `c6a2ad7` (branch
`lift/go-hamapping-v0.11.2`), go-fabric-ui `0eb60f8` (main) and
go-fabric-server `aade69a` (branch `lift/go-fabric-v0.33.0`). The method of
the inventory: `go doc -all ./cluster/spec` and a throwaway `go/types` script
over the 35 non-test files; the 77 test files were not analysed.

## Context

`cluster/spec` holds two things under one import path:

- **The model vocabulary** — model, conformance, codec, JSON, value forms,
  ids, registry, status. 196 exported identifiers; its files import `im`,
  `tlv` and `schema` only (`codec.go:12-13`, `model.go:11`,
  `schema_conformance.go:9`).
- **The server runtime** — what a server derives from a definition, the
  generic server, its parts, the typed adapters. 70 exported identifiers;
  its files add `contract`, `clock`, `cluster`, `internal/valueenc` and
  `internal/specseam` (`server.go:16-19`, `payload_form.go:12`,
  `specseam.go:9-10`).

With the assignment of the brief's §1.1 the type-checking script reports
**zero** references from the vocabulary to the runtime: the cut exists in
the code already, only the import path does not say it.

Who needs which half (non-test files):

| Importer | Vocabulary ids | Runtime ids |
| --- | --- | --- |
| `client/interaction`, `controller/{client,commissioner,camera,attestation,softwareupdate}`, `controller/*.go`, `groups`, `binding`, `fabrictest`, `internal/valuejson`, `cluster/spec/specjson`, `examples/reference-controller` | all | **0** |
| generated `definition_gen.go` (135 files) | 98 | **0** |
| generated `server_gen.go` (132 files) | 5 (`List`, `Values`, `StateFrom`, `StateReader`, `Assign`) | 26 |
| `cluster/<family>` servers (164 files) | 44 | 38 |
| `device` 13, `endpoint` 7, `node` 5, `examples/reference-bridge` 5, `bridge` 3 (`Instance`, `HandForm`, `CheckWritten`), `surface` 1 (`Options`), `spectest` 1 (`Server`) | yes | as counted |

The whole client and controller side never names a runtime identifier, yet
imports a package that imports `contract`, `clock` and `cluster`. A host
guard cannot allow the vocabulary and refuse the runtime: go-fabric-server
carries an exception for `cluster/spec` for exactly that reason
(`internal/arch/arch_test.go:100-110` at `aade69a`).

Two placements in the issue's own list were off (brief §1.2):
`ClusterDeclaration` is runtime — it carries a `contract.ClusterServer`, an
`Options` and an `Attach func(srv)` (`declaration.go:33-60`) and is "the
kit's form, not one a host writes" (`:26-27`); `DecodeAttribute`, `Stored`
and `Convert` are vocabulary — pure value forms without `Instance` or
`Server` (`peer_state.go:49`, `server.go:1146-1175`, `typed.go:364-372`).

**matter.js** draws the same line between two of its three packages:
`@matter/model` (elements, aspects, `ClusterModel`, logic;
`packages/model/package.json:32-33`), `@matter/types` (codec from the model,
`ClusterType(model)`, `StatusResponseError`, the generated cluster
namespaces; `packages/types/package.json:34-36`, `tlv/TlvOfModel.ts:99`,
`cluster/ClusterType.ts:63, :104-110`, `common/StatusResponseError.ts:18`)
and `@matter/node` (`ClusterBehavior.for`, `ValidatedElements`,
`ValueValidator`; `packages/node/package.json:38-42`,
`behavior/cluster/ClusterBehavior.ts:121-130`,
`behavior/cluster/ValidatedElements.ts:60`,
`behavior/state/validation/ValueValidator.ts:56`). Per cluster it generates
the type in `@matter/types` and the behavior in `@matter/node`
(`behaviors/on-off/OnOffBehavior.ts:7, :9, :19`); the hand-written server
imports both (`behaviors/on-off/OnOffServer.ts:14-15, :30`).
`FeatureSelectionErrors` is model there (imported from `@matter/model`,
`ValidatedElements.ts:8`); `StatusResponseError` is `types`. connectedhomeip
was not read for this decision.

## Decision

1. **The cut.** The vocabulary stays in `cluster/spec`; the server runtime
   moves to a new package. The most-imported half does not move: 196
   identifiers, every definition, every client, the hosts' `Nullable`.
2. **The name is `cluster/specserver`.** It says what it is, sits beside
   `cluster/wire`, and stays outside the definitions' namespace
   `cluster/spec/...`. Rejected: `cluster/server` (`server.Server`,
   `server.ServerConfig` stutter; revive's `exported` rule is on,
   .golangci.yaml:83 at 45d819500 — that it flags the stutter is unverified) and
   `cluster/spec/runtime` (collides with stdlib `runtime`; go-fabric-server's
   guard admits the definitions' namespace by pattern,
   `internal/arch/arch_test.go:163` — it would admit exactly what the split
   lets it refuse).
3. **Migration: one move, no forwarder.** Under the pre-1.0 policy (owner
   2026-12-04) there is no deprecation window before v1.0: a break is
   announced in the CHANGELOG with a migration note, and the four consumers
   are migrated in the same wave. `cluster/specserver` therefore comes into
   being in one release by the move itself — together with the renames of
   the table below, the change of the runtime's error-text prefix from
   `"spec: "` to `"specserver: "`, and the generator rebuild. No forwarding
   package, no deprecated old names in `cluster/spec`. That also settles the
   constraint the brief's §5 worked around: the runtime imports the
   vocabulary, so `cluster/spec` could never have forwarded to
   `cluster/specserver` (import cycle), and a forwarder in the other
   direction is no longer needed.
4. **The borderline identifiers are vocabulary:** the value forms
   (`Stored`, `Convert`, `Assign`, `DecodeAttribute`), status
   (`StatusError`, `Errorf`; `StatusOf` and `CarriesStatus` see the
   correction below) and feature
   judgement (`CheckFeatures`, `Context`, `EnumSupported`). That keeps
   `specjson`, the clients and a host's handler off the runtime and follows
   matter.js's placement (`FeatureSelectionErrors` in `@matter/model`,
   `StatusResponseError` in `@matter/types`). The full assignment is the
   brief's §1.1: from `instance.go` the `Attr*` (6), `Context`,
   `CheckFeatures`, `EnumSupported`, `ErrUnknownFeature`,
   `ErrFeatureSelection`, `Cluster.ResponseOf` (`:104`, `:112`, `:345`,
   `:505`); from `write.go` `StatusError`, `Errorf`, `CarriesStatus`,
   `StatusOf`, `UintMax`, `IntRange`, `StringLength` (`:25-78`, `:791-833`);
   from `typed.go` `StateReader`, `Convert`, `Assign` (`:92`, `:364`);
   `Stored` (`stored.go:16`); `EmptyListDefault` (`patch.go`, used by 19
   generated definitions).

   **Correction 2026-12-04 (owner decision, at the move, #683):**
   `StatusOf` and `CarriesStatus` (with their helper `hostStatus`) are
   runtime and live in `cluster/specserver`. They recognise a host's
   `contract.StatusError` (`hostStatus`, cluster/spec/write.go:96-104 at
   45d819500), which would pull `contract` into the vocabulary; the
   brief's import measurement (`im`, `tlv`, `schema` only) missed it.
   `StatusError` and `Errorf` stay vocabulary. The non-test callers of the
   two moved functions are runtime-side only (`cluster/<family>`,
   `endpoint/dispatcher.go`, `examples/reference-bridge`). The
   vocabulary's imports from this module are `im`, `tlv`, `schema` and the
   seam `internal/vocabseam` (decision 6).
5. **The generated packages stay one per cluster**, importing both halves.
   `definition_gen.go` is vocabulary only and `server_gen.go` runtime, so a
   split per cluster is mechanically possible — and wrong for the host: two
   imports per cluster, a third package named `onoff` beside `cluster/onoff`
   and `cluster/spec/onoff`, and `Declare.Initial` (a `Patch`) ties the two
   together anyway.
6. **The crossing helpers go through a one-way `internal/` seam**, the
   module's existing form (cluster/spec/specseam.go:13-21 at 45d819500, README
   `:123-127`). 13 unexported vocabulary helpers the runtime uses have no
   exported equivalent: `held` (`model.go:200`), `nullable`
   (`codec.go:336`), `checkElementIDs` (`ids.go:97`), `arg`, `lhsOf`,
   `rhsOf`, `assessInner` (`conformance.go:235-291`), `fabricIndexFieldID`
   (`json.go:361`), `Cluster.responseOf` (`instance.go:354`), `featuresOnly`
   (`instance.go:99`), `nullableType` (`typed.go`), `stored`, `underlying`
   (`server.go:1146, :1169`). One method of a vocabulary type,
   `Command.payloadType` (`payload_form.go:177`), becomes a runtime
   function. No public surface nobody asked for.
   *Since 0.46.0* the conformance expression and its evaluation are
   `schema.Conformance`'s, one type for the cluster definitions and the
   device-type tables, and `arg`, `lhsOf` and `rhsOf` no longer cross.
7. **The names are cleaned up at the move**, after the table below — with
   one addition against the brief's recommendation: **`Instance` becomes
   `specserver.Elements`**, matter.js's name being `ValidatedElements`
   (`packages/node/src/behavior/cluster/ValidatedElements.ts:60`). See
   §Instance.
8. **The move builds on a clean base.** A cleanup wave before it
   ([#682](https://github.com/thingfabric/go-fabric/issues/682)) removes
   every deprecated identifier of the module (pre-1.0 policy), among them
   `EmitOn` and the generated deprecated `Emit<Event>` methods, removable
   since `v0.25.0` (README.md:215 at 45d819500) and still connected — `EmitOn` is
   called by every generated `Emit<Event>`
   (script/clustergen/hull.go:286-293 at 45d819500, 44 packages). `EmitOn` therefore
   does not move.

Layering: `cluster/spec` and `cluster/spec/...` are *model-and-protocol*
(script/archcheck/layers.json:7 at 45d819500), `cluster/...` is *servers* (`:8`), and
the most specific pattern wins (script/archcheck/doc.go:28-34 at 45d819500). The
generated packages import the runtime, so `cluster/specserver` is listed in
*model-and-protocol* by name, as `cluster/wire` is (`:7`); otherwise
`cluster/...` claims it for *servers* and every definition package imports
upward (that `TestLayering` reports this case is unverified; taken from
doc.go:28-34 at 45d819500).

### Why the renames cost nothing extra in a move

The brief's §10.1 judged the renames under a forwarder, where an alias can
rename a type, a wrapper a function and a variable copy an error, but
nothing can rename a method, a struct field or the promoted field of an
embedded type. That was its reason to keep `Instance`. With the move in one
release, every rename is part of the same announced break; the table below
records what a forwarder could not have carried:

| Kind | Under a forwarder (not taken) | Consequence |
| --- | --- | --- |
| Type | `type Selection = spec.Options` | Works; `%T`, reflection and messages print the old name |
| Function, also generic | wrapper under the new name | Works |
| `var Err…` | `var ErrX = spec.ErrX` | Works; `errors.Is` holds across both names |
| Method, struct field | — | Not renamable: an alias has its target's methods and fields. Outside the cleanup |
| Embedded field | follows the name written at the embedding site | Renaming an embedded type renames the promoted field of every struct that embeds it — public API of *that* package; in the move simply part of the break |

Measured for the last row (brief §10.1): `spec.Instance` is embedded in 37
exported server structs (`.Instance` selected 87 times), `spec.SelfHeld` in
31, and every generated typed server is `type Server struct{ spec.Wrapper }`
(script/clustergen/hull.go:193 at 45d819500, 132 packages).

### The rename table — 15 renamed, 53 unchanged, 2 removed by the cleanup wave

| `spec.` | `specserver.` | Reason |
| --- | --- | --- |
| `Instance` | **`Elements`** | owner decision 7; matter.js's `ValidatedElements` (`ValidatedElements.ts:60`); the promoted field of the 37 embedding structs becomes `.Elements` (§Instance) |
| `New` | **`NewElements`** | owner 2026-12-04; constructor of `Elements` — a bare `New` must return the package's main type, the server |
| `Options` | **`Selection`** | it is the feature selection plus the optional elements (`instance.go:44-55`); `Options` beside a config says nothing |
| `Peers` | **`Siblings`** | resolves a sibling attribute (`write.go:112`); "peer" is a node everywhere else in the module |
| `Server` | unchanged | the package's main type |
| `NewServer` | **`New`** | Go's constructor of the main type |
| `ServerConfig` | **`Config`** | the package name already says server |
| `Source` | unchanged | field `ServerConfig.Source` carries the name (`server.go:91`) |
| `Sink` | unchanged | field `ServerConfig.Sink` (`server.go:93`); pairs with the generated `<cluster>.Sink` |
| `CommandHandler` | unchanged | exact |
| `SelfHeld` | unchanged | embedded in 31 exported structs |
| `NewSelfHeld` | unchanged | constructor of an unchanged type |
| `InvokeHeld` | unchanged | names the self-held server's invoke |
| `RequestOf` | unchanged | generic accessor, `Of` names its type argument |
| `Hooks` | **removed before the move** | itself deprecated ("Removable in v0.25.0", cluster/spec/hooks.go:26-29 at 45d819500), embedded only in two structs under nolint (cluster/closure/closurecontrol_server.go:170 at 45d819500, cluster/modebase/modebase_server.go:463 at 45d819500); the cleanup wave, [#682](https://github.com/thingfabric/go-fabric/issues/682) |
| `HostHandlers` | unchanged | exact |
| `Events` | unchanged | a self-held server's event path |
| `WriteVeto` | unchanged | exact |
| `Wrapper` | unchanged | promoted field of 132 generated servers |
| `NewWrapper` | unchanged | — |
| `NewWrapperOn` | unchanged | — |
| `Queue` | unchanged | exact |
| `PatchValuer` | **`Patch`** | it is a generated Patch (`typed.go:83`); `-er` of a method it does not have |
| `SetPatch` | unchanged | — |
| `StateOf` | unchanged | `Of` names the type argument |
| `OnChangedOf` | **`OnChanged`** | a function and a method may share a name; the suffix only avoided a clash that does not exist. matter.js's event is `<attr>$Changed` (`packages/node/src/behavior/cluster/ClusterEvents.ts:134`) |
| `OnChangedAsyncOf` | **`OnChangedAsync`** | as above |
| `OnWriteOf` | **`OnWrite`** | as above; the generated method is `Server.OnWrite` |
| `HandleOn` | **`Handle`** | as above; the generated methods are `Handle<Command>` |
| `HandlerOf` | unchanged | adapter, `Of` names its type arguments |
| `EmitOn` | **removed before the move** | the cleanup wave, decision 8, [#682](https://github.com/thingfabric/go-fabric/issues/682) |
| `ChangesOf` | **`Changes`** | as `OnChanged` |
| `MarkChangedOf` | **`MarkChanged`** | as `OnChanged`; the method is `Server.MarkChanged` |
| `AttributeSetter` | unchanged | `-er` of `SetAttributes` |
| `BeforeWriteSetter` | unchanged | `-er` of `SetBeforeWrite` |
| `ChangeMarker` | unchanged | `-er` of `MarkChanged` |
| `CommandRegistrar` | unchanged | exact |
| `EventEmitting` | unchanged | `EventEmitter` is `contract.EventEmitter`, used in the same files (`hooks.go`, `selfheld.go`) |
| `AdmitRequest` | **`CheckRequest`** | its doc calls it "the request's twin of CheckWritten"; one verb for the three gates |
| `CheckResponse` | unchanged | — |
| `CheckResponseAsWritten` | unchanged | — |
| `CheckWritten` | **`CheckWrite`** | names the operation like its two twins, not a participle |
| `HandForm` | unchanged | exact |
| `SplitHandForm` | unchanged | — |
| `MapFields` | unchanged | — |
| `FieldMap` | unchanged | — |
| `VerifyFieldMaps` | unchanged | — |
| `DefinitionFormer` | unchanged | `-er` of `DefinitionForm` |
| `ClusterDeclaration` | unchanged | `Declaration` is `device.Declaration`, whose method is `ClusterDeclaration()` (device/options.go:101 at 45d819500) |
| `HookError` | unchanged | — |
| `ErrConformance`, `ErrEnumValueConformance`, `ErrUnknownEnumValue` | unchanged | matter.js's `ConformanceError`, `EnumValueConformanceError`, `UnknownEnumValueError` (`packages/protocol/src/action/errors.ts:108, :123, :99`) |
| `ErrNoDefinition`, `ErrUnknownElement`, `ErrDisallowed` | unchanged | `NewElements`'s refusals |
| `ErrNotReportable`, `ErrNoMarkChanged` | unchanged | — |
| `ErrNotAccepted`, `ErrNotHeld` | unchanged | — |
| `ErrFabricScoped`, `ErrNotServed`, `ErrInvalidValue`, `ErrNotEmitted`, `ErrMissingHandler`, `ErrNotMounted` | unchanged | — |
| `ErrNotSettable`, `ErrNoHandlers`, `ErrNoEvents`, `ErrNoWriteVeto` | unchanged | — |

None of the 14 new names of the brief's table is declared in `cluster/spec`
today (grep of the top-level declarations, brief §10.2), so the body can
move in under them; `Elements` is not declared there either (0 top-level
declarations at 45d819500). Fields and methods (`ClusterDeclaration.Elements` of type
`Options`, then `Selection`; `ServerConfig`'s fields) keep their names; the
brief's table does not cover them.

### `Instance`

The brief recommended keeping `Instance` (§10.4 point 1): under a forwarder
the clean name costs a field rename in 37 exported server types that no
alias forwards. The owner chose `Elements`; with the move in one release it
is part of the same break, not a special case:

- The 37 server structs embed `*specserver.Elements` (all 37 embed the pointer); their promoted field
  becomes **`.Elements`** (in-repo `.Instance` is selected 87 times, brief
  §10.1, 72 of them in non-test files, measured at 45d819500). The CHANGELOG names it in the move's migration note.
- **Migration:** a selector `srv.Instance` becomes `srv.Elements`; a
  composite literal key `Instance:` becomes `Elements:`. Methods promoted
  through the embedded value (`srv.Foo()`) are unaffected.
- **Not affected: `SelfHeld` and `Wrapper`.** They keep their names
  (table). Neither embeds `Instance`: `SelfHeld` holds `srv *Server` and
  `host HostHandlers` (cluster/spec/selfheld.go:190-193 at 45d819500), `Wrapper` holds
  `srv contract.ClusterServer` and `queue Queue`
  (cluster/spec/wrapper.go:14-17 at 45d819500) — read at `45d819500` for this ADR, not
  in the brief. `Hooks`, which names the type in an unexported field, is
  removed by the cleanup wave ([#682](https://github.com/thingfabric/go-fabric/issues/682)).
- Measured at 45d819500: none of the 37 embedding files declares a field or
  method `Elements`; test files add one embedding each (`*spec.Instance` 1,
  `spec.SelfHeld` 1). Unverified: methods of these types declared in other
  files, which could still make the embedding ambiguous.

## Migration

Pre-1.0 policy, owner 2026-12-04: no deprecation window before v1.0; a
break is announced in the CHANGELOG with a migration note and the four
consumers migrate in the same wave.

| Step | What happens |
| --- | --- |
| 1. Cleanup wave ([#682](https://github.com/thingfabric/go-fabric/issues/682)) | every deprecated identifier removed, among them `EmitOn`, `Hooks` and the generated `Emit<Event>` of 44 packages (`hull.go:286-293`); the base the move starts from |
| 2. The move ([#683](https://github.com/thingfabric/go-fabric/issues/683)), one release | the 68 runtime identifiers leave `cluster/spec` and arrive in `cluster/specserver` under the names of the table; the 13 helpers cross through the one-way seam; error texts `"spec: "` → `"specserver: "`; the 37 structs' promoted field `.Instance` → `.Elements`; `layers.json:7` gains the package; the generator and every in-repo importer switch; CHANGELOG with the migration note (apidiff lists each removal, `Makefile:132-134`; its report is unverified, brief §8); reachability, cover and test snapshots regenerate where they move |
| 3. Consumers, same wave | the four consumers migrate to the release (impact below) |

**The generator** is rebuilt in the move. `server_gen.go` is written by
`script/clustergen/hull.go` (import at `:177`, `:398`; 50 `spec.`
emissions), `declare.go` (4, `:551-552`) and `quiet.go` (1): they gain the
second import and write `specserver.` with the new names. `gen.go` writes
`definition_gen.go` (import `:634-645`, 107 emissions, vocabulary only:
unchanged) and the generated test (`:2091-2092`), whose `TestTypedServer`
then names `specserver.New`, `Selection`, `Config`. Generated doc comments
that name `spec.Err…` (`hull.go:287`) follow. `script/devicegen/main.go`
names `cluster/spec` as a directory (`:50`) and contains no `spec.`
qualifier. `go test ./script/clustergen/...` holds the result. The
generated packages keep their shape: `Server` still embeds `Wrapper`, and
`Declare.ClusterDeclaration()` returns the moved `ClusterDeclaration`.

**`New` changes meaning between the packages**: `spec.New` returned an
`*Instance`, `specserver.New` returns a `*Server`. A consumer who swaps only
the import fails to compile (two arguments against three) — loud, not
silent; the migration note puts the pair on one line.

**The error-text prefix** of the 20 runtime error variables becomes
`"specserver: "`. `errors.Is` against the moved variables is unaffected;
the CHANGELOG warns everyone who matches on the text instead.

**Docs that move with it:** `cluster/spec/doc.go` (calls the package "the
runtime half", `:4`), `docs/getting-started/device.md`,
`docs/guides/ports.md`, `docs/guides/migrating-to-the-facade.md`,
`docs/matterjs-comparison.md`, `docs/roadmap.md`, the migration guide,
CHANGELOG.

**Consumer impact** (root package `cluster/spec` only; `.claude/` worktrees
excluded). The four consumers, at the commits named above:

| Repo @ commit | Non-test files | Vocabulary | Runtime |
| --- | --- | --- | --- |
| openccu-loom `299ca47b` (go-fabric v0.31.0) | 4 | `Errorf`, `ValueOf`, `Nullable` | `New`, `Options`, `Instance` in `internal/config/validate.go:444` and `internal/north/matteradapter/assembler.go:531-532` |
| — tests | 13 | `Nullable`, `List`, `Attr*`, `ValueOf`, `StatusError`, `DecodeRequest` | `Server` (`tests/integration/matter_device_layer_conformance_test.go:149`, `internal/north/matteradapter/device_layer_guard_test.go:126`) |
| go-ha2fabric `c6a2ad7` (v0.32.0) | 0 (6 tests) | `ValueOf`, `NullOf`, `Encodable`, `AttrFeatureMap`, `DecodeUint`, `DecodeNullable`, `Uint8` | 0 |
| go-fabric-ui `0eb60f8` (v0.32.0) | 1 (`fabricui/gofabric/node.go`) | `Nullable`, `List`, `NullOf`, `Attr*`, `Cluster`, `Lookup`, `Direction`, `Request`, `Response` | 0 |
| go-fabric-server `aade69a` (v0.33.0) | 1 (`bridgeapi/kit.go`) + 1 test | `Field`, `AttributeField`, `CommandField`, `Lookup`, `Cluster`, `Request`, `Response`, `Encodable`, `DecodeAttribute`, `Convert`, `Stored`, `Nullable` | 0 |

Only openccu-loom migrates, in the same wave: two non-test files and two
test files, with the renames `spec.New` → `specserver.NewElements`, `spec.Options` →
`specserver.Selection`, `spec.Instance` → `specserver.Elements`,
`spec.Server` → `specserver.Server`. Whether its code selects the promoted
`.Instance` field of a `cluster/<family>` server is unverified.
go-fabric-server's exception (`internal/arch/arch_test.go:100-110`) becomes
an ordinary facade entry: `cluster/spec` then *is* vocabulary. The impact
measures the migration; it decides nothing.

## Compared with the others and with before, the right cut

- **Compared with matter.js.** Equal on the line that matters (`@matter/types`
  | `@matter/node`). Coarser on purpose where matter.js separates model and
  types: its cluster types are built from the model (`ClusterType(model)`,
  `ClusterType.ts:108`); ours are generated Go values, so model and codec
  have one reader. For the host: one import per cluster carries
  definition, typed state and typed server, where matter.js's server imports
  two (`OnOffServer.ts:14-15`). Where matter.js goes further: its separation
  reaches the per-cluster artefacts; ours stops at the root package
  (decision 5).
- **Compared with matterjs-server and chip:** not read for this decision; no
  claim.
- **Compared with before.** The path states the role. The client and
  controller machinery stop importing a package with `contract`, `clock` and
  `cluster` behind it. A host guard allows `cluster/spec` and refuses
  `cluster/specserver` without an exception; openccu-loom's two reaches into
  the runtime become visible as such. The renames give the runtime Go's own
  shape (`specserver.New` returns the `Server`, `Config` configures it) and
  a short form of matter.js's name for the element set: matter.js calls it
  `ValidatedElements` (`ValidatedElements.ts:60`); `Elements` is ours.
- **The right cut.** Module: vocabulary for everyone, runtime for server
  authors (`cluster/<family>`, `device`, `endpoint`, `bridge`, `node`).
  Host: vocabulary, the generated typed forms, `node`/`device`. What the
  split does **not** give: link-level separation — a definition package
  imports the runtime through `server_gen.go`, so importing
  `cluster/spec/onoff` still links it; and no guard against `onoff.Server`,
  which is host API by design.
- **Is it the best architecture?** The cut, the name, the borderline
  placement, the generated packages and the seam are the brief's
  recommendations. The renames were decided against the brief's
  recommendation (one change per release), and `Instance` → `Elements`
  against its recommendation to keep the name; the brief weighed both under
  a forwarder. With the pre-1.0 policy the move is one announced break, so
  the cost the brief named — an unforwardable field rename in 37 exported
  structs — becomes one more line in the same migration note. The owner
  decided; the reasons are on record here.

## Consequences

- `cluster/specserver` exists from the move's release and is the runtime's
  path; `cluster/spec` is the model vocabulary alone, its imports `im`,
  `tlv`, `schema` (and the seam `internal/vocabseam`).
- `script/archcheck/layers.json` lists `cluster/specserver` in
  *model-and-protocol*.
- A one-way `internal/` seam carries the 13 crossing helpers.
- The move's release carries the renames, the `.Instance` → `.Elements`
  promoted field and the error-text prefix as one announced break; the four
  consumers migrate in the same wave.
- Unverified (brief §8): apidiff's report of the move; the cut for the 77 test files and
  `export_test.go`, and coupling the type checker does not record
  (structural interface satisfaction, reflection); how
  `script/coverfloor/floors.go`, `script/citecheck` and `script/testparity`
  key `cluster/spec` (`script/reachability/inventory.json` has 31 lines
  naming it); go-fabric-server after it consumes v0.34.0 (#674).

## Amendment of 2026-12-07 — the keep step is public API

Owner decision (wizard of 2026-12-07, wave v0.36.0 B8): the step "stored,
then the server's own copy, then the listeners" is public API of
`cluster/specserver` — `Server.SetAttributesKept(origin, patch, keep)` and
`Tx.SetAttributesKept(origin, patch, keep)`, beside `SetAttributes`,
`SetAttributesFrom` and `Tx.SetAttributes` — and `internal/specseam`, whose
last hook (`SetAttributesStored`) carried it for the camera servers alone,
is removed. `keep` runs under the server's lock, once the values are stored
and before any listener is told — an open controller write's commit, which
a Set joins and tells from its own goroutine, included; a refused Set runs
nothing; `keep` must not call the server or block. This reverses the
seam's earlier rule that a store callback is no affordance of the public
server (decision 682). Reason: a third party's server that keeps its own
copy of a stored attribute has the camera's need, and a step only the
module's own servers can reach makes a two-class API. The Tx form is
needed because "store through a Tx, keep the copy, commit" does not hold
the order while a write's window is open
(`cluster/specserver/tx_stored_order_test.go`); the two forms hold it
there by measurement (`kept_window_test.go`).

## Amendment of 2026-12-07 — the transaction and the store reaction are public API

Wave v0.36.0, PR B (B4) and W8c (decision A78). Two more steps of the
runtime leave `internal/`:

- **The host set as a transaction.** `(*specserver.Server).Begin() *Tx`
  collects a host set — `Tx.SetAttributes(origin, Patch)`,
  `Tx.SetAttributesKept`, `Tx.MarkChanged`, `Tx.MarkQuietChanged` — and
  `Tx.Commit` tells it once: the data version advanced once, before any
  listener is told, then one change per origin. A server outside
  `cluster/` that touches several attributes in one set has the module's
  own servers' means.
- **The reaction around every store.** `specserver.Config.AroundStore`,
  set once at construction, runs around every path that stores attribute
  values — `Set`, `SetAttributes`, `SetAttributesFrom`,
  `SetAttributesKept`, `Tx.SetAttributes`, `Tx.SetAttributesKept` and
  `MatterWrite` — once per call, with a `store` continuation it calls at
  most once (not calling it refuses the call). A server that wraps a
  `Server` sets it instead of shadowing the store methods, so no store
  path, the embedded field's included, passes the reaction by; the
  thermostat UI's KeypadLockout save and HeldBooleanState's StateChange
  event are the module's two users. A hook after the store alone was the
  alternative; it carries neither a save that must succeed first and may
  refuse nor the serialisation of a store with its event.

With these and the keep step above, `internal/specseam` is gone, and the
Context's list of the runtime's imports (`internal/specseam`) and decision
6's crossing seam read as history: the vocabulary helpers the runtime
needs still cross through `internal/vocabseam`, in the asserted-once form
of [ADR 0035](./0035-module-private-seams.md) decision 2.
