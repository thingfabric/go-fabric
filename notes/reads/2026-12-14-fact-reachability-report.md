# Fact note — `reachability` report (wave C), both roles, reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §H row `reachability`, §I.1
(fabric lifecycle), §I.4 (probes), §I.5 (ecosystems); frame `diagreport/report.go`, `diagreport/code.go`
(worktree at 8e97eb76). Builds on `2026-12-14-fact-pairing-report.md` and
`2026-12-14-fact-pairing-report-node.md`; the fail-safe (node note §1.4) is not repeated.

Pins: matter.js `db91886c` (`git show db91886c:packages/<path>`), connectedhomeip `6170af84`
(`git show 6170af84:src/<path>`).

**Not read, so no statement covers it** (after the second pass, §7): matter.js `DnssdSolicitor.ts`,
`IpServiceResolution.ts`, `IcdPeerSchedule.ts`, `IcdCheckInBackOff.ts`, `FabricIcd.ts`, most of the
body of `InterfaceResponder.ts`; chip's `SubscriptionResumptionSessionEstablisher.cpp`,
`DefaultSessionResumptionStorage`, DNS-SD back ends other than Linux minimal mDNS and Avahi, Thread,
TCP, `MTROperationalBrowser`; any closed controller. "Not in the trees" below means: the two trees do not show it. Apple's `Matter.framework`
(`darwin/Framework/CHIP/`) is in chip's tree and is cited as *that framework*, not as "Apple Home".

Short names — matter.js: `SS` = `node/src/node/server/ServerSubscription.ts`, `IS` =
`node/src/node/server/InteractionServer.ts`, `SubS` =
`node/src/behavior/system/subscriptions/SubscriptionsServer.ts`, `NC` =
`node/src/behavior/system/network/NetworkClient.ts`, `Peers` = `node/src/node/client/Peers.ts`, `OCS`
= `node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts`, `Sust` =
`protocol/src/action/client/subscription/SustainedSubscription.ts`, `PSub` = `…/PeerSubscription.ts`,
`CSubs` = `…/ClientSubscriptions.ts`, `CSH` = `…/ClientSubscriptionHandler.ts`, `CI` =
`protocol/src/action/client/ClientInteraction.ts`, `PC` = `protocol/src/peer/PeerConnection.ts`,
`PAM` = `protocol/src/peer/PeerAddressMonitor.ts`, `PTP` = `protocol/src/peer/PeerTimingParameters.ts`,
`ICS` = `protocol/src/peer/InitialContactSchedule.ts`, `SM` = `protocol/src/session/SessionManager.ts`,
`NS` = `protocol/src/session/NodeSession.ts`, `CS`/`CC` = `protocol/src/session/case/CaseServer.ts` /
`CaseClient.ts`, `ME` = `protocol/src/protocol/MessageExchange.ts`, `EM` =
`protocol/src/protocol/ExchangeManager.ts`, `DA` = `protocol/src/advertisement/DeviceAdvertiser.ts`,
`MAdv` = `protocol/src/advertisement/mdns/MdnsAdvertiser.ts`, `MSrv` = `protocol/src/mdns/MdnsServer.ts`,
`Fab` = `protocol/src/fabric/Fabric.ts`, `FC` = `protocol/src/common/FailsafeContext.ts`. chip: `RC` =
`app/ReadClient.cpp`, `RH` = `app/ReadHandler.cpp`, `IME` = `app/InteractionModelEngine.cpp`, `RMM` =
`messaging/ReliableMessageMgr.cpp`, `OSS` = `app/OperationalSessionSetup.cpp`, `CASE` =
`protocols/secure_channel/CASESession.cpp`, `OCC` =
`app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`, `Srv.h` =
`app/server/Server.h`, `Adv` = `lib/dnssd/Advertiser_ImplMinimalMdns.cpp`, `MTR` =
`darwin/Framework/CHIP/MTRDevice_Concrete.mm`, `Cfg` = `lib/core/CHIPConfig.h`.

---

## 1. Signals and their meaning

### 1.1 Subscriptions — publisher side (our node)

| Point | matter.js | chip |
| --- | --- | --- |
| MaxInterval granted | `min(requested ceiling, node config 3 min default)` raised to the floor, plus up to 10 s random, capped at 1 h (`SS:70-73`, `:317-345`); LIT ICD: IdleModeDuration (`SS:305-315`). | the subscriber's ceiling as sent (`RH:762-765`); ICD build: IdleModeDuration bounded by floor and ceiling (`RH:767-803`). |
| When a report goes out with no change | at `sendInterval` = half of MaxInterval, or 0.8× when half is under a minute (`SS:281-287`) — matter.js sends its keep-alive early, chip-tool style. | at MaxInterval after the last report (§7.1). |
| Publisher gives up | third consecutive failed update: "Giving up on subscription … after 3 failed updates; the controller must subscribe again", **session left open** (`SS:579-603`). The counter resets when the subscription moves to a newer session (`SS:820-833`). | first report whose StatusResponse times out: `OnResponseTimeout` closes the handler (`RH:403-435`); with ICD check-in built, a check-in is sent first (`RH:407-430`). |
| Peer refuses a report | `InvalidSubscription`/`Failure` status → "reported invalid by peer", terminated (`SS:976-984`). | non-success status → `Close()` (`RH:376-393`). |
| New Subscribe with `keepSubscriptions=false` | every subscription of that peer cancelled (`IS:652-668`, `SS:259-270` "cancelled by peer"). | same, "Deleting previous active subscription" (`IME:757-772`). |
| Session closes | its subscriptions close with it (`NS:485-498`). | no callback; the handler dies at its next report (§7.1). |
| Newer CASE session of the same peer with equal CATs | subscriptions move to it, the old session stays (`SM:751-767`, `:1242-1244`, `NS:258-268`). | `SecureSessionTable::NewerSessionAvailable` shifts holders (`transport/SecureSessionTable.h:100-118`). |
| Fabric removed | sessions force-closed, see §2. | "Deleting expired ReadHandler" (`IME:2079-2090`). |
| Resource eviction | not found. | "Evicting Subscription ID" (`IME:1241`); unlimited on heap builds (`IME:1252-1259`). |
| After a node restart | former subscriptions are persisted and re-established by the node, 2 s per peer (`SubS:37-38`, `:252-375`); disabled on an ICD (`node/src/behaviors/icd-management/IcdManagementServer.ts:231-236`). | optional (`#if CHIP_CONFIG_PERSIST_SUBSCRIPTIONS`, `RH:432-436`; resume timer `IME:568-581`). |

**Verdict:** the publisher's only liveness evidence for a controller is the acknowledgement of its
reports. Record per subscription: fabric, peer, floor/ceiling/granted/send interval, last acknowledged
report, and the **end reason** as one of: peer-cancel (new subscribe), peer-refused,
report-unacknowledged (count), session-closed (with the session's reason, §1.3), fabric-removed,
shutdown. matter.js logs each of these separately; no single field carries it.

### 1.2 Subscriptions — subscriber side (our controller)

| Point | matter.js | chip `ReadClient` | Matter.framework |
| --- | --- | --- | --- |
| Liveness timeout | MaxInterval + 2 × max peer response time (`PSub:43-45`); checked by one timer (`CSubs:227-276`); "timed out after" (`PSub:47-58`). | MaxInterval + peer-side round trip (`RC:998-1034`); "Subscription Liveness timeout" (`RC:1049-1077`). | uses ReadClient. |
| On timeout | subscription closed; session no longer trusted → **probe** (empty read) → on failure the session is closed and a new one made (`Sust:150-158`, `:186-195`, `PAM:258-265`); then "Replacing subscription … after loss" (`Sust:318`). | every CASE session to the peer without newer activity is marked defunct (`RC:1080-1103`), then resubscribe with a new CASE (`RC:1330`). | state → Unknown, then reattempt (`MTR:1652-1660`). |
| Resubscribe backoff | subscribe attempts 15 s ×2 up to 1 h, jitter 0.25, no end (`Sust:614-629`); the CASE below it has its own delays (§1.3). | random in [30 %, 100 %] of `fib(n)×10 s`, n ≤ 14, then 5 538 s ≈ 92 min (`RC:119-146`; `Cfg:1386`, `:1402`, `:1415`, `:1429`); `n` resets on success (`RC:1139`). | doubles from 1 s to 3600 s (`MTR:349-350`, `:1795-1815`); Busy resets it (`MTR:1798-1806`). |
| Requested ceiling | caller's. | caller's. | peer's idle interval clamped to 10…60 min, floor 0, `keepSubscriptions=true` (`MTR:1070-1071`, `:3305-3330`). |
| Shortcut out of the backoff | mDNS change kicks the connection (`PTP:199-205`). | none in ReadClient. | **an operational advertisement of the node triggers an immediate resubscribe** (`MTR:1195-1203`; from `MTRDeviceControllerFactory.mm:1142-1151`). |
| Report for an unknown subscription | answered `InvalidSubscription` (`CSH:92-103`). | same (`IME:1028-1036`). | — |
| "Unreachable" shown | `NodeConnectionState`: Connected / Reconnecting / WaitingForDeviceDiscovery / Disconnected (`NC:374-397`); likely-offline latch set once Sigma1 retransmissions exceed 5 (`ICS:172-174`, `NC:85`, `:401-407`). | — | Unreachable on a subscription error (`MTR:1501-1511`) or 10 s after setup without a first subscription (`MTR:116`, `:1914-1929`). |

**Verdict:** a controller notices a silent node after MaxInterval + round trip at the earliest — up
to an hour with Matter.framework's ceiling — and then waits a backoff of up to 1 h (matter.js,
Matter.framework) or 92 min (chip). A node that re-announces itself shortens that for
Matter.framework. That is the tree-backed reason for a "restart the hub or wait" step. Whether Google
Home, Alexa or SmartThings use these clients: not in the trees.

### 1.3 CASE sessions

- **Resumption.** Both store a record per peer (matter.js `SM:84-93`, one per peer `:208-209`; chip
  cache `3 × max fabrics`, `Cfg:1342`). Responder without a record, or with a failing MIC, falls back
  to a full Sigma2 (matter.js `CS:150-172`, `:218-227`; chip `CASE:1057-1075`). Records of a fabric go
  with the fabric (matter.js `SM:309-311`; chip on removal **and on update**, `Srv.h:650-654`,
  `:700-704`). matter.js logs a rejected resumption id and MIC at info (`CS:137-145`) — see §5.
- **Sigma1 for an unknown fabric.** Responder answers `NoSharedTrustRoots` (matter.js `CS:90-91`; chip
  "CASE failed to match destination ID with local fabrics", `CASE:1086-1093`). Initiator: matter.js
  deletes its resumption record and retries at once, once — "Authorization rejected by peer on session
  resumption" (`PC:750-754`, `:797-801`) — otherwise treats it as a peer error, retry in 5 min
  (`PC:755-757`, `PTP:197`); chip maps it to `CHIP_ERROR_NO_SHARED_TRUSTED_ROOT` (`CASE:2352-2354`)
  and does **not** retry inside the session setup, which retries only TIMEOUT and BUSY (`OSS:466`).
- **Initiator pacing.** matter.js: 90 s default connect timeout, 45 s before the next address, 15 s
  after a network error, 5 min after a peer error, 2 min after anything else, Busy as told
  (`PTP:189-211`, `PC:742-765`); a kernel network error marks the service unreachable so discovery
  restarts (`PC:767-771`), as does the first retransmission (`PC:913-919`). chip: next resolved
  address first (`OSS:476-486`), then `1 s << min(n−1, 5)` (`OSS:789-794`;
  `include/platform/CHIPDeviceConfig.h:1681`, `:1691`).
- **Eviction.** matter.js: more than 5 established sessions per peer → least recently used is
  **force-closed without CloseSession** — "Closing least recently used session" (`SM:204-206`,
  `:779-808`). chip: a full table (`fabrics × 3 + 2`, `Cfg:821`) evicts by policy
  (`transport/SecureSessionTable.cpp:91-101`, `:170`).
- **Peer-initiated close.** matter.js sends CloseSession on a graceful close unless the peer is
  marked lost (`NS:485-496`, `EM:767`, `:790-798`) and honours a received one (`securechannel/
  SecureChannelProtocol.ts:69-82`, `NS:406-410`). chip honours it ("Received CloseSession status
  message", `protocols/secure_channel/UnsolicitedStatusHandler.cpp:52-56`) and, outside tests, never
  sends it (the constant has no other use under `src/`).
- **Message for an unknown session.** Dropped without an answer by both (matter.js `EM:333-341`,
  debug; chip "Data received on an unknown session", `transport/SessionManager.cpp:952`). **The side
  that still holds the session learns of the loss only through its own MRP timeout.**
- **Intervals.** matter.js default idle 500 ms, active 300 ms, threshold 4 s
  (`protocol/src/session/SessionIntervals.ts:45-49`); chip 500 ms / 300 ms with a 2000 ms pair under a
  build condition not read (`messaging/ReliableMessageProtocolConfig.h:55-57`, `:81-83`). The peer's
  values come from DNS-SD `SII`/`SAI`/`SAT` or the session parameters.

### 1.4 MRP give-up

5 transmissions in both (`protocol/src/protocol/MRP.ts:33`; chip 4 retransmissions,
`ReliableMessageProtocolConfig.h:160`); same backoff constants (`MRP.ts:36-45`, `RMM:272-280`). After
the last one: matter.js reports **peer loss for every session of that peer registered before the
exchange began** (`ME:655-667`, `:882-890`, `EM:630-653`, `SM:812-837`) — sessions are force-closed,
subscriptions with them; exception: the subscription sender, which keeps the session (`SS:596-603`).
chip logs "Msg Retransmission to … failure (max retries:4)" and marks the CASE session **defunct**
(`RMM:186-211`; response timeout `messaging/ExchangeContext.cpp:490-495`) — defunct is not evicted;
the next use re-establishes. matter.js notes one full cycle as 33–45 s (`SS:283-285`).

### 1.5 Operational DNS-SD

- **Record.** Instance `<compressed fabric id>-<node id>._matter._tcp`, fabric subtype `_I<id>`
  (`protocol/src/mdns/MdnsConsts.ts:34-37`); host name derived from a MAC in both
  (`MSrv:80`, `:608`; `Adv:509-510`). Default TTL 120 s (matter.js
  `general/src/codec/DnsCodec.ts:20`; chip `lib/dnssd/wire/records/ResourceRecord.h:35`, TXT 4500 s
  `…/Txt.h:30`).
- **Announce.** matter.js: 1 s doubling to 90 s with jitter, for at most the commissioning maximum,
  and **stops at the first operational session** (`MAdv:213-232`, `advertisement/mdns/
  MdnsAdvertisement.ts:119-132`); queries are still answered. It announces again when the last
  session of a peer closes (`DA:131-147`, `MdnsAdvertisement.ts:134-136`), **once on every MRP
  retransmission on a fabric session** (`DA:164-172`, `MAdv:237-242`) and when a subscription
  terminates (`DA:174-179`). chip: at start and on every `StartServer()` (`Adv:385`, `:577`, `:790`).
- **Goodbye.** matter.js on withdrawal and for records that left (`MdnsAdvertisement.ts:111-117`,
  `MSrv:36-43`); chip TTL 0 for all on shutdown or removal (`Adv:392-410`, `:921-928`).
- **Address change.** matter.js observes interface changes, republishes at once and one second later,
  with goodbyes for lost addresses (`MSrv:40-43`, `:298-300`). chip minimal mDNS: "we don't handle
  updates to our set of interfaces right now", it relies on a restart of the server (`Adv:366-370`;
  `app/server/Dnssd.cpp:55-66`).
- **Subscriber side.** matter.js keeps discovered addresses with TTL grace and honours goodbyes
  (`general/src/net/dns-sd/DnssdNames.ts:132`, `:195-210`); it solicits actively only while
  connecting and unreachable (`general/src/net/dns-sd/IpServiceStatus.ts:52-66`, `:153-174`). chip
  resolves per attempt: 200 ms minimum, 45 s maximum (`Cfg:1495`, `:1505`), best address by score —
  link-local 7 > global with shared prefix 6 > ULA with shared prefix 5 > global 4 > ULA 3 > IPv4 2
  (`lib/dnssd/IPAddressSorter.h:32-43`).

### 1.6 Address changes on a live session

matter.js: an mDNS change schedules a check after 10 s (`PTP:206`, `protocol/src/peer/Peer.ts:126-139`);
only if the session's address left the discovered set and the cooldown (10 min … 24 h, Fibonacci)
has passed, it probes the current address with an empty read (2 retransmissions), then each alternate,
**migrates the session in place** on the first answer, and closes the session if all fail
(`PAM:26-41`, `:176-265`, `PTP:207-210`). The peer's stored operational address follows the address
of its session's channel (`Peer.ts:141-165`). chip: a resolve result updates the address of every CASE session of the
node (`transport/SessionManager.cpp:652-663`, `OSS:200-235`).

### 1.7 ICD

- **Device.** Check-in is an unsecured Secure Channel message (opcode 0x50) to each registered
  client **not covered by an active subscription**, on each idle→active transition (matter.js
  `protocol/src/icd/IcdCheckInSender.ts:38-68`, `IcdManagementServer.ts:396-404`; chip
  `app/icd/server/ICDManager.cpp:157-236`; the subscription test has three build variants, `:331-334`,
  `:356-358`, `:381-384`).
