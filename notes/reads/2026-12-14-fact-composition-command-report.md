# Fact note — `composition` and `command` reports (wave D), device role, reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §H rows `composition` and
`command`, §I.3 (host sections); frame `diagreport/report.go`, `diagreport/code.go` (worktree at
8e97eb76). Builds on `2026-12-14-fact-reachability-report.md` (subscriptions, MRP, sessions are not
repeated).

Pins: matter.js `db91886c` (`git show db91886c:packages/<path>`), connectedhomeip `6170af84`
(`git show 6170af84:<path>`; the working tree of `../connectedhomeip` is at another commit, every
line below was read with `git show` at the pin).

**Not read, so no statement covers it:** matter.js `ClientInteraction.ts` (client invoke/write),
`Datasource.ts` (change detection), `AccessControl.ts`/`FabricAccessControl.ts` bodies, the
`$Changing` reactor path of a write, the legacy `PairedNode` re-initialisation body past `:905`;
chip `ReliableMessageMgr.cpp` (only the ack constant), `ExchangeMgr` handling of a message for a
closed exchange, `DescriptorCluster.cpp` body, `AccessControl.cpp`, `InteractionModelEngine.cpp`
timed dispatch, `MTRDevice_Concrete.mm` outside the cited ranges, `MTRBaseDevice`; every closed
controller (Apple Home, Google Home, Alexa, SmartThings). "Not in the trees" = the two trees do not
show it. `darwin/Framework/CHIP/` is cited as *Matter.framework*, never as "Apple Home".

Short names — matter.js: `BIS` = `node/src/behaviors/basic-information/BasicInformationServer.ts`,
`BDBI` = `node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts`,
`Desc` = `node/src/behaviors/descriptor/DescriptorServer.ts`, `SES` =
`node/src/storage/server/ServerEndpointStores.ts`, `SEI` =
`node/src/node/server/ServerEndpointInitializer.ts`, `PS` =
`node/src/node/integration/ProtocolService.ts`, `SS` = `node/src/node/server/ServerSubscription.ts`,
`IS` = `node/src/node/server/InteractionServer.ts`, `CStr` = `node/src/node/client/ClientStructure.ts`,
`Peers` = `node/src/node/client/Peers.ts`, `PN` = `matter.js/src/device/PairedNode.ts`, `ARR` =
`protocol/src/action/server/AttributeReadResponse.ts`, `CIR` =
`protocol/src/action/server/CommandInvokeResponse.ts`, `AWR` =
`protocol/src/action/server/AttributeWriteResponse.ts`, `IM` =
`protocol/src/interaction/InteractionMessenger.ts`, `AErr` = `protocol/src/action/errors.ts`, `VErr` =
`types/src/common/ValidationError.ts`, `ME` = `protocol/src/protocol/MessageExchange.ts`, `MRP` =
`protocol/src/protocol/MRP.ts`. chip: `BDC` =
`src/app/clusters/bridged-device-basic-information-server/BridgedDeviceBasicInformationCluster.cpp`,
`AS` = `src/app/util/attribute-storage.cpp`, `Eng` = `src/app/reporting/Engine.cpp`, `BA` =
`examples/bridge-app/linux/main.cpp`, `BAD` = `examples/bridge-app/linux/Device.cpp`, `CHI` =
`src/app/CommandHandlerImpl.cpp`, `WH` = `src/app/WriteHandler.cpp`, `TH` = `src/app/TimedHandler.cpp`,
`EC` = `src/messaging/ExchangeContext.cpp`, `MTR` = `src/darwin/Framework/CHIP/MTRDevice_Concrete.mm`.

R = the references show it; O = our own correlation, the references do not make it.

---

## A. `composition`

### A.1 What the device side does when endpoints change

