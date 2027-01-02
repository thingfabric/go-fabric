# `ble/bluez` — BlueZ for both BLE roles

`thingfabric.dev/go-fabric/ble/bluez` speaks BlueZ on the D-Bus system bus,
in pure Go (no cgo), for both roles of go-fabric:

- **The commissioner's central**: `NewCentral` returns a `*Central`, which
  implements `controller/ble.Central` (its connections
  `controller/ble.Connection`). With it,
  `controller/ble.NewScanner`, `controller/ble.Dial` and
  `commissioner.Options.Channel` commission a Wi-Fi or Thread device over BLE
  ([ADR 0024](https://github.com/thingfabric/go-fabric/blob/main/docs/adr/0024-ble-commissioning-in-the-controller.md)).
- **The node's peripheral**: `NewPeripheral` returns a `*Peripheral`, which
  implements `contract.GATTPeripheral`, the radio a device-side host hands its node
  (`node.Config.Network.GATT`), so an uncommissioned node is commissionable
  over BLE. The node decides when it is on the radio and what it advertises;
  BTP runs in the main module (`transport/btp.Accept`).

It is a Go module of its own, so the main module keeps its dependencies and a
host without BLE never pulls `github.com/godbus/dbus/v5`. The main module
never imports it.

```go
radio, err := bluez.NewPeripheral(ctx, bluez.Options{Adapter: "hci0"}) // "" is hci0
if err != nil {
	return err
}
defer radio.Close()
cfg.Network.GATT = radio // node.Config
```

`Options.Logger` (nil is `slog.Default()`) receives what a radio repeats on
its own — Warn on the first refusal and on each change of the error, Info
once it held —, a lost connection to the system bus (Warn once, Info when it
is back) and, for the peripheral, the adapter's `Powered` edges (Warn off,
Info on).

```go
central, err := bluez.NewCentral(ctx, bluez.Options{Adapter: "hci0"}) // "" is hci0
if err != nil {
	return err // an *bluez.Error names the D-Bus error
}
defer central.Close()
devs, err := ble.NewScanner(central, ble.ScannerOptions{}).Find(ctx, id, 10*time.Second, false)
…
ch, err := ble.Dial(ctx, central, devs[0].Peripheral, ble.DialOptions{})
```

Both constructors take a `ctx`: it is checked before and after the connect
to the system bus, which it does not interrupt, and bounds the signal
subscriptions and the read of BlueZ's objects (which has its own five
seconds as well); it does not bound the radio, which lives until `Close`. A constructor fails when the system bus, BlueZ or the adapter is not
there. A host that starts together with bluetoothd sets `Options.AwaitRadio`:
the radio then opens without them and is taken up when the adapter appears.
`Central.RadioErr` and `Peripheral.RadioErr` are nil while the adapter is there and
say what is missing while it is not, for a status page.
`DefaultAdapter`, `ErrNoAdapter`, `ErrServing` and
`ErrUnsupported` are declared on every platform; off Linux the constructors
return `ErrUnsupported`.

## Versions

`go.mod` requires the main module at the release this module ships with and
replaces it with the checkout beside it (`replace … => ../..`) for in-repo
builds. A release of this module (tag `ble/bluez/vX.Y.Z`) moves with the main
module's version and bumps that require to the main module's tag it ships
with; a consumer outside this repository gets the required tag, since a
`replace` applies only inside this module.

## What it speaks

