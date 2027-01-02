# Getting started: the controller side

The controller role pairs Matter nodes onto a fabric this module owns. It
then reads, writes, invokes and subscribes on those nodes. It entered the
module in stages under [ADR 0020](../adr/0020-commissioner-and-controller-role.md)
and lives under `controller/`. This page builds the stack, pairs a node and
uses it. The program is `examples/quickstart-controller/main.go`. The
complete tool, with every command, is `examples/reference-controller`.

## The stack

`controller.New(ctx, controller.Config{…})` builds the controller in one
call. It is the role's composition root (ADR 0026 principle 2): it
applies the database schemas and assembles the nine parts in the order
the reference controller's `openStack` builds them:

| Step | Package | What it is |
| --- | --- | --- |
| Database | `store`, `controller/client/sqlstore` | the settings table and the client images; both schemas applied |
| Certificate authority | `controller/ca` | the fabric's root of trust; issues our NOC and every node's |
| Fabric | `controller/commissioner` (`NewFabric`) | our operational identity on the fabric |
| Socket | `transport/udp`, `client/exchange` | one UDP socket; sessions and exchanges with MRP |
| DNS-SD | `client/discovery` | the browser for commissionable and operational records |
| Peers | `client/peer` | the nodes of our fabrics, with CASE on demand |
| Subscriptions | `client/interaction` | the registry of client subscriptions |
| Commissioner | `controller/commissioner` (`New`) | PASE, attestation, CSR, NOC, CommissioningComplete |
| Registry | `controller/client` | one image per remote node, persisted |

`Controller.Close` tears the stack down in reverse; the database stays
the host's. Once `Close` has begun, the controller's methods answer
closed: `Pair`, `Discover` and `VendorInfo` return an error wrapping
`ErrClosed`, the accessors (`Registry`, `Nodes`,
`Peers`, `Commissioner`, …) their zero result; `Fabric`, `Clock`, `TCP`,
`Addr` and `TCPAddr` keep their values, and a second `Close` waits for
the first. Give `Close` a context with a limit, and the supervisor that
kills the process a longer one. A `New` that fails closes what it opened
within 5 s. `Config` takes:

- `DB` (required): `controller.OpenDB(path)` opens a SQLite file with the
  module's own pure-Go driver (foreign keys on, a 5 s busy timeout, the
  write-ahead log), so the program imports no driver; a host may open the
  database itself with the driver of its choice.
