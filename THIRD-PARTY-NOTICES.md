# Third-Party Notices

go-fabric is licensed under the Apache License 2.0 (see [`LICENSE`](./LICENSE)
and [`NOTICE`](./NOTICE); `v0.4.0` and earlier were MIT). On the Matter side it
follows `matter.js` as its reference implementation, and it depends on a
small set of Go modules. Of matter.js's files the tree holds eleven test
fixtures, in `thread/otbr/otbrtest/fixtures.go`, and no other. The parts
derived from matter.js, from connectedhomeip, from matterjs-server and from
zigbee-herdsman-converters are listed under their headings below; the Go files
that mirror or port one of them cite the upstream file and function in a
file-top or inline comment, so the provenance stays auditable.

This file records the upstream projects, their licenses, and the verbatim
copyright notices they carry, so that the people behind them are credited and
the license obligations travel with any redistribution.

Full license texts referenced below live under [`licenses/`](./licenses/):
[`MIT.txt`](./licenses/MIT.txt), [`Apache-2.0.txt`](./licenses/Apache-2.0.txt),
[`LICENSE-filippo.io-nistec.txt`](./licenses/LICENSE-filippo.io-nistec.txt)
and [`LICENSE-zigbee-herdsman-converters.txt`](./licenses/LICENSE-zigbee-herdsman-converters.txt),
alongside the reproduced upstream
[`NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt) and
[`NOTICE-connectedhomeip.txt`](./licenses/NOTICE-connectedhomeip.txt).

---

## The Matter-side gold standard

### matter.js — Apache-2.0

matter.js is the reference implementation this module follows
([`docs/why-go-fabric.md`](./docs/why-go-fabric.md)). Derived from it:

- **Extracted:** the Matter data model (cluster and device-type definitions,
  ids, revisions, conformance, constraints, defaults, access), embedded as
  `parity/schema.json`; `schema/`, `cluster/spec/` and `device/` are
  generated from it.
- **Mirrored:** behaviour, defaults, status codes and wire shape; the Go
  files cite the matter.js `path:function` they mirror.
- **Ported:** matter.js's tests, by meaning, in the `*parity_matterjs_test.go`
  files; and several packages that are ports of named matter.js files,
  function by function, with matter.js's comment sentences carried over where
  they explain the same step. Each such package names its matter.js source in
  its package doc or file comments.
- **Test keys and certificates:** `secure/attestation/testpaa.go` holds the
  two test PAAs of
  `packages/protocol/src/certificate/ChipPAAuthorities.ts`, which takes them
  from connectedhomeip (see its test vectors below). They reach every build
  that imports `secure/attestation`.

- Source: <https://github.com/matter-js/matter.js>
- Copyright: Copyright 2022-2026 Matter.js Authors (`LICENSE:189`). Two of the
  ported files carry "Copyright 2022-2023 Project CHIP Authors" in their
  header: `packages/protocol/src/session/GroupSession.ts` (parts of it in
  `groups/`) and `packages/protocol/test/groups/FabricGroupsManagerTest.ts`
  (in `groups/fabric_groups_manager_parity_matterjs_test.go`).
  The project began under the Connectivity Standards Alliance organisation
  (`project-chip`, which still redirects) and now lives in its own
  `matter-js` organisation, self-described as an unofficial implementation
  of the Matter protocol. It is not a CSA project and is not certified.
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
- Upstream `NOTICE`, reproduced verbatim as required by its own final line:
  [`licenses/NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt).
- No other file of matter.js is reproduced than the eleven test fixtures
  named below this list. What does ship inside every binary
  built from this module is the parity schema snapshot — the matter.js
  element model extracted at the pinned commit — embedded from
  `parity/schema.json` (3,893,995 bytes) by the `//go:embed` in
  `parity/parity.go`.

`thread/otbr/otbrtest/fixtures.go` holds the eleven recorded border router
responses of matter.js
`packages/thread-br-client/test/fixtures/otbr-rest/` at commit `862ad75f`
(Apache-2.0); the file names its source. They are test data in a public
package and reach a build that imports `thread/otbr/otbrtest`.

### connectedhomeip — Apache-2.0

connectedhomeip is the CSA's reference implementation. It decides where
matter.js leaves a behaviour open. Derived from it:

- **Ported:** the joint commissioning code — `client/jcm`
  (`src/credentials/jcm`) and `controller/commissioner/jcm.go`
  (`src/controller/jcm`), "Copyright (c) 2025 Project CHIP Authors". Both
  reach a build that imports them.
- **Ported, transcribed rule by rule:**

  | File | Source | Its copyright years |
  | --- | --- | --- |
  | `cluster/energy/devicemanagement.go` | `src/app/clusters/device-energy-management-server/DeviceEnergyManagementCluster.cpp` | 2023-2025 |
  | | `examples/energy-management/device-energy-management/src/DeviceEnergyManagementDelegateImpl.cpp` | 2023-2024 |
  | `cluster/energy/evse.go` | `src/app/clusters/energy-evse-server/EnergyEvseCluster.cpp` | 2023 |
  | | `src/app/clusters/energy-evse-server/Constants.h` | 2026 |
  | | `examples/evse-app/evse-common/include/EvseTargetsConfig.h` | 2025 |
  | | `examples/evse-app/evse-common/src/EnergyEvseDelegateImpl.cpp` | 2023-2024 |
  | | `examples/evse-app/evse-common/src/EnergyEvseTargetsStore.cpp` | 2024 |
  | `cluster/core/diagnostic_logs.go` | `src/app/clusters/diagnostic-logs-server/DiagnosticLogsCluster.cpp` | 2025 |
  | | `src/app/clusters/diagnostic-logs-server/BDXDiagnosticLogsProvider.cpp` | 2023 |
  | `examples/reference-bridge/fleet_energy.go` | `examples/water-heater-app/water-heater-common/src/WaterHeaterDelegateImpl.cpp`, `WaterHeaterManufacturer.cpp` | 2024 |
  | | `examples/energy-gateway-app/meter-identification/src/MeterIdentificationEventTriggers.cpp` | 2025 |
  | `examples/reference-bridge/fleet_evse.go` | `examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp` | 2023-2024 |
  | | `examples/evse-app/evse-common/src/EnergyEvseEventTriggers.cpp`, `examples/energy-management/energy-management-triggers/DEMTestEventTriggers.cpp` | 2024 |

- **Ported tests:** unit tests and cases of connectedhomeip in the
  `*_chip_test.go` files (`client/jcm`, `controller/commissioner`, `device`
  and the packages under `cluster/`), in `im/invoke_parity_test.go`,
  `im/read_parity_test.go` and `im/write_parity_test.go`, and in
  `store/fabric_parity_test.go`; each names its source.
- **Mirrored:** the behaviour of cluster servers matter.js serves without
  logic of its own, and tool and controller behaviour; the Go files cite the
  connectedhomeip file and lines.
- **Test vectors:** see below.

- Source: <https://github.com/project-chip/connectedhomeip>
- Copyright: "Copyright (c) <years> Project CHIP Authors", as the headers of
  its source files state it: the years above, 2021, 2022, 2025 or 2026 for the
  sources of the ported tests (`src/app/server/tests/TestJointFabricDatastore.cpp`
  carries no such line); its `LICENSE` names no holder.
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
- Upstream `NOTICE`, reproduced verbatim (commit `043d5633`) as required by
  its own final line:
  [`licenses/NOTICE-connectedhomeip.txt`](./licenses/NOTICE-connectedhomeip.txt).

`controller/attestation/testdata/chip-commissioner-dut/vectors.json` holds
connectedhomeip's commissioner DUT attestation vectors
(`credentials/development/commissioner_dut/*/test_case_vector.json`), the
`TestCredentials-FFF1-8001.json` credentials and the CD certificates of
`credentials/development/cd-certs` at commit `043d5633` (Apache-2.0), as
hex; the file names its source. They are test data only and reach no
build of a consumer.

Test vectors of connectedhomeip at commit `043d5633` also stand in these
tests, each of which names the file; they reach no build of a consumer:

| Source | Its copyright years | Used in |
| --- | --- | --- |
| `src/protocols/secure_channel/tests/CheckIn_Message_test_vectors.h` | 2023 | `icd`, `icd/checkin`, `controller/client` |
| `src/protocols/secure_channel/tests/TestCASESession.cpp` | 2021 | `secure/sigma` |
| `src/crypto/tests/TestChipCryptoPAL.cpp` | 2020-2023 | `secure/sigma`, `groups`, `bridge`, `controller`, `controller/attestation`, `mdns`, `notes/parity/matter` |
| `src/transport/tests/TestCryptoContext.cpp` | 2022 | `secure/channel` |
| `src/transport/tests/TestSessionManagerDispatch.cpp` | 2020-2021 | `secure/channel`, `transport/message`, `groups` |
| `src/controller/java/tests/matter/tlv/TlvReadWriteTest.kt` | 2023; also "Copyright (c) 2019-2023 Google LLC." | `tlv`, `conformance` |
| `credentials/test/attestation`, `credentials/test/certification-declaration`, `credentials/development/cd-certs` | none stated | `controller/attestation`, `controller/dcl`, `controller/dcl/snapshot` |

