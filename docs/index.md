# go-fabric

Matter in pure Go, as a library a host application embeds: the **device
and bridge side** — the node a controller commissions, with the cluster
servers, OTA and media — and a **full commissioner/controller** that pairs
and drives other nodes. It follows
[matter.js](https://github.com/matter-js/matter.js) as its reference
implementation: defaults, constraints, wire shapes and behaviours are
mirrored from it, and standing tests hold the module to it
([why go-fabric](why-go-fabric.md)). It has **no certification** from the Connectivity
Standards Alliance, and nothing built on it may be described as certified.

## Where to start

| You want to | Read |
| --- | --- |
| Put your devices on Matter (a bridge, a gateway, a single device) | [Getting started: device](getting-started/device.md), then [Host ports](guides/ports.md) |
| Pair and control Matter devices from Go | [Getting started: controller](getting-started/controller.md) |
| Decide whether the module fits your product | [Architecture](architecture.md), [Security model](security.md), [matter.js comparison](matterjs-comparison.md), [Certifiability](certifiability.md), [Roadmap](roadmap.md) |
| Run it in production | [Concurrency](guides/concurrency.md), [Persistence](guides/persistence.md), the [API stability policy](https://github.com/thingfabric/go-fabric/blob/main/README.md#api-stability) |
| Look a term up | [Glossary](reference/glossary.md) |
| Change it | [CONTRIBUTING](https://github.com/thingfabric/go-fabric/blob/main/CONTRIBUTING.md), the [parity contract](matter-parity-contract.md), the [decision records](adr/README.md) |

## At a glance

- **One module, four direct runtime dependencies, no cgo.** (`go.mod` requires five modules directly; the fifth, `golang.org/x/tools`, serves only the repository's own tooling.) It builds with
  `CGO_ENABLED=0`; SQLite is the pure-Go `modernc.org/sqlite`.
- **Matter 1.6.1** data model, extracted from matter.js at a pinned commit
  and embedded; all 135 clusters of the snapshot served and all 91 device
  types generated.
- **Transports:** IPv6 (and IPv4) UDP with MRP, TCP for large payloads,
  DNS-SD; an uncommissioned node is commissionable over Bluetooth LE
  through a host's radio (`node.Network.GATT`), and the commissioner
  commissions over BLE
  ([ADR 0024](adr/0024-ble-commissioning-in-the-controller.md)). No Thread
  radio.
- **Proof:** connectedhomeip's own certification cases run against the
  reference daemon in CI, and the module's controller commissions the
  module's node in-repo. The [certifiability report](certifiability.md)
  lists every family and its status.
- **Licence:** Apache-2.0 (since `v0.5.0`); see the
  [NOTICE](https://github.com/thingfabric/go-fabric/blob/main/NOTICE) for what is derived from matter.js,
  connectedhomeip and matterjs-server.

The Go API reference is on
[pkg.go.dev](https://pkg.go.dev/thingfabric.dev/go-fabric).
