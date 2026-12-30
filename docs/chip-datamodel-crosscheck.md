# CHIP data model cross-check

The schema snapshot (`parity/schema.json`) and the cluster definitions
generated from it come from matter.js, the gold standard of this module
([ADR 0013](./adr/0013-generated-cluster-definitions.md)). The CSA's Python
certification cases judge a device against something else: connectedhomeip's
spec-derived data model, `data_model/<version>/` (`clusters/*.xml`,
`device_types/*.xml`), read by
`src/python_testing/matter_testing_infrastructure/matter/testing/spec_parsing.py`.
Certifiability is a goal ([ADR 0011](./adr/0011-certifiability-is-a-goal.md),
[`certifiability.md`](./certifiability.md)), so every disagreement between the
two is found by `go test` (with a connectedhomeip checkout, as CI has) before a
certification case finds it — for the whole
snapshot, not only for the clusters the reference daemon mounts.

## How it works

`internal/chipdm` reduces both sides to one model and compares them element by
element, the way matter.js validates its own model against the same XML
(`support/codegen/src/chipdm/`, `validate-chipdm-model.ts`):

- **clusters** — id, name, revision; features (code, bit, conformance);
  attributes, commands and events (id, name, type, direction, response,
  priority, conformance, constraint, access facet by facet, quality, default,
  list entry type); data types and their members (enum values, bitmap bits,
  struct, command and event fields). Derived clusters are compared resolved:
  the snapshot's `effective` layer against CHIP's base chain (`baseCluster`).
- **device types** — id, name, revision, classification, the conditions each
  declares, every server and client cluster requirement with its conformance
  and quality (the singleton `I`), the feature / attribute / command / event
  requirements nested in it (conformance, constraint, id), and every
  condition requirement (the declaring device type, the condition, its
  conformance and constraint). The Base device type is compared too: it has
  no id on either side and pairs as the one without. Cluster classification
  (application / endpoint / node utility) is compared with the clusters —
  device type validation reads it for Base's Server and Client conditions.
- **global data types** — CHIP's `globals/` against the snapshot's
  `globalDatatypes`.

Conformance is compared as an expression, not as text: CHIP's
`<mandatoryConform>` / `<optionalConform>` / `<otherwiseConform>` / … tree and
matter.js's AST (or, for device-type requirements, its text, parsed with
matter.js's grammar) become one tree; names compare case- and
punctuation-insensitively, literals by value, and the operands of an AND / OR
chain as a set.

Every difference is classified, none is tolerated silently:

| Class | Meaning | Where |
| --- | --- | --- |
| (i) | kept as matter.js models it: matter.js cites the specification text, one of its overrides states a reasoned divergence, or its own by-design table holds the difference | `internal/chipdm/acknowledged.go`, with matter.js's reason and source |
| (ii) | the snapshot differs from CHIP's data model, which the certification cases use — a certifiability risk wherever go-fabric depends on the value | `acknowledged.go`, each with its impact; open ones in [`matter_behaviour_findings.md`](../notes/parity/matter_behaviour_findings.md) |
| (iii) | representation only (naming, how base clusters, global types or supersets are expressed) | normalized in `internal/chipdm/compare.go`, counted per rule |
| (iv) | the certification harness's own data-model parsing corrects or excuses it | `acknowledged.go`, citing `spec_parsing.py` |

`TestChipDataModelCrosscheck` fails on a difference the table does not
explain and on a table entry that explains none, so the table cannot rot.

## How the harness reads the same XML

What `spec_parsing.py`, `conformance.py` and `device_conformance_tests.py`
(at the pinned commit) do with the XML, and so what agreement buys:

- **Directory.** The DUT's `SpecificationVersion` selects the directory
  (`dm_from_spec_version`): 0x01060100 → `data_model/1.6.1`, the directory
  compared here.
- **Derived clusters.** A derived cluster is its base (a pure base cluster
  such as Mode Base or Alarm Base, or another cluster) with the derived
  file's conformance and access overriding (`combine_derived_clusters_with_base`)
  — the resolution `internal/chipdm` applies before comparing. The
  concentration-measurement family is one file with ten cluster ids.
- **Conformance.** D (deprecated) evaluates as disallowed, P (provisional)
  as disallowed unless the run allows provisional elements, `desc` as
  optional. A D or X in CHIP's model where the snapshot says O or M would
  therefore fail TC_DeviceConformance on a device that serves the element —
  the cross-check finds exactly those disagreements.
- **Provisional clusters.** A cluster whose cluster id is marked provisional
  fails the run unless provisional elements are allowed; the generated
  block counts them. go-fabric serves none of them.
- **Known-problem fix-ups** (`build_xml_clusters`): Descriptor's TAGLIST
  feature and every Actions command become optional, ColorControl's
  Primary1–6 attributes optional, TemperatureControl's attributes are
  supplied when the XML lacks them, and AtomicRequest / AtomicResponse are
  added to Thermostat from revision 8. The last is a class (iv)
  acknowledgement; the others cause no difference.
- **Errata overlay** (`data_model/errata_future.yaml`, applied to 1.6 and
  1.7): it sets AmbientContextSensing.SimultaneousDetectionLimit to no write
  access, which the 1.6.1 XML and the snapshot already state.
- **Device types.** The Base Device Type's server clusters are added to
  every device type; superset lines (`classification superset`) govern
  which device types may share an endpoint. Cluster names of 0x0006, 0x0036
  and 0x042A and two device-type names are corrected in code
  (`CLUSTER_NAME_FIXES`, `DEVICE_TYPE_NAME_FIXES`) — names this comparison
  normalizes anyway. The feature, attribute and command overrides a device
  type states for a cluster are enforced (`check_device_type`,
  `check_feature_overrides` and its siblings) on a cluster the endpoint
  serves; event overrides are not read. Every condition evaluates as
  optional (`conformance.py` `device_feature`; only `Matter` is mandatory
  and `Zigbee` disallowed), so an override that a condition gates is never
  required by the harness, and `!Condition` stays optional too. The
  snapshot carries these overrides and conditions, compared above; the
  module holds an assembled endpoint to them
  ([ADR 0016](./adr/0016-device-type-validation.md)).

## The CHIP side

The XML is read at test time from a connectedhomeip checkout, at the commit
the harness image was built from (the Makefile's `CHIP_TEST_IMAGE_COMMIT`), in
the directory of the snapshot's Matter revision (`CHIP_DATA_MODEL_VERSION`).
Nothing read from it is committed: every file carries a CSA notice that
forbids publishing it or creating derivative works from it
([ADR 0015](./adr/0015-chip-data-model-read-at-run-time.md)). This page
carries only this module's own analysis — counts, provenance, and each
classified difference as its path and the two differing values.

- The checkout is `GOFABRIC_CHIP_ROOT`, else `../connectedhomeip` beside the
  main checkout (`make chiptool-setup` makes it, with `data_model/<version>`
  in its sparse set). The pinned commit is read with `git archive`, so the
  checkout's own HEAD does not matter.
- Without it, `TestChipDataModelCrosscheck`, `TestChipDataModelPins` and
  `TestCompareSeededDifferences` skip and say why; the parser and comparer
  are still held by unit tests on synthetic fixtures. With
  `GOFABRIC_CHIP_REQUIRED=1` a skip is a failure.
- CI's "chip data model cross-check" job fetches only `data_model/<version>`,
  `src/app` and `src/python_testing` at the pin (a blob-filtered, depth-1
  partial clone, cached by pin) and runs
  `make chipdm-check`, so the comparison runs on every pull request.

```sh
make chiptool-setup    # ../connectedhomeip at the pin, data_model/<version> in the sparse set
make chipdm-check      # the cross-check against it; fails instead of skipping
make chipdm-report     # rewrite this page's generated block
```

## The version in preview

Matter 1.7 is in preview ([ADR 0039](./adr/0039-matter-versions.md)): the
snapshot has no such version, so `parity/preview/` holds what changes against
`parity/schema.json`, and `preview.Snapshot("1.7")` merges the two into a
snapshot of the same form. The generators read it as the second version
(`script/versioninput`), so each changed cluster has a definition of 1.7 beside
the one of 1.6. A host names it with `surface.Matter17`. Groups stays at revision 4 there
(ADR 0039 decision 9), which is a withheld entry of `1.7.gaps.json`.

| File | Content |
| --- | --- |
| `1.7.json` | the overlay, generated: every changed cluster element and device type whole, with a source per aspect |
| `1.7.fills.json` | values the ZAP XML has no place for, each with the `file:line` of an Apache-2.0 file that states it |
| `1.7.gaps.json` | `gaps`: what the XML does not settle, with the value the module keeps; `withheld`: elements the preview leaves out; `rejected`: values of the XML that are not taken over |
| `1.7.stamps.json` | the generator stamp a ZAP file has to carry, and the files that carry another or none |

`script/zapextract` makes the overlay from connectedhomeip's ZAP XML (the
Apache-2.0 files of `src/app/zap-templates/`, by `zap.Dir`) at the same pin. The
XML proposes a value and the base holds what the XML does not state;
`make generate-preview-overlay` writes the overlay and the list `rejected`.