`secure/attestation/testpaa.go` holds connectedhomeip's test attestation
material, unchanged: the keys and certificates of the two test PAAs
(`src/credentials/tests/CHIPAttCert_test_vectors.cpp`, "Copyright (c) 2021-2023
Project CHIP Authors", taken over through matter.js) and the key and subject
key identifier of the test Certification Declaration signer
(`credentials/test/certification-declaration/Chip-Test-CD-Signing-Key.pem` and
`Chip-Test-CD-Signing-Cert.pem`, commit `043d5633`). The file is not test code:
it reaches every build that imports `secure/attestation`.

The CHIP data model cross-check (`internal/chipdm`,
[ADR 0015](./docs/adr/0015-chip-data-model-read-at-run-time.md)) reads
connectedhomeip's spec-derived data model, `data_model/<version>/`, from a
checkout at test time. No file of it and nothing derived from it is in this
tree or in any binary built from this module: the XML files carry a
Connectivity Standards Alliance notice that forbids publishing them or
creating derivative works from them. The XML fixtures in
`internal/chipdm/*_test.go` are written for those tests and reproduce no
CSA document.

### CSA Distributed Compliance Ledger — public root certificates

`controller/dcl/snapshot/data/` holds the production Product Attestation
Authority certificates and Certification Declaration signer certificates of
the CSA Distributed Compliance Ledger (`https://on.dcl.csa-iot.org`), as DER
files with a `SOURCE` file naming the ledger, the fetch time and the SHA-256
of every file; they are embedded in every binary that imports
`controller/dcl/snapshot` (and so `controller`, whose `ProductionTrust` loads
them). They are public root certificates whose
publication the Matter PKI Certificate Policy requires (§2.2, Table 5: PAA
certificates — Public; §4.4.2: "published in a publicly available
repository"),
<https://csa-iot.org/wp-content/uploads/2024/02/pki-certificate-policy-2025.pdf>.
connectedhomeip (Apache-2.0) commits the same certificates under
`credentials/production/`. Revocation information is not redistributed: the
CRL check stays online. The same directory holds `vendors.json`, the
ledger's public vendor records (id, name, company names, landing page,
creator address), fetched from the ledger's `/dcl/vendorinfo/vendors`.

### matterjs-server — Apache-2.0

Derived from it, at commit `0bd06f2`:

- **Ported:** `controller/topology` (its `NetworkTopologyService` and the
  derivation its dashboard shares, `packages/ws-client/src/topology`) and
  `controller/camera` (its stream management,
  `packages/ws-controller/src/camera`). Both reach a build that imports them.
- **Ported tests:** in `controller/camera` the
  `*_parity_matterjsserver_test.go` files, `device_fabrictest_internal_test.go`
  and `manager_fixtures_internal_test.go`; in `controller/topology`
  `build_internal_test.go` and `service_internal_test.go`. Each names its
  source.

- Source: <https://github.com/matter-js/matterjs-server>
- Copyright: Copyright 2025-2026 Open Home Foundation (`LICENSE:189`).
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
  The project has no `NOTICE` file at that commit.

`controller/client/testdata/compat/` holds JSON examples from the
documentation of matterjs-server (`docs/websockets_api.md`,
<https://github.com/matter-js/matterjs-server>, Apache-2.0, commit
`a7922e85f4b94a5db94a1dbee1a02c685c2ec71d`), which the JSON value route's
tests round-trip; the directory's README names the source. They are test
data only and reach no build of a consumer.

### zigbee-herdsman-converters — MIT

`cluster/spec/colorcontrol/kelvin_to_xy.go` holds the colour-temperature table
matter.js takes from this project's `src/lib/kelvinToXy.ts` and names as its
source.

- Source: <https://github.com/Koenkk/zigbee-herdsman-converters>
- Copyright: Copyright (c) 2018 Koen Kanters
- License: MIT, reproduced in
  [`licenses/LICENSE-zigbee-herdsman-converters.txt`](./licenses/LICENSE-zigbee-herdsman-converters.txt).

---

## Go module dependencies

The dependency graph is entirely permissive (MIT / BSD-3-Clause); there is no
copyleft (GPL / LGPL / MPL / AGPL) module in the build. Each license family
below was read from the module's own `LICENSE` file in the module cache, and
each copyright line is quoted verbatim from it.

### Linked into a build that imports this module

Measured with `go list -deps` over every package outside `script/`,
`internal/` and `examples/`, as the union over linux (amd64, arm64, arm,
386), darwin (arm64, amd64) and windows (amd64) with `CGO_ENABLED=0`
(`script/docscheck`, `TestNoticesListEveryLinkedModule`). The set differs
by platform: a linux build does not link `github.com/mattn/go-isatty` and
`github.com/ncruces/go-strftime`, a windows build does not link
`github.com/google/uuid`. The first four are the direct runtime
dependencies in `go.mod`; the rest are reached through them. `modernc.org/sqlite` is the pure-Go SQLite driver:
`store.OpenSQLite` (`store/sqlite.go`) imports it, and the node
(`node.StorePath`) and the controller (`controller.OpenDB`) open their
databases with it, so a build that imports `node` or `controller` links it
and the modules it depends on.

| Module | License |
| --- | --- |
| `filippo.io/nistec` | BSD-3-Clause |
| `github.com/miekg/dns` | BSD-3-Clause |
| `golang.org/x/net` | BSD-3-Clause |
| `modernc.org/sqlite` | BSD-3-Clause |
| `golang.org/x/sys` | BSD-3-Clause |
| `modernc.org/libc` | BSD-3-Clause |
| `modernc.org/mathutil` | BSD-3-Clause |
| `modernc.org/memory` | BSD-3-Clause |
| `github.com/dustin/go-humanize` | MIT |
| `github.com/google/uuid` | BSD-3-Clause |
| `github.com/mattn/go-isatty` | MIT |
| `github.com/ncruces/go-strftime` | MIT |
| `github.com/remyoudompheng/bigfft` | BSD-3-Clause |

### Developer tools (the guards under `script/`, never in a consumer's build)

`golang.org/x/tools` is the reachability guard's analysis library;
`golang.org/x/exp` provides `cmd/apidiff`, the API-break guard's
comparison (`make apidiff`), declared as a tool dependency in `go.mod`.
Neither is imported by a package outside `script/`.

| Module | License |
| --- | --- |
| `golang.org/x/tools` | BSD-3-Clause ("Copyright 2009 The Go Authors.") |
| `golang.org/x/exp` | BSD-3-Clause ("Copyright 2009 The Go Authors.") |
| `golang.org/x/mod`, `golang.org/x/sync` | BSD-3-Clause (their dependencies) |

To regenerate an exhaustive, machine-verified list, run a tool such as
`go-licenses report ./...` against the module graph.

### Verbatim copyright notices

```
filippo.io/nistec                  Copyright 2009 The Go Authors.
github.com/dustin/go-humanize      Copyright (c) 2005-2008  Dustin Sallings <dustin@spy.net>
github.com/google/uuid             Copyright (c) 2009,2014 Google Inc. All rights reserved.
github.com/mattn/go-isatty         Copyright (c) Yasuhiro MATSUMOTO <mattn.jp@gmail.com>
github.com/miekg/dns               Copyright (c) 2009, The Go Authors. Extensions copyright (c) 2011, Miek Gieben.
github.com/ncruces/go-strftime     Copyright (c) 2022 Nuno Cruces
github.com/remyoudompheng/bigfft   Copyright (c) 2012 The Go Authors. All rights reserved.
golang.org/x/net                   Copyright 2009 The Go Authors.
golang.org/x/sys                   Copyright 2009 The Go Authors.
modernc.org/libc                   Copyright (c) 2017 The Libc Authors. All rights reserved.
modernc.org/mathutil               Copyright (c) 2014 The mathutil Authors. All rights reserved.
modernc.org/memory                 Copyright (c) 2017 The Memory Authors. All rights reserved.
modernc.org/sqlite                 Copyright (c) 2017 The Sqlite Authors. All rights reserved.
```

One of these carries a per-module notice obligation and is therefore recorded
in full below.

### filippo.io/nistec — BSD-3-Clause

An exported build of the standard library's internal NIST P-curve
implementation. Linked into the binary and used for the P-256 point arithmetic
of the Matter SPAKE2+ handshake (`secure/spake2/spake2.go`); the stdlib
exposes no public API for the operations that handshake needs.

- Source: <https://filippo.io/nistec>
- Copyright notice (verbatim from upstream `LICENSE`):

  ```
  Copyright 2009 The Go Authors.
  ```

- License: BSD-3-Clause — the upstream text is reproduced at
  [`licenses/LICENSE-filippo.io-nistec.txt`](./licenses/LICENSE-filippo.io-nistec.txt),
  and its third clause names Google LLC and its contributors.
