# Inventory: the hand-written request readers of `bridge` (B4 step 4, O6)

Measured at `caf892f23` (branch `typed-ids-and-seams`) by reading `bridge/fields_reader*.go`,
`bridge/fields_definition.go`, `im/invoke.go` and the servers' type assertions; no reference read (the
question is the module's own two paths). One row per command a hand reader decodes; the verdict is whether
the request maps onto the generated definition (`cluster/spec/<cluster>`) with the relaxations
`script/clustergen/relaxed.go` already carries, and the status of each failure form before and after.

## Why the statuses cannot move

Every hand-read request is already decoded by its definition first: `heldByDefinition`
(`bridge/fields_reader.go`, before this change) reads the fields container into a tree
(`spec.ReadContainer`), runs the command's generated decoder (`spec.Command.DecodeRequest`, the
relaxations included) and returns its error *before* the hand reader runs; the hand reader only
re-reads the checked, `definedFields`-filtered tree into the server's struct. After the change
`decodeByDefinition` runs the same `ReadContainer` and the same `DecodeRequest` on the same bytes. So
per failure form:

| Failure form | Before (held, then hand reader) | After (definition) |
| --- | --- | --- |
| CommandFields not a structure | INVALID_COMMAND, reader not called (`im/invoke.go` `skipNonStructFields`) | same, unchanged code |
| Array element with a tag | INVALID_COMMAND (`fieldsReadError`) | same function |
| Malformed TLV (truncated) | malformed request, no status (`fieldsReadError`) | same function |
| Mandatory field missing, wrong TLV type | INVALID_COMMAND (`DecodeRequest`) | same call |
| Out of range / constraint | CONSTRAINT_ERROR, or the relaxed status (`relaxed.go`: CertificateChainRequest → INVALID_COMMAND; OpenCommissioningWindow and the scene commands relaxed to the server) | same call |
| Unknown context tag, profile or anonymous member | ignored (decoder skips; `definedFields` drops) | ignored (decoder skips) |
| Command the definition knows without decoder | INVALID_COMMAND (held) | — none exists: 40 of 40 commands of these clusters have a decoder (comment in `heldByDefinition`), the `decodeByDefinition` fallback (tag map) is unreachable for them |
| Command the definition does not know | tag-map salvage, path answered by the dispatcher | same (`decodeByDefinition` ok=false → salvage) |
| Decode error vs. path error | path checks first (`im/invoke.go` `g.concrete` before `DecodeStatus`) | unchanged |
| Server's own checks (ranges, fail-safe, fabric) | the server's status | the server's status — the server converts the generated request into the struct its logic already reads, field for field as the hand reader did |
| Payload of the wrong Go type reaching the server (a host call) | INVALID_COMMAND (`errInvalidArg`/`invalidArgErr`) | INVALID_COMMAND — only the generated type (value or pointer, `specserver.RequestOf`) is accepted |

The endpoint dispatcher's model gate judges the same generated value: before it unwrapped
`specserver.HandForm.Generated`, after it receives the generated request itself.

## Per reader

Columns: generated request; the conversion the server does in place of the hand reader (only where the
two forms differ); verdict.

### GeneralCommissioning (0x0030) — `generalCommissioningFieldsReader`

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| 0x00 ArmFailSafe | `ArmFailSafeRequest` | identical fields | mappable |
| 0x02 SetRegulatoryConfig | `SetRegulatoryConfigRequest` | `NewRegulatoryConfig` enum → `uint8`. **CountryCode:** the hand reader read `el.Octets` of a UTF-8 string, so the server always saw `""` (comment "Run 24"); the generated request carries the string. The server only checks its length (0 or 2) and does not store it; the definition already refuses any other length before. Wire outcome unchanged. | mappable |
| 0x04 CommissioningComplete | `CommissioningCompleteRequest` (no fields) | nil either way | mappable |

### OperationalCredentials (0x003E) — `operationalCredentialsFieldsReader`, `handWrittenServers`

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| 0x00 AttestationRequest | `AttestationRequestRequest` | identical | mappable |
| 0x02 CertificateChainRequest | `CertificateChainRequestRequest` | enum → `uint8`; relaxation (out of range → INVALID_COMMAND) in the definition | mappable |
| 0x04 CSRRequest | `CsrRequestRequest` | `IsForUpdateNoc *bool`: absent = false, as the hand reader | mappable |
| 0x06 AddNOC | `AddNocRequest` | `IcacValue *[]byte`: absent **or present and empty** = no ICAC (the hand reader's `append(nil, empty...)` was nil) | mappable |
| 0x07 UpdateNOC | `UpdateNocRequest` | `IcacValue` as AddNOC | mappable |
| 0x09 UpdateFabricLabel | `UpdateFabricLabelRequest` | identical | mappable |
| 0x0A RemoveFabric | `RemoveFabricRequest` | identical | mappable |
| 0x0B AddTrustedRootCertificate | `AddTrustedRootCertificateRequest` | identical | mappable |
| 0x0C SetVIDVerificationStatement | `SetVidVerificationStatementRequest` | the three pointers carry the `Has…` flags; a present empty statement or VVSC stays present (clears) | mappable |
| 0x0D SignVIDVerificationRequest | `SignVidVerificationRequestRequest` | identical | mappable |

### AdministratorCommissioning (0x003C) — the OpenCommissioningWindow closure in `handReader`

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| 0x00 OpenCommissioningWindow | `OpenCommissioningWindowRequest` | the server already accepts it (`cluster/wire/admincommissioning.go` `openWindowParams`, value and pointer) beside `wire.OpenWindowParams`; relaxation (BD-Matter-AdminCommissioning-OpenWindowParams) in the definition | mappable |

### Groups (0x0004) and GroupKeyManagement (0x003F) — `groupCommandFieldsReader`, `handWrittenServers` (0x003F)

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| Groups 0x00 AddGroup, 0x05 AddGroupIfIdentifying | `AddGroupRequest`, `AddGroupIfIdentifyingRequest` | identical (the server's relaxed min/max checks stay in the server) | mappable |
| Groups 0x01 ViewGroup, 0x03 RemoveGroup | `ViewGroupRequest`, `RemoveGroupRequest` | identical | mappable |
| Groups 0x02 GetGroupMembership | `GetGroupMembershipRequest` | an empty list stays an empty, non-nil list | mappable |
| Groups 0x04 RemoveAllGroups | `RemoveAllGroupsRequest` (no fields) | nil either way | mappable |
| GKM 0x00 KeySetWrite | `KeySetWriteRequest` | already the generated request (#136, step 2) | done |
| GKM 0x01 KeySetRead, 0x03 KeySetRemove | `KeySetReadRequest`, `KeySetRemoveRequest` | identical | mappable |
| GKM 0x04 KeySetReadAllIndices | `KeySetReadAllIndicesRequest` (no fields) | nil either way | mappable |

### Groupcast (0x0065) — `groupcastFieldsReader`

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| 0x00 JoinGroup | `JoinGroupRequest` | `Key *[]byte`: absent = nil key (the hand reader left `Key` nil), present-empty = empty non-nil; the three optional fields are pointers in both | mappable |
| 0x01 LeaveGroup | `LeaveGroupRequest` | `Endpoints *[]…` carries `HasEndpoints` | mappable |
| 0x03 UpdateGroupKey | `UpdateGroupKeyRequest` | `Key` as JoinGroup | mappable |
| 0x04 ConfigureAuxiliaryAcl | `ConfigureAuxiliaryAclRequest` | identical | mappable |
| 0x05 GroupcastTesting | `GroupcastTestingRequest` | enum → `uint8`; `DurationSeconds *uint16` in both | mappable |

### ScenesManagement (0x0062) — `scenesFieldsReader`

| Cmd | Generated | Conversion | Verdict |
| --- | --- | --- | --- |
| 0x00 AddScene | `AddSceneRequest` | the extension field sets: per pair the value fields present are counted (`Fields`, matter.js wants exactly one) and the last present one is the value, signed ones as their raw bits — from the eight optional pointers of `AttributeValuePairStruct` instead of the tags 1..8. Edge: the same value tag twice in one pair counted 2 before — the server refused the command INVALID_COMMAND (`cluster/core/scenes_attributes.go` `decodeExtensionFieldSets`, `pair.Fields != 1`) — and counts 1 after, because the generated decoder keeps the last of two equal tags (`cluster/spec/codec.go` `DecodeFields`), so the pair is accepted with its last value. **Behaviour change on that malformed edge only**; what matter.js does with it is not read here ([U]) — read since: matter.js accepts it with its last value (see the decision below the count) | mappable, edge reported |
| 0x01 ViewScene, 0x02 RemoveScene, 0x04 StoreScene | `ViewSceneRequest`, `RemoveSceneRequest`, `StoreSceneRequest` | identical (`SceneRef`) | mappable |
| 0x03 RemoveAllScenes, 0x06 GetSceneMembership | `RemoveAllScenesRequest`, `GetSceneMembershipRequest` | identical (`SceneGroupRequest`) | mappable |
| 0x05 RecallScene | `RecallSceneRequest` | `TransitionTime *spec.Nullable[uint32]`: absent or null = nil | mappable |
| 0x40 CopyScene | `CopySceneRequest` | `Mode` bit 0 = CopyAllScenes | mappable |

### AccessControl (0x001F) — only `handWrittenServers`

No hand reader: its one command (ReviewFabricRestrictions, MNGD) was salvaged as a tag map and now decodes
into the generated request. The server serves no command (`UnsupportedCommandf` for any id) and the
dispatcher answers the path first when the command is not accepted. Unchanged on the wire.

## Count

7 readers (+ AccessControl's `handWrittenServers` entry), 36 commands: 35 mappable without a status change,
1 done in step 2 (KeySetWrite). One malformed edge does not map without a change — a scene
attribute-value pair with the same value tag twice: INVALID_COMMAND before, accepted after (above); reported
for Fable, not forced. Nothing else unmappable.

Decision after the inventory: AddScene first stayed hand-read for that edge (`BD-Matter-Commissioning-HandDecoders`).
Fable read both references (`fact-pr-a2-security-2.md` C2): matter.js and connectedhomeip accept the pair with its last
value. The review of PR A (owner decision R4) then moved AddScene onto its definition as this table maps it, the edge
accepted as matter.js accepts it; the by_design entry is closed and `TestParityMatterJS_AddSceneDuplicateValueTag` pins it.