| Point | matter.js | chip |
| --- | --- | --- |
| PartsList on add/remove | recomputed and written only when it differs (`Desc:213-225`); root, aggregator and other full-family device types list every descendant, others only direct children (`Desc:227-254`, `:262-270`). Triggers: index change, child `Ready`, child destroyed (`Desc:29`, `:160-167`, `:206-208`). | enabling/disabling an endpoint marks PartsList dirty on every ancestor and on endpoint 0 (`AS:1024-1042`). |
| ServerList on a cluster change of an existing endpoint | rewritten on `ServersChanged` (`Desc:170-178`). | not read. |
| The new endpoint's data to a subscriber | a cluster that is added emits **all** its readable attributes as changed (`PS:290-296`); a subscription with attribute paths listens on exactly that signal (`SS:752-756`, `:362-386`). So a wildcard subscriber receives PartsList *and* the new endpoint's attributes without reading. | `OnEndpointChanged` marks the whole endpoint dirty, on add and on remove alike (`Eng:1273-1280`), called from `AS:1040-1041`. |
| Removed endpoint | no report beyond the shrunken PartsList; removing a cluster emits no change (`PS:299-325`). | as left; the dirty mark on a removed endpoint has nothing to report. |
| ConfigurationVersion (root) | seeded to 1 (`BIS:75`), may never decrease (`BIS:148-153`), wraps `0xFFFFFFFF → 1` (`BIS:144-146`). **Raised only by the application** through `increaseConfigurationVersion` (`BIS:132-138`); no matter.js code raises it on a parts or surface change — at `db91886c` the only production caller is the bridged→bridge coupling (`BDBI:86`). | `IncreaseConfigurationVersion` reads, stores +1, notifies (`src/app/clusters/basic-information/PolicyBased.h:208-213`); called by the application only (`BA:813`, `:1037`; all-clusters `AllClustersCommandDelegate.cpp:573`). Not called by endpoint add/remove (`BA:256-341`, `AS:995-1047`). |
| ConfigurationVersion (bridged endpoint) | optional; raising it without an initial value throws (`BDBI:65-70`); a standalone raise also raises the bridge's (`BDBI:78-88`); several bridged raises can share one bridge raise (`BDBI:54-56`). | optional (`BDC:325`, read falls back to 1 `:384`); a raise always raises the bridge's first (`BDC:327-329`); not writable (`BDC:411-412`). |
| Events on a composition change | none. BDBI emits only `reachableChanged` (`BDBI:37`, `:100-102`); root BasicInformation: `startUp`, `shutDown`, `leave` (fabric), `reachableChanged` (`BIS:172-187`). | BDBI has `Leave` (`BDC:517-523`), `ReachableChanged` (`BDC:525-536`), `ActiveChanged` (`BDC:575`). `GenerateLeaveEvent` has **no caller** in `src/` or `examples/` outside the cluster at the pin; `RemoveDeviceEndpoint` does not emit it (`BA:322-341`). |
| Reachable | default `true` on a bridged node (`BDBI:129-132`); a change emits ReachableChanged (`BDBI:37`). | change → attribute dirty + event, no-op when unchanged (`BDC:525-536`). The example answers an attribute write on an unreachable device with FAILURE (`BA:614-622`). |
| UniqueID | generated (32 random alphanumerics) when the application gives none (`BDBI:39-43`, `BIS:161-169`) and made persistent (`BDBI:93-95`, `BIS:157-159`). | generated `GEN-…` when empty at add (`BA:286-289`, `BAD:156-171`); "FIXED and cannot be changed after bridged device startup" (`BAD:129-136`). |
| NodeLabel | application state; nothing in `BDBI` reacts to it. | writable by a controller, length-checked (CONSTRAINT_ERROR, `BDC:139`), **persisted** (`BDC:161`), and at start-up the stored label **replaces** the application's initial one (`BDC:264-274`); the application's later `SetName` goes through the same setter (`BAD:120-126`). |
| WildcardPathFlags | suppression applies only while the reader's `WildcardFilterConfigurationVersion` is not older than the node's (`ARR:166-178`). | no use of either name in `src/app/*.cpp`, `src/app/reporting` at the pin. |

**Verdict A.1:** both references treat a composition change as (1) a Descriptor change reported
through the running subscriptions and (2) the new endpoint's attributes pushed on the same
subscriptions. Neither raises ConfigurationVersion for it by itself, and neither has a
"structure changed" event. go-fabric's own raise on a changed surface stays what
`BD-Matter-SurfaceChange-ConfigurationVersion` says it is — ahead of matter.js; its marker (no
production caller besides `BDBI:86`) **still holds at `db91886c`**.

### A.2 Endpoint numbers

- matter.js: a number is stored per endpoint **id** and taken again when that endpoint returns
  (`SES:117-123`); a new number is "the next free one after the last assigned, wrapping to 1 after
  0xFFFE" (`SES:96-102`, `:169-184`); the high-water mark only grows (`SES:156-159`) and is
  persisted (`SES:280-286`). Erasing an endpoint's storage releases its number (`SES:238-253`), but
  the allocator still starts at the high-water mark, so a released number is handed out again only
  after the wrap. A closed (not erased) endpoint keeps its reservation (`SEI:67-69`). A preset number
  held by a stored, not-installed endpoint is taken over with a warning and the old holder gets a new
  number when it returns (`SES:132-145`); claiming an installed one is an internal error
  (`SES:135-137`). Factory reset restarts at 1 (`SES:63-80`).
- chip example bridge: the counter advances only when the candidate exists
  (`BA:304-313`), wraps to the first dynamic id (`BA:310-313`), starts after the last fixed endpoint
  on every process start (`BA:873-877`) — an example, not a rule; ids are not persisted there.

**Verdict A.2:** matter.js keeps "same device ⇒ same number, new device ⇒ never-used number until
the 16-bit space wraps", keyed by the endpoint's id and persisted. An endpoint number that names a
different device than before (`endpoint-reused`) is therefore a host/store finding in our tree, not
something a reference does on purpose.

### A.3 What a controller does with the change

| Point | matter.js client | Matter.framework |
| --- | --- | --- |
| Source of the change | the subscription report; no follow-up read in `CStr` (it places parts from the reported lists, `CStr:1100-1120`, `:1374-1392`). | the subscription report; subscription is one wildcard attribute path + one wildcard event path, `KeepSubscriptions=true`, not fabric-filtered (`MTR:3299-3331`). |
| New endpoint | created from PartsList as "Unknown" until its Descriptor arrives (`CStr:1122-1148`). | cached like any attribute report. |
| Removed endpoint | erased "because it is no longer present on the peer", including its stores (`CStr:1241-1250`, `:1294`); kept while it still holds an endpoint that is on the node (`CStr:1533-1562`). | pruned from the cache **only when the root PartsList changed** (`MTR:4666-4668`); clusters on a ServerList change of that endpoint (`MTR:4671-4673`); attributes on an AttributeList change (`MTR:4677-4679`). |
| "Configuration changed" trigger | none acts on it: `configurationVersion$Changed` is only forwarded to a lifecycle event (`Peers:775`, `:822-831`) and that event has no listener in the tree. Legacy `PairedNode` schedules a structure update on PartsList/ServerList/ClientList/DeviceTypeList and on FeatureMap/AttributeList/AcceptedCommandList/ClusterRevision changes (`PN:897-923`). | a **changed value** of Descriptor PartsList/ServerList/DeviceTypeList or of any AcceptedCommandList/AttributeList/ClusterRevision/FeatureMap sets the flag (`MTR:4502-4524`, `:4731-4739`) and the delegate gets `deviceConfigurationChanged:` once per report (`MTR:2300-2310`). |
| ConfigurationVersion | not used to decide anything (see above). | not referenced in the hand-written framework at the pin (`git grep -il ConfigurationVersion 6170af84 -- src/darwin/Framework/CHIP` lists generated files only). |