- **Controller, matter.js.** A LIT peer is "awake" for its active threshold after any message, and
  "available" until its next check-in is overdue; then `checkInMissed` (`protocol/src/icd/
  IcdPeerWakefulness.ts:21-34`, `:86`, `:234-242`) latches likely-offline (`NC:103-106`). A LIT peer is
  never probed; when its address leaves mDNS a discovered one is adopted on trust (`PAM:143-173`). A
  failed subscribe **parks until the next wake**, no timed retry (`Sust:246-256`).
- **Controller, chip.** Liveness timeout on a LIT peer with a registered check-in token →
  `InactiveICDSubscription`, **no resubscribe timer** (`RC:1068-1077`, `:214-219`, `:1316-1320`); a
  check-in resumes it (`app/icd/client/CheckInHandler.cpp:102-143`, `RC:486-512`). A check-in while
  the client believes the subscription alive means the device lost it → forced resubscribe
  (`RC:502-511`). LIT omits `SII`, so CASE timing is taken from the active values (`OSS:300-309`).
- **SIT.** No special handling found in either: only slower MRP through `SII`.

**Verdict on a silent node (item 1, summary):** matter.js — liveness timeout → probe → new CASE with
the delays of §1.3, forever, state Reconnecting or WaitingForDeviceDiscovery; chip — defunct →
resubscribe on the Fibonacci schedule, forever; LIT in both — wait for the check-in. Neither gives
up, and neither records *why* in one place.

---

## 2. Fabric lifecycle

### 2.1 What the node observes

| Event | matter.js | chip | Record for §I.1 |
| --- | --- | --- | --- |
| AddNOC | "addNoc success, adminVendorId …, caseAdminSubject …" (`OCS:308-310`). | "successfully created fabric index 0x%x via AddNOC" (`OCC:601`). | time, new index, admin vendor, root vendor, the session it came over (PASE, or CASE of fabric A = added by an existing administrator). |
| UpdateNOC | fabric replaced; **all sessions of the fabric closed**, the invoking one after its response; subscriptions flushed first (`OCS:363-379`, `Fab:441-448`). | "UpdateNOC successful", `AbortAllOtherCommunicationOnFabric`, operational advertising restarted (`OCC:659-689`). | time, index, node id before/after, sessions closed. |
| RemoveFabric | `fabric.leave`: Leave event emitted, subscriptions flushed, sessions closed gracefully, then deleted and force-closed (`OCS:410-433`, `Fab:456-496`); operational advertisement cancelled (`DA:109-112`); resumption records deleted (`SM:309-311`). | "Received a RemoveFabric Command for FabricIndex 0x%x" (`OCC:852-853`); Leave event with urgent delivery (`OCC:1358-1373`); "Fabric index 0x%x was removed", advertising restarted (`OCC:1377-1388`); ACL, groups, CASE and subscription resumption state deleted (`Srv.h:650-687`); sessions: own fabric → abort all other communication, other fabric → expire all its sessions (`OCC:887-896`). | time, **accessing fabric (index, vendor, subject node id)**, removed index and vendor, table before/after, last fabric or not. |
| Fail-safe expiry after AddNOC | fabric deleted without a Leave event, PASE closed, sessions force-closed (`FC:275-298`; `Fab:468-472` "Does not emit the leave event"). | "Proceeding to FailSafeCleanup on fail-safe expiry!", sessions expired, pending data reverted, fabric removed (`OCC:1142-1180`). | as node note §1.4; mark the fabric as never committed. |
| Last fabric gone | `decommissioned` (`node/src/behavior/system/commissioning/CommissioningServer.ts:162-163`); with no fabric, no fail-safe and no session left the node erases itself (`:186-201`). | opener index cleared (`app/server/CommissioningWindowManager.cpp:468-475`); more not read. | whether the node reopened a window. |

**Verdict — "removed by ecosystem X":** the node can state it **exactly**, and neither reference
records it: chip logs only the removed index, matter.js nothing at notice level. The command's
accessing fabric is the remover (chip reads it at `OCC:887`, only to choose which sessions to close). Two cases, both unambiguous:
accessing = removed → the ecosystem removed itself (what an app does when the user deletes the
device there; the app-side trigger is not in the trees); accessing ≠ removed → administrator A
removed B. A fabric that vanishes **without** a RemoveFabric record is a fail-safe rollback (pairing
never completed), a host call, or a factory reset — each has its own recorder point, so the report
can name it. Ecosystem names come from `diagreport.EcosystemOf` (`diagreport/report.go:650-670`) and
stay empty for a vendor id it does not hold.

### 2.2 What the controller observes when its fabric was removed on the node

1. **Leave event**, if subscribed and the report still gets out: matter.js controller — "Peer … has
   left the fabric", node deleted (`Peers.ts:772`, `:842-890`); ignored without an active
   subscription (`Peers.ts:869-880`). The event carries only the fabric index
   (`node/src/behaviors/basic-information/BasicInformationServer.ts:186-187`): **not who removed it**.
   chip's own comment: if not delivered at once it is likely never delivered (`OCC:1366-1372`).
2. **Session end:** from a matter.js node a CloseSession (`Fab:459-463`, `NS:490-496`); from a chip
   node nothing — the next message is dropped as unknown session (§1.3) and the controller sees an
   MRP timeout.
3. **Next CASE: `NoSharedTrustRoots`** (§1.3). The node answers and does not hold our fabric.
4. **DNS-SD:** our instance name is withdrawn (matter.js goodbye; chip restart of advertising).

**Verdict:** `NoSharedTrustRoots` after a retry without resumption is unambiguous for "this node is
reachable and no longer on our fabric". It does **not** say why: RemoveFabric by another
administrator, removal at the device, factory reset, or lost storage are the same on the wire. With a
preceding Leave event the node left through RemoveFabric; a fail-safe rollback emits none
(`Fab:468-472`), and factory-reset behaviour was not read. Who removed us is never visible to the
controller. matter.js has no diagnosis here — it logs "Peer error (retry in 5m)" and keeps trying
(`PC:803-805`).