- `rejected` has the path, the aspect and the value of the XML. These values of
  the XML are not taken over.
- A file without the expected stamp supplies nothing unless
  `1.7.stamps.json` releases it with a reason.
- A gap or a withheld element has a reason: what the XML or the base states, and
  why the module keeps its value. It never has the value of CHIP's model.
- A withheld feature states its bit, and the cluster's definition names it
  (`spec.Cluster.Withheld`). A device that declares it is withheld, with the
  reason in the error and in the report (`withheld-at-version`).
- A type name of the XML the extractor does not map, a file on no list, an entry
  that meets nothing and a type nothing defines are errors.

`TestChipDataModelPreview` and its siblings hold the lists in both directions,
the committed overlay to what the extractor makes, and every `file:line` to the
pin. CI logs are public, so a failure for a version in preview prints the path,
the property and the module's value; `GOFABRIC_CHIP_DETAILS=1` shows the whole
difference on a local run.

```sh
make generate-preview-overlay   # the list `rejected`, then parity/preview/1.7.json
```

A schema pin bump, a harness image bump or a reader change re-runs the
comparison; what moved relative to the CSA model is the diff of the generated
block below.

## Status

<!-- BEGIN GENERATED by internal/chipdm TestChipDataModelCrosscheck; do not edit -->

### Provenance

| Side | Source |
| --- | --- |
| snapshot | `parity/schema.json`, matter.js `2fc8945be5066dea9957abb4d86a361b947fb400`, Matter 1.6.1, SHA-256 `16fe04cd426f3811cfdccb4395f96deee6e73a92156071f1cb432fdcff2a484b` |
| CHIP | connectedhomeip `043d5633caf595cf69465d9fe9ae69d58b729ab9`, `data_model/1.6.1` (git tree `77969732bddf4bd12ba57eb1c6fa032eb2613425`) |
| CHIP's source | specification `1.6.1-attempt-4` (`49f70c101b4211df3febb975a7f7f9d6e4c4bc94`), alchemy version: v1.7.10 |
| read | at test time from a connectedhomeip checkout; nothing of it is committed (ADR 0015) |
| harness | the Makefile's `CHIP_TEST_IMAGE_COMMIT` is the same commit |

### Compared

| Element | Compared |
| --- | ---: |
| attribute | 1116 |
| cluster | 135 |
| command | 457 |
| composed requirement | 14 |
| condition | 46 |
| conditionRequirement | 57 |
| contained device type id | 7 |
| datatype | 548 |
| deviceType | 92 |
| element requirement | 153 |
| event | 137 |
| feature | 347 |
| field | 3927 |
| global datatype | 19 |
| requirement | 470 |
| **total** | **7525** |

### Differences by class

| Class | Differences |
| --- | ---: |
| (i) kept as matter.js | 113 |
| (ii) differs from CHIP, certification-relevant | 2 |
| (iii) representation, normalized in code | 489 |
| (iv) excused by the harness | 2 |
| unexplained | 0 |

