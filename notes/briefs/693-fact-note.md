# 693 — fact note: certificate serials without DER sign padding

Read 2026-12-04. go-fabric `0704f6318` (main), matter.js
`db91886cbe742f28d2d6ae513dfc33988436bf02` (checkout HEAD verified),
connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20` (checkout HEAD
verified). Consumers read at: go-fabric-server `fe322ae7` (one behind
origin), openccu-loom `299ca47b`, go-ha2fabric `c6a2ad7`, go-fabric-ui
`0eb60f8`. Everything below is read from the lines cited or from the one
command run named in §2; what is not is marked **unverified**.

## Verdict

The issue's hypothesis holds, and it is wider than the issue says: **the
defect is matter.js's, mirrored faithfully**. matter.js at the pin writes the
same unpadded TLV serial and signs the same padded TBS. The fix is therefore a
deliberate divergence from matter.js with connectedhomeip as the authority
(field evidence: 10 CHIP-SDK nodes reject, issue 693 comments), not a parity
gap.

## 1. The defect in go-fabric

| Where | What it does | Verdict |
| --- | --- | --- |
| `controller/ca/encode.go:121-127` `serialBytes` | `big.Int.SetUint64(id).Bytes()`, `00` for zero: minimal **unsigned** bytes. 128 → `80` | wrong for every id whose top byte has bit 7 set |
| `controller/ca/encode.go:140` | puts those bytes at TLV tag 1 | carrier |
| `secure/mattercert/tbs_der.go:330-337` `buildTBS` | `new(big.Int).SetBytes(c.SerialNumber)` → `asn1.Marshal` of a `*big.Int` (`:315`): reads the TLV bytes as **unsigned** and re-encodes minimally. `80` → `02 02 00 80`; `00 80` → `02 02 00 80`; `00 01` → `02 01 01`; `FF` → `02 02 00 FF` | not a verbatim copy |
| `controller/ca/encode.go:188-213` `signCert` | signs `sha256(TBSToDER(decode(own TLV)))` and checks the signature over the same digest (`:197-205`) | the self-check shares the converter, so it cannot see the mismatch |
| `secure/mattercert/tbs_der.go:102-105` | a certificate read by `DecodeDER` returns its kept `TBSDER` unchanged | correct, unaffected |
| `secure/mattercert/der.go:68` `DecodeDER` | TLV serial = the DER INTEGER content, verbatim | correct (same as chip `CHIPCertFromX509.cpp:457-458`) |
| `secure/mattercert/encode.go:29` `Encode` | writes `c.SerialNumber` as given | correct, carrier only |
| `controller/attestation/validate.go:524-530`, `controller/dcl/cert.go:137-143` | already build the DER INTEGER content with the sign byte (for revocation lookups) | correct; two copies of the helper the CA lacks |
| `secure/attestation/builder.go:152,182` (PAI/DAC), test CAs in `controller/dcl`, `controller/attestation`, `examples/reference-bridge` | serial is a `*big.Int` handed to `crypto/x509` | correct (stdlib DER); DER certificates never pass `buildTBS` |
| `cluster/jointfabric/icac.go:55` | own hash over `mattercert.TBSToDER(icac)` | uses the same converter; must follow whatever §3 decides |

All three certificate kinds the CA issues go through `serialBytes`: root
(serial 0 → `00`, fine), ICAC (`ca.go:608-610`, id 1 when created with the CA
at `ca.go:374-377`, fine) and NOC (`ca.go:705-706`). No other producer of a
TLV serial exists outside tests (grep `SerialNumber|serialBytes|certTagSerial`
over `secure controller commissioning client internal bridge store examples
script`).

Broken ids: every id whose minimal big-endian form starts with a byte ≥ 0x80:
128–255, 0x8000–0xFFFF, 0x800000–0xFFFFFF, … and all ids ≥ 2^63.

**Device side, opposite direction** (`secure/mattercert/verify.go:701-716`
`verifySignature` → `TBSToDER`; callers `secure/sigma/protocol.go:1298`
Sigma3, `secure/sigma/initiator.go:320` Sigma2,
`cluster/core/operational_credentials.go:2418,2663` AddNOC/UpdateNOC):

| Incoming TLV serial | Issuer signed over | go-fabric rebuilds | Result today |
| --- | --- | --- | --- |
| `00 80` (CHIP, conformant) | `02 02 00 80` | `02 02 00 80` | accepted — correct. Real fixture: the LG TV NOC, 21 octets `00 b4 5b…` (`certificates_parity_matterjs_test.go:355-359`, table verified by `:102-138`; that this row is in the iterated table is read from the literal, not run) |
| `80` (matter.js CA, go-fabric CA) | `02 02 00 80` | `02 02 00 80` | accepted; a CHIP device rejects the same certificate |
| `FF…` negative serial, signed verbatim (`02 01 FF`) | `02 01 FF` | `02 02 00 FF` | **rejected**, CHIP accepts |
| `00 01` non-minimal, signed verbatim | `02 02 00 01` | `02 01 01` | **rejected**, CHIP accepts |

So a correctly padded CHIP serial is **not** mis-converted. The inbound defect
is limited to serials that are not canonical positive DER (negative or
non-minimal). Whether any ecosystem CA issues such serials is **unverified**;
chip's own issuer refuses negative ones (`GenerateChipX509Cert.cpp:341`) and
chip-cert masks the sign bit (`CertUtils.cpp:297-298`).

## 2. Reference

**connectedhomeip**

- `src/credentials/CHIPCert.h:75` — `kTag_SerialNumber = 1, /**< [ byte string ] Certificate serial number, in BER integer encoding. */`
- TLV → X.509: `CHIPCertToX509.cpp:503-506` — `reader.Expect(kTLVType_ByteString, ContextTag(kTag_SerialNumber))`, `reader.Get(certData.mSerialNumber)`, `writer.PutValue(kASN1TagClass_Universal, kASN1UniversalTag_Integer, false, certData.mSerialNumber.data(), …size())`. `ASN1Writer::PutValue` is `EncodeHead` + `WriteData(val, valLen)` (`src/lib/asn1/ASN1Writer.cpp:322-331`): a verbatim copy, no normalisation.
- X.509 → TLV: `CHIPCertFromX509.cpp:457-458` — `ASN1_PARSE_ELEMENT(…Integer); writer.PutBytes(ContextTag(kTag_SerialNumber), reader.GetValue(), reader.GetValueLen())`: verbatim content.
- The signature is checked over the hash of that converted TBS: `CHIPCertToX509.cpp:674-688` (`Hash_SHA256(asn1TBSBuf…, certData.mTBSHash)`), `CHIPCert.cpp:247` (`ECDSA_validate_hash_signature(cert.mTBSHash, …)`).
- chip's CA: `GenerateChipX509Cert.cpp:341` refuses a negative serial, `:357` `writer.PutInteger(requestParams.SerialNumber)`; `ASN1Writer.cpp:73-93` `PutInteger(int64_t)` is minimal **two's complement** (drops a leading `00` only when the next byte's bit 7 is clear) → 128 is `00 80`. `ExampleOperationalCredentialsIssuer.cpp:65` uses `serialNumber = 1`.
- Where the field failure comes from: `CASESession.cpp:2155-2157` — any error in Sigma3 handling sends `kProtocolCodeInvalidParam`; AddNOC verifies the chain in `FabricTable.cpp:348-352` → `VerifyCredentials` (`:401-432`, `LoadCert(noc, kGenerateTBSHash)`).
- Test certificates: none in `src/credentials/tests/CHIPCert_test_vectors.cpp` has a serial with a sign byte or a first byte ≥ 0x80 (all 8-byte serials start 0x03–0x7a, lines 247…2277; `PDCID01` is `01`, `:2401`); a tree-wide grep for a leading `0x15, 0x30, 0x01, <len>, 0x00|≥0x80` finds nothing. **There is no chip fixture for this case.**

**matter.js**

- CA: `packages/protocol/src/certificate/CertificateAuthority.ts:228, :258, :299` — `serialNumber: Bytes.fromHex(toHex(id))`; `packages/general/src/util/Number.ts:46-49` `toHex` pads only to an even hex length. 128 → TLV `80`.
- TLV schema: `kinds/definitions/operational.ts:129` `serialNumber: TlvField(1, TlvByteString)`.
- TBS: `packages/general/src/crypto/X509.ts:61` `serialNumber: DatatypeOverride(DerType.Integer, serialNumber)` → `packages/general/src/codec/DerCodec.ts:247-248` → `#encodeInteger` (`:385-398`): prepends one `00`, then strips leading `00` while the next byte is < 0x80. That treats the bytes as **unsigned** and normalises. Sign and verify both use it (`kinds/Certificate.ts:130, :166, :187-191`; `Noc.ts:190`, `Icac.ts:161`, `Rcac.ts:135`); a certificate read from DER keeps `tbsDer` (`Certificate.ts:188-189`) and its serial is the INTEGER content verbatim (`:709`).
- Measured, one run of the built `packages/general/dist/esm` (built 2026-11-27 16:37, after the pin commit of 14:18; that the build is of the pin is inferred from the dates): id 0x7f → TLV `7f`, DER `02017f`; 0x80 → `80`, `02020080`; 0xff → `ff`, `020200ff`; 0x100 → `0100`, `02020100`; 0x8000 → `8000`, `0203008000`; inputs `0080` → `02020080`, `0001` → `020101`, `ff` → `020200ff`.

