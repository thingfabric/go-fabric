# Faktennotiz PR A Teil 2, Nachlauf (Fable, 2026-12-06)

Gelesen an: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (HEAD des
Checkouts = Pin, `parity/schema.json:7`), connectedhomeip
`6170af8461b10b1766044122ac83332c6d00ab20` (HEAD), go-fabric `c7198fa64`
(Branch `typed-ids-and-seams`). Alles aus den Zeilen gelesen, nichts
ausgeführt. Die Spezifikation wurde nicht gelesen; was sich auf sie stützt,
ist als ungeprüft markiert.

## 1. Falscher TLV-Typ in einem Command-Feld

**Urteil: go-fabric (INVALID_COMMAND) hat recht. Der Satz in
`notes/parity/by_design.md:592-596` (INVALID_ACTION "as matter.js's
`TlvNumber.validate`") ist für Command-Felder falsch.** matter.js antwortet
auf einem Invoke nie INVALID_ACTION wegen eines Feldfehlers.

Der Pfad (`packages/protocol/src/action/server/CommandInvokeResponse.ts`):

- `:484` decodiert (`#decodeWithSchema`), `:485-487` validiert
  (`requestTlv.validate`), ausser `skipValidation`.
- Decodierfehler, `:554-563`: `tlv.decodeTlv(value)` (`:556`, ohne Optionen,
  also ohne `relaxNumberTypeChecks`); ein Fehler, der kein
  `StatusResponseError` ist, wird zu `StatusResponse.InvalidCommandError`
  (`:558-562`; `StatusResponseError.reject` wirft nur Instanzen der eigenen
  Klasse weiter, `packages/general/src/MatterError.ts:97-101`).
- Ein falscher TLV-Typ ist genau so ein Fehler: `UnexpectedDataError`
  (`packages/types/src/tlv/TlvNumber.ts:124-131`, `TlvBoolean.ts:22-23`,
  `TlvString.ts:66-67`, `TlvObject.ts:205-207`), eine `MatterError`, kein
  `StatusResponseError` (`packages/general/src/MatterError.ts:188`).
- Validierfehler, `:529-535`: ein `ValidationError` mit Code InvalidAction
  wird auf InvalidCommand umgeschrieben; andere Codes bleiben.

`TlvNumber.validate` (`TlvNumber.ts:145-149`, die Zeilen des by_design-Satzes)
wirft `ValidationDatatypeMismatchError` nur für einen JavaScript-Wert, der
keine Zahl ist. Vom Draht ist das nicht erreichbar (der Decoder liefert
getypte Werte oder wirft vorher), und selbst dann schreibt `:533-535` den
Status auf INVALID_COMMAND um.

| Fehlerart | matter.js wirft | Status auf dem Invoke | Beleg |
| --- | --- | --- | --- |
| Falscher TLV-Typ (String statt uint, Null auf nicht-nullable, signed statt unsigned) | `UnexpectedDataError` beim Decodieren | INVALID_COMMAND | `TlvNumber.ts:124-131`; `CommandInvokeResponse.ts:554-563` |
| Pflichtfeld fehlt | `ValidationMandatoryFieldMissingError` (Code InvalidAction, `ValidationError.ts:45-49`) | INVALID_COMMAND (umgeschrieben) | `TlvObject.ts:253-261`; `CommandInvokeResponse.ts:529-535` |
| Wert ausserhalb des Bereichs (auch über der Breite: uint8-Feld mit 300) | `ValidationOutOfBoundsError` (Code ConstraintError, `ValidationError.ts:16-29`) | CONSTRAINT_ERROR | `TlvNumber.ts:151-156`; `CommandInvokeResponse.ts:525-526` |
| `ValidationDatatypeMismatchError` aus `validate` (Code InvalidAction, `ValidationError.ts:35-39`) | — | INVALID_COMMAND (umgeschrieben) | `CommandInvokeResponse.ts:533-535` |
| Unbekannter Enum-Wert (Modellprüfung im Node) | `UnknownEnumValueError` (ConstraintError) | CONSTRAINT_ERROR | `packages/protocol/src/action/errors.ts:99-103`; `packages/node/src/node/integration/ProtocolService.ts:692-696` |

DoorLock: fünfzehn Kommandos tragen `onValidationError = throwInvalidCommand`
(`packages/node/src/behaviors/door-lock/DoorLockServer.ts:1494-1516`). Für
sie entfällt die TLV-Validierung (`ProtocolService.ts:352-356`,
`CommandInvokeResponse.ts:317`), nicht das Decodieren; der falsche Typ bleibt
INVALID_COMMAND, und jeder Modell-Validierfehler wird ebenfalls
INVALID_COMMAND (`ProtocolService.ts:693-694`) — auch der Bereichsfehler, der
sonst CONSTRAINT_ERROR wäre. Das steht schon in `by_design.md:9514`.

OnOff und LevelControl haben keinen `onValidationError`-Eintrag (die einzigen
zwei Stellen: `DoorLockServer.ts:1515`,
`OperationalCredentialsServer.ts:636`); für sie gilt die Tabelle.

go-fabric: `cluster/spec/codec.go:137` (`wrongType` →
`im.StatusInvalidCommand`), gepinnt in `cluster/spec/codec_test.go:98`,
`:103`. Das ist der Spiegel. chip wurde nicht gelesen, matter.js lässt
nichts offen.

Abgrenzung: `by_design.md:2271-2272` ("a wrong type InvalidAction" in
`im.UnmarshalInvokeRequestTLV`) betrifft ein Feld der InvokeRequest-Nachricht
selbst, nicht ein Command-Feld — nicht Teil dieser Frage, nicht anfassen.

**Vorschlag, Ersatz für `by_design.md:592-596`:**

> The leniency is the absent field only. A present field of the wrong type
> is refused with INVALID_COMMAND and one above its width or range with
> CONSTRAINT_ERROR, as matter.js: a TLV element of another type fails the
> decode with an `UnexpectedDataError` (`packages/types/src/tlv/TlvNumber.ts:124-131`
> at `db91886c`), which the invoke answers INVALID_COMMAND
> (`packages/protocol/src/action/server/CommandInvokeResponse.ts:554-563`),
> and a value outside the bounds fails `validate` with a
> `ValidationOutOfBoundsError` (`TlvNumber.ts:151-156`), CONSTRAINT_ERROR
> (`ValidationError.ts:16-29`). No field error on an invoke is answered
> INVALID_ACTION: the invoke rewrites a `ValidationError` of that code to
> INVALID_COMMAND (`CommandInvokeResponse.ts:529-535`). Neither is masked
> into a different, valid value (W3-clucore-08).

Kein Findings-Eintrag, keine Code-Änderung. Zu prüfen bleibt (nicht
gemessen): ob irgendwo ein Test oder Kommentar noch INVALID_ACTION für ein
Command-Feld des falschen Typs behauptet (`grep -rn "InvalidAction" bridge/
cluster/` auf den Hand-Decodern).

## 2. `SCOpcodePakeFinished = 0x25`

**Urteil: entfernen. Kein Findings-Eintrag.**

- matter.js: `SecureMessageType` springt von `PasePake3 = 0x24` auf
  `Sigma1 = 0x30` (`packages/types/src/protocol/definitions/secure-channel.ts`,
  Enum ab `:12`, `PasePake3` bis `Sigma1` in `:40-43`); kein 0x25.
- chip: `enum class MsgType` (`src/protocols/secure_channel/Constants.h:52-76`)
  hat `PASE_Pake3 = 0x24` (`:65`), danach `CASE_Sigma1 = 0x30` (`:68`); kein
  0x25. `grep -rn "PakeFinished\|0x25" src/protocols/secure_channel/*.h *.cpp`
  ohne Treffer.
- go-fabric: die Definition `transport/mrp/ack.go:40` ist der einzige Treffer
  im Go-Code (`grep -rn SCOpcodePakeFinished .`: sonst nur `CHANGELOG.md:44`).
  Kein Sender, kein Empfänger, kein Test.
- Konsumenten, `grep -rn PakeFinished --include='*.go'`: openccu-loom
  `9d5a861b` 0, go-ha2fabric `6bc53a0` 0, go-fabric-ui `316c50c` 0,
  go-fabric-server `aea3568` 0.
- Ungeprüft: dass die Spezifikation 1.6.1 den Opcode nicht führt (nicht
  gelesen). Beide Referenzen kennen ihn nicht.

Begründung: ein Name ohne Verhalten ist weder Gap noch Divergenz — es gibt
nichts, was sich von matter.js unterscheidet, ausser einem exportierten
Namen für einen Opcode, den keine Referenz kennt. Das Findings-Register ist
für Verhalten; der Eintrag würde eine Altlast dokumentieren statt sie zu
entfernen (vor v1.0.0 kein Deprecation-Fenster).

**Vorschlag (Code):** Zeile `transport/mrp/ack.go:40` streichen;
`CHANGELOG.md:44` — den Namen aus der Liste der getypten Opcodes nehmen und
unter `### Removed` eine Zeile: `mrp.SCOpcodePakeFinished` (0x25) entfernt,
weder matter.js' `SecureMessageType` noch chips `MsgType` führen den Opcode,
kein Ersatz. Der API-Guard meldet den Bruch; er fällt in dasselbe Release wie
die Typisierung.

## 3. CloseSession-StatusReport: Vendor-ID und Protokoll-ID

**Urteil: Divergenz — go-fabric ist strenger als matter.js und als chip.
Kein Mirror; der Kommentar "Mirrors matter.js SecureChannelProtocol.ts:54-82"
deckt die Zusatzbedingung nicht.**

- matter.js `handleInitialStatusReport`
  (`packages/protocol/src/securechannel/SecureChannelProtocol.ts:54-83`):
  `:67` destrukturiert nur `generalStatus` und `protocolStatus`; `:70` prüft
  nur diese beiden. Der Decoder liest Vendor- und Protokoll-ID und gibt sie
  zurück, vergleicht sie aber nicht mit den Werten des Schemas
  (`packages/protocol/src/protocol/ProtocolStatusMessage.ts:51-67`; die
  Schema-Werte `#protocolId`/`#vendorId` gehen nur in `encode`, `:35-37`).
- chip `UnsolicitedStatusHandler.cpp:52`
  (`src/protocols/secure_channel/`): nur `GetGeneralCode() == kSuccess &&
  GetProtocolCode() == kProtocolCodeCloseSession`; keine Protokoll-ID.
- go-fabric `bridge/securechannel.go:2879-2881` (`onSecureChannel`) in
  `isClose` (`:2895-2898`): zusätzlich Protokoll-ID 0 und Vendor-ID 0.

Wirkung: ein CloseSession-Report mit fremder Vendor- oder Protokoll-ID
schliesst bei matter.js und chip die Sitzung; go-fabric ignoriert ihn mit
Debug-Log, die Sitzung bleibt bis zu ihrem Ablauf. Der Report kommt über die
gesicherte Sitzung; ein Sicherheitsgewinn der Prüfung ist nicht belegt.

Nebenbefund, zweite Nutzung von `onSecureChannel`
(`bridge/case_initiator.go:491`, `statusReportSuccessOr`, der
Erfolgs-Report des Handshakes): matter.js prüft auch dort nur General- und
Protokoll-Code (`packages/protocol/src/securechannel/SecureChannelMessenger.ts:247-272`);
chip prüft dort die ganze vendor-qualifizierte ID
(`src/protocols/secure_channel/PairingSession.h:196`, Vergleich über
`Protocols::Id::operator==`, `src/protocols/Protocols.h:41-44`). Diese Stelle
ist also chip-gleich und strenger als matter.js; die CloseSession-Stelle hat
keine Referenz hinter sich.

**Vorschlag — eine Entscheidung des Owners, zwei Optionen:**

a) *Spiegeln (Regel 1, matter.js modelliert es):* `onSecureChannel(r)` aus
   `isClose` in `handleSecureChannelStatusReport` nehmen; Test: CloseSession
   mit Vendor-ID ≠ 0 schliesst die Sitzung. `case_initiator.go:491` bleibt
   (chip-gleich) und bekommt die Zeile `PairingSession.h:196` als Beleg.
