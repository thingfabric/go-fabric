# Custom clusters

Some devices have clusters that are not in the Matter model: a vendor's own,
under an id that begins with its vendor id. A controller reads such a cluster
without a definition too, but untyped: a struct is keyed by its context tags
and a byte string is base64. With a definition it reads and writes by name and
type, as it does the standard clusters.

The module has no vendor's definition. Which device needs one is the host's
knowledge ([architecture](../architecture.md); ADR 0026, principle 13), so the
host brings the definition and the module gives the means: a generator, two
registrations and the typing of values. The one definition here is
[`cluster/custom/unittesting`](https://github.com/thingfabric/go-fabric/tree/main/cluster/custom/unittesting),
a cluster for tests under a vendor id for tests (0xFFF1FC05).

Definitions of the clusters Aqara, Eve, Heiman, IKEA, Yeelight and others add to their
devices, which this module had until v0.50.0, are in
[go-fabric-server](https://github.com/thingfabric/go-fabric-server) from the
release after its v0.25.0 on, as
`thingfabric.dev/go-fabric-server/cluster/custom/<package>` under the same package
names. A host with definitions of its own generates them as below.

## Register

Nothing registers itself. The program does it, once, before `controller.New`:

```go
import (
	"example.org/host/clusters" // generated, below
	"thingfabric.dev/go-fabric/cluster/spec"
)

spec.Register(clusters.Definitions()...)
spec.RegisterExtension(clusters.Extensions()...)
```

A program that knows its devices imports only their packages and links no
others: `spec.Register(acmelamp.Definition)`. From then on `client.AttributeField`,
`CommandField`, `EncodeJSON` and `DecodeJSON` know the elements
([controller guide](../getting-started/controller.md)), and the packages' own
types encode and decode them in Go. The registry is the process's: a second
definition of one id panics.

An **extension** holds attributes and commands a vendor adds to a standard
cluster, under ids that begin with the vendor's. `spec.RegisterExtension`
keeps them in a table of their own, which only the typing of values reads: the
standard definition and every server stay as they are. An id outside the
manufacturer-specific range is refused.

## Generate

A definition can be written by hand, as `unittesting` is: a `*spec.Cluster` and
the Go types it names. For more than one or two, state them in a JSON snapshot
and let this module's generator write the packages. It is a Go tool of the
host's module, so its version is the module's:

```sh
go get -tool thingfabric.dev/go-fabric/script/clustergen
go tool clustergen -custom custom.json -out clusters \
  -import example.org/host/clusters -header header.txt
```

| Argument | Meaning |
| --- | --- |
| `-custom` | the host's snapshot |
| `-out` | the directory the packages go below, one per entry; the index package is in the directory itself |
| `-import` | its import path; the last element is the index package's name |
| `-header` | optional: a file of Go line comments that opens every generated file, for a licence and an attribution |
| `-check` | write nothing, and fail when a file is not what the snapshot gives: the host's CI step |

A package holds the ids, the typed enums, bitmaps and structs with their codecs,
the command and event payloads, the `Definition` (an extension's is `Extension`)
and a test that holds it to the snapshot. It has no server. The run fails, and
names the package, when the output directory has one whose entry is gone. It also
fails, before it writes anything, when a file it would replace has no
"Code generated" line of this generator: that file is somebody's work.

The program needs no source tree of this module, so it also runs from a `vendor`
directory and from a binary built with `-trimpath`.

A snapshot with a mistake is refused, with the entry and the element named, and
nothing is written:

- a key the form below does not have, a `null` in place of a list, an object or
  an id;
- an element without an id, two attributes, events, fields or values of one id,
  two commands of one id and direction, two features of one bit, two datatypes
  of one name;
- a struct that holds itself, directly, in a list or through another one;
- an entry with the id of a cluster of the Matter model, and two entries that
  share an id or a package;
- an extension of a cluster the model does not have, one with events or
  features, and one with an attribute or a command whose id has no vendor's
  prefix, is no legal id or is the model's already;
- an entry whose name gives a package no program can import (`main`, `init`,
  `internal`, `vendor`, `testdata`, `documentation`) or gives `spec`, the name
  the generated files import `cluster/spec` by.

## The snapshot

An object with three lists:

- `sources`: where the definitions come from, each with a `name`, `repository`,
  `commit` and `licence`.
- `clusters`: one object per cluster, in the form of `clusters` in
  `parity.SchemaJSON()`: `id`, `name`, `attributes`, `commands`, `events`,
  `datatypes`, each element with its stated values and the resolved ones under
  `effective`, which the generator reads. `source` names the entry's source, with
  the `path` and the `lines` there; the package's documentation repeats them.
- `extensions`: the same for what is added to a standard cluster, whose `id` and
  `name` the entry has.

An entry with `"origin": "definition"` is one whose Go definition is written by
hand. The generator skips it; it stands in the snapshot for programs that read
the snapshot, such as a generator of client types.

A complete small one, a cluster and an extension of the vendor ids for tests, is
[`script/clustergen/testdata/host`](https://github.com/thingfabric/go-fabric/tree/main/script/clustergen/testdata/host)
with the header and a test of the host's; the generator's own test runs it in a
module of its own.

A host whose definitions are written against matter.js's model need not write the
resolved values itself. `script/extract-from-matter-js.ts --with <module>` hands
the host's module the functions that extract the standard clusters, and prints
what the module returns; the file's section *A host's reader* has the contract.

## What the source does not state

It is left out of the snapshot rather than filled in:

- Without a `revision` the definition's `Revision` is 0. The device's own
  ClusterRevision attribute has the number.
- An event without a priority has `spec.PriorityUnstated`.
- An element without a conformance reads as optional.

A server cannot be built on a definition with such a gap: `specserver.New`
answers `specserver.ErrUnstated`, because both numbers go on the wire.

A constraint is part of a definition, but the controller holds neither what it
sends nor what it receives to it. The device answers a value out of range, and a
response, an attribute or an event decodes into the package's type whatever its
range and the length of its lists
([controller guide](../getting-started/controller.md)). A program that relies on
a bound checks it.