**Conclusion.** In chip the TLV serial **is** the DER INTEGER content
(two's complement, sign-padded), copied both ways. matter.js and go-fabric
treat it as an unsigned magnitude and re-encode. go-fabric's converter equals
matter.js's exactly; `encode.go:117-120`'s comment is a true statement about
matter.js. Why matter.js has not met it in the field: its CA stores the counter
only once, at creation (`CertificateAuthority.ts:182`, the one `options.set`;
`generateNoc` increments in memory, `:294`), while go-fabric saves it per NOC
(`BD-Matter-CA-CounterSavedPerNOC`, `by_design.md:3400-3412`) and rotates the
controller's NOC at every start (`controller/controller.go:518`,
`fabricauthority.go:149-151`) — the counter reaches 128 after ~127 starts.

## 3. Fix design

1. **Encoder (required).** `serialBytes` returns the DER INTEGER content of
   the non-negative id: minimal big-endian, one `00` in front when bit 7 of
   the first byte is set. One helper in `secure/mattercert` replaces the three
   copies (`encode.go:121`, `validate.go:524`, `dcl/cert.go:137`). After this
   the issued bytes are canonical, so chip's verbatim copy, matter.js's
   normalisation and ours all produce the same TBS: the certificate verifies
   everywhere.
2. **Converter (recommended).** `buildTBS` copies the TLV bytes verbatim into
   the INTEGER as chip does (`tbsCertificate.SerialNumber` becomes an
   `asn1.RawValue{Class: universal, Tag: INTEGER, Bytes: c.SerialNumber}`; the
   zero branch `:331-336` and `TestBuildTBS_ZeroSerial`,
   `verify_test.go:2107-2130`, go). `TBSToDER` is then "the bytes a CHIP node
   hashes" for any issuer.
