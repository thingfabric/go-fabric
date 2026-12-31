# Joint Fabric

A Joint Fabric lets the administrators of several ecosystems share one
fabric. One administrator is the **anchor**: its NOC carries the
administrator CAT (`0xFFFF`) and the anchor CAT (`0xFFFE`), and it keeps
the fabric's registry. Another ecosystem's administrator joins through
**Joint Commissioning (JCM)**. The commissioner checks the joining
administrator's own fabric before it issues the NOC, and the host
consents.

matter.js has no Joint Fabric logic at its pin `db021da0`:
`JointFabricDatastoreServer.ts:14` and `JointFabricAdministratorServer.ts:14`
are empty subclasses, and its commissioning flow has no JCM step. The
module follows connectedhomeip at `043d5633`, ahead of matter.js. The
register rows are `BD-chip-JointFabricDatastore-RulesInServer`,
`BD-chip-JointFabricAdministrator-RulesInServer` and
`BD-chip-JCM-Commissioner`.

| Part | Package | Source of the rules | Host ports |
| --- | --- | --- | --- |
| JointFabricDatastore (`0x0752`) | `jointfabric.Datastore` | `src/app/server/JointFabricDatastore.cpp`, `joint-fabric-datastore-server.cpp` | `DatastoreSync` (required), `DatastoreStore` |
| JointFabricAdministrator (`0x0753`) | `jointfabric.Administrator` | `joint-fabric-administrator-server.cpp`, `JCMCommissionee.cpp` | `AdministratorPort` (required), `CommissionerReach` |
| The trust verification both roles share | `client/jcm` | `src/credentials/jcm/` | — |
| The commissioner's JCM | `controller/commissioner` (`Options.JointFabric`) | `src/controller/jcm/` | `JointFabricOptions.Consent` |

## The administrator device

The JointFabricAdministrator device type (`0x0130`) mandates both
clusters. The kit mounts the module's servers when the declarations carry
their ports. Without the ports, the generated servers stay.

```go
jfa, err := device.NewJointFabricAdministrator(ctx, opts,
	dsdef.Declare{Sync: mySync, Store: myNode.Store()},
	jfadef.Declare{AdministratorPort: myKey, CommissionerReach: myReach})
```

The node gives the Administrator its fabric table, its commissioning
window and its fail-safe when the endpoint joins the topology. With
`node.Config.Client` on, it also gives an Administrator whose declaration
names no `CommissionerReach` its own: the node opens a CASE session to the
peer that invoked AnnounceJointFabricAdministrator (the `jfadef.Peer`
every method takes: the invoking session's fabric index and node id),
reads its AdministratorFabricIndex, Fabrics, TrustedRootCertificates and
NOCs unfiltered, and sends it SignVIDVerificationRequest with that
session's attestation challenge. The announcing node must grant this node
Administer on that fabric; a refused read answers the announcement
FAILURE. A host's own reach goes into the declaration as before. It tells
both servers about a fabric's removal. When the Joint Fabric is removed,
the datastore is wiped.

## The datastore and its sync

The Datastore holds the fabric's registry: the anchor (root CA, node id,
vendor id), the nodes, the administrators, the groups and group key sets,
the endpoints with their group memberships and bindings, and the nodes'
ACL entries. Each entry carries chip's state: `Pending`, `Committed`,
`DeletePending` or `CommitFailed`. The 20 commands change the registry
with chip's status codes. Examples: a duplicate is `CONSTRAINT_ERROR`, a
group of the administrator or anchor CAT is `CONSTRAINT_ERROR`, and a
missing key set is `NOT_FOUND`. A full table, a missing administrator and
an operation without a `DatastoreSync` answer `FAILURE`, which is chip's
answer for a plain `CHIP_ERROR`.

An operation that is refused changes nothing.

`DatastoreSync` is chip's delegate. `Sync…` writes an entry, or a node's
whole binding or ACL list, to the member node. `Fetch…` reads a node's
lists. A command answers once its change is in the registry; the sync runs
after the answer. The host methods of the same names, such as
`Datastore.AddACLToNode`, return when their syncs ended. `Datastore.Wait`
waits for the syncs that commands started.

**One node, one sync at a time.** The datastore calls the port for a node in
the order the entries changed, one call after the other; calls for different
nodes run side by side. Up to 64 syncs wait for one node
(`jointfabric.MaxQueuedNodeSyncs`); an operation that would queue more
answers `BUSY`, and the administrator repeats it. A port must not change the
same node's entries through the datastore from within a call.

**What an error means.** A sync that returns nil commits the entry, or
erases it when it was a removal. One that fails records `CommitFailed` with
the status the error names: return `contract.StatusError` with the node's
answer. An error without a status is `FAILURE`, a deadline `TIMEOUT`. The
next `RefreshNode` sends the entry again, a removal as a removal. An entry
that failed with `CONSTRAINT_ERROR` or `RESOURCE_EXHAUSTED` is dropped
instead: the node would refuse it again.

**Lists.** A node's bindings and ACL entries carry no list id, so one entry
reaches the node as a list: the datastore fetches the endpoint's bindings or
the node's ACL, edits the entry in or out by its value, and writes the list
back with `SyncEndpointBindings` or `SyncACLs`, an empty list included. An
ACL entry whose value changed replaces the value the node had before. The
port has no write of a single binding or ACL entry.