### (iii) Normalization rules

| Rule | Applied | What it normalizes |
| --- | ---: | --- |
| `base-device-type` | 6 | CHIP names the Base device type "Base Device Type", matter.js "Base"; a condition requirement asserting one of its conditions names it so. |
| `core-global` | 3 | The Interaction Model status codes, event priority and semantic namespace ids are global types of the Core specification, absent from CHIP's XML. |
| `datatype-fabric` | 21 | matter.js marks a fabric-scoped struct by its FabricIndex field, CHIP on the struct. |
| `descriptor-required` | 91 | Every device type requires Descriptor; CHIP's device-type files do not restate it. |
| `enum-as-integer` | 1 | CHIP types a value enumN where the snapshot states the integer of the same width. |
| `fabric-index` | 30 | CHIP's XML does not list the FabricIndex of a fabric-scoped value; the specification implies it. |
| `feature-o` | 0 | A feature CHIP marks O where the specification's feature table has no conformance column. |
| `global-attribute` | 231 | Global attributes (0xFFF8 and up) are not restated by CHIP's cluster files. |
| `global-datatype` | 4 | A global data type is written out per cluster in CHIP's XML and once in the snapshot. |
| `member-access` | 0 | The snapshot carries a struct, command or event field's access only where it is fabric-sensitive. |
| `null-default` | 0 | A nullable value without a stated default; CHIP's XML says null. |
| `quality-reportable` | 0 | CHIP does not model matter.js's P (reportable) quality. |
| `quality-undescribed` | 6 | An attribute CHIP's XML deprecates without describing it — a deprecate conformance and neither a type nor an access element — states no quality; the snapshot keeps the qualities of the last description. |
| `scoped-global` | 0 | CHIP defines the type globally; matter.js scopes it to the cluster that uses it (compared there). |
| `superset-requirement` | 4 | A superset device type: matter.js derives it from the subset type and restates the subset's requirements, CHIP lists only its own. |
| `type-alias` | 18 | One type under two names (matter.js by-design.ts TYPE_ALIASES). |
| `type-bound` | 3 | The snapshot's effective constraint closes a CHIP lower bound with the upper bound of the type (percent 100, percent100ths 10000). |
| `type-metabase` | 28 | CHIP states the primitive or base type a named type builds on (enum8, map8, uint8); the snapshot names the type. |
| `value-table-m` | 43 | An enum value, bitmap bit or status code CHIP marks M where the specification's table has no conformance column. |

### Not compared

What CHIP states and the snapshot does not carry, counted in CHIP's model.

