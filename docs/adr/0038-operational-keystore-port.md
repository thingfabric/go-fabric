# ADR 0038 — The node's operational key lives behind a keystore port

- **Status**: Accepted (coordinator decision W5-b, 2026-12-09; PR D, D6;
  owner decision B-O5)
- **Date**: 2026-12-09
- **Related**: [ADR 0026 — architecture principles](./0026-architecture-principles.md)
  (principle 7, amendment of 2026-12-09),
  [ADR 0029 — ICD split by role](./0029-icd-split-by-role.md),
  `notes/parity/by_design.md` entries `BD-chip-OperationalKeystore-Port`
  (with its row in the *Ahead of matter.js* register) and
  `BD-Controller-KeysBehindSigner`

## Context

The node's operational key of a fabric — the key its NOC certifies, which
signs the CASE handshake and the VID verification response — was drawn in
the process and kept in the store's identity rows
(`store.IdentityRecord.PrivateKey`). The controller's keys have had a
`crypto.Signer` seam since phase 11 and the device's attestation key since
wave v0.36.0 (E13); the node's operational key was the last key a host with
a secure element, an HSM or a key service could not keep out of the
process (review E14, owner decision B-O5).

matter.js has no seam here. The fabric holds its key pair
(`readonly #keyPair: Key`, `packages/protocol/src/fabric/Fabric.ts:75` at
`db91886c`), signs with it in the process (`sign`, `:355-357`) and
persists it with the fabric's configuration (`get config()`, `:163`,
`:172`; "we currently use this for persistence", `:161`;
`FabricManager.persistFabrics`, `packages/protocol/src/fabric/FabricManager.ts:216-228`).
The pair is drawn in the process, `FabricBuilder.create` →
`crypto.createKeyPair()` (`Fabric.ts:546-548`), once per fail-safe context
(`packages/protocol/src/common/FailsafeContext.ts:61`). "No seam" is
inferred from these lines, not a sentence of matter.js.

connectedhomeip has one: `Crypto::OperationalKeystore`
(`src/crypto/OperationalKeystore.h:28-249` at `6170af84`). One pending key
at a time (`:67`), replaced by a new one for the same fabric (`:65`),
signing only after Activate (`:62-63`), which serves AddNOC and UpdateNOC
before the commit (`:87-88`); Commit at CommissioningComplete
(`:105-109`); a Revert that cannot fail (`:184-186`), after which the
committed key signs again (`:179-180`).

## Decision

1. **The port.** `contract.OperationalKeystore` (`contract/keystore.go`)
   holds the node's operational key of each fabric; the node asks it for a
   CSR and for signatures, never for the key. Its lifecycle follows
   connectedhomeip's: CSRRequest calls `New`, which draws a pending key and
   returns the PKCS#10 request over it; AddNOC and UpdateNOC call
   `Activate` with the NOC's public key; CommissioningComplete calls
   `Commit`; the end of a fail-safe calls `RevertPending`; a fabric's
   removal and an AddNOC's rollback call `Remove`. `Signer` returns the
   `crypto.Signer` the CASE responder and SignVIDVerificationRequest sign
   with; `Has` and `HasPending` report the state. Its errors —
   `ErrKeystoreFabric`, `ErrKeystoreState`, `ErrKeystorePublicKey` — name
   connectedhomeip's `INVALID_FABRIC_INDEX`, `INCORRECT_STATE` and
   `INVALID_PUBLIC_KEY` (`:75-76`, `:114-115`, `:97-98`).
2. **Wiring.** A host brings its keystore through
   `node.Config.OperationalKeystore` (`core.OpcredsConfig.Keystore` below
   the facade); `OperationalCredentials.Keystore()` returns the one in use.
3. **The default is the store.** Without a host keystore the key stays in
   the identity rows, written with the row of an AddNOC or UpdateNOC,
   byte for byte as before the port, sealed when the store seals. With a
   host keystore the row's key is empty; the default keystore fails closed
   on such a row — it loads no key and signs nothing.
4. **Four departures,** each a paragraph of
   `BD-chip-OperationalKeystore-Port`: AddNOC's key is drawn for
   `datatype.NoFabric` and bound by `Activate`, as matter.js allocates the
   index only in AddNOC (`FailsafeContext.ts:259`); a CSRRequest for
   another target draws a new pair; the default keystore writes the pending
   key with the pending row, where connectedhomeip's writes it first in
   Commit (`src/crypto/PersistentStorageOperationalKeystore.cpp:262`,
   `:297-303`); a refused commit deletes the fabric, as connectedhomeip
   does (`src/credentials/FabricTable.cpp:2064-2071`).

## Consequences

- A host's own `store.Port` accepts an empty `IdentityRecord.PrivateKey`
  and `FabricCredentials.PrivateKey` (a break, `CHANGELOG.md`).
- With a host keystore the key is in no store row and no backup of the
  store.
- No wire change. connectedhomeip's `TestBasicLifeCycle`
  (`src/crypto/tests/TestPersistentStorageOpKeyStore.cpp:139-306`) is
  ported as `TestStoreKeystore_BasicLifeCycle`; its ephemeral-key and
  migration tests have no counterpart, as the port has neither method.
- At every pin lift the register row's marker (`Fabric.ts:355-357`) is
  re-read; a matter.js seam would be the verdict *caught up*.

## Alternatives considered

- **A `crypto.Signer` alone**, as the controller's keys: a signer cannot
  draw a pending key, activate it before the commit or revert it, so the
  fail-safe's key lifecycle would stay in the node and the key would be
  drawn where the node can read it. Rejected.
- **matter.js's shape, no seam**: copies a limitation; no key could stay
  out of the process. Rejected (architecture standard).
- **connectedhomeip's index at CSRRequest**: reserving the AddNOC fabric's
  index ahead would reach into the index counter. Rejected.
- **Removing the key fields from the store**: a database format break for
  every host without a keystore. Rejected; the fields may be empty.

## Better than the comparison targets, better than before, the right cut

- **Than matter.js:** a key the process cannot read becomes possible; in
  matter.js the key is a field of the fabric's persisted configuration.
- **Than connectedhomeip:** the same lifecycle, but the fabric index stays
  matter.js's (bound at `Activate`), `New` returns key and CSR in one call,
  and the signing surface is Go's `crypto.Signer`, which HSM and KMS
  libraries already implement.
- **Than before:** the node's last in-process key has its seam, and a host
  without a keystore sees no change.
- **The cut:** the module owns the lifecycle and its order against the
  fail-safe and the store; the host owns where the key lives. The port
  imports the standard library and `datatype` only, as `contract/` must.
