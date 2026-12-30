# Choosing a Matter version

A node, each of its devices and a controller are built at a Matter version, and the host names it.
This page is about which one to name and what changes when you name another.
[Specification levels](../reference/spec-levels.md) describes the setting itself;
[ADR 0039](../adr/0039-matter-versions.md) has the reasons.

## Which one

| Version | State | Use it for |
| --- | --- | --- |
| `node.Matter16` | complete, at 1.6.1 | every product and every installation |
| `node.Matter17` | preview | trying out what 1.7 adds, with a controller you can pair again |

```go
policies := node.SurfacePolicies{Version: node.Matter16}

light, err := device.NewOnOffLight(ctx, device.Options{StableKey: device.StringKey("light-1"), Surface: policies})
// …
n, err := node.New(ctx, node.Config{Surface: policies /* … */})
```

There is no default: without a version, `node.New`, `device.New` and `controller.New` return
`surface.ErrNoVersion` with the list of versions served. State the value once and pass it on, since a
node refuses a device of another version. A host that leaves the choice to its user offers
`surface.Versions()`, which carries the state of each, and decides itself what an unset choice means.
An update of the module never moves a node to another version.

The examples of this module and the code in these guides name 1.6. They move to 1.7 when it is
complete and has been measured with the ecosystems.

## What a preview promises

A preview works on the wire: the node states 1.7, serves its definitions, and is paired and driven by
controllers of both versions in the module's tests. It promises neither of two things:

- **It is not complete.** What is missing is listed, below and in the repository.
- **It is not stable.** Identifiers and behaviour of 1.7 may change in any release. The CHANGELOG says
  so under "Preview"; it is not announced as a break.

It cannot be overlooked at run time. The node logs a warning at its start (`matter version is a
preview: neither complete nor stable`), and `Node.Surface()` states `VersionState`, `version_state` in
the report's JSON, for a user interface to show.

A preview does not touch 1.6. A node at 1.6 serves nothing of 1.7: an element only 1.7 has is left out
of the endpoint, with a decision in the report.

## What a node does differently at 1.7

At 1.7 a node also behaves as 1.7 asks: fewer reports while OnTime and OffWaitTime count down, grouped
closure commands, scenes with CurrentHue and with ModeSelect, and MediaPlayback always with
AvailableCommands and ContentInfo.

What needs the host has a port: `Messages.NotPresented`, the core tags of ThermostatMode, the critical
protections of the thermostat, `DemPowerRangeManager`.

A scene table written at 1.7 is read at 1.6 without the values 1.6 does not store.

## What is withheld at 1.7

Every device type and every cluster of 1.6 is there at 1.7. Of what 1.7 adds, two kinds are withheld:

- **Clusters and device types no host of the module has a device for**, such as `ElectricalAlarm`,
  `Humidistat` or `AudioControl`. Go has no type for them, so nothing can be declared by mistake.
- **Optional features** that need a port no host has a device for, or whose elements no source the
  module may use describes. `spec.Cluster.Withheld` names each with its reason. A device that declares
  one is refused with `spec.ErrFeatureWithheld` rather than served without it.

`parity/preview/1.7.gaps.json` is the complete list, with the reason for each entry.

One value is deliberately not that of 1.7: Groups stays the full server at revision 4, so that a
controller without Groupcast can still use groups.

## Moving a paired node

The version is fixed from `New` to `Stop`. To move a node, stop it and build it and its devices at the
other version over the same store:

- **It stays paired.** Its fabrics, endpoint numbers and stored state are kept. State the version does
  not know is kept too and not served, so it is there again after a move back.
- **It announces the change.** The ConfigurationVersion of BasicInformation is raised, once for each
  move, back as well as forth. A controller that watches it knows to read the node again; what a
  controller does with that is its own matter, and one that keeps an old picture needs the node paired
  anew.
- **Sessions follow.** A session opened before the change keeps the parameters it was opened with.
  The next one, new or resumed, states the node's version.

If a device disappears after the move, the report says why: `Node.Surface().Withheld` lists it with
the reason (`absent-at-version` or `withheld-at-version`).

## A controller's version

`controller.Config.Version` is what the controller says about itself. It is independent of the nodes:
a controller at 1.6 pairs a node at 1.7 and the other way round, and it describes the data of a peer
by the definitions of the version the peer states. A controller needs 1.7 only to be a 1.7 controller
on the wire.

## Trying it

The reference daemon takes the version as a flag, 1.6 without it:

```sh
go run ./examples/reference-bridge --matter-version 1.7
go run ./examples/reference-bridge --matter-version 1.7 --dump-surface   # what it serves, as JSON
```

`script/surfacecheck/summary.md` and `script/surfacecheck/summary-1.7.md` are that output in short, so
their difference is what the version changes for the daemon's devices. The certification cases that run
at 1.7, and how they end, are in [Certifiability](../certifiability.md#status-at-matter-17).