| Aspect | CHIP elements | Why |
| --- | ---: | --- |
| cluster provisional status | 3 | The snapshot does not record that a cluster is provisional; the rule for them is below. |
| command quality | 0 | Commands CHIP gives a quality the snapshot records none for; the snapshot records the effective command quality (largeMessage, L). |
| composition requirements CHIP does not state | 28 | A cluster requirement, or a feature, attribute, command or event requirement below one, that the snapshot states for a contained device type CHIP lists and CHIP's `clusterRequirements` do not. |
| data model files not read | 0 | An XML file outside clusters/, device_types/, globals/ and namespaces/, or below a subdirectory of one: the loader does not read it. |
| definitions outside the snapshot | 5 | CHIP global types matter.js defines in a shared definitions scope (WebRtcTransportDefinitions) that the extractor does not emit. |
| device type composition CHIP does not state | 58 | A device type the snapshot requires a composed device type to contain that CHIP's `composedDeviceTypes` does not list, and each instance of one it lists. CHIP lists a contained device type with the cluster requirements stated for it and states no conformance or constraint of the contained type itself: for a contained type CHIP lists, only its id is compared. |
| event quality | 0 | Events CHIP gives a quality the snapshot records none for; the snapshot records the effective event quality. |
| global commands | 2 | AtomicRequest / AtomicResponse: in matter.js they belong to clusters (load-data-model.ts globalCommands). |
| members CHIP does not state | 4 | A command, event or data type whose fields CHIP leaves unstated because the specification gives them by reference (Level Control's *WithOnOff commands); the snapshot's fields have nothing to be compared with. |
| semantic namespaces | 28 | The snapshot carries no semantic namespaces. |
| side of a composed requirement | 14 | CHIP states no side for the cluster requirements of a contained device type; the comparison matches them on the cluster id and does not compare the side. |

### Provisional clusters

CHIP marks 3 cluster ids provisional. A certification run rejects a provisional cluster on a device under test (`device_conformance_tests.py` `check_conformance`), whatever the snapshot says. The names are CHIP's list and are not repeated here; `TestChipDataModelCrosscheck` logs them.

### (i) kept as matter.js models it

| Path | Property | CHIP | snapshot | n | Reason | Source |
| --- | --- | --- | --- | ---: | --- | --- |
| ClosureDimension.Resolution | default | `0.01` | `1` | 1 | percent100ths counts hundredths, so 0.01 percent is 1; CHIP writes the percent value | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| ClosureDimension.StepValue | default | `0.01` | `1` | 1 | percent100ths counts hundredths, so 0.01 percent is 1; CHIP writes the percent value | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| GeneralCommissioning.ArmFailSafeResponse.ErrorCode | default | `success` | `0` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| GeneralCommissioning.SetRegulatoryConfigResponse.ErrorCode | default | `success` | `0` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| GeneralCommissioning.CommissioningCompleteResponse.ErrorCode | default | `success` | `0` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| GeneralCommissioning.SetTcAcknowledgementsResponse.ErrorCode | default | `success` | `0` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| OperationalCredentials.NocResponse.FabricIndex | conformance | `statuscode==success,o` | `statuscode==ok,o` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| JointFabricAdministrator.IcaccsrResponse.Icaccsr | conformance | `statuscode==success,o` | `statuscode==ok,o` | 1 | One value with two names: Ok in the specification's enum, Success in the global status; matter.js has asked for a change | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.DoorStateChange | priority | `desc` | `critical` | 1 | The priority depends on the state, CRITICAL for some and INFO allowed for the rest; matter.js takes CRITICAL for all, in an override of DoorLock | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.LockOperation | priority | `desc` | `critical` | 1 | The priority depends on the state, CRITICAL for some and INFO allowed for the rest; matter.js takes CRITICAL for all, in an override of DoorLock | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.LockOperationError | priority | `desc` | `critical` | 1 | The priority depends on the state, CRITICAL for some and INFO allowed for the rest; matter.js takes CRITICAL for all, in an override of DoorLock | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.ClearWeekDaySchedule.WeekDayIndex | constraint | `254` | `1tonumberofweekdayschedulessupportedperuser,254` | 1 | The constraint is a range or a sentinel; CHIP's XML has only the sentinel | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.ClearYearDaySchedule.YearDayIndex | constraint | `254` | `1tonumberofyeardayschedulessupportedperuser,254` | 1 | The constraint is a range or a sentinel; CHIP's XML has only the sentinel | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.ClearHolidaySchedule.HolidayIndex | constraint | `254` | `1tonumberofholidayschedulessupported,254` | 1 | The constraint is a range or a sentinel; CHIP's XML has only the sentinel | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| DoorLock.ClearUser.UserIndex | constraint | `65534` | `1tonumberoftotaluserssupported,65534` | 1 | The constraint is a range or a sentinel; CHIP's XML has only the sentinel | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| IlluminanceMeasurement.MeasuredValue | constraint | `0` | `0,minmeasuredvaluetomaxmeasuredvalue` | 1 | The constraint is 0 or a range; CHIP's XML has only the 0 | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| Thermostat.SetpointChangeAmount | type | `int16s` | `temperaturedifference` | 1 | A temperature type in the specification, its base integer in CHIP | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| ContentLauncher.ContentSearchStruct.ParameterList | default | `0` | `undefined` | 1 | No fallback in the specification; CHIP has a 0, which no list can be | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| *.SolicitOfferResponse.VideoStreamId | conformance | `solicitoffer,d` | `solicitoffer.videostreamid,d` | 1 | The conformance refers to a field of the request; CHIP's XML gives the request alone | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| *.SolicitOfferResponse.AudioStreamId | conformance | `solicitoffer,d` | `solicitoffer.audiostreamid,d` | 1 | The conformance refers to a field of the request; CHIP's XML gives the request alone | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| *.ProvideOfferResponse.VideoStreamId | conformance | `provideoffer,d` | `provideoffer.videostreamid,d` | 1 | The conformance refers to a field of the request; CHIP's XML gives the request alone | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| *.ProvideOfferResponse.AudioStreamId | conformance | `provideoffer,d` | `provideoffer.audiostreamid,d` | 1 | The conformance refers to a field of the request; CHIP's XML gives the request alone | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| KeypadInput.CecKeyCodeEnum.Reserved | field | `present` | `absent` | 1 | A reserved code is no value; CHIP lists it | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| Messages.MessageID | datatype | `absent` | `present` | 1 | A type of the cluster, which CHIP's tools have built in | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| ScenesManagement.LogicalSceneTable | datatype | `absent` | `present` | 1 | A type of the cluster, missing in CHIP's XML | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| *.ModeChangeStatus | datatype | `absent` | `present` | 10 | A mode cluster has status codes of its own, in matter.js the type ModeChangeStatus; CHIP gives the field the global status type | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| RvcCleanMode.StatusCodeEnum | datatype | `present` | `absent` | 1 | In matter.js the type is called ModeChangeStatus | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| RvcRunMode.StatusCodeEnum | datatype | `present` | `absent` | 1 | In matter.js the type is called ModeChangeStatus | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| Thermostat.MinSetpointDeadBand | constraint | `0to127` | `0to12.7°c` | 1 | One bound in two notations: degrees here, the encoded tenths in CHIP | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| OperationalCredentials.AttestationResponse.AttestationElements | constraint | `maxresp_max` | `max900` | 1 | RESP_MAX is 900: matter.js has the number, CHIP the name | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| OperationalCredentials.CsrResponse.NocsrElements | constraint | `maxresp_max` | `max900` | 1 | RESP_MAX is 900: matter.js has the number, CHIP the name | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| OtaSoftwareUpdateRequestor.AnnounceOtaProvider | access fabric | `absent` | `F` | 1 | A fabric-scoped command; the XML has no mark for that | matter.js support/codegen/src/chipdm/by-design.ts KNOWN_DIFFERENCES |
| ColorControl.RemainingTime | constraint | `max65534` | `0to65535` | 1 | 65535 stands for "endless" while a color loop runs | matter.js support/models/src/local/ColorControlOverrides.ts |
| ColorControl.ColorTemperatureMireds | constraint | `max65279` | `colortempphysicalminmiredstocolortempphysicalmaxmireds` | 1 | The physical bounds the specification's prose states, which validate a value against the device | matter.js support/models/src/local/ColorControlOverrides.ts |
| CommodityTariff.TariffComponentStruct.PeakPeriod | default | `0` | `undefined` | 1 | The specification states 0 as the default of a struct-typed field, which no struct can be | matter.js support/models/src/local/CommodityTariffOverrides.ts |
| CommodityTariff.TariffComponentStruct.PowerThreshold | default | `0` | `undefined` | 1 | The specification states 0 as the default of a struct-typed field, which no struct can be | matter.js support/models/src/local/CommodityTariffOverrides.ts |
| FanControl.FanModeEnum.Medium | conformance | `[low]` | `o` | 1 | "[Low]" names another enum value, which a value's conformance cannot be evaluated against | matter.js support/models/src/local/FanControl.ts |
| JointFabricDatastore.DatastoreAccessControlEntryStruct.Subjects | constraint | `maxsubjectsperaccesscontrolentry` | `none` | 1 | The bound is an attribute of another cluster (Access Control), which a constraint cannot reach | matter.js support/models/src/local/JointFabricDatastoreOverrides.ts |
| JointFabricDatastore.DatastoreAccessControlEntryStruct.Targets | constraint | `maxtargetsperaccesscontrolentry` | `none` | 1 | The bound is an attribute of another cluster (Access Control), which a constraint cannot reach | matter.js support/models/src/local/JointFabricDatastoreOverrides.ts |
| LocalizationConfiguration.ActiveLocale | constraint | `max35` | `insupportedlocales` | 1 | Validates the value against SupportedLocales, whose entries the specification bounds to 35 | matter.js support/models/src/local/LocalizationConfigurationOverrides.ts |
| OtaSoftwareUpdateRequestor.UpdateStateProgress | quality | `nullable` | `nullable quieter` | 1 | The specification asks nodes not to over-report progress; Q states that | matter.js support/models/src/local/OtaSoftwareUpdateRequestor.ts |
| UserLabel.LabelList | constraint | `desc` | `min0` | 1 | "Minimum 4" means a node supports at least four entries; an empty list is valid | matter.js support/models/src/local/UserLabelOverrides.ts |
| TlsClientManagement.FindEndpointResponse.Endpoint | constraint | `0to65534` | `none` | 1 | The bound is TLSEndpointID's, a number's, and stands on a struct, where it cannot be applied | matter.js support/models/src/local/TlsClientManagementOverrides.ts |
| DoorLock.OperatingModesBitmap.AlwaysSet | field | `absent` | `present` | 1 | The bitmap is inverse; the bits the specification leaves unnamed are always set | matter.js support/models/src/local/DoorLockOverrides.ts |
| Thermostat.HVACSystemTypeBitmap | datatype | `absent` | `present` | 1 | Types of the attributes Matter 1.5.1 removed, kept for clients until 1.7 | matter.js support/models/src/local/ThermostatOverrides.ts |
| Thermostat.ProgrammingOperationModeBitmap | datatype | `absent` | `present` | 1 | Types of the attributes Matter 1.5.1 removed, kept for clients until 1.7 | matter.js support/models/src/local/ThermostatOverrides.ts |
| WindowCovering.TypeEnum.* | conformance | `m` | `!tl&lf` | 7 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.TypeEnum.* | conformance | `m` | `!lf&tl` | 1 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.TypeEnum.* | conformance | `m` | `!lf&tl\|!tl&lf` | 1 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.TypeEnum.* | conformance | `m` | `o` | 1 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.EndProductTypeEnum.* | conformance | `m` | `!tl&lf` | 15 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.EndProductTypeEnum.* | conformance | `m` | `!lf&tl` | 1 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.EndProductTypeEnum.* | conformance | `m` | `lf&tl` | 5 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.EndProductTypeEnum.* | conformance | `m` | `!lf&tl\|!tl&lf` | 3 | matter.js states the lift / tilt feature each covering type needs; the specification's enum table has no conformance column, so CHIP marks every value M | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.TypeEnum.TiltBlindLift | field | `absent` | `present` | 1 | Value 8 keeps its earlier name; CHIP names it TiltBlindLiftAndTilt (same value) | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.TypeEnum.TiltBlindLiftAndTilt | field | `present` | `absent` | 1 | Value 8 keeps its earlier name TiltBlindLift (same value) | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.GoToLiftPercentage.Ignored | field | `absent` | `present` | 1 | The specification defines a second field CHIP does not use; matter.js disallows it (X) to follow the de-facto standard | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| WindowCovering.GoToTiltPercentage.Ignored | field | `absent` | `present` | 1 | The specification defines a second field CHIP does not use; matter.js disallows it (X) to follow the de-facto standard | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| ModeSelect.StandardNamespace | type | `enum16` | `namespace` | 1 | The namespace type lists the standard namespace ids and no other, as wide as a semantic tag's NamespaceID (enum8); none of them needs more; TLV carries the value at its own width | matter.js support/models/src/local/ModeSelectOverrides.ts |
| WindowCovering.MovementStatus | datatype | `absent` | `present` | 1 | The formal type of the OperationalStatus bit fields, which the specification describes in prose | matter.js support/models/src/local/WindowCoveringOverrides.ts |
| *.ModeTag.MfgTags | field | `absent` | `present` | 10 | The specification reserves the manufacturer range of this enum; matter.js models it as a range member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values | matter.js packages/model/src/standard/elements/mode-base.element.ts |
| *.ErrorStateEnum.ManufacturerError | field | `absent` | `present` | 3 | The specification reserves the manufacturer range of this enum; matter.js models it as a range member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values | matter.js packages/model/src/standard/elements/operational-state.element.ts |
| *.OperationalStateEnum.ManufacturerStates | field | `absent` | `present` | 3 | The specification reserves the manufacturer range of this enum; matter.js models it as a range member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values | matter.js packages/model/src/standard/elements/operational-state.element.ts |
| ClosureControl.ClosureErrorEnum.ManufacturerError | field | `absent` | `present` | 1 | The specification reserves the manufacturer range of this enum; matter.js models it as a range member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values | matter.js packages/model/src/standard/elements/closure-control.element.ts |
| IlluminanceMeasurement.LightSensorTypeEnum.Ms | field | `absent` | `present` | 1 | The specification reserves the manufacturer range of this enum; matter.js models it as a range member so a value in it validates (packages/node/src/behavior/state/validation/ValueValidator.ts:172-178), chip's XML lists only the named values | matter.js packages/model/src/standard/elements/illuminance-measurement.element.ts |

### (ii) the snapshot differs from CHIP's data model, which the certification cases use

- **GroupKeyManagement.GroupKeySetStruct.GroupKeyMulticastPolicy** (conformance): CHIP `d`, snapshot `o` — 1 difference(s).
  - Why: matter.js's 1.6.1 scrape and CHIP's data model state D; a matter.js override, by its own comment written when the specification said "P, M", forces O for every revision.
  - Source: matter.js support/models/src/local/GroupKeyManagementOverrides.ts; support/models/src/v1.6.1/spec.ts GroupKeySetStruct.
  - Impact: No certification case names the field (grep). go-fabric's KeySetReadResponse reports field 8 as matter.js's GroupKeyManagementServer does while its model defines the field, which a D field still is, so the behaviour stays; CHIP's group-key-mgmt-server does not name the field (grep). Finding recorded; upstream candidate (gate the override until 1.6.1).
- **semtag.Label** (conformance): CHIP `mfgcode!=null,o`, snapshot `o` — 1 difference(s).
  - Why: A tag of a manufacturer has to have a Label in CHIP's data model; in matter.js it may, by a TODO in its source.
  - Source: matter.js support/models/src/local/semtag.ts.
  - Impact: Behaviour depends on it where a host enables the Descriptor TagList (cluster/core/descriptor.go EnableTagList, AddTags; off by default): both refuse a tag with a manufacturer code and no label, as CHIP's data model and TC-DESC-2.1 ask (notes/parity/by_design.md, BD-Spec-Descriptor-ManufacturerTagLabel); the snapshot keeps matter.js's value. Known upstream TODO.

### (iv) the harness excuses it

| Path | Property | CHIP | snapshot | n | Reason | Source |
| --- | --- | --- | --- | ---: | --- | --- |
| Thermostat.AtomicRequest | command | `absent` | `present` | 1 | CHIP defines AtomicRequest globally (globals/Commands.xml); the harness adds it to Thermostat from revision 8 with conformance Presets \| Schedules and Operate privilege, as matter.js models it there (PRES \| MSCH, the features those attributes require) | connectedhomeip src/python_testing/matter_testing_infrastructure/matter/testing/spec_parsing.py build_xml_clusters ("Need automated parsing for atomic attributes"); matter.js support/models/src/local/ThermostatOverrides.ts |
| Thermostat.AtomicResponse | command | `absent` | `present` | 1 | CHIP defines AtomicResponse globally (globals/Commands.xml); the harness adds it to Thermostat from revision 8 with conformance Presets \| Schedules and Operate privilege, as matter.js models it there (PRES \| MSCH, the features those attributes require) | connectedhomeip src/python_testing/matter_testing_infrastructure/matter/testing/spec_parsing.py build_xml_clusters ("Need automated parsing for atomic attributes"); matter.js support/models/src/local/ThermostatOverrides.ts |

<!-- END GENERATED -->
