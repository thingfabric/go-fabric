# Fact note PR D Welle 4 — Bounded Read vor dem Merge (Brief D9)

Gelesen: Worktree `go-fabric-pr-d-d9`, Branch `pr-d-d9`, Diff `6701f4a10..a6b6cf743`, gezielt:
`cluster/spec/status.go`, `im/status.go`, `endpoint/dispatcher.go` (`classifyError`), `cluster/core/access_control.go`,
`access_control_auxiliary.go`, `operational_credentials.go`, `vid_verification.go`, `administrator_commissioning.go`,
`group_key_management.go`, `bridge/commissioning_window.go`, und die Liste der entfernten Kommentare
(`removed-comments.txt` des Implementierers). Go-Zeilen am HEAD `a6b6cf743`.
**Ausgeführt** (alle `ok`): `go test -count=1 ./cluster/spec/ ./endpoint/ ./cluster/core/ ./bridge/ -run
'AdmComm|AdministratorCommissioning|Classify|StatusError|CommissioningWindow|Errorf'`. Kein `-race`, kein chip-tool,
kein `make ci`.
**Nicht geprüft:** die Zitate selbst gegen matter.js/chip am Pin (ihr Wortlaut ist unverändert übernommen; geprüft ist
nur, ob sie noch da sind und wo sie stehen); die 54 Typen außerhalb der genannten Sicherheitsdateien nur für Frage 3
und für den Vorrang-Mechanismus unten, nicht Status für Status.

Kurzurteil: **kein high, kein medium, vier low.** Kein Pfad antwortet weniger restriktiv als an `6701f4a10`; kein
Fehler kann Success auf den Draht bringen.

## Frage 1 — Sicherheitspfade wire-gleich?

**Urteil: ja für jeden vom Modul selbst gesetzten Status; eine angekündigte Änderung an fünf Stellen, wenn ein
Host-Store einen `contract.StatusError` liefert (low, B1).**

Gemessen, Typ → Ersatz, je derselbe IM-/Cluster-Status:

| Vorher (`6701f4a10`) | Nachher | Status |
| --- | --- | --- |
| `aclStatusError{code,…}` | `spec.Errorf(code,…)` `access_control.go:944`, `:968`, `:1011` | UNSUPPORTED_ACCESS, UNSUPPORTED_ACCESS, FAILURE — unverändert |
| `invalidValueErr` / `invalidArgErr` | `access_control.go:1378`, `group_key_management.go:161`, `:174`, `operational_credentials.go:507` | INVALID_DATA_TYPE / INVALID_COMMAND — unverändert |
| `storeFailureErr{err}` (hatte `Unwrap`) | `spec.Errorf(im.StatusFailure, "%w", …)` `access_control.go:939`, `:1310` | FAILURE; Kette schon vorher offen — unverändert |
| `gkmStatusError`, `groupKeyNotFoundErr`, `groupKeyExhaustedErr` | `group_key_management.go:914`, `:1019`, `:1052`, `:1055`, `:1063`, `:1414`, `:1426`, `:1468`, `:1563`, `:1577` | UNSUPPORTED_ACCESS, CONSTRAINT_ERROR, INVALID_ACTION, RESOURCE_EXHAUSTED, NOT_FOUND — je unverändert |
| `opcredsConstraintErr`, `opcredsInvalidCommandErr`, `opcredsUnsupportedAccessErr`, `opcredsFailsafeRequiredErr` | `operational_credentials.go:1271`, `:2118`, `:2287-2293`, `:2305`, `:2334`, `:2401`, `:2830`, `:2849`, `:2866`, `:2881`, `:2979`, `:3004`; `vid_verification.go` (7 Stellen) | CONSTRAINT_ERROR, INVALID_COMMAND, UNSUPPORTED_ACCESS, FAILSAFE_REQUIRED — je unverändert |
| `admCommBusyErr` / `admCommPakeErr` / `admCommWindowNotOpenErr` / `admCommInvalidFieldsErr` | `spec.ClusterErrorf(im.StatusFailure, 0x02 / 0x03 / 0x04, …)`, `spec.Errorf(im.StatusInvalidCommand, …)` `administrator_commissioning.go:652`, `:668`, `:676`, `:658` | FAILURE+0x02, FAILURE+0x03, FAILURE+0x04, INVALID_COMMAND — unverändert |
| `commWindowDurationInvalidErr` | `bridge/commissioning_window.go:1294` | INVALID_COMMAND — unverändert |

`classifyError` (`endpoint/dispatcher.go:1538-1559`): Host-`contract.StatusError` zuerst (`:1542`), Success darin wird
FAILURE (`:1543-1545`); dann `im.MatterClusterStatusError` (`:1551-1553`, jetzt mit `has` aus dem Fehler); dann
`im.StatusCodeError` (`:1555`); sonst FAILURE. `spec.StatusError.MatterClusterStatus` meldet `false` ohne
`ClusterStatus` (`cluster/spec/status.go:40-45`) — ein `spec.Errorf` setzt also weiter keinen Cluster-Status.

