# Commissioning through ESPHome Bluetooth proxies

The commissioner reaches a device that is still on BLE through a
`controller/ble.Central` ([ADR 0024](../adr/0024-ble-commissioning-in-the-controller.md)).
Besides the BlueZ platform, the sub-module
[`ble/esphome`](https://github.com/thingfabric/go-fabric/tree/main/ble/esphome)
provides one whose radios are **ESPHome Bluetooth proxies**: ESP32 boards on
the network that scan and hold GATT connections on the host's behalf, reached
over the ESPHome native API on TCP. The host needs no Bluetooth adapter and
no D-Bus; the module is pure Go and builds for every platform.

Neither matter.js nor connectedhomeip commissions through a proxy; the
central runs the same sequence as the BlueZ one, spoken in the API's
messages (the module's package documentation cites them).

## What a proxy needs

- **`bluetooth_proxy: active: true`.** Connections exist only with it; a
  proxy whose feature flags lack `ACTIVE_CONNECTIONS` (or `REMOTE_CACHING`,
  ESPHome before 2022.12) is refused by `NewCentral` with
  `esphome.ErrNoActiveConnections` (`ErrNoRemoteCaching`).
- **An API key**, `api: encryption: key:` — base64 of 32 bytes. The central
  speaks the API's Noise transport with it; without a key the API is
  plaintext. A wrong key (`esphome.ErrInvalidKey`), a key at a plaintext
  proxy (`ErrPlaintextDevice`) and none at an encrypted one
  (`ErrRequiresEncryption`) fail `NewCentral` with the texts Home Assistant
  shows for them.
- The proxy's **API port**, 6053 by default.

## One subscriber per proxy

A proxy forwards advertisements, and answers GATT requests, to exactly one
API client: the last one that subscribed (ESPHome's `bluetooth_proxy`
component), whoever had it before. Home Assistant's Bluetooth
integration is usually that client. While the central scans or holds a
connection it is the subscriber, and Home Assistant loses the proxy until
it subscribes again — which takes the proxy back from the central.

The central logs `ble.esphome.proxy_taken` whenever it subscribes, and does
not fight: a subscribed proxy that forwards no advertisement for
`Options.SilenceTimeout` (30 s) is presumed taken; the central reconnects
once after the backoff, and when the proxy falls silent again it is busy —
`esphome.ErrProxyBusy` — until the next scan starts afresh. Use a proxy
dedicated to commissioning, or accept that Home Assistant's use of it
flaps while a device is paired.

The silence counts advertisements of any kind, so a proxy in a BLE-quiet
place — a shielded lab, a remote site with no other Bluetooth devices — is
presumed taken even when nobody else uses it. When the log shows
`ble.esphome.proxy_busy` and no other client holds the proxy, raise
`Options.SilenceTimeout`.

## Wiring

```go
central, err := esphome.NewCentral(ctx, []esphome.Proxy{
	{Addr: "proxy-office.local", Key: officeKey},
	{Addr: "10.0.0.42:6053", Key: hallKey, Name: "hall"},
}, esphome.Options{Logger: log})
if err != nil {
	return err // names the proxy that refused
}
defer central.Close()

node, err := ctl.Pair(ctx, controller.ByCode(code), controller.PairOptions{
	BLE:  central,
	WiFi: &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
})
```

`NewCentral` makes each proxy's first connection: a proxy that refuses fails
it, and so does every proxy being unreachable; one that is only unreachable
while another answers is retried in the background. A host that starts together
with its proxies, after a power cut for instance, sets `Options.AwaitRadio`: then
no proxy has to answer, and each is taken up when it does;
`Central.RadioErr` says what keeps them away while none is connected. Its `ctx` bounds those
first connections and the first browse, not the central: a `ctx` that ends
first fails `NewCentral` with the context's error, and the central lives
until `Close`. Scanning runs on every
proxy. A device two proxies see is reported by both, and the connect goes
through the proxy that last saw it with the strongest signal. A proxy that
drops is reconnected with backoff (two seconds, doubling to a minute, cut
short by a scan that starts), and logged as `ble.esphome.proxy_unreachable`
when it does not answer and when the reason changes, not at every attempt; a BTP
session through it ends with `btp.ErrDisconnected`. The central implements
`ble.Reachability`: a device is a candidate while a connected, non-busy proxy
reports it and has a connection slot for it.

## Discovery and keys per device

A proxy does not have to be listed. ESPHome devices advertise their API over
DNS-SD as `_esphomelib._tcp.local` on the API port, named after the device
(`kitchen-proxy`), with TXT keys such as `version`, `mac` (twelve hex
digits), `config_hash`, `board`, and `api_encryption` when the device has an
API key. Whether a device is a Bluetooth proxy is not in that record: it is
in the feature flags the device reports once connected. `esphome.Discover`
therefore browses for a while, connects to each device once, and returns the
ones with active connections:

```go
names, err := discovery.Open(log) // client/discovery: the commissioner's DNS-SD cache
if err != nil {
	return err
}
defer names.Close()
keys := esphome.Keys{
	"kitchen-proxy":     kitchenKey, // by the device's name …
	"AA:BB:CC:DD:EE:FF": hallKey,    // … or by its MAC
}
proxies, err := esphome.Discover(ctx, esphome.Options{
	Logger:   log, // nil is slog.Default
	Discover: &esphome.DiscoverOptions{Browser: names, Keys: keys, Timeout: 3 * time.Second},
})
```

Keys are per device, by name or by MAC (any spelling; a name matches first).
A device without a key in `Keys` is not dialled: the plaintext API
authenticates neither side, so any host on the LAN that announces
`_esphomelib._tcp` and reports the proxy feature flags would otherwise carry
the commissioning's BLE stream. `DiscoverOptions.AllowPlaintext` admits
keyless devices on a LAN you trust; each plaintext proxy is then used only
when it answers plaintext and is logged as the warning
`ble.esphome.proxy_plaintext`. A proxy given to `NewCentral` by address is
used as given, with or without a key.
Every device left out — no key, a wrong key, no `bluetooth_proxy: active:
true`, unreachable — is logged on `Options.Logger` as
`ble.esphome.proxy_skipped` with the reason; `Options.Clock` paces the
browse and the connections. A central tries a device whose key was refused, or
that answered in plaintext although it has a key, again at every browse (every
five minutes, `DiscoverOptions.Rescan`), and logs it once: any host on the LAN
can announce its name. A device that states on the keyed connection that it is
no proxy for commissioning is tried again when its configuration changes.

A central keeps the discovered set current when `Options.Discover` is set:

```go
central, err := esphome.NewCentral(ctx, nil, esphome.Options{Logger: log,
	Discover: &esphome.DiscoverOptions{Browser: names, Keys: keys}})
```

It starts with the proxies it is given and the ones it finds, browses again
every `Rescan` (five minutes) and after every proxy loss, and adds or drops
proxies without touching a running connection: a new proxy joins
(`ble.esphome.proxy_discovered`), a known one whose address changed — a DHCP
lease — is followed by its name after the loss (`ble.esphome.proxy_moved`),
and one no longer advertised leaves once it has no connection
(`ble.esphome.proxy_removed`). A proxy given in the list stays regardless,
and a device advertised at its address is that proxy, not a second one. A
device refused for good (a wrong key, no key while `AllowPlaintext` is off,
no active connections) is dialled again only when its `config_hash`
changes. `NewCentral` fails when no proxy,
given or discovered, answers; with `Options.AwaitRadio` it opens then too, and
the next browse or scan finds what has come up.

The one-subscriber rule is unchanged: a discovered proxy is taken from Home
Assistant exactly as a listed one is.

## The reference controller

`ble/esphome/cmd/reference-controller` is the reference controller with
proxies. `pair` takes `--bluetooth-proxy host[:port][,key]`, repeatable,
which implies `--ble`; `--bluetooth-proxy-discover` finds the proxies over
DNS-SD as well, with `--bluetooth-proxy-key name=key` (repeatable, the name
a device name or a MAC) for their keys. `@file` reads a key from a file, so it
is not on the command line, which the machine's other users see; without the
flag the keys come from `GOFABRIC_BLUETOOTH_PROXY_KEYS` (`name=key`, separated
by spaces):

```sh
cd ble/esphome && go build -o reference-controller ./cmd/reference-controller
./reference-controller pair --bluetooth-proxy proxy-office.local,@office.key \
  --code MT:-24J0AFN00KA0648G00 --wifi-ssid lab --wifi-credentials secret12
./reference-controller pair --bluetooth-proxy-discover \
  --bluetooth-proxy-key kitchen-proxy=@kitchen.key \
  --code MT:-24J0AFN00KA0648G00 --wifi-ssid lab --wifi-credentials secret12
```

## Testing

`ble/esphome/esphometest` is an in-process proxy speaking the API over a
loopback listener, plaintext or Noise, in front of `controller/ble/bletest`'s
peripherals. Its `Network` is an in-memory DNS-SD network the fake proxies
advertise on as ESPHome devices do; a `discovery.Names` on `Network.Conn()`
browses them. The commissioner's BLE tests run against it unchanged but for
the central — once with the proxy listed, once discovered. A
`fabrictest.Device`'s `BLE()` is the peripheral to put behind the fake proxy
([Testing in process](testing-in-process.md#ble)).