---

## 3. Diagnosis catalogue

"Signal" is what makes the code unambiguous; "ambiguous with" is stated, not guessed around.
R = both references show the signal; O = our own correlation, the references do not make it.

### 3.1 Node role ("No response" in an ecosystem)

| Code | Signal | Ambiguous with | Steps |
| --- | --- | --- | --- |
| `fabric-removed` (R) | RemoveFabric record for the fabric; accessing fabric names the remover (§2.1). | — | pair again with that ecosystem; say which ecosystem removed it. |
| `fabric-rolled-back` (R) | fabric added and rolled back by the fail-safe. | — | pairing did not finish: see the pairing report. |
| `fabric-noc-updated` (R) | UpdateNOC: sessions closed on purpose. | — | none; the controller reconnects. |
| `sigma1-unknown-fabric` (R) | we answered a Sigma1 with NoSharedTrustRoots: a controller holds a fabric we do not. | which controller — a Sigma1 for an unknown fabric identifies nobody. | if a fabric was lost by a storage reset: pair again. |
| `case-rejected-by-us` (R) | we answered a Sigma with InvalidParam; our own error names the reason (chain, signature, resumption). | — | by reason; a `notBefore` in the future is a clock finding, not a rejection (§7.3). |
| `controller-silent` (O) | fabric present; last subscription ended report-unacknowledged; since then **no Sigma1** for this fabric. Absence of DNS-SD queries is recorded as a finding, not as part of the signal (§7.6). | controller off; controller not trying (backoff, §1.2); multicast from it not reaching us. Not separable from the node. | restart the hub/controller; check both are on one network. |
| `controller-resolving-not-connecting` (O) | as above, and repeated queries for **our instance name** (not a `_matter._tcp` browse) arrive and are answered while no Sigma1 follows; verdict "likely" (§7.6). | unicast blocked (firewall, port); an advertised address the controller cannot route to; the controller's own backoff. | check advertised addresses, firewall on the UDP port, IPv6 route. |
| `mdns-announce-missing` (O, internal) | interface addresses changed and no announcement followed (matter.js announces twice, `MSrv:40-43`). | — | restart; report as a defect. |
| `mdns-self-unresolvable` (O, probe) | our own record is not answered to our own query over multicast. | which layer blocks it: container network, firewall, IGMP/MLD snooping. | host networking for the container; allow UDP 5353 and multicast. |
| `host-no-ipv6` (exists) | no IPv6 address on any usable interface. | — | enable IPv6. |
| `ipv6-link-local-only` (O) | only link-local IPv6. | whether a given hub needs a routable address: not in the trees. | finding, not a diagnosis. |
| `session-evicted` (R) | our eviction record (per-peer limit, `SM:801-808`). | — | none once; repeated = the controller opens sessions in a loop → `controller-session-churn` (own code). |
| `node-restarted` (R) | our start is newer than the last report to that fabric; no session since. | the controller's backoff length (§1.2), invisible to us. | wait or restart the hub; we announce (helps Matter.framework, `MTR:1195-1203`). |
| `subscription-refused-by-peer` (R) | peer answered a report with InvalidSubscription. | — | none; the controller subscribes again. |

Not a code, but a line every node report needs: per fabric the negotiated MaxInterval and the last
acknowledged report — with a 60-minute interval, "nothing observed yet" is the honest verdict for up
to an hour.

### 3.2 Controller role (node unreachable, reconnect hangs)

| Code | Signal | Ambiguous with | Steps |
| --- | --- | --- | --- |
| `peer-left-fabric` (R) | Leave event for our fabric index on a live subscription. | who removed us (never visible). | pair again. |
| `peer-not-on-fabric` (R) | NoSharedTrustRoots on a Sigma1 sent without resumption. | removed by another administrator / at the device / factory reset / lost storage. | reset the device and pair again; say that the cause is not visible. |
| `peer-closed-session` (R) | CloseSession received. | why (restart, removal, eviction) — look at what follows. | none; reconnect follows. |
| `peer-not-advertising` (R) | no operational record after active solicitation, last address silent. | powered off; other network/VLAN; mDNS filtered. Narrowed, not solved, by: other nodes on the link are discovered and our own multicast probe passes → the device. | power, network, mDNS reflector between VLANs. |
| `ipv6-route-missing` (R) | the kernel refuses the send (ENETUNREACH/EHOSTUNREACH; matter.js `PC:767-771`), or the host has no route for the advertised prefix. | — | border router / router advertisements; accept RA routes on the host. |
| `peer-no-response` (R) | fresh record (within TTL), Sigma1 sent on every address, no answer, no kernel error. | firewall; node hung; record cached after the node left without goodbye (TTL 120 s … 75 min, §1.5); routing that drops silently (Thread mesh: no own radio). | power-cycle the device; check the border router. |
| `peer-address-changed` (R, info) | session address left mDNS, probe failed, alternate answered, session migrated (`PAM:219-251`). | — | none. |
| `peer-restarted` (R) | StartUp (or ShutDown) event on a live subscription, or a StartUp event newer than our last report in the priming data after reconnect (§7.2). | — | none; say that the device restarted, and how often. |
| `session-lost` (R) | liveness timeout, then a new CASE and subscription succeed, no StartUp event. | node evicted or dropped our session (silent, §1.3); packet loss; a restart whose event we did not get. | none if rare; repeated → network quality. |
| `case-rejected-by-peer` (R) | InvalidParam status on our Sigma1/Sigma3. | bad signature or chain; **certificate validity against the peer's clock** (chip only, §7.3); malformed message. The peer never says which. | check our host clock; if it is right, the device's clock or our NOC's validity. |
| `icd-asleep` (R) | LIT peer, subscription inactive, next check-in not yet due. | — | wake the device; state when the check-in is due. |
| `icd-checkin-missed` (R) | check-in overdue (`IcdPeerWakefulness.ts:234-242`). | off; out of range; our registration lost on the device. | wake/replace battery; re-register. |
| `icd-not-registered` (R) | LIT peer and we hold no check-in registration: no wake signal will come. | — | register as check-in client. |
| `peer-busy` (R) | Busy status with a delay, repeatedly. | — | wait; the report shows the next attempt. |
| `retry-pending` (R, state) | no attempt in flight; next one scheduled (5 min peer error, up to 1 h subscribe backoff). | — | offer "connect now" (matter.js `Peer.kick`, `protocol/src/peer/Peer.ts:491`). |
| `host-no-ipv6`, `mdns-self-unresolvable` | as node role. | | |

