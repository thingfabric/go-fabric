# Host-Issue für go-fabric-ui — Migration auf go-fabric mit PR D (Entwurf, nicht angelegt)

Titel: **gofabric: `Fabric.SetLabel` nimmt einen Context (go-fabric PR D, #20)**

Gelesen an: go-fabric-ui `316c50c` (Branch `main`, `go.mod`: go-fabric v0.34.0); go-fabric Branch
`wave/2026-12-08-pr-d`. go-fabric-ui steht vor der v0.36-Migration; die Zeile kann sich dabei verschieben.

## Warum

go-fabric PR D gibt jeder Store-I/O des Controllers den Context des Aufrufers (review #20, go-fabric 71d0a96a9):
`(*commissioner.Fabric).SetLabel(ctx, label)` (über `controller.Fabric`, ein Alias) schreibt den Fabric-Record unter
dem Context, den der Aufrufer mitgibt.

## Fundstelle und Migration

- `fabricui/gofabric/gofabric.go:681` `f.SetLabel(label)` → `f.SetLabel(ctx, label)`; der Context des Aufrufers ist in
  `SetFabricLabel(_ context.Context, label string)` (`:670`) schon vorhanden (Parameter benennen).

## Gemessen ohne Treffer

`DeviceAddress`/`ChannelAddress` (die `VendorName`-Treffer sind UI-eigene Felder und `eligibility.VendorName`),
`bootid`, Settings-Port, `client.Store`, `client.New`/`NewRegistry`, `ca.`, `attestation.Trust`, `Provider.Send`,
`EnableTestEventTriggers`, `RegisterMeasurementKind`, `mattercert.`.

## Akzeptanzkriterien

- go-fabric-ui baut gegen go-fabric mit PR D; `SetFabricLabel` reicht den Context des Requests durch.
- Die Label-Änderung läuft unter dem Context des Requests (kein `context.Background()` an dieser Stelle).

## Offene Fragen

Keine.
