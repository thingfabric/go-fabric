# Exported-API reachability summary

Root set: test-seeded: Test*/Benchmark*/Fuzz*/Example* functions of every test package and the package initializer of each such package (this module is a library; its example programs are one host's composition, not a production root set)
Entry points: 11184 across 305 test packages, and 386 package initializers.

## Overview

| Metric | Count |
|---|---|
| Total exported | 27436 |
| Reached by a test | 21229 |
| Whitelisted | 6187 |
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
| bdx | ServerSession.InitType | bdx/responder.go | 572 |
| bdx | ServerSession.Scope | bdx/responder.go | 566 |
| bridge | Bridge.ControllerRTT | bridge/bridge.go | 3622 |
| client/exchange | Manager.LocalFixedMrpBackoff | client/exchange/manager.go | 258 |
| cluster/core | OperationalCredentials.RolledBackUpdates | cluster/core/operational_credentials.go | 758 |
| cluster/jointfabric | Datastore.ForceAddNodeKeySetEntry | cluster/jointfabric/datastore_ops.go | 1055 |
| cluster/jointfabric | Datastore.FriendlyName | cluster/jointfabric/datastore.go | 647 |
| cluster/jointfabric | Datastore.SetAnchorVendorID | cluster/jointfabric/datastore.go | 748 |
| cluster/jointfabric | Datastore.Status | cluster/jointfabric/datastore.go | 654 |
| cluster/measurement | HeldBooleanState.Set | cluster/measurement/booleanstate_held.go | 61 |
| controller/client | ICDClient.OnAvailableChanged | controller/client/icd.go | 416 |
| controller/client | ICDClient.OnRegistered | controller/client/icd.go | 396 |
| icd | ModeState.IsActive | icd/mode.go | 94 |
| icd | PeerTable.NotePeerActive | icd/peer_table.go | 256 |
| icd | Registrations.Clear | icd/registrations.go | 84 |
| node | ICD.OnModeChangeAsync | node/icd.go | 321 |
| node | Node.OTAProviderEndpoint | node/ota_provider.go | 203 |
| node | Node.OnOTAProviderStatusAsync | node/ota_provider.go | 173 |
| secure/sigma | Initiator.PeerNodeID | secure/sigma/initiator.go | 168 |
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
