# Faktnotiz PR D, Welle 2, Brief D5 „Bridged Device" (E17)

- Datum: 2026-12-09
- Go-HEAD: `11d3ac7d8` (Branch `wave/2026-12-08-pr-d`)
- matter.js: `db91886cbe742f28d2d6ae513dfc33988436bf02` (`git -C ../matter.js rev-parse HEAD`; gleich
  `parity/schema.json:7` `sourceCommit`)
- connectedhomeip: `6170af8461b10b1766044122ac83332c6d00ab20` (HEAD geprüft; für diese Notiz **nicht gelesen**)
- **[U]** = nicht verifiziert. Alles andere ist an der genannten Zeile gelesen.

Kürzel: `BDBI.ts` = `packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts`,
`BI.ts` = `packages/node/src/behaviors/basic-information/BasicInformationServer.ts`,
`val.ts` = `packages/node/src/behaviors/basic-information/basic-information-validators.ts`,
`bdbi.el` = `packages/model/src/standard/elements/bridged-device-basic-information.element.ts`,
`bi.el` = `packages/model/src/standard/elements/basic-information.element.ts`,
`DS.ts` = `packages/node/src/behavior/state/managed/Datasource.ts`.

## 1. `validateBasicInfoAttributes`

Befund: definiert in `val.ts:29-57`, aufgerufen `BDBI.ts:45` (und `BI.ts:118`). Es **setzt nichts** — keine Zuweisung
an `state` im ganzen Rumpf. Der Eingabetyp `BasicInfoValidationState` (`val.ts:11-19`) kennt nur `uniqueId`,
`serialNumber`, `vendorName`, `productLabel`, `manufacturingDate`, `vendorId`, `productId`; **`productName` kommt
nicht vor**.

- wirft `ImplementationError`, wenn `vendorId` gesetzt und `=== 0` oder `> 0xfff4` (`val.ts:32-36`);
- wirft `ImplementationError`, wenn `productId === 0` (`val.ts:38-40`);
- warnt (Log), wenn `uniqueId === serialNumber`, beide gesetzt (`val.ts:42-44`);
- warnt, wenn `vendorName` gesetzt und nach `trim()` leer (`val.ts:46-48`), sonst wenn `productLabel` den
  `vendorName` enthält (`val.ts:49-50`); „`vendorName` may be undefined (optional on bridged devices)" (`val.ts:23`);
- warnt bei `manufacturingDate === "20200101"` (`val.ts:9`, `:54-56`).

Default für ProductName: **keiner** im Bridged-Server. `BDBI.ts:30-46` (`initialize`) schreibt genau ein Attribut,
`uniqueId` (`:41-43`); der einzige State-Default ist `reachable = true` (`:129-132`). Die Entwicklungs-Defaults
(`productName = "Matter.js Test Product"` u. a.) stehen in `BI.ts:54-59`, im `initialize` des **Root**-Servers;
`BDBI.ts` ruft davon nur die statischen Helfer (`createUniqueId` `:42`, `nextConfigurationVersion` `:74`,
`enableUniqueIdPersistence` `:93`) und erbt von `BridgedDeviceBasicInformationBehavior` (`:29`), nicht von
`BasicInformationServer`.

**A-E17b hält gegen matter.js**: ProductName ist im Bridged-Cluster `conformance: "O"` (`bdbi.el:28`), und nichts im
Bridged-Server belegt es. Der letzte Schritt — ein optionales Attribut mit `undefined`-State wird nicht serviert —
ist die allgemeine Behavior-Mechanik von matter.js und hier nicht gelesen **[U]**.

## 2. Servierte BDBI-Attribute, `uniqueId`

Befund (Schema `bdbi.el`, Cluster 0x39, `ClusterRevision` Default 6 `:20`, `type: "BasicInformation"` `:19`):

