# Fact note — `startup` report (wave F), both roles, reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §H row `startup` and §I.4 (probes);
frame `diagreport/report.go`, `diagreport/code.go` (worktree at 8e97eb76). Builds on
`2026-12-14-fact-reachability-report.md` — its §4 (probes), §5 (identifiers), §7.3 (certificate validity
and the clock), §7.4 (`MdnsSocket.ts`), §7.5 (chip minimal mDNS and Avahi) and §7.7 (code names) are
referenced, not repeated.

Pins: matter.js `db91886c` (`git show db91886c:packages/<path>`), connectedhomeip `6170af84`
(`git show 6170af84:<path>`). "Ours" is this worktree: commit 8e97eb76 **plus the implementing agent's
uncommitted wave-B changes**, which were present while this note was read. Line numbers of
`diagreport/*.go` and `controller/controller.go` are the working tree's and differ from the commit: at
8e97eb76 `controller/controller.go` is one line lower throughout (`:517`, `:538`, `:621`, `:758`, `:831`),
`diagreport/report.go` has `Environment` at `:193` (`IPv6` `:198`), `diagreport/code.go` has
`host-no-ipv6` at `:36`, `host-no-ble` at `:37`, `Responsibility` at `:44-62`, and the commissionee codes
(`code.go:43-59` here) do not exist there yet. The cited lines of `bridge/`, `node/node.go`, `store/`,
`mdns/` and `transport/udp/` were checked to be the same in both.

**Not read, so no statement covers it:** see §7. "Not in the files read" below means exactly that.

Short names — matter.js: `NUS` = `nodejs/src/net/NodeJsUdpSocket.ts`, `NJN` =
`nodejs/src/net/NodeJsNetwork.ts`, `SNR` = `node/src/behavior/system/network/ServerNetworkRuntime.ts`,
`NSrv` = `node/src/behavior/system/network/NetworkServer.ts`, `UMS` =
`general/src/net/udp/UdpMulticastServer.ts`, `MSvc` = `protocol/src/mdns/MdnsService.ts`, `MAd` =
`protocol/src/advertisement/mdns/MdnsAdvertisement.ts`, `Bleno` = `nodejs-ble/src/BlenoBleServer.ts`,
`Lock` = `nodejs/src/fs/lock-utils.ts`, `SSvc` = `general/src/storage/StorageService.ts`, `SMig` =
`general/src/storage/StorageMigration.ts`, `WSnap` = `general/src/storage/wal/WalSnapshotStore.ts`,
`WRd` = `general/src/storage/wal/WalReader.ts`, `FM` = `protocol/src/fabric/FabricManager.ts`, `DC` =
`protocol/src/certificate/DeviceCertification.ts`, `OpB` =
`protocol/src/certificate/kinds/OperationalBase.ts`. chip: `Srv` = `src/app/server/Server.cpp`, `App` =
`examples/platform/linux/AppMain.cpp`, `FT` = `src/credentials/FabricTable.cpp`, `LKGT` =
`src/credentials/LastKnownGoodTime.cpp`, `UEP` = `src/inet/UDPEndPointImplSockets.cpp`, `UDP` =
`src/transport/raw/UDP.cpp`, `MM` = `src/lib/dnssd/minimal_mdns/Server.cpp`, `Adv` =
`src/lib/dnssd/Advertiser_ImplMinimalMdns.cpp`, `Dns` = `src/app/server/Dnssd.cpp`, `CLS` =
`src/platform/Linux/CHIPLinuxStorage.cpp`, `INI` = `src/platform/Linux/CHIPLinuxStorageIni.cpp`, `BLE`
= `src/platform/Linux/BLEManagerImpl.cpp`, `DACP` = `src/credentials/DeviceAttestationCredsProvider.cpp`,
`OCC` = `src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`, `Tool` =
`examples/chip-tool/commands/common/CHIPCommand.cpp`, `Cfg` = `src/lib/core/CHIPConfig.h`.

---

## 1. What the references check or log at start

Column "Outcome": **fatal** = start fails with an error the embedder sees; **logged** = a log line, start
continues (silent degradation for a user who does not read logs); **none** = no check.

### 1.1 Interface selection

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | No selection by default; all interfaces. Optional limits: `mdns.networkInterface` / `mdns.ipv4` (`MSvc:69-71`), `network.listeningAddressIpv6` / `…Ipv4` (`SNR:170-175`, `:185-190`). Interface inventory skips `internal` ones (`NJN:188-205`). A named interface that does not exist throws `Unknown interface` (`NJN:103-106`). The multicast send fallback is the first non-internal interface with any IPv6 address (`NJN:114-123`). | unknown name **fatal**; otherwise none |
| chip | Optional `interfaceId` handed to DNS-SD (`App:913`, `Srv:543`). Minimal mDNS listens on every interface that is up and whose name does not start with `lo` (`src/lib/dnssd/minimal_mdns/AddressPolicy_DefaultImpl.cpp:30`, `:49-51`). | none |

**Verdict:** neither reference explains *why* an interface was not used. Ours already has the three
findings for an allow-list (`interface_not_found`, `interface_filtered`, `interface_no_addresses`,
`mdns/diagnose_interfaces.go:53-67`) and the container-address finding (`mdns/diagnose.go:175`); `startup`
carries them.