3. **Verifier keeps matter.js's form as a second, bounded attempt
   (recommended, see §4 for why it is needed).** `verifySignature` checks the
   verbatim TBS; only when the serial is *not* canonical positive DER does it
   also check the TBS with the normalised serial (what `#encodeInteger`
   builds). Acceptance becomes chip ∪ matter.js; for canonical serials (every
   conformant issuer) there is one form and no second attempt. No forgery
   path opens: both forms carry the same TLV serial octets — as the INTEGER
   content itself, or as the unsigned magnitude re-encoded — and either needs
   the issuer's signature over a TBS equal in every other field. `cluster/jointfabric/icac.go:55-66` must use the
   same helper instead of its own hash.
4. **The CA's self-check gets an independent oracle.** `signCert`'s check
   stays, but a test parses the issued certificate (TBS + signature as X.509
   DER) with `crypto/x509` and checks serial value and `CheckSignatureFrom` —
   a converter that is not ours.

Existing certificates: canonical serials are untouched by all three steps
(byte-identical TBS). Only certificates with a non-canonical serial change
behaviour, and step 3 keeps those verifying here.

## 4. Field migration

Persistence is in this module: `controller/ca/persist.go:105,123`
(`controller.ca` → `nextCertificateId`), `controller/controller.go:503,518`.
go-fabric-server has no handling of its own (grep `nextCertificateId|
controller.ca|matter_settings|noc_rotated` at `fe322ae7`: no hit); the other
three consumers have no hit on `controller/ca|nextCertificateId|TBSToDER`.

| Certificate | State after the fix | Action |
| --- | --- | --- |
| Controller's own NOC, serial in a broken range | Rejected by CHIP nodes until replaced. Replaced at the next start by the rotation — **but** `DefaultFabric` first runs `NewFabric` (`fabricauthority.go:145`), whose `checkStoredNOC` verifies the stored NOC (`fabric.go:414-418`). With a strict verbatim verifier that fails with `ErrFabricMismatch` and the controller does not start. | With §3.3: nothing; the first start after the upgrade issues a canonical NOC, also when the counter still stands in 128–255. The counter needs no change. |
| The same, with `FabricConfig.OperationalSigner` | Not rotated (`fabricauthority.go:149`), stays broken | Re-issue for the same key when the stored NOC's serial is not canonical (the CA needs only the public key) — small addition to `DefaultFabric`. |
| Device NOC, broken serial, CHIP device | Expected not to exist: AddNOC verifies the chain (`FabricTable.cpp:348-352`), so that commissioning failed. **Unverified in the field** — issue 693 shows only the controller's NOC. | None. |
| Device NOC, broken serial, go-fabric or matter.js device | Works today with go-fabric and matter.js peers, fails against a CHIP node in the same fabric. Stays valid here with §3.3; a strict verifier would cut the node off in Sigma2 (`initiator.go:320`) and also block the repair (`noc_update.go:1150`). | `Commissioner.UpdateOperationalCertificate` (`noc_update.go:342`) re-issues. Recommended: the controller logs a warning when a peer NOC under its own CA has a non-canonical serial; the host decides when to update. No automatic UpdateNOC — it arms a fail-safe on a node unprompted. |
| ICAC | id 1 at creation (`ca.go:374-377`) | None. |
| NOCs from a matter.js CA with id in a broken range, shown to a go-fabric device | Accepted today; stays accepted with §3.3 | None. |

