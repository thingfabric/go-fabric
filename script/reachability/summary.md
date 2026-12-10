# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
<<<<<<< HEAD
Entry points: 11465 across 313 test packages, and 395 package initializers.
=======
Entry points: 11463 across 313 test packages, and 395 package initializers.
>>>>>>> 76751379f (Snapshots follow the rebase onto main)

## Overview

| Metric | Count |
|---|---|
| Total exported | 27776 |
| Reached by a test | 21367 |
| Whitelisted | 6390 |
| **Unreached** | **19** |

## Top-20 packages by unreached exported identifiers

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 4 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| controller/client | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |

## First 50 unreached functions and methods

| Package | Identifier | File | Line |
|---|---|---|---|
| bdx | ServerSession.InitType | bdx/responder.go | 572 |
| bdx | ServerSession.Scope | bdx/responder.go | 566 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 3735 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 261 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 741 |
| cluster/jointfabric | Datastore.ForceAddNodeKeySetEntry | cluster/jointfabric/datastore_ops.go | 1055 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 654 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 755 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 661 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 415 |
| controller/client | ICDClient.OnRegistered | controller/client/icd.go | 395 |
| icd | ModeState.IsActive | icd/mode.go | 94 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 256 |
| icd | Registrations.Clear | icd/registrations.go | 84 |
| node | ICD.OnModeChangeAsync | node/icd.go | 320 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 203 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 173 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 169 |
| transport/tcp | Dialer.OnPanicRecovered | transport/tcp/dialer.go | 36 |

## Full by-package breakdown

| Package | Funcs | Types | Other |
|---|---|---|---|
| cluster/jointfabric | 4 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| controller/client | 2 | 0 | 0 |
| bridge | 1 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |
