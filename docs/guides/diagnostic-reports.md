# Diagnostic reports

A failed pairing used to leave one line in the diagnostic trace and the
name of the step that failed. A **diagnostic report** keeps the whole
attempt: what was asked, what the host looked like, every step with its
duration and typed error data, every message at header level, the log at
debug level, and a diagnosis — a stable code, who acts on it, and what to
try. Package [`diagreport`](../../diagreport/doc.go) holds the format,
the classifier and the renderings; the controller records the reports of
its pairings, and a node those of being commissioned.

## What the controller records

Every `Controller.Pair` that gets as far as its first step leaves one report of kind `pairing`. An entry that
refuses its arguments before any step (a malformed code,
`ErrConfiguration`) leaves none.

| Section | Content |
| --- | --- |
| Head | id, kind, role (`controller`), start, end, outcome, module version, Go version, OS/arch |
| `pairing.input` | the entry (`pair` by code, `pair-passcode` by identifier and passcode, `pair-discovered`), the code's kind, discriminator, VID/PID and discovery capabilities or the identifier's kind and value (the public variant hashes an instance id and drops the discriminator), the transport, the network (Wi-Fi SSID, Thread channel and active timestamp), the bounds — never the passcode or the code itself |
| `environment` | the interfaces with their address classes, whether one carries IPv6 with multicast, the DNS-SD stack, BLE, the clock, the host name |
| `pairing.discovery` | every candidate tried (transport, instance, host, addresses, CM, TXT), its result and error, the winner |
| `steps` | the commissioning steps under matter.js's names plus Discovery 2.1, PASE 2.2 and Subscribe 21.1: start, duration, result, typed error (error classes, Secure Channel status, IM and cluster status, GeneralCommissioning code, terms version, attestation check) and the step's data (NetworkingStatus and error value, scan result and its comparison with the Thread dataset by Extended PAN ID and channel, NOC status, fabric counts, attestation verdict with DAC/PAI, the reconnect probe as a sentence and as data) |
| `messages` | the attempt's messages: time, direction, session kind, exchange, protocol and opcode, counters, acknowledgement, retransmission, size; the payload never, only the status of a StatusReport or StatusResponse |
| `log` | every log record of the attempt at debug level, whatever the host's level |
| `fabrics` | the controller's fabric with its vendor ids and ecosystem; what an ecosystem decides internally is not visible and the report says so |
| `sections` | what the host added (below) |
| `diagnosis` | the code, the responsibility, the guided steps, the evidence |

A report is capped at 2 MiB: the middle of the log, of the messages and of
a camera session's signals is dropped first, and `truncated` names the cut. The controller keeps the
newest 20 reports per kind in its store, so they survive a restart; a
successful attempt is kept compact, without messages and log.

```go
n, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{})
if id, ok := diagreport.ReportID(err); ok {
	r, _ := c.DiagnosticReport(id)
	fmt.Println(r.Diagnosis.Code, r.Diagnosis.Summary)
	issue := r.Markdown(diagreport.Public)
	attachment, _ := r.JSON(diagreport.Public)
	_, _ = issue, attachment
}
```

`Controller.DiagnosticReports(kind)` lists the kept reports' heads,
`OnDiagnosticReport` tells a host of each new one. A head
(`diagreport.Summary`) carries, besides the id, kind, role, times, outcome
and diagnosis, what a list needs to name the device without the full
report: `vendor_id`/`product_id` where the kind knows them, `subject` —
the node, fabric or endpoint the body names (reachability: `node_id`,
`node`, `fabric_index`; command: `endpoint`; ota: `node_id` of the other
side, `fabric_index`; camera: `node_id`, `endpoint`; none for pairing,
composition and startup) — and `trigger`, the body's reason for the cut
(none for pairing). Each value is the body's: the head of a public report
carries the public body's hashes. The error `Pair`
returns is a `*diagreport.Error` carrying the report's id; `errors.Is` and
`errors.As` see through it to the cause as before.

## What the node records

A node records the same kind, `pairing`, from the other side: role
`device`, the body `commissionee`. It cuts one report per **attempt** —
from a central's BLE connection or a PBKDFParamRequest to the end of the
fail-safe that followed — and one for a commissioning **window** that
closed with no attempt to blame: no controller came (timeout), or too many
attempts failed. A refused PASE request (window closed, another pairing,
the lockout) is listed in the window's attempts and makes no report of
its own.