- `Attestation` (required): the PAA trust store. There is no default, so
  a controller never trusts the test PAAs by accident.
  `attestation.TestStore()` is for development devices;
  `controller.ProductionTrust(opts)` is the production set of the DCL snapshot
  embedded in the module, without the test roots and without a network;
  `controller.Trust(mode, opts)` builds the store of any `attestation.TrustMode`
  in one call (`Development` adds the CSA test PAAs to the snapshot) and
  returns an error for the zero value or an unknown mode, so a mode left
  unset never becomes a store; `attestation.None` gives a store that
  checks no chain, as `attestation.Unchecked()` does. The store is a
  `controller.TrustStore`, to which the host adds
  [revocations and roots of its own](#a-hosts-own-revocations-and-roots). A host
  with a trust flag hands `attestation.ParseTrustMode`'s result to it;
  a controller that also asks the online ledger layers a
  `dcl.CertificateStore` over it with `attestation.Trust`.
- `Listen`, `VendorID` (0 is the test vendor 0xFFF1), `Label`, `Logger`,
  `Node` (every client node's `client.Config`).
- `ManualStart`: false starts the commissioned nodes, as matter.js's
  controller connects them on start. A program that only pairs or reads
  once sets it.
- `Interfaces`: the host interfaces the controller is held to, by name; empty
  is every interface ([network interfaces](#network-interfaces)).
- `Clock` and `OpenListener`: the stack's time source (nil is the system
  clock) and a function that opens the UDP socket to serve on in place of
  `Listen`. The controller calls it again when the socket failed for good
  ([health](../guides/operations.md#health)). A test
  passes both (on a loopback site `Listen` in place of the socket):
  `fabrictest.Site.ControllerConfig(opts)` returns a `Config`
  wired to the site — its network, its DNS-SD answers, its fake clock and
  a database of its own — so the program's own `controller.New` runs on
  the site (see [testing in process](../guides/testing-in-process.md)).
- `CAKey`: the certificate authority's root key held outside the
  database, a P-256 `crypto.Signer` (a key file through
  `controller/ca/keyfile`, an HSM, a KMS). nil keeps the root key in the
  database; with it, a stored root private key leaves the database and its
  files, but not the copies made of them before
  ([security](../security.md#sealing-at-rest)).

`Controller.Registry`, `Controller.Commissioner`, `Controller.Fabric` and
`Controller.Peers` are the role's seams
([advanced seams](../guides/advanced-seams.md)). The reference controller
builds on `controller.New`: it composes its trust set
(`attestation.Trust` over the DCL snapshot and the online ledger) into
`Attestation`, opens its CA key file into `CAKey` and its socket through
`OpenListener`, and pairs through `Controller.Pair`, over BLE with
`PairOptions.BLE`. It runs no second node: its `group` commands send as
the controller's own identity (`Controller.Groups`) and `ota serve` serves
images from the controller's own tree (`Config.OTA`), both under
`Fabric().RootNodeID` — the "own node" of earlier releases was retired
in v0.18.0.

*Source: `controller/controller.go`, `controller/open.go`, `fabrictest/controller_config.go`, `examples/reference-controller/cli/stack.go` (`openStack`), `examples/reference-controller/cli/self.go`, `examples/reference-controller/cli/group.go` (`Controller.Groups`), `examples/reference-controller/cli/pair.go` (`cmdPair`), `examples/quickstart-controller/main.go`.*

## The program

<!-- program: examples/quickstart-controller/main.go -->
```go
// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command quickstart-controller is the smallest Matter controller on
// go-fabric: it keeps one fabric in a SQLite file, pairs a node by its QR or
// manual code, reads its NodeLabel, toggles its endpoint 1 OnOff and prints
// the OnOff reports of a subscription until Ctrl-C.
// docs/getting-started/controller.md walks through it; the reference
// controller (examples/reference-controller) is the complete tool.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
)

func main() {
	dbPath := flag.String("db", "quickstart-controller.db", "the SQLite file holding the fabric and the paired nodes")
	code := flag.String("code", "", "pair the node with this QR (MT:…) or manual code first")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *dbPath, *code, nil)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run opens the controller, pairs the node code names — and then uses
// that node — or, without a code, uses the first node an earlier run
// paired. edit, when set, changes the controller's configuration (a test
// injects its DNS-SD cache); the program passes nil.
func run(ctx context.Context, dbPath, code string, edit func(*controller.Config)) error {
	db, err := openDB(dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	c, err := open(ctx, db, "[::]:0", slog.Default(), edit)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if code != "" {
		// This program exits; a resident host keeps the default subscription.
		paired, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{AutoSubscribe: client.AutoSubscribeOff})
		if err != nil {
			return err
		}
		return use(ctx, paired)
	}
	nodes := c.Nodes()
	if len(nodes) == 0 {
		return errors.New("no paired node: pass -code")
	}
	fmt.Printf("Using node %s, the first one paired before\n", nodes[0].ID())
	return use(ctx, nodes[0])
}

// openDB opens the SQLite file the controller keeps its fabric in, with
// the module's own driver.
func openDB(path string) (*sql.DB, error) { return controller.OpenDB(path) }

// open builds the controller over the database: the fabric (created on the
// first run, loaded afterwards), the socket, DNS-SD, peers, commissioner,
// registry — one call. The trust store is the CSA's test PAAs, for
// development devices; a production controller passes a DCL-backed one.
// A nil Config.Names opens the DNS-SD cache on the network; edit, when
// set, changes the configuration first.
func open(ctx context.Context, db *sql.DB, listen string, log *slog.Logger, edit func(*controller.Config)) (*controller.Controller, error) {
	cfg := controller.Config{
		Version:     controller.Matter16, // the Matter version it speaks
		DB:          db,
		Attestation: attestation.TestStore(),
		Listen:      listen,
		Label:       "quickstart",
		Logger:      log,
		ManualStart: true, // the program reads and subscribes itself
	}
	if edit != nil {
		edit(&cfg)
	}
	return controller.New(ctx, cfg)
}

// use reads, invokes and subscribes through the node's client image.
func use(ctx context.Context, n *client.Node) error {
	var read client.ReadRequest
	read.Attributes = []client.AttributePath{client.ClusterAt(0, basicinfo.ClusterID)}
	if _, err := n.Read(ctx, read); err != nil {
		return err
	}
	// The typed read: the image's values as the generated State.
	if info, _ := basicinfo.StateFrom(n.Endpoint(0).Cluster(basicinfo.ClusterID)); info.NodeLabel != "" {
		fmt.Printf("NodeLabel: %s\n", info.NodeLabel)
	}
	if _, err := n.Invoke(ctx, 1, onoffdef.ToggleRequest{}, client.InvokeOptions{}); err != nil {
		return err
	}
	sub, err := n.Subscribe(ctx, client.SubscribeRequest{
		Attributes:         []client.AttributePath{client.AttributeAt(1, onoffdef.ClusterID, onoffdef.AttrOnOff)},
		MaxIntervalCeiling: client.Interval(time.Minute),
		Updated: func(ctx context.Context, r *client.Report) error { // keep it short: it runs on the report's exchange
			if _, ok := r.Value(1, onoffdef.ClusterID, onoffdef.AttrOnOff); ok {
				st, _ := onoffdef.StateFrom(r.Values(1, onoffdef.ClusterID))
				fmt.Printf("OnOff: %v\n", st.OnOff)
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	defer sub.Close()
	select {
	case <-ctx.Done():
	case <-sub.Done():
	}
	return nil
}
```

```sh
go run ./examples/quickstart-controller -code MT:-24J0AFN00KA0648G00
go run ./examples/quickstart-controller          # the same node, next run
```

With `-code` the program uses the node `Pair` returned — on a database
that already holds nodes too, so a second device is not mistaken for the
first; without it, it uses the first node an earlier run paired and says
which.

`Version` is the controller's own Matter version, whatever the version of the nodes it pairs;
[Choosing a Matter version](../guides/choosing-a-matter-version.md) has the 1.7 preview.

The test opens the controller twice on one database and checks that the
second run is the same fabric. It also checks that a malformed code is
refused and that a valid code that no device answers ends at the deadline
with `controller.ErrNoDevice`. It hands the controller a DNS-SD cache on
which nothing answers through `controller.Config.Names`, the field a nil
value of which opens the cache on the network.

*Source: `examples/quickstart-controller/main_test.go`.*

The stack, the pairing and the toggle are also the
[`controller` package example](https://pkg.go.dev/thingfabric.dev/go-fabric/controller#example-package) on
pkg.go.dev; it needs a device on the network, so it is compiled and not
run. The [`ParsePairingCode` example](https://pkg.go.dev/thingfabric.dev/go-fabric/controller#example-ParsePairingCode)
runs and decodes the QR and manual code of the device page's program. The
same flow runs in process with the [`fabrictest` example](https://pkg.go.dev/thingfabric.dev/go-fabric/fabrictest#example-package).

*Source: `controller/example_test.go`, `fabrictest/example_test.go`.*

## The fabric

`ca.New` with a store keeps the root key and the certificate counter. The
CA saves after every certificate it issues, so serial numbers do not repeat
after a restart, nor after a `store.Restore`. `commissioner.NewFabric` with a store loads the stored
fabric record (fabric id, our node id, IPK, index, label, key and NOC). It
mints and saves a new record only when the store has none.

`controller.New` rotates the operational key on every start, as
matter.js's controller does for a fabric it keeps itself
(`commissioner.FabricAuthority.DefaultFabric` with rotation): a new key
pair and a new NOC from the same CA, under the same fabric id, node id and
CASE Authenticated Tags, saved over the old record. The peers trust the
new NOC as they trusted the old one. When the new one cannot be made or
stored, on a full disk for one, the controller says so at Warn
(`matter.controller.fabric.noc_not_renewed`) and in its start report
(`certificate-not-renewed`), goes on with the stored key and NOC, whose dates
it does not check, and tries again at the next start. So a controller whose database is
current starts on a disk that takes no write; one that has to create a fabric
or to migrate its database does not. An authority rotates a fabric once;
`FabricAuthority.CreateFabric` mints a new fabric and `OnFabricAdded`
reports it.

A host without a battery-backed clock may start the controller before it
knows the time. Certificates are dated by the host's clock, or by the
release's time and the newest one the database has seen when the clock is
behind it. The start report then carries `clock-implausible`.

Every certificate the CA issues is valid for ten years from its issue. The
controller's own is renewed at every start. A node gets a new one with
`Registry.UpdateOperationalCertificate`, which the host calls. Nothing renews
the root and the intermediate certificate: a new root is a new fabric, and
the devices are paired again. From a year before the end on the start
report carries `certificate-expiring`. This module does not refuse a
certificate for its dates.

A stored record wins over the configuration. A non-zero `FabricID` or
`RootNodeID` that differs from the stored record is `ErrFabricMismatch`.
That is why `controller.New` sets both fields to zero once a record exists.
`ca.SettingStore` keeps the CA under the settings key `controller.ca` and
the fabric under `controller.ca.fabric`.

The database therefore holds the fabric's private keys. Anyone with the
file controls every node paired to it.

*Source: `controller/ca/doc.go` (package doc), `controller/commissioner/fabric.go` (`FabricConfig`), `controller/commissioner/fabricauthority.go`, `controller/ca/persist.go` (`SettingStore`, `DefaultSettingKey`), `examples/reference-controller/README.md` (The database).*

## Pairing

`Controller.Pair(ctx, target, controller.PairOptions{})` commissions the
device `target` names:

| Target | The device |
| --- | --- |
| `controller.ByCode(code)` | the one a QR code (`MT:…`) or a manual pairing code names |
| `controller.ByPasscode(id, passcode)` | the one a discovery identifier selects and that takes the setup passcode, for a host without an onboarding code |
| `controller.Discovered(dev, passcode)` | one that `Controller.Discover` found, dialled at its addresses without a search |

What follows is the same for all three: the attestation policy, the
options, the progress reports, the diagnostic trace and the errors. With
`ByCode` it runs the four steps below. Its `OnAttestationFailure` rejects unless you set it, and
`AutoSubscribe: client.AutoSubscribeOff` leaves the node without the
default subscription. The
search for the device ends after
`controller.DefaultPairTimeout` (three minutes, matter.js's discovery
default) with `ErrNoDevice`, unless `PairOptions.SearchTimeout` sets
another bound or the context ends first; the
commissioning of a device that was found is not bounded by it, only by
the commissioner's own budgets and the context — and by
`PairOptions.CommissionTimeout` when set, which bounds the commissioning
after the search on its own (its end is an error that is
`context.DeadlineExceeded`).

1. **Decode the code.** `setup.DecodeQRCode` reads an `MT:` payload and
   gives the long discriminator. `setup.DecodeManualCode` reads 11 or 21
   digits and gives the short discriminator. Both give the passcode.
2. **Find the device.** `discovery.NewScanner(names).FindCommissionable`
   calls back for each device that matches the discriminator.
3. **Make a node.** `Registry.ForDevice` returns the registry's node for
   the discovered device, creating one when needed.
4. **Commission.** `Registry.Commission` runs PASE to the device's
   addresses, then the commissioning flow: ArmFailSafe, device
   attestation, CSR, NOC, the operational CASE connection, and
   CommissioningComplete. The record and settings are saved, and the node
   starts. `client.CommissionOptions.CommissionTimeout` bounds this step
   as `PairOptions.CommissionTimeout` bounds `Pair`'s commissioning: on
   the controller's clock, ended as a cancellation with an error that is
   `context.DeadlineExceeded`, and without effect once
   CommissioningComplete was sent, for the node's start too. The end of
   the context has no effect from there on either.

Several devices can have the same discriminator. Steps 2 to 4 therefore
run for every device the search finds, at once, and the first to accept
the passcode is commissioned. A device that refuses it does not end the
search, which goes on until `PairOptions.SearchTimeout`; when no device
took the passcode by then, the error wraps each device's own
(`handshake.ErrPasscodeMismatch`), and it is `ErrNoDevice` only when none
answered. A device is tried at each address it announces, for as long as
the search may run; `PairOptions.PASETimeout` sets a shorter bound for one
device.

`controller.ByPasscode(id, passcode)` runs the same search with an
identifier in the code's place: `discovery.ByLongDiscriminator`,
`ByShortDiscriminator`, `ByInstanceID`, `ByVendor`, `ByVendorProduct`,
`ByDeviceType`, `ByProduct` or `AnyCommissionable`, as
`Controller.Discover` takes them.

```go
_, err := c.Pair(ctx, controller.ByPasscode(discovery.ByLongDiscriminator(3840), passcode), controller.PairOptions{})
```

Each device the identifier selects gets the passcode tried on it. One that
refuses it has counted one of the 20 failed attempts after which it closes
its commissioning window, so use the narrowest identifier you have. The
search uses DNS-SD, and BLE with `PairOptions.BLE`; a BLE advertisement
carries no instance id and no device type, so these two are found over
DNS-SD only.

`controller.Discovered(dev, passcode)` takes a device a discovery found (a
`client.Device`) and runs from step 3, with `Discovery` 2.1 reported as
skipped. It tries this one device: when the passcode may belong to another
one with the same discriminator, use `ByPasscode`. The device names how it
is reached, so `PairOptions.BLE` and `PairOptions.Address` are
`ErrConfiguration`, as is a device without an address.

An invalid passcode is `ErrConfiguration` with both;
`controller.ValidatePasscode(passcode)` gives the same error up front.

`CommissionOptions` decides the rest:

- `NodeID`: 0 draws a random operational node id that no peer of the
  fabric has.
- `AutoSubscribe`: unless it is `AutoSubscribeOff` the node is kept live through one sustained
  wildcard subscription. The quickstart turns it off because it exits.
  It is the default subscription, narrowed by `DefaultSubscription`
  (`client.SubscribeOptions`); `Node.Subscribe` is a custom one beside it
  — the default for a host that wants the node's whole image kept,
  `Node.Subscribe` for paths of its own with its own `Updated`, or both.
  Both together need `DefaultSubscription.KeepSubscriptions`: without it
  the default subscription asks the node to drop the controller's other
  subscriptions each time it is (re-)established, and a custom one
  established with `ReplaceSubscriptions` drops the default.
- `NoInitialRead`: skips the initial read after commissioning.

`PairOptions.Progress` (a `func(context.Context, controller.PairingStep)`) follows the
pairing step by step: each step is reported `PairingStarted`, then
`PairingSucceeded`, `PairingFailed` with the error, or `PairingSkipped`.
One step has a report in between, `PairingUncancelable` (below).
The steps carry matter.js's numbers and names
(`ControllerCommissioningFlow.ts`): `GetInitialData` 0.1,
`GeneralCommissioning.ArmFailsafe` 7.1,
`GeneralCommissioning.ConfigureRegulatoryInformation` 8.1,
`TimeSynchronization.SynchronizeTime` 8.2 (skipped without `Config.Time`),
`OperationalCredentials.DeviceAttestation` 10.1,
`OperationalCredentials.Certificates` 11.1, `AccessControl` 15.1,
`NetworkCommissioning.Validate`, `.Wifi` and `.Thread` 16.1 to 16.3 (BLE
or a given network only), `Reconnect` 18.1 (the operational CASE
connection), `GeneralCommissioning.Complete` 20.1 and
`OperationalCredentials.UpdateFabricLabel` 98.1. matter.js names no step
for what comes before its flow; `Discovery` 2.1 (DNS-SD or BLE, skipped
with `PairOptions.Address` and a `Discovered` target) and `PASE` 2.2 are this module's names, and
they are reported first. `Subscribe` 21.1, also this module's, is
reported last: the node's start, its initial read and default
subscription. A failed step is the last report. The callback runs on `Pair`'s goroutine and must
not block: the pairing waits for it while the device's fail-safe runs. No
lock of the controller is held, so it may call the controller, but not wait
for the pairing's end. `commissioner.Options.Progress` is the same hook one
layer down.

`PairingUncancelable` is for a host that offers a cancel. Step
`GeneralCommissioning.Complete` reports it once, as the last thing before
`CommissioningComplete` goes out, and not again when the command is
retransmitted. A cancel of `Pair`'s context then comes too late:

- A cancel before it ends the pairing. The report does not come and the
  device is not told, so it drops the fabric.
- Once the report comes, the command follows, and the end of the context, its
  deadline too, changes nothing any more: not the answer that is waited for,
  not the node's start. `Controller.Close` ends both. A wait for the answer that it
  ends leaves an unfinished commissioning (below), which the next start names. The
  start also has an end of its own after five minutes.

When the node's start fails, or takes longer than those five minutes
(`client.ErrStartOverdue`), `Pair` returns the error with the node, and the
commissioning stands. The node then subscribes by itself once its device
answers, as any node whose device is off; with `AutoSubscribeOff` the host reads
it. One case needs the host: a hook of yours that has not returned in all that
time keeps the node from starting. Call `Node.Start` once the hook returned; it
does nothing on a node that is started.

The context is looked at once, right before the report. A cancel that comes
while the report is on its way is too late, and the report says so: take it as
the answer, and not the order of your own calls. The report does not say that
the device keeps the fabric; the end of the step does, or a
`*commissioner.UnconfirmedError`. The command waits for the callback to return,
and neither a cancel nor `Controller.Close` ends that wait. One that takes longer
than what is left of the fail-safe costs the commissioning.

A `Registry.Commission` with `FinalizeCommissioning` sends no
`CommissioningComplete` and does not make the report. The context ends it until
`FinalizeCommissioning` returned without an error, and has no effect from then on.

```go
_, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{
	Progress: func(_ context.Context, s controller.PairingStep) {
		log.Printf("%d.%d %s %s %v", s.Number, s.Sub, s.Name, s.Phase, s.Err)
	},
})
```

A `Pair` or `Commission` whose context ends — cancelled, or past its
deadline — after the PASE session was established does not leave the
device armed, and follows matter.js's cancel (`abort` option,
`ControllerCommissioningFlow`): the device armed its fail-safe with the
PASE session, and the commissioner sends ArmFailSafe
with expiry 0 over the session the commissioning still has (PASE, or
CASE after `Reconnect`), on a context of its own, and waits for the
device's answer at most 2 s after the cancel. It then returns the
cancel's reason — `context.Cause(ctx)` — not the error of the step the
cancel stopped; the returned error always matches the context's error
with `errors.Is` (`context.Canceled` or `context.DeadlineExceeded`),
and matches the cause too when the context was cancelled with one
(`context.WithCancelCause`). Each step checks the context before it
starts, so a step that does not watch the context is the last one to
run. The disarm does not wait for the device to have answered an
ArmFailSafe: the request may have armed the device (one that holds no
fail-safe answers the disarm with success and nothing happens). A
device left armed would refuse a new commissioning until the fail-safe
ran out.

Once `PairingUncancelable` was reported the context no longer stops
the commissioning: `CommissioningComplete`, every step after it and the
node's start run on a context the caller cannot end, only the controller's close — which drops the caller's deadline as
well; the exchange's own response timeout bounds each request — the
device's answer decides, and a failure of the command is reported as
itself. `CommissioningComplete` is sent on the unthrottled "unlimited"
network profile. With `FinalizeCommissioning`, a context that ended
before the hand-off starts none, and a hand-off already running is
handed the context; one that ignores it completes the commissioning.

A commissioning that fails for any other reason after the PASE session
was established — the device's terms not acknowledged, its attestation
refused, a refused or unanswered command — disarms the same way, with
the exchange's response timeout as the bound; a cancel that comes while
that disarm is pending ends the wait 2 s later and returns the cancel's
reason. Nothing is sent when the commissioning channel dropped or the
device stopped responding, once the device has confirmed
`CommissioningComplete`, or on a closed session; a re-arm already sent
is awaited first (cancelled when the context has ended), the
ArmFailSafeResponse is checked, and a disarm that fails is logged
(`matter.controller.commissioning.reset_failsafe_failed`) — the
fail-safe then expires on the device by itself.

A PASE session the commissioner gives up before its commissioning runs
is disarmed before it is closed as well — ahead of matter.js, which
only closes it (`BD-Matter-Commissioner-GivenUpPASEDisarmed`): one
established on a candidate after another candidate won the connection
(an aborted connection returns only once those are disarmed), a node id
claim lost to another candidate, and one that `EstablishPASE`'s
`ContinueAfterPASE` refuses. In a discovery race, a cancel after a
candidate won PASE goes to the winner's attempt, whose outcome then
decides.

*Source: `controller/commissioner/flow.go` (`execute`, `expireFailsafe`, `requestContext`, `cancelError`, `completeCommissioning`, `validateAttestation`), `controller/commissioner/commissioner.go` (`transitionToCase`, `disarmPASE`, `giveUpPASE`, `EstablishPASE`), `controller/commissioner/progress.go` (`StepUncancelable`), `controller/client/unfinished_commissioning.go` (`completeStep`, `pastTheCutOff`), `controller/commissioner/connection.go` (`launch`), `client/discovery/session_kinds.go` (`raceKind.onCancel`).*

A second `Commission` of a commissioned node is `ErrAlreadyCommissioned`.
A commission or decommission already running for that node is
`ErrFabricOperationInProgress`. `Registry.Decommission` sends RemoveFabric
to the node and then deletes it. If the node refused the removal, or the
removal was not confirmed, `Decommission` returns that error and keeps the
node. A node that refused, or to which the command never went out (also when
it closed the session just before), is commissioned as before. If the command went out and no answer came, nobody knows whether the
node left the fabric, and `Node.DecommissionUnfinished()` says so.

The removal is noted in the store before the node is told. When the store
refuses the note, `Decommission` returns `client.ErrStoreRefused` and the
node is not told. A host that stops before the outcome is stored, or after a
removal without an answer, finds the node again at its next start with
`Node.DecommissionUnfinished()`: still commissioned, with its address, but
not started. Ask for such nodes once
after start with `Controller.UnfinishedDecommissions()` (`Inventory` marks
them too) and decide, with the methods of `Controller.Registry()`:

- `Registry.Decommission` asks the node again,
- `Registry.Forget` drops a node you know to be off the fabric,
- `Registry.KeepCommissioned` takes the removal back; then start the node.

Two errors of a store that takes no writes, a full disk for one, say opposite
things, and neither matches the other:

| Error | The change | What to do |
| --- | --- | --- |
| `client.ErrNotPersisted` | took effect and is saved again by itself; a restart before that loses it | tell the user that the store needs room |
| `client.ErrStoreRefused` | was not made and will not be | make room and call again |

Tell them apart by the error alone and not by `Node.IsCommissioned`: a node whose
commissioning is unfinished counts as commissioned, and pairing its device again on a
full store returns that node with `ErrStoreRefused`.

The end of a commissioning is noted the same way. From its answer to
CommissioningComplete on a device keeps the fabric, also when this process
ends before it stored the node. So the node id and the address are stored
before the command goes out. A store that refuses them ends the
commissioning with `client.ErrStoreRefused`, and the device drops the
fabric: make room and pair it again. One that takes no write at all ends it
sooner with the same error, as the certificate authority cannot save its counter. A host that stops in that moment, or
whose device answers no more, with a status in place of its response, or that
no fail-safe is armed any more (`*commissioner.UnconfirmedError`), has the node with `Node.CommissioningUnfinished()`: commissioned, not
started. The next start logs it
(`matter.controller.client.registry.commissioning_unfinished`), its report
carries the finding `commissioning-unfinished`, and
`Controller.UnfinishedCommissionings()` lists such nodes (`Inventory` marks
them). A node whose commissioning still runs carries the mark too and is not in the
list; `Registry.OnNodeCommissioningUnfinished` tells when one ended this way. The device may be on the fabric or may have gone back on its
fail-safe's end. Decide with the methods of `Controller.Registry()`:

- `Registry.ResumeCommissioning` finishes it with the device, which it asks on a
  new session, and starts the node. `client.ResumeOptions.Progress` hears both
  steps, with the cut-off for a cancel as in a pairing. It fails while the device is off, and for good when the device
  dropped the fabric. In the second case the device says so, and `errors.As` finds its
  answer as an `*exchange.StatusReportError` in the error. Nothing authenticates that
  answer, and another device may have the address by now, so make sure before you
  forget the node,
- `Registry.Decommission` takes the fabric off the device and deletes the
  node,
- `Registry.Forget` drops a node whose device is not on the fabric. Until
  then its node id is not given to another device.

`Registry.UpdateOperationalCertificate` gives a commissioned node a new
operational key pair and the certificate (NOC) for it, as matter.js's
`ClientNode.updateOperationalCertificate`: under a fail-safe
(`CertificateUpdateOptions.Failsafe`, 30 s to 0xFFFF s, one minute by
default) the controller verifies the NOC the node reports, has it generate
a CSR, issues the new NOC from the fabric's CA with the node's CASE
Authenticated Tags, sends UpdateNOC and completes the fail-safe on a new
CASE session. It is a fabric operation like `Commission` and
`Decommission`: one at a time per node, the others answer
`ErrFabricOperationInProgress`. A failure is a
`*commissioner.CertificateUpdateError`: `Outcome` says whether the node
kept its previous certificate, reverted to it, has the new one in place,
or whether that is unknown (the node then reverts when its fail-safe
expires, unless the fail-safe was completed), and `FabricIndexOnPeer` the
fabric index the node reported; `errors.Is` matches
`ErrCertificateUpdateBusy` (another commissioner may hold the node's
fail-safe) and `ErrCertificateUpdateRefused`. `ctx` bounds the waits for a
CASE session and the decision to recover; the commands themselves run to
their response timeouts.

*Source: `controller/client/fabricops.go` (`Registry.UpdateOperationalCertificate`), `controller/commissioner/noc_update.go` (`Commissioner.UpdateOperationalCertificate`, `CertificateUpdateError`).*

A Wi-Fi or Thread device out of the box is found over BLE instead
([ADR 0024](../adr/0024-ble-commissioning-in-the-controller.md)):
`ble.NewScanner(central).Find` matches its advertisement by the same
discriminator, `ble.Dial` opens the BTP channel, and `Registry.Commission`
with `Options.Channel` runs PASE over it, then the network steps with
`Options.WiFiNetwork` or `ThreadNetwork`; operational discovery finds the
device over DNS-SD for CASE. While the `Reconnect` step waits for it, a
device that keeps its commissioning session open (concurrent connection)
is asked over that session what its network state is — its last
networking status, whether its network is connected, its Thread role,
network name and channel, the addresses of its operational interfaces —
first two seconds into the step, then every ten seconds. A change is
logged at Info (`matter.controller.commissioning.reconnect_probe`); the
routable addresses it reports (not link-local, not Thread mesh-local:
inside its mesh-local prefix or a routing or anycast locator) are
attempted over CASE at port 5540, each once, beside what discovery
delivers
(`matter.controller.peer.address_hinted`), so a Thread node whose border
router never publishes its operational record is still reached. The
report is the device's own statement and nothing verifies the addresses
in it, so what is taken from it is bounded: 8 operational interfaces —
NetworkInterfaces' list bound — with their at most 8 IPv6 and 4 IPv4
addresses, only addresses that name one other host (no loopback,
unspecified, multicast or IPv4 broadcast address), and at most
`peer.MaxHintedAddresses` (96, the product) hinted addresses per
connection process however many probes report new ones. A device may
list more than 8 interfaces, loopback and virtual ones among them, so
the 8 are chosen before they are counted: the interfaces with an
address the connection can use (routable as above) come first, in the
device's order, and only the slots they leave go to the others, whose
addresses are logged and not attempted. One address in the report is
more than the device's statement — the one the commissioning session
itself runs on, when the session runs over IP and the address is
routable: the interface that names it is taken before any other, and it
is the first address handed to the connection. What is passed over is
logged: usable interfaces past the eighth with a changed report
(`matter.controller.commissioning.reconnect_probe_interfaces_dropped`),
addresses past the bound once per connection process
(`matter.controller.peer.address_hint_limit`).
A `Reconnect` that fails names the device's last report, for example
`the device reports Thread role=Unassigned …, last networking
status=NetworkNotFound`; the pairing report keeps the report as data
too, and a device that reads as Thread `Leader` with no routable address
is diagnosed `thread-isolated-partition`, a stale dataset
([Troubleshooting](../guides/troubleshooting.md#thread-isolated-partition)).
A device that does not answer the probe changes nothing. The central on Linux is
`thingfabric.dev/go-fabric/ble/bluez`, a module of its own so the main
module never pulls its D-Bus dependency; the reference controller's BLE
build is its `cmd/reference-controller` (`pair --ble`, rights and BlueZ
version in the reference controller's README).

*Source: `examples/reference-controller/cli/pair.go` (`parseCode`, `networkOptions`, `cmdPair`), `ble/bluez/doc.go` (package doc), `controller/client/fabricops.go` (`CommissionOptions`, `Registry.Commission`, `Registry.Decommission`), `controller/commissioner/commissioner.go` (`Options`), `controller/commissioner/doc.go` (package doc), `controller/commissioner/progress.go`, `controller/client/registry.go` (`Registry.allocateIDLocked`), `controller/commissioner/reconnect_probe.go`, `client/peer/hint.go`.*

## Attestation and the DCL

The commissioner checks the device's attestation against a trust store:

- **`attestation.TestStore()`** (the quickstart's choice) holds the CSA
  test PAAs and accepts test certificates, which trusts the Matter test
  CD signer. It accepts the test devices that the reference bridge and
  chip-tool present.
- **`controller.Trust(mode, opts)`** holds the roots of the snapshot embedded in
  the module and takes what the host adds (below).
- **`attestation.Unchecked()`** checks no chain, as matter.js does without
  its DCL service. A nil store is refused.
- **`dcl.OpenCertificateStore`** is the opt-in trust store from the CSA
  Distributed Compliance Ledger. Nothing in `controller/dcl` reaches the
  network unless you construct a `dcl.Client` (package `dcl`) and hand it over. The ledger
  then learns the key identifiers of the PAAs, PAIs and CD signers of the
  devices you attest; no device identity, passcode or fabric key is sent.
  `CertificateOptions.Store` keeps its certificates between runs,
  `CertificateOptions.CRLStore` the revocation lists it accepted (in a
  directory with `dcl.DirectoryCRLStore`, or a store of your own behind
  `dcl.CRLStore`). With the lists kept, a revocation survives a restart while
  the ledger does not answer or its answer cannot be read in full, its list
  cannot be downloaded or an older one is served. A `Client` without
  a `CRLStore` is refused with `controller/dcl.ErrCRLStoreRequired`; a host that keeps
  nothing between runs passes a `dcl.MemoryCRLStore` and has this for the life
  of the process only.
  The store updates when it opens and then daily. An update that did not reach
  the ledger, or missed a root, is made again after a minute, and then after
  twice as long each time up to an hour. Until one went well, the refusal of a
  device whose root the store does not have (`attestation.PaaNotTrusted`) says
  that the last update was not complete, and why.
  An update also compares the roots with the ledger's list. A root the ledger
  lists no more is withdrawn: it stays in the store
  (`CertificateMetadata.WithdrawnAt`, the warning `dcl.certificates.withdrawn`),
  and a device under it is refused with `attestation.PaaNotTrusted` until the
  ledger lists the root again. Hand the snapshot to
  `CertificateOptions.Snapshot` as well as to `attestation.Trust`, so that a root
  withdrawn since the snapshot was taken is refused from the first update on:

```go
snap, err := snapshot.Embedded()
// …
online, err := dcl.OpenCertificateStore(ctx, dcl.CertificateOptions{
	Client: client, Snapshot: snap, Store: certificates, CRLStore: lists,
})
// …
trust, err := attestation.Trust(attestation.Production, snap, online, attestation.TrustOptions{})
```

  A failed, empty or cut list withdraws nothing. Nor does one that lacks more
  than a quarter of 16 or more known roots: it is taken for incomplete and logged
  as `dcl.certificates.withdrawals_refused`. The snapshot is compared with a
  client of the ledger it was taken from only (`snapshot.Source().Ledger`), so
  behind a mirror under another URL the store withdraws the roots it fetched
  itself and no others. A `Store` belongs to one production ledger. A root the host
  added with `AddCertificate` as one of production is not withdrawn.

### A host's own revocations and roots

A host that knows more than the snapshot adds it to the
`controller.TrustStore` that `controller.Trust` returned. That works before
the controller is built and while it runs; the next pairing sees it.

```go
trust, err := controller.Trust(attestation.Production, controller.TrustOptions{Logger: logger})
// …
report, err := trust.InstallRevocationSet(data) // the script's JSON
outcome, err := trust.AddPAA(ctx, der, false)   // false: a root for tests
// …
c, err := controller.New(ctx, controller.Config{Version: controller.Matter16, DB: db, Attestation: trust})
```

- **`InstallRevocationSet`** takes the JSON that connectedhomeip's
  `credentials/generate_revocation_set.py` writes. A device whose DAC or PAI
  the set lists is refused (`attestation.CertificateRevoked`), with or without
  the online ledger. A set can only add revocations. One that does not read is
  an error that wraps `attestation.ErrInvalidRevocationSet` and names the entry,
  and none of it is installed. The report counts the entries, their serial
  numbers and how many of those were new.
- **`AddPAA`** takes one Product Attestation Authority certificate in DER. The
  last argument says what the host vouches for and has no default. `false` is a
  root for tests: trusted in `Development`, the error finding
  `TrustedAsTestCertificate` in `Production`, which a policy that rejects
  refuses. `true` is a root of production: every device it attests is genuine
  to this controller in both modes. Pass `true` only for an authority whose
  devices you would accept without the CSA's ledger. Each such root is logged
  as the warning `attestation.paa.production` on `TrustOptions.Logger`
  (`slog.Default()` when nil), which names
  a CSA test PAA as one: its private key is public. A certificate with the key
  identifier of a root the store has and another key is refused with
  `attestation.ErrPAAKeyMismatch`; when the store's own root does not parse, the
  error says that instead.

| Outcome of `AddPAA` | Meaning |
| --- | --- |
| `attestation.PAAAdded` | the store did not know the root |
| `attestation.PAAUpgraded` | a test root, the host's or one of the CSA test PAAs, is one of production now |
| `attestation.PAAKnown` | nothing changed: the store, its snapshot or the online ledger has the root, which keeps its certificate and its mark |

A root the ledger has withdrawn is not known in this sense: added by the host,
it is trusted on the host's word.

Neither changes whether the store accepts test certificates; the mode decides
that. Both live in memory, so the host adds them again at each start and
keeps its files: removing a file removes the trust at the next start. In
`attestation.None` both are refused with `attestation.ErrUnchecked`, as nothing
would be checked against them. Certification Declaration signers cannot be
added here.

To test that a root of yours lets a device in, take the material of
`fabrictest`: `Site.NewAttestationAuthority` makes a root (`PAA`), a device's
chain and declaration under it (`Material`), and a store that also takes the
declaration's signer (`TrustSigner`). The CSA's test material cannot show it in
`Production`, where the test signer is a finding of its own.

The snapshot also names the vendors offline: `snapshot.Vendors()` and
`snapshot.Vendor(id)` are the ledger's vendor records it was built with, as
`dcl.VendorInfo` (the one normalised vendor type, the one
`Controller.VendorInfo` serves too),
over matter.js's static vendors (the test vendors 0xFFF1–0xFFF4 and Nabu
Casa), so a vendor id resolves to a name without the network.
`make update-dcl-snapshot` refreshes them with the certificates (or alone,
`go run ./script/dclsnapshot -vendors-only`).

`Controller.VendorInfo(ctx)` is the vendor information service of a
running controller, matter.js's `DclVendorInfoService`: seeded from the
snapshot's vendors, refreshed from the ledger at once and daily, and after
a refresh that did not reach it from a minute up to an hour later, the
static vendors under every id the ledger does not name. An answer without
a vendor replaces no stored list.
`InfoFor(vendorID)`, `Vendors()` and `ProductInfoFor(ctx, vid, pid)` (the
ledger's device model as a UI shows it; absent for a product the ledger
does not have) answer; `Observe` reports every refresh. `Config.DCL`
(`controller.DCLConfig`) sets the ledger URL, a `dcl.Store` that keeps the
fetched vendors, the refresh period, and `Offline`, which keeps the
service off the network: it then serves the stored, seeded and static
vendors and answers every product as absent. `dcl.NewVendorInfoService`
builds one without a controller.

What the validator refuses follows matter.js and chip. The DAC and the
PAI must meet their certificate profile (Matter Core §6.2.2.3,
§6.2.2.4): version 3, basic constraints and key usage present and
critical, a PAI a CA with pathLen 0 and key usage keyCertSign and
cRLSign, a DAC no CA with digitalSignature alone; a VendorID or ProductID
attribute in the subject or issuer is exactly four uppercase hex digits
and appears once (the `Mvid:`/`Mpid:` commonName is read only when
neither attribute is present). A violation is
`PaiFormatInvalid` or `DacFormatInvalid`. The Certification Declaration
must meet its CMS envelope, `format_version` 1 and a defined
certification type (`CertificationDeclarationFormatInvalid`), and its
signer must be a CD signer: the CSA's five, 001–005, and the one for tests
are built in (`attestation.KnownCDSigner`); a
`dcl.CertificateStore` answers for a further signer only with a certificate
the CSA's own CA for them issued, which it fetches and
checks (`attestation.VerifyCDSignerCertificate`), while an
`attestation.StaticStore` answers with the CD signer keys its host put
there, unverified. A signer neither built in nor known to the store is
`CdSignerUnknown`. The test signer's CD under a store that
refuses test certificates is a
`TrustedAsTestCertificate` finding, and an official CD signed by it is
`OfficialCdSignedByTestSigner`.

PQC — ML-DSA keys (44 or 65) in a PAA and a PAI, ML-DSA
signatures on any attestation certificate, the DAC key on EC P-256 — is
implemented in `controller/attestation` over the standard library's
`crypto/mldsa`, but off, as in matter.js: an ML-DSA attestation
certificate is refused with `attestation.ErrMLDSAAttestationDisabled`
until a released Matter revision carries the feature. Operational
certificates stay EC P-256 either way.

The policy decides what a finding does:

| Policy | Effect on a finding |
| --- | --- |
| `attestation.Policy{}`, the same as `Policy{On: attestation.Reject}` | rejects the commissioning |
| `Policy{On: attestation.Accept}` | proceeds; each finding is logged |
| `Policy{On: attestation.AcceptUnjudged}` | proceeds, with a warning per finding: matter.js's behaviour without a policy |
| `Policy{Decide: …}` | your function decides alone |

The zero value rejects in `controller.PairOptions` and in
`commissioner.Options` alike. A device with a test certificate has findings, so
a development setup states its policy.

A rejection matches `commissioner.ErrAttestationRejected` through
`errors.Is`, besides `commissioner.ErrCommissioning`, so a host tells a
refused device from a network failure.

*Source: `controller/attestation/doc.go` (package doc), `controller/attestation/store.go` (`TestStore`), `controller/attestation/truststore.go` (`TrustStore`), `controller/open.go` (`Trust`), `internal/attestcert/profile.go`, `controller/attestation/cdsigners.go`, `controller/attestation/validate.go`, `controller/attestation/policy.go` (`Policy`), `controller/commissioner/commissioner.go` (`Context.Attestation`), `controller/dcl/doc.go` (package doc), `examples/reference-controller/cli/stack.go` (`openSnapshot`, `openTrust`, `attestationPolicy`).*

## The registry and the device view

The `client.Registry` restores every node its store holds when it is built.
`Registry.Start` starts the commissioned, enabled nodes only when
`RegistryConfig.AutoStart` is set. Use these calls to find a node:

| Call | Returns |
| --- | --- |
| `Get(id)` | the node with a local id (`peer1`, `peer2`, …) |
| `GetByAddress(fabric.AddressOf(nodeID))` | the node with a node id |
| `Commissioned()` | every commissioned node |

A `client.Node` is the controller's image of the remote node. The
controller has no device model of its own: the remote node's Descriptor
decides the endpoints and the generated cluster definitions decide each
cluster's shape.

| Call | Returns |
| --- | --- |
| `Endpoints()`, `Endpoint(n)` | the image's endpoints |
| `Endpoint.DeviceType()`, `Endpoint.Device()` | the device type id, and its definition when known |
| `Endpoint.Clusters()`, `Endpoint.Cluster(id)` | the clusters |
| `<cluster>def.StateFrom(Endpoint.Cluster(id))` | the cluster's typed `State`, and the attributes the image lacks |
| `Cluster.Decoded(attr)` | one attribute value, untyped: a struct as its generated type, any other value at its widest Go type (a uint8 as `uint64`) |
| `Cluster.Value(attr)` | the raw TLV tree |

The typed read is the generated `StateFrom` of each `<cluster>def`
package. It fills the same `State` the device side's typed server reads,
through the same generated code, so a value has its attribute's own type.
It takes any `spec.Values`: a cluster of the image, or one cluster of a
report (`Report.Values(endpoint, cluster)`).

What a device sends is decoded as it is, as in matter.js: a response, an
attribute or an event out of the model's range, or longer or shorter than the
model allows, reaches the program. A value of another TLV type, a number
wider than its Go field and a structure without a mandatory field do not
decode; the raw node is there all the same. **Check a bound before you rely on
it**, before an index or the size of a key. The nodes of `Cluster.Value`, of a
report and of a response's `Fields` carry this with them (`spec.Received`); a
node a program reads from bytes itself is held to the model unless it reads it
as received (`spec.InReport.ReadElement`) or marks it the same way.

The image is persisted with `controller/client/sqlstore`, so a later run
starts from what the last one saw.

*Source: `controller/client/doc.go` (package doc, The data model), `controller/client/registry.go` (`RegistryConfig`, `NewRegistry`, `Registry.Start`), `controller/client/endpoint.go` (`Endpoint`), `controller/client/cluster.go` (`Cluster`, `Cluster.Decoded`, `Cluster.Value`), `cluster/spec/received.go` (`Received`), `examples/reference-controller/cli/pair.go` (`printDevice`).*

## Read, write, invoke, subscribe

All four go through the node and its CASE session. The peer set
establishes CASE when no session is live. Their types are
`controller/client`'s own: `AttributePath`, `EventPath` (built with
`client.AttributeAt`, `client.ClusterAt`, `client.EventAt`), the
generated requests or a `CustomRequest` for an invoke, `ReadRequest`, `SubscribeRequest`, `Report`,
`WriteRequest`, `InvokeOptions`, `Result` and `StatusError`. Each type's
doc comment names the fields a host sets.

- **Read.** `Node.Read` applies the report to the image and returns it.
  Its paths are promoted fields (`req.Attributes = …`). Unless
  `IncludeKnownVersions` is set, the cached data versions go along
  as filters, so the peer sends only clusters that changed. When a
  subscription reports an attribute while the read is under way, the image
  keeps the reported value; the returned report has the answer as the device
  sent it.
- **Write.** `Node.Write` takes `client.WriteRequest`s, each a path and a
  value. The value is a generated struct or request, a `spec.List`, or a
  scalar `spec.Value` (`spec.Int16(2250)`, `spec.Uint8(20)`,
  `spec.Uint(onoffdef.StartUpOnOffToggle)`), or the null of a nullable
  attribute, `spec.NullOf[uint16]()`.
  `DataVersion` makes a write conditional. The write goes to the peer
  only, and the image follows when the peer reports the new value. A write
  too long for one message goes in chunks, each answered by its own
  WriteResponse, the statuses concatenated; a timed write must fit one.
  An entry of a fabric-scoped list goes without its `FabricIndex`, whatever
  the value holds: the device puts it on the fabric of the session.
  A fabric-scoped list (ACL, Binding, GroupKeyMap) is changed with
  `client.UpdateFabricScopedList(ctx, n, path, update)`: it reads the
  fabric's entries in their generated type, hands them to `update` and
  writes the result back. An entry the device reports without its
  `FabricIndex` ends the call with nothing written. The device replaces only this fabric's entries, so the list
  `update` returns is the fabric's whole list — for the ACL it keeps the
  administrator's entry. Read and write are two interactions, not one.
- **Invoke.** `Node.Invoke` takes the endpoint and the request: the
  generated request type (`onoffdef.ToggleRequest{}`), which names its
  cluster and command, so the path is derived from it and cannot name
  another command. A command the generated packages do not carry (a
  vendor cluster, fields from `client.EncodeJSON`) goes as a
  `client.CustomRequest{Cluster, Command, Fields}`.
  `InvokeOptions{Timed: true}` sends a TimedRequest first.
- **Subscribe.** `Node.Subscribe` takes a `client.SubscribeRequest`, which
  carries the paths as `ReadRequest` does (`client.SubscribeRequest{Attributes: …}`);
  `IncludeKnownVersions` keeps the cached versions out of the first and
  every later request. It applies each report to the image before
  `Updated` sees it. `Updated` runs on the goroutine that reads the report,
  inside the report's exchange, so keep it short. The reference controller
  hands each report to a channel. `Sustain` re-establishes a subscription
  that was lost (`&client.SustainOptions{}`; its fields set the retries and
  hooks). `Subscription.Close` ends it, and so do the node's
  `Close` and `Disable`; `Done` is closed then. A subscription given up
  while the peer primes it is answered `INVALID_SUBSCRIPTION`, so the
  device keeps none for it.

*Source: `controller/client/surface.go`, `controller/client/interact.go` (`ReadRequest`, `Node.Read`, `Node.Subscribe`), `cluster/spec/value.go`, `client/interaction/subscribe.go` (`SubscribeRequest`), `client/interaction/handler.go` (`Subscriptions.handleReport`), `examples/reference-controller/cli/interact.go` (`cmdSubscribe`).*

## More of the facade

The calls below cover what a resident controller program (a daemon that
serves other clients) needs beyond pairing and the four interactions.
Each names its matter.js counterpart in its doc comment.

### Observers per node

Each event of a node has its own registration: `Node.OnChanged`,
`Node.OnEvent`, `Node.OnSubscriptionAlive`, `Node.OnConnectionStateChanged`
and the rest, each `func(…) (stop func())`, as matter.js gives each paired
node its own events. `Controller.Registry()` carries the same events for
every node of the registry, the node first (`Registry.OnNodeChanged(func(n
*client.Node))`, `Registry.OnNodeEvent(func(n *client.Node, e
client.RecordedEvent))`, …), so a host attributes a report, an event or a
subscription signal to its node. Observers run in the order they were
registered, a node's own before the registry's; the controller's trace and
update manager register first. A registration sees the events from the
moment it is made: a host that observes its nodes from their start sets
`Config.ManualStart`, registers, and calls `Registry().Start`. A panicking
observer is contained and logged; the others still run.

The observers of a subscription report run on the node's ordered job queue,
after the report's StatusResponse, so a hook may block without holding the
peer's exchange. `Node.Stop` and `Node.Close` (and with them
`Registry.Stop`, `Decommission`, `Forget` and `Close`) drain that queue
within their context, so an observer must not call them. An observer still blocked
when the context ends makes them return the context's error: the node is
offline and its flush timer stopped, and the queue runs its jobs to their
end and then the store's final flush as its last job — the stop completes
by itself when the observer returns. A second `Node.Stop`, `Node.Close`,
`Registry.Stop` or `Registry.Close` waits for it within its own context
and returns nil once it is complete. A database closed before the observer
returned loses that final flush; the write is refused once and not
retried. A node whose stop failed is not erased and stays in the
registry. `Node.Start` and `Node.SetDefaultSubscription` wait for the
queue as well, before the cache adopts a fabric filter, and within their
context: a `Start` that returns the context's error has not started the
node, a `SetDefaultSubscription` that does has not replaced the default
subscription — the one a started node held has ended — and either call
can be made again.

*Source: `controller/client/observers.go`, `controller/client/node.go` (`Node.Stop`), `controller/client/jobs.go`.*

### How often values are written

By default each change of a cluster that a report brings is one commit of the
client store. Fifty sensors that each report one changed cluster a minute make
72,000 commits a day, and a meter that reports every second 86,400. On an SD
card or another flash medium set `FlushInterval` in the controller's
`Config.Node`, for example to 30 seconds: the changed clusters of a node are
then written together once an interval, and when the node stops. A crash loses
the values of the last interval only, and the node reports those again, because
the stored DataVersion is the older one too. A node's commissioning record, its
settings and its ICD registration are written at once in any case.

A write the store refuses is not lost: it is made again with the next write, and
by itself after a minute and then after twice as long each time, an hour at
most.

*Source: `controller/client/config.go` (`Config.FlushInterval`), `controller/client/cache.go` (`persister`), `controller/client/entry_writes.go`.*

### JSON values

A host that speaks JSON to its own clients reads and builds values
without a TLV type. `client.Value` is the decoded tree the role hands out
(an attribute value, an event's data, a command response's fields);
`client.Encodable` is what a write or an invoke takes. The type comes from
the generated cluster definitions:

| Call | The type of |
| --- | --- |
| `client.AttributeField(cluster, attribute)` | an attribute's value (a global attribute for any cluster) |
| `client.CommandField(cluster, command)` | a request command's fields |
| `client.ResponseField(cluster, command)` | a response command's fields |
| `client.EventField(cluster, event)` | an event's data |

`client.DecodeJSON(field, value, form)` renders a value in the forms of
matterjs-server's WebSocket API: `client.TagBased` keys a struct by its
field ids (`{"0": true}`, the attribute form), `client.NameBased` by its
camelCase names (`{"newPosition": 1}`, the form of command fields and
event data); bytes are standard base64, integers JSON numbers (64-bit ones
in full), lists arrays, null a nullable value's null; a member the model
does not name is left out. `client.EncodeJSON(field, raw)` reads either
key form (names compared without regard to case, or decimal ids) and
base64 bytes; null for an optional member that is not nullable counts as
left out, and a mandatory member a command's fields leave out takes the
specification's fallback, as matter.js's `MandatoryDefaultValue` computes
it (0, false, empty; an enum stays required). A value of an element no
definition names is untyped: a struct keyed by its context tags. A value
that does not fit is `client.ErrJSONValue`. Every cluster of the Matter
1.6.1 model has a definition, AccessControl, OperationalCredentials and
GroupKeyManagement included (their servers are hand-written; their
packages carry the definition and the typed state only), so an ACL entry
or a fabric list reads and writes typed. A cluster outside the model is
untyped until the program registers a definition, a `*spec.Cluster`. That is
one call before `controller.New`:

```go
import "thingfabric.dev/go-fabric/cluster/custom/unittesting"

spec.Register(unittesting.Definition) // chip's cluster for tests, 0xFFF1FC05
```

The module has no definition of a vendor's cluster. A program brings those its
devices need, and `spec.RegisterExtension` takes what a vendor adds to a
standard cluster. [Custom clusters](../reference/custom-clusters.md) says how
to generate them from a snapshot, and where to find some that exist.

Importing the package registers nothing, since the registry is the
process's: a server of that id in the same program is decoded by the
definition too, and a second definition of one id panics.

The JSON is written as
JavaScript's `JSON.stringify` writes it: `<`, `>` and `&` are not escaped,
and there is no trailing newline.

### Discovery

`Controller.Discover(ctx, id, timeout)` searches DNS-SD for the
commissionable devices a `discovery.Identifier` selects
(`ByLongDiscriminator`, `ByShortDiscriminator`, `ByVendor`,
`ByVendorProduct`, `ByDeviceType`, `ByInstanceID`) until the timeout passes
on the controller's clock (0 is 15 minutes, matter.js's default), and
returns every device found, each once. The end of the search is no error.
`Controller.DiscoverWith(ctx, id, timeout, controller.DiscoverOptions{First:
true})` returns the first device that answers with an address instead, as
soon as it answers — matter.js's `Peers.locate`; none before the timeout is
an empty result. The reference controller's `discover --first` uses it.

Both run on a discovery session of `client/discovery`, the shape of
matter.js's controller discovery: `discovery.FindAll` (ContinuousDiscovery:
every device until the timeout, `Stop` or the context ends; a callback per
device), `discovery.FindInstance` (InstanceDiscovery: the first device),
and the PASE races `discovery.Race`, `discovery.CommissioningRace` and
`discovery.PASERace` (ParallelPaseDiscovery, CommissioningDiscovery,
PaseDiscovery): every device found gets an attempt, one second apart while
one runs and at most 16 s after it was found, at most 16 at once — a later
one takes the place of the oldest attempt whose device has not answered PASE
yet (`discovery.AttemptAnswered`) — and the first to establish PASE wins;
the others are cancelled. A session runs
on `discovery.Transport`s — `discovery.IPTransport` over DNS-SD,
`ble.Transport` over a BLE scanner — selected by the payload's discovery
capabilities (`discovery.SelectTransports`: the IP network always, BLE where
the payload names it). `Session.Cancel(reason)` and the end of the
context interrupt it, `Session.Stop` ends the search with the result it
has, `Session.Wait` returns the outcome once every attempt has finished. A
session that ends without a result reports why: `ErrDeviceNotDiscovered`,
`ErrDiscoveryIncomplete` (found, but no attempt won and none failed),
`ErrNoDiscoveryTransport`, or an `*AggregateError` of the transports' or
the attempts' own errors.

### Pairing by address

`PairOptions.Address` (a `*net.UDPAddr`) pairs a device at that address
without DNS-SD: no advertisement is needed, the code supplies the passcode
and its discriminator is not checked. `controller.DeviceAt(addr)` is the
`client.Device` of an address alone — no instance id, no TXT record — and
a supported input of `Registry.ForDevice`, which creates a new node for
it, as matter.js commissions a `knownAddress`. `Address` with `BLE` is
`controller.ErrConfiguration`.

### Terms and conditions

A device that serves GeneralCommissioning's TermsAndConditions feature
refuses CommissioningComplete until the commissioner acknowledged its
terms. `PairOptions.TermsAndConditions` (a
`*commissioner.TermsAndConditionsAcknowledgement{Version, Acknowledgements}`)
carries the user's acknowledgement; the commissioning sends it with
SetTCAcknowledgements after the regulatory configuration. The information
step reads the device's requirement — TCMinRequiredVersion,
TCAcknowledgementsRequired and TCUpdateDeadline — and when the device holds
no satisfying acceptance and the option is absent or names a lower
version, `Pair` fails right after that step, before the commissioner arms
the fail-safe or sends AddNOC — it only expires the fail-safe the device
armed with the PASE session, so the next `Pair` is accepted at once —
with a `*commissioner.TermsRequiredError`: `Version` is the
version to acknowledge, `Deadline` the TCUpdateDeadline in Matter epoch
seconds (nil when null). The error names no acknowledgement bits: a device
serves no attribute naming the bits it requires, so they come from the
terms the host shows. A host shows the terms and pairs again
with the acknowledgement:

```go
_, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{})
var terms *commissioner.TermsRequiredError
if errors.As(err, &terms) {
	// show the vendor's terms of version terms.Version, then
	_, err = c.Pair(ctx, controller.ByCode(code), controller.PairOptions{
		TermsAndConditions: &commissioner.TermsAndConditionsAcknowledgement{Version: terms.Version, Acknowledgements: accepted},
	})
}
```

Every GeneralCommissioning command the device refuses — ArmFailSafe,
SetRegulatoryConfig, SetTCAcknowledgements, CommissioningComplete — is a
`*commissioner.GeneralCommissioningError` with the `Command` and the
device's `Code` (`RequiredTcNotAccepted` for a missing bit). Both errors
match `commissioner.ErrCommissioning`. matter.js and connectedhomeip read
no terms requirement; the early failure is this module's (*Ahead of
matter.js*, `BD-Matter-Commissioner-TermsRequirementRead`).

*Source: `controller/controller.go` (`PairOptions.TermsAndConditions`), `controller/commissioner/flow.go` (`readTerms`, `checkTerms`), `controller/commissioner/errors.go` (`TermsRequiredError`, `GeneralCommissioningError`).*

### Pairing codes

`controller.ParsePairingCode(code)` decodes a QR code (`MT:…`) or a manual
code with matter.js's validation: `Manual`, `Version`, `VendorID`,
`ProductID`, `Flow`, `Capabilities` (the discovery bitmap), `Discriminator`
(the long one of a QR code, the short one of a manual code), `Passcode` and
`HasExtra` (the QR code carries TLV data). `PairingCode.Identifier()` is
the discovery selector. A code it refuses is `controller.ErrPairingCode`,
and `Pair` returns the same error for the same code.

### The onboarding code inventory

A device's QR code or manual pairing code is needed again after a factory
reset, and it cannot be read from a commissioned device: the device holds a
verifier, not the passcode. The controller can keep the code instead.

- `Config.KeepOnboardingCodes` keeps the code of every commissioning `Pair`
  completes (`client.OnboardingPaired`). It is off by default. A code is
  kept only when the device advertised Basic commissioning mode (CM=1): the
  code of an Enhanced Commissioning Window (CM=2) was minted by the
  administrator that opened the window and ends with it, and a pairing by
  `PairOptions.Address` sees no advertisement, so the module cannot tell
  the two apart — attach that code afterwards.
- `Node.SetOnboardingCode(code)` attaches the code printed on a device that
  is already commissioned — typed, scanned or decoded from a photograph by
  the host; the module takes the text. The code is validated like a pairing
  code (`client.ErrOnboardingCode`) and compared with the node: vendor and
  product id with its Basic Information (or what it advertised), the
  discriminator with the one it advertised (a manual code's four bits with
  the upper four) when it was last seen commissionable in Basic mode — not
  after an Enhanced Commissioning Window, whose discriminator is the
  window's, and not for a node paired by address. A difference is `client.ErrOnboardingMismatch` and
  nothing is stored; a side the node does not know is skipped, and
  `OnboardingCode.Checks` names the checks that ran (vendor, product,
  discriminator — each its own bit). No check proves the passcode — a
  commissioned device offers no way to test one — so an attached code is
  `client.OnboardingAttached`; attaching the very code the node was paired
  with leaves it as paired. Nor does a check prove the unit: the code of
  another device of the same product with the same discriminator passes
  all three.
- `Node.OnboardingCode()` reads it, `Node.ClearOnboardingCode()` removes it;
  it is deleted with the node (`Forget`, `Decommission`, `Erase`).
- `Controller.Inventory()` lists every commissioned node with its node id,
  NodeLabel, vendor and product name, serial number and the two forms to
  show or print: `QRCode` (`MT:…`) and `ManualCode`. A stored QR code yields
  both; a stored manual code yields itself and no QR code, because it
  carries four of the discriminator's twelve bits and no commissioning
  flow. Both are `client.SecretCode` values: `Reveal()` returns the text.
  Drawing the QR image is the host's.

The code is a secret: with it and physical access to the device (a factory
reset) anyone can commission it. It is stored in the controller database
beside the fabric's keys and held as a `client.SecretCode`, which renders
as `redacted` under every `fmt` verb, in a log record, in `encoding/json`
and wherever a `TextMarshaler` is taken — also inside a host's own struct.
`Reveal()` is the one way to the text; what a host does with the result
(an export, an API response) needs the protection the database has. See
the [security model](../security.md#controller-side).

*Source: `controller/client/onboarding.go`, `controller/inventory.go`,
`controller/controller.go` (`Config.KeepOnboardingCodes`),
`controller/client/fabricops.go` (`CommissionOptions.OnboardingCode`).*

### The commissioning window

`Node.OpenCommissioningWindow(ctx, timeout, client.WindowOptions{})` opens
an enhanced commissioning window on a paired node so another administrator
can add it, as matter.js's `openEnhancedCommissioningWindow` does: a window
open before is revoked, a random discriminator and passcode are drawn, the
PAKE verifier is derived over a random 32-byte salt at 1000 iterations, and
`OpenCommissioningWindow` is sent (timed). The `client.CommissioningWindow`
it returns carries the manual code, the QR code, the passcode, the long
discriminator, the node's vendor and product id and the timeout (0 is
`client.DefaultWindowTimeout`, 900 s). `WindowOptions{Basic: true}` opens a
basic window, in which the node takes its own passcode; a node without the
Basic feature is `client.ErrNoBasicWindow`.
`Node.RevokeCommissioningWindow(ctx)` closes a window and reports whether
one was open.

### Batched invokes

`Node.Invoke` batches by itself when the peer takes more than one path per
InvokeRequest (its `MaxPathsPerInvoke`): single commands invoked within one
batch window share an InvokeRequest, numbered by CommandRef, and each
caller gets its own answer — matter.js's batcher. The window is
`InvokeOptions.BatchDuration`; 0 is matter.js's default, the commands
invoked concurrently. Batches form per network profile and go one after
the other; a command for endpoint 0, or one with its own options (timed,
suppressed response, expected processing time, extended fail-safe
timeout, MRP delay, Large Message, `NoBatch`) goes on its own and at once.
Two commands for one path go into different batches. Cancelling a
command's context abandons that command only; the batch's exchange stops
once every command in it is abandoned.

`Node.InvokeBatch(ctx, []client.CommandRequest, opts)` sends several
commands (each an `Endpoint` and a `Request`) and returns one `Result` per command, in their order. The
commands go in batches of the peer's `Node.MaxPathsPerInvoke()` (its
session parameters; 1 when it reported none), each batch on an exchange of
its own, in parallel, as matter.js splits an invoke. A command's own status
is its `Result.Status` — `NoCommandResponse` for a command the peer did not
answer — and not an error; the error is an exchange that failed. Every
command of a batch whose exchange failed has that failure as its
`Result.Err`, and its `Status` means nothing: read a `Result` only when its
`Err` is nil. With `SuppressResponse` no answer comes back and the results
are nil.

### OTA push

`controller.Config.OTA` (`controller.OTAConfig`) runs matter.js's
software-update manager: `Controller.SoftwareUpdates()` is its facade,
`controller.SoftwareUpdates` — `AddUpdateConsent` queues a node's update and
announces the provider to it, `ForceUpdate` announces at once,
`RemoveConsent` cancels, `QueryUpdates` and `CheckForUpdates` look for
updates in the `softwareupdate.Images` store and the DCL ledgers (a product
whose check fails is passed over; its failure joins the returned error
as a `*softwareupdate.ProductCheckError` naming the product and its nodes,
which `softwareupdate.ProductCheckErrors` lists; the error is nil only when
every product's check succeeded, while the updates found for the others are
still returned), `QueuedUpdates` shows the queue and `AvailableUpdates`
the updates the checks found. Once the controller's
`Close` has begun, the five that change or check return the controller's
`controller.ErrClosed` and change nothing.
The provider is the controller itself: the
OTA provider server sits at `controller.OTAProviderEndpoint` of the
controller's own endpoint tree, served as RootNodeID over the sessions the
controller holds (matter.js's provider on the controller's node), and the
announced provider is that identity; `Controller.BDX()` is its transfer
responder. The update needs the node's default subscription: the manager
judges a node on current data only.

The consents are kept in the controller's database (`Config.DB`, settings
key `controller.ota.consents`, unsealed — a consent names no secret), so a
restart in the middle of an update does not revoke them; matter.js keeps
them in memory only. Each change of the consents is saved once it took
effect, a failed update with its time, so its 24-hour retention runs on
across the restart. The controller that comes back restores them as the
manager judges them at run time: a consent of a node the registry no
longer holds, or for a version the node already runs, is dropped, and an
applicable node's update is queued again. A restored consent is reported
as `UpdateConsentChanged`. `Controller.Erase` removes them with the rest
of the database. A node commissioned again is a new peer and gets no
consent of the old one.

The stored consents count once the controller has read them and written them
back: a database that takes no write could not take a withdrawal either. When
the database fails, observers get `UpdateConsentStoreFailed` once, and
`UpdateConsentStoreWorks` when it took everything again. The manager tries with
its next change, by itself after a minute and then less and less often, and a last
time when the controller closes. `RemoveConsent` returns an error that wraps
`softwareupdate.ErrConsentNotStored` when the consent is removed but the
database may still hold it. One case is left to the host: if the controller ends
before `UpdateConsentStoreWorks` and its database works again at the next start,
the withdrawn consent is given again. Remove it again then, or call
`Controller.Erase`.

`AvailableUpdates` lists, per node, the update a check found
(`softwareupdate.AvailableUpdate`): its details, the version the node ran
when it was found, `CheckedAt`, and the last failed check of the node's
product since (`CheckFailedAt`, `CheckError`). A host reads it after a
restart or when a page opens, without checking again. The list stays honest:
an update is withdrawn when the node's Basic Information reports its version
or a higher one (also while the check that found it runs, which then reports
no `UpdateAvailable` either: that event is the edge of an update entering the
list, though a consent for the product still queues the node, as in
matter.js) or another vendor or product than the update's, and when a check
of the node's product succeeds without an update within the scope the update
was found in — a check without the stored images (`QueryUpdates` with
`includeStored` false) withdraws only an update such a check found
(`LedgerOnly`), a check with them either — both reported as
`UpdateWithdrawn`. It leaves without that event when the node's queued
update completes (`UpdateDone`, also when that update's version is below the
one found, as matter.js drops it) or the node is deleted. A
later check that finds another version replaces it (`UpdateAvailable`); a
check of the product that fails keeps it and records the failure. A check that
could not read the stored images is a failed one: the store cannot be listed,
the context ended, or an image that may have been the update cannot be read. The list
is kept in the controller's database too (settings key
`controller.ota.available`, unsealed) and restored at the next start
without events, dropping by the same rule the update of a node the registry
no longer holds, whose vendor or product changed, or that runs the version by
then. A stored list that cannot be read is logged, dropped and overwritten
by the next save; a database that cannot be read leaves it untouched.
matter.js keeps the same per node in memory only and offers no getter.
Neither list changes the periodic check: it still runs 5 to 10 minutes
after the start and then every 24 hours, as `UpdateCheck` says.

`SoftwareUpdates().Observe(fn)` reports the manager's state as it moves, as a
`softwareupdate.UpdateEvent` with the peer, the target and, where it
applies, an error. `UpdateAvailable`, `UpdateApplying`, `UpdateDone` and
`UpdateFailed` are matter.js's `updateAvailable`, `updateApplying`,
`updateDone` and `updateFailed`. `UpdateConsentChanged` (a consent added,
restored at the start, removed or expired, or dropped with its node), `UpdateCheckFinished` (a check's end, with the nodes it
found an update for), `UpdateQueued` (an update entered the queue),
`UpdateTransferStarted` (the node began downloading it, once per update,
not again for a retry), `UpdateStatus` (each status the provider
reports, with the attempt's version), `UpdateTransferProgress` (the
download moved) and `UpdateWithdrawn` (an update `AvailableUpdates` listed
is no longer available) `UpdateConsentStoreFailed` and
`UpdateConsentStoreWorks` (the consents could not be read or stored, and can be
again) are this module's own. `UpdateTransferProgress` carries
`Transferred` and `Length` (nil while unknown), the values `QueuedUpdates`
reports as `BDXTransferred` and `BDXDataLength`, so a progress bar needs no
polling. It is throttled to one event a second per update on the
manager's clock, each with the newest value; the transfer's final value is
always reported, so the count reaches its end before `UpdateApplying`. A
retry's new transfer counts from its own start, so `Transferred` may fall
below the value last reported. One update reports queued, transfer
started, transfer progress while the image transfers, applying, then done
or failed; nothing of the transfer follows applying, done or failed. A failed update carries
`ErrNotApplied` or `ErrUpdateCancelled`. Events arrive in order on a
goroutine of the manager's that holds none of its locks, so `fn` may call
back into the manager and may close the controller; a panicking `fn` is
logged and the others run. The returned function unsubscribes and is
idempotent. The controller's diagnostic trace observes first.

The queue follows matter.js's phases: an update is queued, announcing,
announced or in progress; a failed update stays queued. An announcement the node does not answer is aborted
after 15 minutes, and a failed one is retried by the queue run every five
minutes. For 24 hours after a failure the consent and the
queue entry stay, without another announcement; `QueuedUpdates` does not list it, and
`UpdateFailed` is reported once per consent. After the 24 hours, or when
the node is deleted, the update ends without an event. `AddUpdateConsent`
and `ForceUpdate` answer `ErrNoNode` (an `ErrNotApplicable`) for an
address no node has. The update check reports and QueryImage offers the
same stored images: production ones always, test-net ones with
`AllowTestImages`, the host's own local ones with `AllowLocalImages`. The
two switches are independent — `AllowTestImages` alone no longer offers a
local image; matter.js's `allowTestOtaImages` is both of them on.

*Source: `controller/internal/updates/manager.go` (`updatePhase`), `manager_entries.go` (`unlock`), `manager_queue.go` (`runAnnouncement`), `controller/softwareupdate/images.go` (`applicable`).*

```go
images := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
c, err := controller.New(ctx, controller.Config{ /* Version, … */
	OTA: &controller.OTAConfig{Images: images, AllowLocalImages: true},
})
_, _ = images.Store(ctx, image, softwareupdate.ModeLocal, nil)
_, err = c.SoftwareUpdates().AddUpdateConsent(ctx, peer, softwareupdate.Target{
	VendorID: 0xFFF1, ProductID: 0x8000, TargetSoftwareVersion: 2,
})
```

`Images.Store` takes the image as a byte slice. `Images.StoreFrom(ctx, r,
mode, info)` takes it from a reader — an upload's body, a staging file —
and, on a `softwareupdate.BlobStreamer` backend, writes it into a new file
as it reads it, checks it on the way, and commits only an image that
passes: a refused one leaves no file and a stored image of the same name
as it was. Its records and errors are `Store`'s for the same bytes; it does
not bound the size, so the caller limits the reader. Without a
`BlobStreamer` it reads the image whole and calls `Store`.

`Images.Find` lists the stored images. Its error is nil only when the store
was read whole, so an empty list without an error means that nothing is stored;
images it could not read are named by a `softwareupdate.UnreadableImageError`
each, beside the ones it read. `CheckForUpdate` returns `dcl.ErrNotFound` by the
same rule, only when nothing failed. An unreadable image (the warning
`ota.images.unreadable`) does not hold up the others: where another update is
found the check succeeds with that one, and with a ledger the image is
downloaded again once the ledger names it. It fails the check of its product as
long as nothing else is found; restore the file or remove it with
`Images.Delete`. A file that was read and holds no OTA image
(`ota.images.damaged`) counts as not stored. A node whose `QueryImage` asks for
an image that cannot be read gets a failure instead of "not available", and its
queued update waits for its next query.

A store without a ledger offers stored images only. `ImagesConfig.Ledger`
(a `dcl.OTAVersions` with a `dcl.Client` for the production ledger, the
test-net ledger or both) turns the ledger lookups and the downloads on:
`DownloadUpdate` fetches the image a ledger record names, or the one a URL
names after `UpdateInfoFromURL` has read its header (only the header: that
download ends once the header is in), into memory, verified before it
is stored — unless the store's `Blobs` type itself implements
`softwareupdate.BlobStreamer` (`MemoryBlobs` does not): `DownloadUpdate` then
writes the image into a new file of the backend as it arrives, verifies it on
the way, commits it only when it passed, and serves BDX transfers from the
backend in place. An image that is downloaded anew by force replaces the stored
one only then; when the download fails or a check refuses it, the stored one
stays. No download passes `dcl.OTAVersions.MaxImageSize` — 0 is
`dcl.DefaultMaxImageSize`, 256 MiB. The size a ledger record announces is
the vendor's statement and does not raise the bound: a record that
announces more is refused before the request, an answer longer than its
announcement is cut there, and an answer without an announced size is cut
at the bound. All three refusals are a `*dcl.OTAError` that names the
bound (the cut at the announcement names the announced size too) and
matches `dcl.ErrOTAImageTooLarge` (and `softwareupdate.ErrOTA` from the
store). matter.js has no such bound; it streams the answer to storage.

The stored images may hold `ImagesConfig.MaxTotalSize` bytes together, 0 is
`softwareupdate.DefaultMaxTotalSize`, 1 GiB. Beyond it the update manager has
the store remove ledger images of products no known node reports
(`Images.Trim`), after every download and every check; an image removed so is
downloaded again once a node needs it. The images of the nodes' products and
those the host stored itself stay, also beyond the size. matter.js keeps the
image of a product no node has.

```go
images := softwareupdate.NewImages(softwareupdate.ImagesConfig{
	Ledger: &dcl.OTAVersions{
		Client:       dcl.NewClient(dcl.ProductionURL),
		MaxImageSize: 64 << 20, // this host's products ship smaller images
	},
})
```

Where an image comes from decides how it is fetched and checked. A ledger
record's image is fetched over `https:` only and, unless the `dcl.Client`
carries the host's own `HTTPClient`, from a public address only: a
loopback, private, link-local, unspecified or multicast destination is
refused when it is dialled, for the URL and each redirect hop
(`dcl.Client.AllowPrivateDestinations` admits them for a lab; a test-net
record is downloaded through the ledger's `TestClient`, so that client's
`HTTPClient` and switch apply). The environment's proxy stays in use: a URL
or redirect hop whose host is `localhost` or an IP address of those classes
is refused before it is handed to the proxy (the host as net/http sends it,
an IPv4 address in any inet_aton-style spelling included), and a host name
sent through the proxy is the proxy's to resolve and connect to. A ledger image must
also be bound to the record's whole-file checksum: `DownloadUpdate` refuses
a record without one — production or test-net ledger — with
`softwareupdate.ErrOTA` and the warning `dcl.ota.no_checksum` before it
downloads anything. The store keeps each stored image's provenance (a
`.origin` record beside it: the host, or the ledger with the checksum the
image was checked against), and a stored prod or test image that is not
bound to a checksum — stored from a record without one, or stored before
the store kept provenance — is not offered by `CheckForUpdate`, reused by
`DownloadUpdate` or opened for a transfer; the file is kept. Such an image
without a record is bound, without a new download, the first time a ledger
update with the checksum reuses it. `ImagesConfig.AllowUnverifiedLedgerImages`
admits these images and logs each admission
(`dcl.ota.no_checksum_admitted`). An image the host supplies itself —
`UpdateInfoFromURL` (`dcl.OTAVersions.DownloadHostURL`),
`UpdateInfoFromImage`, a local image, or `Images.Store` without a ledger
record — may come over `http:` from any address and needs no checksum.

*Source: `dcl/ota.go` (`OTAVersions.Download`, `OTAVersions.DownloadHostURL`), `dcl/client.go` (`Client.AllowPrivateDestinations`, `ledgerURLClient`), `internal/destguard/destguard.go` (`New`), `controller/softwareupdate/images.go` (`Images.DownloadUpdate`, `Images.UpdateInfoFromURL`, `ImagesConfig.AllowUnverifiedLedgerImages`).*

### Time

`Config.Time` lets the controller give its nodes the host's time:

```go
berlin, err := time.LoadLocation("Europe/Berlin")
// …
cfg.Time = &controller.TimeConfig{
	Source:  controller.TimeSource{Location: berlin, Floor: buildTime},
	Service: true,
}
```

- **At commissioning**, step 8.2: a device with the TimeSynchronization
  cluster gets SetUTCTime and, when it takes a time zone, SetTimeZone and
  SetDSTOffset, before it has to check a certificate. Whatever it makes
  of them, the commissioning goes on; the step takes ten seconds at the
  most.
- **On request**: `Controller.Time().Sync(ctx, node)`. A node that keeps a
  time of its own answers with `Declined`, which is no error. Call it for
  every node after the host's clock was set anew: the service does not
  notice the step.
- **As a service**, with `Service`: a first round a few minutes after the
  start, then daily and a minute after the zone changes its offset; a node
  that connects, at most once a day; a node that reports a time failure,
  at most once a minute. It serves the nodes with an automatic
  subscription. A long-idle-time node gets the time when it wakes. Nodes
  that connect at the same time are served at the same time; only a round
  spaces them.

**The host vouches for its clock.** A node takes the time as given and
judges certificates, schedules and time-bound access by it. The controller
sends nothing while the clock reads a time before `Floor` or before the
start of the fabric's root certificate, but it cannot notice a clock that
runs ahead. Set `Config.Time` where a time service sets the clock.

**`Location` replaces the zone the node has**, another administrator's
too, and an unattested device learns its name at commissioning. Without one
no zone is sent.

Without `Config.Time` the controller sends no time, but for the one a
camera needs before a session ([Camera](../guides/camera.md)).

*Source: `controller/time.go`, `controller/timesync`, `controller/commissioner/synctime.go`.*

### TCP

`controller.Config.TCP` turns the TCP initiator on (`Outgoing`) and a TCP
listener (`Incoming`): a peer that advertises a TCP server and accepts TCP
in its session parameters is reached over TCP when the controller prefers
it (`Config.TransportPreference`) or an interaction carries a large message
(`ClientRequest.LargeMessage`; an invoke that leaves it nil sets it when one
of its commands has matter.js's Large Message quality, as
`schema.VersionProfile.CommandLargeMessage` reports it); the sessions of a dropped connection close. `Controller.TCPAddr()` is the listener's
address. `TCPConfig.MaxInboundConnections` bounds the connections the
listener holds in all (zero is 256; a negative value is
`ErrConfiguration`): at the bound a new connection takes the place of the
held one idle longest past the 5-minute grace, or is closed
([Limits](../guides/limits.md#transport-and-reliability)).

### Network interfaces

Without `Config.Interfaces` the DNS-SD questions go out on every multicast
interface of the host. One that comes up later, or is removed and created again,
is joined with the next question or within a minute, so a controller can start
before the network does.

`Config.Interfaces: []string{"eth0"}` holds a controller on a host with
several networks to the named ones. What is held:

- the DNS-SD questions, which go out on each named interface; an answer that
  arrived on another one is dropped,
- group messages, sent on each named interface,
- the controller's own DNS-SD announcements,
- IPv6 link-local addresses: one of another interface is not dialled, whether
  it was discovered, stored from an earlier session, or reported by the
  device. `Pair` and `PingAddress` refuse such an address when it is all they
  are given.

What is not: any other address (IPv4, global and unique local IPv6) is reached
over whichever interface the host's routing table chooses, and a device that
opens a session itself is answered where it came from. `Listen` takes a host
address for the socket. A `Names`, `OpenListener`, `Advertiser` or `GroupTransport`
the host passes in is the host's to hold: `discovery.OpenOn(names, log)` and
`udp.Config.Interfaces` do it for the first two.

`New` fails with `ErrConfiguration` when the host has no interface of a name,
before a socket is opened. An interface that exists but is down, or has no
address yet, is accepted and joined within a minute of coming up. This is
stricter than a node's `MDNSResponder.Interfaces`, which waits for an unknown
name: there nothing is announced until the interface appears, here a misspelt
name would look like a home without devices. A container bridge is used when it
is named; no default filter applies.

*Source: `controller/controller.go` (`Config.Interfaces`), `mdns/query_conn_multicast.go`, `client/peer/candidates.go` (`Dialable`), `transport/udp/multicast.go`.*

### Network profiles

`controller.Config.Networks` sets the network profiles a peer's
connections, exchanges and address probes are throttled by, per medium
(`peer.DefaultTemplates`: fast, wifi, thread, conservative, unknown,
unlimited, icdLit), and
`OwnNetworkProfile` the MRP margin our own messages carry. A peer of
unknown medium gets the conservative limits; an await-mode LIT ICD goes on
the unthrottled `icdLit` profile.

### How a device finds the controller

From `New` until `Close` the controller announces its operational record
(`_matter._tcp`), with or without endpoints of its own. A device uses it when
it has something to say and no session to say it on: a sleeping device that
changed its battery sends its Check-In there, and a device that restarted opens
a session for the subscription it kept. Without the record such a device is
heard of only when the controller asks it.

- **The network sees** the compressed fabric id, the controller's node id, its
  addresses and its UDP port, as it does of every node of the fabric.
- **A firewall** has to let UDP in on that port. `Listen` with port 0, the
  default, takes another port on every start; a fixed one, such as
  `"[::]:5541"`, can be opened.
- **A node on the same host**, or in the same process, has a UDP port and a
  responder of its own, and the two announce side by side. Both name the host's
  addresses. The one that closes first takes these back as well, and the other
  answers the next query for them. Leave both their own responder: a node that
  stops withdraws every record of the advertiser it was given and closes it,
  the controller's among them. The controller is not told, and no device finds
  it from then on.
- **An `Advertiser` of the host's** is given the record too, and has to publish
  it. `mdns.NewNoop()` announces nothing, for a host that must not be found.
- **A record the advertiser refuses** does not keep the controller from starting,
  whatever it serves: it reaches its nodes without one. The reason is logged once
  (`matter.mdns.publish`) and stands in `Controller.DiagnoseMDNS`
  (`record_not_published`) and in the startup report. The record is offered again
  after 15 seconds, then after twice as long each time, 10 minutes at most, until
  the advertiser takes it. The controller's own queries need the mDNS port too:
  without a `Config.Names` of the host's, `New` fails when they cannot open it.

*Source: `controller/serve.go` (`advertiseOperational`), `controller/advertise.go` (`announced`).*

### The commissioner advertisement

`controller.Config.Advertise` (`controller.Advertise{Name, DeviceType,
VendorID, ProductID, PrivacyMasked}`) publishes the controller's
`_matterd._udp` record, so a device's commissioner discovery finds it.

### Completing a commissioning

`Registry.CompleteCommissioning(ctx, nodeID, client.CompleteOptions{…})`
finishes a commissioning another commissioner ran up to its operational
hand-off (`commissioner.Options.FinalizeCommissioning`): the node is
created on the shared fabric, started, and sent CommissioningComplete. A
failure before that command, or a response with an error code, deletes it.
Without a response the device may be on the fabric: the node is returned with a
`*commissioner.UnconfirmedError` and stays unfinished, as after a `Commission`
that ends this way, for `Registry.ResumeCommissioning`.
`client.CompleteOptions.Progress` hears the step
`GeneralCommissioning.Complete`, with `commissioner.StepUncancelable` right
before the command: a cancel of the context from then on changes nothing. The
command goes out on the session there is then. When that one is lost at the last
moment, nothing was sent, and the call fails as before the command.

### The fabric label

`Registry.SetFabricLabel(ctx, label)` renames our fabric at run time:
the label (at most 32 bytes of its UTF-8 encoding, else
`commissioner.ErrLabel`; a stored longer label is cut at load) is saved
with the fabric record (`commissioner.Fabric.SetLabel`), and every
connected node gets `UpdateFabricLabel` at once; a node that is not
connected, or whose update failed, gets it once its subscription is live
again. A node that refuses the name because
another of its fabrics carries it is `commissioner.ErrFabricLabelConflict`;
the errors of the nodes not updated are joined. `Fabric.CurrentLabel()`
reads the label.

### The default subscription per node

`Node.SetAutoSubscribe(ctx, on)` switches a node's sustained default
subscription on or off and stores the choice with the node's settings: a
started node establishes or closes the subscription at once, a stopped one
follows the choice at its next start, as matter.js's `autoSubscribe` state
does. `Node.AutoSubscribe()` reads it.

### The specification version

`Node.Properties().Specification()` decodes the node's BasicInformation
SpecificationVersion into a `client.SpecVersion` (`Major`, `Minor`,
`Patch`, `Reserved`); `String()` renders it as `"1.4.0"`, `Uint32()`
gives the attribute value back for comparisons, and `client.SpecVersionOf`
decodes a value a host holds. An unknown or zero version reports false.

### Pairing over BLE

`PairOptions.BLE` is a Bluetooth LE central (`ble/bluez` on Linux,
`ble/esphome` through ESPHome Bluetooth proxies — [guide](../guides/ble-proxies.md) —,
`controller/ble/bletest` in a test): `Pair` then searches over BLE and
DNS-SD at once — BLE where the code names it (a QR code's discovery
capabilities) or names nothing (a manual code) — and commissions the
first device to establish PASE, over whichever transport it was found
on; the other attempt is cancelled (matter.js's parallel PASE race). Over
BLE it runs PASE over BTP, and the network steps provision
`PairOptions.WiFi` or `PairOptions.Thread` before CASE finds the device on
the network. A device on BLE has no network yet, so one of the two is
required. `PairOptions.WiFi` and `Thread` also provision a device found
over DNS-SD that advertises Wi-Fi or Thread. While both transports search,
`PairOptions.Progress` reports the sub-steps `Discovery.IP` and
`Discovery.BLE` of Discovery 2.1: each started, then the winner's
succeeded and the other's skipped (or failed with its search's error).

### Thread datasets

`thread.DecodeDataset(b)` (package `thread`) reads a Thread
operational dataset, as matter.js's `OperationalDataset.decode` does:
`NetworkName`, `ExtPANID`, `Channel`, `PANID` and every other MeshCoP TLV;
`DecodeDatasetHex` takes hex, and `Redact` drops the secrets for a log
line. The commissioner provisions the dataset as bytes
(`commissioner.ThreadNetwork`).

### Links: a binding and its grant

`Controller.Links()` is the link operation (`controller/link`): a unicast
Binding on a source endpoint together with the Operate grant on the target
node it needs. `Read` reads the nodes' Binding lists and ACLs with their
limits, `Image` takes them from the controller's images without a request;
`link.PlanLinks` and `link.PlanRemoval` plan without touching the network,
`link.Evaluate` reports each link and each grant nothing needs, and `Apply`
and `Remove` write the grants before the Binding (the reverse on removal),
rolling back a failed Binding write. The
[linking guide](../guides/linking.md) describes the rules; `bind`, `unbind`
and `links` in the reference controller use it.

### Diagnostics

`Controller.SessionDiagnostics()` is a snapshot of the controller's
sessions and peers (each peer's connection state, address, DNS-SD names,
ICD Check-Ins and session ids), `Controller.DiagnosticEvents()` and
`Controller.OnDiagnosticEvent(fn)` its bounded trace (pairing, session,
discovery, reachability, icd, ota, camera; `Config.Diagnostics` sizes it),
and `Controller.DiagnoseMDNS()` its DNS-SD findings, among them
`no_operational_names` when the browse gets no answer.
`Config.Metrics` takes the `contract.Metrics` port. The shapes are package
`diag`'s, the ones the node serves; the
[observability guide](../guides/observability.md#the-controllers-diagnostics)
describes each.

*Source: `controller/controller.go`, `controller/code.go`, `controller/client/window.go`, `controller/client/interact.go`, `controller/client/label.go`, `controller/commissioner/fabric.go`, `client/interaction/invoke_batch.go`, `controller/facade_test.go`, `controller/links.go`, `controller/diagnostics.go`, `controller/metrics.go`.*

### Groups

The controller sends group messages under its own identity, the fabric's root
node id. `Controller.Groups()` holds what it needs for that, per group:

```go
g := c.Groups()
err := g.Set(ctx, controller.Group{
	ID:            0x0101,
	KeySet:        controller.GroupKeySet{GroupKeySetID: 5, EpochKey0: key, EpochStart0: start},
	AddressPolicy: controller.GroupAddressIANA, // the zero value is the group's own address
})
// …
err = g.Invoke(ctx, 0x0101, onoff.ToggleRequest{}, controller.GroupRequestOptions{})
```

- `Set` keeps the key set and the address policy in the controller's database,
  in place of what the group had, and the next request uses both. It writes
  nothing to a node: the caller writes the same key set to the members and joins
  them to the group (GroupKeyManagement with Groups, or Groupcast).
- `AddressPolicy` has to be the members': `GroupAddressIANA` (FF05::FA) for
  those that joined through Groupcast with the IanaAddr policy,
  `GroupAddressPerGroup` for all others. With the other one the message leaves
  and nobody receives it, and no error says so.
- `Remove` forgets a group, and its key set unless another group names it;
  `List` is what the controller holds, keys included.
- `Invoke` and `Write` send once. No member answers a group message, so a nil
  error means that it left. `Groups().Set` refuses a key set its members would
  refuse, with `ErrGroupKeySet`. `ErrGroupNoKey`, `ErrGroupKeyNotStarted`,
  `ErrGroupInvalidOperation` and `ErrGroupNoInterface` say why it did not.
- A request, and `List`, made while `Set` or `Remove` runs waits for it, and a
  change waits for the requests in flight; each wait ends with the caller's
  context. A change that has begun is finished, but the database has 10 seconds
  for it and 10 for the clean-up after it. `Set` may
  be called again after an error.
- `Groups()` is never nil. Once the controller's `Close` has begun, its methods
  answer `controller.ErrClosed`.

*Source: `controller/groups.go`, `controller/groupgate.go`, `controller/groups_test.go`, `controller/groups_wait_test.go`, `controller/groups_closed_test.go`.*

## What is not here yet

BLE on macOS and Windows (ADR 0024 decision 6) is outside the current
stages.

*Source: `controller/ota.go`, `controller/tcp.go`, `controller/advertise.go`, `controller/softwareupdate`, `controller/ota_provider.go`, `controller/groups.go`, `controller/serve.go`, `client/peer/network.go`, `controller/client/complete.go`, `examples/reference-controller/README.md` (The controller's own identity).*
