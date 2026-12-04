# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
Entry points: 11056 across 296 test packages, and 376 package initializers.

## Overview

| Metric | Count |
|---|---|
| Total exported | 28448 |
| Reached by a test | 22011 |
| Whitelisted | 6417 |
| **Unreached** | **20** |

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
| cluster/measurement | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |

## First 50 unreached functions and methods

| Package | Identifier | File | Line |
|---|---|---|---|
| bdx | ServerSession.InitType | bdx/responder.go | 571 |
| bdx | ServerSession.Scope | bdx/responder.go | 565 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 3357 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 254 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 768 |
| cluster/jointfabric | Datastore.ForceAddNodeKeySetEntry | cluster/jointfabric/datastore_ops.go | 1042 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 673 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 774 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 680 |
| cluster/measurement | HeldBooleanState.Set | cluster/measurement/booleanstate_held.go | 60 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 405 |
| controller/client | ICDClient.OnRegistered | controller/client/icd.go | 391 |
| icd | ModeState.IsActive | icd/mode.go | 94 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 255 |
| icd | Registrations.Clear | icd/registrations.go | 82 |
| node | ICD.OnModeChangeAsync | node/icd.go | 319 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 200 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 170 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 176 |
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
| cluster/measurement | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |
