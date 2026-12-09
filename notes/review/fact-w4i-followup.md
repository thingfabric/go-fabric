# Faktennotiz W4-i-Folge — Store-Fehler an ACL-/GKM-Stellen (Fable, 2026-12-09)

Pins: matter.js `db91886c`, connectedhomeip `6170af84`. Code-Zeilen am main 563227a88 (vor dem Umbau).

## Mechanik

- chip: ein CHIP_ERROR, der kein IM-Status ist, wird FAILURE (`src/protocols/interaction_model/StatusCode.cpp:41-63`,
  Fallback `:62`; über `ActionReturnStatus.cpp:125-128`, `StatusIB.h:63`).
- chip ACL-/Extension-Write: `ChipErrorToImErrorMap` — `INVALID_ARGUMENT`/`NOT_FOUND` → ConstraintError, `NO_MEMORY` →
  ResourceExhausted, sonst unverändert, also FAILURE (`access-control-cluster.cpp:376-401`, Aufruf `:529-535`).
- matter.js Invoke: Fehler ohne StatusResponseError → FAILURE, auch aus dem Commit
  (`protocol/src/action/server/CommandInvokeResponse.ts:493`, `:509-520`). Write: SRE gibt seinen Code, sonst
  weitergeworfen (`AttributeWriteResponse.ts:445`, `:463-470`); wo der Wurf landet [U].
- go-fabric: `specserver.StatusOf` nimmt einen `contract.StatusError` der Kette vor jedem anderen Status
  (`cluster/specserver/status.go:37-56`); `%w` lässt einen Host-Status des Stores also auch durch ein äußeres
  `spec.Errorf(FAILURE, …)`.

## Stellen

| Stelle (563227a88) | chip | Urteil |
|---|---|---|
| AC `:942` fabricGone | kein Gegenstück [U] | FAILURE fest |
| AC `:1179` ReplaceACL | `access-control-cluster.cpp:131-146` → `:376-401` → FAILURE | FAILURE fest |
| AC `:1317` settleOwedClear | Delete `:271` → FAILURE | FAILURE fest |
| AC `:1326` persistExtension | `:258`, `:294`, `:316` → FAILURE | FAILURE fest |
| GKM `:868`/`:880` readFabrics | — | keine Änderung: kein Draht-Status (`ok=false` `:735-738`, `:764-767`; Log `:413-416`) |
| GKM `:959`/`:971` GroupKeyMap-Write | `SetGroupKeyAt` `GroupKeyManagementCluster.cpp:202-203`, `:223` → FAILURE | FAILURE fest |
| GKM `:1371`/`:1391` KeySetWrite | `:466-483`; nur `INVALID_LIST_LENGTH` → ResourceExhausted | FAILURE fest |
| GKM `:1428` KeySetRead | jeder `GetKeySet`-Fehler → NotFound (`:492-496`; Ladefehler `GroupDataProviderImpl.cpp:1723`); matter.js NotFound nur bei fehlendem Eintrag (`GroupKeyManagementServer.ts:388-398`) | FAILURE fest; Abweichung von chip → `BD-chip-KeySetReadStoreFailureIsFailure` |
| GKM `:1469`/`:1472` KeySetRemove | `:558-568`: NOT_FOUND/KEY_NOT_FOUND → NotFound, sonst FAILURE | FAILURE fest |
| GKM `:1486` ReadAllIndices | `:578-582` → FAILURE | FAILURE fest |

§5.3 war zu eng (es fehlten ACL `:1179`, GKM `:959`, `:971`, `:1371`, `:1391`, `:1486`). Kein Grund für einen
Host-Status an diesen Stellen: `contract.StatusError` ist für Host-Handler definiert, nicht für Store-Ports
(`contract/status.go:8-15`); die zwei Durchreich-Stellen in `cluster/core` sind Host-Handler
(`general_diagnostics.go:800`, `messages.go:583-590`).

`%s` statt `%w` hätte neun `errors.Is(err, errStoreDown)`-Prüfungen in `group_key_management_failure_test.go` gebrochen
(`:225`–`:297`, `:342`). Der Kommentar an AC `:939-941` („wrapping … for errors.Is“) widersprach FAILURE fest.
