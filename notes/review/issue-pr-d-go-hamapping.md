# Issue-Entwurf go-hamapping: go-fabric PR D (E17 Gruppierungsschlüssel, BDBI ohne Go-Defaults)

Gelesen an go-hamapping `8c98756` (`main`, go-fabric v0.36.0). go-hamapping ist keiner der vier Konsumenten, aber
go-ha2fabric hängt daran (wie beim Lift auf v0.36.0): ohne diese Migration baut go-ha2fabric nicht gegen das Release.

## Warum

go-fabric PR D (review E17, findings 128 und 60) ersetzt die Host-Adressen eines Bridged-Endpoints durch einen opaken
Gruppierungsschlüssel und lässt die Bridged-Device-Basic-Information nur noch servieren, was der Host angibt
(CHANGELOG `[Unreleased]` → Changed → D5, erste Zeile).

## Fundstellen

- `plan.go:499` — `device.Options{… DeviceAddress: uid, ChannelAddress: key}`: beide Felder entfallen.
- `plan.go:601` — `opts.ChannelAddress = fmt.Sprintf("%s#%d", ep.Options.ChannelAddress, i+1)`: entfällt.
- `plan.go:160` — Doku-Kommentar nennt `ChannelAddress`.

## Migration

- `DeviceAddress: uid` → `DeviceKey: device.KeyOf(uid)` (alle Endpoints eines HA-Geräts teilen den Schlüssel;
  `device.KeyOf` nimmt jeden vergleichbaren Wert, er wird nie gerendert).
- `ChannelAddress` ersatzlos streichen (`:499`, `:601`); Parts erben `DeviceKey` über `opts := ep.Options`.
- Draht: ProductName/ProductLabel wurden bisher aus der Geräteadresse abgeleitet, VendorID/ProductID vom Knoten
  übernommen. Jetzt nur, wenn gesetzt. `Vendor` setzt go-hamapping schon; ob es `ProductName` (z. B. aus
  `model.Device.Model`) setzen will, ist eine Entscheidung hier.

## Akzeptanzkriterien

- baut und testet gegen das go-fabric-Release mit PR D; Golden-Tests der Fläche neu gelesen (BDBI-Attribute).
- Release von go-hamapping vor dem go-ha2fabric-Lift.