At most the ids 128–255 are affected per installation (the next range starts
at 32768).

## 5. Tests

- `controller/ca`: table over ids 0, 1, 0x7F, 0x80, 0xFF, 0x100, 0x7FFF,
  0x8000, 0xFFFF, 0x10000, 2^63, 2^64−1 (through
  `Stored.NextCertificateID`): TLV serial bytes; TBS INTEGER bytes
  (`02 01 7F`, `02 02 00 80`, `02 02 00 FF`, `02 02 01 00`, `02 03 00 80 00`);
  `crypto/x509` parse + signature (§3.4).
- `secure/mattercert/tbs_der_parity_matterjs_test.go` (exists): verbatim rule
  per chip `CHIPCertToX509.cpp:503-506` — `00 80`, `80`, `FF`, `00 01`;
  a certificate with TLV `80` signed over `02 02 00 80` (matter.js's form,
  the values measured in §2) still verifies; one with TLV `FF` signed over
  `02 01 FF` (chip's form) verifies; the LG row stays green.
- `controller/ca/certificateauthority_parity_matterjs_test.go` (exists, `:58-60`
  already reads the serial unsigned): the divergence case for id 128 with the
  by_design id.
- `controller/commissioner`: a stored fabric whose NOC has serial `80` in the
  old form loads, rotates and comes out canonical; with an
  `OperationalSigner` it is re-issued.
- Byte-for-byte against chip: not available from the tree (§2, no fixture).
  The live guard would be a commissioning of a CHIP app by our controller
  with the counter preset to 128; whether a `chiptool.yml` leg has that
  direction is **unverified** (`internal/chiptool/doc.go:38-50` names
  all-clusters apps as DUT and control).

## 6. Registers, CHANGELOG, decisions

- `notes/parity/by_design.md`: new entry, e.g.
  `BD-Matter-CertSerialIsDERIntegerContent` — matter.js marker
  `CertificateAuthority.ts:228/258/299` + `DerCodec.ts:385-398`, authority
  `CHIPCert.h:75`, `CHIPCertToX509.cpp:503-506`, `ASN1Writer.cpp:73-93`;
  retire condition: matter.js writes the sign byte (re-read at each pin
  lift). Cross-reference from `BD-Matter-CA-CounterSavedPerNOC`. Not a
  findings-register item (no gap against matter.js).
- Comments to rewrite from this note: `encode.go:117-120`,
  `encode.go:180-190`, `tbs_der.go:98-101`.
- CHANGELOG `### Fixed`: "`controller/ca`: a certificate serial of 128–255
  (and every id whose first byte has its top bit set) is written with the
  DER sign byte, so the certificate verifies on CHIP-SDK nodes; before, every
  controller-initiated CASE failed with `INVALID_PARAMETER` once the
  certificate counter passed 127 (issue 693). `secure/mattercert`: the TBS
  carries the TLV serial unchanged, as connectedhomeip converts it; a serial
  in matter.js's unpadded form still verifies. A controller repairs its own
  NOC at the next start."

Open decisions for the owner:

1. **Verifier shape.** (a) verbatim + bounded matter.js-form attempt —
   recommended: the only option that is correct against chip for every
   issuer, keeps what matter.js accepts, and does not strand installed
   controllers; (b) encoder only, converter unchanged — smallest change on a
   security path, fixes the field bug, keeps the inbound gap of §1; (c)
   strict verbatim — chip-exact, but stops affected controllers at start and
   cuts off their go-fabric/matter.js nodes; not recommended.
2. **Broken device NOCs.** Warn and leave the update to the host
   (recommended) or update automatically.
3. **Report upstream to matter.js** (same defect, values in §2) — the
   owner's to send; recommended, it is what retires the divergence.
4. **Release.** A fix release now; the affected add-on is on v0.26.0, so
   go-fabric-server needs the lift to ship it.

## Owner decisions (2026-12-04)

1. Verifier: verbatim, plus a bounded attempt in matter.js form for non-canonical serials only. Encoder writes DER INTEGER content. With an OperationalSigner, a NOC with a non-canonical serial is re-issued.
2. Broken device NOCs: warn; the host calls `UpdateOperationalCertificate`. No automatic UpdateNOC.
3. No upstream report to matter.js. The divergence is recorded in by_design.md only.
4. #693 goes into release v0.34.0, in the PR with #689/#692.
