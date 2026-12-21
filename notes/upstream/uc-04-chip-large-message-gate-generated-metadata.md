# UC-04: The generated metadata lacks `kLargeMessage`; TC-PAVST-2.8 step 4 relies on that

**Target:** connectedhomeip. **Read at:** connectedhomeip `043d5633` (harness pin) and HEAD `9a881e527`. Back to the [register](README.md).

- **Verdict:** still present at `043d5633` and HEAD `9a881e527`. Decided for a report in review II (decision 183) (`notes/review/2026-11-13/decisions.md:281`).
- **Evidence (at `043d5633`):** FindTransport's quality in chip's data model, `src/app/zap-templates/zcl/data-model/chip/push-av-stream-transport-cluster.xml:247-249`; the gate, `src/app/InteractionModelEngine.cpp:1890-1895`; the generator, `scripts/py_matter_idl/matter/idl/generators/cpp/sdk/sdk_generator.py:67` `# TODO: kLargeMessage is not available`; FindTransport's generated entry without the flag, `zzz_generated/app-common/clusters/PushAvStreamTransport/Metadata.h:82-83`; the flag set only at `src/data-model-providers/codegen/CodegenDataModelProvider.cpp:72` and `examples/common/server-cluster-shim/ServerClusterShim.cpp:144`; the case, `src/python_testing/TC_PAVST_2_8.py:98-100`, helper `src/python_testing/support_modules/pavst_testbase.py:352-368` (accepts only `NotFound`).
- **Session (measured at `043d5633`):** TH2's FindTransport goes over MRP/UDP by default — `pavst_testbase.py:358` passes no `payloadCapability`, `matter_testing.py:3190` defaults it to `MRP_PAYLOAD`, `OperationalSessionSetup.cpp:323-329` picks TCP only for `kLargePayload`; TH2 is commissioned on-network (`pavst_testbase.py:398-420`). TH1 stays on TCP through the TLS helpers (`tls_utils.py:193` ff.).
- **Log:** artifact `chip-families-app-camera` of go-fabric CI run [44018148063](https://github.com/thingfabric/go-fabric/actions/runs/44018148063) (2026-11-17, expires 2027-02-15), file `PAVST_2.8.log` (chip's TH log, 1,502 lines): step 3 TH1 `[TCP:…]` `Status=0x8b` (`:837`, `:839`), step 4 TH2 `[UDP:…]` `Status=0xd1` (`:1253`, `:1256`). The image of that run predates the harness pin `043d5633`; its chip commit is not in the log. This log shows what the case sends to our device, not a chip defect; not run: the case against chip's own camera app.
- **Duplicates:** none for the generator gap; related open issue #71495 (the gate firing for a WebRTC command on Android), PR #38293, PR #36310, issue #40809.
- **Source spots:** `notes/parity/by_design.md` `BD-chip-LargeMessageGateEnforced`; `docs/certifiability.md:592`. Both cite `6170af84`; the lines above are at the harness pin.

## Raw data: links at the commits read

- [`push-av-stream-transport-cluster.xml:247-249`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/app/zap-templates/zcl/data-model/chip/push-av-stream-transport-cluster.xml#L247-L249)
- [`InteractionModelEngine.cpp:1890-1895`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/app/InteractionModelEngine.cpp#L1890-L1895)
- [`sdk_generator.py:67`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/scripts/py_matter_idl/matter/idl/generators/cpp/sdk/sdk_generator.py#L67)
- [`Metadata.h:82-83`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/zzz_generated/app-common/clusters/PushAvStreamTransport/Metadata.h#L82-L83)
- [`CodegenDataModelProvider.cpp:72`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/data-model-providers/codegen/CodegenDataModelProvider.cpp#L72)
- [`TC_PAVST_2_8.py:98-100`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/python_testing/TC_PAVST_2_8.py#L98-L100)
- [`pavst_testbase.py:352-368`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/python_testing/support_modules/pavst_testbase.py#L352-L368)
- [`pavst_testbase.py:358`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/python_testing/support_modules/pavst_testbase.py#L358)
