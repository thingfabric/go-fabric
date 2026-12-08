# Faktnotiz #713 — Fable-Prüfung, Worktree go-fabric-713, Branch bc-713, Diff 782491cca..b9a8bd6f9

Pins gemessen: matter.js db91886cbe74 (`git -C ../matter.js log -1`, = parity/schema.json:7), connectedhomeip 6170af8461b1.

## Gemessen

G1 Golden-Tabelle stimmt mit dem Stand vorher überein. `git archive d50659a83` in ein Scratch-Verzeichnis, dasselbe
   Raster mit `d.SetACLLister(row)` (Store-Form direkt, ohne core.StoredACL) gegen
   endpoint/testdata/stored_acl_decisions_713.golden: `ok`. Am HEAD über core.StoredACL: `ok`.
   Verteilung: 1680 x 0x7E, 120 x Success (72 CASE, 48 Group; Group+Administer gewährt nichts -> Administer-Sperre ist im Raster).
G2 Ordinalzahlen: store/acl.go:31-35 PASE 1, CASE 2, Group 3; contract/subject.go:20-41 None 0, Internal 1, PASE 2, CASE 3, Group 4.
   Privilegien beidseitig 1..5 (store/acl.go:20-24, contract/matter.go:219-229) -> uint8-Übernahme ist wertgleich.
G3 Konversion nach Namen: cluster/core/acl_entry_contract.go:38-49 (unbekannt -> AuthModeNone), :54-65 (None/Internal/unbekannt -> 0).
   Kein Wert-Cast im Nicht-Test-Code (grep `contract.AuthMode(`/`store.AuthMode(`: nur :91 store.Privilege(uint8)).
G4 Dispatcher vergleicht nur gegen Konstanten: endpoint/dispatcher.go:1756 (!= AuthModeCASE -> skip), :1828 (!= AuthModeGroup -> skip),
   :1840 Administer-Sperre, grantedBy default 0, grants() auf 1..5 begrenzt. AuthModeNone passt auf keinen Zweig -> fail-closed.
G5 Draht: aclEntryStruct nimmt nur store.ACLEntry (access_control_auxiliary.go:434-437, uint8(e.AuthMode)); ein contract.ACLEntry
   erreicht den Encoder nur über storeACLEntry (access_control.go:1661, auxiliaryEntries) -> vom Compiler erzwungen.
G6 Lister-Implementierer vollständig: core.StoredACL, bridge.pinnedACLSource (Fabric-Vergleich bleibt, subscribe.go:988),
   controller.servedACL (Fabric-Filter :216, CASE nach Namen), endpoint.UnenforcedACL (CASE nach Namen), groups.Manager.AuxiliaryACL (Group nach Namen).
   node/node.go:427 hängt core.StoredACL{Store: n.st} an; StoredACL ohne Store -> Fehler -> CheckACL verweigert (dispatcher.go:1722-1726).
G7 bridge/subscribe.go:818, :830 vergleichen passedACL/refusedACL mit reflect.DeepEqual. Vorher store.ACLEntry (mit ID, Position),
   jetzt contract.ACLEntry (ohne). store/schema.sql:186 `id INTEGER PRIMARY KEY AUTOINCREMENT`, ReplaceACL = DELETE + INSERT.
G8 EnsureEntry (access_control.go:1703-1712) prüft nur den Fabric-Index; storeACLEntry macht aus AuthModeNone/Internal eine Zeile mit AuthMode 0.

## Referenzen (gelesen am Pin)

R1 connectedhomeip src/access/AccessControl.h:136 `CHIP_ERROR GetAuthMode(AuthMode & authMode) const`, :142 `SetAuthMode(AuthMode authMode)`
   — in class Entry. Belegt: der Eintrag trägt Access::AuthMode. Die Subject-Hälfte steht in src/access/SubjectDescriptor.h:36
   `AuthMode authMode = AuthMode::kNone;` (Include AuthMode.h :21). Aussage stimmt, Beleg der zweiten Hälfte fehlt.
R2 src/access/AuthMode.h:28-35 enum AuthMode (kNone, kInternalDeviceAccess, kPase, kCase, kGroup) — stimmt.
R3 matter.js packages/protocol/src/interaction/FabricAccessControl.ts:148-173 #addGrantedPrivilege: ProxyView -> +View; Operate -> +View;
   Manage -> +Operate,View; Administer -> +Manage,Operate,View. Kein Zweig fügt ProxyView hinzu. Kommentar :153-156: "Formally removed in Spec
   in 1.4.2 but SDK and tests still implement it". Doku contract.PrivilegeProxyView und grantedBy stimmen.
R4 matter.js packages/node/src/behaviors/access-control/AccessControlServer.ts:119-140 addDefaultCaseAcl: Administer/Case-Eintrag, emit
   accessControlEntryChanged (Added, adminNodeId null, adminPasscodeId 0). Doku contract.AdminEntryReporter stimmt (verschobener Text).
R5 Keine weitere neue Mirrors-/"as matter.js"-Aussage im Diff (grep über `+`-Zeilen: nur contract/acl.go und wave-plan I713-2).

## Gefolgert

F1 Zu G7: ein ACL-Rewrite mit gleichem Inhalt (neue Zeilen-IDs) galt vorher als "anderes ACL", jetzt als dasselbe. passed-Zweig: gleicher
   Inhalt -> gleiches Urteil, sicher. refused-Zweig: zweite Beobachtung beendet die Subscription jetzt auch über einen inhaltsgleichen Rewrite
   hinweg; Richtung fail-closed. Nicht gemessen (kein Test geschrieben).
F2 Golden-Raster deckt nicht: Hilfsquelle (kein auxLister, auxEnabled=false, Endpoint-0-Regel), PASE-/None-/Internal-Subject,
   Fabric-Achse (ein Fabric, kein Fremd-Fabric-Eintrag, kein Fabric 0/unresolvable), Endpoint-/DeviceType-Targets (Topology leer, nur ep 1),
   mehrere Einträge, CATs, unbekannter gespeicherter AuthMode (0, 4). Nur die erste und die letzte liegen auf dem geänderten Pfad.