### 1.2 IPv6 availability

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | No address-class check (link-local / ULA / global) in the files read. `NoAddressAvailableError` arises only when a socket is created **for a named interface** that has no address of the family (`NUS:140-151`). On the operational socket that error is warned ("IPv6 UDP interface not created because IPv6 is not available, but required by Matter.") and rethrown (`SNR:176-180`); on the mDNS socket likewise (`UMS:79-82`). IPv4 missing is info only (`SNR:199-200`, `UMS:62-66`). An unbound `::` socket on a host without any IPv6 address is not detected by this code. A multicast send with no known interface throws `NetworkError` at send time (`NUS:317-323`). | named interface without IPv6: **fatal**; host without IPv6, unnamed: none at start |
| chip | No IPv6 availability check in `Srv`/`UDP`/`UEP`. Multicast join skips interfaces without a link-local address (`UEP:860-869`) and logs "No valid IPv6 multicast interface found" when none qualified (`UEP:897`). | logged |

**Verdict:** "host has no usable IPv6" is not a start error in either reference in the default
configuration. `host-no-ipv6` at start is **ours alone** as an explicit check; the frame already computes
it (`Environment.IPv6`, `diagreport/report.go:200-202`). `ipv6-link-local-only` stays a finding (reachability
§7.7).

### 1.3 Multicast group joins

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | `addMembership` catches every error per interface and warns "Error adding membership for address …" (`NUS:189-205`); warns when no interface qualifies ("No IPv6 multicast interface found", `NJN:92-98`; IPv4 `:72-74`). The caller never learns of it. | **logged** |
| chip (operational/groups) | Per-interface join failures are logged and ignored — "we expect some of these interfaces to not work"; one interface found is success (`UEP:876-894`). Group rejoin at boot stops at the first failing group and returns, start continues (`Srv:847-856`, called at `:659`). | **logged** |
| chip (mDNS) | Join failure per interface/family is "non-fatal … we reply to unicast queries only" and that endpoint is released (`MM:219-231`). Bind failure of the listening endpoint aborts the mDNS start (`MM:213-217`). | join: **logged**; bind: mDNS start fails, node start continues (§1.5) |

**Verdict:** a failed multicast join is silent degradation in both references. A diagnosis for it is
reference-backed as a *signal* (the log lines) and ours as a *diagnosis*. The send-reach signal of
reachability §7.4 is the runtime counterpart.

### 1.4 UDP port binding

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | Commissionable node: 5540 unless configured; a node with commissioning disabled (a controller) uses an ephemeral port (`SNR:329-334`; `general/src/net/Network.ts:89`). Two sockets, not one dual-stack socket: `udp6` is `ipv6Only` (`NUS:119-122`), `udp4` is opened on the port the IPv6 socket got (`SNR:183-190`). `EADDRINUSE` → `AddressInUseError("Cannot bind … because port is already in use")`, any other code → `BindError("Cannot bind to … (code X)")` (`NUS:51-65`). Retry (10×, `SNR:54`) only when the port is auto-assigned (`SNR:163-165`, `:192-198`); a fixed port in use is thrown. IPv4 unavailable is tolerated (`SNR:199-200`). After the bind, socket errors are logged only (`NUS:78`). | fixed port in use: **fatal**, with a distinct error class |
| chip | `CHIP_PORT` 5540 (`Cfg:352`); 5550 is `CHIP_UDC_PORT`, the commissioner's user-directed-commissioning port, not a controller's operational port (`Cfg:363`). IPv6 transport at index 0, IPv4 a second transport on the same port (`Srv:373-383`); the IPv6 socket is `IPV6_V6ONLY`, a failure to set it only logged (`UEP:526-533`). Bind error is `CHIP_ERROR_POSIX(errno)` (`UEP:107-109`, `:142-144`), logged as "Failed to initialize Udp transport" at *progress* level (`UDP:68`). Port retry (sequential ports) exists behind `CHIP_DEVICE_CONFIG_ENABLE_PORT_RETRY` (`Srv:362-366`, `:153-215`) and prints the one actionable hint in this area: "Address already in use. Consider setting portRetryCount > 0" (`Srv:204-210`). Every Init failure ends in the same line, "ERROR setting up transport: …" (`Srv:745-749`) — also for failures that are not the transport — and the Linux app dies (`App:1030-1035`). chip-tool's listen port comes from its storage, offset by the commissioner id, 0 = ephemeral (`Tool:154-160`; `src/controller/CHIPDeviceControllerFactory.cpp:64`, `:142`). | **fatal** |

