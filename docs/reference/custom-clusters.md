# Custom clusters

Some devices have clusters that are not in the Matter model: a vendor's own,
under an id that begins with its vendor id. A controller reads such a cluster
without a definition too, but untyped: a struct is keyed by its context tags
and a byte string is base64. With a definition it reads and writes by name and type,
as it does the standard clusters.

The packages below `cluster/custom` are definitions of 26 such clusters
and of the elements two vendors add to a standard cluster. They are for a
controller: none of them has a server.

## Use

Nothing registers itself. The program does it, once, before `controller.New`:

```go
import (
	"thingfabric.dev/go-fabric/cluster/custom"
	"thingfabric.dev/go-fabric/cluster/spec"
)

spec.Register(custom.Definitions()...)
spec.RegisterExtension(custom.Extensions()...)
```

A program that knows its devices imports only their packages and links no
others: `spec.Register(eve.Definition)`. From then on `client.AttributeField`,
`CommandField`, `EncodeJSON` and `DecodeJSON` know the elements
([controller guide](../getting-started/controller.md)), and the packages' own
types (`heimansound.StartSirenRequest`) encode and decode them in Go.

`custom.Definitions` lists the generated definitions only. `unittesting`, a
cluster for tests, is registered on its own.

## What a definition is

The definitions are [matterjs-server](https://github.com/matter-js/matterjs-server)'s
(package `custom-clusters`, Apache-2.0), read at one commit; `unittesting` is
matter.js's. **They are not published by the makers of the devices, and a device may
differ from them.** The package says of itself that its content is given on a best-effort
basis and is not necessarily validated by the vendors. Where its files say
what a definition follows, it is this: a repository the vendor publishes
(Heiman), the device firmware's definitions (ZIMI), the vendor app's names and the
firmware's decoders (Yeelight), one device with one firmware (TCL), a community
write-up for Apple's Thermostat attributes, some of them inferred, the device the
WindowCovering attributes were found on (WAGO). Aqara's file speaks of an extension
its definitions follow, without naming it. The other files state no origin.

What the source does not state is left out rather than filled in:

- `Revision` is 0. The device's own ClusterRevision attribute has the number.
- An event's `Priority` is `spec.PriorityUnstated`.
- An element without a conformance reads as optional.
- A value the source types as a plain `enum8` or `uint8` has no names here, also
  where the source has names for it: they are TypeScript constants, which are not
  part of its model.

A server cannot be built on a definition with such a gap: `specserver.New`
answers `specserver.ErrUnstated`, because both numbers go on the wire.

A constraint is part of a definition, but the controller holds neither what it
sends nor what it receives to it. The device answers a value out of range, and a
response, an attribute or an event decodes into the package's type whatever its
range and the length of its lists
([controller guide](../getting-started/controller.md)). A program that relies on
a bound checks it.

## The clusters

`cluster/custom/<package>`; the last column but one counts attributes,
commands and events, the last names the class in the source.

| Id | Vendor | Package | Revision | A / C / E | Source |
| --- | --- | --- | --- | --- | --- |
| 0x00000B04 | none (draft) | `draftelectricalmeasurement` | not stated | 9 / 0 / 0 | [DraftElectricalMeasurementCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/draft-electrical-measurement.ts#L9-L37) |
| 0x115FFC0A | Aqara | `aqaraambientsensingconfiguration` | 2 | 49 / 13 / 5 | [AqaraAmbientSensingConfigurationCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/aqara.ts#L369-L691) |
| 0x115FFC0B | Aqara | `aqaraambientsensingunion` | 2 | 3 / 0 / 6 | [AqaraAmbientSensingUnionCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/aqara.ts#L698-L740) |
| 0x115FFC0C | Aqara | `aqaraoccupantlocation` | 2 | 8 / 2 / 1 | [AqaraOccupantLocationCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/aqara.ts#L747-L806) |
| 0x115FFC0F | Aqara | `aqaralighting` | 10 | 35 / 20 / 0 | [AqaraLightingCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/aqara.ts#L1186-L1419) |
| 0x117CFC01 | IKEA | `ikeavalvecalibration` | not stated | 2 / 1 / 0 | [IkeaValveCalibrationCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/ikea.ts#L24-L36) |
| 0x120BFC01 | Heiman | `heiman` | not stated | 8 / 2 / 0 | [HeimanCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L62-L99) |
| 0x120BFE90 | Heiman | `heimantemperaturehumidity` | 1 | 18 / 0 / 0 | [HeimanTemperatureHumidityCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L105-L183) |
| 0x120BFE91 | Heiman | `heimansmokeco` | 1 | 2 / 0 / 0 | [HeimanSmokeCoCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L194-L209) |
| 0x120BFE92 | Heiman | `heimanvisualindicator` | 1 | 2 / 0 / 0 | [HeimanVisualIndicatorCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L212-L222) |
| 0x120BFE93 | Heiman | `heimansound` | 1 | 3 / 3 / 0 | [HeimanSoundCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L268-L294) |
| 0x120BFEFF | Heiman | `heimansystemsettings` | 1 | 3 / 1 / 0 | [HeimanSystemSettingsCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/heiman.ts#L320-L337) |
| 0x122FFC31 | Inovelli | `inovelli` | not stated | 3 / 0 / 0 | [InovelliCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/inovelli.ts#L9-L19) |
| 0x125DFC11 | NEO | `neo` | not stated | 4 / 0 / 0 | [NeoCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/neo.ts#L9-L22) |
| 0x130AFC01 | Eve | `eve` | not stated | 21 / 0 / 0 | [EveCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/eve.ts#L10-L73) |
| 0x130DFC02 | ThirdReality | `thirdrealitymetering` | not stated | 4 / 0 / 0 | [ThirdRealityMeteringCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/thirdreality.ts#L9-L22) |
| 0x1312FC00 | Yeelight | `yeelightbasic` | not stated | 3 / 0 / 0 | [YeelightBasicCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/yeelight.ts#L85-L96) |
| 0x1312FC01 | Yeelight | `yeelightbasicconfig` | not stated | 3 / 1 / 0 | [YeelightBasicConfigCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/yeelight.ts#L114-L131) |
| 0x1312FC02 | Yeelight | `yeelightcubecontrol` | not stated | 2 / 1 / 0 | [YeelightCubeControlCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/yeelight.ts#L142-L157) |
| 0x1312FC05 | Yeelight | `yeelightenhancedcoloreffectconfigv2` | not stated | 2 / 14 / 0 | [YeelightEnhancedColorEffectConfigV2Cluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/yeelight.ts#L317-L377) |
| 0x1312FC11 | Yeelight | `yeelightovertheair` | not stated | 2 / 0 / 0 | [YeelightOverTheAirCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/yeelight.ts#L380-L387) |
| 0x1334FC03 | TCL | `tcldehumidifier` | not stated | 7 / 0 / 0 | [TclDehumidifierCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/tcl.ts#L35-L84) |
| 0x1522FC00 | ZIMI | `zimisenoa` | not stated | 9 / 0 / 0 | [ZimiSenoaCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/zimi.ts#L24-L59) |
| 0x1522FC01 | ZIMI | `zimiswitch` | not stated | 7 / 0 / 0 | [ZimiSwitchCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/zimi.ts#L65-L90) |
| 0x1534FC00 | WAGO | `wago` | not stated | 2 / 0 / 0 | [WagoCluster](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/clusters/wago.ts#L9-L25) |
| 0xFFF1FC05 | test vendor | `unittesting` | 1 | 4 / 0 / 0 | [UnitTesting](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/support/chip-testing/src/cert/unit-testing-cluster.ts#L24-L107) |

`draftelectricalmeasurement` is a **draft**: its id is in the range of the
standard clusters, and the Matter model has no cluster of that id. If a
Matter version adds one, the package goes and the standard definition takes its
place.

## The extensions

An extension holds attributes and commands a vendor adds to a standard cluster,
under ids that begin with the vendor's. `spec.RegisterExtension` keeps them
in a table of their own, which only the typing of values reads: the standard
definition and every server stay as they are. A program registers its own
the same way; an id outside the manufacturer-specific range is refused.

| Cluster | Vendor | Package | Attributes | Source |
| --- | --- | --- | --- | --- |
| WindowCovering (0x0102) | WAGO | `windowcoveringextension` | 5 | [window-covering.ts](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/extensions/window-covering.ts#L20-L56) |
| Thermostat (0x0201) | Apple | `thermostatextension` | 12 | [thermostat.ts](https://github.com/matter-js/matterjs-server/blob/9df552b14ab837cdc2480477dee1aeaa57225ae7/packages/custom-clusters/src/extensions/thermostat.ts#L21-L164) |

`ApplePresetParticipationList` has the Atomic quality. The controller has no
atomic write yet, so it can read the list and not write it.

## The snapshot

`parity.CustomJSON()` returns the definitions as JSON, in the form of the standard
schema (`parity.SchemaJSON()`), each with its source, for a program that
generates types of its own. The packages are generated from it
([contract](../matter-parity-contract.md)).