| Attribut | Konformität | Zeile | Default im Bridged-Server |
| --- | --- | --- | --- |
| Reachable 0x11 | `M` | `bdbi.el:42` | `true` (`BDBI.ts:131`; Basis `default: true` `bi.el:82`) |
| UniqueId 0x12 | `Rev >= v4, O` | `bdbi.el:43` | erzeugt, wenn `undefined` (`BDBI.ts:39-43`) |
| ConfigurationVersion 0x18 | `[Rev >= v6]` | `bdbi.el:48` | keiner im Bridged-Server; „enable it by providing an initial value" (`BDBI.ts:22-23`). Basis-Schema `default: 1`, `min 1`, Qualität `N` (`bi.el:104-105`) — ob dieser Schema-Default bei einem nicht gesetzten optionalen Attribut greift: **[U]** |
| VendorName, VendorId, ProductId | `desc` | `bdbi.el:26,27,29` | keiner |
| ProductName, NodeLabel, HardwareVersion(+String), SoftwareVersion(+String), ManufacturingDate, PartNumber, ProductUrl, ProductLabel, SerialNumber | `O` | `bdbi.el:28,30,32-40` | keiner |
| ProductAppearance | `[Rev >= v2]` | `bdbi.el:45` | keiner |
| DataModelRevision, Location, LocalConfigDisabled, CapabilityMinima, SpecificationVersion, MaxPathsPerInvoke | `X` | `bdbi.el:25,31,41,44,46,47` | — |

Feature: nur `BIS` (BridgedIcdSupport), `[Rev >= v4]` (`bdbi.el:23`); das Default-Behavior hat keine optionalen
Features aktiviert (`BridgedDeviceBasicInformationBehavior.ts:17-18`). `KeepActive`/`ActiveChanged` hängen an `BIS`
(`bdbi.el:57`, `:61`).

`uniqueId`:
- Erzeugung: `BI.ts:161-169` — 32 Zeichen, Alphabet `A-Z a-z 0-9` (62 Zeichen, `:162`), je Zeichen
  `Math.floor(Math.random() * 62)` (`:166`). Zufällig, **nicht** aus einem Schlüssel abgeleitet.
- Zeitpunkt: in `initialize()`, nur wenn `state.uniqueId === undefined` (`BDBI.ts:39-43`) — ein vom Host gesetzter
  Wert bleibt.
- Persistenz: `static schema = BasicInformationServer.enableUniqueIdPersistence(...)` (`BDBI.ts:93-95`), das
  `uniqueId` mit `quality: "FN"` überschreibt (`BI.ts:157-159`); Basis-Schema hat nur `F` und `constraint: "max 32"`
  (`bi.el:84-85`). `F` = fixed, `N` = nonvolatile (`packages/model/src/aspects/Quality.ts:252-253`). Wie `N` in den
  Store geschrieben wird (Zeitpunkt des Commits, Schlüssel): **[U]**. Was `schema.require(AttributeModel, …)`
  (`BI.ts:158`) über das Nachschlagen hinaus bewirkt: **[U]**.

§1.4 bestätigt: `:39-43`, `BI.ts:161-169` (32 Zeichen), `:93-95` / `BI.ts:157-159` (`FN`), `:129-132`.
§1.4 zu präzisieren: „All attributes are optional except reachable" ist der **Kommentar** `BDBI.ts:20`; das Schema
führt `UniqueId` als `Rev >= v4, O` bei Revision 6 (`bdbi.el:43`, `:20`), und der Server belegt es immer
(`BDBI.ts:41-43`). Faktisch immer vorhanden: `reachable` **und** `uniqueId`.

## 3. `reachableChanged`

Befund:
- Verdrahtung: `this.reactTo(this.events.reachable$Changed, this.#emitReachableChange)` (`BDBI.ts:37`), unbedingt in
  `initialize()` — anders als der Root-Server, der es an `state.reachable !== undefined` knüpft (`BI.ts:97-116`).
- Emission: `this.events.reachableChanged.emit({ reachableNewValue: reachable }, this.context)` (`BDBI.ts:100-102`).
  Payload: ein Feld `ReachableNewValue`, id 0, `bool`, `M` (`bi.el:118`).
- Priorität: `info`, Konformität `M` im Bridged-Cluster (`bdbi.el:55`); in der Basis `conformance: "Reachable"`,
  `access: "V"` (`bi.el:117`).