**Cannot be told apart, and the report says so:** (a) from the node, a controller that is off vs.
one that is waiting out a backoff vs. one that cannot reach us without even resolving us; (b) from
the controller, a node that dropped our session vs. one that restarted; (c) the reason behind
`not-on-fabric`; (d) anything an ecosystem decides in its cloud or app; (e) Thread-mesh faults behind
a border router.

---

## 4. Active probes (§I.4)

| Probe | Reference | Verdict |
| --- | --- | --- |
| Session liveness: empty read on the existing session, 2 retransmissions | matter.js `CI:378-400`, `PAM:26-27`; run on a suspect session (`Sust:186-195`, `CI:1178-1182`) and on an address change (`PAM:183-217`). chip has none — it marks defunct and re-establishes. | mirror matter.js. |
| Alternate-address probe with in-place migration | matter.js `PAM:219-251`. | mirror. |
| Operational resolve with scoring, 200 ms … 45 s | chip `Cfg:1495`, `:1505`, `IPAddressSorter.h:32-43`; matter.js active solicitation while unreachable (`IpServiceStatus.ts:153-174`). | both perform it; ours records the query, the answers and their age. |
| Re-announce when a controller goes silent | matter.js `DA:164-179`; Matter.framework reacts to it (`MTR:1195-1203`). | implied remedy, not a probe; record each announce with its trigger. |
| Check-in on a report timeout | chip `RH:407-430` (build flag). | ICD only. |
| Connectivity monitor on the controller | Matter.framework has one, compiled out (`MTR:119`, `:2951`). | none active in the trees. |
| Multicast loopback; own DNS-SD record resolvable by query | neither (§7.4, §7.5); matter.js does report per interface whether a send left the host (`MSock:122-137`). | **ours alone**; mirror the send-reach signal. |
| IPv6 addresses and routes per interface | chip scores a shared prefix (`IPAddressSorter.h:41-42`); neither reads the routing table. | route check **ours alone**. |
| Port binding, clock plausibility, DCL reachability | not found in the files read. | **ours alone**; `startup` kind rather than `reachability`. |
| Inbound DNS-SD queries and Sigma1 correlated per fabric (§3.1 `controller-*`) | neither. | **ours alone**; the node role's only way to split "not looking" from "cannot connect". |

Never probe a LIT ICD (`PAM:143-146`): an unanswered probe would cost it a good session.

---

## 5. Secrets and identifiers of this kind — Public variant

Never in any variant: the resumption shared secret (`SM:86`), session keys, the IPK, the ICD
check-in key (`IcdCheckInSender.ts:25`), NOC private key.

| Field | Why sensitive | Public variant |
| --- | --- | --- |
| Resumption id, resume MIC | 16 random bytes that link two sessions of one pair; matter.js logs both at info (`CS:137-145`) — do not copy that. | drop; keep "resumption offered / accepted / rejected". |
| Sigma1 destination id | chip logs it on mismatch (`CASE:1086-1087`); derived from root key, fabric and node id under the IPK. | drop; keep "matched fabric n / none". |
| ICD counter, monitored subject, check-in node id | counter is not secret; the ids identify the client. | counter as is; ids hashed. |
| Node ids, fabric id, compressed fabric id, CATs | stable identifiers of the home; the compressed fabric id and node id **are** the DNS-SD instance name (`MdnsConsts.ts:36-37`) and the `_I` subtype. | salted hash per report (`Report.Salt`, `diagreport/report.go:122-129`); hash the instance name as a whole and the subtype likewise, so equality inside one report survives. |
| Root public key, NOC/ICAC/RCAC | identify the ecosystem's fabric for good. | drop; keep vendor ids and `Ecosystem`. |
| Fabric label, NodeLabel | user text. | drop or hash. |
| IP addresses | global prefix = location; EUI-64 link-local = MAC. | class only (`AddressClass`, `report.go:226-245`) plus a salted token, port kept. |
| Host names | derived from a MAC in both stacks (`MSrv:608`, `Adv:509`). | salted hash. |
| MAC, interface names | hardware identity. | as §D.3. |
| Subscription ids, session ids, message counters, exchange ids | random or ephemeral. | keep. |
| Intervals, TXT `SII`/`SAI`/`SAT`/`T`/`ICD`, status codes, vendor ids, fabric index | not identifying. | keep. |
| Subject node id of the remover (§2.1) | identifies a controller. | hashed; its fabric's vendor and ecosystem kept — that is the diagnosis. |
| Attribute paths in subscriptions | not identifying; values are. | paths kept, values never recorded. |

---

## 6. Verdicts in one place

1. **Signals:** established for both stacks (§1). Load-bearing asymmetries: matter.js sends
   CloseSession and announces on trouble, chip does neither; matter.js keeps the session when a
   subscription fails, chip marks it defunct; an unknown-session message is dropped silently by both.
2. **Fabric lifecycle:** the node can name the remover exactly from the accessing fabric — neither
   reference records it (§2.1). The controller can prove "not on fabric", never the cause or the
   remover (§2.2).