| Section | Content |
| --- | --- |
| `commissionee.window` | basic or enhanced, opened and closed, **why it closed** (`timeout`, `commissioned`, `failed-attempts`, `revoked`, `replaced`, `host-closed`, `blocked`, `shutdown`), the timeout, the transports (IP, BLE), the administrator that opened it, the failed attempts it counted; an enhanced window's discriminator — never its verifier, salt or iterations |
| `commissionee.advertisement` | the commissionable record (instance, CM, discriminator, VID/PID) and whether the window was on BLE; the public variant drops the discriminator |
| `commissionee.attempts` | each PASE attempt: transport, peer, the last message each way, the result and its sub-signal (`peer-rejected-confirmation`, `confirmation-mismatch`, `peer-cancelled`, `timer`, `malformed`, `no-request`, a refusal's reason), the peer's StatusReport, and how a fail-safe it armed ended |
| `commissionee.fail_safe` | every arm and extension (on PASE or by ArmFailSafe, the seconds) and the end **with its cause**: `timer-expired`, `max-cumulative`, `disarmed` (ArmFailSafe 0), `revoked`, `session-closed` (the peer closed the PASE session), `shutdown`, `restart`, `fabric-removed`, `commissioned`; at an end that was not a timer's, both timers' rest |
| `commissionee.commands` | every command of GeneralCommissioning, OperationalCredentials, NetworkCommissioning and AdministratorCommissioning the node answered, with the answer (IM status, the ErrorCode, StatusCode or NetworkingStatus, error value, debug text); of a request only what is no secret: ArmFailSafe's expiry, AddNOC's AdminVendorID, NOC length and whether an ICAC came, AddOrUpdateWiFiNetwork's SSID and credential length |
| `commissionee.network` | each Wi-Fi connect result as the driver answered it — status, error value (wpa_supplicant's 802.11 reason), debug text, duration — recorded when the server received it, because the NetworkCommissioning attributes are cleared on a rollback |
| `commissionee.ble` | the BLE connection at header level: connect, handshake request (versions, MTU, window), session (link MTU, segment size), close with connectedhomeip's typed reason (`central-unsubscribed`, `remote-device-disconnected`, `app-closed-connection`, `receive-timed-out`, `incompatible-protocol-versions`, `fragment-ack-timed-out`, `protocol-error`, `gatt-indicate-failed`); never a characteristic's payload |
| `commissionee.window_ble` | BLE connection events that belong to no BLE attempt — a central that connected or dropped while an attempt ran over IP: evidence only, never the attempt's radio state |
| `commissionee.handover` | over BLE: when ConnectNetwork came, when the host had a usable IPv6 address, when BLE closed and why, when the first Sigma1 came |
| `commissionee.operational` | the first Sigma1, CASE on the new fabric (or the status the responder refused it with), the first subscription (waited for 30 s after CommissioningComplete, never a reason to fail); only after AddNOC, and CASE and the subscription only on the fabric AddNOC added — another fabric reconnecting meanwhile is not the attempt's. A restart in the 30 s wait keeps a succeeded report |
| `commissionee.admin_vendor_id`, `ecosystem` | AddNOC's AdminVendorID and its ecosystem — the one identification of the commissioner a device has; `unknown` before AddNOC |

The device-side classifier reads three axes: the furthest commissioning
command answered with success, how the fail-safe or the attempt ended,
and the radio state (IP, BLE not connected, BLE up, BLE closed with its
reason). Its codes:

| Code | When |
| --- | --- |
| `controller-never-connected` | the window timed out with no attempt; over BLE no central connected. The DNS-SD queries the responder saw are a hint only |
| `ble-transport-failed` | a central connected and the BTP session failed (handshake bound, link lost, protocol error), or BLE failed before the fail-safe timer ended an attempt |
| `pase-abandoned` | the controller stopped before the setup code was checked |
| `passcode-attempts` | the controller answered our Pake2 with InvalidParam instead of Pake3 (how a wrong setup code shows on the device), or a Pake3 did not verify |
| `window-closed-after-failures` | the window closed after the attempts limit; the attempts' reasons are listed |
| `controller-stopped-early` | the fail-safe ended before the attestation; also a disarm after AddNOC |
| `controller-stopped-after-attestation` | the attestation was the furthest step. A disarm after an extension (`disarmed-after-extension`) is the pattern chip's commissioner shows when, with an attestation delegate, it asks the user whether to accept a device it does not trust; a plain disarm is a deliberate stop, which chip's and matter.js's commissioners make when a step fails. Only after a disarm the report offers the step to allow uncertified devices in the ecosystem's app. The device cannot see the controller's reason |
| `controller-stopped-before-noc` | CSRRequest or AddTrustedRootCertificate was the furthest step |
| `noc-rejected` | the node refused AddNOC; the status is carried |
| `network-provisioning-abandoned` | a network was added and no ConnectNetwork followed |
| `network-auth-failed`, `network-not-found`, `network-unsupported`, `network-ip-failed`, `network-connect-failed` | the join failed: from a typed NetworkingStatus, else from the driver's 802.11 reason (an authentication reason, among them the four-way-handshake timeout of a wrong WPA2 passphrase, is `network-auth-failed`); joined but no usable IPv6 address is `network-ip-failed` |
| `controller-never-operational` | AddNOC (and, on Wi-Fi, the join) succeeded and no Sigma1 came |
| `commissioning-complete-missing` | CASE on the new fabric was established and no CommissioningComplete came, or it was refused (its code is carried) |
| `cancelled` | the node's side ended it: a revoke, a shutdown, a restart while fail-safed, the host closing the window |
| `internal` | a controller protocol error the node refused, or CASE that failed otherwise |

The Wi-Fi status on the wire is unchanged (UnknownError with the 802.11
reason, as connectedhomeip's Linux driver answers); the report records the
status, the error value and the debug text, and classifies from them.

What the capture never holds: the node's passcode, its QR payload and
manual code (the configured ones and an open window's), the Wi-Fi
credentials (handed to the capture before AddOrUpdateWiFiNetwork is
handled, so a line the handling logs is scrubbed too), an
OpenCommissioningWindow verifier and salt, BLE payloads.

The node's log is captured down to Debug only from an attempt's start.
While a window is open and no attempt runs, the capture keeps the last
200 records at Info and above, which become the start of the next
attempt's log; an open window does not turn Debug logging on.

```go
n.OnDiagnosticReport(func(s node.DiagnosticReportSummary) {
	if s.Outcome != diagreport.OutcomeSucceeded {
		r, _ := n.DiagnosticReport(s.ID)
		log.Println(r.Diagnosis.Code, r.Diagnosis.Summary)
	}
})
```

`Node.DiagnosticReports`, `DiagnosticReport`, `OnDiagnosticReport` and
`AddDiagnosticSection` have the controller's shape. The node keeps the
newest 20 reports per kind in its store (`node.diagreport.…`).

## Two variants

- **Full** — no secret, every identifier: for the host, its operator, an
  assistant they trust. It also carries the report's random salt, so
  whoever holds the full report can link the public variant's hashes to
  their values; share the public variant.
- **Public** — every identifier replaced by a hash that is stable within
  the report (addresses keep their class: `link-local-…`, `global-…`):
  SSIDs, instance and host names, MACs, certificate subjects, serials and
  key ids, node and fabric ids, an interface name that carries a MAC or is
  no plain kernel name; the Thread network name and Extended PAN ID are
  hashed like the SSID. The host name, the discriminators and the TXT keys
  DN, RI and PI are dropped. VID/PID, the ecosystem, the codes, counts,
  times and versions stay.

The public variant fails closed:

- Every field a report can carry names in its `public` struct tag what the
  public variant makes of it. A field without a class is emptied, and a
  test fails for it.
- A log or section attribute has the class of its key, the last segment of a
  dotted one. A key that names an identifier (`node_id`, `peer`, `name`,
  `ssid`, …) is hashed in its class, a descriptive one (`err`, `reason`,
  `step`, `state`, …) keeps its text, and every other key of the module's
  [log records](observability.md) keeps a number, a boolean or a duration.
  Of a key the module does not know — one a host's section brings — a
  boolean, a duration and a number of up to three digits stay; every other
  value is hashed.
- Free text (errors, log messages, evidence) has every identifier the report
  names replaced by the same hash, also where the text states it in another
  form (a node id in decimal, a quoted name). A probe's finding lists what
  its evidence names in `identifiers`. What only has the shape of an
  identifier gets a hash of its own: an IP or MAC address, an operational
  instance name, a hex run of 12 digits or 16 and more, a name under `.local`,
  an interface name with a MAC, a URL's host, a mail address, an absolute
  file path; an onboarding code reads `(hidden)`.

`Markdown` renders every value as text in either variant: what a peer or a
host wrote opens no heading, link, image or HTML tag, and a control character
shows as its code.

Secrets are in neither: the passcode and the onboarding code, Wi-Fi
credentials, the Thread dataset beyond channel, active timestamp, network
name and Extended PAN ID,
PASE/CASE key material, the IPK. The recorder redacts at the source — a
log attribute whose key names a secret (`passcode`, `credentials`,
`pskc`, …) is replaced, and the attempt's own secret values are scrubbed
from every text — and a test pairs with a known passcode, a Wi-Fi password
and a Thread dataset and finds none of them in either variant.

## Host sections

A host adds its own view of an operation — a mapping decision, a channel —
with `Controller.AddDiagnosticSection(kind, source)`. The source gets a
copy of the finished report and returns `diagreport.Section`s, structured
and free of secrets; it runs before the report is kept, bounded by 2 s.
The public variant redacts sections again.

A section can name the host's own report about the same operation in
`Ref` (`diagreport.SectionRef`: the report's `ID` and the `Path` the
host serves it at, relative to the host's base). A path with a scheme, a
leading slash, a dot segment, a query or a character outside letters,
digits and `._~-` is dropped when the section is added
(`diagreport.RelativePath`). The public variant keeps an id shaped like
a random report id — an optional lower-case prefix and a hyphen, then
16 to 64 lower-case hex digits, as go-fabric's own — and hashes any
other; of the path it keeps the segments that are the id, carry no
digit or name an API version (`v` and one to three digits, as in
`api/v1/…`) and hashes the rest. The attribute keys `model`, `paramset` and
`parameter` keep their value there: they name a product type or a
schema entry, never one installation.

## The pairing codes

The classifier reads the recorded wire signals, not only the error's type:
the StatusReport a device answered PBKDFParamRequest with, an
acknowledgement without an answer, a Pake2 confirmation that did not
verify, the GeneralCommissioning, NetworkCommissioning and
OperationalCredentials codes, the attestation findings.

| Code | Responsibility | Signal |
| --- | --- | --- |
| `device-not-found` | environment, user | The search found no candidate. |
| `pase-refused` | user | The device answered PBKDFParamRequest with a StatusReport (InvalidParam). |
| `pase-no-response` | environment, user | A candidate was found, the PBKDFParamRequest was acknowledged or not, no PBKDFParamResponse came. |
| `window-closed` | user | As above, and a candidate advertises CM=0. |
| `passcode-mismatch` | user | Pake2 arrived and its confirmation did not verify against the setup code. |
| `device-busy` | user, device | ArmFailSafe answered BusyWithOtherAdmin, or PASE or CASE a Busy StatusReport. |
| `attestation-test-device` | user | A test PAA, the test CD signer, or a CD of type test or provisional. |
| `attestation-untrusted` | user, vendor | PAA unknown or withdrawn from the ledger, CD signer unknown. |
| `attestation-revoked` | device, vendor | DAC or PAI revoked. No bypass step. |
| `attestation-invalid` | device | Signature, nonce, chain, VID/PID mismatch. No bypass step. |
| `attestation-unverifiable` | environment | DCL unreachable, trust store and clock disagree, a certificate id not verified. |
| `network-auth-failed` | user | NetworkingStatus AuthFailure. |
| `network-not-found` | user, environment | NetworkingStatus NetworkNotFound. |
| `network-unsupported` | environment | UnsupportedSecurity, RegulatoryError. |
| `network-ip-failed` | environment | IpBindFailed. |
| `network-connect-failed` | open | OtherConnectionFailure, UnknownError; the error value is kept. |
| `operational-not-discovered` | environment | After AddNOC no Sigma1 was sent: the device was not found on the operational network. A Sigma1 answered with Sigma2 or another StatusReport is `internal`, with its evidence. |
| `operational-no-response` | environment | Sigma1 sent, not answered. |
| `thread-isolated-partition` | environment, user | No Sigma1 answered, and the reconnect probe read the device as Thread Leader with no routable address: it leads a partition of its own, likely from a stale dataset. Stated as likely; the evidence names the scan's channel mismatch when there was one. |
| `failsafe-expired` | device, environment | NoFailSafe, FAILSAFE_REQUIRED, or CASE NoSharedRoot; the evidence names which. |
| `commissioning-timeout` | environment | The commissioner's own budget or the caller's deadline ran out. |
| `fabric-table-full` | user | AddNOC TableFull, or CommissionedFabrics ≥ SupportedFabrics. |
| `already-on-this-fabric` | user | AddNOC FabricConflict. |
| `terms-required` | user | ErrorCode 5/6/7, or the device requires terms the attempt did not acknowledge. |
| `host-no-ipv6` | environment | No interface is up with IPv6 and multicast. |
| `host-no-ble` | environment | The QR code names BLE only and no BLE central is configured. |
| `cancelled` | none | The caller cancelled. |
| `internal` | module | Anything else: download the report and open an issue. |

Each code carries English default texts and guided steps with stable ids
(`diagreport.Describe`); a user interface translates by code and step id.
A revoked or invalid attestation never offers the step that allows
uncertified devices.

## Reachability

A device an ecosystem shows as "No response", or a node the controller
cannot reach, leaves a report of kind `reachability`. Both roles keep a
rolling record — per fabric on the node, per commissioned node on the
controller, bounded rings in memory — and cut it into a report on demand
and on their own when the peer goes offline.

| | Node (`RoleDevice`) | Controller (`RoleController`) |
| --- | --- | --- |
| On demand | `Node.DiagnoseReachability(ctx, fabricIndex)` | `Controller.DiagnoseReachability(ctx, node)` |
| On its own | a fabric's subscriptions all ended (unacknowledged report, closed session or an UpdateNOC) and no Sigma1 for that fabric and no session of it followed within their maximum interval (at least a minute) — another fabric's controller connecting does not count; a fabric removed | the node waits for its operational record (`WaitingForDeviceDiscovery`) — a registered Long Idle Time ICD only once its expected Check-In was missed —, sent a Leave event, or answered Sigma1 with NoSharedTrustRoots — once per offline episode, and once more when a node already reported as offline says by one of the last two that it left the fabric |
| Records | each subscription with its negotiated intervals, last acknowledged report and end reason (`peer-cancel`, `peer-refused`, `report-unacknowledged`, `session-closed`, `fabric-removed`, `noc-updated`, `subscription-limit`, `subject-reads-nothing`; a subscription the node re-established after a restart is recorded as established with `reestablished`); CASE sessions with their close reason (`peer-closed`, `evicted-per-peer`, `evicted-table-full`, `idle`, `fabric-removed`, `noc-updated`) and the peer address of their Sigma1; every Sigma1, attributed to the fabric the CASE responder resolved it to (one it resolved to none, and a NoSharedTrustRoots, stay unattributed and decide a verdict only while no other fabric connected, then as likely), and the node's CASE rejections; the peer-loss sweep; AddNOC, UpdateNOC and RemoveFabric with the accessing fabric and its ecosystem; the fail-safe's rollback; the operational record's publication, its announcements and goodbyes per interface with their reach, and the queries for it | CASE sessions established, closed and lost; the StatusReports a handshake was answered with (NoSharedTrustRoots, InvalidParam, Busy) and CloseSession; contact attempts; the address monitor's probes; the operational record appearing and leaving DNS-SD; connection states; StartUp, ShutDown and Leave events; the subscription's state; ICD Check-Ins |
| Probes | the host's IPv6 addresses, the clock, whether DNS-SD queries are observable, a route to each controller address, and on demand the self-resolve of its own record over multicast | the host's IPv6 addresses, the clock, a route to each node address, and on demand the operational resolve and an empty read on each node address over the session — never on a Long Idle Time ICD |

A RemoveFabric names its remover: the accessing fabric of the command,
its administrator's node id (hashed in the public variant) and the
ecosystem from that fabric's AdminVendorID. A fabric that removed itself
is the ecosystem deleting the device in its app; a removal without the
command is the host's or a factory reset.

DNS-SD queries are observable only when the node runs its own responder
(`mdns.Responder`); behind a host's advertiser the report says so with
the finding `mdns-queries-not-observable` rather than reading their
absence as evidence.

The diagnosis has a code of either role, or none when the peer is
reachable and nothing explains an incident. Four verdicts rest on
inference and carry `Diagnosis.Likely`: `controller-resolving-not-connecting`,
`peer-not-advertising`, `peer-no-response`, `session-lost`. Where the
wire cannot tell causes apart the evidence says so in a sentence: a
controller that is off, one in its own backoff and one that cannot reach
the device look the same from the device; a dropped session and a restart
whose StartUp event never arrived look the same from the controller; why
a device no longer holds a fabric is never visible to the controller;
what an ecosystem decides in its cloud is not visible to the device;
faults in a Thread mesh behind a border router are not visible from the
host.

| Node code | Meaning |
| --- | --- |
| `fabric-removed` | The fabric was removed: by another administrator, by itself, or locally. |
| `fabric-rolled-back` | A fabric added during a pairing was rolled back when the fail-safe expired. |
| `fabric-noc-updated` | UpdateNOC closed the fabric's sessions. |
| `sigma1-unknown-fabric` | A controller asked for a fabric this device does not hold; stated as likely, and only while no other fabric's controller connected. |
| `case-rejected-by-us` | This device rejected the controller's certificate or signature. |
| `controller-silent` | The subscription ended and no controller came back. |
| `controller-resolving-not-connecting` | A host resolves this device and does not connect (likely). |
| `handshake-not-completing` | Sigma1 arrives, Sigma3 never does. |
| `controller-session-churn` | A controller opens sessions in a loop (three per-peer evictions in ten minutes). |
| `session-evicted` | The subscription's session was evicted from the session table. |
| `node-restarted` | This device restarted holding the fabric (no AddNOC for it since the start) and no controller of it has connected since. |
| `subscription-refused-by-peer` | The controller answered a report with an error status. |
| `mdns-announce-missing` | An interface of the host gained an address and no announcement followed there (an interface that only lost addresses is not judged: its goodbyes go out, and an announcement only while it still has an address). |
| `mdns-send-failed` | The last announcement reached no interface. |
| `mdns-self-unresolvable` | This host cannot resolve its own record over multicast. |
| `host-no-ipv6` | No usable interface holds an IPv6 address (both roles). |

| Controller code | Meaning |
| --- | --- |
| `peer-left-fabric` | The node sent a Leave event for our fabric. |
| `peer-not-on-fabric` | The node answered Sigma1 with NoSharedTrustRoots. |
| `peer-closed-session` | The node closed its session with CloseSession. |
| `peer-not-advertising` | The node's operational record is gone (likely: off, moved, or filtered). |
| `peer-no-response` | The record is current and nothing answers (likely). |
| `peer-address-changed` | The session moved to an alternate address that answered. |
| `peer-restarted` | The node restarted (a StartUp event after the loss). |
| `session-lost` | The session was lost and came back without a StartUp event (likely). |
| `case-rejected-by-peer` | The node answered the handshake with InvalidParam. |
| `peer-busy` | The node answered Busy repeatedly. |
| `ipv6-route-missing` | This host has no route to the node's address. |
| `icd-asleep` | A Long Idle Time ICD between check-ins; not probed. |
| `icd-checkin-missed` | The ICD's expected check-in did not come. |
| `icd-not-registered` | A Long Idle Time ICD without our check-in registration. |
| `retry-pending` | Nothing failed with a recorded reason; the controller tries again. |
| `mdns-self-unresolvable` | This host cannot resolve its own record over multicast (both roles). |

The findings `ipv6-link-local-only`, `clock-implausible` and
`mdns-queries-not-observable` come from the probes and do not decide the
diagnosis.

The resumption secret, the IPK and the ICD key are never recorded; a
resumption id, its MIC and Sigma1's destination id are not recorded
either. The public variant hashes the operational instance name as a
whole, every node id (the remover's included) and the DNS-SD query names,
and reduces addresses to their class and a salted token.

## Composition

`Node.DiagnoseComposition(ctx)` cuts a `composition` report (role
`device`, body `diagreport.Composition`). The node records the served
composition after every assembly — each endpoint's number, host key,
device types, PartsList, and for a bridged endpoint its UniqueID,
NodeLabel and Reachable — and every reassembly that changed it as one
`CompChange`: the endpoints added, removed and changed (device types or
PartsList), the root's ConfigurationVersion before and after, and the
identity changes (`unique-id`: the same host key with a new UniqueID;
`endpoint-reused`: an endpoint number now held by another host key).

Per fabric of the node, a change is `delivered` once a subscription
that lived at the change acknowledges a report that was read after the
change and carries a Descriptor PartsList the change moved, or a
subscription whose paths cover such a PartsList (a path without an
endpoint, or one naming the endpoint; the Descriptor or any cluster;
PartsList or any attribute) is established afterwards and primes it;
`pending` while such a subscription lives; `not-delivered` when they
all ended first; `no-subscription` when the fabric had none that covers
a moved PartsList. A subscription to `*/OnOff/*` covers none. Only a
subscription with a path without an endpoint receives a new endpoint's
data by report; the report marks it `wildcard`. Requests of
a fabric that name an added endpoint, or a removed one after its removal
reached the fabric (answered UNSUPPORTED_ENDPOINT), are counted as
`Uses`. Reachable transitions, a controller's NodeLabel write and the
host's names are kept as events.

| Code | Meaning |
| --- | --- |
| `composition-not-delivered` | a fabric's controller did not get the change: no subscription acknowledged it |
| `composition-delivered-unused` | likely: delivered, and no request named the new endpoint since — what the app shows is the ecosystem's |
| `composition-in-use` | delivered and used |
| `stale-endpoint-use` | likely: a controller keeps using an endpoint whose removal it acknowledged |
| `endpoint-reused` | an endpoint number names another device than before |
| `unique-id-changed` | a device kept its host key and changed its UniqueID |
| `stale-name` | the host renamed a device whose label a controller wrote: the written label keeps being served |
| `reachable-flapping` | Reachable changed six times within ten minutes |

The node does not raise the root's ConfigurationVersion when an
endpoint is added or removed — neither reference does; it raises it
when an assembled endpoint's surface changed (register row
`BD-Matter-SurfaceChange-ConfigurationVersion`). The record holds the
last ten changes, 200 events and the uses of the endpoints those
changes name. At a start, the first assembly is compared with the
surfaces the run before persisted: an endpoint served now without a
persisted surface is added, one whose device types differ is changed
(the change is marked `restart`). An endpoint removed while the node
was down, and an identity change across a restart, are not seen:
endpoint-number holders and UniqueIDs are kept in memory.

## Commands

`Node.DiagnoseCommand(ctx, endpoint, since)` cuts a `command` report of
one endpoint (body `diagreport.CommandRecord`). The node keeps, per
endpoint, the last 32 Invokes and attribute Writes it answered (256
endpoints, the least recently used first out), each with:

- the status and the layer that created it (`origin`), recorded where
  the status is created: `acl` (the access check), `path` (an endpoint,
  cluster, command or attribute not served; a write to a read-only
  attribute), `timed` (the timed interaction), `validation` (the payload
  does not decode or breaks a constraint), `message` (the interaction: a
  fabric-scoped request without a fabric, a data version, a write held
  by another), `server` (the cluster server's own status), `host` (a
  `contract.StatusError` the host returned, or an error of no status
  type, answered FAILURE — `host_error`);
- how long the cluster server and the host port ran (`handler_ms`), and
  for a timed action that came after its window, by how much;
- the request's and the response's summary: field names, encoded size,
  a keyed hash of the value and, in the full variant, the value — every
  field the data model marks secret (matter.js `isSecret`, at any depth)
  is replaced before anything is kept, in both variants, and so is every
  field on the module's own list of values the model leaves unmarked —
  the OTA update token and the OTA metadata fields, a WebRTC SDP and an
  ICE server's username, a push transport's user-defined metadata;
- for On, Off, Toggle, MoveToLevel, MoveToLevelWithOnOff and a written
  scalar attribute, the target attribute: its value before, the value
  the request implies and what became of it within the window `W`.

`W` is how long a subscriber could take to learn the new value: the
larger of 2 s and the fabric's subscriptions' MinIntervalFloor, plus one
MRP round each way — the ack leg at the idle interval the controller
stated for the request's session, the receipt leg at the node's active
interval; without a subscription, 2 s. It starts when the response is
sent and restarts at the attribute's first change. The target is read
and watched only on a cluster server that holds its state itself
(`contract.AttributeChangeNotifier`): the node judges every change the
server reports, so a change and its revert between two reads are still
a revert, and recording never asks the host. A newer request on the
same attribute ends the watch: `applied` if the attribute had moved,
`superseded` if not — On and then Off is not a revert. The controller's
budget for an answer (`budget_ms`) is one MRP round each way — the ack
leg at the node's advertised idle interval, the receipt leg at the
active interval the controller stated for the session — plus 2 s of
processing, the largest of the report's sessions; a handler slower than
that was likely a timeout at the controller.

The request path only hands each signal over: the payload summaries,
the Reachable read and the session lookup run on the recorder's queue,
which holds 256 signals and notes what it dropped (`command.signals`).
`DiagnoseCommand` waits for the signals queued before it.

| Code | Meaning |
| --- | --- |
| `acl-denied` | the access check refused (an ACCESS_RESTRICTED leads with the restriction list) |
| `timed-required`, `timed-mismatch`, `timed-expired` | the timed interaction: missing, not matching, too late |
| `path-unknown`, `not-writable` | the element is not served, or not writable |
| `payload-invalid`, `constraint-refused` | the payload does not decode, or a value is outside the declared range |
| `data-version-mismatch`, `write-busy` | another write came first |
| `no-accessing-fabric` | a fabric-scoped element on a session without a fabric (UNSUPPORTED_ACCESS before AddNOC) |
| `transport-unsupported` | a command that needs a large-message transport, on a session without one |
| `interaction-busy` | the session already held as many batched or chunked interactions as the node serves at once |
| `server-refused` | the device's cluster logic answered a status of its own |
| `host-refused`, `host-error` | the host returned a status, or failed with an error of no status |
| `host-slow` | likely: the host answered after the controller stopped waiting |
| `accepted-not-applied` | accepted, and the target attribute did not move within `W` |
| `accepted-then-reverted` | accepted, the target attribute moved and came back within `W` |
| `request-not-received` | likely: no request for the endpoint since `since` |
| `device-unreachable-command` | the request failed while the bridged device was unreachable |

The node also cuts a command report on its own when the host refused or
failed a request, answered it beyond the budget, or a target attribute
did not follow — at most once a minute per endpoint (trigger
`host-failure`). A host adds its own view — its device's answer, its
queue — with `Node.AddDiagnosticSection(diagreport.KindCommand, src)`.
The public variant hashes the requester's node id, drops the payload
values and the handler's text, hashes the payload hashes again with the
report's salt and the target values, so "the same" and "different" stay
readable; the composition's host keys, UniqueIDs and names are hashed.

## Updates

A software update leaves one report of kind `ota` (body
`diagreport.OTARecord`) per **update attempt**, in each role the module
plays: the controller's OTA provider, a node's own provider (`side`
`provider`, one record per requestor) and a node as a requestor (`side`
`requestor`). A query answered NotAvailable is no attempt: it keeps only
the newest query and cuts nothing.

| Recorded | Content |
| --- | --- |
| `queries` | each QueryImage answer with its status, delay, offered version — and on the provider side the reason the provider decided it: `no-candidate`, `no-consent`, `peer-details-mismatch` (the update manager's), `transfer-running`, `consent-obtaining`, `consent-denied`, `no-common-protocol`, `bdx-scope-busy`, …; on the requestor side what it did with the answer (`version-not-newer`, `uri-node-mismatch`, `consent-impossible`, …) or, with no answer, `provider-unreachable` |
| `lookups` | the ledger checks of the device's product (controller): outcome `update`, `none`, `not-applicable` (versions published, none applicable — `dcl.ErrNoApplicableVersion`), `timeout` or `error` with the HTTP status, the duration against the 5 s bound |
| `transfers` | each BDX transfer: negotiated block size and drive, blocks, bytes, the last block's time against the 5 min idle bound, the StatusReport either side sent; on the requestor each download attempt with its result |
| `applies` | each ApplyUpdateRequest with its answer (`proceed`, `await-next-action`, `discontinue`), delay and reason |
| `states` | the requestor's UpdateState transitions with their reasons |
| `events` | the update manager's and the requestor's events: queued, announced, announcement unanswered, stall reset, done, failed, the version a device came back with, DownloadError (with the bytes the session counted, which matter.js's event leaves at 0), an invalid image, a failed write |
| head | peer, VID/PID, running and target version, the image URI without its user info, query and fragment (a signed URL's credential is never recorded), the update token's size and a 4-byte fingerprint — never its bytes — the consent state, and (controller) the device's UpdateState as its subscription last reported it |

`Controller.DiagnoseUpdate(ctx, n)` and `Node.DiagnoseUpdate(ctx, peer)`
(a requestor of the node's own provider) cut one on demand, and
`Node.DiagnoseOwnUpdate(ctx)` the node's own update as a requestor;
without a recorder they answer `diagreport.ErrNoRecorder`, without a
record `diagreport.ErrNoRecord`. Recording never sends:
the provider's reason travels beside its answer, and the cut runs off the
protocol's goroutine.

| Code | Meaning |
| --- | --- |
| `ota-no-image` | nothing was offered: no image for the device |
| `ota-dcl-unreachable` | the ledger check failed, so nothing was found |
| `ota-not-applicable` | newer versions are published, none applies to the running version |
| `ota-consent-missing` | the update waits for a consent, was denied one, or the device cannot give one |
| `ota-device-not-querying` | likely: announced, and the device did not query |
| `ota-provider-unreachable` | the requestor's query reached no provider (this module's requestor then goes to Idle with reason Failure; a matter.js requestor with Success, as after NotAvailable) |
| `ota-provider-busy` | four consecutive Busy answers: the requestor's three retries exhausted |
| `ota-download-stalled` | no block within the 5 min idle bound, or the manager's stall reset |
| `ota-transfer-aborted` | the transfer ended with a BDX status or without one |
| `ota-image-rejected`, `ota-storage-failed` | the image was refused, or could not be written (0x16 and 0x1F as a connectedhomeip Linux requestor sends them; a refusal read from the device's 0x16 alone is likely, since a matter.js requestor sends 0x16 for an empty block) |
| `ota-apply-refused` | the apply was answered Discontinue |
| `ota-applied-version-unchanged` | the device came back below the target |
| `ota-restart-not-observed` | likely: neither the new version nor a failure within the apply delay plus 3 min |
| `ota-peer-stuck-downloading` | the device aborted with 0x16 or 0x1F and still reports Downloading |

The public variant hashes the peer, the image URI's host and path (the
scheme stays), the token's fingerprint, and any URL or 16-byte hex run in
free text.

## Camera sessions

The camera `Service` (package `controller/camera`) leaves one report of
kind `camera` (body `diagreport.CameraSession`) per stream session: when a
start fails (trigger `start-failed`) and when a session ends
(`session-ended`). It is kept in the controller's keeper with the rest.

- The request as a summary: usage, tracks, the offer's length, media,
  codecs and directions and whether ICE credentials and a fingerprint are
  present; each ICE server's scheme, host and port and whether a username
  and a credential were set — never the SDP, a credential or a username.
- The streams the start got, or the failure classified by the error's
  type: `incompatible`, `exhausted`, `in-use`, `not-supported`,
  `privacy` (with the switches), `stack`, `invalid-argument`, `tcp`, the
  camera's IM status, `cancelled`.
- Every signal the camera sent — offer, answer, ICE candidates (type,
  transport, address and its class, an mDNS name flagged), end with its
  reason, a refused signal — and a first signal (the offer for a
  solicited session, the answer for a provided offer) that did not come
  within 5 s. The newest 64 signals are kept, of one signal's description at
  most 16 media lines, 32 codecs and 16 directions; `truncated` names what
  the bounds left out (`camera.signals`, `camera.sdp`).
- The end with its cause (`peer`, `released`, `camera_dropped`,
  `camera_restarted`, `signal_overflow`, …) and reason.

ICE and media run in the application's WebRTC stack, which the module
does not see. A host adds them as a section with the attributes
`ice_state` (`new`, `checking`, `connected`, `completed`, `failed`, …) and
`media_received` (`yes`, `no`); the classifier reads both.

```go
c.AddDiagnosticSection(diagreport.KindCamera, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
	pc := peerConnectionOf(r.Camera.SessionID) // the host's own
	return []diagreport.Section{{Title: "Peer connection", Attrs: []diagreport.Attr{
		{Key: diagreport.CameraHostICEState, Value: pc.ICEState()},
		{Key: diagreport.CameraHostMedia, Value: pc.MediaReceived()},
	}}}
})
```

| Code | Meaning |
| --- | --- |
| `camera-privacy-mode` | the camera's privacy switches refused the stream, or it ended the session with reason PrivacyMode |
| `camera-time-not-set` | likely: INVALID_IN_STATE with a `turns:`/`stuns:` ICE server and the switches off |
| `camera-stream-usage-unsupported` | INVALID_IN_STATE without a secure ICE server and the switches off |
| `camera-stream-unsupported` | the camera cannot serve the codec, bounds, feature or offer |
| `camera-out-of-resources` | no capacity: exhausted, RESOURCE_EXHAUSTED, or an end with reason OutOfResources |
| `camera-signalling-timeout` | the offer or answer did not come within 5 s |
| `camera-signal-refused` | this controller refused a signal, its session being unknown here |
| `camera-ice-failed` | the camera ended with reason IceFailed or IceTimeout, or the host reports ICE failed |
| `camera-no-media` | the host reports the connection up and no media |
| `camera-session-dropped` | the session left the camera's CurrentSessions without an end |
| `camera-restarted` | the camera restarted during the session |
| `camera-tcp-unavailable` | no TCP session to the camera — a camera without TCP and a firewall look alike |
| `camera-host-not-reading` | the application did not read the session's signals; the module ended it |
| `camera-not-supported`, `camera-stream-in-use`, `camera-protocol-violation` | the endpoint lacks the clusters, the stream is held, the camera answered out of protocol |
| `camera-invalid-request` | the application's start request failed its validation; the camera was not asked |

The public variant hashes the camera's node id, the ICE servers' hosts
(scheme and port stay) and the candidates' addresses (type and class
stay), and drops the start's error text, which can quote an SDP.

## Startup

Every start leaves one report of kind `startup` (body
`diagreport.Startup`), on the node and on the controller: from `New` to
the end of `Start` on the node, `New` on the controller. A start that ran
clean is kept compact; one with a finding or a diagnosis keeps its body,
its steps and its log capture. `Node.DiagnoseStartup(ctx)` and
`Controller.DiagnoseStartup(ctx)` run the same checks on demand (trigger
`self-test`).

- The steps with their outcome and duration: `Attestation`, `Store`,
  `Network`, `Fabrics`, `Services` on the node (`Store` and `Network` on
  the controller), and `Wiring` for a failure no step owns. A start that
  only degraded (the node's `ErrStartIncomplete`) records the step that
  degraded it as well.
- The store: its path (typed, from the configuration), the schema version
  this release writes and, when the open was refused, the process id that
  holds the instance lock. `new` says that the start found no identity of an
  earlier one (a node's database held no store, a controller's no fabric)
  and made a new one: right for a first start, the sign of a lost database on
  an installation that ran before.
- The socket: the configured and the bound address, the network
  (`udp` or `udp4`) and, on Linux, the host's `bindv6only` default.
- The node's mDNS responder: each interface's IPv4 and IPv6 multicast
  join, a refused bind of port 5353, a failed publish and each
  announcement's reach.
- The stored fabrics: how many, how many loaded, and each one that did
  not with its index and error.
- The attestation material and the clock against its floor. The material
  is `configured` when the chain and the Certification Declaration are the
  host's, `test-chain` when either is left to the CSA test material,
  `provider` when an `AttestationProvider` supplies it once a commissioner
  asks — the report cannot say what it is, the finding is `probe-not-run`,
  and test material it leaves is logged (`matter.attestation.test_material`)
  — and `invalid` when the files did not load.

A failed `New` or `Start` carries its report on the error:
`diagreport.ReportOf(err)` returns it, also when no keeper exists yet.

```go
n, err := node.New(ctx, cfg)
if r, ok := diagreport.ReportOf(err); ok {
	fmt.Println(r.Diagnosis.Code, r.Diagnosis.Summary)
}
```

The checks after a start: the host's IPv6 addresses, the clock, the
multicast joins, the attestation material, the advertiser's interface
allow-list, container-internal addresses in the advertisement and — on a
node that runs its own responder — a query for its own host name and
instance: an answer with an address or an SRV that is not the node's is
a name conflict; an answer equal to the node's own record is ignored,
whoever sent it. The query waits up to 1.5 s; a `Stop` in that time
cancels it, and `Stop` returns once it has ended. A check that could not
run — no query socket, a send that failed, cancelled by `Stop` — is the
finding `probe-not-run` with the reason, never a pass.

The joins and the announcements come from the node's own responder: the
joins from its log records, the announcements' reach per interface
(`sends`) from its observer while the start is recorded. A host-supplied
advertiser — an `mdns.Responder` the host built and handed over through
`node.MDNSAdvertiser` included — logs through the host's logger, so its
joins are not captured and the joins check reads `probe-not-run`; a
self-test (`DiagnoseStartup`) does not see them either.

The clock's floor is the later of the build's time (the release floor
when the build carries none) and a last-known-good time the module keeps
in the store and raises to the build's time at each start: the newest
build time this store has seen. It is not raised from certificates or a
time source. A clock
behind the floor is the finding `clock-implausible`.

| Code | Meaning |
| --- | --- |
| `store-locked` | another process holds the database's instance lock; likely, when SQLite only reports the database busy |
| `store-schema-newer` | a newer release wrote the database; this release refuses it rather than downgrade it |
| `store-missing` | the host said that the database exists (`MustExist`, `DBMustExist`), and it is missing, empty or was never used |
| `store-corrupt`, `store-open-failed`, `store-migration-failed` | the file is not a database, cannot be opened or written, or did not migrate |
| `store-foreign-keys-off`, `store-seal-key-missing`, `store-seal-key-mismatch` | a host-supplied handle without foreign keys; sealed rows without a sealer, or with another key |
| `port-in-use`, `listen-address-unavailable`, `port-bind-denied` | the operational socket could not be bound |
| `host-wiring-incomplete` | a required port was not attached before `Start` |
| `attestation-files-invalid`, `attestation-product-mismatch` | the configured attestation files did not load, or name another product |
| `start-failed` | the start failed in a way no other code names |
| `host-no-ipv6`, `host-no-multicast-interface` | no usable IPv6 address, no multicast-capable interface |
| `multicast-join-failed`, `mdns-port-unavailable`, `mdns-publish-failed`, `mdns-send-failed` | the responder could not join, bind, publish or send |
| `mdns-name-conflict`, `mdns-self-unresolvable` | another device answers for the node's names; the node's own record does not resolve |
| `interface-not-found`, `interface-filtered`, `interface-no-addresses` | the advertiser's interface allow-list names no usable interface |
| `fabric-load-failed`, `fabric-load-failed-all` | a stored fabric did not load, or none did |
| `start-incomplete` | the start ran with a degraded service |

Findings without a diagnosis: `multicast-join-partial`,
`container-network`, `attestation-test-chain`, `store-unlocked` (the
operating system offers no instance lock), `probe-not-run` (a check did
not run; its evidence says why), `commissioning-unfinished` (a device may be
on the controller's fabric whose pairing did not come to its end; the finding
names the node), `certificate-expiring` (the validity of the controller's root or
intermediate certificate ends within a year, or has ended),
`certificate-not-renewed` (the start could not renew the controller's own
certificate and goes on with the stored one), `clock-implausible`,
`ipv6-link-local-only`.

The public variant replaces the store's path by a token (it keeps whether
the path is absolute and its extension, for a Windows path too, and
replaces the path also where an error text quotes it), drops the lock
holder's process id from the body and from the lock error's text, hashes a configured listen address and a multicast group other than
the mDNS groups, and replaces an interface name that carries a MAC (such
as `enx…`) or is not a plain kernel name.

### Operations: the instance lock and the schema stamp

`store.OpenSQLite` (and so `node.StorePath`) takes an instance lock on
the database file: the operating system's advisory lock (`flock` on
Linux, macOS and the BSDs, `LockFileEx` on Windows) on `<path>.lock`,
held while a handle is open, and `<path>.pid` with the holder's process
id, for the refusal's text only. A second process on the same file is
refused with a `store.LockError` (`errors.Is(err, store.ErrLocked)`)
naming the holder; within one process the lock is shared, so a host that
opens the file twice is not refused. A path that is a symbolic link stands for
the file it leads to, and the two files lie beside that one. A store on a
file system that does not take the lock is not opened. The lock is released when the last
handle and its last connection have closed. The kernel frees it when the
holder exits, a crash included: after a crash nothing needs removing by
hand, and a pid file left behind refuses nothing. `<path>.lock` stays
on disk; do not delete it while a process runs. Where the operating
system offers neither lock (`store.LocksInstances` is false, illumos for
one) the file opens unlocked and the startup report says so
(`store-unlocked`). A database
the host opens itself (`node.StoreDB`, `controller.Config.DB`) carries
no lock: a second writer shows only as SQLite's busy timeout, which the
report names as a likely `store-locked`.

`store.Apply` and `store.Upgrade` stamp the schema version
(`store.SchemaVersion`) into the database. A database stamped by a newer
release is refused with `store.ErrSchemaNewer` before anything is
written: going back to an older release needs the backup taken before
the upgrade.

## Further kinds

The frame is the same for every kind: the head, the environment, the
steps, the messages, the log capture, the diagnosis, the variants, the
retention, host sections, ecosystem fabrics and probe `findings`. A kind
adds its body and its classifier (`diagreport.Classifier`). This release
records `pairing`, `reachability` and `ota` on the controller and on
the device, `composition` and `command` on the device, `camera` on
the controller, and `startup` on both.

This goes beyond matter.js, which keeps a per-step result code without
time or error and folds every error StatusReport during PASE into "unreachable";
on the device side neither matter.js nor connectedhomeip keeps why a
window closed or what ended a fail-safe, which the node records
(register row `BD-Matter-DiagnosticReport` in `notes/parity/by_design.md`).