**Verdict A.3:** neither controller in the trees re-reads after a composition change and neither
consults ConfigurationVersion; both act on the report itself. What the app above Matter.framework
does in `deviceConfigurationChanged:` is not in the trees.

### A.4 What the node can observe — and what it proves

| Observation (node) | Proves | Does not prove |
| --- | --- | --- |
| The report carrying the new PartsList (and the new endpoint's clusters) was answered with StatusResponse Success on subscription S of fabric F | delivered to that controller (R: delivery is all both controllers need, A.3) | that the ecosystem shows the device; UI decisions are not in the trees |
| No live subscription for fabric F at the time of the change | nothing was delivered; the controller learns it at its next subscribe (priming report) | — (see `reachability`) |
| Report unacknowledged / subscription ended after the change | not delivered | why (see `reachability`) |
| A later Read, Subscribe, Write or Invoke that names the **new endpoint id** | the controller has the endpoint (O, strongest positive signal) | — |
| No request for the new endpoint id | **nothing**: a wildcard subscriber needs no read (A.1, A.3) | "did not re-read" as a fault |
| A request for a **removed** endpoint id (answer UNSUPPORTED_ENDPOINT, B.1) after the removal was delivered | the controller still holds the old endpoint (O) | whether it will prune later (Matter.framework prunes only on a root PartsList change, `MTR:4666`) |
| A subscription whose attribute paths are concrete (no wildcard endpoint) | that controller cannot receive a new endpoint by report (R: the dirty set is processed against the subscription's own request, §E.3) | — |

**Verdict A.4:** "controller-did-not-reread" is not a defensible diagnosis — the references show
that not reading is the normal case. The defensible pair is *delivered / not delivered* per fabric,
plus *used / not yet used* per new endpoint, plus *stale use* of removed endpoints.

### A.5 Diagnoses

| Code | Signal | Ambiguous with | Steps |
| --- | --- | --- | --- |
| `composition-not-delivered` (R) | change at T; fabric F had no subscription, or the report was not acknowledged. | controller off vs. unreachable → `reachability` report. | open the ecosystem app / restart the hub; see the reachability report. |
| `composition-delivered-unused` (O) | report acknowledged on F; no request ever names the new endpoint. Verdict "delivered; what the ecosystem shows is its own decision". | unsupported device type in that ecosystem; ecosystem delay; device hidden in a default room. Not separable from the node. | look for the device in the app's unassigned/default room; check the device type is one the ecosystem supports; restart the hub. |
| `composition-in-use` (O) | a request names the new endpoint. | — | none. |
| `stale-endpoint-use` (O) | requests for a removed endpoint after its removal was acknowledged. | controller cache not pruned (A.3). | restart the controller; remove the stale device in the app. |
| `endpoint-reused` (O, internal or host) | an endpoint number whose identity (host device id / UniqueID / device types) differs from the last holder of that number in the store. | host changed its device ids; store reset. | report with both identities; the controller may show the old name/room on the new device until it re-reads. |
| `unique-id-changed` (O, host) | same host device, new UniqueID (references: fixed after start, `BAD:129-136`; persisted, `BDBI:93-95`). | store loss. | controllers may treat it as a new device; expect duplicates. |
| `stale-name` (R for the mechanism) | NodeLabel the host supplies ≠ NodeLabel served; a Write of NodeLabel from fabric F is on record (chip keeps the written label over the app's initial one, `BDC:264-274`). Or: label change delivered (acknowledged) and the ecosystem still shows the old name → "delivered; ecosystems keep their own names" (not in the trees). | which name the ecosystem displays: its own, user-given, or NodeLabel. | rename in the ecosystem app; if a controller wrote the label, say which fabric. |
| `reachable-flapping` (O) | N Reachable transitions of one endpoint in a window (each is an attribute report plus an event, A.1). | host link quality. | host section: why the host reports unreachable. |
| `configuration-version-not-raised` (O, internal) | effective surface changed across an assembly and the root ConfigurationVersion did not move (our Ahead behaviour). | — | defect report. |
| `partslist-unchanged-surface-changed` (O) | endpoint kept its number, its ServerList/DeviceTypeList changed. Both controllers handle it from the report (`MTR:4507-4509`, `CStr:1065-1094`). | — | finding, not a fault. |

No ecosystem-specific step is justified by the trees for this kind; §I.5's fabric→ecosystem
mapping only labels *which* fabric a row is about.

---

## B. `command`

### B.1 Status codes and where they originate (matter.js server)

Order of checks per concrete path — the order decides which status hides which:

**Invoke** (`CIR`): Operate/ACL check on the location first (`:257-260`) → UNSUPPORTED_ENDPOINT
(`:263-264`) → UNSUPPORTED_CLUSTER (`:266-267`) → UNSUPPORTED_COMMAND (`:269-270`) → the command's
own privilege (`:273-278`) → INVALID_TRANSPORT_TYPE for a large-message command on a normal session
(`:282-284`) → UNSUPPORTED_ACCESS for a fabric-scoped command without fabric (`:287-289`) →
NEEDS_TIMED_INTERACTION (`:292-294`) → decode + schema validation (`:484-486`) → handler (`:488`).

**Write** (`AWR`): View/ACL first (`:222-225`) → UNSUPPORTED_ENDPOINT / _CLUSTER / _ATTRIBUTE
(`:228-235`) → UNSUPPORTED_WRITE (`:238-240`) → write privilege (`:243-247`) →
NEEDS_TIMED_INTERACTION (`:251-253`) → UNSUPPORTED_ACCESS, fabric-scoped without fabric
(`:255-257`) → DATA_VERSION_MISMATCH (`:261-263`) → decode, set, commit (`:433-445`).

| Status | Layer | Origin |
| --- | --- | --- |
| UNSUPPORTED_ACCESS | ACL | `Authority.Unauthorized` (`CIR:420-421`, `AWR:380`); also "fabric-scoped without fabric" (above). |
| ACCESS_RESTRICTED | ACL (ARL) | `Authority.Restricted` (`CIR:423-424`, `AWR:383`) — mapped, but never produced for a remote actor at the pin (§E.3). |
| UNSUPPORTED_ENDPOINT / _CLUSTER / _COMMAND / _ATTRIBUTE / _WRITE | interaction layer (data-model lookup) | above. Only **after** the first ACL check: a subject without access gets UNSUPPORTED_ACCESS for a path that does not exist. |
| NEEDS_TIMED_INTERACTION | interaction layer | above. |
| TIMED_REQUEST_MISMATCH | message level | `timedRequest` flag ≠ "a Timed Request preceded on this exchange" (`IS:436-441` write, `:999-1004` invoke). Answer is a **StatusResponse message**, no per-path status (`IM:426-460`). |
| TIMEOUT | message level | the timed window expired before the Write/Invoke arrived (`IS:431-434`, `:994-997`); window set from the request (`IS:1202-1214`). |
| INVALID_ACTION | message level | malformed combinations: chunked timed write (`IS:424-429`), timed on a non-unicast session (`IS:446-451`, `:1009-1014`), too many invoke paths (`IS:1017-1022`), list-index write (`AWR:426-430`), wildcard/group shapes (`CIR:80-94`, `:138-144`). |
| INVALID_COMMAND | interaction layer | payload does not decode against the command schema (`CIR:556-562`); a validation error that carried INVALID_ACTION (type mismatch, mandatory field missing — `VErr:35-37`, `:45-47`) is rewritten to INVALID_COMMAND (`CIR:529-535`). |
| CONSTRAINT_ERROR | schema validation, before the handler | `ValidationError` default (`VErr:16-20`); `ConstraintError`, `IntegerRangeError`, `UnknownEnumValueError`, `ConformanceError` (`AErr:77-116`). On a write the same errors surface from the set (`AWR:463-469`). |
| INVALID_DATA_TYPE | schema validation | `ValidateError` default (`AErr:55-57`). |
| DATA_VERSION_MISMATCH | interaction layer | `AWR:261-263`. |
| BUSY | interaction layer | another exchange is writing the same attribute (`IS:211-214`, `:510-513`); a list ADD without a preceding REPLACE, "Chip SDK returns BUSY … so we do too" (`IS:516-535`). Behaviours may throw it too (Thermostat atomic write, `node/src/behaviors/thermostat/AtomicWriteHandler.ts:477`). |
| INVALID_IN_STATE, RESOURCE_EXHAUSTED, NOT_FOUND, … | **behaviour** | whatever `StatusResponseError` the handler throws is passed through with its code (`CIR:518-523`); e.g. `ThermostatServer.ts:611`, `:618`. |
| cluster-specific status | **behaviour** | `sre.clusterCode` (`CIR:523`); with a cluster status the outer status is forced to SUCCESS or FAILURE (`CIR:448-451`, `AWR:395-396`). |
| FAILURE | behaviour, unclassified | a handler error that is **not** a `StatusResponseError` → FAILURE, logged "Unhandled error invoking command" (`CIR:512`, `:519-520`); the transaction is rolled back (`CIR:516`). A response the schema cannot encode also ends here (`CIR:490-493`). |
| SUCCESS | — | handler returned; empty response → status, else response data (`CIR:495-508`). |

Wildcard and group paths never produce an error status: failing checks drop the path silently
(`AWR:333-353`, `:362-365`).

chip agrees on the shape: TIMED_REQUEST_MISMATCH (`CHI:336`, `WH:663`), TIMEOUT when the following
action arrives after the limit (`TH:67-71`), INVALID_ACTION for an unexpected message in a timed
exchange (`TH:91-96`), INVALID_COMMAND when fields do not parse (`CHI:639-642`), BUSY for the list
rule (`WH:370`), UNSUPPORTED_WRITE / NEEDS_TIMED_INTERACTION / UNSUPPORTED_ACCESS /
DATA_VERSION_MISMATCH / ACCESS_RESTRICTED on write (`WH:791`, `:802`, `:811`, `:825`, `:866-871`).

**Verdict B.1:** the layer is recoverable from *which check produced the status*, not from the
status number: UNSUPPORTED_ACCESS has two origins (ACL, fabric-scoped), BUSY two (interaction,
behaviour), FAILURE and CONSTRAINT_ERROR can come from validation or from a handler. The ring must
record the **origin** next to the status (`acl`, `path`, `timed`, `message`, `validation`,
`server`, `host`), set at the place the status is created.

### B.2 A slow handler — what the controller sees

- Neither reference bounds the handler: matter.js awaits it (`CIR:488`); nothing in `CIR`/`IS` times
  it out.
- The request is acknowledged without the response: a standalone ack goes out 200 ms after a message
  that needs one (`ME:274-283`, `:566-573`, `MRP:47-48`; chip default `CHIP_CONFIG_RMP_DEFAULT_ACK_TIMEOUT`
  200 ms, `src/messaging/ReliableMessageProtocolConfig.h:94-95`). So a slow handler causes **no
  retransmission** of the request.
- The controller's wait: chip uses "ack timeout + 2 s processing + receipt timeout"
  (`src/transport/Session.cpp:68-79`, `kExpectedIMProcessingTime` = 2 s,
  `src/app/InteractionModelTimeout.h:27`; `CommandSender.cpp:138-139`, `WriteClient.cpp:479`), unless
  the caller passes its own timeout (`CommandSender.cpp:138-139`; Matter.framework forwards
  `serverSideProcessingTimeout`, `MTR:3910-3920`, `:3984`). matter.js waits MRP both ways + 2 s + a
  5 s buffer (`MRP:55`, `:61`, `:101-109`; `ME:894-917`).
- On expiry chip reports `CHIP_ERROR_TIMEOUT` (`CommandSender.cpp:370-378`, `WriteClient.cpp:638-645`).
  **If the request had been acked, the session is kept**; only an un-acked request marks a CASE
  session defunct (`EC:486-496`). So "host slow" does not cost the session; "request never arrived"
  does (and shows up in `reachability`).
- The late answer: acked and dropped by both controllers, session unaffected (§E.2).

**Verdict B.2:** a handler slower than roughly 2 s plus the MRP round trip is a timeout on the
controller although the node later answers SUCCESS. The node sees: request received, ack sent,
handler duration D, response sent at T+D. Budget to print:
the session's MRP parameters + 2 s (O: our computation of chip's formula, not a value the peer
tells us).

### B.3 A write or command that "springs back"

1. **Expected value expiring (Matter.framework, R).** A write or invoke with expected values shows
   them at once; on an error they are removed and the cached value is reported again
   (`MTR:3799-3804`, `:3955-3957`, `:5164-5190`); without an error they expire after the interval
   and the **cached** value is reported if it differs (`MTR:4346-4390`). So: host accepted with
   SUCCESS but never changed the attribute (no report before expiry) ⇒ the UI flips back with no
   further message on the wire.
2. **Refusal with rollback (matter.js, R).** A failing handler or set rolls the transaction back
   (`CIR:516`, `AWR:464`): no attribute changed, no report; the controller only has the status.
3. **Accepted, then corrected (O).** The reference servers set state in the command itself
   (`node/src/behaviors/on-off/OnOffServer.ts:97-101`); a host that later reports the device's real
   state produces a second report with the old value. On the wire: SUCCESS, report new, report old.
4. **BUSY retried (R).** Matter.framework retries an invoke answered BUSY up to five times without
   backoff (`MTR:3993-3997`); the user sees a delay, not an error.

**Verdict B.3:** spring-back is identifiable from the ring alone when it records, per request: the
status with origin, whether the target attribute changed, and the attribute reports of that
endpoint within a window after it (value hashes suffice). Cases 1 and 3 differ exactly in "no
report" vs. "report forth and back".

### B.4 Diagnoses

| Code | Who | Signal | Steps |
| --- | --- | --- | --- |
| `acl-denied` (R) | Matter refused | origin `acl`, UNSUPPORTED_ACCESS or ACCESS_RESTRICTED; subject and fabric on record. | the controller's fabric has no privilege for this endpoint/cluster: check ACL entries (reachability/§I.1 lists who wrote them). |
| `timed-required` / `timed-mismatch` / `timed-expired` (R) | controller sent something odd | NEEDS_TIMED_INTERACTION; TIMED_REQUEST_MISMATCH; TIMEOUT with the gap between Timed Request and action vs. the requested window. | controller defect or, for `timed-expired`, latency: show the gap. |
| `path-unknown` (R) | controller odd, or stale | UNSUPPORTED_ENDPOINT/_CLUSTER/_COMMAND/_ATTRIBUTE; link to `stale-endpoint-use` when the endpoint existed before. | restart the controller; if the element should exist: host mapping (host section). |
| `not-writable` (R) | controller odd | UNSUPPORTED_WRITE. | none; report which attribute. |
| `payload-invalid` (R) | controller odd | INVALID_COMMAND, INVALID_ACTION, INVALID_DATA_TYPE with the field name (`CIR:529-532`). | controller defect; public report keeps field name, not value. |
| `constraint-refused` (R) | Matter refused | CONSTRAINT_ERROR, origin `validation`: the constraint that failed. | value outside the range the device declares; if the range is wrong, host mapping. |
| `data-version-mismatch`, `write-busy` (R) | Matter refused, transient | DATA_VERSION_MISMATCH; BUSY origin `message`. | none once; repeated = two controllers writing the same attribute. |
| `server-refused` (R) | device logic refused | origin `server`: a cluster server's own StatusResponseError passed through with its code (`CIR:518-523`). | the device's state refused it; the status names why. |
| `host-refused` (O) | host refused | status created from the host port's answer (origin `host`): the status the host chose, its reason from the host section (§I.3). | host repository; the section says why. |
| `host-error` (R for the mapping) | host failed | FAILURE from an unclassified host/handler error (`CIR:512-520`). | host repository, with the error text (Full only). |
| `host-slow` (O) | host slow | handler duration above the controller's budget (B.2); response sent late. The ack of the late response proves nothing (§E.2). | host repository; the controller reported a timeout although the action may have happened. |
| `accepted-not-applied` (O) | host | SUCCESS, no change of the target attribute within the window (B.3 case 1). | host/device did not act; UI flips back. |
| `accepted-then-reverted` (O) | host/device | SUCCESS, report forth, report back (B.3 case 3). | device refused or was overridden; host section. |
| `device-unreachable-command` (O) | device | request on an endpoint whose Reachable is false. The status is the host's choice; chip's example answers a write there with FAILURE (`BA:614-622`). | check the bridged device. |
| `request-not-received` (O) | environment | the user acted, the ring has no request in that time. | `reachability` report — it never reached the node. |

Kept apart on purpose: *Matter refused* = origin `acl`/`path`/`timed`/`validation`/`message`
(module repository, or the controller); *host refused / slow* = origin `host` or duration (host
repository); *controller odd* = the message-level and payload rows.

---

## C. Secrets and identifiers — Public variant

| Item | Kind | Public |
| --- | --- | --- |
| Command fields, written attribute values | may be credentials or personal: matter.js marks secret fields in the model and redacts them before logging (`model/src/logic/SecretRedaction.ts:13-37`; used for writes `AWR:441`, `:458`, invokes `PS:633-636`); marked at the pin: DoorLock `PinCode`/`CredentialData` (`model/src/standard/elements/door-lock-cluster.element.ts:231-245`, `:504`), AccountLogin `SetupPin`, ContentControl PINs, `PakePasscodeVerifier`. | **no values at all** in Public: cluster, command/attribute id, field names, encoded size, a salted hash of the value for "same/different" (spring-back). Full: values, except fields the schema marks secret — never, in either variant. The snapshot carries the mark (§E.1). |
| NodeLabel, ProductLabel, host device names, room/location (`DeviceLocation`, `BDC:253-257`), semantic-tag labels | personal (names of rooms and people) | salted hash + length; keep "changed / unchanged". |
| UniqueID, SerialNumber (bridged and root) | stable device identifier | salted hash. |
| Host device ids / addresses (host section) | host identifier | the host redacts; the frame hashes again (§I.3). |
| Endpoint numbers, cluster/attribute/command ids, device type ids, revisions, FeatureMap, ConfigurationVersion, DataVersion | structural | keep — they are the diagnosis. |
| VendorName, ProductName, VendorID, ProductID of bridged devices | product identity | keep VendorID/ProductID; names: keep (not personal) — but a host that puts user text into ProductName makes it personal; hash when it equals NodeLabel. |
| Subject node id, fabric id, CATs of the requester | identifier | as in the frame (`Fabric`): hash ids, keep vendor ids. |
| Group id of a group command | identifier | hash. |
| Free-text host reason / error text | may embed names and addresses | Full only; Public keeps a host-supplied reason **code**. |
| Timestamps, durations, status + origin | — | keep. |

**Verdict C:** the dangerous field of this kind is the payload. Everything else follows the frame's
existing rule (hash identifiers and names, keep structure).

---

## D. Verdicts in one place

1. Composition change = Descriptor report + pushed attributes of the new endpoint on running
   subscriptions; no event, no automatic ConfigurationVersion raise in either reference (A.1).
2. Our automatic raise remains *Ahead of matter.js*; marker holds at `db91886c` (A.1).
3. Endpoint numbers: stable per endpoint id, new numbers never-used until wrap, persisted
   (`SES:96-184`); reuse for another device is a finding (A.2).
4. No controller in the trees re-reads or consults ConfigurationVersion; drop
   `controller-did-not-reread`, use delivered / unused / in-use / stale-use (A.3–A.5).
5. A status needs its origin recorded at creation; the number alone does not separate ACL, path,
   timed, validation, server and host (B.1).
6. A slow host is a controller timeout without session loss, because the request was acked
   (`EC:486-496`); record handler duration; the late response's ack is no evidence (B.2, §E.2).
7. Spring-back has four mechanisms; the ring separates them with status + "attribute changed" +
   reports in a window (B.3).
8. Public variant: no payload values; schema-secret fields in neither variant (C).

The open points of the first pass are closed in §E.

---

## E. Second pass (same pins) — the open points closed

Additional short names: `EM` = matter.js `protocol/src/protocol/ExchangeManager.ts`, `DS` =
`node/src/behavior/state/managed/Datasource.ts`, `RAC` =
`node/src/behavior/context/server/RemoteActorContext.ts`, `CI` =
`protocol/src/action/client/ClientInteraction.ts`, `ASR` =
`protocol/src/action/server/AttributeSubscriptionResponse.ts`; chip `EMgr` =
`src/messaging/ExchangeMgr.cpp`.

### E.1 `isSecret` in the snapshot

`SecretRedaction.ts` holds **no list**: it redacts what the model marks
(`ValueModel.effectiveIsSecret`, `model/src/models/ValueModel.ts:79-90`, which also follows the base
chain, so a derived or shadowing field inherits the mark). The marks are `isSecret: true` in
`model/src/standard/elements/`; the only other setter is the `secret` decorator
(`model/src/decoration/decorators/secret.ts:22`), with no use in `packages/*/src` at the pin.

Count at `db91886c`: 41 (`git grep -c 'isSecret: true' db91886c -- packages/model/src/standard/elements`),
per cluster: DoorLock 8, IcdManagement 4, ContentControl 4, GroupKeyManagement 3, JointFabricDatastore 3,
ThreadBorderRouterManagement 3, AccountLogin 2, GeneralDiagnostics 2, Groupcast 2,
NetworkCommissioning 2, ThreadNetworkDirectory 2, and 1 each in AdministratorCommissioning,
CommissionerControl, JointFabricAdministrator, OperationalCredentials, WebRtcTransportDefinitions,
WiFiNetworkManagement. `parity/schema.json` (`sourceCommit` `db91886c…`) carries 41 with the same
per-cluster counts:

NetworkCommissioning `AddOrUpdateWiFiNetwork.Credentials`, `AddOrUpdateThreadNetwork.OperationalDataset`;
GeneralDiagnostics `TestEventTrigger.EnableKey`, `PayloadTestRequest.EnableKey`;
AdministratorCommissioning `OpenCommissioningWindow.PakePasscodeVerifier`; OperationalCredentials
`AddNoc.IpkValue`; GroupKeyManagement `GroupKeySetStruct.EpochKey0/1/2`; IcdManagement
`RegisterClient.Key`, `RegisterClient.VerificationKey`, `UnregisterClient.VerificationKey`,
`MonitoringRegistrationStruct.Key`; Groupcast `JoinGroup.Key`, `UpdateGroupKey.Key`; DoorLock
attribute `AliroGroupResolvingKey`, `LockDoor.PinCode`, `UnlockDoor.PinCode`,
`UnlockWithTimeout.PinCode`, `UnboltDoor.PinCode`, `SetCredential.CredentialData`,
`SetAliroReaderConfig.SigningKey`, `SetAliroReaderConfig.GroupResolvingKey`; WiFiNetworkManagement
`NetworkPassphraseResponse.Passphrase`; ThreadBorderRouterManagement `DatasetResponse.Dataset`,
`SetActiveDatasetRequest.ActiveDataset`, `SetPendingDatasetRequest.PendingDataset`;
ThreadNetworkDirectory `AddNetwork.OperationalDataset`, `OperationalDatasetResponse.OperationalDataset`;
AccountLogin `GetSetupPinResponse.SetupPin`, `Login.SetupPin`; ContentControl `UpdatePin.OldPin`,
`UpdatePin.NewPin`, `ResetPinResponse.PinCode`, `AddBonusTime.PinCode`; CommissionerControl
`ReverseOpenCommissioningWindow.PakePasscodeVerifier`; JointFabricDatastore
`DatastoreGroupKeySetStruct.EpochKey0/1/2`; JointFabricAdministrator
`OpenJointCommissioningWindow.PakePasscodeVerifier`; WebRtcTransportDefinitions
`ICEServerStruct.Credential`.

**Verdict E.1:** confirmed, 41 = 41, same clusters. Three consequences for the ring: (a) the mark is
on **responses and structs** too (`NetworkPassphraseResponse`, `DatasetResponse`,
`GetSetupPinResponse`, `GroupKeySetStruct`, `ICEServerStruct`), so response payloads and struct
members inside lists need the same walk as request fields; (b) redaction must follow the type, not
the top-level field name (matter.js searches at any depth, `SecretRedaction.ts:62-73`); (c) a field
matter.js does not mark is not thereby harmless — the Public rule "no payload values" stays, the mark
only governs the Full variant.

### E.2 A late response on a closed exchange

- chip controller: no exchange matches; the message is not from an initiator, so no unsolicited
  handler is searched (`EMgr:336-339`); it needs an ack, so the "unsolicited without originator"
  error branch (`EMgr:362-373`) is skipped and an **ephemeral exchange sends a standalone ack**
  (`EMgr:445-471`). No error is logged on that path, the payload is dropped, the session is not
  touched. The application already got `CHIP_ERROR_TIMEOUT` (B.2). Exception: a session already
  marked inactive drops it with "Dropping message on inactive session that does not match an existing
  exchange" (`EMgr:332`) — that is the un-acked-request case, not the slow-host case.
- matter.js controller: unknown exchange, not an initiator message, requires ack → debug "Ignore …
  unsolicited message", **ack and close** (`EM:490-500`, `:539-545`); an exchange still closing does
  the same with "message because exchange is closing" (`EM:416-427`). Session untouched. The caller
  already got `PeerMessageMissingError` (`ME:914-916`).

**Verdict E.2:** in both stacks the late response is acknowledged and discarded, silently for the
user, and the session survives. Therefore the node's "late response was acked" is **not** evidence
the controller saw the result; the only evidence that a controller timed out is the duration
exceeding the budget (O). `host-slow` keeps its verdict "likely timed out at the controller".

### E.3 Unread sources a diagnosis depended on — now read

| Source | Fact | Affects |
| --- | --- | --- |
| `RAC:218-246` | `authorityAt` returns only `Granted` or `Unauthorized`; "TODO - Matter 1.4 - add support for ARLs". `Restricted` is never produced for a remote actor at the pin. | `acl-denied`: in matter.js ACCESS_RESTRICTED is unreachable; chip produces it (`WH:866-871`). Our ARL behaviour has chip as authority. |
| `ASR:25-26`, `SS:543-544`, `:898-904` | the dirty set is handed to a reader that processes the subscription's own request "with a filter"; only paths the request covers are sent. | A.4 last row is R, not O. |
| `DS:984-992`, `:1615-1617` | a set to an equal value is no change: no version bump, no report. | `accepted-not-applied`: a command that sets the value it already has produces no report either — the ring must compare *before/after of the attribute*, not "a report followed". |
| `DS:746-749` + `basic-information.element.ts:36-37` (NodeLabel `RW VM`, quality `N`; the bridged cluster derives from it, `bridged-device-basic-information.element.ts:19`, `:30`) | stored values overlay the application's defaults at start. | `stale-name`: matter.js behaves like chip (`BDC:264-274`) — a label a controller wrote survives a restart over the host's configured one. Mechanism is R in both. |
| `ME:1088-1129` | the timed window is a timer on the exchange; a second Timed Request on it is INVALID_ACTION (`:1089-1092`); "expired" = timer exists and is not running. | `timed-expired`, `timed-mismatch`: as stated in B.1. |
| `CI:194`, `:537-542` | matter.js's client default timed window is 10 s; response wait uses `expectedProcessingTime`, 30 s minimum when the caller sets the fail-safe flag. | `timed-expired` (typical window), `host-slow` (budget is caller-dependent on matter.js too). |
| `EMgr`, `EM` | §E.2. | `host-slow`. |

**Codes that still rest on an unread or absent source:**

- `composition-delivered-unused`, `stale-name` (second half: what name an ecosystem shows) — rest on
  closed controllers; not in the trees, the verdict says so.
- `stale-endpoint-use` — Matter.framework's pruning is read (`MTR:4666`); the app above it is not in
  the trees.
- `device-unreachable-command` — status for a command on an unreachable bridged device: no rule in
  either tree (matter.js has none; chip only the example's write callback, `BA:614-622`). Host choice.
- `request-not-received` — rests on the `reachability` note, not on this read.
- `host-slow` budget for Matter.framework's caller-supplied `serverSideProcessingTimeout`: the value
  the app passes is not in the trees; the budget printed is chip's default formula.
- `write-busy` (repeated = two controllers): the "two controllers" reading is O.
- chip's `DescriptorCluster.cpp`, `AccessControl.cpp`, `InteractionModelEngine.cpp` timed dispatch,
  matter.js `FabricAccessControl.ts`, `PairedNode` past `:905`: still unread; **no code depends on
  them** (the statuses they lead to are cited at the point they are emitted).

Code list change: the implementation added `server-refused` (B.4) and, for statuses of origin `message` that are neither payload nor write contention, `no-accessing-fabric`, `transport-unsupported` and `interaction-busy`. `acl-denied` gains the sub-reason `restricted` (chip only);
`accepted-not-applied` is defined on attribute state, see E.4.

### E.4 Observation window for B.3

What the node needs is two different things, and the references give a timer for each:

1. **Did the host apply it?** — attribute state before the handler vs. at window end; no report
   needed (`DS:984-992`). The references' own allowance for processing is 2 s: chip
   `kExpectedIMProcessingTime` (`InteractionModelTimeout.h:27`), matter.js
   `DEFAULT_EXPECTED_PROCESSING_TIME` (`MRP:55`).
2. **Could the controller have learned it?** — a report on subscription S leaves no earlier than the
   last report + S's MinIntervalFloor (`SS:470-476`) and then needs its MRP exchange. chip's bound for
   one such round is ack timeout + receipt timeout (`Session.cpp:76-79`); matter.js adds a 5 s buffer
   (`MRP:61`, `:101-109`).

Proposal: `W(S) = max(2 s, MinIntervalFloor(S)) + ackTimeout(S) + receiptTimeout(S)`, computed per
subscription from the session's negotiated MRP parameters, measured from the **response being sent**
(not from request receipt, so a slow handler does not eat the window). Without a subscription on that
fabric: `W = 2 s`, verdict on attribute state only, and the line "no subscriber: this controller
learns the value at its next read".

- `accepted-not-applied`: SUCCESS, the command implies a target value different from the value before
  (O: per-command knowledge; where unknown, the code is not raised), attribute unchanged at `W`.
- `accepted-then-reverted`: attribute changed after the response and is back at the pre-request value
  within `W` of that change (same formula, restarted at the first change). O.
- Matter.framework's own expiry is the caller's `expectedValueInterval`, clamped to ≥ 1 ms
  (`MTR:3696`, `:3914-3917`) — no default exists to mirror; if the app's interval is shorter than
  `W(S)`, its UI flips back before our report can arrive, and that is indistinguishable from the node.

**Verdict E.4:** `W(S)` above is built only from timers both references use; the 2 s floor and the
MinIntervalFloor term are R, the "restart at first change" rule and the per-command target value are O.
