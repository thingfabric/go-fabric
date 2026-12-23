# Decision brief: #674 — specjson field lookup by ids, and what really ends the `bridgeapi → cluster/spec` exception

Draft for the owner's wizard; no code. Read at go-fabric `814af194a` (v0.33.0),
go-fabric-server `aade69a` (requires go-fabric v0.33.0, `go.mod:7`), matter.js
`db91886cb` (= `parity/schema.json:7` `sourceCommit`). Consumer grep (§6) at
openccu-loom `64547d42`, go-ha2fabric `c6a2ad7`, go-fabric-ui `0eb60f8`,
go-fabric-server `aade69a`. Everything not listed with `file:line` is in §8
(unverified).

## 1. Finding (measured)

**The issue's acceptance cannot be met by a field lookup alone.** `bridgeapi`
imports the root `cluster/spec` in two files (`kit.go:18`,
`kit_internal_test.go:13`; `grep -rln 'go-fabric/cluster/spec"'`). Production
uses, all in `kit.go` (complete list, `grep -n "spec\."`):

| Use | Line | Class | Ended by an id lookup? |
| --- | --- | --- | --- |
| `spec.Lookup`, field `def *spec.Cluster` | :75, :101 | lookup | yes |
| `spec.AttributeField(a)` | :277 | lookup | yes |
| `def.Command(cmd, spec.Request)`, `spec.CommandField`, walk of `def.Commands` for the response by name | :402-409 | lookup | yes (it re-implements the unexported `Cluster.responseOf`, `cluster/spec/instance.go:343-353`, without its `"status"` case) |
| `spec.DecodeAttribute` + `spec.Convert` (JSON node → Go value of the Patch field's type) | :281, :285 | **typed attribute decode** | **no** |
| `def.Attribute(id)` + `spec.Stored(a.Type, v)` before `node.AttributeValue.JSON` | :516-518 | **typed attribute encode** | **no** |
| `req.(spec.Encodable)` | :537 | type name | no |
| `*spec.Field` in three signatures | :401, :424, :536 | type name | no (Go needs the import to *name* a type a lookup returns) |

Test file: `spec.Nullable[uint16]` to build a generated request (`kit_internal_test.go:122`), `*spec.Field` (`:185`).

**The server's guard.** `facadeImport` allows `facade[dep] || isDef(dep)`
(`arch_test.go:294-300`); `isDef` is "one path element below `cluster/spec/`"
(`:162-164`). So `cluster/spec/<cluster>` (132 imports in `clusters_gen.go`)
is allowed — and `cluster/spec/specjson` passes **only because it matches the
same pattern**; it is not in `facade` (`:38-97`; the only `"cluster/spec`
string in the file is the exception at `:109`). Only the root package needs
the exception (`:100-111`), and tests are judged too (`:295`: a test adds
`testOnly` only).

**`cluster/spec` is already facade vocabulary.** Generated payloads carry
`spec.Nullable` fields (`cluster/spec/levelcontrol/definition_gen.go:119`);
`device.Declaration` returns `spec.ClusterDeclaration` (`device/options.go:95-101`);
specjson's own API names `spec.Field`, `spec.Encodable`, `spec.Node`
(`specjson.go:51, :58, :98, :115`). The same package is also the server
runtime (`Register`, `Instance`, `ValidateWrite`; it imports `im`, `contract`,
`cluster` — `go list -f '{{.Imports}}' ./cluster/spec`). The exception is
therefore **half right**: the vocabulary half is legitimate for a host, the
runtime half is what the guard protects, and go-fabric offers no import path
that separates them.

**A field is not enough input for the typed attribute decode.**
`spec.DecodeAttribute` uses `a.Decode`, the generated decoder, when the
attribute has one, else `DecodeValue(a.Type, n)` (`peer_state.go:62-66`).
`spec.AttributeField` copies ID, Name, Type, Conformance, Quality, Constraint,
Secret — not `Decode` (`json.go:72-74`). A typed decode keyed by `*spec.Field`
would silently take the other branch; it must be keyed by `(cluster, attribute)`.

## 2. Decision 1 — where the lookup lives, signatures

**In `cluster/spec/specjson`, one implementation, used by all three callers.**
Today there are three: `internal/valuejson.AttributeField`/`EventField`
(`valuejson.go:26-47`), `client.commandField` (`controller/client/json.go:101-108`)
and bridgeapi's `commandFields` (`kit.go:401-413`). specjson imports only
`cluster/spec`, `internal/valuejson`, `tlv` (`go list`), so `node`
(`served.go:49, :164`) and `controller/client` (`json.go:83, :111`) can call
it without a cycle. Not a new package: the lookup's only product is the
codec's input.

```go
// ErrUnknown: no registered definition names the element.
var ErrUnknown = errors.New("specjson: no definition")

type Kind uint8 // Cluster, Attribute, Command, Response, Event

// UnknownError says which id missed; errors.Is(err, ErrUnknown).
type UnknownError struct { Kind Kind; Cluster, ID uint32 }

func AttributeField(cluster, attribute uint32) (*spec.Field, error)
// req: the request's payload. resp: its response's, nil for a command
// answered with a status only ("" or "status", instance.go:344).
func CommandFields(cluster, request uint32) (req, resp *spec.Field, err error)
// by the response command's id (what an invoke result carries).
func ResponseField(cluster, response uint32) (*spec.Field, error)
func EventField(cluster, event uint32) (*spec.Field, error)
```

- **Globals** as `valuejson.AttributeField` does today (`valuejson.go:27-29`):
  a global attribute id resolves first, for any cluster including an
  unregistered one, to `&spec.Field{ID, Type}` from `spec.GlobalAttributeType`
  (`json.go:684`). Same order as `spec.DecodeAttribute` (`peer_state.go:50`);
  matter.js does so on an unknown cluster (`InputChunk.ts:106-109`) and seeds a
  known one (`:99`) without FeatureMap (`:76-79`).
- **Typed error, not `bool`** (recommended): three misses differ — cluster not
  registered, element unknown, response named but not defined — and the host
  words two of them today (`kit.go:102`, `:275`). "Not registered" also means
  "its `cluster/spec/<cluster>` package is not linked": registration is each
  package's `init` (`cluster/spec/onoff/definition_gen.go:345`). The doc must
  say so; specjson must not import the cluster packages.
- **Response of a request** by `Command.Response` name and
  `Direction == Response`, i.e. `responseOf` (`instance.go:343-353`) —
  implemented once (export it as `(*Cluster).ResponseOf` or call it through
  the existing seam; implementer's choice, no second copy).
- **Delegation.** `client.AttributeField/CommandField/ResponseField/EventField`
  keep their signatures and behaviour and delegate: an `ErrUnknown` becomes the
  zero, untyped `client.Field` (`json.go:68-71`), `CommandField` keeps setting
  `request` (`json.go:88-92`). `valuejson.AttributeField`/`EventField` are
  removed (internal; their tests `valuejson_test.go:49, :86, :89` move to
  specjson). `client.Field` stays: it carries controller policy the device
  side must not have — untyped fallback and the request fill of missing
  mandatory members (`json.go:74-76, :122-131`) versus specjson's "no fallback
  is filled in" (`specjson.go:77-78`).
- **Deprecation: none needed.** Everything is additive or internal; no
  exported signature changes. (`README.md:164-180` applies to none of it.)

## 3. Decision 2 — what else ends the exception

Recommended: make specjson the complete host codec, three additions.

**(a) The attribute value pair, keyed by ids** (§1, last paragraph):

```go
// v: a value of the generated State/Patch field type of the attribute.
func MarshalAttribute(cluster, attribute uint32, v any) (json.RawMessage, error)
// dst: pointer to that type. JSON → node → DecodeAttribute → Convert.
func UnmarshalAttribute(cluster, attribute uint32, data []byte, dst any) error
```

`UnmarshalAttribute` is `kit.go:277-289` moved behind the codec
(`UnmarshalNode`, `spec.DecodeAttribute`, `spec.Convert`). `MarshalAttribute`
is `kit.go:516-518` plus `node/served.go:219-229` (`spec.Stored`, value → TLV,
`valuejson.Decode`). **Precondition, not met today:** the Go-value → TLV
writer is `bridge.AttributeValueTLV` (`bridge/reply.go:710-712`) in the
composition root; specjson cannot import `bridge`. Either the writer's core
moves below `bridge` (no public change, `bridge.AttributeValueTLV` delegates),
or — fallback — `node.AttributeValue.JSON` applies `spec.Stored` itself and
stays the encode form (asymmetric: encode in `node`, decode in `specjson`).

**(b) `type Field = spec.Field`** in specjson, so a host names the lookup's
result. `Decodable` is already specjson's own (`specjson.go:49-53`);
`spec.Encodable` is no longer needed by bridgeapi once (a) takes `any` and
`Marshal` is called with the asserted value's static type — or add
`type Encodable = spec.Encodable` for symmetry (owner decision 3).

**(c) Host follow-up, wider than the issue says.** Drop the exception, **and**
name `cluster/spec/specjson` in `facade` explicitly, tightening `isDef` so a
future non-definition package under `cluster/spec/` is not allowed by pattern
(`arch_test.go:162-164`). `kit_internal_test.go:122` still needs
`spec.Nullable`: add `cluster/spec` to `testOnly` with that reason, or the
exception survives for tests. This residue is the honest marker that the
vocabulary half of `cluster/spec` is host API (decision 5).

Not recommended: by-id convenience wrappers for every specjson function
(`MarshalRequest(cluster, cmd, v)` …) — a second surface over the same codec.

## 4. Tests (go-fabric, `cluster/spec/specjson`)

- `AttributeField`: a cluster attribute (equals `spec.AttributeField` of the
  definition's); each of the six globals on a registered cluster and on an
  unregistered id (`0xFFF1FC00`, as `valuejson_test.go:86`).
- `CommandFields`: a command with a response (DoorLock GetUser), a status-only
  one (`resp == nil`, `err == nil`), a response id passed as request → `Kind
  Command`.
- `ResponseField`: by response id; a request id → unknown.
- `EventField`: one event.
- Unknown cluster / attribute / command / event: `errors.Is(ErrUnknown)`,
  `errors.As` gives Kind and ids; no panic (fuzz the four with random ids).
- Table over every registered definition: every attribute, command, event
  resolves and round-trips through `Marshal`/`Unmarshal` (extends
  `TestEveryGeneratedCommand`, `specjson_test.go:171`).
- `UnmarshalAttribute`/`MarshalAttribute`: scalar, enum, bitmap, nullable
  null, list of structs, an attribute **with** a generated `Decode` and one
  without (the two branches of `peer_state.go:62-66`); wrong `dst` type.
- Parity: `client.*Field` and `node.AttributeValue.JSON` render byte-identical
  output before and after delegation (existing tests are the guard).
- Guards that move: coverfloor (`script/coverfloor/floors.go:562`, min 86),
  reachability and citecheck snapshots, apidiff (additive only).

## 5. Architecture standard

- **Compared with matter.js.** matter.js resolves by id on model objects:
  `Matter.clusters(clusterId)` (`packages/protocol/src/action/client/InputChunk.ts:94`),
  `model.attributes(attributeId)` (`:115`), `model.events(eventId)` (`:135`),
  the indexes being `ClusterModel.attributes/commands/events`
  (`packages/model/src/models/ClusterModel.ts:85-95`). The schema-by-ids
  helpers `attributeSchemaOf` and `eventSchemaOf` are module-private
  (`InputChunk.ts:105, :126`, no `export`), cover no commands, and globals on
  an unknown cluster come from a separate map (`:58-74, :109`). A request's
  response is `CommandModel.responseModel` (`CommandModel.ts:35-46`) →
  `ModelTraversal.findResponse` (`packages/model/src/logic/ModelTraversal.ts:704-716`:
  by name, not `"status"`). Ours: one exported, typed lookup for all four
  element kinds with the response of a request, the same global rule, and a
  miss that says which id missed. (Whether matter.js exports another by-id
  schema helper elsewhere: unverified.)
- **Compared with chip:** not read; no claim.
- **Compared with before.** Three lookup implementations become one; the
  response-by-name walk leaves the host; the typed attribute decode stops
  being a host-side composition of three `cluster/spec` runtime functions
  whose branch (`a.Decode`) the host cannot see.
- **Right cut.** Module: definitions, lookup, codec. Host: its wire protocol
  and reflection over Patch/State. The cut that stays wrong is inside
  go-fabric — `cluster/spec` is vocabulary and runtime in one import path —
  and (b)/(c) work around it rather than fix it. The best architecture is the
  split (decision 5); this brief recommends not doing it inside #674.

## 6. Impact

`grep -rnE 'specjson\.|spec\.(AttributeField|CommandField|EventField|Lookup|DecodeAttribute|Convert|Stored)\(|client\.(AttributeField|CommandField|ResponseField|EventField)\('`, non-test files:
openccu-loom 0; go-ha2fabric 0; go-fabric-ui 10 lines in
`fabricui/gofabric/node.go` (`client.*Field` at :116-:649, `spec.Lookup` at
:607, :616 — it imports `cluster/spec` too, `:18`); go-fabric-server 10 in
`bridgeapi/kit.go`, 6 in `controllerapi/{cmd_node,values}.go` (`client.*Field`).
No consumer migrates for the lift; only `bridgeapi` changes, by choice.
Docs: `docs/guides/observability.md:297`; CHANGELOG `### Added`.

## 7. Open decisions (for the wizard; recommended option first)

1. **Scope of #674.** (A) lookup + attribute value pair + `Field` alias —
   the only scope that meets the acceptance as written. (B) lookup only; the
   exception stays, reworded to "typed attribute codec". (C) lookup only and
   the server declares `cluster/spec` facade — loses the guard's bite
   (`arch_test.go:309`).
2. **Miss form.** (A) `(*spec.Field, error)` with `*UnknownError` — the three
   causes differ and "not linked" must be sayable. (B) `(*spec.Field, bool)` —
   idiomatic, loses the cause.
3. **Naming the type.** (A) `type Field = spec.Field` only — smallest honest
   surface. (B) also `Encodable` alias — symmetric with `Decodable`. (C) an
   opaque `specjson.Field` like `client.Field` — cleanest isolation, but
   changes `Marshal`/`Unmarshal`'s v0.33.0 signatures (deprecation window).
4. **Attribute encode.** (A) `specjson.MarshalAttribute`, moving the value
   writer's core below `bridge` — one codec package, symmetric. (B)
   `node.AttributeValue.JSON` applies `spec.Stored` — no move, asymmetric,
   and a behaviour change for values it renders today (see §8).
5. **Split `cluster/spec`** into vocabulary (model, `Field`, `Nullable`,
   `Node`, codec interfaces) and server runtime. (A) separate ADR after #674,
   not in it — it is the best cut but moves the most-imported package through
   a full deprecation window. (B) never: record `cluster/spec` as host
   vocabulary in README §API stability. (C) inside #674 — too large.
6. **`Marshal`/`Unmarshal` versus the value pair.** (A) keep both: payloads
   statically typed, attribute values by ids. (B) widen `Marshal`/`Unmarshal`
   to `any` — one pair, but a signature change inside the window, and it
   cannot be keyed by `*spec.Field` for attributes (§1).

## 8. Unverified

- Whether the value writer behind `bridge.AttributeValueTLV` can move below
  `bridge` (its dependencies beyond `reply.go:710-722` were not read).
- What `node.AttributeValue.JSON` renders today for an un-narrowed generated
  enum/bitmap value (`reply.go:715-718` says unknown types degrade to TLV
  null; the type switch was not read) — decides whether 4(B) changes output.
- That no command is named `status` (bridgeapi's walk omits that case).
- `controller/client/known.go` registers every definition (135 lines match
  `cluster/spec/`; only :11-14 read).
- apidiff's verdict on widening a parameter to `any` (decision 6B).
- matter.js: other exported by-id helpers outside the files cited; chip: nothing read.
- `kit.go` outside :66-112, :255-295, :392-445, :486-548 and the `grep` lines.

## 9. Owner decisions (2026-12-04)

1. Scope: (A) lookup + attribute value pair + `Field` alias.
2. Miss form: (A) `(*spec.Field, error)` with `*UnknownError` / `ErrUnknown`.
3. Naming: `type Field = spec.Field` **and** `type Encodable = spec.Encodable`
   (the coordinator's deviation from 3A: without it `bridgeapi.wireFields`,
   kit.go:537, keeps the root import).
4. Attribute encode: (A) `specjson.MarshalAttribute`, the value writer's core
   moved below `bridge`.
   **Revised (owner, 2026-12-04): (B).** The writer (`bridge/reply.go:725-1265`)
   imports `cluster/core`, `cluster/lock`, `cluster/measurement` (servers
   layer); moving it below specjson breaks `TestLayering`. Measured:
   `node.AttributeValue.JSON` rendered a generated enum as `null`. It now
   applies `spec.Stored` by the definition, which removes `bridgeapi`'s
   `spec.Stored` call (kit.go:517).
5. Split of `cluster/spec`: (A) a separate ADR after #674 (own issue).
6. Keep `Marshal`/`Unmarshal` beside the attribute pair (A).
