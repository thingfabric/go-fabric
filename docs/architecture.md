# Architecture

go-fabric plays both Matter roles from one module. This page describes
how the pieces fit, where a host connects, and which boundaries are
decisions rather than backlog. The [decision records](adr/README.md)
carry the reasoning behind each choice; this page is the map.

## Two roles

| | Device / bridge side | Commissioner / controller side |
| --- | --- | --- |
| What it is | a Matter **node**: commissioned by a controller, serves clusters | a Matter **administrator**: discovers, commissions and drives other nodes |
| Entry point | [`node`](https://github.com/thingfabric/go-fabric/tree/main/node) (facade) or [`bridge`](https://github.com/thingfabric/go-fabric/tree/main/bridge) (composition root) | [`controller/...`](https://github.com/thingfabric/go-fabric/tree/main/controller), driven by e.g. [`examples/reference-controller`](https://github.com/thingfabric/go-fabric/tree/main/examples/reference-controller) |
| Typical host | a home-automation gateway that exposes its devices to Apple Home, Google Home, Alexa | a controller daemon, a test harness, a gateway that also pairs devices |
| Decision | the original scope | [ADR 0020](adr/0020-commissioner-and-controller-role.md) |

A host can use one role or both. A node that sends to other nodes —
bindings, group commands, an OTA provider, CommissionerControl — runs a
small client stack of its own (`node.Config.Client`).

## Two rules that explain the layout

**Rich model, dumb bridge.** The module owns the Matter wire format and
nothing about devices. Which data point becomes which attribute, which
product maps to which device type, lives in the host behind the port
contracts in [`contract`](https://github.com/thingfabric/go-fabric/tree/main/contract). `contract` imports the standard
library and `datatype` (the typed Matter identifiers, a leaf package without
imports) only, so a host's types never leak into the module and the module's
release cadence never leaks into the host. A cluster server's whole contract
is one interface — describe, read, write, invoke — with every further
capability stated in its description or by a named interface
([ADR 0036](adr/0036-the-server-contract.md)).

**`bridge` is the composition root, `node` the facade over it.**
`bridge` depends on every other device-side package and on no host type;
the host hands it a topology through a `Snapshotter` callback. Every
collaborator beyond its constructor arguments arrives through an
`Attach…`/`Set…` call; `Start` refuses a bridge without a required port,
before it binds a socket, from `Start` on a required port is fixed
(`bridge.ErrRequiredPortFixed`), and an optional port left unattached costs its
feature. The package doc of
[`bridge/bridge.go`](https://github.com/thingfabric/go-fabric/blob/main/bridge/bridge.go) lists every port in call order,
required or optional, with what skipping an optional one costs. `node` does that wiring for you from one
`node.Config`: the root endpoint, the Aggregator, persistence,
commissioning windows, OTA, the client stack. Start with `node`; drop to
`bridge` only when you need a port `node` does not expose.

## The device-side request path

```
transport/udp, transport/tcp   datagrams and framed streams
  → transport/message          message framing, counters
  → transport/mrp              reliability: acks, retransmissions
  → secure/channel             session keys, decryption, privacy
  → bridge (receive, im_gate)  routing and the IM gates (§8.2.4-style)
  → im                         Read | Write | Invoke | Subscribe | Timed
  → endpoint (dispatcher)      path → endpoint → cluster, ACL and privilege checks
  → cluster/...                a contract.ClusterServer
  → the host                   through the cluster's host port
```

The requester travels with the request as one `contract.Subject` — its auth
mode (PASE, CASE, group), accessing fabric, node id and CATs: explicitly from
the bridge's gates to `im.Dispatcher` and `im.ACLChecker`, and to a cluster
server in its context (`contract.SubjectOf`). The zero value is no one and
every gate refuses it; the node's own reads carry
`contract.InternalSubject()`.

Handshakes branch off before `im`: PASE (`secure/spake2`) while a
commissioning window is open, CASE (`secure/sigma`) for operational
sessions, both into the session registry (`secure/operational`).
Reports flow the other way through the subscription engine
([`im/subscription`](https://github.com/thingfabric/go-fabric/tree/main/im/subscription)).

## The controller-side stack

```
client/discovery         DNS-SD browse for commissionable and operational nodes
controller/ble           BLE scanner, the Central seam, the BTP commissioning channel (transport/btp)
client/exchange          unsecured and secure sessions, exchanges, MRP (initiator side; none over BTP)
client/handshake         PASE and CASE as initiator, CASE responder for reconnects
controller/ca            the fabric's root CA, NOC issuance
controller/attestation   DAC → PAI → PAA, Certification Declaration, revocation hook
dcl                      CSA Distributed Compliance Ledger client, OTA versions, vendor info (opt-in, role-neutral)
controller/dcl           the PAA and CD-signer trust store, CRL revocation, the snapshot (opt-in)
controller/commissioner  the commissioning flow (ControllerCommissioningFlow), incl. the Wi-Fi / Thread network steps
client/interaction       Read, Write, Invoke, Subscribe as a client
client/peer              peer sets, address monitoring, session resumption
controller/client        a typed image of each remote node, the registry, sqlstore
```

The five `client/` packages are the client machinery, not the role: the
device side uses them too (`binding` sends to bound peers through them,
`node` builds its client stack from them), so they sit in the
model-and-protocol layer and `binding` and `node` import them downward
([ADR 0026](adr/0026-architecture-principles.md) principles 1 and 12).
They lived under `controller/` before v0.10.0; the old import paths
forwarded to them until v0.12.0, which removed them.

The order of `openStack` in
[`examples/reference-controller/cli/stack.go`](https://github.com/thingfabric/go-fabric/blob/main/examples/reference-controller/cli/stack.go)
is the canonical construction order.

## Where the data model comes from

- [`parity/schema.json`](https://github.com/thingfabric/go-fabric/blob/main/parity/schema.json): the matter.js element
  model, extracted at a pinned commit and embedded.
- [`schema`](https://github.com/thingfabric/go-fabric/tree/main/schema), [`cluster/spec`](https://github.com/thingfabric/go-fabric/tree/main/cluster/spec),
  [`device`](https://github.com/thingfabric/go-fabric/tree/main/device): generated from it — lookups, every cluster
  definition, every device type. Never hand-edited.
- [`cluster/custom`](https://github.com/thingfabric/go-fabric/tree/main/cluster/custom): the one definition of a cluster
  outside the Matter model the module has, the test cluster `unittesting`. A host brings the definitions of its devices'
  own clusters, generated with this module's `script/clustergen`, and registers them
  ([custom clusters](reference/custom-clusters.md)).
- [`cluster`](https://github.com/thingfabric/go-fabric/tree/main/cluster): the servers, hand-written where a cluster has
  behaviour, the generated standard server otherwise
  ([ADR 0013](adr/0013-generated-cluster-definitions.md),
  [ADR 0017](adr/0017-generated-default-cluster-server.md)).

A refresh of the snapshot is a review decision; regenerating Go from it is
mechanical and guarded by tests that fail on drift.

## The served surface

What a controller sees of a node — per endpoint its device types and per
server cluster its revision, FeatureMap, AttributeList, AcceptedCommandList,
GeneratedCommandList and events — is a value: [`surface`](https://github.com/thingfabric/go-fabric/tree/main/surface)'s
`Surface`, canonically ordered, hashable and diffable. The device layer
decides it before it builds a server: it lists the candidate elements with
their provenance (device type, cluster conformance, host declaration), the
node's policies (`node.Config.Surface`, the same for every device;
`device.Options.Surface` must match or `Add` refuses the device) judge
each one — Refuse over Remove over Warn over Keep, a mandatory element
never removed — and the servers are built from what they keep.
The value names the node's **Matter version** first
(`surface.Policies.Version`, [Matter versions](reference/spec-levels.md#matter-version-and-level)).
`Device.Surface()` and `Node.Surface()` report the effective surface, read
from the built servers through the function the dispatcher serves them
with, and every decision. One policy is built in and judges first: the
reference policy refuses an element a server declares as an *Ahead of
matter.js* register row (`surface.AheadSet`; Thermostat TEVT, the
root's TimeSynchronization features, the Thread NetworkCommissioning
variant) unless `surface.Policies.Extensions` enables that row
(`surface.ErrExtensionNotEnabled`). A row matter.js caught up with closes,
and its ID leaves `node.AheadRows` in the same release; otherwise
policies that name the Matter version alone keep everything, so a node that selects no ahead element composes as it did
before. The second built-in policy composes at a specification level
(`surface.Policies.Level`, the daemon's `--spec-level`): a Matter revision
matter.js has shipped, whose table (`schema.Levels`, `schema/levels_gen.go`)
is generated from matter.js's release tags (`parity/levels/`), never from
connectedhomeip's XML ([spec levels](reference/spec-levels.md)). The level of
a version in preview comes from its overlay and is not listed until the version
is served. Before any policy the version itself decides: what only another
Matter version has is not served, whether a device declares it or a host's own
server brings it (`schema.VersionProfile.Foreign`), and the report has a
decision for each (`surface.ReasonAbsentAtVersion`). The
third axis is the controller profile (`surface.Policies.Profiles`, the
daemon's `--profile`), generated from the evidence register
[`notes/parity/controller_profiles.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/controller_profiles.md):
only a row of the confidence *Reproduced* removes an element, every other
row that names a served element is a warning decision in the report, and a
profile's level applies when no explicit level is set. The
reference daemon prints its report
with `--dump-surface`, and `make surface-check` holds it as a committed
snapshot (`script/surfacecheck`): every change of what the daemon serves
is a review diff. Once the node has assembled its topology, `Node.Surface()`
reads the assembled endpoints, so the clusters the endpoint assembler mounts
on a bridged endpoint (Descriptor, BridgedDeviceBasicInformation, Identify,
Groups, ScenesManagement, Binding) and the BridgedNode device type are part
of it (`Report.Assembled`). The node persists each endpoint's effective
surface next to its ConfigurationVersion, and when an endpoint comes back —
after a restart, a reassembly or a `Replace` — with a different surface it
announces the change: it raises that endpoint's and, once, the root's
ConfigurationVersion, bumps the DataVersion of its Descriptor and changed
clusters, and logs `surface changed` with the diff (`Report.Changed`).
[ADR 0030](adr/0030-the-served-surface-is-a-value-under-policies.md)
records the decision.

## Package map

The [software map](reference/software-map.md) lists every package, by its
layer, with the synopsis of its package doc and the imports between the
layers — generated and held to the tree by `script/archcheck` — and
answers "where is X" by subject: PASE, CASE, MRP, subscriptions, ACL, the
fail-safe, OTA, BLE, groups, DNS-SD, persistence, diagnostics and the
roles, each with the package and the symbol to start reading at.

Everything outside `internal/` is public API
([README §API stability](https://github.com/thingfabric/go-fabric/blob/main/README.md#api-stability)).
Until `v1.0.0` the deprecation window is suspended: a replaced identifier is
removed in the release that replaces it, without an alias, the CHANGELOG
announces the break with its migration, and the
[migration guide](guides/migrating-to-the-facade.md) names the replacement.
`internal/` holds the module-private seams — a resolver (form R) or a
function variable the owning package installs once (form V), for what the facade, the test support and the
module's own tests reach below a package's public surface
([ADR 0035](adr/0035-module-private-seams.md)) —, the shared internals
behind them and test support.
The facade (`node/`, `device/`, `contract/`, the typed cluster packages,
`controller/`) is built and reviewed to the principles of
[ADR 0025](adr/0025-facade-design-principles.md); what stays public below
it is an advanced seam, documented as such. Every layer behind it is held to
[ADR 0026](adr/0026-architecture-principles.md).

The layers and their allowed direction are held by `script/archcheck`
([ADR 0026](adr/0026-architecture-principles.md)).

## Boundaries that are decisions

| Out | Why | Record |
| --- | --- | --- |
| Thread radio | needs hardware and a border router; a commissioner can still hand a device a Thread dataset; an existing OpenThread Border Router is managed over its REST API instead (`thread/otbr`, `cluster/threadbr`), and those around can be asked for their networks' diagnostics (`thread/netdiag`) | [ADR 0027](adr/0027-thread-border-router-over-otbr-rest.md) |
| Bluetooth on a commissioned node | the device side serves BLE only while the node has no fabric: an uncommissioned node is commissioned over BLE through a `contract.GATTPeripheral` (`node.Config.Network.GATT`), and a node with a fabric never touches the radio; the commissioner's BLE is decided | [ADR 0031](adr/0031-ble-and-wifi-provisioning-on-the-device-side.md), [ADR 0024](adr/0024-ble-commissioning-in-the-controller.md) |
| The camera's media path | the module serves the camera and WebRTC clusters; capturing, encoding and streaming the media are the host's, behind `camera.*Port` ([camera guide](guides/camera.md)) | [matter.js comparison](matterjs-comparison.md) |
| Special treatment of one vendor's products | which product needs what is device knowledge: the module gives the mechanism (a definition a host registers, a rule it writes, a setting), the host brings the vendor's part | [ADR 0026](adr/0026-architecture-principles.md), principle 13 |
| CSA certification | not pursued; certifiability is the goal | [ADR 0011](adr/0011-certifiability-is-a-goal.md) |

The facade is the host's boundary too: a host configures and observes a
node through `node/` and builds on `device/`, `contract/`, `schema/`,
`eligibility/` and the `cluster/…` servers. What stays public below it —
`bridge`, `endpoint`, `store`, `mdns`, `secure/…`, `groups`,
`im/subscription`, `diagevent` — and what going around the facade costs is
on [Advanced seams](guides/advanced-seams.md);
[Migrating to the facade](guides/migrating-to-the-facade.md) maps each
symbol a host reaches today to its route.

## How parity is held

matter.js is the gold standard for behaviour; connectedhomeip is the
authority for tool behaviour matter.js does not model. Every behaviour cites
its matter.js source in a `// Mirrors …` comment, every deliberate
divergence is catalogued in
[`by_design.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/by_design.md), and standing guards —
schema parity, wire fixtures, the negative-write table, the chip data model
cross-check, the chip certification families — fail the build when the port
drifts. The [parity contract](matter-parity-contract.md) lists them.
