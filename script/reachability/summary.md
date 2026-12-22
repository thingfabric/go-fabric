# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
Entry points: 12585 across 333 test packages, and 421 package initializers.

## Overview

| Metric | Count |
|---|---|
| Total exported | 29803 |
| Reached by a test | 22820 |
| Whitelisted | 6963 |
| **Unreached** | **20** |

## Top-20 packages by unreached exported identifiers

| Package | Funcs | Types | Other |
|---|---|---|---|
| bridge | 3 | 0 | 0 |
| cluster/jointfabric | 3 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| controller/client | 2 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |

## First 50 unreached functions and methods

| Package | Identifier | File | Line |
|---|---|---|---|
| bdx | ServerSession.InitType | bdx/responder.go | 669 |
| bdx | ServerSession.Scope | bdx/responder.go | 663 |
| bridge | Bridge.Codec | bridge/codec.go | 24 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 1294 |
| bridge | Bridge.ElementQualities | bridge/element_qualities.go | 54 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 320 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 739 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 615 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 716 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 622 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 423 |
| controller/client | ICDClient.OnRegistered | controller/client/icd.go | 401 |
| icd | ModeState.IsActive | icd/mode.go | 94 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 233 |
| icd | Registrations.Clear | icd/registrations.go | 84 |
| node | ICD.OnModeChangeAsync | node/icd.go | 332 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 215 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 184 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 150 |
| transport/tcp | Dialer.OnPanicRecovered | transport/tcp/dialer.go | 36 |

## Full by-package breakdown

| Package | Funcs | Types | Other |
|---|---|---|---|
| bridge | 3 | 0 | 0 |
| cluster/jointfabric | 3 | 0 | 0 |
| icd | 3 | 0 | 0 |
| node | 3 | 0 | 0 |
| bdx | 2 | 0 | 0 |
| controller/client | 2 | 0 | 0 |
| client/exchange | 1 | 0 | 0 |
| cluster/core | 1 | 0 | 0 |
| secure/sigma | 1 | 0 | 0 |
| transport/tcp | 1 | 0 | 0 |