**B1 (low) — fünf `%v` → `%w` auf Sicherheitspfaden lassen einen Host-Status durch, wo vorher fest FAILURE stand:**
`access_control.go:1302` (Extension-Schreiben, `GetSetting` des Stores über `loadExtension` `:460-469`),
`operational_credentials.go:3039` (UpdateFabricLabel, `ListFabrics`), `:3070` (`opcredsFabricReadFailure`: UpdateNOC
`:2888`, `:2897`, UpdateFabricLabel `:3055`), `:3087` (RemoveFabric), `vid_verification.go:166`
(SignVIDVerificationRequest). Liefert der Store dort einen `contract.StatusError`, geht dessen Status (und
ClusterStatus) statt FAILURE auf den Draht. Grenzen, gemessen: (a) nie Success (`dispatcher.go:1543-1545`); (b) der
Befehl bzw. das Schreiben ist in jedem Fall abgelehnt, der Fehlerzweig kehrt vor jeder Zustandsänderung zurück —
anders ist nur der Code der Ablehnung; (c) kein Store des Moduls erzeugt einen `contract.StatusError` (`grep
StatusError store/` leer; außerhalb von Tests nur `node/served.go:86`, `:149`); (d) dieselbe Durchlässigkeit bestand
schon an `access_control.go:939`, `:1310` (`storeFailureErr.Unwrap`) und an `group_key_management.go:1429`, `:1470`
(`fmt.Errorf … %w`); (e) der CHANGELOG kündigt es an („Where the cause is a host's `contract.StatusError` …").
**Nicht betroffen** (keine `%v`→`%w`-Stelle im Handler): AddNOC, CSRRequest, AddTrustedRootCertificate, das
Acl-Attribut, AdministratorCommissioning Open/OpenBasic/Revoke, KeySetWrite. Die Kommentare an `:3084-3087` und
`vid_verification.go:161-165` sagen weiter „is the command's FAILURE" — das gilt jetzt mit dem Zusatz „außer der
Store trägt einen Host-Status"; Auflage siehe unten.

**B2 (low, latent, kein Fall im Baum) — Vorrang in `classifyError` hat sich verschoben:** weil jeder
`*spec.StatusError` jetzt `im.MatterClusterStatusError` ist, wird er in der Stufe `:1551` gefunden, vor der Stufe
`:1555`. Folgen: (1) ein äußerer `spec.Errorf(… %w …)` schirmt einen inneren Cluster-Status-Fehler jetzt ab (vorher
gewann der innere Typ mit Cluster-Status) — strenger, einheitlich; (2) ein innerer `*spec.StatusError` gewänne über
einen äußeren Nicht-`spec`-`im.StatusCodeError`, der ihn umhüllt. Für (2) gemessen kein Fall: die übrigen Typen
(`im/field.go:35`, `:49`, `im/invoke.go:111`, `im/status.go:102`, `cluster/spec/codec.go:124`,
`bridge/ota_provider_link.go:176`, `node/peer_path.go:206`) umhüllen keinen `spec.StatusError` (`Unwrap` nur
`codec.go:121` → `ErrWrongType`, ein `errors.New`; `peer_path.go:208` → `interaction.StatusError`). Für (1) auf den
Sicherheitspfaden gemessen: `commissioner_control.go:398` (`%v`→`%w`) bleibt FAILURE ohne Cluster-Status, wie vorher.

## Frage 2 — Sentinels und Reihenfolge

**Urteil: ja, beides.**

- `ErrAdmCommBusy`, `ErrAdmCommPakeParameter`, `ErrAdmCommWindowNotOpen` (`administrator_commissioning.go:682`,
  `:687`, `:692`) sind derselbe Zeiger wie `errAdmCommBusy` / `…PakeParameter` / `…WindowNotOpen` (`:652`, `:668`,
  `:676`), weiter vom Typ `im.StatusCodeError`; `spec.StatusError` hat kein eigenes `Is`, `errors.Is` vergleicht den
  Zeiger. Rückgaben: direkt (`:417`, `:420`, `:423`, `:508`, `:532`; `bridge/commissioning_window.go:655`, `:784`)
  oder über `fmt.Errorf("%w: …")` (`:460`, `:466`, `:469`, `:472`, `:567`); Verbraucher
  `bridge/commissioning_window.go:1161`. Von den Tests gezeigt (`administrator_commissioning_test.go:246`, `:316`,
  `:333`, `:443`, `:678`, ausgeführt, `ok`). Unterschied zu vorher: Identität statt Wertgleichheit — kein Aufrufer
  baut den Wert neu (die Typen sind weg).
- Reihenfolge: der Diff hat in `administrator_commissioning.go` genau einen Hunk (`@@ -634,117 +634,69`, die
  Fehlerdeklarationen) und in `bridge/commissioning_window.go` den Import und zwei Hunks an `:1266-1294`; `MatterInvoke`,
  `assertNoCommissioningInProgress` (`:415-426`) und `OpenWindow` sind unberührt. Fabric (`:458-461`) → Busy
  (Fail-Safe, dann Fenster, `:462`, `:416-424`) → Parameter (`:465-473`) steht wie im D2/K3-Satz
  (`notes/review/plan-pr-d.md:337`); Busy für OpenBasic `:569`; fail-closed ohne Probe `:416`.

## Frage 3 — Zitate

**Urteil: kein matter.js- oder chip-Zitat verloren; mehrere stehen jetzt als freistehender Absatz ohne Konstrukt
(low, B3); ein Spezifikationsverweis ist an seiner Deklaration entfallen (low, B4).**

Jedes Zitat der Implementierer-Liste per `grep` im Zielfile wiedergefunden. An einem Konstrukt, das es belegt:
`administrator_commissioning.go:646-651` (Busy, `…Server.ts:216-224`), `:659-667` (PakeParameter, `element.ts:61`),
`:669-675` (WindowNotOpen, `…Server.ts:157-160`, `…Logic.cpp:115-119`), `:654-657` (InvalidFields),
`bridge/commissioning_window.go:1290-1293`, `cluster/core/definitions.go:27-31`, `camera/pushtransport.go:312-313`
(vor `pushErr`).

**B3 (low) — freistehende Zitat-Absätze (Leerzeile davor und danach, kein Bezeichner):**
`operational_credentials.go:471-505` (drei Absätze: ConstraintError `…Server.ts:247-252`, `:329-332`; InvalidCommand
`:98-100`, `:121-123`, `:160-164`, `:456-469`; `errors.ts:55-57`) — `errOpcredsInvalidArg` (`:507`) folgt erst nach
zwei fremden Absätzen; `group_key_management.go:167-172` (NotFound, `GroupKeyManagementServer.ts:386-394`) steht
zwischen dem Doc-Kommentar von `errGroupKeyMgmtInvalidValue` (`:163-165`) und dessen `var` (`:174`) und trennt beide,
die Stellen selbst sind `:1414`, `:1426`, `:1468`; `bridge/commissioning_window.go:1269-1273` (Doppel zu `:1290-1293`);
`cover/windowcovering_server.go:540-542`; `thermo/thermostat_server.go:1967-1973`; `lock/users.go:35-37` (Stelle
`:89`); `core/time_synchronization_features.go:1182-1183` (Stellen `:1208`, `:1214`); `tls/client.go:273-274`;
`jointfabric/administrator.go:55-57` (vor `statusErr`, einem `spec.Errorf` ohne Cluster-Status; die
`ClusterErrorf`-Stellen sind `:440-448`, `:540-542`). Der Inhalt stimmt weiter, nur benennt der Satz kein Konstrukt
mehr; citecheck prüft die Zeilenbereiche, nicht den Ort.

**B4 (low) —** `errOpcredsFailsafeRequired` (`operational_credentials.go:1271`) hat keinen Kommentar mehr; der
entfernte nannte „Status::FailsafeRequired (0xCA) per Matter §11.18.6.4/.8/.9". Kein Referenzzitat verloren (die
Aufrufstellen `:2109`, `:2326`, `:2825` bleiben; `:575` nennt §11.18.6.4/.5/.8), nur der Satz an der Deklaration. Der
entfernte Kommentar von `opcredsInvalidCommandErr` („VID-Verification … §8.9") war schon vorher unzutreffend für
AddNOC `:2305`; sein Wegfall ist kein Verlust.

## Freigabe

**Ja, mit Auflage (keine blockiert den Merge der Welle, alle low, im selben PR zu erledigen):**

1. B1: die Kommentare an `operational_credentials.go:3065-3067`/`:3084-3087`, `vid_verification.go:161-165` und
   `access_control.go:1294-1297` um den Host-Status ergänzen oder — falls FAILURE dort fest bleiben soll (review II,
   R2-P6-err-1027) — an diesen fünf Stellen bei `%v` bleiben; die Wahl unter „Angenommene Entscheidungen" eintragen.
2. B3/B4: die freistehenden Absätze an das Konstrukt setzen, das sie belegen (Aufrufstelle oder `var`), mindestens
   `group_key_management.go:163-174` (Doc-Kommentar von seinem `var` getrennt) und `operational_credentials.go:471-507`.
3. B2: ein Satz im Kommentar von `classifyError`, dass ein `spec.StatusError` in der Cluster-Status-Stufe gefunden
   wird und damit der äußerste der Kette gilt.
