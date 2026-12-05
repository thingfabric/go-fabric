# Faktennotiz: typisierte Matter-IDs (PR A, Welle v0.35.0)

Gelesen 2026-12-05. matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02`, Pfade relativ zu
`packages/types/src/datatype/`. connectedhomeip `6170af8461b`, Pfade relativ zu `src/lib/core/`
(`DMT` = `DataModelTypes.h`). Breite = das Tlv-Schema im `TlvWrapper` der Datei. Alle matter.js-Typen
sind `Branded<number|bigint, "<Name>">` (`packages/general/src/util/Type.ts:68`), außer `SubjectId`.

| matter.js (Typ-Zeile) | Breite (Zeile) | Sonderwerte / Prüfungen in matter.js | chip: Name, Breite, Zeile | Go-Empfehlung | PR A |
| --- | --- | --- | --- | --- | --- |
| `ClusterId` `ClusterId.ts:20` | `TlvUInt32` `:63`, number | Standard: Präfix 0, Suffix ≤ 0x7fff `:27-28`; Vendor: Suffix 0xfc00–0xfffe `:35`; `isVendorSpecific` `:44`, `buildVendorSpecific(VendorId, suffix)` `:56`; Decode ohne Prüfung `:65`. Keine Konstante | `ClusterId` uint32 `DMT:32`; `kInvalidClusterId` 0xFFFF'FFFF `DMT:84`; `IsValidClusterId` `DMT:110` | `ClusterID uint32` | ja |
| `AttributeId` `AttributeId.ts:18` | `TlvUInt32` `:46` | global 0xf000–0xfffe `:24`, `isGlobal` `:37-38`; sonst Suffix 0x0000–0x4fff `:28`. Keine Konstante | `AttributeId` uint32 `DMT:31`; `kInvalidAttributeId` `DMT:85`; `IsGlobalAttribute` `DMT:121` | `AttributeID uint32` | ja |
| `CommandId` `CommandId.ts:19` | `TlvUInt32` `:46` | Suffix 0x00–0xff `:26`; `NONE = CommandElement.NO_ID` `:35` (= -1, `packages/model/src/elements/CommandElement.ts:37`); `isGlobalCommand` 0xe0–0xff `:39-40` | `CommandId` uint32 `DMT:34`; `kInvalidCommandId` 0xFFFF'FFFF `DMT:86` | `CommandID uint32`; `NONE` (-1) ist in uint32 nicht darstellbar, keine Konstante | ja |
| `EventId` `EventId.ts:18` | `TlvUInt32` `:37` | Suffix 0x00–0xff `:25`. Keine Konstante | `EventId` uint32 `DMT:41`; `kInvalidEventId` `DMT:87` | `EventID uint32` | ja |
| `EndpointNumber` `EndpointNumber.ts:17` | `TlvUInt16` `:32` | 0–0xfffe `:20`. Keine Konstante. Parameter heißt `endpointId` `:19` | `EndpointId` uint16 `DMT:40`; `kInvalidEndpointId` 0xFFFF `DMT:73`, `kRootEndpointId` 0 `DMT:74` | `EndpointNumber uint16` (matter.js-Name; chip weicht ab) | ja |
| `FabricIndex` `FabricIndex.ts:21` | `TlvUInt8.bound({min:0,max:254})` `:44` | `NO_FABRIC = 0` `:28`; `OMIT_FABRIC = -1` `:29`, auf dem Draht „Feld fehlt" `:45`, `:48-49`; `isValid` 1..254 `:36-37` | `FabricIndex` uint8 `DMT:44`; `kUndefinedFabricIndex` 0 `DMT:69`, `kMinValidFabricIndex` 1 `DMT:70`, `kMaxValidFabricIndex` 254 `DMT:71` | `FabricIndex uint8`; Konstante `NoFabric = 0`; `OMIT_FABRIC` nicht als Wert, sondern als Abwesenheit (Go-Form) | ja |
| `NodeId` `NodeId.ts:20` | `TlvUInt64` `:127`, bigint | `UNSPECIFIED_NODE_ID = 0` `:34`; operational 0x1–0xFFFFFFEFFFFFFFFF `:27-28` (nicht exportiert), `isOperationalNodeId` `:57`; `fromGroupId` 0xFFFFFFFFFFFF+gid `:62-63`; `fromTemporaryLocalNodeId` 0xFFFFFFFE… `:71-75`; `fromCaseAuthenticatedTag` 0xFFFFFFFD… `:82-86`; `getFromPakeKeyIdentifier` 0xFFFFFFFB… `:117-121` | `NodeId` uint64 `NodeId.h:29`; `kUndefinedNodeId` `:31`, `kMinGroupNodeId` `:35`, `kMinTemporaryLocalId` `:41`, `kPlaceholderNodeId` `:45`, `kMin/MaxCASEAuthTag` `:47-48`, `kMin/MaxPAKEKeyId` `:51-52`, `kMaxOperationalNodeId` `:59` | `NodeID uint64`; Konstante `UnspecifiedNodeID = 0`; Bereichsgrenzen als Konstanten | ja |
| `DeviceTypeId` `DeviceTypeId.ts:18` | `TlvUInt32` `:37` | Suffix 0x0000–0xbfff `:25` (MEI). Keine Konstante | `DeviceTypeId` uint32 `DMT:38`; `IsValidDeviceTypeId` `DMT:150` | `DeviceTypeID uint32` — besteht als **uint16** (`schema/devicetypes.go:15`): Breite weicht von beiden Referenzen ab | ja (verbreitern) |
| `VendorId` `VendorId.ts:19` | `TlvUInt16` `:49` | 0–0xfff4 `:22`; `isOperational` ≠ 0 `:44`. Keine Konstante | `VendorId` enum : uint16 `CHIPVendorIdentifiers.hpp:42`; `Common` 0 `:44`, `TestVendor4` 0xFFF4 `:51`, `NotSpecified` 0xFFFF `:52`; `kMaxVendorId` `DMT:90` | `VendorID uint16` | ja |
| `GroupId` `GroupId.ts:25` | `TlvUInt16` `:79` | `NO_GROUP_ID = 0` `:35`; `ALL_NODES = 0xffff` `:38`; `ALL_NON_ICD_NODES = 0xfffe` `:43`; ALL_PROXIES 0xfffd auskommentiert `:45`; `isApplicationGroupId` 0x0001–0xfeff `:50-51` | `GroupId` uint16 `GroupId.h:24`; `kUndefinedGroupId` `:26`, `kAllNodes` `:34`, `kAllNonSleepy` 0xFFFE `:35`, `kAllProxies` `:36`, App-Bereich `:31-32` | `GroupID uint16`; Konstanten `NoGroupID`, `AllNodesGroupID`, `AllNonICDNodesGroupID` | ja |
| `FabricId` `FabricId.ts:16` | `TlvUInt64` `:28`, bigint | `NO_FABRIC = FabricId(0)` `:23` | `FabricId` uint64 `DMT:43`; `kUndefinedFabricId` 0 `DMT:67` | `FabricID uint64`; Konstante für 0 (nicht `NoFabric`, kollidiert mit FabricIndex) | ja |
| `DataVersion` `DataVersion.ts:17` | `TlvUInt32` `:25` | keine | `DataVersion` uint32 `DMT:37` | `DataVersion uint32` | ja |
| `EventNumber` `EventNumber.ts:17` | `TlvUInt64` `:25`, bigint | keine | `EventNumber` uint64 `DMT:42` | `EventNumber uint64` | ja |
| `SubjectId` `SubjectId.ts:19` | `TlvUInt64` `:33` | **kein Brand**: `NodeId \| GroupId` `:19`; Konstruktor liefert bigint `:21-22` | kein eigener Typ in den gelesenen Dateien | `SubjectID uint64` als eigener Typ (Go hat keine Union) | nein (mit ACL) |
| `CaseAuthenticatedTag` `CaseAuthenticatedTag.ts:19` | `TlvUInt32` `:112` | Version (untere 16 Bit) ≠ 0 `:32-33`, `:122`; Identifier > 0xefff nur Warnung `:38-41`; `AdministratorIdentifier` = 0xfffd<<16 `:56`; `AnchorIdentifier` = 0xfffe<<16 `:69`; max. 3 Tags, keine doppelten Identifier `:97-103` | `CASEAuthTag` uint32 `CASEAuthTag.h:29`; `kUndefinedCAT` 0 `:31`; `kAdminCATIdentifier` **0xFFFF** `:35`; `kAnchorCATIdentifier` 0xFFFE `:36` | `CaseAuthenticatedTag uint32` | nein |
| `FieldId` `FieldId.ts:19` | `TlvUInt32` `:52` | global 0xe0–0xfe `:25`, `:37-38`; sonst Suffix 0x00–0xdf `:30`; TODO zur Kodierung `:44-49` | `FieldId` uint32 `DMT:45`; `kInvalidFieldId` `DMT:88` | `FieldID uint32` | nein |
| `EntryIndex` `EntryIndex.ts:17` | `TlvUInt16` `:25` | keine | `ListIndex` uint16 `DMT:46`; `kInvalidListIndex` 0xFFFF `DMT:75` | `EntryIndex uint16` | nein |
| `GlobalFabricId` `GlobalFabricId.ts:21` | bigint, kein Tlv-Schema; HKDF, 8 Byte `:36-45` | keine; Kommentar: die Spezifikation nennt es „compressed fabric ID" `:16-17` | `CompressedFabricId` uint64 `DMT:36`; `kUndefinedCompressedFabricId` `DMT:66` | offen: `GlobalFabricID` (matter.js) oder `CompressedFabricID` (chip, Spezifikation laut matter.js-Kommentar) | nein |

Kein Typ, nur Helfer: `Mei` (`ManufacturerExtensibleIdentifier.ts:11`): `asMei` Präfix ≤ 0xfff4, Suffix ≤ 0xfffe `:14`, `:19`;
`fromMei` `:29-52`. Weitere `Branded<`-Typen in `packages/{types,protocol,general}/src` außerhalb von `datatype/`: nur
`Timestamp` (`general/src/time/Timestamp.ts:17`) und `Duration` (`general/src/time/Duration.ts:22`) — keine gebrandete
ExchangeId, SessionId, MessageCounter, StatusCode.

## Begründung

1. Namen: matter.js-Name mit Go-Initialismus (`Id` → `ID`). `EndpointNumber` und `FabricIndex` tragen: beide sind der Typname in matter.js (`EndpointNumber.ts:17`, `FabricIndex.ts:21`); `EndpointID` wäre der chip-Name (`DMT:40`) und damit eine Abweichung von Autorität 1 ohne Grund. `DataVersion`, `EventNumber`, `EntryIndex` enthalten kein `Id`.
2. Breiten: Go = Tlv-Breite in matter.js; sie stimmt für jeden Typ mit chip überein. Einzige Abweichung im Bestand: `schema.DeviceTypeID uint16` gegen uint32 in beiden Referenzen — in PR A verbreitern (vor v1.0.0 ohne Fenster), sonst bleibt ein ID-Typ der einzige mit falscher Breite.
3. PR A = alles, was in IM-Pfaden, Reports und Cluster-Feldern steht: die sieben Kerntypen plus DeviceTypeID, VendorID (Parameter von `buildVendorSpecific`, `ClusterId.ts:56`), GroupID und FabricID (Sonderwerte in matter.js), DataVersion, EventNumber. Ein Paket, eine Form; halb typisierte Pfade wären die Convenience-Naht, die der Standard ausschließt.
4. Nicht PR A: SubjectID und CaseAuthenticatedTag (ACL/`secure/`, eigene Fable-Lesung; Go braucht für die Union eine eigene Form), FieldID (matter.js hat die Kodierung selbst offen, `FieldId.ts:44-49`), EntryIndex, GlobalFabricId (Namensentscheidung offen).
5. Nicht übertragbare Sonderwerte: `FabricIndex.OMIT_FABRIC = -1` und `CommandId.NONE = -1` liegen außerhalb der Drahtbreite; in Go Abwesenheit, keine Konstante. chips `kInvalid*` 0xFFFF'FFFF hat in matter.js kein Gegenstück — nicht übernehmen.
6. Gemessene Differenz, kein Urteil: Admin-CAT-Identifier 0xfffd in matter.js (`CaseAuthenticatedTag.ts:56`) gegen 0xFFFF in chip (`CASEAuthTag.h:35`); Anchor 0xfffe in beiden. Vor einer Go-Konstante klären.
7. Validierung: matter.js prüft beim Konstruieren, nicht beim Dekodieren (`value => X(value, false)` in ClusterId, AttributeId, CommandId, EventId, EndpointNumber, DeviceTypeId, GroupId, VendorId, FieldId). Go: Typumwandlung ohne Prüfung plus `IsValid`-Methode spiegelt das.
8. Namenskollision: die Definitionspakete führen heute eine Konstante `ClusterID uint32` (`cluster/spec/onoff/definition_gen.go:22`); mit Typ `ClusterID` im Typpaket bleibt `onoff.ClusterID` zulässig, liest sich aber als `ClusterID spec.ClusterID`.

## Unverifiziert

- Welche Bezeichnung die Spezifikation für Endpoint (`endpoint-no`?) und die übrigen Typen führt — Spezifikation nicht gelesen.
- Welcher Admin-CAT-Identifier (0xfffd oder 0xFFFF) der Spezifikation § 6.6.2.1.2 entspricht.
- Ob chip außerhalb der gelesenen Dateien einen Subject-Typ führt.
- Ob `script/clustergen` Feldtypen (`node-id`, `fabric-idx`, `vendor-id` …) bereits unterscheidet und welche der Typen es für Cluster-Felder tatsächlich braucht — clustergen nicht gelesen.
- Wie viele Aufrufer `schema.DeviceTypeID` als uint16 voraussetzen (Go-Baum und die vier Konsumenten nicht gegrept).
- Ob matter.js gebrandete ID-Typen in anderen Paketen als `types`, `protocol`, `general` führt (nur diese drei gegrept).
- `kMaxSubjectCATAttributeCount` in chip (`CASEAuthTag.h:39`) hängt an `CHIP_CONFIG_CERT_MAX_RDN_ATTRIBUTES`; Wert nicht nachgelesen, Vergleich mit matter.js' 3 (`CaseAuthenticatedTag.ts:97`) daher offen.
