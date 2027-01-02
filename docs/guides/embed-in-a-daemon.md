# Embed in a daemon

[A host's view](host-view.md) is go-fabric as a whole program written for
the page. This page is the same pattern inside a daemon that already
exists: [go-zendure2mqtt](https://github.com/SukramJ/go-zendure2mqtt), which
bridges Zendure energy stores to MQTT, gains an optional Matter side. Each
Zendure unit becomes one bridged endpoint, and a Matter controller shows
the unit's charge level and power. The daemon's pull request
[SukramJ/go-zendure2mqtt#64](https://github.com/SukramJ/go-zendure2mqtt/pull/64)
does it in one commit per step, and each step below links its commit.

The walkthrough was written against go-fabric v0.10.8, and its code is
the daemon's at those commits. A new daemon starts from the latest
release; the [migration guide](migrating-to-the-facade.md) and the
[CHANGELOG](../../CHANGELOG.md) name what moved since.

The daemon imports `node`, `device`, `contract` and the `<cluster>def`
packages, and nothing below them. A test in the daemon holds that
([`TestFabricImportsOnlyTheFacade`](https://github.com/SukramJ/go-zendure2mqtt/blob/1d552bf10c895a270780bf5c946cab55dc9fd777/internal/fabric/fabric_test.go)).
It does the work of go-fabric's `script/archcheck` in one function.

## 1. The dependency

```sh
go get thingfabric.dev/go-fabric@latest
```

A daemon pins a tag, never a commit: `@latest` resolves to the newest
release tag, and `go.mod` records it. go-fabric is Apache-2.0. A daemon
that imports it links four of its direct dependencies —
`filippo.io/nistec`, `github.com/miekg/dns`, `golang.org/x/net` and
`modernc.org/sqlite` — and their indirect modules, all permissive (see
[`THIRD-PARTY-NOTICES.md`](https://github.com/thingfabric/go-fabric/blob/main/THIRD-PARTY-NOTICES.md));
the fifth, `golang.org/x/tools`, serves only the repository's own tooling.
The pure-Go SQLite driver is the largest of them. A daemon with a
licence gate runs it over the new graph. go-licenses does not classify
`modernc.org/mathutil`'s BSD-3-Clause LICENSE file, so the daemon ignores
that one module by name, with the reason in its Makefile.

Commit: [`6de3e76`](https://github.com/SukramJ/go-zendure2mqtt/commit/6de3e768459e99250cf83693451665588872567d).

## 2. `node.Config` from the daemon's config

The daemon has its own config file, so the node's settings are a block in
it. The block is off by default, so nothing changes for an installation that
does not set it:

| Key | Default | `node.Config` |
| --- | --- | --- |
| `MATTER_ENABLED` | `false` | — (nothing is built) |
| `MATTER_LISTEN` | `:5540` | `Network.Listen` |
| `MATTER_STORE_PATH` | a file next to the config file | `node.StorePath` |
| `MATTER_PASSCODE`, `MATTER_DISCRIMINATOR` | `20202021`, `3840` | `Commissioning.Passcode`, `.Discriminator` |
| `MATTER_VENDOR_ID`, `MATTER_PRODUCT_ID` | `0xFFF1`, `0x8001` (CSA test vendor) | `ProductDescription` |
| `MATTER_LABEL` | the daemon's name | `BasicInformation.NodeLabel` |

The facade generates no commissioning values: a zero passcode fails
`Config.Validate`. The defaults are therefore the public values the
reference bridge pairs with, and the daemon's README tells the operator to
change the passcode before pairing for real. The PBKDF parameters
(`Commissioning.PBKDFIterations`, `.Salt`) are constants of the daemon.
Validation in the daemon refuses an enabled block that the node would refuse
(a listen address without a port, a store path in a directory that does not
exist, a trivial passcode) in the same way it refuses its other keys.

Two fields are easy to forget:

- `Logger` is the daemon's own `*slog.Logger`. The node then logs through
  the daemon's handler and level, and a log-level change reaches it too
  (ADR 0026 principle 9).
- `BasicInformation.SoftwareVersion` and `.SoftwareVersionString` carry the
  daemon's version, not go-fabric's.

`node.New(ctx, cfg)` builds the node and binds nothing yet; ctx bounds the store work, and none of the node's goroutines runs before `Start` (the opt-in `Config.Client` stack excepted).

ctx's values outlive the call: the node keeps them, without its
cancellation, as its lifetime, and the diagnostic reports it cuts on its own
(pairing, reachability, start-up, a command's host failure, an OTA update)
hand them to the daemon's section sources. The contexts the daemon's sinks
and handlers receive for a controller's request are another matter: they
start from `context.Background()`. A daemon that tags its writes with where
they came from sets `Config.HandlerContext`, the `net/http`
`Server.BaseContext` of Matter, and adds its values there once:

```go
cfg.HandlerContext = func(ctx context.Context) context.Context {
	return context.WithValue(ctx, surfaceKey{}, "matter")
}
```

Every Invoke and Write then reaches the cluster server, and through it the
daemon's sink, with those values, and so does a sink call a cluster timer
makes for a command: an OnWithTimedOff expiry, a scene's delayed OnOff, a
level or colour transition's steps, Identify's stop, a door lock's relock
or a user's expiry, a thermostat suggestion taking effect. The timer runs
under the values of the request that armed it. The hook cannot end
serving: the node keeps only the values of what it returns and cancels its
own context at `Stop`. A hook that returns nil fails `Start`.

The node's own calls into the daemon's ports outside a request carry
values too: its event-number store and its session-resumption lookups
those of `node.New`'s context, the subscription persistence, group
membership and BLE calls those of the hook. Every log record the module
writes with a context in scope uses that context, so a `slog.Handler`
that reads `surfaceKey{}` sees it.
A daemon that also runs a `controller.Controller` sets the controller's
`Config.HandlerContext` the same way; `controller.New` calls it once.

Commits: [`3cfa56c`](https://github.com/SukramJ/go-zendure2mqtt/commit/3cfa56c7d53387fdf83b11367964a76c378f1d29)
(the block), [`6de3e76`](https://github.com/SukramJ/go-zendure2mqtt/commit/6de3e768459e99250cf83693451665588872567d)
(`NodeConfig`).

## 3. The device: one daemon entity as a typed declaration

Pick the device type in two steps. A device that measures gets the sensor
device type of its measurement. A device with a battery declares
PowerSource, which BridgedNode allows on every bridged device under the
condition `BridgedPowerSourceInfo`. A Zendure unit measures AC power and
carries a battery, so it is an **ElectricalSensor** with a PowerSource. In
the typed form (since `v0.10.9`; the daemon's v0.10.8 form follows
below) the declaration is:

```go
dev, err := device.NewElectricalSensor(ctx, device.Options{
	StableKey: device.StringKey("zendure:" + sn), Name: name, Vendor: "Zendure", DeviceKey: device.KeyOf(sn),
	Surface: policies, // the node's: node.SurfacePolicies{Version: node.Matter16}
},
	powertopologydef.Declare{Features: powertopologydef.FeatureNodeTopology},
	electricalpowermeasurementdef.Declare{Features: electricalpowermeasurementdef.FeatureAlternatingCurrent,
		Initial: electricalpowermeasurementdef.Patch{PowerMode: …, NumberOfMeasurementTypes: …, Accuracy: …}},
	powersourcedef.Declare{Features: powersourcedef.FeatureBattery,
		Initial: powersourcedef.Patch{Order: new(uint8(0)), BatReplacementNeeded: new(false), …}},
)
```

- PowerTopology is mandatory, and the kit applies no feature selection to
  it. An empty declaration is refused because PowerTopology needs one of
  NodeTopology, TreeTopology and SetTopology. NodeTopology, which says the
  measurement applies to the endpoint itself, is the smallest choice that
  conforms.
- ElectricalPowerMeasurement needs AC or DC, and the host states its
  `Accuracy` (ActivePower first, then whatever else it measures) and its `NumberOfMeasurementTypes`.
  matter.js has no defaults for either.
- PowerSource's `EndpointList` names the device's own endpoint. The kit
  fills it, together with Status, Description and BatChargeLevel. The host
  states `Order` and `BatReplacementNeeded`.
- The declared PowerSource states `BridgedPowerSourceInfo` for the bridged
  node, under which BridgedNode makes PowerSourceConfiguration mandatory
  (its conformance `BridgedPowerSourceInfo, D` only announces a
  deprecation). The kit mounts it with its default server, so the device
  reports no device-type violation; `powersourceconfigurationdef.Declare`
  states its `Sources` when the host wants them listed.

The stable key is the unit's serial number, the identity the daemon already
uses for its MQTT topics. Under it the unit keeps its endpoint number
across restarts.

**What a bridged device states.** Its BridgedDeviceBasicInformation serves
what the host states and nothing the module derives: `Options.Name` is the
NodeLabel, `Options.Vendor` the VendorName, and every other identifier is a
`bridgeddevicebasicinformationdef.Declare{Initial: …}` beside the device's
other declarations (VendorId, ProductId, ProductName, ProductLabel,
SerialNumber, UniqueId). A value it states is served as stated, 0 and the empty
string included, where the attribute's constraint allows it; a field left nil
is not served. The module adds Reachable, and a UniqueID where the
host states none. So does matter.js: its bridged server backfills UniqueID
alone and reads nothing of the root's BasicInformation
(`packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:39-43`,
`BridgedDeviceBasicInformationServer.ts:80-87` at `2fc8945be`). Which
identifiers to state is the host's decision.
Two matter.js-based bridges show what is stated in practice. matter.js's own
example states NodeLabel, ProductName, ProductLabel, SerialNumber and
Reachable (`examples/device-bridge-onoff/src/BridgedDevicesNode.ts:93-99` at
`db91886c`). home-assistant-matter-hub, a consumer rather than a reference,
states VendorId (a custom one from the entity mapping, else the bridge's own),
VendorName, ProductName, ProductLabel, SerialNumber, NodeLabel, Reachable and
UniqueID, beside its version attributes
(`packages/backend/src/matter/behaviors/basic-information-server.ts:69-102` at
`664575af` of `RiDDiX/home-assistant-matter-hub`). Neither states ProductId; both state ProductName, ProductLabel,
SerialNumber, NodeLabel and Reachable. The v0.37.0 migration note's advice to state ProductId has no
reference behind it. Whether Apple Home needs any of these fields to build
a bridged accessory's services is not verified (issue 754).

**When to state the UniqueID.** The one the module derives is a hash of the
device's stable key: the same after every restart, and enough for a device
only this bridge knows. State it when the device has one that others know it
by. A bridge for real Matter devices passes on the UniqueID the device serves
in its own BasicInformation, or the one another bridge already serves for it,
so that a controller which meets the device on both paths can tell that it is
one:

```go
uid := "4f1c…" // read from the device itself
dev, err := device.New(ctx, device.OnOffLightType(policies.Version.Profile()), device.Options{StableKey: key, Surface: policies},
	bridgeddevicebasicinformationdef.Declare{
		Initial: bridgeddevicebasicinformationdef.Patch{UniqueId: &uid},
	})
```

A host that writes its own `endpoint.Spec` sets the same field in
`Spec.BridgedBasicInformation`.

- The value is 1 to 32 bytes; `device.New` refuses another one with
  `device.ErrConfiguration`.
- No two bridged devices of a node serve the same one, stated or derived:
  `Aggregator().Add` refuses the one that comes later with
  `endpoint.ErrUniqueIDShared` and does not take it, also when it is the later
  one that states nothing. `Remove` frees the value. A host that assembles its
  endpoints itself gets the error from the assembly.
- It holds for the life of the device. A controller may take another value for
  a new device and show it twice, so state it from the first start on: a
  device that ran with the derived one changes its identity once when the
  host begins to state its own. Under an unchanged stable key the endpoint
  keeps its number and what controllers wrote to it, and counts as a new
  instance: every cluster gets a new DataVersion and the running
  subscriptions are sent the endpoint again. The diagnostic report names it
  [`unique-id-changed`](troubleshooting.md#unique-id-changed).

**v0.10.8 and the battery.** `powersourcedef.Declare` on an ElectricalSensor
needs `v0.10.9`, which carries this cookbook's facade fix (CHANGELOG
0.10.9, Added). At v0.10.8 the kit refuses the declaration because
the type does not list the cluster. The daemon therefore takes the route
v0.10.8 has for a battery beside a measurement: `device.Measurement(src)`
with a source of class `contract.MeasurementBattery`. The kit serves that
source as the device's PowerSource, with BatPercentRemaining from the
percentage. At v0.10.8 that battery's changes reach a subscriber only
through `device.WithChangeNotifier(src)`; the second fix of this page's
pull request (CHANGELOG 0.10.9, Fixed) makes the kit's server forward them
itself. `v0.10.9` carries both fixes, so a daemon on it or later uses the
typed declaration.

Commit: [`0bac952`](https://github.com/SukramJ/go-zendure2mqtt/commit/0bac9524e35d232fc077b339372b19ac83dfa8a1)
([`internal/fabric/projection.go`](https://github.com/SukramJ/go-zendure2mqtt/blob/1d552bf10c895a270780bf5c946cab55dc9fd777/internal/fabric/projection.go) `newUnit`,
[`internal/fabric/battery.go`](https://github.com/SukramJ/go-zendure2mqtt/blob/1d552bf10c895a270780bf5c946cab55dc9fd777/internal/fabric/battery.go)).

## 4. The aggregator batch at the device run

The batch is the one from `newNode` in [A host's view](host-view.md#newnode):
`Aggregator().Add` for each device. A daemon has to decide when a device
is added and when it is gone:

- **At start** the daemon adds every device its backend lists
  (`Source.Devices()`) before `Start`, so the first reading finds its
  endpoint in place. A host whose device list arrives asynchronously (a
  WebSocket, a cloud login) waits for that first list and applies it as its
  first `Batch` before `node.Start` too. `Start` re-establishes the
  subscriptions the controllers held before a restart, and each one's
  priming report reads the tree present at that moment: an endpoint added
  after `Start` reaches the controller as a change of the Aggregator's
  PartsList, after a priming report that did not name it. A controller such
  as Apple Home may take that as the accessory removed and added again,
  losing its room; that consequence is issue 754's inference, not verified
  against an Apple trace. matter.js has the same order: it re-establishes
  the former subscriptions when the node comes online
  (`CommissioningServer.ts:258-262`, `ServerNetworkRuntime.ts:372`, `:424`
  at `db91886c`), over the endpoints its application added before
  `start()` (`examples/device-bridge-onoff/src/BridgedDevicesNode.ts:78`,
  `:102`, `:129`); home-assistant-matter-hub awaits its device refresh
  before `server.start()` (`packages/backend/src/services/bridges/bridge.ts:283`, `:304` at
  `664575af` of `RiDDiX/home-assistant-matter-hub`). The test `TestRestartPrimesPartsListFromTheTreeBuiltBeforeStart`
  in `fabrictest` runs both orders.
- **A device that appears later** goes through the same `Add`, on a running
  node, which then reassembles. A cloud login can list a unit after the
  start, and a reading can name a unit the node does not serve yet.
- **A slow login** renumbers nothing: the stored endpoint number of a
  unit not yet listed is kept however long the list takes, since the node
  never drops a number because its device is absent (v0.13.0 removed
  `MarkComplete`, the call that let it).
- **A device that vanishes:** the daemon never removes a unit (its state
  and its MQTT side keep every serial it saw), and the projection mirrors
  that. A unit the backend no longer reaches becomes unreachable (step 6).
  `Aggregator().Remove` is for a host that does drop a device.

Commit: [`0bac952`](https://github.com/SukramJ/go-zendure2mqtt/commit/0bac9524e35d232fc077b339372b19ac83dfa8a1)
(`addKnown`, `ensure`, `markComplete`).

## 5. Readings to attributes

The daemon's readings already go through one fan-out, the coordinator,
which publishes them to MQTT. The node is attached there as one more
consumer, next to Home Assistant discovery, and does not get a second
reading path. Each reading becomes a `Set` on the typed server, with only
the attributes that changed:

```go
mw := int64(math.Round((gridInput - homeOutput) * 1000)) // positive imported
err := dev.ElectricalPowerMeasurement().Set(electricalpowermeasurementdef.Patch{ActivePower: &mw})
```

ActivePower is in milliwatts, and its sign follows the cluster: positive
for power imported, negative for power exported (matter.js
`electrical-power-measurement.resource.ts:160-163` at `db021da0`). The
battery level is a percentage, and PowerSource serves it as
BatPercentRemaining in half-percent (80 % is 160). The kit stores each
`Set`, advances the cluster's data version and reports the change to
every subscribed controller, so the daemon does no reporting of its own.

Commit: [`3c05e46`](https://github.com/SukramJ/go-zendure2mqtt/commit/3c05e46ca718fbf46bf3bf13c9bb63ed5906bfe9)
([`internal/fabric/readings.go`](https://github.com/SukramJ/go-zendure2mqtt/blob/1d552bf10c895a270780bf5c946cab55dc9fd777/internal/fabric/readings.go)).

## 6. Lifecycle and reachability

- **Start after the first device list, before the readings; stop after
  the backend.** The node starts after the daemon's MQTT link and after
  the backend's first device list is added (step 4), and before the
  coordinator drives the backend's readings. It stops on shutdown after
  the backend has stopped and before the MQTT link closes. With `MATTER_ENABLED` set, a failing `node.New` or `Start`
  is a startup error of the daemon. It never falls back silently to a
  daemon without its Matter side.
- **A stop has a limit, and the supervisor's is longer.** `Node.Run` stops the
  node within 5 seconds; a host that calls `Node.Stop` itself passes a context
  with a deadline of its own. Whatever then still runs is host code
  (`node.ErrStopIncomplete`). Give the service unit (`TimeoutStopSec`) or the container
  (`stop_grace_period`) more than the budgets of all the daemon's stops
  together, or the kill comes before the store is closed. What a peer was told is saved
  is stored by then; what the store had refused is written early in the stop.
- **`SetReachable`** follows the backend's own word. Each
  `DeviceReachable(dev, ok)` of the daemon's observer becomes
  `dev.SetReachable(ctx, ok)`, which sets BridgedDeviceBasicInformation
  `Reachable` and emits its ReachableChanged event. `SetReachable` is
  idempotent, so the backend's repeated calls cost nothing. While it is
  false, the node itself refuses RecallScene and Identify for the unit with
  FAILURE; the unit's own commands are refused by the daemon's handlers
  ([A device](../getting-started/device.md)).
- **Upstream down.** While the backend's upstream is unusable (the cloud
  session dropped, or no local unit answers) every unit is unreachable.
  When the upstream is back, each unit returns to its own reachability.

The coordinator remains the backend's only observer and hands every
reading and observer call to an optional `Projection`. With the block off
that projection is nil, and the MQTT side runs exactly as before.

Commit: [`c687e7e`](https://github.com/SukramJ/go-zendure2mqtt/commit/c687e7e9c6f903e85eb5a221d3910402dc922273).

## 7. The pairing code into the UI and MQTT

`Node.SetupPayload()` returns the QR payload and the manual code for the
configured passcode and discriminator, before and after `Start`. The daemon
puts them in three places:

- one info log line at start (`zendure2mqtt.matter_pairing`);
- the retained `<name>/info`, where the daemon already publishes its build
  and connection;
- the diagnostic web UI's status line, served from `/api/health`.

A Home Assistant entity for the code was left out: the code pairs only
while a commissioning window is open; that is until the
first controller has paired or for 48 hours, and again at each start while
the node is unpaired.

Commit: [`f603c28`](https://github.com/SukramJ/go-zendure2mqtt/commit/f603c281a09d94205c2eb5ba2c92e1241c7db513).

## 8. Running it

The daemon's packaging decides how it runs: its Dockerfile, its Home
Assistant add-on, a service unit. go-fabric ships none of these. What the
node needs from that packaging:

- the store file on persistent storage, since losing it unpairs the bridge;
- a backup that does not stop the daemon copies the snapshot the running
  node writes (`node.Node.SnapshotStore` from the packaging's pre-backup
  hook), excludes the live store files, deletes the snapshot after the
  copy and, at start, puts a restored snapshot in place with `store.Restore`
  when the live file is missing — the persistence guide's
  [hot backup](persistence.md#hot-backup-of-a-running-node) recipe;
- UDP 5540 and mDNS on the controllers' LAN, which in a container means
  host networking;
- IPv6 on that LAN.

The [operations page](operations.md) lists all of it from the node's side:
files, ports, logs, health, limits, reset and upgrade. The daemon's README
section "Matter controllers" is the operator's version.

Commit: [`1d552bf`](https://github.com/SukramJ/go-zendure2mqtt/commit/1d552bf10c895a270780bf5c946cab55dc9fd777).

## What you did not have to do

The import test forbids every package below the facade, and the daemon
needed none of them:

- no cluster ids, attribute ids or TLV: the typed `Declare`, `Patch`
  and `Set` of each `<cluster>def` package;
- no `bridge`, `endpoint` or `im`: the Aggregator assembles the endpoints,
  their Descriptor and BridgedDeviceBasicInformation, and the subscription
  engine reports what `Set` stored;
- no `mdns`: the node advertises itself, with the discriminator subtype
  that Apple Home and Google Home browse for;
- no `secure`, `transport` or session code: PASE, CASE, MRP and the
  commissioning window are the node's own;
- no `store`: `node.StorePath` is one SQLite file that the node opens and closes.

## What a controller sees

The daemon's tests commission the node with go-fabric's in-process
controller ([`fabrictest`](testing-in-process.md)). They read what Apple
Home or Home Assistant would read from the same node:

- one endpoint per unit under the Aggregator, whose Descriptor lists
  ElectricalSensor and BridgedNode and serves PowerTopology,
  ElectricalPowerMeasurement and PowerSource;
- `NodeLabel` as Home Assistant names the unit, and `Reachable`;
- after a reading, `BatPercentRemaining` 160 for 80 % and `ActivePower`
  −600000 for 600 W fed to the home;
- a second reading arriving through a subscription, as it would to a
  controller;
- `Reachable` false after `DeviceReachable(false)`, again through the
  subscription.

A controller shows this as a battery level and a power reading on one
accessory. The bridge carries the CSA test vendor and go-fabric's test
attestation chain, so a controller may warn that it is uncertified. The
proof that this works is the daemon pull request's tests together with a
real pairing against a unit on the LAN. That pairing is a manual step, and this page does not claim it.

*Source: the daemon pull request
[SukramJ/go-zendure2mqtt#64](https://github.com/SukramJ/go-zendure2mqtt/pull/64);
`node/config.go` (`Config`, `Commissioning`, `Store`), `node/aggregator.go`
(`Add`), `device/electrical_sensor_gen.go`,
`device/base.go` (`withBridgedPowerSource`, `Device.PowerSource`),
`device/lifecycle.go` (`SetReachable`), `node/inspect.go` (`SetupPayload`).*