- Nur bei echter Änderung: ja. `$Changed` wird nur notiert, wenn `!(oldval === newval || isDeepEqual(newval, oldval))`
  (`DS.ts:1692-1697`), und nur wenn das Event beobachtet ist (`DS.ts:1702-1708`); die Benachrichtigung läuft nach dem
  Commit („Post-commit logic. Emit "changed" events", `DS.ts:1492`). Ein Setzen auf den gleichen Wert emittiert nichts.
- Der Upstream-Kommentar selbst: „Per the specification. Not sure what this adds vs. subscribing to attribute
  changes." (`BDBI.ts:97-99`).
- Ob beim Initialisieren mit `reachable: false` (Host-Wert statt Default) ein Event entsteht: **[U]**.

## 4. `increaseConfigurationVersion` / `nextConfigurationVersion`

Befund, Reihenfolge wie im Code (`BDBI.ts:61-91`):
1. `state.configurationVersion === undefined` → `throw new ImplementationError("ConfigurationVersion is not enabled
   on this bridged device; …")` (`:65-70`) — **vor** dem Aufruf von `change`.
2. `result = await change?.(context ?? this.context)` (`:72`): die Änderung läuft zuerst; wirft sie, wird nicht erhöht.
3. `state.configurationVersion = BasicInformationServer.nextConfigurationVersion(state.configurationVersion)` (`:74-76`).
4. Nur wenn `context === undefined` (Standalone, `:79`): `root = this.endpoint.ownerOfType(RootEndpoint)` (`:80`);
   wenn vorhanden (`:81`), `agent = root.agentFor(this.context)`, `agent.get(BasicInformationServer)`, Ressource in
   die Transaktion, `begin()`, dann `basicInformation.increaseConfigurationVersion()` ohne `change` (`:82-86`) —
   Root +1 in derselben Transaktion. Kein Root gefunden → stillschweigend keine Bridge-Erhöhung.
5. Mit übergebenem `context`: **keine** Root-Erhöhung hier; sie gehört dem umschließenden
   `BasicInformationServer.increaseConfigurationVersion(change)` (`:78`, Doku `:54-56`, `BI.ts:128-130`), das
   `change(this.context)` ausführt und danach **einmal** erhöht (`BI.ts:132-138`). N Bridged-Änderungen in einem
   Root-Aufruf = N Bridged-Inkremente + 1 Root-Inkrement.
6. Rückgabe: das Ergebnis von `change` (`:90`), nicht die neue Version.

`nextConfigurationVersion(current = 0)`: `current >= 0xffffffff ? 1 : current + 1` (`BI.ts:144-146`) — Überlauf auf 1,
nie 0; „overflow behavior is not defined by the specification" (`BI.ts:141-142`).

Regressionsschutz (`configurationVersion$Changing` → `ImplementationError` bei Abnahme außer von `0xffffffff`) ist nur
im **Root**-Server verdrahtet (`BI.ts:76`, `:148-153`); in `BDBI.ts` gibt es keine entsprechende Zeile.

§1.4 bestätigt (`:61-91`, `:65-70`, `BI.ts:144-146`, `:79-88`). Ergänzung: Fehlertyp `ImplementationError`
(`@matter/general`, Import `BDBI.ts:12`), Prüfung vor `change`.

## 5. Endpoint-Typen unter `#endpoints/`

Befund: `#endpoints/*` → `./src/endpoints/*.js` (`packages/node/package.json:34`); beide Dateien generiert
(„THIS FILE IS GENERATED", je `:7`).

- `packages/node/src/endpoints/bridged-node.ts`: `name: "BridgedNode"`, `deviceType: 0x13`, `deviceRevision: 3`,
  `deviceClass: Utility` (`:134-138`). Pflicht: `Parts`, `Index`, `BridgedDeviceBasicInformation` (`:118-123`,
  Behaviors `:140-144`); optional: PowerSourceConfiguration, PowerSource, AdministratorCommissioning,
  EcosystemInformation (`:125-130`). Schema: `bridged-node.element.ts:16-31` — Descriptor mit `DeviceTypeList`
  Default `[{ deviceType: 19, revision: 3 }]` (`:19-20`), BDBI `M` (`:24`), PowerSource `BridgedPowerSourceInfo`
  (`:22-23`), AdministratorCommissioning `FabricSynchronizedNode` (`:25`).
- `packages/node/src/endpoints/aggregator.ts`: `name: "Aggregator"`, `deviceType: 0xe`, `deviceRevision: 2`
  (`:122-125`). Pflicht: nur `Parts`, `Index` (`:117`, `:127-130`); optional: Actions, Identify, CommissionerControl
  (`:118`).
- `PartsBehavior`/`IndexBehavior` sind System-Behaviors (`behavior/system/…`, Import `bridged-node.ts:9-10`), keine
  Cluster. Der Descriptor steht in keiner der beiden Pflichtlisten; wo er montiert wird, nicht gelesen **[U]**.
  `aggregator.element.ts` nicht gelesen **[U]**.

`#configurePart` (`BDBI.ts:111-125`):
- läuft sofort, wenn `endpoint.lifecycle.isInstalled` (nach `agent.load(DescriptorServer)`, `:31-33`), sonst einmalig
  auf `lifecycle.installed` (`:35`);
- kein Owner → `ImplementationError("Bridged node … has no parent")` (`:113-116`);
- Owner ohne Aggregator-DeviceType → `ImplementationError("Bridged node … owner … is not an aggregator")`
  (`:119-121`). Geprüft wird die **DeviceTypeList** des Owners (`owner.get(DescriptorServer).hasDeviceType(
  AggregatorEndpoint.deviceType)`; `hasDeviceType` = Suche in `state.deviceTypeList`, `DescriptorServer.ts:151-153`),
  nicht der Endpoint-Typ;
- danach `addDeviceTypes("BridgedNode")` (`:124`): Revision aus dem Modell (`DescriptorServer.ts:96-101`), ein schon
  gelisteter DeviceType wird nicht doppelt eingetragen (`DescriptorServer.ts:104-109`).

§1.4-[U] aufgelöst: die Typen liegen in `packages/node/src/endpoints/{bridged-node,aggregator}.ts`.

## 6. Gruppierungsschlüssel / Host-Adresse

Befund: keiner. `grep -rniE "deviceAddress|channelAddress|groupingKey|sourceKey"` über `packages/node/src` (`*.ts`):
0 Treffer; dieselbe Suche plus `groupKey|hostAddress` über `behaviors/bridged-device-basic-information`,
`behaviors/basic-information`, `endpoints/bridged-node.ts`, `endpoints/aggregator.ts`: 0 Treffer. Adressiert wird in
matter.js über die Behavior-Instanz des Endpoints (`this.endpoint`, `this.state`, `BDBI.ts:65`, `:80`). §1.4 bestätigt.

## 7. Go-Seite (Messung @ `11d3ac7d8`)

| Punkt | Messung | Divergenz zu matter.js |
| --- | --- | --- |
| ProductName | `productName = ep.DeviceAddress`, sonst `"Bridged Device"` (`endpoint/materialize.go:154-161`); Host-Wert `stated.ProductName` übersteuert (`:209-211`). Serviert, wenn nicht leer (`cluster/core/bridged_device_basic_information.go:296`) — also immer. **`DeviceAddress` erreicht den Draht als ProductName.** | ja (matter.js: kein Default, §1) |
| ProductLabel | `productLabel := productName` **vor** der Host-Übersteuerung (`materialize.go:207`), d. h. ebenfalls `DeviceAddress` bzw. `"Bridged Device"`; Host-Wert übersteuert (`:212-214`). Serviert, wenn nicht leer (`…information.go:305`). | ja — in A-E17b nicht genannt |
| VendorName | `ep.VendorName`, sonst `ep.BridgeVendorName` (`materialize.go:665-670`), Host-Wert übersteuert (`:215-220`) | ja (matter.js: kein Default) |
| VendorID / ProductID | `ep.BridgeVendorID`/`BridgeProductID`, sonst `0xFFF1`/`0x8001` (`materialize.go:180-187`) | ja (matter.js: kein Default) |
| SerialNumber | nur wenn der Host es nennt (`materialize.go:632-634`, Kommentar `:150-152`); serviert nur wenn nicht leer (`…information.go:306`) | nein |
| UniqueID | `hex(sha256(bootid.Salt() ‖ "|" ‖ renderSourceKey(ep.SourceKey))[:16])` = 32 Hex-Zeichen (`materialize.go:463-473`, Aufruf `:252`); der Schlüssel erreicht den Draht nur gehasht. Der Salt ist je Boot („fresh fingerprint after every daemon restart", `:465-466`). Leere UniqueID wird abgelehnt (`…information.go:236-238`). | ja: matter.js zufällig, einmal erzeugt, `N`-persistiert (§2); Go abgeleitet und je Boot neu |
| `renderSourceKey` | `nil` → `""`; `SourceKey` → `String()`; `interface{Central();Address()}` → `Central()+":"+Address()`; sonst `%+v` (`materialize.go:480-505`) | kein Gegenstück (§6) |
| `ChannelAddress` | in `materialize.go` kein Treffer; nur durchgereicht `endpoint/assembler.go:449`, Felder `endpoint/types.go:110`, `endpoint/spec.go:82`. Erreicht über den BDBI-Aufbau **nicht** den Draht; andere Leser nicht gesucht **[U]** | kein Gegenstück |
| Reachable | je Materialisierung live aus `ep.Availability()` (`materialize.go:203-206`), Server je Dispatch neu („reconstructed per dispatch", `:188-190`). `SetReachable` emittiert nur bei Änderung (`…information.go:600`, `:605-622`), Payload `ReachableNewValue`, Priorität aus der Definition (`:619-621`) | Event-Semantik nein; Lebensdauer ja (matter.js: ein Behavior mit Zustand, `BDBI.ts:129-132`) |
| ConfigurationVersion | immer serviert (`…information.go:288`, `max(cfg, 1)` `:272`); benannt als `BD-Matter-BridgedDevice-ConfigurationVersionAlwaysServed` (`:191`) | ja (matter.js: optional, `throw` wenn nicht aktiviert, `BDBI.ts:65-70`) — vorhandener `by_design`-Name, Eintrag selbst nicht gelesen **[U]** |
| Erhöhung | `Endpoint.IncreaseConfigurationVersion` erhöht nur die Endpoint-Version und den DataVersion (`endpoint/types.go:895-899`), **keine** Root-Kopplung in dieser Funktion; Root getrennt: `BasicInformation.IncreaseConfigurationVersion`, Überlauf → 1 (`cluster/core/basic_information.go:1164-1173`) | ja auf dieser Ebene (matter.js koppelt standalone, `BDBI.ts:79-88`); ob `bridge/` die Kopplung herstellt und wie der Endpoint-Zähler überläuft: **[U]** |

## Folgen für den Brief

- **A-E17b bestätigt**, Vorbehalt aufgehoben: `validateBasicInfoAttributes` belegt nichts (`val.ts:29-57`), der
  Bridged-Server belegt nur `uniqueId` und `reachable` (`BDBI.ts:41-43`, `:131`). Die Begründungszeile in §4.2 sollte
  statt `…Server.ts:20` (ein Kommentar) `bdbi.el:28` (`ProductName … conformance: "O"`) plus `BDBI.ts:39-45` nennen.
- **A-E17b ist zu eng geschnitten:** derselbe Fallback trägt `DeviceAddress` auch als **ProductLabel** auf den Draht
  (`materialize.go:207`). Der Sicherheitspfad §3 D5 (#128) nennt ProductName, SerialNumber, UniqueID — ProductLabel
  fehlt dort. VendorName/VendorID/ProductID haben ebenfalls Go-Defaults ohne matter.js-Gegenstück; ob sie in D5
  fallen, ist eine Entscheidung, keine Referenzfrage (der Kommentar `materialize.go:228-237` begründet sie mit Apple
  Home — nicht geprüft **[U]**).
- **A-E17a:** matter.js hat keinen Gruppierungsschlüssel (§6) — Go-eigene Form, kein Mirror-Satz möglich; A-E17a wird
  von der Referenz weder gestützt noch widerlegt.
- **§3 D5 „UniqueID stabil wie zuvor":** „wie zuvor" heißt gemessen: stabil innerhalb eines Boots, neu je Boot
  (`materialize.go:465-470`). matter.js: zufällig, persistiert. Das Salt gehört laut Plan D7; D5 darf die Ableitung
  nicht nebenbei ändern, und der Golden-Test muss den Salt festhalten.
- **§1.4 korrigieren:** (a) `[U]` zu `validateBasicInfoAttributes` und zu `#endpoints/` streichen (§1, §5);
  (b) „optional außer reachable" als Kommentar kennzeichnen, `uniqueId` ist immer belegt (§2).

Zitierbar als `// Mirrors matter.js …` (genau diese Zeilen):

| Satz | Zeile |
| --- | --- |
| Der Server selbst emittiert ReachableChanged aus der Zustandsänderung von `reachable` | `BDBI.ts:37` und `:100-102` |
| Payload `{ reachableNewValue }` | `BDBI.ts:101` |
| Priorität `info`, Konformität `M` | `bdbi.el:55` |
| `reachable` ist Zustand des Servers, Default `true` | `BDBI.ts:129-132` |
| Nicht aktivierte ConfigurationVersion → Fehler, vor der Änderung | `BDBI.ts:65-70` |
| Erst die Änderung, dann genau eine Erhöhung | `BDBI.ts:72-76` |
| Standalone erhöht auch die Version der Bridge; mit geteiltem Kontext nicht | `BDBI.ts:79-88` |
| Geteilte Änderung: eine Bridge-Erhöhung nach dem Callback | `BI.ts:132-138` |
| Überlauf von `0xffffffff` auf 1 | `BI.ts:144-146` |
| Kein Default für ProductName/ProductLabel am Bridged-Endpoint | `BDBI.ts:39-45` mit `bdbi.el:28`, `:39` (Abwesenheit — als „matter.js belegt nur uniqueId" formulieren, nicht als positives Zitat) |
| Validierung setzt nichts; VendorID/ProductID-Grenzen | `val.ts:29-57`, `:32-40` |
| Elternteil muss den Aggregator-DeviceType führen; BridgedNode wird ergänzt | `BDBI.ts:111-125` (`:119-121`, `:124`) |
| BridgedNode 0x13 rev 3, Pflicht BDBI; Aggregator 0xe rev 2 | `endpoints/bridged-node.ts:118-123`, `:134-137`; `endpoints/aggregator.ts:117`, `:122-125` |

Nicht zitierbar: „nur bei echter Änderung" als `BDBI.ts`-Zeile — die Eigenschaft steht in `DS.ts:1692-1697`.

## Offen [U]

1. Ob matter.js ein optionales Attribut mit `undefined`-State aus der AttributeList lässt (allgemeine Mechanik,
   nicht gelesen) — tragender letzter Schritt von A-E17b.
2. Ob der Schema-Default `ConfigurationVersion = 1` (`bi.el:105`) am Bridged-Endpoint ohne Host-Wert greift;
   `BDBI.ts:22-23`, `:65` sprechen dagegen, der Mechanismus ist nicht gelesen.
3. Wie Qualität `N` persistiert wird (Zeitpunkt, Store-Schlüssel) und was `schema.require` bewirkt (`BI.ts:158`).
4. Ob ein Host-Anfangswert `reachable: false` beim Initialisieren ein Event auslöst.
5. Wo der Descriptor auf Aggregator/BridgedNode montiert wird; `aggregator.element.ts`.
6. Go: Überlauf des Endpoint-Zählers (`endpointState().increaseConfigurationVersion`), Root-Kopplung in `bridge/`,
   weitere Leser von `ChannelAddress`, der `by_design`-Eintrag `…ConfigurationVersionAlwaysServed`, die
   Apple-Home-Begründung der Vendor-/Product-Defaults.
7. connectedhomeip @ `6170af8461b` wurde für diese Notiz nicht gelesen; keine Aussage hier stützt sich darauf.
