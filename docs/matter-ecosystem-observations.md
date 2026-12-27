# Matter Ecosystem Observations

!!! info "Who this page is for"
    Contributors and AI agents working on the Matter side of a bridge. The
    parity rules are the
    [Matter Behavioural-Parity Contract](./matter-parity-contract.md); an
    operator-facing guide belongs to the host application (OpenCCU-Loom keeps
    one at [`docs/user/matter.md`](https://github.com/SukramJ/openccu-loom/blob/main/docs/user/matter.md)).

Matter controllers do not implement the specification uniformly, and the ways
they diverge are not discoverable from the specification. What is known about
them is scattered across the code as comments next to the line each finding
forced — valuable where it sits, but impossible to answer "what does this
project know about Apple Home?" from. This page is that answer.

**Every entry says what its evidence is**: a record outside the code, by path;
or an observation whose log was not kept, with the date it was first written
down. The comments in the code point here, and this page does not take them
for evidence. When the mechanism is unknown, the entry records the
observation and stops.

"Loom" is [OpenCCU-Loom](https://github.com/SukramJ/openccu-loom): most
observations were made against that daemon while this module still lived
inside it, and the device projection a row names is still the host's. "Loom,
2026-05-31" is its first public commit, `cd9e8ac0`, where the observation
stands as a comment in the named file; paths without a directory are under
`internal/north/matter/` there. None of the logs of these pairing runs were kept.
matter.js's documents are read at `2fc8945be`.

---

## How to read the confidence column

| Level | Meaning |
| --- | --- |
| **Reproduced** | Observed against a real controller during this project's own bring-up. The Evidence column says where and when it was written down; no log was kept, and a later version of the controller may behave differently. |
| **Inherited** | Taken from matter.js, which encodes it after their own interop testing. Not independently reproduced here. |
| **Reported** | Third-party report we act on but have not reproduced. |

The device-side controller profiles that act on these observations
(`surface.Profile`, the daemon's `--profile`) live in the evidence register
[`notes/parity/controller_profiles.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/controller_profiles.md),
with the same confidence levels; only a *Reproduced* row removes an element.

A finding does not become more true by being acted on. Several entries below
are Inherited or Reported and shape real code; that is a deliberate choice to
follow the gold standard rather than re-derive it, not a claim of measurement.

---

## Apple Home

Apple Home builds a HomeKit service graph from the Matter topology at pairing
time, and was observed to abort the pairing when the graph does not fit. What
the rows say of its closed parts (the "HAP-service mapper") is read from the
error texts of these runs.

| Observation | Consequence for the bridge | Confidence | Evidence |
| --- | --- | --- | --- |
| The HAP-service mapper keys its service lookup on the **first** entry of `Descriptor.DeviceTypeList`. A list starting with BridgedNode drops the endpoint into an "Other" fallback and the bridge renders as unsupported. | `DeviceTypeList` is always emitted primary-first, BridgedNode last. | Reproduced | No log kept; Loom, 2026-05-31, `endpoint/materialize.go` |
| The mapper validates the `(deviceType, revision)` tuple against an internal whitelist. A mismatch surfaces as "Attribute report is not parsed into a known struct" and aborts the rebuild with `HAPErrorDomain Code=14`. | Device-type revisions are codegen'd from the matter.js snapshot, never hand-written. | Reproduced | No log kept; Loom, 2026-05-31, `endpoint/helpers.go` |
| An endpoint without `Identify` in its `ServerList` fails the rebuild with `HAPErrorDomain Code=24`, regardless of how complete the rest of the surface is. | Identify is mounted on every bridged endpoint before the source's own clusters. | Reproduced | No log kept; Loom, 2026-05-31, `cluster/core/identify.go`; not measured again since |
| An endpoint advertising a cluster ID matter.js does not know (the draft Schedules cluster `0x0024`) is rejected with `HAPErrorDomain Code=24`, killing the pair after Subscribe-Initial. Verified by decoding the outbound Subscribe-Initial: four Thermostat endpoints carried `0x24` with `Status_0x84`, and Apple sent RemoveFabric immediately after. | The Schedules infrastructure stays unmounted until a canonical cluster ships. | Reproduced | No log kept; Loom, 2026-05-31, `internal/model/custom/climate/matter.go` |
| Missing `BridgedDeviceBasicInformation` or `Descriptor` on a bridged endpoint aborts the pair with `HMMTRErrorDomain Code 9` ("no topology / no link layer") roughly 9 s after CommissioningComplete. Empty fields inside `BridgedDeviceBasicInformation` surface as `HAPErrorDomain Code=24`. | Both clusters are mounted unconditionally. UniqueID is always served; a field the host does not state is left out, never empty. | Reproduced | No log kept; Loom, 2026-05-31, `endpoint/materialize.go` |
| The post-CommissioningComplete flow writes `AccessControl.ACL` to install HomePod / Apple TV edge controllers as additional Administer subjects. Without a decoder for that structured write the WriteResponse never lands, Apple times out after 10 s and tears down the fabric via RemoveFabric. | Every writable list/struct attribute needs an explicit decoder case; a fall-through reaches `MatterWrite` as nil. | Reproduced | No log kept; Loom, 2026-05-31, `bridge/attribute_value_reader.go` |
| With the `CountryCode` of SetRegulatoryConfig decoded, Apple Home sent RemoveFabric about 80 s after the initial subscribe; in the run before, where it was read as `""`, the pairing completed. | The `CountryCode` is stored as `Location`, as matter.js stores it. On 2026-12-27 a pairing with the code stored completed on both fabrics, and both came back after a restart; that run had the direct answer of the next row as well. Of the three pairings that failed that day, one had the code not stored. The code alone does not make the pairing fail. | Reproduced | No log kept; Loom, 2026-05-31, `bridge/fields_reader.go` (runs 23 and 24), whose cause is not known; 2026-12-27, an iPhone and this module's reference bridge, log not published |
| During a pairing the iPhone asked for the SRV and TXT of the new operational instance with the unicast-response bit, in one run beside a PTR question without the bit, in another alone, 118 ms after the announcement. In the first it went on asking for about 45 s without taking up the multicast answers, and the pairing failed. With an answer sent to the iPhone directly as well, the pairing completed. | A question with that bit is answered to its sender also when the answer goes by multicast (`mdns/answer.go`; `BD-Matter-MdnsQUAnsweredToSender` in `notes/parity/by_design.md`). | Reproduced | 2026-12-27, an iPhone and this module's reference bridge, captures not published. No run without the direct answer followed, so that it was the cause is not proven, and why the multicasts were not taken up is not known |
| Cancelling a pairing in Apple Home and retrying returns BUSY for up to 900 s when the aborted attempt left the fail-safe armed. | `RevokeCommissioning` expires the fail-safe the PASE session armed, before the window-state check; a fail-safe an administrator armed over CASE stays. | Reproduced | Loom's CHANGELOG, 0.23.0, which speaks of "a controller"; that it was Apple Home stands on this page alone |
| Parallel CASE sessions are opened from one controller, and Sigma3 is retransmitted by the MRP layer. | Sigma2 replies are deduplicated per exchange ID. | Reproduced | No log kept; Loom, 2026-05-31, `bridge/case_provider.go` (the sessions) and `secure/sigma/protocol.go` (Sigma3) |
| Per-boot rotation of `UniqueID` breaks the HAP-service mapper's device identity across restarts. | UniqueID is stable across restarts; rotation exists only as a deliberate debug escape. | Reproduced | No log kept; Loom, 2026-05-31, `cmd/openccu-loom/daemon.go`, and Loom's `notes/contributor/apple-pair-test-guide.md` §2.2 |
| Without `Reachable` on the root's BasicInformation the accessory turned to Reachable=NO and Controllable=NO, although the bridged endpoints carry the attribute. | The root serves `Reachable`, constant true. | Reproduced | No log kept; Loom, 2026-05-31, `cluster/core/basic_information.go` (runs 15 and 16) |
| A chunked Subscribe-Initial whose chunks were sent without waiting for the StatusResponse to each never led to an established subscription. | The next chunk is sent when the previous one was answered, as matter.js does. | Reproduced | No log kept; Loom, 2026-05-31, `bridge/receive.go` (run 19) |
| Names for the **bridge itself** are ignored at pairing; devices show as "Matter Accessory". Per-device names from `BridgedDeviceBasicInformation` do apply. | Nothing to do — the per-device path is the one that works. | Inherited | matter.js [KNOWN_ISSUES](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/KNOWN_ISSUES.md?plain=1#L8) |
| The root endpoint is queried for `BridgedDeviceBasicInformation` (0x39) and OTA (0x2a), neither of which exists there per the specification. The resulting Status 195 in the log is expected. | Do not "fix" these by mounting the clusters on the root endpoint. | Inherited | matter.js [KNOWN_ISSUES](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/KNOWN_ISSUES.md?plain=1#L10-L11) |
| Deleting a device from Apple Home does not remove every fabric; the leftover may need clearing from Apple system settings. | Nothing to do; relevant when diagnosing a stale fabric. | Inherited | matter.js [KNOWN_ISSUES](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/KNOWN_ISSUES.md?plain=1#L9) |

## Amazon Alexa

matter.js's documentation names non-standard requirements of Alexa, and third
parties report device types it does not take. Both shape the bridge's topology.

| Observation | Consequence for the bridge | Confidence | Evidence |
| --- | --- | --- | --- |
| A bridged endpoint is recognised only by the clusters its device type specifies. An end device carrying a cluster the Device Library does not name for it as mandatory or optional is recognised as the reduced type — a temperature sensor with an added humidity cluster registers as temperature only. | The device-type conformance guards. See [below](#the-guards-that-hold-this). | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md?plain=1#L130), "Composed Devices" |
| Power-source information belongs at the bridged-node level, not on an endpoint whose device type does not specify it. | `PowerSource` rides on one of the device's own endpoints, where BridgedNode specifies it. | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md?plain=1#L130) |
| Devices are discovered only on UDP port 5540. | 5540 is the default; nothing special is done for Alexa. | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md?plain=1#L127) and [KNOWN_ISSUES](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/KNOWN_ISSUES.md?plain=1#L17) |
| An Endpoint 1 must exist beside the root endpoint, either as the main device or an aggregator. | Endpoint 1 is always the Aggregator. | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md?plain=1#L128) |
| Device types introduced after Alexa's bridge support — the Matter 1.3 Water Leak Detector (0x0043) among them — can render an entire bridge unresponsive: every accessory on it stops reacting. | The leak measurement class materialises as Contact Sensor (0x0015) instead. | Reported | Field reports of the [home-assistant-matter-hub](https://github.com/RiDDiX/home-assistant-matter-hub) project, by Loom's `docs/user/matter.md` |
| A bridge exposing too many accessories cannot be paired; the practical ceiling is reported around 80–100. | Nothing enforced; operators trim the exposure selection. | Reported | Field reports of the [home-assistant-matter-hub](https://github.com/RiDDiX/home-assistant-matter-hub) project, by Loom's `docs/user/matter.md` |
| The WaterValve device type is unsupported. | The irrigation valve is exposed as a plain on/off endpoint (OpenCCU-Loom ADR 0049). | Reported | Field reports of the [home-assistant-matter-hub](https://github.com/RiDDiX/home-assistant-matter-hub) project, by Loom's `docs/user/matter.md` |

## Google Home

| Observation | Consequence for the bridge | Confidence | Evidence |
| --- | --- | --- | --- |
| The read `SystemMode` is echoed back on state changes (also by Apple Home); a mode the FeatureMap does not allow comes back as a refused write. | The thermostat projection keeps the mode value current. | Reported | Loom, 2026-07-11, `internal/model/custom/climate/matter.go`, in a release that took over findings of the home-assistant-matter-hub project (CHANGELOG 0.33.0) |
| Slider drags emit 5–10 position commands in quick succession. | Cover positions are debounced. | Reported | Loom, 2026-07-11, `internal/model/custom/cover/matter_debounce.go`, same release |
| Window Covering is supported for lift only. | Nothing to do; tilt is exposed and simply not surfaced there. | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md), the device-type table |

## Other ecosystems

| Ecosystem | Observation | Confidence | Evidence |
| --- | --- | --- | --- |
| Samsung SmartThings | Commissioning may report a timeout in the app even when pairing completed successfully. | Inherited | matter.js [KNOWN_ISSUES](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/KNOWN_ISSUES.md?plain=1#L21) |
| Tuya | Bridges are not supported at all. | Inherited | matter.js [ECOSYSTEMS](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/docs/ECOSYSTEMS.md?plain=1#L134) |
| Home Assistant | Prefers `TemperatureMeasurement` over the Thermostat cluster's `LocalTemperature` for chart history. The reading is available either way: a thermostat channel's `ACTUAL_TEMPERATURE` materialises as its own TemperatureSensor endpoint. | Reported | Loom, 2026-08-27, `internal/model/custom/climate/matter.go` (written down when the duplicate cluster was removed) |

---

## The guards that hold this

Ecosystem behaviour is not testable from here — no ecosystem controller is
in the loop. What *is* testable is conformance to the specification those
controllers read, and that is where this module's guards sit
([ADR 0016](./adr/0016-device-type-validation.md)):

| Guard | What it holds |
| --- | --- |
| `TestBridgedEndpointsMeetTheirDeviceTypeConformance` ([`examples/reference-bridge`](https://github.com/thingfabric/go-fabric/blob/main/examples/reference-bridge/conformance_test.go)) | Every bridged endpoint of the reference daemon serves what its device type mandates: clusters, features, attributes, commands and events. |
| `TestApplicationDeviceTypesMountTheirMandatoryClusterSet` ([`endpoint`](https://github.com/thingfabric/go-fabric/blob/main/endpoint/application_device_types_test.go)) | Each application device type, assembled, mounts its mandatory cluster set. |
| `TestApplicationDeviceTypesMeetTheirDeviceTypeRequirements` ([`endpoint`](https://github.com/thingfabric/go-fabric/blob/main/endpoint/devicetype_module_test.go)) | Each application device type meets its device type's requirements, element by element. |
| `endpointtest.AssertDeviceTypeConformance` | The same judgement for a host's own topology, from the host's tests: every endpoint its projection produces is one its device types allow, with every mandatory element in place. |

All of them read the same oracle: the matter.js schema snapshot this module
embeds (`parity/schema.json`, regenerated by `make generate-matter-schema`).

They cannot confirm a real controller's reaction. Two real commissioners are
in the loop: connectedhomeip's chip-tool and its certification cases
(`make chiptool-test`, `make chiptool-families`;
`.github/workflows/chiptool.yml`, [Certifiability](./certifiability.md)), and
this module's own controller ([ADR 0020](./adr/0020-commissioner-and-controller-role.md)),
which commissions the module's node in-process on `fabrictest`.

## Adding to this page

Add an entry when a controller's behaviour forces a decision in the code. Say
what the evidence is — a kept log or record by path, or the date and place of
an observation without one; the comment the entry is about is not evidence —
and pick the confidence level honestly — an
Inherited entry acted on is useful, an Inherited entry labelled Reproduced is
a trap for whoever revisits it. If the mechanism behind an observation is
unknown, record the observation and leave the mechanism blank rather than
supplying a plausible one.