`RefreshNode` reconciles one node completely: endpoints, groups, bindings,
key sets and ACL, then the node goes `Committed`. What the administrator did
not put on the node is taken over, what the node lacks is sent. A list the
node refuses does not stop the later steps; the node then stays `Pending`
and the error names what failed. A fetch that fails ends the refresh, except
of an endpoint's groups or bindings. A node with a sync under way answers
`BUSY`. An endpoint that is missing from the node's list goes, with all the
registry had of it.

**What one node may have.** 256 endpoints, 256 group memberships, 192
bindings and 64 ACL entries ([Limits](limits.md#joint-fabric-datastore)). The
bounds are each node's own, so a node that lists more than it may is refused
and takes no place from another. `RemoveNode` removes the node with all its
entries, its key set entries included: a group key set changed later does not
reach it. chip removes the NodeList entry alone.

The tables persist as one settings record under the device's StableKey
when the declaration carries a `DatastoreStore`. The node's store is one.
A change whose save fails is undone and answers `FAILURE`, as the TLS
servers do. chip keeps the tables in memory only. Every attribute that a change touches is
reported. chip reports only NodeList.

## The administrator

- **AdministratorFabricIndex** is set by the host. It is also set when a
  fabric whose NOC carries the administrator and anchor CATs completes
  commissioning. That fabric then becomes the datastore's anchor, as chip's
  administrator application records it
  (`examples/jf-admin-app/jfa-common/src/JFAManagerBase.cpp:380-403` at `043d5633`). The application's
  other setup stays the host's: the default groups, the key set and the
  admin entry.
- **OpenJointCommissioningWindow** opens the node's enhanced window as a
  joint commissioning window, advertised with `CM=3`. It requires the
  accessing fabric, an AdministratorFabricIndex, a disarmed fail-safe and
  no open window. These failures answer the cluster statuses.
- **AnnounceJointFabricAdministrator** runs the JCMCommissionee. It reads
  the announcing commissioner's AdministratorFabricIndex, Fabrics,
  TrustedRootCertificates and NOCs through `CommissionerReach`, verifies
  the vendor id of its administrator fabric, and checks that fabric
  against the accessing one. On success the accessing fabric's VID is
  verified. One fabric at a time: while its verification runs or its
  fail-safe is armed, another fabric's announcement answers `BUSY`. The
  expiry of that fail-safe discards what the announcement recorded; the
  expiry of another fabric's does not. After a joint commissioning
  completed, announcements answer `INVALID_IN_STATE` until the joined
  fabric is removed or the node restarts.
- **ICACCSRRequest** returns the `AdministratorPort`'s CSR. It works only
  over CASE, under the fail-safe and after the VID verification.
  **AddICAC** checks an ICAC against the accessing fabric's root and the
  CSR's key, once per fail-safe. It keeps nothing, and the port does not
  hand the ICAC to the host yet.
- **TransferAnchorRequest** refuses the transfer with `NoUserConsent`,
  **TransferAnchorComplete** answers `SUCCESS` without effect. chip's
  handlers are empty.

The global trust anchors of a vendor come from the DCL.
`AdministratorConfig.TrustAnchors` and `JointFabricOptions.TrustAnchors`
take that lookup. Without one, both sides fail the Vendor ID
Verification (`VENDOR_ID_VERIFICATION_FAILED`, cause
`jcm.ErrNoTrustAnchor`): the commissioner does not ask for consent, and
the administrator answers an `AnnounceJointFabricAdministrator` with
`FAILURE`. `jcm.SelfAnchored` is the explicit opt-in to chip's
placeholder, the other side's own RCAC, for tests and examples. The
device kit's administrator (`device.NewJointFabricAdministrator`) takes
the lookup through its declaration's `TrustAnchors` port
(`jointfabricadministrator.Declare.TrustAnchors`); without one it fails the
verification.

## The commissioner side

```go
res, err := com.Commission(ctx, commissioner.Options{
	Fabric: jointFabric, Passcode: code, Addresses: addrs,
	CATs: []uint32{0xFFFF_0001}, // the administrator CAT for the joining administrator
	JointFabric: &commissioner.JointFabricOptions{
		TrustAnchors: dclTrustAnchors, // the vendor's root from the DCL
		Consent: func(ctx context.Context, info jcm.Info) (bool, error) {
			return askTheUser(ctx, info)
		},
	},
})
```

With `JointFabric` set, the flow runs step 10.2
`JointFabric.TrustVerification` after `OperationalCredentials.DeviceAttestation`
and before the certificates. chip runs the stage at the same place. The
step reads the device's AdministratorFabricIndex and its Fabrics, NOCs
and TrustedRootCertificates over the commissioning session. It then
verifies the administrator's endpoint, fabric and administrator CAT, and
verifies the vendor id: the device signs `SignVIDVerificationRequest`
over the session's attestation challenge. Last, it asks `Consent`, which
may take as long as the user needs: the flow keeps the fail-safe armed
while it waits (up to the device's cumulative fail-safe limit). `Consent`
must return when its `ctx` ends: with the commissioning's context, and when
the fail-safe can be kept no longer. The step then fails at once; an answer
that comes later is dropped and logged. An error of
`Consent` fails the step. The step fails with `ErrJointFabric` and a `jcm.Failure` that names the stage
and chip's result, for example `USER_DENIED_CONSENT`. A device whose
administrator fabric has no ICAC, or that carries a VID Verification
Statement, is refused. `JointFabricOptions.Progress` reports each stage.
`Options.CATs` sets the CATs of the issued NOC. Commissioning an anchor
uses the administrator and anchor CATs without `JointFabric`.