**Verdict:** both fail the start on a fixed port in use; matter.js classifies it, chip names it only inside
the retry helper. Ours: fixed port fails (`bridge/tcp_listen.go:94-98`, wrapped `bridge: udp: …`,
`bridge/bridge_lifecycle.go:222-224`), auto-assigned retries (`tcp_listen.go:88-104`, mirroring `SNR`), the
controller listens on `[::]:0` (`controller/controller.go:516-519`) — **no 5550 anywhere in this module**
(grep), so the brief's "5540/5550" reduces to 5540 on the node. Ours binds **one** socket, `udp` on
`[::]:5540` or `udp4` with `PreferIPv4` (`transport/udp/listener.go:155-169`): whether it is dual-stack
depends on the host's `bindv6only`, which neither reference depends on (both set V6ONLY and open IPv4
separately). That is a fact for the report (record the socket's family and whether IPv4 arrives), and a
question for the parity register, not for this note.

### 1.5 mDNS responder start and conflicts

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | **No probing, no conflict resolution**: "We claim these names without probing for a conflict first (RFC 6762 §8.1) … for not implementing §9 conflict resolution" (`MAd:180-181`). A failed socket creation withdraws the service and rethrows (`MSvc:74-87`); the worker is registered so that "a failed mDNS start does not crash the runtime" (`MSvc:66-67`). Host name is MAC-derived (reachability §5). | start failure: error to whoever awaits it; conflict: **none** |
| chip minimal mDNS | No probing or conflict handling in `src/lib/dnssd/minimal_mdns` or `Adv` (grep for conflict/probe: one unrelated comment, `MM:235`). Advertiser init failure: "Failed to initialize advertiser", return, **node start continues** (`Dns:486-495`); the resolver's init result is ignored (`Srv:491`). MAC lookup failure → random host name, logged (`Dns:198`). Broadcast failures per interface are logged at detail, total failure at progress (`MM:397`, `:412`, `:416`). | **logged** |
| chip Avahi | Collision → forced re-registration, see reachability §7.5 (`platform/Linux/DnssdImpl.cpp:385-394`, `:413-420`). | logged, self-healing |

**Verdict:** `mdns-name-conflict` has **no signal in either default stack** — neither probes, neither
detects. Ours does not probe either (`mdns/responder.go:52`, `mdns/announce.go:16`). The code is therefore
not derivable from the start path; it can only come from an active probe (§4) and is **ours alone**. The
one conflict the tree does show is on macOS: a Bonjour conflict rename moves `LocalHostName` off the kernel
host name (`mdns/service.go:50-54`, issue 465) — an OS-responder fact, not an ecosystem one.

### 1.6 BLE adapter

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | BLE not installed while requested: warn "Disabling Bluetooth commissioning because BLE support is not installed", `ble = false` (`NSrv:29-34`). Adapter present but not `poweredOn`: advertisement deferred with a notice that names the remedy ("Check that Bluetooth is enabled and that this process has the permissions needed to use it."), resumed on the state change (`Bleno:369-377`, `:170-181`). Adapter index from `ble.hci.id` (`nodejs-ble/src/NodeJsBle.ts:31-36`). | **logged**; node starts IP-only |
| chip (Linux) | Adapter lookup failure → `BLE_ERROR_ADAPTER_UNAVAILABLE` (`BLE:743-747`) → "Disabling CHIPoBLE service due to error", timers kept so a returning adapter resumes (`BLE:822-836`); adapter added/removed events re-drive the state (`BLE:434-446`). The app ignores the results of the BLE configuration calls (`App:731-733`). No distinction between "no adapter" and "powered off" in the lines read. | **logged** |

**Verdict:** both degrade silently to IP-only. matter.js distinguishes *not installed* from *not powered
on*; chip does not. Ours: `bluez.ErrNoAdapter` and `bluez.ErrUnsupported` (`ble/bluez/doc.go:66-72`,
`central_linux.go:137`, `peripheral_linux.go:234`) are constructor errors the host sees; whether ours
reports the powered state was not read.

### 1.7 Clock

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | No start check, no Last Known Good Time: "TODO: implement real checks when we add 'Last known Good UTC time'" (`OpB:99-106`); details in reachability §7.3. | none |
| chip | `LastKnownGoodTime::Init`: initial value is the firmware build time; a stored value older than the build time is replaced by it and written back; the value is logged (`LKGT:88-121`). **Init failure is non-fatal by design** (`FT:1099-1103`, `LKGT:122-125`). No wall-clock plausibility check at start in the files read; the use in CASE is reachability §7.3. | logged |

**Verdict:** no reference checks the wall clock at start. A start probe is **ours alone**; chip supplies
the model for it (floor = build time, monotone persisted last-known-good). matter.js marks the gap itself
(`OpB:100`), so a persisted last-known-good time in this module would be an *Ahead of matter.js* register
row with that line as its marker and `LKGT:88-121` as the source.

### 1.8 Storage: open, lock, migration, corruption

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js lock | Directory lock by `O_EXCL` file `matter.lock` plus `matter.pid` holding "pid token" (`Lock:15-16`, `:80-106`). Held by a live other process → `StorageLockError("Storage is locked by another process (pid N)")`; by this process → "already locked by this process" (`Lock:136-140`). Stale lock (no pid file, owner gone, pid reused with another token — the Docker case) is cleaned with an info line and retried once (`Lock:117-135`, `:148-170`). A directory that does not exist yet is not locked (`Lock:84-88`). | **fatal**, with the holder's pid |
| matter.js migration | Driver change is detected from `driver.json` and migrated at open (`SSvc:237-252`), announced at notice ("Migrating … Be patient", `SSvc:738-740`). Keys that fail are **skipped with a warning** and the migration still completes — "migration had issues: n migrated, m skipped" (`SMig:155-162`, `SSvc:774-782`); then the old data is renamed into `.migrations/<namespace>-old-<kind>-<timestamp>` and the new one swapped in (`SSvc:800-808`). An exception removes the temp directory and is rethrown (`SSvc:809-816`). A driver that is not registered: warn and **no migration** (`SSvc:670-675`). | partial loss: **logged**; exception: **fatal** |
| matter.js corruption | WAL driver: unreadable snapshot → fall back to the backup, move the bad one to `snapshot.corrupt.*`, warn (`WSnap:97-126`); both unreadable → `StorageError` (`WSnap:100-107`). A malformed WAL line is skipped with a warning (`WRd:59-64`). SQLite driver: WAL journal (`nodejs/src/storage/sqlite/platform/NodeJsSqlite.ts:27`); no integrity check found by grep. | recovered: **logged**; unrecoverable: **fatal** |
| chip (Linux KVS) | INI file. Missing file → created (`CLS:70-80`). Not openable → "Failed to open config file", `CHIP_ERROR_OPEN_FAILED` (`INI:68-87`) → the app exits 1 with "Failed to init Linux App" (`App:626-635`, `:833-841`). The parse result is not checked (`INI:77`). Writes are temp file + sync + rename (`INI:89-107`). No lock, no migration, no corruption path in the lines read. | open: **fatal**; malformed content: none |

**Verdict:** matter.js is the reference here (chip's Linux KVS is an example store). Two of its
behaviours are *silent data loss by design*: skipped keys in a migration and a skipped WAL line. A startup
report that lists what a migration skipped would be better than the reference, not a divergence.

### 1.9 Fabric table load

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | `fabrics` is read and every entry built with `Fabric.create`; there is no per-fabric catch, so one unloadable fabric fails the manager's construction (`FM:79-105`). Stored labels that are too long are shortened with a warning (`FM:39-47`, `:93-101`). | **fatal** (all or nothing) |
| chip | Index unreadable → "Error loading fabric table: …, we are in a bad state!", Init returns the error (`FT:1105-1126`) → server init fails (`Srv:311-312`) → `chipDie` (`App:1030-1035`). A commit marker left by a restart inside a fail-safe deletes that fabric at boot, logged as error twice (`FT:1129-1141`, `Srv:666-679`); an unreadable marker: "hope for the best" (`FT:1142-1147`). | load: **fatal**; aborted commit: **logged**, fabric removed |

**Verdict:** both are all-or-nothing. Ours loads per fabric and continues with the ones that load
(`node/node.go:1176-1186`), returning `ErrStartIncomplete` joined with each error (`node/node.go:50-61`,
`:1494`); when none loads the node is not opened for commissioning (`:1652-1659`). That is a difference
from both references — whether it is a recorded divergence was not checked here (§7). The chip
commit-marker case ("fabric removed at boot because the last run died inside a fail-safe") is a
user-visible effect with a log-only signal; it belongs to the fabric lifecycle of reachability §2 and is
named here because it happens at start.

### 1.10 Attestation material (device side)

| Reference | Fact | Outcome |
| --- | --- | --- |
| matter.js | Without configured material the node **generates a chain itself** from the product's vendor and product id (`DC:49-64`); without product information that throws (`DC:51-53`). Configured material is checked: DAC/PAI size (`DC:95-103`), DAC VID, DAC PID and PAI VID against the product, each an `ImplementationError` (`DC:122-144`). | missing: **none** (silently self-made); mismatch: **fatal** |
| chip | The default provider answers `CHIP_ERROR_NOT_IMPLEMENTED` to everything (`DACP:31-68`); the app sets one before server init (`App:1025-1027`). **No check at start**: a missing or broken provider surfaces during commissioning as "OpCreds: Failed CertificateChainRequest" / "Failed AttestationRequest" (`OCC:1028-1029`, `:1111`). chip-tool, controller side: an empty PAA store is logged with the remedy ("No PAAs found in path … Please specify a valid path …", `Tool:77-86`), missing CD signing certificates as a warning (`Tool:201`). | device: none at start, pairing fails later; controller: **logged** |

**Verdict:** ours is stricter than both and already has the signals: no files configured → CSA test chain
(`node/attestation.go:20-26`, `:35-36`); files that do not load → `New` fails, or with
`BlockCommissioningOnError` the node starts with commissioning blocked and the error kept
(`attestation.go:37-40`, `node/node.go:609`); product mismatch as matter.js (`attestation.go:42-51`, citing
`DC`).

### 1.11 User-visible error or silent degradation — in one place

| Item | matter.js | chip |
| --- | --- | --- |
| fixed port in use | error (classified) | error (generic line) |
| no IPv6 on the host | silent (error only for a named interface) | silent (one log line) |
| multicast join failed | silent (warn) | silent (error log) |
| mDNS start failed | error to the awaiting caller | silent (log, node runs) |
| mDNS name conflict | not detected | not detected (minimal); self-healing (Avahi) |
| BLE adapter missing / off | silent (warn / notice with remedy) | silent (error log) |
| clock wrong | not detected | not detected at start |
| store locked | error with pid | no lock |
| migration partial | silent (warn + summary) | no migration |
| store corrupt | recovered silently, else error | open failure is an error; bad content undetected |
| fabric load failed | error | error; aborted commit silently removes a fabric |
| attestation material missing | silent (self-generated) | silent until pairing |

---

## 2. This module's start path — the observable signals

Read only as far as the signal names go (working tree, see the head of this note).

| Step | Signal | Where |
| --- | --- | --- |
| required ports | `ErrPortMissing` and its eight wrappers, before any socket | `bridge/bridge.go:328-369` |
| UDP bind | error `udp: listen <addr>: …` wrapped `bridge: udp: …`; **fatal** | `transport/udp/listener.go:179-182`, `bridge/bridge_lifecycle.go:222-224` |
| auto-assigned port retry | records `matter.udp.port_in_use`, `matter.tcp.port_in_use` (info) | `bridge/tcp_listen.go:99-103`, `:123-127` |
| TCP on the UDP port | error `tcp: …`; **fatal** | `bridge/tcp_listen.go:120-122` |
| serve loops end | `matter.udp.serve.exit`, `matter.tcp.serve.exit` (warn) — runtime, not start | `bridge/bridge_lifecycle.go:255`, `:271` |
| operational group join | `ErrNoMulticastInterface`, with the last errno joined | `transport/udp/multicast.go:16`, `:103-110` |
| mDNS sockets | `mdns.responder.udp4_join_failed` / `udp6_join_failed` (**debug**), `mdns.responder.no_interface` (info), error `bind udp4 and udp6 port 5353: …` only when both families fail, `mdns.responder.started{ipv4,ipv6}` | `mdns/socket.go:93-118`; the two bind errors `:598`, `:657` |
| mDNS per-interface join | `mdns.responder.joined{iface,ipv4,ipv6}` (info); a refused join only at **debug** (`mdns.responder.join_failed`) | `mdns/socket.go:271-288` |
| mDNS publish at start | `matter.mdns.publish` (warn), **non-fatal** | `bridge/bridge_lifecycle.go:320-326` |
| mDNS findings | `advertiser_failed`, `no_services`, `no_commissionable_service`, `no_subtypes`, `non_default_commissioning_port`, `no_addresses`, `container_internal_address`, `no_ipv6_address`, `interface_not_found`, `interface_filtered`, `interface_no_addresses`, `no_operational_names` | `mdns/diagnose_failure.go:13`, `mdns/diagnose.go:50-189`, `mdns/diagnose_interfaces.go:53-67`, `mdns/diagnose_browse.go:14` |
| store open | `store: create sqlite "<path>": …`, `store: open sqlite "<path>": …`, `node: open store "<path>": …` — **the path is in the error text** | `store/sqlite.go:62-81`, `node/store_path.go:18-20` |
| schema | `node: apply store schema: …`, `node: apply endpoint schema: …`; inside: `store: apply schema: …`, `store: upgrade: …` with the step (`add the vN columns`, `move the VID settings`, `inspect <table>`), `ErrForeignKeysOff` | `node/node.go:637-642`, `store/schema.go:64-70`, `:159-187`, `:200-232`, `:107` |
| contention | `busy_timeout(5000)` and immediate transactions: a second writer waits 5 s, then `SQLITE_BUSY` | `store/sqlite.go:26-41` |
| sealed store | `node: open the sealed store: …` / `controller: open the sealed store: …`, with `ErrNoSealer`, `ErrUnseal` | `node/node.go:677`, `controller/controller.go:759-762`, `store/seal.go:184-192` |
| fabrics | `fabrics.list_failed`, `case.identity.boot_load_failed` (warn), `commissioning.no_fabric_loaded` (error) → `ErrStartIncomplete` | `node/node.go:1597-1598`, `:1182-1183`, `:1656-1659`, `:50-61`, `:1494` |
| attestation | `node: attestation files: …`; record `attestation.files` (error) | `node/attestation.go:37-51`, `node/node.go:609` |
| BLE | `errNoBLE` when no peripheral is configured; `bluez.ErrNoAdapter`, `bluez.ErrUnsupported` | `bridge/ble.go:146-150`, `ble/bluez/doc.go:66-72` |
| controller | `listen` default `[::]:0`; `store.Apply` + `sqlstore.Apply` joined; CA load; `udp.New` | `controller/controller.go:516-519`, `:623-626`, `:537-539`, `:832` |
| interface changes | `internal/netwatch` compares interface descriptions (MAC and addresses) per interval; it logs nothing itself | `internal/netwatch/netwatch.go:28-35`, `:212-235` |
| frame | `Environment` has interfaces with addresses and class, `IPv6`, `Multicast`, `MDNS`, `BLE`, `Clock` ("system"/"injected"), `Hostname`, `Error`; only `KindPairing` exists | `diagreport/report.go:196-250`, `:25-27` |

Gaps the table shows (facts, the design is the concept's): (a) a refused mDNS join is a debug record, so
at the default level nothing says which interface is not served; (b) no schema version stamp or "written
by a newer release" check was found in `store/schema.go` — `Apply` is idempotent DDL, `SchemaFingerprint`
exists (`store/migrations.go:132`) but nothing read compares it at open; (c) no instance lock: two
processes on one SQLite file both open; (d) no wall-clock check; (e) the bound socket's family and the
joined groups are not in `Environment`.

---

## 3. Diagnosis catalogue

Names checked against `diagreport/code.go:13-59` of the working tree (controller codes and the
uncommitted commissionee codes of wave B): **none of the new names exists there**.
`host-no-ipv6` (`code.go:37`) and `host-no-ble` (`code.go:38`) exist as pairing codes and become shared, as
reachability §7.7 already proposes for `host-no-ipv6`. `mdns-send-failed` and `mdns-self-unresolvable` are
reachability's (§7.7, not yet in `code.go`) and are shared with it, not redefined.

Outcome column: **F** = start failed, **D** = started degraded (`ErrStartIncomplete` or a finding).

| Code | Role | Signal (unambiguous unless noted) | Out | User steps | Ambiguity |
| --- | --- | --- | --- | --- | --- |
| `port-in-use` | both | bind error is `EADDRINUSE` on a configured port (`portbind.Taken`, `bridge/tcp_listen.go:96`); matter.js's own class `NUS:57-58` | F | stop the other Matter process, or configure another port; a second instance of the same host is the usual holder | The holder is not identified. Another instance of this host, a matter.js node and a chip app all default to 5540 (`SNR:333`, `Cfg:352`). Naming the holder needs `/proc` or `ss` — a probe, optional, Linux only. |
| `listen-address-unavailable` | both | bind error `EADDRNOTAVAIL` / resolve error for a configured `Listen` | F | correct the configured address; it is not on this host (any more) | A DHCP/SLAAC address that changed looks the same as a typo. |
| `port-bind-denied` | both | bind error `EACCES` / `EPERM` | F | container or sandbox policy, privileged port | — |
| `host-no-ipv6` (shared) | both | `Environment.IPv6 == false` | D | enable IPv6 on the interface / in the container network (host networking) | Transient at boot (SLAAC not finished): recheck after `netwatch` reports a change before calling it. |
| `host-no-multicast-interface` | both | `Environment.Multicast == false`; record `mdns.responder.no_interface` | D | no interface is up, or only loopback: check the network; container without host networking | Same boot transient. |
| `multicast-join-failed` | both | every join for a family refused although multicast interfaces exist (`mdns/socket.go:598`, `:657`), or `ErrNoMulticastInterface` with an errno | D | by errno — see ambiguity | The errno decides and must be recorded: `ENODEV` (interface vanished), `EADDRINUSE` (stale membership, `mdns/socket.go:290-292`), `ENOBUFS` (membership limit), `EPERM` (policy). The trees give no mapping errno → remedy; ours alone. |
| finding `multicast-join-partial` | both | some interfaces joined, some refused (`mdns.responder.join_failed`) | D | the node is not discoverable on the named interface | Expected for some virtual interfaces (chip says so, `UEP:876-878`); a finding, never the diagnosis. |
| `mdns-port-unavailable` | both | `bind udp4 and udp6 port 5353` (`mdns/socket.go:107-109`) | D | another responder holds 5353 exclusively; run with host networking, or let that responder share the port | One family failing alone is not this code (the other serves). |
| `mdns-publish-failed` | node | `matter.mdns.publish` at start (`bridge/bridge_lifecycle.go:320-326`), `advertiser_failed` later | D | per cause in the error | Collective: the error text decides; anything not matched above ends here. |
| `mdns-send-failed`, `mdns-self-unresolvable` (shared) | both | reachability §7.4, §7.7 | D | as there | as there |
| `mdns-name-conflict` | node | **only by probe** (§4): a query for our own host or instance name is answered from another host with *different* rdata | D | another device claims the same name — with MAC-derived names that means a cloned MAC (VM/container image) or two instances sharing one store | Answers with **identical** rdata from a foreign source are a reflector repeating our own record (not in the trees; inference) and must not raise the code. Neither reference detects this at all (§1.5). |
| `interface-not-found`, `interface-filtered`, `interface-no-addresses` | both | the existing findings, renamed to the hyphen form (`mdns/diagnose_interfaces.go:53-67`) | D | correct the allow-list | — |
| finding `container-network` | both | `container_internal_address` (`mdns/diagnose.go:175`) | D | host networking / macvlan | The heuristic's range is ours (`mdns/diagnose.go:205-212`). |
| `store-open-failed` | both | `create sqlite` / `open sqlite` / `open store` with an `fs` error | F | path, permissions, read-only file system, disk full — by errno | — |
| `store-locked` | both | `SQLITE_BUSY` from `Apply` after the 5 s busy timeout | F | another process has the database open: a second instance, a backup, a `sqlite3` shell | **Weak signal.** Without an instance lock two instances usually both start and only collide later; matter.js detects this at open and names the pid (`Lock:136-140`). An unambiguous `store-in-use-by-other-instance` needs a lock of ours — a decision, see §6. |
| `store-migration-failed` | both | `store: upgrade: <step>: …` or `apply schema` with an error that is neither busy nor corrupt | F | do not delete the store; restore the snapshot taken before the update; report with the step name | The step name is the evidence; no user remedy beyond restore. Responsibility: module. |
| `store-schema-newer` | both | **no signal today** (§2 gap b) | F | a downgrade: run the newer release, or restore the older snapshot | Needs a version stamp; until then a downgrade shows up as an arbitrary SQL error inside `store-migration-failed` or not at all. |
| `store-corrupt` | both | SQLite result `SQLITE_CORRUPT` / `SQLITE_NOTADB` from the first statements; optionally the probe `PRAGMA quick_check` | F | restore a snapshot; the fabrics in a corrupt store are lost otherwise and every ecosystem must re-pair | A truncated file and a foreign file both report `NOTADB`. matter.js recovers from its backup snapshot by itself (`WSnap:116-126`); ours has no automatic fallback in the files read. |
| `store-foreign-keys-off` | both | `ErrForeignKeysOff` (`store/schema.go:107`) | F | host wiring: open the handle with `foreign_keys(1)` | Responsibility is the embedding host, for which `code.go:66-81` has no value (§6). |
| `store-seal-key-missing`, `store-seal-key-mismatch` | both | `ErrNoSealer`, `ErrUnseal` (`store/seal.go:184-192`) | F | supply the key the store was sealed with; without it the credentials are not recoverable | — |
| `fabric-load-failed` | node | `case.identity.boot_load_failed` per fabric; evidence: fabric index, vendor, n of m | D | that ecosystem shows the node offline: remove it there and pair again; the others are unaffected | Cause (corrupt row, seal, missing key) is in the wrapped error, not in the code. |
| `fabric-load-failed-all` | node | `commissioning.no_fabric_loaded` (`node/node.go:1656-1659`) | D | restore a snapshot; otherwise factory reset and re-pair everywhere | Distinct from the above because the node also refuses commissioning. |
| `host-wiring-incomplete` | node | `ErrPortMissing` (`bridge/bridge.go:328`) | F | none for a user; the host's developer attaches the named port | Same responsibility question. |
| `attestation-files-invalid` | node | `node: attestation files: …` from the load (`node/attestation.go:33-40`) | F or D (`BlockCommissioningOnError`) | check the configured DAC, key, PAI and CD files | — |
| `attestation-product-mismatch` | node | the same from `validateProduct` (`node/attestation.go:42-49`; matter.js `DC:122-144`) | F or D | the chain belongs to another VID/PID than the configured product | — |
| finding `attestation-test-chain` | node | no files configured → CSA test chain (`node/attestation.go:35-36`) | — | expected for an uncertified device; ecosystems show it as a test device | The controller-side pairing code `attestation-test-device` (`code.go:20`) is the other end of this fact; do not reuse that name here — it is a diagnosis of an attempt, this is a property of the node. |
| `host-no-ble` (shared) | both | BLE configured and `bluez.ErrNoAdapter` / `ErrUnsupported` | D | plug in or pass through an adapter; name the right `hciN` | — |
| `ble-adapter-off` | both | adapter exists, not powered — **signal not verified in ours** | D | switch Bluetooth on; grant the process access (matter.js's own wording, `Bleno:374`) | chip cannot tell this from no adapter (`BLE:743-747`); if ours cannot either, fold into `host-no-ble`. |
| finding `clock-implausible` (shared, reachability §7.7) | both | wall clock earlier than the module's release time — unambiguous ("clock unset") | D | set the clock / enable NTP; an RTC-less host that started before the network | A clock in the *future*, or behind the last persisted time, is not decidable from one host: either the old value or the new one is wrong. Only "before the release" is certain. Why it is a finding and not a diagnosis: reachability §7.3. |
| finding `dcl-unreachable` | controller | probe of §I.4 | D | internet access / proxy; pairing still works with test or cached material | Not in the trees read (§7). |
| `start-incomplete` | both | `ErrStartIncomplete` with nothing above matching | D | report | Collective, like `internal`. |

A brief's `clock-unset` is `clock-implausible` with the "before release" evidence; a separate code would
split one fact. A brief's `no-ipv6` is the shared `host-no-ipv6`; `ble-adapter-missing` is the shared
`host-no-ble`; `attestation-material-missing` does not occur in ours — missing material is the test chain
by design (finding), *invalid* material is the diagnosis.

Order of evaluation when several hold: store codes first (nothing else can be trusted without the store),
then bind, then interface/IPv6/multicast, then mDNS, then fabrics, attestation, BLE, clock.

---

## 4. Probes at start (§I.4)

Reachability §4 covers: multicast loopback and self-query (ours alone; matter.js's per-interface send
reach is the reference-backed part), IPv6 addresses and routes, and names port binding, clock and DCL as
`startup`'s. Added here:

| Probe | Reference | Verdict |
| --- | --- | --- |
| Port binding | Is the start itself in all three stacks (§1.4); nothing probes beforehand. | record the bound address, family, port and whether it was the configured one; no separate probe. |
| IPv4 reaches the one socket | Both references open IPv4 separately (§1.4); ours relies on the dual-stack socket. | record `bindv6only` / the socket's v6-only state; **ours alone**. |
| Name conflict by self-query | none (§1.5). | **ours alone**; compare rdata, ignore identical answers. |
| Store `quick_check` | none; matter.js recovers reactively (§1.8). | **ours alone**; on demand rather than at every start (cost grows with the file). |
| Instance lock | matter.js (`Lock:108-141`), including stale-lock reasons. | reference-backed; not in ours today. |
| Clock floor | chip's model (`LKGT:92-121`). | **ours alone** as a start check; "before release" only. |
| DCL reachability | not read. | no statement. |

---

## 5. Secrets and identifiers of this kind — Public variant

Reachability §5 holds for addresses, host names, MACs, node and fabric ids. New with `startup`:

| Field | Why sensitive | Public variant |
| --- | --- | --- |
| Store path, attestation file paths, snapshot paths | user name and directory layout (`/home/<user>/…`); **they are inside error strings** (`store: open sqlite %q`, `store/sqlite.go:66`, `:79`; `node/store_path.go:20`) | never as text: a typed attribute replaced by a token, keeping the base name's extension and whether the path is absolute; the error keeps its class and errno. A regex over the message is the fallback, not the mechanism (concept §D.3). |
| Store file names and companions (`-wal`, `-shm`, `store/snapshot.go:19-23`) | host-chosen, may carry an installation name | token; sizes, modes and "exists" kept — those are the diagnosis. |
| Holder of a port or lock (pid, process name, command line) | process list of the host | pid dropped; a class kept ("same binary" / "other"). matter.js prints the pid (`Lock:139`). |
| Host name | user-chosen or MAC-derived | dropped today (`diagreport/redact.go:109`); keep the *kind* (OS name / MAC-derived), which §1.5 needs. |
| MAC | hardware identity | dropped today (`redact.go:111`). |
| **Interface names** | `enx<mac>` / `wlx<mac>` embed the MAC; Windows and macOS friendly names are user text | **kept today** — `redact.go:110-113` clears the MAC and the addresses, not `Name`. Verdict: keep kernel-style names (`eth0`, `wlan0`, `enp3s0`, `en0`, `docker0`, `br-…` shortened to its prefix) because the kind is the evidence for the container finding; tokenise a name that contains 12 hex digits in a row or is not `[a-z0-9.-]+`. |
| Interface index, flags, MTU, address classes, joined groups (`ff02::fb`, `224.0.0.251`, the group addresses of §1.3) | not identifying — but a per-group Matter multicast address encodes fabric id and group id (`Srv:843-845`) | well-known groups kept; per-group addresses hashed like a fabric id. |
| Ports, socket family, errno, SQLite result codes, migration step names, schema fingerprint | not identifying | keep. |
| Fabric index, vendor id, n-of-m loaded | not identifying | keep; node and fabric ids hashed (reachability §5). |
| DAC/PAI subject, serial, key ids; CD | concept §D.3 already: serials and key ids replaced, VID/PID kept | as §D.3; never the DAC private key, in no variant — only "loaded / not loaded". |
| Seal key, `SettingICDKey`, CA key | secrets | never in any variant; only "sealer present", `ErrUnseal` yes/no. |
| BLE adapter name (`hci0`) and address | address is a MAC | name kept, address dropped (§D.3). |
| Clock values | not identifying; the offset is the evidence | keep, UTC. |
| Environment variables, command line, working directory | may hold paths and secrets | not recorded at all. |

---

## 6. Verdicts in one place, and what is open

1. Neither reference has a start self-test. Each has start *failures* (bind, store open/lock, fabric load)
   and a larger set of *log-only degradations* (§1.11). The report's value is the second set.
2. Reference-backed signals to mirror as recorded facts: matter.js's bind error classes (`NUS:51-65`),
   the lock holder and stale-lock reason (`Lock:117-140`), the migration summary with skipped keys
   (`SSvc:774-782`), BLE "not installed" vs "not powered on" (`NSrv:29-34`, `Bleno:369-377`); chip's
   per-interface join results (`UEP:879-887`, `MM:219-231`), Last Known Good Time (`LKGT:88-121`), the
   aborted-commit fabric removal (`FT:1129-1141`).
3. Ours alone (no reference does it): `host-no-ipv6` as a start check, every multicast-join diagnosis,
   `mdns-name-conflict`, `store-corrupt` by probe, the clock floor, the interface-name policy.
4. Not derivable today, so not to be promised: `mdns-name-conflict` without the probe; `store-locked` as
   "second instance" without a lock; `store-schema-newer` without a version stamp; `ble-adapter-off`
   until the signal is confirmed.
5. Ecosystem specifics: **none** in the trees for this kind. The only platform fact is macOS's Bonjour
   rename (`mdns/service.go:50-54`).

Open, for the coordinator (not decided here):

- `Responsibility` has no value for the embedding host (`code.go:66-81`); `store-foreign-keys-off` and
  `host-wiring-incomplete` have no user step. `module` is wrong for them (the report would be filed in
  the wrong repository — the concept's own argument for `command`).
- Instance lock and schema version stamp: both would turn a weak signal into an unambiguous code; the lock
  is matter.js parity (`Lock`), the stamp is ours.
- One dual-stack socket against the references' two (§1.4): parity register question, raised by this read,
  not judged.
- Per-fabric load with a degraded start against all-or-nothing in both references (§1.9): check
  `notes/parity/by_design.md` for an existing row.
- A persisted last-known-good time would be an *Ahead of matter.js* row (marker `OpB:100`).
- `by_design` candidates if implemented: none forced by this note; the join diagnoses and probes add
  behaviour the references lack without changing wire behaviour.

---

## 7. Not read

matter.js: `MdnsSocket.ts` beyond reachability §7.4; `MdnsServer.ts` beyond the host-name lines;
`AttestationCertificateManager.ts` (what the self-generated chain is — hence "generates a chain itself",
not "test chain"); `ServerNode.ts` and how a construction failure reaches the embedder; `NodeJsBle.ts`
body, noble (central side); `SqliteStorageDriver.ts` body; `WalStorageDriver.ts`; `JsonFileStorageDriver`
/ `FileStorageDriver`; `ClientNetworkRuntime.ts` (the controller's start); `Time.ts`; anything on network
change after start.

chip: `PlatformManagerImpl`, `ConnectivityManagerImpl`, `ConfigurationManagerImpl`, `PosixConfig.cpp`
(only `CHIPLinuxStorage*.cpp` of the Linux store); `KeyValueStoreManagerImpl.cpp`; the real-time clock
source and `TimeSynchronization`; `BluezObjectManager.cpp`, `BluezEndpoint.cpp` bodies; `Advertiser`
beyond the cited lines; `AddressPolicy_LibNlImpl.cpp` beyond the grep hit; the DCL client; non-Linux
platforms; `ExamplePersistentStorage.cpp`; `CHIPDeviceControllerFactory.cpp` beyond the port lines;
`CASESession.cpp` (clock use is cited from reachability §7.3, not re-read).

Ours: `bridge/group_messaging.go` (how a group join failure is logged at start), `portbind`, `store/seal.go`
and `store/snapshot.go` bodies, `endpoint/sqlitestore/sqlitestore.go` body, `ble/bluez` beyond the
sentinels, `ble/esphome`, `wifi/wpasupplicant`, `controller/controller.go` beyond `New`'s opening and
`openState`, `mdns/interface_filter.go`, `mdns/hold.go`, `notes/parity/by_design.md` (no check whether §1.4
and §1.9 are recorded divergences), `diagreport/classify*.go`, `render.go`, `fit.go`.

PR-B and later waves move `diagreport/code.go` again — re-check the names of §3 when they land.
