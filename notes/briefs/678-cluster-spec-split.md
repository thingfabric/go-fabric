# Decision brief: #678 — split `cluster/spec` into model vocabulary and server runtime

Draft of an ADR for the owner's wizard; no code. Read at go-fabric `45d819500`
(`git status` clean apart from this file when §1 was measured), matter.js
`db91886cb` (= `parity/schema.json:7` `sourceCommit`, the checkout's HEAD).
Consumers (§4) at openccu-loom `299ca47b` (main), go-ha2fabric `c6a2ad7`
(branch `lift/go-hamapping-v0.11.2`), go-fabric-ui `0eb60f8` (main),
go-fabric-server `aade69a` (branch `lift/go-fabric-v0.33.0`, i.e. before it
consumes #674). Everything without `file:line` is in §8 (unverified).

**Method of §1.** `go doc -all ./cluster/spec` for the exported list; a
throwaway `go/types` script (not committed) that records, per top-level
declaration of the 35 non-test files, every package-level object it uses, and
checks a proposed assignment for references from the vocabulary half to the
runtime half. Test files (77, of which 13 `package spec`) were not analysed.

## 1. Inventory (measured)

### 1.1 The cut that type-checks

266 exported top-level identifiers: **196 vocabulary, 70 runtime**. With the
assignment below the script reports **0** references vocabulary → runtime.

| Half | Files (whole) | Moved in by symbol | Imports of the module |
| --- | --- | --- | --- |
| **Vocabulary** — model, conformance, codec, JSON, value forms, ids, registry, status | `model.go`, `conformance.go`, `schema_conformance.go`, `codec.go`, `value.go`, `node_encode.go`, `json.go`, `decode_value.go`, `peer_state.go`, `ids.go`, `mei.go`, `redact.go`, `registry.go` | from `instance.go`: `Attr*` (6), `Context`, `CheckFeatures`, `EnumSupported`, `ErrUnknownFeature`, `ErrFeatureSelection`, `Cluster.ResponseOf` (`:104`, `:112`, `:345`, `:505`); from `write.go`: `StatusError`, `Errorf`, `CarriesStatus`, `StatusOf`, `UintMax`, `IntRange`, `StringLength` (`:25-78`, `:791-833`); from `typed.go`: `StateReader`, `Convert`, `Assign` (`:92`, `:364`); `Stored` (`stored.go:16`); `EmptyListDefault` (`patch.go`, used by 19 generated definitions) | `im`, `tlv`, `schema` only (`codec.go:12-13`, `model.go:11`, `schema_conformance.go:9`) |
| **Runtime** — what a server derives from a definition, the generic server, its parts, the typed adapters | `instance.go`, `write.go`, `bound_expr.go`, `field_conformance.go`, `patch.go`, `payload_form.go`, `request_check.go`, `written.go`, `server.go`, `write_window.go`, `quiet.go`, `notify.go`, `markchanged.go`, `selfheld.go`, `hooks.go`, `typed.go`, `wrapper.go`, `fabric_scope.go`, `declaration.go`, `specseam.go` | — | adds `contract`, `clock`, `cluster`, `internal/valueenc`, `internal/specseam` (`server.go:16-19`, `payload_form.go:12`, `specseam.go:9-10`) |

Runtime, all 70: `Instance`, `New`, `Options`, `Peers`; `Server`, `NewServer`,
`ServerConfig`, `Source`, `Sink`, `CommandHandler`; `SelfHeld`, `NewSelfHeld`,
`InvokeHeld`, `RequestOf`, `Hooks`, `HostHandlers`, `Events`, `WriteVeto`;
`Wrapper`, `NewWrapper`, `NewWrapperOn`, `Queue`; `PatchValuer`, `SetPatch`,
`StateOf`, `OnChangedOf`, `OnChangedAsyncOf`, `OnWriteOf`, `HandleOn`,
`HandlerOf`, `EmitOn`, `ChangesOf`, `MarkChangedOf`; `AttributeSetter`,
`BeforeWriteSetter`, `ChangeMarker`, `CommandRegistrar`, `EventEmitting`;
`AdmitRequest`, `CheckResponse`, `CheckResponseAsWritten`, `CheckWritten`,
`HandForm`, `SplitHandForm`, `MapFields`, `FieldMap`, `VerifyFieldMaps`,
`DefinitionFormer`; `ClusterDeclaration`, `HookError`; 20 `Err*` of server,
instance, typed form and field conformance. No runtime type is generic (the
five generic types are `codec.go:144, :330, :441, :453` and `value.go:33`).

### 1.2 Where the issue's own list is off

- `ClusterDeclaration` is **runtime**, not vocabulary: it carries a
  `contract.ClusterServer`, an `Options` and an `Attach func(srv)`
  (`declaration.go:33-60`) and is "the kit's form, not one a host writes"
  (`:26-27`). "Host-facing" and "model" are two axes; the import path can
  express only one, and the dependency direction picks model | runtime.
- `DecodeAttribute`, `Stored`, `Convert` are **vocabulary**: pure value forms
  (decoded → stored → typed) without `Instance` or `Server`
  (`peer_state.go:49`, `server.go:1146-1175`, `typed.go:364-372`). Placing them
  in the runtime would make `specjson` and `controller/client` import it.

### 1.3 Who needs which half (non-test files, by the script's assignment)

| Importer | Vocabulary ids | Runtime ids |
| --- | --- | --- |
| `client/interaction`, `controller/{client,commissioner,camera,attestation,softwareupdate}`, `controller/*.go`, `groups`, `binding`, `fabrictest`, `internal/valuejson`, `cluster/spec/specjson`, `examples/reference-controller` | all | **0** |
| generated `definition_gen.go` (135 files) | 98 | **0** |
| generated `server_gen.go` (132 files) | 5 (`List`, `Values`, `StateFrom`, `StateReader`, `Assign`) | 26 |
| `cluster/<family>` servers (164 files) | 44 | 38 |
| `device` 13, `endpoint` 7, `node` 5, `examples/reference-bridge` 5, `bridge` 3 (`Instance`, `HandForm`, `CheckWritten`), `surface` 1 (`Options`), `spectest` 1 (`Server`) | yes | as counted |

The whole client and controller side never names a runtime identifier, yet
imports a package that imports `contract`, `clock` and `cluster`.

### 1.4 What crosses the cut unexported

13 unexported vocabulary helpers the runtime uses and that have no exported
equivalent: `held` (`model.go:200`), `nullable` (`codec.go:336`),
`checkElementIDs` (`ids.go:97`), `arg`, `lhsOf`, `rhsOf`, `assessInner`
(`conformance.go:235-291`), `fabricIndexFieldID` (`json.go:361`),
`Cluster.responseOf` (`instance.go:354`), `featuresOnly` (`instance.go:99`),
`nullableType` (`typed.go`), `stored`, `underlying` (`server.go:1146, :1169`).
One method of a vocabulary type, `Command.payloadType` (`payload_form.go:177`),
becomes a runtime function.

## 2. Options

Layer today: `cluster/spec` and `cluster/spec/...` are *model-and-protocol*
(`script/archcheck/layers.json:7`); `cluster/...` is *servers* (`:8`); the most
specific pattern wins (`script/archcheck/doc.go:28-34`). The generated
packages import the runtime (`server_gen.go`), so the runtime package must be
listed in *model-and-protocol* by name, as `cluster/wire` is (`:7`) —
otherwise `cluster/...` claims it for *servers* and every definition package
imports upward.

| | Cut | Import graph | Verdict |
| --- | --- | --- | --- |
| **A** | Vocabulary stays `cluster/spec`; runtime moves to a new package | `im, tlv, schema ← cluster/spec ← <runtime> ← cluster/spec/<cluster> ← cluster/<family>, device, …` | **Recommended.** The most-imported half does not move: 196 identifiers, every definition, every client, the hosts' `Nullable`. |
| B | No split; README names `cluster/spec` host vocabulary | unchanged | Cheapest. The path cannot say what a host may use; the client side keeps the server runtime's imports. |
| C | Three packages as matter.js: model, codec, runtime | `codec ← model ← runtime` (`model.go` uses `Node`, `FieldError`; `codec.go` needs only `IntRange`, `UintMax`, `StringLength`) | Possible, no reader for it: no importer of §1.3 or §4 needs codec without model. |
| D | Runtime stays `cluster/spec`; vocabulary moves | reverse of A | Classic alias direction (§5), but 196 identifiers move for every importer and `spec` ends up naming the server runtime. |

Names for A's runtime package:

| Name | For | Against |
| --- | --- | --- |
| **`cluster/specserver`** | Says what it is; sibling of `cluster/wire`; `specserver.Server`, `.Instance`, `.New` keep their identifiers | Longer |
| `cluster/server` | Shortest | `server.Server`, `server.ServerConfig` stutter — revive's `exported` rule is on (`.golangci.yaml:83`; that it flags stutter here: unverified) |
| `cluster/spec/runtime` | The issue's hint | Collides with stdlib `runtime`; sits in the definitions' namespace, which go-fabric-server's guard allows by pattern (`internal/arch/arch_test.go:163`) — the guard would admit exactly what the split is meant to let it refuse; `doc.go:4` already uses "runtime half" for the whole package |

Generated packages (`cluster/spec/<cluster>`): stay one package per cluster,
importing both halves. `definition_gen.go` is vocabulary only, `server_gen.go`
runtime (§1.3), so a per-cluster split is mechanically possible — and wrong
for the host: two imports per cluster, a third package named `onoff` beside
`cluster/onoff` and `cluster/spec/onoff`, and `Declare.Initial` (a `Patch`)
would tie the two together anyway.

## 3. matter.js

Three packages with one-way dependencies:

| Package | Depends on | Holds |
| --- | --- | --- |
| `@matter/model` | `@matter/general` (`packages/model/package.json:32-33`) | elements, aspects (`aspects/Conformance.ts:18`), `ClusterModel` (`models/ClusterModel.ts:25`), logic (`logic/SecretRedaction.ts:17`) |
| `@matter/types` | general, model (`packages/types/package.json:34-36`) | codec from the model (`tlv/TlvOfModel.ts:99`), `ClusterType(model)` (`cluster/ClusterType.ts:63, :104-110`), `StatusResponseError` (`common/StatusResponseError.ts:18`), the generated cluster namespaces (`clusters/on-off.d.ts:7`) |
| `@matter/node` | general, model, types, protocol (`packages/node/package.json:38-42`) | `ClusterBehavior.for` (`behavior/cluster/ClusterBehavior.ts:121-130`), `ValidatedElements` (`behavior/cluster/ValidatedElements.ts:60`), `ValueValidator` (`behavior/state/validation/ValueValidator.ts:56`) |

Per cluster it generates two artefacts in two packages: the type in
`@matter/types` and the behavior in `@matter/node`
(`behaviors/on-off/OnOffBehavior.ts:7, :9, :19`); the hand-written server
imports both (`behaviors/on-off/OnOffServer.ts:14-15, :30`). Option A's cut is
matter.js's line between `types` and `node`; `FeatureSelectionErrors` is model
there (imported from `@matter/model`, `ValidatedElements.ts:8`), which is why
`CheckFeatures` is vocabulary in §1.1, and `StatusResponseError` is `types`,
which is why `StatusError` is.

## 4. Consumer impact (root package `cluster/spec` only; `.claude/` worktrees excluded)

| Repo @ commit | Non-test files | Vocabulary | Runtime |
| --- | --- | --- | --- |
| openccu-loom `299ca47b` (go-fabric v0.31.0) | 4 | `Errorf`, `ValueOf`, `Nullable` | `New`, `Options`, `Instance` in `internal/config/validate.go:444` and `internal/north/matteradapter/assembler.go:531-532` |
| — tests | 13 | `Nullable`, `List`, `Attr*`, `ValueOf`, `StatusError`, `DecodeRequest` | `Server` (`tests/integration/matter_device_layer_conformance_test.go:149`, `internal/north/matteradapter/device_layer_guard_test.go:126`) |
| go-ha2fabric `c6a2ad7` (v0.32.0) | 0 (6 tests) | `ValueOf`, `NullOf`, `Encodable`, `AttrFeatureMap`, `DecodeUint`, `DecodeNullable`, `Uint8` | 0 |
| go-fabric-ui `0eb60f8` (v0.32.0) | 1 (`fabricui/gofabric/node.go`) | `Nullable`, `List`, `NullOf`, `Attr*`, `Cluster`, `Lookup`, `Direction`, `Request`, `Response` | 0 |
| go-fabric-server `aade69a` (v0.33.0) | 1 (`bridgeapi/kit.go`) + 1 test | `Field`, `AttributeField`, `CommandField`, `Lookup`, `Cluster`, `Request`, `Response`, `Encodable`, `DecodeAttribute`, `Convert`, `Stored`, `Nullable` | 0 |

Under A only openccu-loom migrates: two non-test files and two test files.
go-fabric-server's exception (`internal/arch/arch_test.go:100-110`) becomes an
ordinary facade entry: `cluster/spec` then *is* vocabulary. Under D all four
migrate every line. The impact measures the migration; it decides nothing.

## 5. Deprecation path (for A)

**The constraint.** The runtime imports the vocabulary. `cluster/spec` can
therefore not forward to the runtime's new package (import cycle); README's
"lands the new name first and leaves the old one delegating to it"
(`README.md:175-176`) is not buildable in that direction.

**Recommended: new path first, physical move at the removal.**

| Release | `cluster/spec` | `cluster/specserver` | Guards |
| --- | --- | --- | --- |
| v0.35.0 (not v0.34.0, issue) | unchanged code; the 70 identifiers marked `Deprecated:` naming their new path and v0.37.0 | new: aliases for the types (none generic, §1.1), forwarding functions (seven generic: `HandleOn`, `HandlerOf`, `OnChangedOf`, `OnChangedAsyncOf`, `OnWriteOf`, `StateOf`, `RequestOf`), `var Err… = spec.Err…` | apidiff: additions only; `### Deprecated`; `layers.json:7` gains the package; generator and in-repo importers switch now |
| v0.36.0 | kept | kept | — |
| v0.37.0 (second minor after, `README.md:177-180`) | the 70 removed; the 13 helpers of §1.4 leave through a one-way seam | the implementation moves in; aliases become the definitions | 70 `removed` lines, each under `### Removed` (`Makefile:132-134`); reachability and test snapshots regenerate |

It keeps the window to the letter for the consumer (old name works, warning
visible, two minors) and departs from README only in which side holds the
body. Alternatives: suspend the window and move in one release (measured
impact: openccu-loom only, but the window covers the unknown embedder,
`README.md:164-180`); or move both halves and leave `cluster/spec` a
forwarder that is then deleted (README's direction, everyone migrates).

**Generator.** `server_gen.go` is written by `script/clustergen/hull.go`
(import at `:177`, `:398`; 50 `spec.` emissions), `declare.go` (4, `:551-552`)
and `quiet.go` (1): they gain the second import and re-qualify the runtime
identifiers. `gen.go` writes `definition_gen.go` (import `:634-645`, 107
emissions, vocabulary only: unchanged) and the generated test (`:2091-2092`),
whose `TestTypedServer` names `NewServer`, `Options`, `ServerConfig`.
`script/devicegen/main.go` names `cluster/spec` as a directory (`:50`) and
contains no `spec.` qualifier. `go test ./script/clustergen/...` holds the result.

**Docs.** `doc.go` (calls the package "the runtime half", `:4`), five pages
that name runtime identifiers (`docs/getting-started/device.md`,
`docs/guides/ports.md`, `docs/guides/migrating-to-the-facade.md`,
`docs/matterjs-comparison.md`, `docs/roadmap.md`), README's deprecation table
(`README.md:196-200`), the migration guide, CHANGELOG.

## 6. Architecture standard

- **Compared with matter.js.** Equal on the line that matters (types | node).
  Coarser on purpose where matter.js has model | types: its cluster types are
  built from the model (`ClusterType(model)`, `ClusterType.ts:108`); ours are
  generated Go values, so model and codec have one reader (§2 C). Better for
  the host: one import per cluster carries definition, typed state and typed
  server, where matter.js's server imports two (`OnOffServer.ts:14-15`). Not
  the same: matter.js's separation reaches the per-cluster artefacts; ours stops
  at the root package (decision 5).
- **Compared with chip:** not read; no claim.
- **Compared with before.** The path states the role. The client and controller
  machinery stop importing a package with `contract`, `clock` and `cluster`
  behind it (§1.1, §1.3). A host guard allows `cluster/spec` and refuses
  `cluster/specserver` without an exception; openccu-loom's two reaches into
  the runtime (§4) become visible as such.
- **Right cut.** Module: vocabulary for everyone, runtime for server authors
  (`cluster/<family>`, `device`, `endpoint`, `bridge`, `node`). Host:
  vocabulary, the generated typed forms, `node`/`device`. What the split does
  **not** give: link-level separation — a definition package imports the
  runtime through `server_gen.go`, so importing `cluster/spec/onoff` still
  links it; and no guard against `onoff.Server`, which is host API by design.
- **Is A the best architecture?** Yes. B copies a limitation into the
  README; C adds a boundary nobody reads; D names the runtime `spec`.

## 7. Open decisions (for the wizard; recommended first)

1. **The cut.** (A) vocabulary stays `cluster/spec`, runtime gets its own
   package — the dependency direction's own line, and the half everyone
   imports does not move. (B) no split, README records host vocabulary. (C)
   three packages as matter.js. (D) vocabulary moves, `spec` stays runtime.
2. **Name of the runtime package.** (A) `cluster/specserver` — no stutter, no
   stdlib collision, outside the definitions' namespace. (B) `cluster/server`
   — shortest, likely needs renames or a lint exception. (C)
   `cluster/spec/runtime` — admitted by the hosts' definition pattern.
3. **Deprecation mechanics.** (A) new path first as forwarder, body moves at
   the removal (v0.35.0 → v0.37.0) — the only window-compliant route without
   moving the vocabulary. (B) one-release move with the window suspended. (C)
   both halves move, `cluster/spec` forwards and is deleted.
4. **Borderline identifiers** (§1.1, §1.2). (A) value forms (`Stored`,
   `Convert`, `Assign`, `DecodeAttribute`), status (`StatusError`, `Errorf`,
   `StatusOf`, `CarriesStatus`) and feature judgement (`CheckFeatures`,
   `Context`, `EnumSupported`) are vocabulary — keeps `specjson`, the clients
   and a host's handler off the runtime, and follows matter.js's placement
   (§3). (B) they go with the runtime — smaller vocabulary, but `specjson`
   imports the runtime.
5. **Generated packages.** (A) one package per cluster, importing both — the
   developer's view. (B) split per cluster as matter.js — link-level
   separation, two imports per cluster for every host.
6. **The 13 crossing helpers** (§1.4). (A) a one-way `internal/` seam, the
   module's existing form (`cluster/spec/specseam.go:13-21`, README
   `:123-127`) — no public surface nobody asked for. (B) export them from
   `cluster/spec`.
7. **Renames at the move.** (A) none: `specserver.New` still returns the
   `*Instance` — one change per release. (B) clean up names (`New` →
   `NewInstance`) in the same step.

## 8. Unverified

- apidiff's verdict on v0.35.0's forwarders and on v0.37.0's swap of an alias
  for a defined type of the same name; not run.
- That revive's `exported` rule flags `server.Server`, and that staticcheck's
  SA1019 fires on in-repo uses of the deprecated names (`.golangci.yaml:59`
  `disabled-checks` not read).
- The cut for the 77 test files and `export_test.go`; coupling the type
  checker does not record (structural interface satisfaction, reflection).
- That `TestLayering` reports a definition package importing a *servers*
  package; taken from `script/archcheck/doc.go:28-34`.
- How `script/coverfloor/floors.go`, `script/citecheck` and
  `script/testparity` key `cluster/spec` (`script/reachability/inventory.json`
  has 31 lines naming it).
- go-fabric-server and go-ha2fabric were read on lift branches, not `main`;
  go-fabric-server after it consumes v0.34.0 (#674) was not read.
- matter.js beyond the cited lines; chip: nothing read.

## 9. Owner decisions (2026-12-04)

1. Cut: (A) vocabulary stays `cluster/spec`, the runtime moves out.
2. Name: (A) `cluster/specserver`.
3. Mechanics: (A) new path first as forwarder (v0.35.0), the body moves at the
   removal (v0.37.0).
4. Borderline identifiers: (A) vocabulary.
5. Generated packages: (A) one package per cluster.
6. Crossing helpers: (A) one-way `internal/` seam.
7. Renames: **(B) names are cleaned up at the move** — against this brief's
   recommendation (7A); the owner saw the reasons. §10 is the table.

## 10. Rename table (decision 7B)

### 10.1 What an alias can rename, and what it cannot (decides the table)

| Kind | New name in v0.35.0 | Consequence |
| --- | --- | --- |
| Type | `type Selection = spec.Options` | Works. `%T`, reflection and messages print `spec.Options` until v0.37.0 |
| Function, also generic | wrapper under the new name | Works |
| `var Err…` | `var ErrX = spec.ErrX` | Works; `errors.Is` holds across both names |
| **Method, struct field** | — | **Not renamable**: an alias has its target's methods and fields. Out of the cleanup; one would be an unforwarded break in v0.37.0 |
| **Embedded field** | follows the name written at the embedding site | Renaming an embedded type renames the promoted field of every struct that embeds it — public API of *that* package, outside this window |

Measured for the last row: `spec.Instance` is embedded in 37 exported server
structs (and `.Instance` selected 87 times), `spec.SelfHeld` in 31, and every
generated typed server is `type Server struct{ spec.Wrapper }`
(`script/clustergen/hull.go:193`, 132 packages). These three keep their names.

### 10.2 The table — 14 renamed, 55 unchanged, 1 not carried over

| `spec.` | `specserver.` | Reason |
| --- | --- | --- |
| `Instance` | unchanged | embedded in 37 exported structs (§10.1); matter.js's name is `ValidatedElements` (`packages/node/src/behavior/cluster/ValidatedElements.ts:60`) — see §10.4 |
| `New` | **`NewInstance`** | a bare `New` must return the package's main type, the server |
| `Options` | **`Selection`** | it is the feature selection plus the optional elements (`instance.go:44-55`); `Options` beside a config says nothing |
| `Peers` | **`Siblings`** | resolves a *sibling attribute* (`write.go:112`); "peer" is a node everywhere else in the module |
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
| `Hooks` | unchanged | embedded by self-held servers |
| `HostHandlers` | unchanged | exact |
| `Events` | unchanged | field-like part of `Hooks` |
| `WriteVeto` | unchanged | exact |
| `Wrapper` | unchanged | promoted field of 132 generated servers |
| `NewWrapper` | unchanged | — |
| `NewWrapperOn` | unchanged | — |
| `Queue` | unchanged | exact |
| `PatchValuer` | **`Patch`** | it *is* a generated Patch (`typed.go:83`); `-er` of a method it does not have |
| `SetPatch` | unchanged | — |
| `StateOf` | unchanged | `Of` names the type argument |
| `OnChangedOf` | **`OnChanged`** | a function and a method may share a name; the suffix only avoided a clash that does not exist. matter.js's event is `<attr>$Changed` (`packages/node/src/behavior/cluster/ClusterEvents.ts:134`) |
| `OnChangedAsyncOf` | **`OnChangedAsync`** | as above |
| `OnWriteOf` | **`OnWrite`** | as above; the generated method is `Server.OnWrite` |
| `HandleOn` | **`Handle`** | as above; the generated methods are `Handle<Command>` |
| `HandlerOf` | unchanged | adapter, `Of` names its type arguments |
| `EmitOn` | **not carried over** | deprecated, removable since v0.25.0 (`README.md:215`) — see §10.4 |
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
| `ClusterDeclaration` | unchanged | `Declaration` is `device.Declaration`, whose method is `ClusterDeclaration()` (`device/options.go:101`) |
| `HookError` | unchanged | — |
| `ErrConformance`, `ErrEnumValueConformance`, `ErrUnknownEnumValue` | unchanged | matter.js's `ConformanceError`, `EnumValueConformanceError`, `UnknownEnumValueError` (`packages/protocol/src/action/errors.ts:108, :123, :99`) |
| `ErrNoDefinition`, `ErrUnknownElement`, `ErrDisallowed` | unchanged | `NewInstance`'s refusals |
| `ErrNotReportable`, `ErrNoMarkChanged` | unchanged | — |
| `ErrNotAccepted`, `ErrNotHeld` | unchanged | — |
| `ErrFabricScoped`, `ErrNotServed`, `ErrInvalidValue`, `ErrNotEmitted`, `ErrMissingHandler`, `ErrNotMounted` | unchanged | — |
| `ErrNotSettable`, `ErrNoHandlers`, `ErrNoEvents`, `ErrNoWriteVeto` | unchanged | — |

None of the 14 new names is declared in `cluster/spec` today (grep of the
top-level declarations), so the body can move in under them in v0.37.0.

### 10.3 Does the forwarder of v0.35.0 still carry? Yes.

- `cluster/specserver` holds the new names as aliases, wrappers and variable
  copies of the old ones; the 70 in `cluster/spec` are marked `Deprecated:`,
  each naming its **new name**, not only its new path. No cycle (§5).
- **`New` changes meaning between the packages**: `spec.New` returns an
  `*Instance`, `specserver.New` a `*Server`. A consumer who swaps only the
  import fails to compile (two arguments against three) — loud, not silent.
  The migration guide needs the pair on one line.
- **Generator: yes, the new names from v0.35.0.** `hull.go` (50 emissions,
  import `:177`, `:398`), `declare.go:551-552` and `quiet.go` write
  `specserver.` with the new names; `gen.go:2091-2092`'s generated test writes
  `specserver.New`, `Selection`, `Config`. The generated packages' own API
  does not move: the aliases are the same types, `Server` still embeds
  `Wrapper`, `Declare.ClusterDeclaration()` still returns the same type.
  Generated doc comments that name `spec.Err…` (`hull.go:287`) follow.
- In v0.37.0 the body moves in under the new names; the consumer who migrated
  in the window changes nothing.

### 10.4 Open points

1. **`Instance`.** Kept for the 37 promoted fields. The clean name would be
   `Elements` (matter.js: `ValidatedElements`); it costs a field rename in 37
   exported server types that no alias forwards.
2. **`EmitOn`** is still called by every generated deprecated `Emit<Event>`
   (`hull.go:286-293`, 44 packages), both removable since v0.25.0. Remove
   both before v0.35.0, or `EmitOn` moves as a 71st name.
3. **The `"spec: "` prefix** of the 20 error texts: unchanged through the
   window (same variables); whether it becomes `"specserver: "` in v0.37.0 is
   a behaviour change to announce or to decline.
4. **Fields and methods** (`ClusterDeclaration.Elements` of type `Selection`,
   `ServerConfig`'s fields) are outside the cleanup (§10.1).
5. Unverified: apidiff's verdict on `device.Declaration`'s signature naming
   the alias; whether the 37 and 31 embedding counts hold for test files.
