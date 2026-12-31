# Security audit profile

What a security audit of this module starts from. It is the input of the
owner's `security-audit` method, which several repositories share and which is
kept outside this one. The page describes structure, assumptions and decisions.
It never names an open finding; a vulnerability is reported through GitHub's
private vulnerability reporting ([Security model](../../docs/security.md#reporting-a-vulnerability)).

go-fabric is a library. "Entry points" are the functions that take foreign
bytes, and an "attacker" is whoever can send them through a consumer
(openccu-loom, go-ha2fabric, go-fabric-server, go-fabric-ui, third-party
programs). What each threat is met with is in [`docs/security.md`](../../docs/security.md),
every bound in [`docs/guides/limits.md`](../../docs/guides/limits.md); neither is repeated here.

What is correct is decided by the order of authority in
[`AGENTS.md`](../../AGENTS.md): matter.js, connectedhomeip, the specification.
Behaviour that follows them is not a finding for being unusual; before a
result is written down, `notes/parity/by_design.md` is searched for it.

## What is worth protecting

1. **Control of the devices.** Whoever passes for an administrator of a fabric
   operates every endpoint behind the node: locks, heating, valves.
2. **Keys.** Operational private keys, IPKs, group keys and resumption secrets of
   a node; on a controller also the root key of its fabric, which issues new
   administrators, and kept onboarding codes.
3. **Credentials of other systems.** Wi-Fi networks, the Thread dataset, door
   lock PINs, TLS client keys, keys of ESPHome proxies.
4. **Separation of the fabrics** on one node: what one administrator may see or
   change of another.
5. **Availability of the consumer process.** A panic or unbounded memory in this
   module ends the whole daemon.
6. **Personal data** in logs, traces and diagnostic reports.

## Attackers

| Attacker | Has | In scope |
| --- | --- | --- |
| Device on the LAN | reaches the UDP and TCP ports, answers and sends mDNS, forges source addresses | yes, the reference attacker |
| Party in radio range | connects to an uncommissioned BLE node, imitates one towards a commissioner | yes |
| Controller of another fabric, or a subject with a low privilege | a valid CASE session and few ACL entries | yes |
| Member of a group | the group key, which proves membership and not the sender | yes |
| Commissioned device, malicious or taken over | answers and reports to the controller, opens sessions to it, asks its OTA provider | yes |
| Ledger, OTA provider, border router, ESPHome proxy | answers requests, names URLs, sends images | yes |
| Whoever holds a copy of the database | the file, not the sealing key | yes, for what sealing promises |
| Text from outside | labels, vendor names, SSIDs, onboarding codes | yes |
| Administrator of a fabric, on its own fabric | everything there | no |
| The host program | configuration, ports, device model | no, but a trap in the interface is a result |

## Entry points

| Entry point | Default | Protection | Code |
| --- | --- | --- | --- |
| UDP listener of a node | on, `:5540`, all interfaces | datagram size, a bounded backlog per session, duplicate detection | `transport/udp/`, `transport/message/`, `bridge/receive.go` |
| UDP listener of a controller | on, any free port, all interfaces | bounds on unauthenticated sessions and handshakes | `client/exchange/`, `client/handshake/server.go`, `controller/serve.go` |
| TCP listener, both roles | off | frame size, connections per address and in all | `transport/tcp/` |
| PASE | a node without a fabric opens its window; afterwards only an administrator or the host does | passcode, one handshake at a time, attempt budget and lockout | `bridge/securechannel.go`, `bridge/commissioning_attempts.go`, `secure/spake2/` |
| CASE and its resumption, responder and initiator | on | certificate chain to the fabric's root, bounded handshakes | `secure/sigma/`, `secure/mattercert/`, `bridge/case_provider.go`, `bridge/case_resume.go`, `client/handshake/` |
| Interaction Model requests | on | gates per session type, then ACL and privilege per path | `bridge/im_gate.go`, `im/`, `TopologyDispatcher.CheckACL` in `endpoint/dispatcher.go` |
| Group messages | with a Groups server | group key, replay window per sender, group ACL entries | `groups/decode.go`, `checkGroupACL` in `endpoint/dispatcher.go` |
| Commissioning and credential commands | on | administer privilege, fail-safe | `cluster/core/general_commissioning.go`, `cluster/core/operational_credentials.go`, `cluster/core/administrator_commissioning.go` |
| Command fields of the application clusters | per device | the dispatcher's checks, then each server's | `cluster/`, `cluster/specserver/` |
| mDNS packets: responder and browser | on | message size, bounded waiting queries and sources | `ParseDNSMessage` in `mdns/`, `client/discovery/` |
| BLE peripheral | off, `node.Network.GATT`; only without a fabric | BTP bounds, disconnect without PASE | `transport/btp/`, `bridge/ble.go` |
| BLE advertisements and links of a commissioner | off, `controller.PairOptions.BLE` | the same BTP bounds | `controller/ble/`, `ble/bluez/`, `ble/esphome/` |
| Reports and answers of commissioned nodes | on in a controller | report bytes per session, a quota per node image, waiting reports and the event history weighed in bytes | `client/interaction/`, `controller/client/` |
| Attestation answers and certificates during commissioning | on in a controller | trust store, revocations when configured; the zero policy rejects | `controller/commissioner/`, `controller/attestation/` |
| WebRTC offers, answers and candidates | off | session and signal bounds | `cluster/camera/`, `controller/camera/` |
| BDX transfers and OTA images | off | transfer and header size; the payload digest is checked by the controller's image store and, on a node, by the host's applier | `bdx/`, `bdx/otaimage/`, `cluster/core/ota_*.go`, `controller/softwareupdate/` |
| TestEventTrigger | off without `EnableKey` | 16-byte key | `cluster/core/test_event_triggers.go`, `cluster/core/general_diagnostics.go` |
| Onboarding codes typed or scanned | on call | format and check digit | `DecodeQRCodes`, `DecodeManualCode` in `secure/setup/` |
| Database file | on | with a sealer: each secret bound to its row | `store/seal.go`, `controller/client/sqlstore/`, `endpoint/sqlitestore/` |
| Key and certificate files the host names | off | the file system's permissions; the form is checked when read | `controller/ca/keyfile/`, `secure/attestation/files.go` |
| `/debug/vars` of the reference bridge | off | loopback only unless asked otherwise | `serveMetrics` in `examples/reference-bridge/metrics.go` |

## Outbound connections

| To | Trust | Code |
| --- | --- | --- |
| Nodes named by DNS-SD, a Binding or a stored address | the address is not believed; CASE decides who answers | `client/peer/`, `binding/` |
| Compliance Ledger, its GitHub mirror, CRLs | HTTPS, no redirect to HTTP; a URL a ledger names is fetched by the module's own client, which refuses loopback, private, link-local, unspecified and multicast addresses (shared address space, 6to4 and NAT64 are not judged) | `dcl/client.go`, `internal/destguard/`, `controller/dcl/` |
| OTA image over HTTPS, requestor | opt-in; the provider names the URL, and the module's own client has the same guard | `cluster/core/ota_requestor_query.go`, `internal/destguard/` |
| Border router REST API | plain HTTP; for the diagnostics only addresses on the host's own networks | `thread/otbr/client.go`, `OnLink` in `thread/otbr/transport.go` |
| ESPHome proxies | Noise with a key per proxy; plaintext on request | `ble/esphome/` |
| BlueZ, wpa_supplicant | the system D-Bus | `ble/bluez/`, `wifi/wpasupplicant/` |

## Expected from libraries

The version is the one in `go.mod` of the module that requires it.

| Module | Expectation |
| --- | --- |
| Go standard library | `crypto/ecdh`, `crypto/ecdsa` and `crypto/x509` refuse malformed keys and certificates without a panic; `net/http` limits headers |
| filippo.io/nistec | constant-time P-256 arithmetic; a point that is not on the curve is refused (SPAKE2+) |
| github.com/miekg/dns | a malformed message ends in an error, compression loops included |
| modernc.org/sqlite | `VACUUM` and the WAL checkpoint remove deleted content from the files, on which factory reset and sealing rest |
| github.com/flynn/noise (`ble/esphome`) | authenticated transport to a proxy |
| github.com/godbus/dbus (`ble/bluez`, `wifi/wpasupplicant`) | the bus is the host's and trusted; its text is not |

## Expected by consumers

From the profiles of openccu-loom (loom), go-fabric-server (server),
go-fabric-ui (ui) and go-ha2fabric (ha2fabric), with the slice that covers each.
The audit of 2026-12-30 read the parts of loom's rows in the slice named and
confirms them for the code as this page describes it. The other rows came on
2026-12-31, from the first profiles of the three.

| Expectation | Slice | Consumer |
| --- | --- | --- |
| Commissioning follows the specification | 2 | loom |
| Sessions follow the specification | 1, 3 | loom |
| Access control follows the specification | 4, 5 | loom |
| Keys reach the store only through the sealing port. The port is `store.Sealer`, and it acts only when the host opens the store with `store.NewSealed` or sets `Sealer`; what is then sealed and what stays readable is listed in [Sealing at rest](../../docs/security.md#sealing-at-rest) | 6 | loom |
| No message without a valid session or an open commissioning window changes the state of a node or a controller | 1, 2 | server |
| A node without an open window accepts no PASE; with the window on demand a node without a fabric takes no commissioning until the host opens one | 2 | server, ha2fabric |
| `node.NewWindowCredentials` draws fresh credentials valid for Matter; a window the node opens never replaces an administrator's (`bridge.ErrAdministratorWindowOpen`) | 2 | server, ui |
| Access control, privilege and constraints are checked before a cluster handler, a hook or a port runs | 4 | server, ha2fabric |
| Removing a fabric and a factory reset end its sessions and remove its keys | 5, 6 | ha2fabric |
| No listed secret stays in clear in a sealed store (`store.NewAESGCMSealer`, `Reseal` of `node` and `controller`); a wrong key is an error, never an empty store | 6 | server |
| Errors, log records of every level, health samples and diagnostic events carry no key, passcode, dataset or credential | 6 | server, ui |
| The public variant of a diagnostic report hashes every identifier it is told of and has no secret, the host's sections included; the full variant has no secret | 6 | server, ui, ha2fabric |
| A store snapshot is consistent and readable by its owner only | 6 | ha2fabric |
| The attestation policy the host sets applies to every commissioning; a device it refuses does not become a node; an installed revocation set is applied | 8 | server, ui |
| In production a root counts only when it is one of production | 8 | server |
| The module's own HTTP client for the ledger and for images refuses a private or loopback address and stops at its size limits | 8, 10 | server |
| Malformed input to `controller.ParsePairingCode`, `client.DecodeJSON` and `thread.DecodeDataset` ends in an error, without a panic | 8, 9, 13 | ui |
| Onboarding codes of the inventory are redacted when printed and readable through `Reveal` only | 9 | ui |
| What a device answers is bounded before it reaches the host | 9 | ui |
| An observer whose unsubscribe has returned is not called by a delivery that starts afterwards | 9 | ui |
| `spec.ContainsSecret` names every element the model marks as secret | 4 | ui |
| An image reaches a device only after consent for that node, and its header and digest are checked | 10 | server |
| The camera provider holds its session bounds before it calls the port | 11 | ha2fabric |
| `ble/esphome` with a key authenticates the connection before the first command, and the key is in no error or log | 13 | server |
| `thread/otbr` bounds the answers, follows no redirect and asks only addresses on the host's networks by default | 13 | server |

"Follows the specification" is read here as the order of authority above: a
recorded deviation in `by_design.md` meets the expectation.

## Checks that already run

| Check | Covers | Does not cover |
| --- | --- | --- |
| Fuzzing, nightly (`make fuzz`) | the decoders of TLV, message headers, BTP, MRP status, PASE and Sigma requests, certificates, Interaction Model requests with the fields of every command and the value of every attribute, reports, BDX, mDNS and the responder behind it, TXT records, onboarding codes, attestation, CRLs, SDP offers | pull requests; TCP framing, Thread datasets, border router JSON; what a cluster server does with fields that decoded; memory per input byte |
| `make race`, stress runs at night | data races the tests reach | races between a check and its effect |
| gosec (`make lint`), nested modules included | known patterns | tests; G104 |
| CodeQL, Go | data flow in Go | protocol logic |
| govulncheck at night, Dependabot | known vulnerabilities in dependencies | our own code |
| zizmor and actionlint (`make workflow-lint`) | workflow permissions, unpinned actions, injection | scripts the workflows call |
| Secret scanning with push protection | known token formats | test keys, which are public on purpose |
| `script/fabricscopecheck` | every fabric-scoped list is withheld from other fabrics; every server that keeps a fabric index has a removal path | what a command returns; whether a removal drops everything the server holds |
| Matter parity guards, chip-tool and certification runs | conformance with matter.js and connectedhomeip | hostile input beyond the certification cases |
| `TestSealedStoreLeavesNoClearSecret` and the tests beside it | each sealed column and the scrubbed file | a secret stored under a setting nobody declared as one |

## Accepted by decision

Not findings. An audit may question a decision, and then says so. The entries
(`BD-…`) are in [`by_design.md`](../parity/by_design.md), whose other entries
count as well; these are the ones an audit meets first.

| Decision | Where it is recorded |
| --- | --- |
| Without an attestation chain a node serves the public CSA test chain | `docs/security.md`, "Attestation of the node itself" |
| Without a sealer the secrets are in the database in clear; sealing gives no integrity and no rollback protection | `docs/security.md`, "Sealing at rest" |
| Anyone in reach can use up the attempts of an open commissioning window; the lockout refuses the owner too | `docs/security.md`, "Guessing the setup passcode"; BD-Matter-PASE-TimedLockout |
| A group message proves membership of the group, not its sender | `docs/security.md`, ADR 0009 |
| At most 256 senders per group key; a further one is refused and nobody evicted | BD-Matter-GroupReceptionBoundedPerKey |
| A chunked list write is authorized once, against the ACL it began with | BD-Matter-ChunkedWriteAuthorizedOnce |
| A trust store without a revocation check revokes nothing | BD-Matter-Attestation-RevocationsOptional |
| Access control can be switched off, but only by naming it | `endpoint.UnenforcedACL` |
| A host's own `HTTPClient` replaces the destination guard of ledger downloads and of OTA images | `Client.HTTPClient` in `dcl/client.go`, `OTAConfig.HTTPClient` in `node/config.go` |
| The border router link is plain HTTP and carries the Thread dataset | `docs/security.md`, "Not provided"; ADR 0027 |
| Whether an OTA image is installed is the host's decision (`OTAConfig.Applier`) | BD-Matter-OTARequestor-OnSpecInstance |
| Kept onboarding codes are off by default and stored in clear without a sealer | `controller.Config.KeepOnboardingCodes` |
| The full diagnostic report contains identifiers; only the public variant is meant to be shared | `docs/guides/diagnostic-reports.md` |
| The own window of a node without a fabric opens again when a lockout ends; the lockout keeps doubling | BD-Matter-PASE-TimedLockout |
| Of two Sigma1s with one initiator random only the first to arrive is judged | BD-Matter-CASE-HandshakeStateBounded |
| The intervals of an authenticated session are taken as stated; what waits on them has an end of its own | BD-Matter-UnauthenticatedIntervalsClamped |
| A database restored from a copy may repeat group counters; the host rotates the group key sets | `docs/guides/persistence.md`, "Backup" |
| No operational certificate is revoked; a device that is not trusted any more is shut out by the access control lists or a new fabric | `docs/security.md`, "A device that is no longer trusted" |
| A root the ledger's complete list lacks is withdrawn, unless the list lacks more than a quarter of 16 or more known ones | BD-Matter-Controller-DclWithdrawnRoots |
| The controller's own endpoints answer the nodes of its registry; a node's own provider and requestor answer every node of the fabric | BD-Matter-Controller-ServedToKnownNodes |
| Guesses at another fabric's lock codes are counted per fabric, not with the door's counter | BD-Matter-DoorLock-SetCredentialAttemptsLimited |
| Go module updates merge by themselves after the required checks; updates of GitHub Actions wait for the owner | `.github/workflows/dependabot-auto-merge.yml` |
| Not certified; no Thread radio | ADR 0011, `docs/security.md` |

## Slices

In this order. The topic letters are those of the method's catalogue: A
authentication, B authorization, D network position, E parsers, F injection, G
files, H outbound, I secrets, J concurrency, K supply chain, M Matter.

| # | Slice | Files | Topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Message layer before authentication | `transport/` without `btp/`, `tlv/`, `secure/channel/`, `secure/aesccm/`, `bridge/receive*.go`, `bridge/securechannel*.go`, `bridge/outbound_reliable.go`, `bridge/tcp_listen.go`, `bridge/conn.go`, `bridge/privacy.go` | D, E, J, M | 2026-12-30, `b26869db41` |
| 2 | Commissioning of a node | `secure/spake2/`, `secure/setup/`, `secure/attestation/`, `bridge/pase_*.go`, `bridge/commissioning_*.go`, `bridge/window_*.go`, commissioning and credential servers in `cluster/core/`, `node/commissioning.go`, `node/window_*.go`, `node/failsafe.go` | A, I, J, M | 2026-12-30, `b26869db41` |
| 3 | CASE, certificates, sessions | `secure/sigma/`, `secure/mattercert/`, `internal/der/`, `internal/caseauth/`, `secure/operational/`, `secure/sessionparams/`, `bridge/case_*.go`, `bridge/session_*.go`, `client/handshake/`, `client/exchange/` | A, E, J, M | 2026-12-30, `b26869db41` |
| 4 | Interaction Model and access control | `im/`, `endpoint/`, the files of `bridge/` no other slice names, `cluster/core/access_*.go`, `internal/aclrule/`, `internal/aclsubject/`, `node/local_acl.go` | B, E, J, M | 2026-12-30, `b26869db41` |
| 5 | Fabric removal, groups, ICD | `groups/`, `icd/`, `bridge/group_*.go`, `cluster/core/group*.go`, `cluster/core/fabric_*.go`, `cluster/core/icd_management.go`, `node/fabric_state.go`, every `fabric_state.go` | B, I, J, M | 2026-12-30, `b26869db41` |
| 6 | Secrets at rest, in logs and in reports | `store/`, `endpoint/sqlitestore/`, `controller/client/sqlstore/`, `controller/ca/`, `node/factory_reset.go`, `node/snapshot.go`, `controller/erase.go`, `controller/reseal.go`, `diagreport/`, `internal/diagrecord/`, `logring/`, `diagevent/`, `internal/tracing/`, `node/diagreport*.go`, `controller/diagreport*.go`, `bridge/log_redact.go`, `bridge/diagsecret.go` | F, G, I | 2026-12-30, `b26869db41` |
| 7 | DNS-SD | `mdns/`, `client/discovery/`, `thread/brdiscovery/` | D, E, J | 2026-12-30, `b26869db41` |
| 8 | Commissioner and trust | `controller/commissioner/`, `controller/attestation/`, `controller/dcl/`, `dcl/`, `internal/dcl*/`, `internal/revocation/`, `client/jcm/`, `controller/pair_*.go` | A, E, H, I, M | 2026-12-30, `b26869db41` |
| 9 | Controller towards its nodes | `client/interaction/`, `client/peer/`, `controller/client/`, `controller/camera/`, `binding/`, the files and packages of `controller/` no other slice names | B, D, E, J | 2026-12-30, `b26869db41` |
| 10 | OTA and bulk transfer | `bdx/`, `cluster/core/ota_*.go`, `cluster/core/diagnostic_logs.go`, `controller/softwareupdate/`, `controller/internal/updates/`, `node/ota*.go` | E, G, H, J | 2026-12-30, `b26869db41` |
| 11 | Clusters with credentials or foreign URLs | `cluster/lock/`, `cluster/tls/`, `cluster/camera/`, `cluster/jointfabric/`, `cluster/threadbr/`, network commissioning and test triggers in `cluster/core/` | B, E, H, I | 2026-12-30, `b26869db41` |
| 12 | Remaining cluster servers and the facade | `cluster/` without `cluster/spec/`, `device/`, `surface/`, `node/`, each without what another slice names | B, E, J | 2026-12-30, `b26869db41` |
| 13 | Radios and platforms | `transport/btp/`, `bridge/ble.go`, `controller/ble/`, `ble/`, `wifi/`, `thread/` without `brdiscovery/` | D, E, F, H, I | 2026-12-30, `b26869db41` |
| 14 | Delivery | `.github/`, `script/*.sh`, `Makefile`, `internal/dclfetch/`, the reference programs under `examples/` | D, K | 2026-12-30, `b26869db41` |

A package under `internal/` that no slice names is read with the package that
imports it. `cluster/spec/` and `schema/` are generated; whether they say what
matter.js says is the parity guards' subject. Test support (`fabrictest/`,
`…test/`) is outside the slices, except where it can reach a production build.
How a consumer uses the module is audited in the consumer.