3. **Catalogue:** 16 node codes, 17 controller codes, three findings (final names §7.7; §3 holds
   the signals, §7.6 and §7.7 add `handshake-not-completing` and `mdns-send-failed`); five ambiguities
   stated. The two `controller-*` node codes rest on our own correlation; §7.6 says what backs it.
4. **Probes:** liveness and alternate-address probes are matter.js's; resolve is both; multicast
   loopback, self-resolve, routes, port, clock, DCL and the per-fabric inbound correlation are ours
   alone (§4).
5. **Secrets:** §5; the instance name is an identifier and must be hashed as a whole.
6. **Ecosystems:** only Matter.framework is in the trees (ceiling 10…60 min, backoff to 1 h,
   resubscribe on an operational advertisement). Everything else: not in the trees.

The gaps named in the first version of this note are closed in §7.

---

## 7. Gap reads (second pass, same pins)

Additional short names: `RS.h` = `app/reporting/ReportScheduler.h`, `Eng` = `app/reporting/Engine.cpp`,
`Cert` = `credentials/CHIPCert.cpp`, `Avahi` = `platform/Linux/DnssdImpl.cpp`, `MSock` =
`general/src/net/dns-sd/MdnsSocket.ts`, `IR` = `protocol/src/mdns/InterfaceResponder.ts`.

### 7.1 chip report scheduler and ReadHandler teardown on session release

- A handler is reportable when `now ≥ min` and it is dirty, **or `now ≥ max`**, or it may sync with
  another handler that reports (`RS.h:120-125`); both stamps are set from the handler's intervals at
  each report: `max = now + MaxInterval` (`RS.h:141-147`). So chip's keep-alive goes out **at**
  MaxInterval, not before — the subscriber's liveness margin is only the round-trip allowance of
  `RC:998-1034`. matter.js sends at half (§1.1).
- The handler keeps a plain `SessionHolder` (`app/ReadHandler.h:660`), no session delegate: a
  released session is **not** a teardown event. The next report needs a new exchange from the stored
  session and fails without one (`RH:297-307`); the engine logs "Error sending out report data" and
  closes the handler (`Eng:853-869`).
- **Consequence for the record:** on a chip-like publisher a subscription whose session went away
  dies silently up to MaxInterval later. Ours should end it at the session close with that reason, as
  matter.js does (`NS:485-498`); the end reason `session-closed` of §1.1 stands.

### 7.2 StartUp / ShutDown events on the controller

- matter.js: a **StartUp** event on a live subscription closes every session with the peer that
  registered before the one the event came over — "to detect node reboots in real-time" — keeping
  subscriptions (`Peers.ts:774`, `:917-947`; `SM:722-735`, `keepSubscriptions: true`). A **ShutDown**
  event closes all of them (`Peers.ts:894-915`). Both are ignored without an active subscription,
  because priming data may carry stale events (`Peers.ts:899-908`, `:929-938`).
- chip: no handling of either event in `ReadClient.cpp`, `InteractionModelEngine.cpp`,
  `OperationalSessionSetup.cpp`, `controller/CHIPDeviceController.cpp` or `MTRDevice_Concrete.mm`
  (grep at the pin). A chip controller learns of a restart only through §1.2.
- **Verdict:** `peer-restarted` is a real, reference-backed code (matter.js) and splits
  `session-lost`. The stale-event guard is part of the behaviour to mirror; for the report, an event
  from the priming data is still evidence when its timestamp is newer than our last report — that use
  is ours, not matter.js's.

### 7.3 Certificate validity in CASE — what each side sees

- **matter.js does not enforce the validity period.** A `notBefore` in the future only warns
  ("Certificate notBefore date is in the future"), the throw is commented out, `notAfter` is not
  checked (`protocol/src/certificate/kinds/OperationalBase.ts:99-105`). Chain and signature are
  verified (`Fab:359-369`; responder `CS:290`, initiator `CC:314`); a failure there makes the
  responder send `InvalidParam` (`CS:93-96`) and the initiator send `InvalidParam` (`CC:84-95`).
- **chip enforces it when it has a clock.** Effective time is the wall clock, else Last Known Good
  Time (`CASE:2284-2313`). Default policy: not-yet-valid → `CHIP_ERROR_CERT_NOT_VALID_YET`, expired →
  `CHIP_ERROR_CERT_EXPIRED`; expired at Last Known Good Time and time unknown are **accepted**
  (`Cert:1463-1484`); an application may install a policy that ignores validity
  (`credentials/CertificateValidityPolicy.h:63-95`).
- **On the wire both report every such failure as `InvalidParam`** (chip responder on Sigma3
  `CASE:2155-2160`, background path `:1899-1903`, further sends `:941`, `:1404`, `:1466`, `:2024`).
  The peer cannot tell an expired certificate from a bad signature.
- **Verdict:** the rejecting side knows the reason and records it (`case-rejected-by-us`); the
  rejected side sees `case-rejected-by-peer` and can only be pointed at the clocks. A wrong host clock
  on our side never makes matter.js — and so, mirrored, us — reject; it can make a chip peer reject
  **our** NOC only if our CA issued it with a `notBefore` in that peer's future. The clock probe of
  §I.4 is therefore worth a finding of its own (`clock-implausible`), not a diagnosis.

### 7.4 matter.js `MdnsSocket.ts`

- One socket for all owners; a relevance filter drops packets that name nothing an owner declared
  before the full decode (`MSock:100-119`).
- A send reports its reach per interface — `all`, `some` (with the first failure) or `none` (the
  interface has no address family the server uses) — and rejects when nothing left
  (`MSock:122-137`, `:372-441`). **This is the reference's signal for "our announcement did not leave
  the host"**, and it is per interface.
- Counters per interval: received, skipped, undecodable, queries, responses, sent messages, packets,
  bytes (`MSock:446-488`). Counts only: no source addresses, no names.
- No loopback test and no self-query: confirmed for this file. `mdns-self-unresolvable` stays ours
  alone; `mdns-send-failed` (below) is reference-backed.