The sequence is matter.js's (`packages/nodejs-ble/src/NobleBleClient.ts`,
`NobleBleChannel.ts`); the D-Bus calls are BlueZ's documented API
(https://github.com/bluez/bluez/tree/master/doc):

| Step | BlueZ |
| --- | --- |
| scan for the Matter service, every advertisement | `org.bluez.Adapter1.SetDiscoveryFilter` (`Transport: "le"`, `DuplicateData: true`; no `UUIDs`, which BlueZ turns into the kernel's service discovery that drops a Matter advertisement without a UUID field), `StartDiscovery`, `StopDiscovery`; the Matter service data selects |
| advertisements | `InterfacesAdded` and `PropertiesChanged` of `org.bluez.Device1`, `ServiceData[0000fff6-…]` (8 bytes) |
| connect | `org.bluez.Device1.Connect`, then `ServicesResolved` (bounded by 2 min and 1 min, as matter.js bounds noble) |
| GATT | the `org.bluez.GattService1` with the Matter UUID; its `GattCharacteristic1` C1 (`WriteValue`, type `request`), C2 (`StartNotify`, values as `PropertiesChanged` of `Value`), C3 (`ReadValue`, optional) |
| ATT_MTU | C1's `MTU` property (BlueZ 5.62 and later): above 23 at discovery it is the exchange's result; 23 waits up to 2 s for its `PropertiesChanged` (the exchange landing, reported as `ble.MTUExchange`), then the BTP minimum; no property is the BTP minimum at once |
| disconnect | `StopNotify` on C2, `org.bluez.Device1.Disconnect` (each bounded by 5 s); `Connected=false` or the device's removal ends the connection |
| `Close` | `org.bluez.Device1.Disconnect` for every connection and every connect in flight, concurrently, each bounded, errors ignored, before the bus is released |

The peripheral's plumbing follows connectedhomeip's Linux platform
(`src/platform/Linux/bluez/` at the harness pin), since matter.js's
peripheral is bleno on a raw HCI socket; matter.js remains the authority
for what goes on the air (`BlenoBleServer.ts`, `BleAdvertisement.ts`):

| Step | BlueZ |
| --- | --- |
| the GATT application | objects under an `org.freedesktop.DBus.ObjectManager` root (`/gofabric/<adapter>`): the primary service `fff6`, C1 (`write`, `WriteAcquired`), C2 (`indicate`, `NotifyAcquired`), C3 (`read`, the additional data); `org.bluez.GattManager1.RegisterApplication`, `UnregisterApplication` when `Serve` returns |
| a central's writes | `AcquireWrite` on C1 (options `device`, `mtu`): a socket pair, each packet one C1 write; the first acquire of a device accepts its connection |
| the subscription and indications | `AcquireNotify` on C2: a socket pair, each indication one packet; the confirmation a byte 1 on the socket (BlueZ 5.80 and later) or C2's `Confirm` (up to 5.73); the socket's end is the unsubscription |
| the advertisement | an `org.bluez.LEAdvertisement1` (`Type` peripheral, `ServiceUUIDs` `fff6`, `ServiceData`, `Discoverable`, `LocalName` `MATTER-<discriminator>`, `MinInterval` = `MaxInterval`); `LEAdvertisingManager1.RegisterAdvertisement`, later changes as `PropertiesChanged`, `UnregisterAdvertisement` |
| disconnect | `org.bluez.Device1.Disconnect`; `Connected=false` or the device's removal ends the connection |
| the adapter leaving and coming back | each side follows its own manager. `InterfacesRemoved` naming `GattManager1` marks the application unregistered, `LEAdvertisingManager1` the advertisement, `Adapter1` both, without a call. `InterfacesAdded` naming `GattManager1` unregisters what the peripheral believes held and registers the application of a registered or served service again; naming `LEAdvertisingManager1`, the advertisement of the last `Advertise` — retried, the pause doubling from 1 s to 30 s, until it holds; no advertisement before the application. An addition naming `Adapter1` alone owes nothing. What a signal owes is kept until it is done, so a later signal naming one manager never drops the other's; while a manager is absent the peripheral registers nothing again on its own. `Adapter1.Powered` is logged (see above) and never written; the registrations do not follow it |
| the connection to the system bus lost (dbus-daemon restarted) | for both roles the adapter leaving: every connection ends. The module connects again, the pause doubling from 1 s to 30 s, exports its objects on the new connection and reads BlueZ's; the adapter found there is the adapter coming back |
| the central's scan | a running one is started again (`SetDiscoveryFilter`, `StartDiscovery`) when the adapter comes back or is powered on, retried with the same pause until BlueZ accepts it or the scan is stopped |

bluetoothd keeps the adapter: unlike bleno's HCI user channel, the
peripheral shares it with every other BlueZ client.

## Rights

The system bus's policy for `org.bluez` decides who may call BlueZ. The one
BlueZ installs admits every local user (`src/bluetooth.conf`, the policy of
context `default`, at 5.88); a distribution can narrow it, for instance to root
and a group. Then join that group or add a policy file of your own. Without the
right the first call fails with `org.freedesktop.DBus.Error.AccessDenied`, and the error says so:

```
bluez: org.freedesktop.DBus.ObjectManager.GetManagedObjects on /: org.freedesktop.DBus.Error.AccessDenied: …
```

An adapter that is off answers `org.bluez.Error.NotReady`
(`bluetoothctl power on`); a missing adapter is `bluez.ErrNoAdapter`.

## Platforms

Linux only. Elsewhere `NewCentral` and `NewPeripheral` return
`bluez.ErrUnsupported`: macOS
and Windows need cgo or COM for their Bluetooth stacks (ADR 0024 decision 6).

## Licences

Apache-2.0 ([`LICENSE`](./LICENSE), [`NOTICE`](./NOTICE)). The dependency it
adds, `github.com/godbus/dbus/v5` (BSD-2-Clause), is recorded in
[`THIRD-PARTY-NOTICES.md`](./THIRD-PARTY-NOTICES.md) with its licence text
under [`licenses/`](./licenses/).