b) *Behalten und eintragen:* `by_design.md`-Absatz, Vorschlag:

   > **BD-Matter-CloseSession-ProtocolID — a CloseSession report is held to the Secure Channel protocol id.**
   > matter.js closes the session on an initial StatusReport whose general
   > code is Success and whose protocol code is CloseSession, whatever its
   > vendor and protocol id
   > (`packages/protocol/src/securechannel/SecureChannelProtocol.ts:67-70`
   > at `db91886c`; the decoder returns both unchecked,
   > `packages/protocol/src/protocol/ProtocolStatusMessage.ts:51-67`), and
   > so does connectedhomeip
   > (`src/protocols/secure_channel/UnsolicitedStatusHandler.cpp:52` at
   > `6170af84`). The bridge also requires protocol id 0 of vendor 0
   > (`bridge/securechannel.go` `onSecureChannel`), as connectedhomeip does
   > for a handshake's report
   > (`src/protocols/secure_channel/PairingSession.h:196`): a protocol code
   > is a code of the protocol the report names. A report that fails the
   > check is ignored and the session lives until it expires.

   Dazu den Kommentar über `handleSecureChannelStatusReport` um die
   Zusatzbedingung ergänzen.

Empfehlung: (a). Beide Referenzen stimmen überein, der Unterschied ist nur
bei einem fehlgeformten Peer sichtbar, und die strengere Seite (Sitzung
bleibt offen, obwohl der Peer sie geschlossen hat) ist die schlechtere
Fehlrichtung: der Peer hat seine Schlüssel verworfen, die Bridge sendet
weiter Reports in eine tote Sitzung. Der Satz "a protocol code is a code of
the protocol the report names" in (b) ist eine Lesart, kein gelesener
Spezifikationstext (ungeprüft).