### 7.5 chip on Linux: minimal mDNS and Avahi

- **Linux uses minimal mDNS by default**; the platform back end (Avahi) only with OpenThread inet
  endpoints (`platform/device.gni:105-121`).
- Minimal mDNS as a node sees every query and logs its source — "Received an mDNS query from %s"
  (`Adv:326-331`); it does not keep it. As a controller it puts queries on the wire per resolve,
  retried from 1 s doubling to 16 s (`lib/dnssd/ActiveResolveAttempts.h:45`, `:314`); every CASE
  attempt starts with such a lookup (`OSS:635-638`).
- Avahi: the daemon publishes and answers (`Avahi:512`, `:554-581`), so the process **never sees a
  query**; resolution goes through the daemon and its cache (`Avahi:931`). What the process observes
  instead: client failure, name collision or re-registration → forced restart of advertising
  (`Avahi:385-394`; `lib/dnssd/Discovery_ImplPlatform.cpp:472-481`), entry-group collision or failure
  (`Avahi:413-420`).
- **Verdict:** our own responder sees what minimal mDNS sees, so inbound-query evidence is available
  to us. A host that puts a system responder in front of the module (not our architecture today)
  would lose it; the report must then say "queries not observable" rather than "no queries".

### 7.6 `controller-silent` and `controller-resolving-not-connecting` against the references

**Backing.**
- A matter.js controller that gets no answer to Sigma1 marks the service unreachable at the first
  retransmission and starts active solicitation of the operational name (`PC:913-919`,
  `IpServiceStatus.ts:150-174`). So "instance queries without a completed handshake" is exactly the
  on-wire picture of a matter.js controller that resolves us and cannot connect.
- A chip controller on minimal mDNS queries the instance at every attempt (§7.5), with attempts
  spaced `1 s << min(n−1, 5)` (§1.3).
- Both name the instance `<compressed fabric id>-<node id>`, so such a query identifies the fabric
  (`MdnsConsts.ts:36-37`; `OSS:632-636`).
- The responder has the query's source address (`IR:334`; `Adv:331`).

**Contradicting, or limiting.**
- A controller with a remembered address sends Sigma1 **without any query**: matter.js tries its
  fallback address while nothing is discovered (`PC:65-73`); a platform resolver answers from cache (§7.5). **No query
  proves nothing.** Hence `controller-silent` is defined on the absence of Sigma1 alone.
- Not every query names us: Matter.framework's trigger is a browse result (`MTR:1195-1203`;
  `MTROperationalBrowser` not read), and a `_matter._tcp` or `_I<fabric>` browse does not show that
  the controller wants *this* node.
- A fabric is not a controller: several hubs of one ecosystem share a fabric, and reflectors or
  border routers re-originate queries. The correlation is per fabric, and the query's source address
  is evidence of a host, not of the controller that fails.
- Sigma1 that arrives but never completes is a third state the first version missed: we see the
  Sigma1, answer Sigma2, and no Sigma3 comes — our answers do not get back.

**Verdict.** Keep both codes with these definitions: `controller-silent` = fabric present, last
subscription ended unacknowledged, no Sigma1 since (certain as a statement about us, not about the
controller); `controller-resolving-not-connecting` = repeated instance-name queries answered, no
Sigma1 — "likely: unicast to our advertised address fails", never "certain". Add
`handshake-not-completing` = Sigma1 received and answered, no Sigma3, repeatedly — "our unicast
answers do not reach the controller" (asymmetric path, wrong source address, firewall on the way
back); that one rests on our own exchange state and is certain.

### 7.7 Final code names

Checked against `diagreport/code.go:13-39` at 8e97eb76 (PR-B's node-pairing codes are not in that file
yet — re-check when it lands). None of the names below exists there. `host-no-ipv6` exists as a
pairing code: either it becomes a shared code like `cancelled` and `internal`
(`code.go:10-11`), or reachability needs its own name; sharing is the better shape, since the
finding is the same and a user interface translates by code.

Node role (16): `fabric-removed`, `fabric-rolled-back`, `fabric-noc-updated`,
`sigma1-unknown-fabric`, `case-rejected-by-us`, `controller-silent`,
`controller-resolving-not-connecting`, `handshake-not-completing`, `controller-session-churn`,
`session-evicted`, `node-restarted`, `subscription-refused-by-peer`, `mdns-announce-missing`,
`mdns-send-failed` (new: an announcement reached no interface, §7.4), `mdns-self-unresolvable`,
plus shared `host-no-ipv6`.

Controller role (17): `peer-left-fabric`, `peer-not-on-fabric`, `peer-closed-session`,
`peer-not-advertising`, `peer-no-response`, `peer-address-changed`, `peer-restarted`,
`session-lost`, `case-rejected-by-peer`, `peer-busy`, `ipv6-route-missing`, `icd-asleep`,
`icd-checkin-missed`, `icd-not-registered`, `retry-pending`, plus shared `host-no-ipv6` and
`mdns-self-unresolvable`.

Findings, not diagnoses (probe results beside the diagnosis, `report.go:102-106`):
`ipv6-link-local-only`, `clock-implausible`, `mdns-queries-not-observable`.

`peer-not-advertising` and `peer-no-response` are deliberately not the pairing codes
`operational-not-discovered` and `operational-no-response`: those describe a step of a commissioning
attempt, these a commissioned peer, and their steps differ.

### 7.8 Still not read

chip's `MTROperationalBrowser`, `SubscriptionResumptionSessionEstablisher.cpp`,
`DefaultSessionResumptionStorage`, non-Linux platform back ends, Thread; matter.js
`DnssdSolicitor.ts`, `IpServiceResolution.ts`, `IcdPeerSchedule.ts`, `IcdCheckInBackOff.ts`,
`FabricIcd.ts`. No code of §7.7 depends on them; the ICD codes use only the two signals of §1.7.
