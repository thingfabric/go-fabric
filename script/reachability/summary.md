# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
Entry points: 14382 across 374 test packages, and 470 package initializers.

## Overview

| Metric | Count |
|---|---|
| Total exported | 31675 |
| Reached by a test | 23762 |
| Whitelisted | 7896 |
| **Unreached** | **17** |

## Top-20 packages by unreached exported identifiers

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 3 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| controller/client | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |

## First 50 unreached functions and methods

| Package | Identifier | File | Line |
|---|---|---|---|
| bdx | ServerSession.InitType | bdx/responder.go | 663 |
| bdx | ServerSession.Scope | bdx/responder.go | 657 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 1352 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 337 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 762 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 640 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 741 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 647 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 443 |
| icd | ModeState.Close | icd/mode.go | 125 |
| icd | ModeState.IsActive | icd/mode.go | 96 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 246 |
| node | ICD.OnModeChangeAsync | node/icd.go | 341 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 231 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 200 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 154 |
| transport/tcp | Dialer.OnPanicRecovered | transport/tcp/dialer.go | 36 |

## Full by-package breakdown

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 3 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| controller/client | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |
