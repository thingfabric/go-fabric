# Host-Issue für openccu-loom — Migration auf go-fabric mit PR D (Entwurf, nicht angelegt)

Titel: **Matter: auf go-fabric mit PR D migrieren — UniqueID-Rotation als Knotenoption, DeviceKey statt Adressen, typisierte Settings-Schlüssel**

Gelesen an: openccu-loom `62595cf9` (Branch `docs/ha-loom-backend-current`, `go.mod`: go-fabric v0.34.0);
go-fabric Branch `wave/2026-12-08-pr-d` (PR D, `CHANGELOG.md` `[Unreleased]`). loom steht vor der v0.36-Migration;
die Zeilen unten können sich dabei verschieben. Grep nur über `*.go`-Dateien, die go-fabric importieren (186
Dateien); Treffer auf loom-eigene Typen (`matterendpoint.SourceKey.DeviceAddress`, `hmtypes.DataPointKey.ChannelAddress`,
Findings) sind ausgelassen.

## Warum

go-fabric PR D bricht vor `v1.0.0` ohne Deprecation-Fenster (README §The deprecation window). Für loom brechen drei
Dinge: das Paket `bootid` entfällt (review K4), ein Bridged-Endpoint trägt statt der Host-Adressen einen opaken
`DeviceKey` und serviert in BridgedDeviceBasicInformation nur noch, was der Host angibt (E17), und der Settings-Port
nimmt einen typisierten Schlüssel, der sagt, ob sein Wert ein Geheimnis ist (#50).

## Fundstellen und Migration je Bruch

### K4 — `bootid` entfällt (go-fabric 92cddd1a4)

- `cmd/openccu-loom/daemon_matter.go:436-438` `if mc.DevRotateUniqueIDs { bootid.EnableRotation() }` →
  `RotateUniqueIDs: mc.DevRotateUniqueIDs` im `node.Config` des Knotens (gilt je Knoten, nicht mehr prozessweit; auch
  für jeden Knoten, den ein Erase hochbringt).
- `internal/north/matteradapter/topology_golden_test.go:526-537` liest `bootid.Salt()` als Schutz gegen eine fremde
  Rotation → entfällt: das Salt ist jetzt `endpoint.Config.UniqueIDSalt` des Assemblers (Nullwert = stabile UniqueID,
  byte-gleich zu vorher); der Golden-Test setzt es nicht und braucht keinen Schutz mehr.
- `cmd/openccu-loom/daemon_matter_facade_test.go:178` (Kommentar nennt `bootid.EnableRotation`) nachziehen.

### E17 — `DeviceKey` statt `DeviceAddress`/`ChannelAddress` (go-fabric 0d7cfdb12, ec0d0aabb)

- `internal/north/matteradapter/assembler.go:471-472` `fabricdevice.Options{DeviceAddress: dev.Address, ChannelAddress: ch.Address}`
  → `DeviceKey: fabricdevice.KeyOf(dev.Address)` (alle Kanäle eines CCU-Geräts teilen den Schlüssel; der Schlüssel
  erreicht den Draht nie).
- `internal/north/matteradapter/reconciler.go:174-175` und `:532` lesen `spec.DeviceAddress`/`spec.ChannelAddress` aus
  `endpoint.Spec` → die Identität des Endpoints vergleicht `spec.DeviceKey` (vergleichbar mit `==`) oder loom hält
  die Adresse selbst neben dem Spec.
- Tests: `assembler_dataversion_test.go:33` (`ep.DeviceAddress`), `assembler_test.go:272`, `:445`
  (`bridged.ChannelAddress`), `assembler_test.go:306-327` (`BridgeVendorID`, `BridgeProductID` am Endpoint — entfallen),
  `assemble_test.go:27` (`endpoint.Config{VendorName: …}` — Feld entfällt).
- Draht: ein Bridged-Endpoint serviert VendorName, VendorID, ProductName, ProductID und ProductLabel nur noch, wenn
  der Host sie angibt — kein aus der Geräteadresse abgeleiteter ProductLabel/ProductName, kein „Bridged Device", nicht
  VendorName/VendorID/ProductID des Knotens. loom gibt `Vendor: bridgedVendorName` an (`assembler.go:470`) und seine
  Identität über `spec.BridgedBasicInformation` (`reconciler.go:146`); was Controller zusätzlich sehen sollen, gibt loom
  je Gerät an. Eine angegebene VendorID 0 oder über 0xFFF4 bzw. ProductID 0 lehnt `device.New` jetzt ab.
- Erreichbarkeit: `bridge.Bridge.NotifyDeviceReachable` entfällt; loom nutzt bereits `Device.SetReachable` (Fassade) —
  prüfen, dass kein Pfad die Bridge-Methode ruft.
- `Aggregator.IncreaseConfigurationVersions(ctx, keys...)` (`reconciler.go:601`) bleibt in der Signatur; der Knoten
  hebt jetzt jedes Endpoint, das unter demselben `DeviceKey` gruppiert ist.

### #50 — typisierte Settings-Schlüssel (go-fabric f5d0fc6cb, f173a409b)

Der Port nimmt `store.SettingKey` (`store.Setting("…")` oder `store.SecretSetting("…")`); exportierte Konstanten
(`matterstore.SettingUniqueID` u. a.) sind schon typisiert und kompilieren unverändert, String-Literale nicht.

- `cmd/openccu-loom/daemon_matter_store_upgrade_test.go:57`, `:58`, `:77` `const statementKey = "matter.fabric.1.vid.statement"`
  → `matterstore.Setting("matter.fabric.1.vid.statement")`.
- `cmd/openccu-loom/matter_seal_test.go:25`, `:127`, `:263` und `matter_seal_cli_test.go:48`, `:74`
  `sealedSettingKey = "commissioning.rotating_device_id.unique_id"` → `matterstore.SecretSetting(…)`: go-fabric
  deklariert diesen Schlüssel als Geheimnis (`node/node.go:757`); über einen `Setting` gelesen ist eine versiegelte
  Zeile `store.ErrSettingKind`, ein Klartext-Schreiben über eine versiegelte Zeile wird abgelehnt.
- unverändert, nur prüfen: `matter_seal_cli.go:120`, `matter_seal_cli_test.go:226`, `:234`,
  `daemon_matter_facade_test.go:318` (`matterstore.SettingUniqueID`, jetzt ein `store.Setting`).
- Eigene Geheimnisse, die loom künftig als `SecretSetting` deklariert und die eine frühere loom-Version im Klartext
  hielt, liest loom einmal über `store.AdoptSecretSetting` (Upgrade-Schritt des Hosts).

### Kein Treffer (gemessen)

`mattercert.TimeSource/FixedTime/NewVerifier` (nur Kommentar `daemon_matter_crypto_paths_test.go:11`),
`RegisterMeasurementKind`, `attestation.Trust/None/Development`, `FailSafeArmed`, `FailSafeMaxSeconds`,
`EnableTestEventTriggers`, `client.Store`, `sqlstore.`, `Provider.Send`, `lockdef.AuthStore` (loom nutzt
`doorlockdef.Declare{StateSource}`), `…PartsListProvider`. `matterstore.FabricRecord` in Tests
(`daemon_matter_acl_wiring_test.go:73`, `daemon_matter_store_upgrade_test.go:47`, `matter_status_adapter_test.go:202`,
`daemon_error_paths_test.go:237`) bricht nicht: PR D erlaubt nur einen leeren Betriebsschlüssel und entfernt kein Feld.

## Akzeptanzkriterien

- loom baut und testet grün gegen go-fabric mit PR D (`go test -race ./...`); kein `bootid`-Import mehr.
- Mit `dev_rotate_unique_ids` rotieren Root- und Bridged-UniqueIDs je Start, ohne Option bleiben sie byte-gleich zu
  vorher (Golden-Test `topology_golden_test.go`).
- Die Endpoints eines CCU-Geräts teilen einen `DeviceKey`; eine ConfigurationVersion-Erhöhung erreicht alle Kanäle des
  Geräts.
- Die BDBI-Attribute, die loom Controllern zeigen will, sind ausdrücklich angegeben; ein Apple-Home-/chip-tool-Lauf
  zeigt die erwarteten Namen.
- Versiegelte Settings-Tests laufen mit `SecretSetting`.

## Was in go-fabric bleibt

Nichts aus diesem Issue; die Brüche sind in go-fabric `CHANGELOG.md` `[Unreleased]` mit Migration angekündigt.

## Offene Fragen

- Soll loom die CCU-Adresse weiter als eigenen Wert neben dem Spec halten (für `identityOf`), oder genügt der
  Vergleich der `DeviceKey`s?
