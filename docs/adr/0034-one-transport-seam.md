# ADR 0034 — One transport seam: one StatusReport, one handshake reply, one set of session intervals, one resolver, one carrier, a checking encoder, typed transport ids

- **Status**: Accepted (owner, 2026-12-06; wave v0.36.0, PR A part 2 —
  review findings E18 and A7, owner decisions O1–O3 of
  `notes/review/plan-pr-a2.md` and O1, O2 of `notes/review/fact-resolver.md`)
- **Date**: 2026-12-06
- **Follows**: [ADR 0032 — the device side's peer path](./0032-the-device-sides-peer-path.md),
  whose direction (one session layer for both roles) it prepares and does
  not reach
- **Related**: [ADR 0019](./0019-tcp-bdx-and-the-ota-requestor.md)
  (Consequences bullet 1: the transport-neutral connection abstraction),
  [ADR 0026](./0026-architecture-principles.md) (principle 12: `client/`
  below the roles), [ADR 0013](./0013-generated-cluster-definitions.md)
  (amendment of 2026-12-06: the vocabulary half of the same wave),
  `notes/parity/by_design.md` `BD-Matter-OperationalResolveKnownFirst`,
  `BD-Matter-Datatype-TransportIDsTyped`

## Context

The seam between the transport and the two roles carried every concept at
least twice. A StatusReport was decoded by the bridge, by the client
stack (`exchange.StatusReport`) and by BDX (`bdx.StatusReport`), each with
its own shape. A PASE or CASE handler answered `(uint8, []byte, error)`.
The session intervals were a type per role (`node.SessionIntervals`,
`controller.SessionIntervals`), each with its own validation. There were
two operational resolvers: `mdns.OperationalResolver` with its own retry
loop for the bridge, and `client/discovery` for the client stack. A client
session was keyed by a `*net.UDPAddr` whose pointer identity chose a TCP
connection, and its transport was a flag of the manager
(`m.reliable` in `client/exchange/channel.go` before this change).
`Header.Marshal` encoded any header, also the shapes matter.js refuses to
encode. And the session id, the exchange id and the message counter were
bare `uint16` and `uint32` side by side in one signature — the bridge's
`Track(counter uint32, sessionID, exchangeID uint16, …)` in
`bridge/outbound_reliable.go`, where a swapped argument compiles.

## Decision

1. **One StatusReport.** `transport/mrp.StatusReport` — general code,
   protocol id, vendor id, protocol code, protocol data — with `Encode` and
   `DecodeStatusReport`, is the body of a StatusReport of every protocol,
   as matter.js's one generic `ProtocolStatusMessage`
   (`packages/protocol/src/protocol/ProtocolStatusMessage.ts:10-16` at
   `db91886c`; encode `:39-48`, decode `:50-66`), which Secure Channel and
   BDX instantiate (`securechannel/SecureChannelStatusMessageSchema.ts:10-14`,
   `bdx/schema/BdxStatusMessageSchema.ts:10-14`, BDX without protocol
   data). The codes are typed: `mrp.GeneralStatusCode` (matter.js
   `GeneralStatusCode`, `packages/types/src/protocol/definitions/general.ts:7-61`)
   and `mrp.SecureChannelStatusCode` (`secure-channel.ts:65-85`). A body
   shorter than 8 bytes decodes as `ok=false`; that form is the module's
   own (matter.js's reader throws). An initial StatusReport closes its
   session when its general code is Success and its protocol code
   CloseSession, whatever its vendor and protocol id, as matter.js reads it
   (`packages/protocol/src/securechannel/SecureChannelProtocol.ts:67-70`)
   and connectedhomeip (`src/protocols/secure_channel/UnsolicitedStatusHandler.cpp:52`
   at `6170af84`); the initiator's handshake report keeps its check of the
   whole protocol id, as connectedhomeip's
   (`src/protocols/secure_channel/PairingSession.h:196`).
2. **One handshake reply.** `mrp.HandshakeReply{Opcode, Payload}` — the
   zero value is no reply — is what the bridge's `PaseHandler` and
   `CaseHandler` and the client stack's CASE responder answer. The Secure
   Channel opcodes are a type, `mrp.SCOpcode`; 0x25 is no longer one of
   them, as neither matter.js's `SecureMessageType` (`secure-channel.ts:44-47`)
   nor connectedhomeip's `MsgType` (`src/protocols/secure_channel/Constants.h:65-68`)
   defines it.
3. **One set of session intervals.** `secure/sessionparams.Intervals`, with
   `Validate`, `Resolved` and `Apply`, is the session intervals of either
   role, as matter.js's one `SessionIntervals`
   (`packages/protocol/src/session/SessionIntervals.ts:11-34`, the defaults
   `:45-49`); `node.SessionIntervals` and `controller.SessionIntervals`,
   the two facades' names, are aliases of it, and the bridge names it
   directly. The active threshold is
   bounded at 65535 ms as matter.js bounds it (`:63`;
   `session/SessionManager.ts:63-69`); the idle and active intervals are
   unbounded there (`:59-62`). The module's own refusals — a negative
   value, one that is not whole milliseconds, one over `uint32` — say so.
4. **One resolver.** `mdns.OperationalResolver` and its retry loop are
   gone. `client/discovery.Names.ResolveOperational` implements the
   bridge's port `bridge.OperationalResolver`; `node` attaches its names
   (`node/client.go`), and `bridge` imports no `client/` package
   (`script/archcheck/layers.json`, a `forbidden` rule). The addresses the
   cache holds for the peer are answered at once, and a resolution runs only
   when it holds none — matter.js's order: the address stream starts with
   the known set (`packages/general/src/net/dns-sd/IpService.ts:151-170`),
   and resolution starts only for a service that is not reachable
   (`IpServiceStatus.ts:152-155`). `Service.Resolve` stays the mirror of
   `IpServiceResolution` (`IpServiceResolution.ts:26-134`): done at the
   first new address.
5. **One carrier.** `transport/route.Route` is a comparable value — the
   transport, the peer's address, the connection a TCP route names, the
   peripheral of a BLE route — and `route.Transport` is matter.js's
   `ChannelType` (`packages/general/src/net/Channel.ts:13-17`). The carrier
   is a property of the session, as in matter.js, where a session holds its
   channel (`packages/protocol/src/session/Session.ts:50`, `:361`) and the
   channel names its type (`protocol/MessageChannel.ts:74`): a client
   session carries its route (`exchange.Session.Route`), a channel names
   its transport itself, the exchange manager has one entry,
   `HandleMessage(buf, route)`, and a UDP address equal in value never
   selects a TCP connection.
6. **A checking encoder.** `message.Header.MarshalPacket` and
   `ProtocolHeader.MarshalPayload` are the only way to frame a header;
   `Marshal` is unexported. They refuse what matter.js refuses to encode —
   Secured Extensions (`packages/protocol/src/codec/MessageCodec.ts:441-443`),
   Message Extensions (`:452-454`), a group header without its destination
   group or source node id or with a destination node id (`:492-499`) — and
   nothing more.
7. **Typed transport ids.** `datatype.SessionID`, `datatype.ExchangeID`,
   `datatype.MessageCounter` and the constant `datatype.UnsecuredSessionID`
   (`MessageCodec.ts:33`) carry the header's ids from the header up, at the
   widths matter.js reads and writes (`MessageCodec.ts:226`/`:509`,
   `:276`/`:511`, `:467`/`:536`, `:470`/`:541`). matter.js brands none of
   them (`MessageCodec.ts:39`, `:44`, `:58`, `:63`; `session/Session.ts:269-270`;
   `protocol/MessageExchange.ts:294`; `protocol/MessageCounter.ts:46`), so
   this is ahead of matter.js and a row of the register
   (`BD-Matter-Datatype-TransportIDsTyped`). One `SessionID` names the local
   id and the peer's (O2): the wire has one field, and named fields keep the
   two apart. The types live in `datatype` (O1), the one package `contract`
   may name, because a contract port carries session ids (decision 8). A
   cluster's WebRTC session id is a cluster field, not a transport id, and
   stays `uint16`.
8. **The commissioning servers reached through capabilities.** `contract`
   holds what the bridge needs of the root's commissioning servers:
   `GeneralCommissioningServer` (one capability: the fail-safe's PASE
   session closer and attempt tracker, the commissioning window's end and
   state, and the PASE session closer of a successful
   CommissioningComplete), `ConfigurationVersionServer`, and the
   `CommissioningSession` the bridge puts in the context of a command of
   OperationalCredentials on endpoint 0 — by a concrete path or by a
   wildcard endpoint that resolves to endpoint 0 —, and of no other
   command. The
   servers call them: OperationalCredentials moves the PASE session onto
   the fabric of a successful AddNOC — a fabric the node holds, any other
   index is refused —, as matter.js's server sets the session's fabric
   itself (`packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:277-284`),
   and GeneralCommissioning clears the PASE sessions on a successful
   CommissioningComplete through the closer the bridge wired, as
   matter.js's completes the commissioning through its fail-safe context
   (`GeneralCommissioningServer.ts:219-255`,
   `packages/protocol/src/common/FailsafeContext.ts:152`, `:157`). The
   bridge no longer reads their responses or asserts on `*core.X`; a
   GeneralCommissioning server without `GeneralCommissioningServer` is
   refused, and nothing is attached (fail closed). One capability rather
   than three: a server that takes the fail-safe's closer but not the
   completion's would leave the PASE session open after every
   commissioning, so the parts are required together. The two ports that connect OperationalCredentials to
   AccessControl for the default Administer entry, `AdminEntrySource` and
   `AdminEntryReporter`, are the bridge's, not `contract`'s: they name
   `store.ACLEntry`, and `contract` imports the standard library and
   `datatype` only.

   *Amended by the v0.36.0 wave (C4):* the capability is one port the
   bridge attaches, `AttachCommissioningSessions(contract.CommissioningSessions)`,
   in place of five setters — the server keeps the first port, so no later
   caller replaces the closers; the window's end and state are read live
   through it. `AdminEntrySource` registers an additive callback
   (`OnAdminEntryInstalled`, returning its stop) instead of replacing one.

   *Amended by #713:* the two ports are `contract`'s —
   `contract.AdminEntrySource` and `contract.AdminEntryReporter` — and
   name `contract.ACLEntry`, a role-neutral ACL entry value (fabric index,
   privilege, auth mode, subjects, targets) typed through `datatype` and
   the contract's `AuthMode`. `store.ACLEntry` stays the stored row;
   `cluster/core` converts between the two at the capability methods,
   mapping the auth mode by name. *Note, 2026-12-10:* since #33 the
   contract's `AuthMode` is gone — store and port name one
   `datatype.AuthMode` with the wire numbers, and `cluster/core` maps no
   name but passes PASE, CASE and Group through and reads every other value
   as `datatype.AuthModeNone` (`entryAuthMode`). The `contract` import rule is unchanged,
   and `AttachRootClusters` still fails closed without either capability.
   Every other port that carries an entry names the same value — the
   dispatcher's ACL lister and auxiliary lister, the AccessControl
   server's auxiliary source, `groups.Manager.AuxiliaryACL`,
   `AccessControl.EnsureEntry` — and `core.StoredACL` reads a store's ACL
   in it; only the persistence ports the store implements keep
   `store.ACLEntry`.

## Compared with the others and with before, the right cut

- **Than matter.js**: equal in behaviour on the StatusReport, the session
  intervals, the resolver's order, the carrier per session and the
  encoder's refusals. Ahead in one point: the transport ids are types, so a
  swapped session id and exchange id is a compile error. Behind in two: the
  resolver port has no "unreachable" report back — matter.js marks a
  service unreachable after a network error or a retransmission
  (`packages/protocol/src/peer/PeerConnection.ts:767-771`, `:913-919`) and
  resolves beside the attempts, here a cached address that failed is
  returned again until its record expires (`BD-Matter-OperationalResolveKnownFirst`);
  and the two stacks of ADR 0032 remain.
- **Than connectedhomeip**: its resolver queries anew for every request
  (`src/lib/address_resolve/AddressResolve_DefaultImpl.cpp:203-216`), the
  ICD check-in included (`src/app/icd/server/ICDCheckInSender.cpp:106-111`);
  here a lookup the cache can answer costs no mDNS round. The CloseSession
  check is the same as its own.
- **Than before**: one decoder per message where there were three, one
  session-intervals type a role is configured with where there were three
  (the client stack's MRP timing value stays, below), one resolver where there were
  two, a carrier that is a value instead of a pointer's identity, an
  encoder that cannot emit a header matter.js refuses, and ids the
  compiler tells apart. The removals are breaks (`CHANGELOG.md`, wave
  v0.36.0), each with its migration; the four known consumers met few of
  them (`notes/review/read-consumers-pr-a2.md`).
- **The cut**: `transport/route` is role-neutral and imports the standard
  library only, so the client stack carries it now and a device-side
  session can carry the same value later; `datatype` stays a leaf;
  `contract` names identifiers and capabilities, never a store or a
  transport type; `bridge` stays free of `client/` and reaches the
  resolver through its port; `node` composes, as ADR 0032 decided.

## What stays for the one session layer

- **Two session-id spaces.** The bridge's sessions (`secure/operational`)
  and the client stack's (`client/exchange`) allocate their ids apart; the
  typed `SessionID` does not merge them.
- **The bridge's carrier.** The bridge addresses its sessions through
  `connRoute` (`bridge/conn.go`), not `route.Route` (O3: it moves with the
  one session layer, review finding E4).
- **The MRP timing value.** `client/exchange.Intervals` stays the timing
  value of one side of a session inside the client stack;
  `sessionparams.Intervals` is the one type a role is configured with.
- **The ADR 0008 initiator.** `bridge/case_initiator.go` stays for the
  re-establishment of former subscriptions.
- **The long-lived resolver.** A service per peer with its reachability
  status, resolving beside the attempts, for the bridge's paths
  (re-establishment, ICD check-in) through the peer stack — a later wave
  (`notes/review/fact-resolver.md`, owner decision O1).

## Consequences

- `transport/mrp`: `StatusReport`, `DecodeStatusReport`,
  `GeneralStatusCode`, `SecureChannelStatusCode`, `SCOpcode`,
  `HandshakeReply`; `EncodeStatusReport`, the bare `SCStatus…` constants
  and `SCOpcodePakeFinished` are removed. `bdx`: its StatusReport codec is
  removed. `client/exchange`: `StatusReport` and `DecodeStatusReport` are
  removed, `Session.Route`, `HandleMessage`. `secure/sessionparams`:
  `Intervals`. `transport/route`: new. `mdns`: `OperationalResolver`
  removed. `transport/message`: `Marshal` unexported. `datatype`: the
  three transport ids. `contract`: the commissioning capabilities.
  `CHANGELOG.md` names each break with its migration.
- `script/archcheck/layers.json`: `transport/route` imports the standard
  library only; `bridge` must not import `client/…`.
- ADR 0019's "transport-neutral connection abstraction in `bridge/`"
  (Consequences bullet 1) exists for the client stack as `route.Route`; the
  bridge's half is the remainder above.
