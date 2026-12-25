# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
Entry points: 13056 across 342 test packages, and 431 package initializers.

## Overview

| Metric | Count |
|---|---|
| Total exported | 30181 |
| Reached by a test | 22921 |
| Whitelisted | 7244 |
| **Unreached** | **16** |

## Top-20 packages by unreached exported identifiers

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| icd | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| controller/client | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |

## First 50 unreached functions and methods

| Package | Identifier | File | Line |
|---|---|---|---|
| bdx | ServerSession.InitType | bdx/responder.go | 656 |
| bdx | ServerSession.Scope | bdx/responder.go | 650 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 1275 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 320 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 731 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 612 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 713 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 619 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 440 |
| icd | ModeState.IsActive | icd/mode.go | 96 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 246 |
| node | ICD.OnModeChangeAsync | node/icd.go | 332 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 230 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 199 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 154 |
| transport/tcp | Dialer.OnPanicRecovered | transport/tcp/dialer.go | 36 |

## Full by-package breakdown

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| icd | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| controller/client | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |
