// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2024 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	hkdfPkg "crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// OperationalCredentials implements the Matter OperationalCredentials
// cluster (0x003E) per Matter Core Specification 1.5.1 §11.18.
// Mandatory on the Root endpoint.
//
// Responsibilities:
//
//   - Attestation surface (AttestationRequest / CSRRequest /
//     CertificateChainRequest) — produces the inputs the commissioner
//     needs to issue a NOC.
//   - NOC installation (AddNOC / UpdateNOC) — validates the
//     commissioner-supplied operational certificate and persists the
//     identity via [store.Store].
//   - Fabric maintenance (UpdateFabricLabel / RemoveFabric) — relabels
//     or evicts a fabric.
//   - Trusted root management (AddTrustedRootCertificate) — installs
//     the fabric's root CA before AddNOC binds an identity to it.
//
// The cluster keeps no in-memory fabric list — every read goes
// through [store.Store] so the persisted state is the source of truth.
type OperationalCredentials struct {
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements
	// description is [OperationalCredentials.MatterDescribe]'s value, inst's
	// with the global attributes, which nothing changes; debugTextMax the
	// bound of a NOCResponse's DebugText.
	description  contract.ClusterDescription
	debugTextMax int

	// initialFabricLabel is [OpcredsConfig.InitialFabricLabel].
	initialFabricLabel string
	store              StoreFacade
	// log is [OpcredsConfig.Logger]; slog.Default() when nil.
	log *slog.Logger

	// mu guards the fields below: the pending trust root, CSR nonce and
	// key of the running commissioning and the request's fabric.
	mu                  sync.RWMutex
	supportedFabrics    uint8                // from OpcredsConfig; default 254 (matter.js HEAD) when unset
	pendingTrustRoot    []byte               // last AddTrustedRootCertificate decoded as the 65-byte EC-P256 pubkey; consumed by AddNOC for CASE lookups + CompressedFabricID HKDF
	pendingTrustRootDER []byte               // last AddTrustedRootCertificate full Matter RCAC TLV bytes (verbatim); served by TrustedRootCertificates read
	pendingCSRNonce     []byte               // for binding AttestationRequest → CSRResponse
	pendingCSR          []byte               // the CSR over the fail-safe context's pending operational key, from the keystore's New on its first CSRRequest
	pendingCSRKey       []byte               // the public key pendingCSR certifies (uncompressed P-256 point), which AddNOC and UpdateNOC compare the NOC's with
	pendingCSRFabric    datatype.FabricIndex // the fabric the pending key was drawn for: the accessing fabric for UpdateNOC, NoFabric for AddNOC
	currentFabric       datatype.FabricIndex // FabricIndex of the fabric the current request runs against
	devAttestKey        crypto.Signer        // DAC signer (from config or the attestation provider)
	dacBytes            []byte               // Device Attestation Certificate (X.509 DER)
	paiBytes            []byte               // Product Attestation Intermediate (X.509 DER)
	cdBytes             []byte               // Certification Declaration (CMS-signed)
	// attestationMu serialises the first-use resolution of the
	// attestation material; attestationProvider is nil once resolved.
	attestationMu       sync.Mutex
	attestationProvider func(ctx context.Context) (OpcredsAttestation, error)
	onFabricInstalled   fabricInstalledHook
	// fabricLeaving are the callbacks of a fabric about to be removed
	// ([OperationalCredentials.OnFabricLeaving]), in registration order.
	fabricLeaving fabricHooks
	// fabricRemoved are the callbacks of a fabric's removal
	// ([OperationalCredentials.OnFabricRemoved]), in registration order.
	fabricRemoved fabricHooks
	// heldIndexes are the indexes of the fabrics whose rows are gone and
	// whose removal is still being told (holdIndex).
	heldIndexes map[datatype.FabricIndex]bool
	// unsettledRemovals are the fabrics whose removal failed while the store could not
	// say whether the row is gone, with the row as it was. Their indexes are held: the
	// sessions of the fabric are still open. The next removal settles them.
	unsettledRemovals map[datatype.FabricIndex]store.FabricRecord
	// facadeOwedFabricEvent is the node facade's delivery of an owed
	// fabric event a run-time rollback landed (deliverOwedFabricEvent,
	// internal/facadeseam).
	facadeOwedFabricEvent func(ctx context.Context, hooks, ack func(context.Context))
	// facadeFabricStays is the node facade's answer to a removal that failed
	// after the fabric was told to be leaving (tellFabricStays,
	// internal/facadeseam).
	facadeFabricStays func(fabricIndex datatype.FabricIndex)
	// facadeRollbackOwed is the node facade's repetition of a rollback the store
	// refused (oweRollback, internal/facadeseam).
	facadeRollbackOwed func(retry func(ctx context.Context) (done bool))
	// adminEntryInstalled are the callbacks of the default Administer
	// entry AddNOC installed ([OperationalCredentials.OnAdminEntryInstalled]).
	adminEntryInstalled observe.Listeners[contract.ACLEntry]

	// pendingCSRSession is the session that issued the pending
	// CSRRequest ([invokeSessionBinding]): set in handleCSRRequest,
	// compared strictly in handleAddNOC — the matter.js
	// csrSessionId !== session.id guard of addNoc per Matter §11.18.6.8
	// (OperationalCredentialsServer.ts:241-246 at 2fc8945be). UpdateNOC
	// compares no session: its CSR is consumed by any session of the
	// fail-safe's fabric (matter.js updateNoc, :318-389, reads no
	// csrSessionId).
	pendingCSRSession any

	// pendingCSRForUpdate captures `IsForUpdateNOC` from the CSRRequest
	// that produced [pendingCSR]. handleUpdateNOC requires it to be
	// true, handleAddNOC requires it to be false — otherwise the CSR
	// was issued for the wrong follow-up command.
	// Mirrors matter.js FailsafeContext.forUpdateNoc, which
	// OperationalCredentialsServer.ts:248-253 and :331-336 at 2fc8945be
	// check, and chip's csrWasForUpdateNoc
	// (OperationalCredentialsCluster.cpp:478, :646 at 043d5633).
	pendingCSRForUpdate bool

	// pendingFabric is the fabric row this fail-safe's AddNOC or UpdateNOC
	// wrote and CommissioningComplete has not committed — the fail-safe
	// context's one durable subject; 0 when no NOC command succeeded in
	// it. Non-zero is chip's FailSafeContext::NocCommandHasBeenInvoked()
	// and matter.js's `failsafeContext.fabricIndex !== undefined` guard
	// (OperationalCredentialsServer.ts:addTrustedRootCertificate, addNoc,
	// updateNoc). The row itself carries its pending state
	// (store.FabricRecord.Pending): the commit, a fail-safe's end and a
	// start read and move the row, never this field alone. Cleared by
	// clearPendingState.
	pendingFabric datatype.FabricIndex

	// nocMu serialises AddNOC, UpdateNOC, CSRRequest's draw and record of
	// the fail-safe's key pair, AddTrustedRootCertificate from its
	// fail-safe check to its store of the root, RemoveFabric's store removal,
	// UpdateFabricLabel from its LabelConflict check to its write,
	// SetVIDVerificationStatement from its read of the fabric to its write,
	// the fail-safe's commit ([FailSafeControl.CommitCredentials]) and its
	// rollback ([FailSafeControl.RollBackCredentials]): a fail-safe that ends
	// while a NOC command is between its fail-safe check and its last write
	// waits for the command and then rolls its row back, and a removal never
	// lands between a command's writes. matter.js runs all of them on one
	// thread. It is taken before GeneralCommissioning's lock, never under it
	// — CommissioningComplete takes it first, through commitFailSafe — and
	// before mu. Hooks that report a removal or an update of the rollback and
	// of RemoveFabric run after it is released.
	nocMu sync.Mutex
	// keystore holds the operational keys ([OpcredsConfig.Keystore]);
	// storeKeys is it when it is the default one over the store, nil when
	// the host brought its own.
	keystore  contract.OperationalKeystore
	storeKeys *storeKeystore
	// rolledBack are the fabrics construction rolled back: the rows an
	// AddNOC installed that no CommissioningComplete committed before the
	// node went down ([OperationalCredentials.RolledBackFabrics]).
	rolledBack []store.FabricRecord
	// rolledBackUpdates are the fabrics whose UpdateNOC construction
	// rolled back, each row as the update left it
	// ([OperationalCredentials.RolledBackUpdates]).
	rolledBackUpdates []store.FabricRecord

	// changed are the listeners of [OperationalCredentials.OnMatterValueChanged].
	changed observe.ContextListeners[struct{}]

	// failSafe is the control of [GeneralCommissioning]'s fail-safe —
	// armed, for which fabric, and AddNOC's re-stamp — given at
	// construction ([OpcredsConfig].FailSafe), never nil, never replaced.
	failSafe *FailSafeControl

	// fabricUpdated are the callbacks of a successful UpdateNOC and of
	// its rollback ([OperationalCredentials.OnFabricUpdated]). The daemon
	// registers one to close all CASE sessions for the updated fabric
	// except the invoking one, so the commissioner must re-CASE with the
	// new NOC. Mirrors matter.js Fabric.replaced
	// (packages/protocol/src/fabric/Fabric.ts:441-448 at 2fc8945be) and
	// chip's AbortAllOtherCommunicationOnFabric in HandleUpdateNOC
	// (OperationalCredentialsCluster.cpp:689 at 043d5633). May be empty —
	// the cluster works without session teardown; callers that need strict
	// re-CASE enforcement must register one.
	fabricUpdated fabricHooks

	// onFabricChanged fires after UpdateFabricLabel or
	// SetVIDVerificationStatement changed a fabric the node keeps under
	// the same operational identity. Mirrors matter.js Fabric.setLabel and
	// updateVendorVerificationData persisting the fabric, at 2fc8945be
	// (packages/protocol/src/fabric/Fabric.ts:193-204, :210-246), whose
	// persist callback emits FabricManager's replaced event
	// (FabricManager.ts:265-275), which OperationalCredentialsServer
	// hands to CommissioningServer as an "updated" fabric change
	// (OperationalCredentialsServer.ts:580-583, :597;
	// CommissioningServer.ts:118-142).
	fabricChanged fabricHooks

	// onFabricWithdraw, when non-nil, receives the operational identity
	// (compressedID, nodeID) of an mDNS instance that must be withdrawn:
	// the removed fabric on RemoveFabric, or the OLD NodeID on an
	// UpdateNOC that changed the NodeID. The advertiser only re-announces
	// the records it still holds, so the stale <compressedID>-<nodeID>
	// instance would keep answering until its TTL. Mirrors matter.js
	// packages/protocol/src/protocol/DeviceAdvertiser.ts:116-118 at
	// 2fc8945be (fabrics.events.deleting → Advertisement.cancelAll of the
	// fabric's operational advertisements); matter.js republishes nothing
	// else on a removal. May be nil.
	onFabricWithdraw func(ctx context.Context, compressedID [8]byte, nodeID datatype.NodeID)

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped after every successful fabric mutation (AddNOC,
	// UpdateNOC, UpdateFabricLabel, RemoveFabric) so DataVersionFilter
	// evaluation correctly detects the cluster changed.
	// Satisfies [contract.ClusterDataVersion].
	dataVersion contract.DataVersionTracker

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// OnFabricRemoved registers fn to run after a fabric's removal, and
// returns the function that removes it. It fires after a successful
// RemoveFabric — the wire command, a host's revoke, a factory reset — has
// dropped the fabric from persistent storage, and after an expired
// fail-safe reverted a fabric AddNOC installed (Core §11.10.7.2 step 7: as
// a RemoveFabric would leave the node). The daemon uses it to evict every
// operational session, every active subscription and every resumption record
// bound to the gone fabric — without the eviction stale state survives the
// fabric's death and a later pairing collides on session-id 1 with `aesccm:
// authentication failed`.
//
// The callbacks run inline on the removing goroutine, without the
// server's locks, in registration order; a callback that panics is logged
// and the next one still runs (ADR 0025 principles 8 and 10). A second
// registration adds to the first, never replaces it: the node facade
// registers its own at construction, before a host can reach the server
// ([node.Node.Root]), so the facade's eviction of the fabric's sessions,
// subscriptions and state runs first, and a host can neither remove it
// nor, by panicking, stop it. A nil fn registers nothing; stop is
// idempotent.
func (o *OperationalCredentials) OnFabricRemoved(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	return o.fabricRemoved.add(fn)
}

// OnFabricLeaving registers fn to run inside RemoveFabric before the
// fabric's rows go, while the store still holds the fabric and its ACL
// entries, and returns the function that removes it. The node facade emits
// the Leave event and flushes the fabric's subscriptions here, so the event
// reaches the subscribers the fabric still admits. matter.js Fabric.leave:
// the leaving event, the flush of every session's subscriptions, then the
// delete (packages/protocol/src/fabric/Fabric.ts:456-466 at 2fc8945be;
// BasicInformationServer.ts:175, :186-188 emits Leave on it). A fail-safe's
// revert of an AddNOC deletes without leaving (FailsafeContext.ts:276-279,
// :313-315 at 2fc8945be) and does not run it.
//
// Delivery, panic policy and order are [OperationalCredentials.OnFabricRemoved]'s:
// inline, in registration order, the node facade's callback first; a
// second registration adds to the first, never replaces it. A nil fn
// registers nothing; stop is idempotent.
func (o *OperationalCredentials) OnFabricLeaving(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	return o.fabricLeaving.add(fn)
}

// OnAdminEntryInstalled registers fn to run with the default Administer
// entry AddNOC installed for CaseAdminSubject, and returns the function
// that removes it — where the AccessControl cluster reports the change
// ([AccessControl.NotifyAdminEntryInstalled]). The bridge registers one
// when both servers are attached to the root ([contract.AdminEntrySource])
// and keeps it; a host's registration adds to it. The callbacks run
// inline in AddNOC, after the entry is stored and before the fail-safe is
// re-stamped, in registration order; a callback that panics is logged and
// the next one still runs. A nil fn registers nothing; stop is idempotent.
func (o *OperationalCredentials) OnAdminEntryInstalled(fn func(entry contract.ACLEntry)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return o.adminEntryInstalled.Add(fn)
}

// invokeSessionCtxKey is the context key for the operational session ID
// carried into cluster command handlers. The bridge's receive loop
// stamps WithInvokeSessionID(ctx, requestHdr.SessionID) on the invoke
// context before calling the IM dispatcher, so handleCSRRequest and
// handleAddNOC can enforce the csrSessionId !== session.id binding per
// Matter §11.18.6.8 and matter.js OperationalCredentialsServer.ts:241-246
// at 2fc8945be.
type invokeSessionCtxKey struct{}

// ModuleRequestKey marks invokeSessionCtxKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (invokeSessionCtxKey) ModuleRequestKey() {}

// WithInvokeSessionID returns a derived context carrying the operational
// session ID of the current invoke request. The bridge stamps this before
// dispatching commands to the IM layer; cluster handlers read it via
// [InvokeSessionIDFromContext].
func WithInvokeSessionID(ctx context.Context, sessionID datatype.SessionID) context.Context {
	return context.WithValue(ctx, invokeSessionCtxKey{}, sessionID)
}

// InvokeSessionIDFromContext extracts the session ID stamped by
// [WithInvokeSessionID]. Returns 0 when no session ID is present
// (safe default: PASE / test paths without session wiring).
func InvokeSessionIDFromContext(ctx context.Context) datatype.SessionID {
	v, _ := ctx.Value(invokeSessionCtxKey{}).(datatype.SessionID)
	return v
}

// invokeSessionKeyCtxKey is the context key of [WithInvokeSession].
type invokeSessionKeyCtxKey struct{}

// ModuleRequestKey marks invokeSessionKeyCtxKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (invokeSessionKeyCtxKey) ModuleRequestKey() {}

// WithInvokeSession returns a derived context carrying an opaque identity of
// the session the invoke arrived on: a comparable value unique to that
// session among every session of the node, whichever stack holds it — the
// bridge stamps its session, a node's client stack its *exchange.Session.
// It sits beside [WithInvokeSessionID], whose session id is unique among the
// sessions of a node too, but is given to another session once this one
// ended. The key is a pointer — always comparable, and stable
// for the session's life when the stack keeps one object per session; nil
// or any other kind of key stamps nothing, and the request is bound by its
// id alone.
//
// The CSR of a fail-safe is bound to it (OperationalCredentials): matter.js
// binds the CSR to the requesting session whoever opened it
// (OperationalCredentialsServer.ts:144-147 → FailsafeContext.ts:180-189,
// compared at OperationalCredentialsServer.ts:241-246), its ids drawn from
// one SessionManager for every session (SessionManager.ts:635-660).
//
// A key that is neither nil nor a pointer is a stack's wiring mistake: it
// stamps nothing as before, and is logged, since a request bound by no id
// either matches only a CSR that named none.
func WithInvokeSession(ctx context.Context, key any) context.Context {
	if key == nil {
		return ctx
	}
	if reflect.TypeOf(key).Kind() != reflect.Pointer {
		slog.Default().WarnContext(ctx, "matter.invoke_session.key_dropped", //nolint:forbidigo // a context helper without a component logger
			slog.String("type", reflect.TypeOf(key).String()), slog.String("reason", "the session identity must be a pointer"))
		return ctx
	}
	if reflect.ValueOf(key).IsNil() {
		return ctx
	}
	return context.WithValue(ctx, invokeSessionKeyCtxKey{}, key)
}

// InvokeSessionFromContext returns the identity [WithInvokeSession]
// stamped, nil when none.
func InvokeSessionFromContext(ctx context.Context) any {
	return ctx.Value(invokeSessionKeyCtxKey{})
}

// invokeSessionBinding is what a CSR binds to and AddNOC compares with
// (UpdateNOC checks the fabric only): the session's identity when stamped ([WithInvokeSession]), else its
// bridge id when one is stamped ([WithInvokeSessionID]), else nil.
func invokeSessionBinding(ctx context.Context) any {
	if key := InvokeSessionFromContext(ctx); key != nil {
		return key
	}
	if id := InvokeSessionIDFromContext(ctx); id != 0 {
		return id
	}
	return nil
}

// StoreFacade is the subset of [store.Store] this cluster consumes.
// Defined as an interface so tests substitute an in-memory fake.
type StoreFacade interface {
	ListFabrics(ctx context.Context) ([]store.FabricRecord, error)
	GetFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (store.FabricRecord, error)
	AddFabric(ctx context.Context, rec store.FabricRecord, held ...datatype.FabricIndex) (datatype.FabricIndex, error)
	UpdateFabricLabel(ctx context.Context, fabricIndex datatype.FabricIndex, label string) error
	// UpdateFabricNodeID sets the fabric row's node id alone:
	// restoreUpdateNOC uses it to put back the node id an UpdateNOC
	// replaced. UpdateNOC itself writes the node id with
	// UpdateFabricCredentials.
	UpdateFabricNodeID(ctx context.Context, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) error
	RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	UpsertIdentity(ctx context.Context, rec store.IdentityRecord) error
	GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (store.IdentityRecord, error)
	// ReplaceACL is the AddNOC default-entry insertion path; required
	// by Matter §11.18.6.8 so the freshly-paired controller can
	// read AccessControl.acl without ACCESS_DENIED.
	ReplaceACL(ctx context.Context, fabricIndex datatype.FabricIndex, entries []store.ACLEntry) error
	// UpsertGroupKeySet installs an epoch key slot for the given fabric.
	// AddNOC calls this to populate KeySetID=0 (the IPK slot) per
	// Matter §11.18.6.8 and chip
	// OperationalCredentialsCluster.cpp:517-529 at 043d5633.
	UpsertGroupKeySet(ctx context.Context, rec store.GroupKeySet) error
	// UpdateFabricVendorVerification is SetVIDVerificationStatement's one
	// write of the vendor id and the VID verification data; the data is
	// part of the fabric row ([store.FabricRecord].VIDVerificationStatement,
	// .VVSC), so it leaves with the row and a pending UpdateNOC's rollback
	// drops what its window wrote. It also restores, in the same one
	// write, what an UpdateNOC of a release before v8 replaced
	// (operational_credentials_pending.go).
	UpdateFabricVendorVerification(ctx context.Context, fabricIndex datatype.FabricIndex, u store.FabricVendorUpdate) error
	// UpdateFabricCredentials, CommitFabric and RollbackFabric move a
	// fabric row's commit state ([store.Fabrics]): UpdateNOC's one write,
	// CommissioningComplete's commit and the rollback of a fail-safe's
	// end or of a start. AddFabric inserts an AddNOC's row as
	// [store.FabricPendingAdd].
	UpdateFabricCredentials(ctx context.Context, fabricIndex datatype.FabricIndex, c store.FabricCredentials) error
	CommitFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error
	RollbackFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (store.FabricPending, error)
	// OwedFabricEvents and AckOwedFabricEvent acknowledge the hook a
	// RollbackFabric owes once it ran ([store.OwedFabricEvent]): a rollback
	// at run time reports its consequences itself and acknowledges them
	// after; one at construction is the node's to report at its start.
	OwedFabricEvents(ctx context.Context) ([]store.OwedFabricEvent, error)
	AckOwedFabricEvent(ctx context.Context, id uint64) error
	// GetSetting and SetSettings serve a start after an upgrade only: a
	// release before the row carried its commit state kept it under two
	// settings keys, which a start rolls back and clears once
	// (operational_credentials_pending.go).
	GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)
	SetSettings(ctx context.Context, values map[store.SettingKey]string) error
}

// The cluster's elements, from the generated definition.
const (
	opcredsClusterID = opcredsdef.ClusterID

	opcredsAttrNOCs                    = opcredsdef.AttrNocs
	opcredsAttrFabrics                 = opcredsdef.AttrFabrics
	opcredsAttrSupportedFabrics        = opcredsdef.AttrSupportedFabrics
	opcredsAttrCommissionedFabrics     = opcredsdef.AttrCommissionedFabrics
	opcredsAttrTrustedRootCertificates = opcredsdef.AttrTrustedRootCertificates
	opcredsAttrCurrentFabricIndex      = opcredsdef.AttrCurrentFabricIndex

	opcredsCmdAttestationRequest          = opcredsdef.CmdAttestationRequest
	opcredsCmdCertificateChainRequest     = opcredsdef.CmdCertificateChainRequest
	opcredsCmdCSRRequest                  = opcredsdef.CmdCsrRequest
	opcredsCmdAddNOC                      = opcredsdef.CmdAddNoc
	opcredsCmdUpdateNOC                   = opcredsdef.CmdUpdateNoc
	opcredsCmdUpdateFabricLabel           = opcredsdef.CmdUpdateFabricLabel
	opcredsCmdRemoveFabric                = opcredsdef.CmdRemoveFabric
	opcredsCmdAddTrustedRootCertificate   = opcredsdef.CmdAddTrustedRootCertificate
	opcredsCmdSetVidVerificationStatement = opcredsdef.CmdSetVidVerificationStatement
	opcredsCmdSignVidVerificationRequest  = opcredsdef.CmdSignVidVerificationRequest
)

// opcredsInst is the definition bound to what the server serves: every
// element of it is mandatory.
var opcredsInst = derived(opcredsdef.Definition, specserver.Selection{})

// Errors.

// errOpcredsInvalidArg answers a malformed OperationalCredentials command
// argument — a wrong-length nonce, an unknown CertificateChainType, an
// undecodable root certificate, or a mis-typed TLV payload — with IM
// Status::InvalidCommand (0x85), NOT a generic Failure. Mirrors matter.js
// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:99-101
// (bad attestation-nonce length), :122-124 (bad CSR-nonce length),
// :160-164 (unknown certificate type) and :457-470 (undecodable root
// cert, :467) — each raises StatusResponseError(..., Status.InvalidCommand).
//
// A security-path server refuses a request whose payload is of the wrong
// Go type, a class only a host calling MatterWrite or MatterInvoke
// directly reaches (the dispatcher hands the generated type), with one
// status for the class on every such server, INVALID_COMMAND, as
// errOpcredsInvalidArg answers it.
var errOpcredsInvalidArg error = spec.Errorf(contract.StatusInvalidCommand, "core: OperationalCredentials invalid argument")

// OpcredsConfig drives [NewOperationalCredentials].
type OpcredsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Store is the fabric and credential store; required.
	Store StoreFacade
	// InitialFabricLabel is the Label a fabric gets when AddNOC installs
	// it. Empty by default, as matter.js's FabricBuilder starts a fabric
	// (packages/protocol/src/fabric/Fabric.ts `#label = ""`) and as
	// TC-OPCREDS-3.7 checks right after commissioning; the administrator
	// names its fabric with UpdateFabricLabel. A host that wants a
	// non-empty label from the first read sets one here (at most 32
	// bytes, the Label constraint).
	InitialFabricLabel string
	// SupportedFabrics is the maximum number of fabrics the bridge
	// admits, within the attribute's constraint, 5 to 254 (Core §11.18.5);
	// another value is refused. Unset it is 254, matter.js's default.
	SupportedFabrics uint8
	// DACSigner signs with the bridge's Device Attestation Certificate
	// key: the AttestationResponse and the CSRResponse signatures. Its
	// Public must be a P-256 ECDSA key ([attestation.CheckSigner],
	// checked by [NewOperationalCredentials]); an *ecdsa.PrivateKey is
	// one, a signer over a key file, an HSM or a secure element another.
	// The server calls only Public and Sign.
	DACSigner crypto.Signer
	// DAC is the Device Attestation Certificate (X.509 DER bytes per
	// Matter §6.2; opaque to this cluster — passed through to
	// CertificateChainResponse).
	DAC []byte
	// PAI is the Product Attestation Intermediate cert (X.509 DER).
	PAI []byte
	// CertificationDeclaration is the Matter Certification Declaration
	// (CMS-signed CD per Matter §6.3).
	CertificationDeclaration []byte
	// AttestationProvider, when set, supplies the attestation material on
	// its first use — the first AttestationRequest, CertificateChainRequest
	// or CSRRequest — in place of DACSigner, DAC, PAI and
	// CertificationDeclaration, which it excludes. A failed call — or one
	// that returns no DAC key, DAC, PAI or Certification Declaration —
	// answers that request with an error and is retried on the next. Mirrors
	// matter.js packages/node/src/behaviors/operational-credentials/
	// OperationalCredentialsServer.ts:561-573 (getCertification builds the
	// DeviceCertification on first use) and packages/protocol/src/
	// certificate/DeviceCertification.ts:42-50 (a Definition may be an
	// async provider).
	AttestationProvider func(ctx context.Context) (OpcredsAttestation, error)
	// OnFabricInstalled fires after a successful AddNOC has persisted
	// a new fabric. The daemon uses this to re-publish the operational
	// mDNS record with the just-installed CompressedFabricID + NodeID
	// so commissioners' `FindOperationalForStayActive` step resolves.
	// May be nil — the cluster works regardless.
	//
	// It runs under the server's NOC lock, which orders a fabric's
	// installation before a rollback's removal of it: it must not call
	// [OperationalCredentials.RemoveFabric],
	// [FailSafeControl.PrepareCredentials],
	// [FailSafeControl.CommitCredentials] or
	// [FailSafeControl.RollBackCredentials], which take that lock and
	// would wait for it forever.
	OnFabricInstalled func(ctx context.Context, fabricIndex datatype.FabricIndex, fabricID datatype.FabricID, nodeID datatype.NodeID, rootPublicKey []byte)
	// FailSafe is the control of the node's fail-safe ([FailSafeControl]),
	// which the role of the GeneralCommissioning server receives
	// ([FailSafeContext].BindFailSafe). Required: [NewOperationalCredentials]
	// fails without it.
	//
	// CSRRequest, AddNOC and AddTrustedRootCertificate answer
	// FailsafeRequired unless the fail-safe is armed for the accessing
	// fabric (Matter §11.18.6.5/.8/.13; chip
	// OperationalCredentialsCluster.cpp:341, :472, :760 at 043d5633
	// `IsFailSafeArmed(commandObj->GetAccessingFabricIndex())`); UpdateNOC
	// answers FailsafeRequired when none is armed and ConstraintError for
	// another fabric's window (matter.js OperationalCredentialsServer.ts:356-361).
	//
	// A successful AddNOC re-stamps the fail-safe with the fabric it
	// installed ([FailSafeControl.SetCurrentFabric]). The
	// fail-safe shall then belong to that fabric (Core §11.18.6.8). Both
	// references do it inside the cluster — chip
	// OperationalCredentialsCluster.cpp:558 SetAddNocCommandInvoked at
	// 043d5633 and matter.js packages/protocol/src/common/
	// FailsafeContext.ts:255-264 at 2fc8945be — and both can therefore keep
	// CommissioningComplete's ownership check as plain equality.
	FailSafe *FailSafeControl
	// OnFabricWithdraw, when non-nil, receives the (compressedID,
	// nodeID) of an operational mDNS instance that must be withdrawn —
	// see the field doc on [OperationalCredentials]. May be nil.
	//
	// From UpdateNOC it runs under the server's NOC lock, as
	// OnFabricInstalled does: it must not call
	// [OperationalCredentials.RemoveFabric],
	// [FailSafeControl.PrepareCredentials],
	// [FailSafeControl.CommitCredentials] or
	// [FailSafeControl.RollBackCredentials]. Its run for a rolled-back
	// UpdateNOC comes after the lock is released.
	OnFabricWithdraw func(ctx context.Context, compressedID [8]byte, nodeID datatype.NodeID)
	// Keystore holds the node's operational keys
	// ([contract.OperationalKeystore]): CSRRequest draws the fail-safe's
	// key there (New), AddNOC and UpdateNOC activate it, CommissioningComplete
	// commits it, the fail-safe's end reverts it and a fabric's removal
	// removes it; CASE and SignVIDVerificationRequest sign through its
	// Signer ([OperationalCredentials.Keystore]). nil is the default: the
	// keys live in the store's identity rows, sealed when the store seals,
	// as without the port. A host keystore's fabrics have an empty
	// [store.IdentityRecord].PrivateKey.
	Keystore contract.OperationalKeystore
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// Context is the context of the store and keystore I/O
	// NewOperationalCredentials runs itself — the rollback of the
	// commissioning a restart interrupted and the default keystore's load —
	// so a host's store sees the values its own context carries (a node
	// passes the context it is built under). The constructor does not keep
	// it. Nil is context.Background() (#814).
	Context context.Context //nolint:containedctx // the constructor's I/O context, not kept past it
}

// NewOperationalCredentials constructs the cluster.
func NewOperationalCredentials(cfg OpcredsConfig) (*OperationalCredentials, error) {
	if err := versiondef.Check(cfg.Version, "core.OpcredsConfig"); err != nil {
		return nil, err
	}
	inst, err := opcredsInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	s := cfg.Store
	if s == nil {
		return nil, errors.New("core: OperationalCredentials store is required")
	}
	if cfg.FailSafe == nil || cfg.FailSafe.g == nil {
		return nil, errNoFailSafeControl
	}
	if len(cfg.InitialFabricLabel) > 32 {
		return nil, fmt.Errorf("core: OperationalCredentials InitialFabricLabel %q exceeds 32 bytes", cfg.InitialFabricLabel)
	}
	if b := opcredsdef.Definition(cfg.Version).Attribute(opcredsAttrSupportedFabrics).Constraint; cfg.SupportedFabrics != 0 && (int64(cfg.SupportedFabrics) < b.Min.Int || int64(cfg.SupportedFabrics) > b.Max.Int) {
		return nil, fmt.Errorf("core: OperationalCredentials SupportedFabrics %d is not within %s", cfg.SupportedFabrics, b.Text)
	}
	if cfg.SupportedFabrics == 0 {
		// Mirrors matter.js packages/node/src/behaviors/
		// operational-credentials/OperationalCredentialsServer.ts:88-89 —
		// when no SupportedFabrics is configured, advertise the spec
		// maximum (254): one
		// ecosystem can take more than one fabric (Apple and Samsung
		// SmartThings each add a management fabric, matter.js
		// packages/node/src/behavior/system/icd/IcdMultiAdminError.ts:33-36 at
		// 2fc8945be), and a low cap answers a later one with `TableFull`.
		cfg.SupportedFabrics = 254
	}
	if cfg.DACSigner != nil {
		if err := attestation.CheckSigner(cfg.DACSigner); err != nil {
			return nil, fmt.Errorf("core: OperationalCredentials DACSigner: %w", err)
		}
	}
	o := &OperationalCredentials{
		profile:             cfg.Version,
		inst:                inst,
		description:         describeWithGlobals(inst, opcredsAttrFabrics, opcredsAttrCommissionedFabrics, opcredsAttrCurrentFabricIndex),
		debugTextMax:        maxLength(inst.Definition().Command(opcredsdef.CmdNocResponse, spec.Response).Fields, "DebugText"),
		log:                 cmp.Or(cfg.Logger, slog.Default()),
		store:               s,
		supportedFabrics:    cfg.SupportedFabrics,
		initialFabricLabel:  cfg.InitialFabricLabel,
		devAttestKey:        cfg.DACSigner,
		dacBytes:            append([]byte(nil), cfg.DAC...),
		paiBytes:            append([]byte(nil), cfg.PAI...),
		cdBytes:             append([]byte(nil), cfg.CertificationDeclaration...),
		attestationProvider: cfg.AttestationProvider,
		onFabricInstalled:   cfg.OnFabricInstalled,
		onFabricWithdraw:    cfg.OnFabricWithdraw,
		failSafe:            cfg.FailSafe,
		keystore:            cfg.Keystore,
	}
	if o.keystore == nil {
		o.storeKeys = newStoreKeystore()
		o.keystore = o.storeKeys
	}
	// A restart inside a fail-safe window left what AddNOC or UpdateNOC
	// wrote uncommitted; it goes before anything reads the stored fabrics.
	// Fails closed: a fabric that never passed CommissioningComplete is not
	// served.
	ctx := cfg.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if err := o.recoverLegacyPendingNOC(ctx); err != nil {
		return nil, fmt.Errorf("core: OperationalCredentials: roll back the commissioning a restart interrupted: %w", err)
	}
	if err := o.rollbackPendingAtStart(ctx); err != nil {
		return nil, fmt.Errorf("core: OperationalCredentials: roll back the commissioning a restart interrupted: %w", err)
	}
	// No key is pending in a fresh run: whatever a keystore kept of the
	// interrupted fail-safe goes, so its fabric's committed key signs —
	// the start's rollback restored the row that names it.
	o.keystore.RevertPending(ctx)
	if o.storeKeys != nil {
		// Every row is committed now: the default keystore reads its keys.
		// A fabric whose key does not load has none and signs nothing; the
		// node's CASE identity load reports it as well.
		if err := o.storeKeys.load(ctx, s); err != nil {
			o.logger().WarnContext(ctx, "matter.opcreds.keystore.load_failed", slog.Any("err", err))
		}
	}
	// The control starts, commits and rolls back this server's pending
	// state: the role reaches it there, a host through the node's root
	// does not.
	if err := cfg.FailSafe.bindCredentials(o); err != nil {
		return nil, err
	}
	return o, nil
}

// rollbackPendingAtStart rolls back every fabric row a previous run left
// pending: the node went down inside a fail-safe window, after an AddNOC
// or UpdateNOC and before CommissioningComplete. Neither reference stores
// an added fabric with its AddNOC: chip keeps it pending until
// CommissioningComplete (OperationalCredentialsCluster.cpp:507
// AddNewPendingFabricWithOperationalKeystore at 043d5633); matter.js adds
// it to its fabric table without a write (FailsafeContext.ts:260,
// FabricManager.ts:231-247) and writes the table in completeCommission
// (FailsafeContext.ts:145-147 at 2fc8945be) — and wherever else it writes
// the table inside the window, which holds every fabric it has
// (FabricManager.ts:216-229); what a matter.js restart does with such a
// fabric was not traced. A rolled-back add is kept for [OperationalCredentials.RolledBackFabrics].
func (o *OperationalCredentials) rollbackPendingAtStart(ctx context.Context) error {
	fabrics, err := o.store.ListFabrics(ctx)
	if err != nil {
		return fmt.Errorf("core: OperationalCredentials: list fabrics: %w", err)
	}
	for i := range fabrics {
		f := &fabrics[i]
		if f.Pending == store.FabricCommitted {
			continue
		}
		was, err := o.store.RollbackFabric(ctx, f.FabricIndex)
		if err != nil && !errors.Is(err, store.ErrFabricNotFound) {
			return fmt.Errorf("core: OperationalCredentials: roll back fabric %d: %w", f.FabricIndex, err)
		}
		switch was {
		case store.FabricPendingAdd:
			o.rolledBack = append(o.rolledBack, *f)
			o.removeKey(ctx, f.FabricIndex)
			o.logger().WarnContext(ctx, "matter.opcreds.pending_fabric.add_rolled_back", slog.Int("fabric_index", int(f.FabricIndex)))
		case store.FabricPendingUpdate:
			o.rolledBackUpdates = append(o.rolledBackUpdates, *f)
			o.logger().WarnContext(ctx, "matter.opcreds.pending_fabric.update_rolled_back", slog.Int("fabric_index", int(f.FabricIndex)))
		case store.FabricCommitted:
			// Gone or committed meanwhile: nothing was rolled back.
		}
	}
	return nil
}

// RolledBackFabrics returns the fabrics construction removed because the
// AddNOC that installed them was never committed: the node went down
// inside the fail-safe window. Each record is the row as it stood before
// its removal. The fabric was announced in the run that added it, so its
// removal consequences are owed — the node runs its fabric-removed fan-out
// and the host's hook for each before it serves (connectedhomeip does the
// same: FabricTable::Init remembers the deleted index,
// src/credentials/FabricTable.cpp:1129-1140, and Server::Init schedules
// the fail-safe cleanup for it once everything is initialised,
// src/app/server/Server.cpp:672-695 at 043d5633). The slice is the
// caller's.
func (o *OperationalCredentials) RolledBackFabrics() []store.FabricRecord {
	return slices.Clone(o.rolledBack)
}

// RolledBackUpdates returns the fabrics whose UpdateNOC construction
// rolled back because no CommissioningComplete committed it before the node
// went down; the fabric holds its earlier NOC, key and node id again. Each
// record is the row as the update left it. The update was announced in the
// run that made it, and what that run stored under its identity — the
// resumption records of sessions established with the new NOC — is owed
// the consequences the run-time rollback of an update runs
// (reportUpdateRolledBack → the OnFabricUpdated hook), so the node runs its
// fabric-updated fan-out and the host's hook for each before it serves. The
// slice is the caller's.
func (o *OperationalCredentials) RolledBackUpdates() []store.FabricRecord {
	return slices.Clone(o.rolledBackUpdates)
}

// failSafeRequired reports whether a command of the accessing fabric in
// ctx must answer FailsafeRequired: the fail-safe is not armed for that
// fabric. A window another fabric armed counts as not armed. Mirrors chip
// OperationalCredentialsCluster.cpp:341 (CSRRequest), :472 (AddNOC),
// :760 (AddTrustedRootCertificate) at 043d5633 —
// `IsFailSafeArmed(commandObj->GetAccessingFabricIndex())`, FailSafeContext.h:79-82.
// matter.js checks the armed state only (OperationalCredentialsServer.ts:603-605
// at 2fc8945be, the DeviceCommissioner's one failsafeContext;
// Ahead-of-matter.js row in notes/parity/by_design.md). There is no unguarded case: chip's guard
// is unconditional, and the control is required at construction.
func (o *OperationalCredentials) failSafeRequired(ctx context.Context) bool {
	return !FailSafeArmedFor(o.failSafe.FailSafeFabric, contract.SubjectOf(ctx))
}

// OnFabricUpdated registers fn to run after a successful UpdateNOC has
// persisted the new operational certificate, and after the rollback of
// one, and returns the function that removes it. The daemon registers one
// to abort all CASE sessions for the updated fabric (except the invoking
// one) so the commissioner must re-establish CASE with the new NOC.
// Mirrors matter.js Fabric.replaced
// (packages/protocol/src/fabric/Fabric.ts:441-448 at 2fc8945be) and chip's
// AbortAllOtherCommunicationOnFabric in HandleUpdateNOC
// (OperationalCredentialsCluster.cpp:689 at 043d5633).
//
// From UpdateNOC the callbacks run under the server's NOC lock, as
// OnFabricInstalled does: they must not call
// [OperationalCredentials.RemoveFabric],
// [FailSafeControl.PrepareCredentials],
// [FailSafeControl.CommitCredentials] or
// [FailSafeControl.RollBackCredentials]. Their run for a rolled-back
// UpdateNOC comes after the lock is released.
//
// Delivery, panic policy and order are [OperationalCredentials.OnFabricRemoved]'s:
// inline, in registration order, the node facade's callback first. A nil
// fn registers nothing; stop is idempotent.
func (o *OperationalCredentials) OnFabricUpdated(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	return o.fabricUpdated.add(fn)
}

// OnFabricChanged registers fn to run after UpdateFabricLabel or
// SetVIDVerificationStatement changed a fabric the node keeps under the
// same operational identity, and returns the function that removes it.
// The matter.js counterpart is cited on the field it registers on
// (OperationalCredentials.fabricChanged).
//
// Delivery, panic policy and order are [OperationalCredentials.OnFabricRemoved]'s.
// A nil fn registers nothing; stop is idempotent.
func (o *OperationalCredentials) OnFabricChanged(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	return o.fabricChanged.add(fn)
}

// notifyFabricChanged runs the fabric-changed callbacks.
func (o *OperationalCredentials) notifyFabricChanged(ctx context.Context, fabricIndex datatype.FabricIndex) {
	o.fabricChanged.emit(ctx, o.logger(), "fabric_changed", fabricIndex)
}

// clearPendingState zeroes all pending-commissioning fields. Called on
// FailSafe expiry, RemoveFabric for the current fabric, and
// CommissioningComplete. Caller must hold o.mu or call without contention.
// The keystore's pending key goes with it: the caller reverts it once o.mu
// is released ([OperationalCredentials.revertPendingKey]).
//
// matter.js re-derives the fabric lists when the fail-safe closes
// (OperationalCredentialsServer.ts:590-592, #handleFailsafeClosed); chip's
// FailSafeContext::ResetState clears its flags (FailSafeContext.h:172-178
// at 043d5633).
func (o *OperationalCredentials) clearPendingState() {
	o.pendingCSR = nil
	o.pendingCSRKey = nil
	o.pendingCSRFabric = datatype.NoFabric
	o.pendingTrustRoot = nil
	o.pendingTrustRootDER = nil
	o.pendingCSRNonce = nil
	o.pendingCSRSession = nil
	o.pendingCSRForUpdate = false
	o.pendingFabric = 0
}

// Keystore returns the node's operational keystore
// ([OpcredsConfig.Keystore], or the default one over the store): the CASE
// identity of a fabric signs through its Signer.
func (o *OperationalCredentials) Keystore() contract.OperationalKeystore {
	return o.keystore
}

// revertPendingKey discards the keystore's pending key with the fail-safe
// context it belongs to: the next CSRRequest — of a fresh fail-safe, after
// a disarm (ArmFailSafe with ExpiryLengthSeconds 0, which runs
// onFailSafeExpiry) or an expiry — draws a new pair, and a key an AddNOC
// or UpdateNOC activated signs no more; the fabric's committed key signs
// again. connectedhomeip reverts it at the fail-safe's end
// (FabricTable.cpp:2092 at 043d5633, RevertPendingKeypair); matter.js
// ends the context's key pair with the context, a new context building a
// new one (FailsafeContext.ts:61 at 2fc8945be). Called without o.mu. A keystore that
// panics is logged: what the key's end belongs to goes on.
func (o *OperationalCredentials) revertPendingKey(ctx context.Context) {
	observe.Contain(o.logger(), "matter.opcreds.panic", "revert_pending_key", func() {
		o.keystore.RevertPending(context.WithoutCancel(ctx))
	})
}

// removeKey removes a fabric's keys from the keystore with its row — the
// fabric's removal and the rollback of an AddNOC; connectedhomeip removes
// them when it deletes a fabric (FabricTable.cpp:988 at 043d5633). A
// fabric the keystore holds no key for is no error.
func (o *OperationalCredentials) removeKey(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if err := observe.Caught(func() error { return o.keystore.Remove(context.WithoutCancel(ctx), fabricIndex) }); err != nil && !errors.Is(err, contract.ErrKeystoreFabric) {
		observe.LogPanic(o.logger(), "matter.opcreds.panic", "remove_key", err)
		o.logger().ErrorContext(ctx, "matter.opcreds.keystore.remove_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// commitKey follows CommissioningComplete's commit of one row into the
// keystore, right after the store committed it, so no later failure of the
// commit leaves a committed row whose key is still pending: the key the
// fail-safe's AddNOC or UpdateNOC activated for pendingFabric is committed
// (connectedhomeip commits it in the fabric's commit, FabricTable.cpp:1996
// at 043d5633). A keystore that refuses the commit reports false: the
// caller deletes that fabric (commitLocked), as a fabric without its key
// is the worse state. A row the commit named that no NOC command of this
// fail-safe wrote (an earlier end left it pending) has no key pending
// here: the default keystore reads that row's key again, now that it is
// committed. A keystore that panics is one that refuses.
func (o *OperationalCredentials) commitKey(ctx context.Context, pendingFabric, fabricIndex datatype.FabricIndex) (ok bool) {
	ctx = context.WithoutCancel(ctx)
	pending := false
	err := observe.Caught(func() error {
		if pending = fabricIndex == pendingFabric && o.keystore.HasPending(ctx); !pending {
			return nil
		}
		return o.keystore.Commit(ctx, fabricIndex)
	})
	if pending || err != nil {
		if err != nil {
			observe.LogPanic(o.logger(), "matter.opcreds.panic", "commit_key", err)
			o.logger().ErrorContext(ctx, "matter.opcreds.keystore.commit_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
			return false
		}
		return true
	}
	if o.storeKeys != nil {
		if err := o.storeKeys.reload(ctx, o.store, fabricIndex); err != nil {
			o.logger().ErrorContext(ctx, "matter.opcreds.keystore.reload_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
		}
	}
	return true
}

// prepareFreshFailSafe resets the fail-safe-scoped state of this server
// for a fresh fail-safe ([FailSafeControl.PrepareCredentials], the role's
// [FailSafeContext].FailSafeStarting): Matter §11.10.7.2 has a fresh
// fail-safe context for every commissioning attempt, and matter.js builds
// one when it arms afresh (GeneralCommissioningServer.ts:101-113 at
// 2fc8945be), so Apple's multi-admin "SystemCommissioner"
// flow (a second CSRRequest + AddTrustedRootCertificate + AddNOC on the
// same CASE session after the iPhone fabric is installed) does not trip
// on the pendingFabric / pendingTrustRoot of the previous arm. It takes
// the cluster lock itself.
//
// A row still pending when a fresh fail-safe starts is no NOC command's
// of the new one: an earlier end could not roll it back. It is rolled back
// here, before the new window's commands read the table — so its TableFull
// guard, its conflict check and an UpdateNOC's prior values see the table
// as it is once that landed — and reported as the fail-safe's end reports it. One that
// does not land stays pending for the next end, CommissioningComplete's commit or the
// next start. It runs before the arm is recorded and returns the fabrics a fail-safe
// must not be armed for — those whose pending AddNOC it rolled back, which it removed,
// and those whose pending row it could not roll back, which stay pending: an arm for one
// would arm a fail-safe over a row no NOC command of it wrote, which its
// CommissioningComplete could not truthfully complete. The arm of such a fabric's
// administrator arms nothing.
func (o *OperationalCredentials) prepareFreshFailSafe(ctx context.Context) (removedFabrics []datatype.FabricIndex) {
	added, updated, unsettled := o.endContext(ctx)
	o.reportRolledBack(ctx, added, updated)
	for i := range added {
		removedFabrics = append(removedFabrics, added[i].FabricIndex)
	}
	return append(removedFabrics, unsettled...)
}

// endContext drops the fail-safe context and its key and rolls back every pending row
// (rollbackPendingLocked), under nocMu.
func (o *OperationalCredentials) endContext(ctx context.Context) (added, updated []store.FabricRecord, unsettled []datatype.FabricIndex) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	o.mu.Lock()
	o.clearPendingState()
	o.mu.Unlock()
	o.revertPendingKey(ctx)
	return o.rollbackPendingLocked(ctx)
}

// commitFailSafe is the durable commit of CommissioningComplete
// ([FailSafeControl.CommitCredentials], the role's
// [FailSafeContext].FailSafeCommit). It runs complete with the
// NOC commands, RemoveFabric and the fail-safe's rollback held off, and
// hands it commit: CommitFabric of the row this fail-safe's AddNOC or
// UpdateNOC wrote, in one atomic write — the last fallible write of the
// commissioning, which complete calls once everything else it persists
// has landed. A commit error of the store leaves the row pending and this
// server's state as it was; a keystore that refuses the key after the
// store committed deletes the fabric and fails the commit too
// (commitLocked). A nil one ends the fail-safe context: the row is
// committed, every other row still pending (one a failed AddNOC's own
// rollback could not remove) is rolled back best-effort — a start would
// remove it — and the CSR key and pending root go. Mirrors matter.js
// FailsafeContext.completeCommission, which persists the fabric and
// closes the context (FailsafeContext.ts:145-147, :159 at 2fc8945be).
func (o *OperationalCredentials) commitFailSafe(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	added, updated, keyless := o.completeLocked(complete)
	o.reportRolledBack(ctx, added, updated)
	if keyless != 0 {
		o.deleteKeylessFabric(ctx, keyless)
	}
}

// completeLocked runs complete under nocMu, for commitFailSafe, which reports what its
// commit rolled back.
func (o *OperationalCredentials) completeLocked(complete func(commit func(ctx context.Context) error)) (added, updated []store.FabricRecord, keyless datatype.FabricIndex) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	complete(func(ctx context.Context) (err error) {
		added, updated, keyless, err = o.commitLocked(ctx)
		return err
	})
	return added, updated, keyless
}

// deleteKeylessFabric deletes a fabric whose key the keystore did not
// commit (commitLocked) the way RemoveFabric deletes one: it leaves first
// — the Leave event and the flush of its subscriptions, while the store
// still holds it — then its row and every row it owns and its keys go, and
// the removal's consequences run. connectedhomeip deletes such a fabric
// through FabricTable::Delete (FabricTable.cpp:2064-2071 at 043d5633),
// which tells every delegate that the fabric will be removed before it
// goes (FabricTable.cpp:955-970). It runs after nocMu is released, as the
// leaving hook must; until it lands the committed row has no key and signs
// nothing. A deletion that fails is logged and leaves that keyless row.
func (o *OperationalCredentials) deleteKeylessFabric(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if err := o.RemoveFabric(context.WithoutCancel(ctx), fabricIndex); err != nil && !errors.Is(err, store.ErrFabricNotFound) {
		o.logger().ErrorContext(ctx, "matter.opcreds.keystore.keyless_fabric_remove_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// commitLocked is commitFailSafe's commit; nocMu is held. It returns the
// other rows it rolled back, for reportRolledBack.
//
// It commits pendingFabric's row and, when that is not the accessing
// fabric's, the accessing fabric's row it finds pending: a fail-safe can be
// armed for a fabric whose row an earlier end left pending without any
// arm judging that row (ArmFailSafeFor arms for a session to come), and
// CommissioningComplete must not answer success while the row of its
// fabric stays pending — the next start would remove a fabric its
// commissioner was told is committed. A row that cannot be read or
// committed fails the commit.
//
// When the keystore refuses to commit the key of pendingFabric after the
// store committed its row, the fabric is deleted — its row and its keys —
// and the commit fails, as connectedhomeip deletes the fabric when the
// commit of its pending data fails, on an update as well
// (FabricTable.cpp:2064-2071 at 043d5633: "Blow-away everything … even on
// Update"); keyless names that fabric, which commitFailSafe deletes once
// nocMu is released (deleteKeylessFabric).
func (o *OperationalCredentials) commitLocked(ctx context.Context) (added, updated []store.FabricRecord, keyless datatype.FabricIndex, err error) {
	o.mu.RLock()
	idx := o.pendingFabric
	o.mu.RUnlock()
	commit := make([]datatype.FabricIndex, 0, 2)
	if idx != 0 {
		commit = append(commit, idx)
	}
	if accessing, _ := contract.SubjectOf(ctx).AccessingFabric(); accessing != 0 && accessing != idx {
		f, err := o.store.GetFabric(ctx, accessing)
		switch {
		case err == nil && f.Pending != store.FabricCommitted:
			commit = append(commit, accessing)
		case err != nil && !errors.Is(err, store.ErrFabricNotFound):
			return nil, nil, 0, fmt.Errorf("core: OperationalCredentials: read fabric %d: %w", accessing, err)
		}
	}
	// No row is committed whose fabric has no key to sign with: the
	// keystore must hold one for the fail-safe's fabric — its activated
	// pending key — before the store commits anything, as connectedhomeip
	// refuses the commit of pending fabric data without an operational
	// key (FabricTable.cpp:1905-1912 at 043d5633).
	if idx != 0 && !o.keystore.Has(context.WithoutCancel(ctx), idx) {
		return nil, nil, 0, fmt.Errorf("core: OperationalCredentials: commit fabric %d: %w", idx, contract.ErrKeystoreFabric)
	}
	for _, i := range commit {
		if err := o.store.CommitFabric(ctx, i); err != nil {
			return nil, nil, 0, fmt.Errorf("core: OperationalCredentials: commit fabric %d: %w", i, err)
		}
		if !o.commitKey(ctx, idx, i) {
			keyless = i
			err = fmt.Errorf("core: OperationalCredentials: the keystore did not commit the key of fabric %d; the fabric is deleted", i)
			break
		}
	}
	o.mu.Lock()
	o.clearPendingState()
	o.mu.Unlock()
	o.revertPendingKey(ctx)
	// What the commit did not name is not this commissioning's: no NOC
	// command in this fail-safe answered success for it.
	added, updated, _ = o.rollbackPendingLocked(ctx)
	return added, updated, keyless, err
}

// onFailSafeExpiry is the cluster-level fail-safe expiry handler
// ([FailSafeControl.RollBackCredentials]).
// When the FailSafe ends without a CommissioningComplete — its timer, a
// disarm — the fail-safe context goes (the CSR key, the pending root,
// pendingFabric) and every fabric row the store lists as pending is rolled
// back.
//
// The node's [FailSafeContext].FailSafeExpired reaches it through the
// control. It is idempotent and acquires its own lock. tell tells the listeners of
// the fabric lists: the control calls it once the PASE sessions are closed too.
func (o *OperationalCredentials) onFailSafeExpiry(ctx context.Context, _ datatype.FabricIndex) (tell func()) {
	added, updated, _ := o.endContext(ctx)
	return o.handOnRolledBack(ctx, added, updated)
}

// reportRolledBack hands on the rollbacks rollbackPendingLocked landed
// ([OperationalCredentials.handOnRolledBack]) and tells the listeners. nocMu is
// not held.
func (o *OperationalCredentials) reportRolledBack(ctx context.Context, added, updated []store.FabricRecord) {
	o.handOnRolledBack(ctx, added, updated)()
}

// handOnRolledBack runs what the rollbacks rollbackPendingLocked landed entail:
// for a removed fabric the end of its sessions, access control and group keys, for
// a restored one its CASE identity and its operational record. tell then tells the
// listeners of the fabric lists, once for all of them: a listener is the host's code
// and may take its time, and one of these lists keeps no access of a fabric that is
// gone. That holds for them alone: the listeners of what other servers dropped with
// the fabric are told inside the hand-on, by the node once the fabric's sessions are
// closed, and hold up what follows it, the close of the PASE sessions among it.
//
// Each rollback is reported when it landed, and only then: one that did not land
// leaves its row pending, still listed and still served, and the next
// fail-safe's end — or the next start — rolls it back and reports it.
// nocMu is not held.
//
// The index of each added fabric is held since its row went
// (rollbackPendingLocked) and is free again on the way out.
func (o *OperationalCredentials) handOnRolledBack(ctx context.Context, added, updated []store.FabricRecord) (tell func()) {
	defer func() {
		for i := range added {
			o.releaseIndex(added[i].FabricIndex)
		}
	}()
	for i := range updated {
		u := &updated[i]
		o.deliverOwedFabricEvent(ctx, store.FabricPendingUpdate, u.FabricIndex, func(ctx context.Context) {
			o.reportUpdateRolledBack(ctx, u)
		})
	}
	for i := range added {
		f := &added[i]
		// The rollback of an AddNOC is a fabric removal: Core
		// §11.10.7.2 step 7 has it leave the node as a RemoveFabric would,
		// which matter.js reaches by deleting the fabric
		// (packages/protocol/src/common/FailsafeContext.ts:rollback →
		// #associatedFabric.delete(), whose FabricManager deleting/deleted
		// events fan out to every fabric-scoped holder, the group state among
		// them). So the same consequences run as for the wire RemoveFabric:
		// this cluster's own (NotifyFabricRemoved) and the host's fan-out (the
		// OnFabricRemoved hook — sessions, subscriptions and, through
		// Bridge.EmitFabricRemoved, the fabric's group keys, group table and
		// multicast memberships).
		o.notifyFabricRemoved(f.FabricIndex)
		o.deliverOwedFabricEvent(ctx, store.FabricPendingAdd, f.FabricIndex, func(ctx context.Context) {
			o.fabricRemoved.emit(ctx, o.logger(), "fabric_removed", f.FabricIndex)
		})
	}
	return func() {
		if len(added)+len(updated) > 0 {
			o.notifyChanged(ctx)
		}
	}
}

// owedFabricEventIDs lists the IDs of the owed events of kind the store
// holds for fabricIndex. A delivery lists them before its hooks run and
// acknowledges those only ([OperationalCredentials.ackOwedFabricEventIDs]):
// a later rollback of the same fabric records its own event while the
// first delivery's hooks still wait in the node's queue, and that event
// stays owed until its own delivery's hooks ran. A failed read is logged
// and lists none, which leaves the events owed.
func (o *OperationalCredentials) owedFabricEventIDs(ctx context.Context, kind store.FabricPending, fabricIndex datatype.FabricIndex) []uint64 {
	owed, err := o.store.OwedFabricEvents(context.WithoutCancel(ctx))
	if err != nil {
		o.logger().WarnContext(ctx, "matter.opcreds.owed_fabric_event.list_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
		return nil
	}
	var ids []uint64
	for i := range owed {
		ev := &owed[i]
		if ev.Kind == kind && ev.Fabric.FabricIndex == fabricIndex {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

// ackOwedFabricEventIDs acknowledges the owed events ids of fabricIndex
// ([store.Fabrics.AckOwedFabricEvent]). A failed acknowledgement is logged
// and leaves that event owed.
func (o *OperationalCredentials) ackOwedFabricEventIDs(ctx context.Context, fabricIndex datatype.FabricIndex, ids []uint64) {
	ctx = context.WithoutCancel(ctx)
	for _, id := range ids {
		if err := o.store.AckOwedFabricEvent(ctx, id); err != nil {
			o.logger().WarnContext(ctx, "matter.opcreds.owed_fabric_event.ack_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
		}
	}
}

// rollbackPendingLocked rolls back every fabric row the store lists as
// pending but the fail-safe context's own (pendingFabric) — the row is the record of what a fail-safe left uncommitted,
// so a rollback an earlier end could not land is retried here by
// construction. It returns the rows whose rollback landed, as they stood
// before it, by the state each was in, and the fabrics whose rollback did
// not land (unsettled). A failed list or rollback is logged, leaves the
// row pending and is tried again while the node runs (oweRollback). nocMu is held.
func (o *OperationalCredentials) rollbackPendingLocked(ctx context.Context) (added, updated []store.FabricRecord, unsettled []datatype.FabricIndex) {
	ctx = context.WithoutCancel(ctx)
	var fabrics []store.FabricRecord
	err := observe.Caught(func() (err error) {
		fabrics, err = o.store.ListFabrics(ctx)
		return err
	})
	if err != nil {
		o.logger().ErrorContext(ctx, "matter.opcreds.pending_fabric.list_failed", slog.Any("err", err))
		observe.LogPanic(o.logger(), "matter.opcreds.panic", "list_pending", err)
		o.oweRollback()
		return nil, nil, nil
	}
	o.mu.RLock()
	own := o.pendingFabric
	o.mu.RUnlock()
	for i := range fabrics {
		f := &fabrics[i]
		if f.Pending == store.FabricCommitted || f.FabricIndex == own {
			continue
		}
		var was store.FabricPending
		err := observe.Caught(func() (err error) {
			was, err = o.store.RollbackFabric(ctx, f.FabricIndex)
			return err
		})
		if err != nil {
			if !errors.Is(err, store.ErrFabricNotFound) {
				o.logger().ErrorContext(ctx, "matter.opcreds.pending_fabric.rollback_failed", slog.Int("fabric_index", int(f.FabricIndex)), slog.Any("err", err))
				observe.LogPanic(o.logger(), "matter.opcreds.panic", "rollback", err)
				unsettled = append(unsettled, f.FabricIndex)
			}
			continue
		}
		switch was {
		case store.FabricPendingAdd:
			added = append(added, *f)
			o.holdIndex(f.FabricIndex)
			o.removeKey(ctx, f.FabricIndex)
		case store.FabricPendingUpdate:
			updated = append(updated, *f)
		case store.FabricCommitted:
			// Committed meanwhile: nothing was rolled back.
		}
	}
	if len(unsettled) > 0 {
		o.oweRollback()
	}
	return added, updated, unsettled
}

// reportUpdateRolledBack lets the node follow a rolled-back UpdateNOC:
// the record of the node id the update installed is withdrawn when the
// rollback moved the node id back, and the host re-reads the fabric
// (OnFabricUpdated: CASE identity, operational record); the listeners hear of the
// change after it (handOnRolledBack). before is the row as the update left it. Mirrors
// matter.js FailsafeContext rollback, which restores the fabric the update
// replaced (FailsafeContext.ts:303-309 at 2fc8945be).
//
// The invoke session ctx names is passed on only when it is the rolled-back
// fabric's: the node's hook closes that session after its response
// (bridge.CloseFabricSessionsAfterUpdate), and a fresh start, a settle or a
// commit that rolls back another fabric's orphan update runs in an invoke
// of a session the update never touched.
func (o *OperationalCredentials) reportUpdateRolledBack(ctx context.Context, before *store.FabricRecord) {
	if accessing, _ := contract.SubjectOf(ctx).AccessingFabric(); accessing != before.FabricIndex && InvokeSessionIDFromContext(ctx) != 0 {
		ctx = WithInvokeSessionID(ctx, 0)
	}
	after, err := o.store.GetFabric(context.WithoutCancel(ctx), before.FabricIndex)
	o.mu.RLock()
	withdraw := o.onFabricWithdraw
	o.mu.RUnlock()
	if err == nil && after.NodeID != before.NodeID && withdraw != nil {
		withdraw(ctx, before.CompressedID, before.NodeID)
	}
	o.dataVersion.Bump()
	o.fabricUpdated.emit(ctx, o.logger(), "fabric_updated", before.FabricIndex)
}

// OnMatterValueChanged implements [contract.ChangeNotifier]: cb fires when
// the cluster's lists change outside a command on this cluster — a
// fail-safe expiry or disarm (an ArmFailSafe command) rolling back an
// AddNOC or UpdateNOC, a host's [OperationalCredentials.RemoveFabric] and
// [OperationalCredentials.NotifyFabricRemoved]. A command on this cluster
// is reported by the bridge itself (RemoveFabric fires cb for the command
// too: the removal does not know who asked); matter.js reports every state change of the behavior
// (TC-OPCREDS-3.8 step 24 waits for the reverted Fabrics). cb gets the
// context of the change without its cancellation: the ArmFailSafe
// command's or the fail-safe timer's for a rollback, the caller's for a
// removal. The callbacks run in registration order, without the server's
// locks; one that panics is logged and the next still runs.
func (o *OperationalCredentials) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	return o.changed.Add(func(ctx context.Context, _ struct{}) { cb(ctx) })
}

func (o *OperationalCredentials) notifyChanged(ctx context.Context) {
	o.changed.Emit(ctx, o.logger(), observerPanic, "fabrics_changed", struct{}{})
}

// errOpcredsFailsafeRequired is returned when AddNOC, UpdateNOC, or
// AddTrustedRootCertificate is invoked without an armed FailSafe: the IM
// dispatcher returns Status::FailsafeRequired (0xCA) per Matter
// §11.18.6.8/.9/.13.
var errOpcredsFailsafeRequired error = spec.Errorf(contract.StatusFailsafeRequired, "core: OperationalCredentials: FailSafe must be armed before fabric mutation")

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*OperationalCredentials)(nil)
	_ contract.ChangeNotifier     = (*OperationalCredentials)(nil)
	_ contract.ClusterDataVersion = (*OperationalCredentials)(nil)
)

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter bumped after every
// successful fabric mutation (AddNOC, UpdateNOC, UpdateFabricLabel,
// RemoveFabric). matter.js advances its version in the cluster's datasource
// (packages/node/src/behavior/state/managed/Datasource.ts:856-865 at
// 2fc8945be).
func (o *OperationalCredentials) MatterDataVersion() datatype.DataVersion {
	return o.dataVersion.Current()
}

// readPlain is MatterRead's read with no fabric filter: ctx is the
// request's (or the caller's), and carries the store I/O only.
func (o *OperationalCredentials) readPlain(ctx context.Context, attrID datatype.AttributeID) (any, bool) { //nolint:funlen // wire/dispatch table over many attribute/opcode cases
	switch attrID {
	case opcredsAttrNOCs:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]opcredsdef.NOCStruct, 0, len(fabrics))
		for i := range fabrics {
			f := &fabrics[i]
			id, err := o.store.GetIdentity(ctx, f.FabricIndex)
			switch {
			case errors.Is(err, store.ErrIdentityNotFound):
				// AddNOC inserts the fabric's row before its identity
				// (handleAddNOC: AddFabric, then UpsertIdentity), and a
				// read takes no nocMu: a fabric
				// without an identity is one whose AddNOC has not
				// stored its NOC yet, and the list is the one before
				// that AddNOC.
				continue
			case err != nil:
				// An identity the store cannot give fails the read, as
				// the fabric list's failure does above and as the
				// fabric-filtered read does ([OperationalCredentials.MatterRead]),
				// instead of answering SUCCESS without that fabric's
				// entry. matter.js derives every fabric's NOCStruct from the fabric it holds
				// (packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:541-546
				// at 2fc8945be, #updateFabrics), so its list always
				// carries every fabric.
				return nil, false
			}
			out = append(out, nocEntry(f, id))
		}
		return out, true
	case opcredsAttrFabrics:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]opcredsdef.FabricDescriptorStruct, 0, len(fabrics))
		for i := range fabrics {
			f := &fabrics[i]
			out = append(out, fabricEntry(f))
		}
		return out, true
	case opcredsAttrSupportedFabrics:
		// The configured OpcredsConfig.SupportedFabrics; 254 when none is
		// configured (NewOperationalCredentials).
		return o.supportedFabrics, true
	case opcredsAttrCommissionedFabrics:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		//nolint:gosec // fabric count capped at 254 by SupportedFabrics; see #20
		return uint8(len(fabrics)), true
	case opcredsAttrTrustedRootCertificates:
		// Matter §11.18.5.5: list<octet_string<400>> where each entry is
		// the full Matter Certificate TLV envelope (the RCAC bytes the
		// commissioner sent via AddTrustedRootCertificate). Mirrors
		// matter.js OperationalCredentialsServer.ts:472-474 at 2fc8945be. An
		// entry in another form is no certificate to a reader.
		//
		// Legacy fabric rows (persisted before migration 012) carry
		// RootCert == nil; those are omitted from the list rather than
		// re-served as the 65-byte EC pubkey, which is no certificate.
		// Affected commissioners must re-pair.
		//
		// Include the pending root (set by AddTrustedRootCertificate but not
		// yet committed by AddNOC) so a second commissioner reading 0x0004
		// between AddTrustedRootCertificate and AddNOC sees the same view as
		// matter.js: the installed fabrics' roots, then the pending one.
		// Mirrors matter.js 2fc8945be packages/node/src/behaviors/
		// operational-credentials/OperationalCredentialsServer.ts:472-474
		// (`fabrics.map(fabric => fabric.rootCert)`, then
		// `push(rootCaCertificate)`).
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		o.mu.RLock()
		pending := o.pendingTrustRootDER
		o.mu.RUnlock()
		out := make([][]byte, 0, len(fabrics)+1)
		for i := range fabrics {
			f := &fabrics[i]
			if len(f.RootCert) == 0 {
				continue
			}
			out = append(out, append([]byte(nil), f.RootCert...))
		}
		// The pending root (pre-AddNOC window) last, per matter.js.
		if len(pending) > 0 {
			out = append(out, append([]byte(nil), pending...))
		}
		return out, true
	case opcredsAttrCurrentFabricIndex:
		o.mu.RLock()
		current := o.currentFabric
		o.mu.RUnlock()
		return current, true
	}
	// The global lists are served whole: they are mandatory on every cluster.
	return readGlobal(o.inst, o.description, attrID)
}

// readScoped is MatterRead's read by its reader.
// When the request carries FabricFiltered=true and a non-zero
// FabricIndex, fabric-sensitive list attributes (Fabrics, NOCs) are
// projected to only the entries owned by the requesting fabric.
// Non-fabric attributes fall through to (nil, false) so that MatterRead
// handles them on the regular path.
//
// matter.js has the same view of its fabric-scoped lists from ListManager
// (packages/node/src/behavior/state/managed/values/ListManager.ts:497 at
// 2fc8945be, FabricFilteredListProxyHandler).
//
// A request from a session with no fabric yet — PASE before AddNOC,
// FabricIndex 0 — reads CurrentFabricIndex 0 and, fabric-filtered, empty
// NOCs and Fabrics lists; unfiltered it reads both lists whole, because
// neither NOCStruct nor FabricDescriptorStruct carries a fabric-sensitive
// field. matter.js answers CurrentFabricIndex with `session.fabric ??
// FabricIndex.NO_FABRIC` (OperationalCredentialsServer.ts State
// [Val.properties]) and serves nocs / fabrics as managed fabric-scoped
// lists, which ListManager's FabricFilteredListProxyHandler filters to
// `session.fabric` for a fabric-filtered session. A read by the node
// itself ([contract.InternalSubject] on ctx) is a local one and keeps
// [OperationalCredentials.MatterRead]; every other read, one without a
// subject included, is read as a request.
func (o *OperationalCredentials) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabricIndex, filtered, request := subject.FabricView()
	if !request {
		return o.readPlain(ctx, attrID)
	}
	// CurrentFabricIndex per Matter §11.18.5.6 is the FabricIndex of
	// the requesting session. On CASE (fabricIndex > 0) we must return
	// the session-fabric: with two administrators installed, the first reads
	// `1` on its CASE session, not the `2` which the global `o.currentFabric`
	// would leak after a second AddNOC. A read on the PASE session right after
	// AddNOC sees the new fabric too: AddNOC has by then bound the session to
	// it (operational.Manager.AdoptFabricIndex, matter.js
	// OperationalCredentialsServer addNoc), so that read is a fabricIndex > 0
	// read. Only a session that has no fabric reads 0.
	if attrID == opcredsAttrCurrentFabricIndex {
		return fabricIndex, true
	}
	if fabricIndex == 0 && filtered {
		switch attrID {
		case opcredsAttrFabrics:
			return []opcredsdef.FabricDescriptorStruct{}, true
		case opcredsAttrNOCs:
			return []opcredsdef.NOCStruct{}, true
		}
	}
	// An unfiltered read, and every attribute that is not fabric-scoped,
	// is served by the unfiltered MatterRead path.
	if !filtered || fabricIndex == 0 {
		return o.readPlain(ctx, attrID)
	}

	switch attrID {
	case opcredsAttrFabrics:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]opcredsdef.FabricDescriptorStruct, 0, 1)
		for i := range fabrics {
			f := &fabrics[i]
			if f.FabricIndex != fabricIndex {
				continue // filter to requesting fabric per Matter §11.18.5.2
			}
			out = append(out, fabricEntry(f))
		}
		return out, true
	case opcredsAttrNOCs:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]opcredsdef.NOCStruct, 0, 1)
		for i := range fabrics {
			f := &fabrics[i]
			if f.FabricIndex != fabricIndex {
				continue
			}
			// The requester's own entry is the list: an identity the
			// store cannot give fails the read, as the fabric list's
			// failure does above, instead of answering SUCCESS without
			// it. matter.js derives every fabric's NOCStruct from the
			// fabric it holds
			// (packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:541-546
			// at 2fc8945be, #updateFabrics), so its list always carries it.
			id, err := o.store.GetIdentity(ctx, f.FabricIndex)
			if err != nil {
				return nil, false
			}
			out = append(out, nocEntry(f, id))
		}
		return out, true
	default:
		// All other attributes (scalars, TrustedRootCertificates, …) are
		// not fabric-scoped per Matter §11.18; forward to MatterRead.
		return o.readPlain(ctx, attrID)
	}
}

// MatterRead implements [contract.ClusterServer]: the read of
// [OperationalCredentials.readScoped] for a reader its value depends on, and
// [OperationalCredentials.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (o *OperationalCredentials) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := o.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, o.profile, o.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return o.readPlain(ctx, attrID)
}

// MatterWrite always rejects — every state change goes through commands.
func (o *OperationalCredentials) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, spec.Errorf(contract.StatusUnsupportedWrite, "core: OperationalCredentials is read-only via attributes (got 0x%04X)", attrID)
}

// Request / response payload structs. The requests arrive as the
// generated operationalcredentials requests (the server's one request
// form); each handler reads one through its converter
// (opcreds_requests.go) into the struct below, the shape the hand reader
// produced before.

// attestationRequest is the server's reading of AttestationRequest (Matter §11.18.6.1).
type attestationRequest struct {
	AttestationNonce []byte // 32 bytes
}

// certificateChainRequest is the server's reading of CertificateChainRequest (Matter §11.18.6.3).
type certificateChainRequest struct {
	CertificateType opcredsdef.CertificateChainTypeEnum
}

// csrRequest is the server's reading of CSRRequest (Matter §11.18.6.5).
type csrRequest struct {
	CSRNonce       []byte // 32 bytes
	IsForUpdateNOC bool
}

// addNOCRequest is the server's reading of AddNOC (Matter §11.18.6.8).
type addNOCRequest struct {
	NOCValue         []byte
	ICACValue        []byte
	IPKValue         []byte // 16 bytes
	CaseAdminSubject uint64
	AdminVendorID    datatype.VendorID
}

// updateNOCRequest is the server's reading of UpdateNOC (Matter §11.18.6.9).
type updateNOCRequest struct {
	NOCValue  []byte
	ICACValue []byte
}

// updateFabricLabelRequest is the server's reading of UpdateFabricLabel (Matter §11.18.6.11).
type updateFabricLabelRequest struct {
	Label string
}

// removeFabricRequest is the server's reading of RemoveFabric (Matter §11.18.6.12).
type removeFabricRequest struct {
	FabricIndex datatype.FabricIndex
}

// addTrustedRootCertificateRequest is the server's reading of AddTrustedRootCertificate (Matter §11.18.6.13).
type addTrustedRootCertificateRequest struct {
	RootCACertificate []byte
}

// MatterInvoke implements [contract.ClusterServer].
func (o *OperationalCredentials) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	cmdName := opcredsCmdName(cmdID)
	o.logger().InfoContext(ctx, "matter.opcreds.cmd",
		slog.String("command_name", cmdName),
		slog.String("command", fmt.Sprintf("0x%02X", cmdID)))
	resp, err := o.dispatchCmd(ctx, cmdID, fields)
	resp = o.fitted(resp)
	if err != nil {
		o.logger().WarnContext(ctx, "matter.opcreds.cmd_err",
			slog.String("command_name", cmdName),
			slog.Any("err", err))
	} else {
		o.logger().InfoContext(ctx, "matter.opcreds.cmd_ok",
			slog.String("command_name", cmdName),
			slog.String("response_type", fmt.Sprintf("%T", resp)))
	}
	return resp, err
}

func (o *OperationalCredentials) dispatchCmd(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	switch cmdID {
	case opcredsCmdAttestationRequest:
		return o.handleAttestationRequest(ctx, fields)
	case opcredsCmdCertificateChainRequest:
		return o.handleCertificateChainRequest(ctx, fields)
	case opcredsCmdCSRRequest:
		return o.handleCSRRequest(ctx, fields)
	case opcredsCmdAddNOC:
		return o.handleAddNOC(ctx, fields)
	case opcredsCmdUpdateNOC:
		return o.handleUpdateNOC(ctx, fields)
	case opcredsCmdUpdateFabricLabel:
		return o.handleUpdateFabricLabel(ctx, fields)
	case opcredsCmdRemoveFabric:
		return o.handleRemoveFabric(ctx, fields)
	case opcredsCmdAddTrustedRootCertificate:
		return o.handleAddTrustedRootCertificate(ctx, fields)
	case opcredsCmdSetVidVerificationStatement:
		return o.handleSetVidVerificationStatement(ctx, fields)
	case opcredsCmdSignVidVerificationRequest:
		return o.handleSignVidVerificationRequest(ctx, fields)
	}
	return nil, im.UnsupportedCommandf("core: OperationalCredentials command 0x%02X not supported", cmdID)
}

func opcredsCmdName(cmdID datatype.CommandID) string {
	switch cmdID {
	case opcredsCmdAttestationRequest:
		return "AttestationRequest"
	case opcredsCmdCertificateChainRequest:
		return "CertificateChainRequest"
	case opcredsCmdCSRRequest:
		return "CSRRequest"
	case opcredsCmdAddNOC:
		return "AddNOC"
	case opcredsCmdUpdateNOC:
		return "UpdateNOC"
	case opcredsCmdUpdateFabricLabel:
		return "UpdateFabricLabel"
	case opcredsCmdRemoveFabric:
		return "RemoveFabric"
	case opcredsCmdAddTrustedRootCertificate:
		return "AddTrustedRootCertificate"
	case opcredsCmdSetVidVerificationStatement:
		return "SetVidVerificationStatement"
	case opcredsCmdSignVidVerificationRequest:
		return "SignVidVerificationRequest"
	default:
		return fmt.Sprintf("Cmd0x%02X", cmdID)
	}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes ([contract.ClusterDescription])
// so wildcard subscribe enumerates every attribute.
//
// The globals are included so Apple's initial subscribe sweep can cache
// GeneratedCommandList, AcceptedCommandList and AttributeList for cluster
// 0x3E. EventList (0xFFFA) is not, for the reason
// [GroupKeyManagement.MatterDescribe] gives.
//
// The description's AcceptedCommands ([contract.ClusterDescription]).
// Lists the command IDs the server handles via MatterInvoke. Only commands
// whose handlers are implemented in dispatchCmd are included.
//
// Note: UpdateNOC (0x07) is included — it is implemented (handleUpdateNOC).
// SetVidVerificationStatement (0x0C) and SignVidVerificationRequest (0x0D)
// are mandatory per the cluster schema and implemented
// (vid_verification.go).
//
// The description's GeneratedCommands ([contract.ClusterDescription]).
// Lists the response command IDs this server may emit.
//
// The description's Reportable lists subscribe-able attributes.
//
// ReadPrivilege: NOCs (0x0000) requires Administer (5) per Matter §11.18.5.1 (access
// "R F A") — the NOC / ICAC certificate bytes must not be readable by a
// merely-View subject (nor streamed to one via a wildcard subscribe). Every
// other OperationalCredentials attribute is View. Mirrors matter.js
// packages/model/src/standard/elements/operational-credentials.element.ts:24.
//
// InvokePrivilege: every OperationalCredentials command requires Administer (5) per
// Matter §11.18 (access "A" / "F A"). Mirrors matter.js
// packages/model/src/standard/elements/operational-credentials.element.ts.
func (o *OperationalCredentials) MatterDescribe() contract.ClusterDescription {
	return o.description
}

func (o *OperationalCredentials) handleAttestationRequest(ctx context.Context, fields any) (any, error) {
	req, ok := attestationRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: AttestationRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.AttestationNonce) != 32 {
		return nil, fmt.Errorf("%w: AttestationNonce length=%d (want 32)", errOpcredsInvalidArg, len(req.AttestationNonce))
	}
	if err := o.resolveAttestation(ctx); err != nil {
		return nil, err
	}
	challenge, err := invokeSessionChallenge(ctx, "AttestationRequest")
	if err != nil {
		return nil, err
	}
	o.mu.RLock()
	cd := o.cdBytes
	dacKey := o.devAttestKey
	o.mu.RUnlock()

	elements := encodeAttestationElements(cd, req.AttestationNonce)
	sig, err := signAttestationPayload(dacKey, elements, challenge)
	if err != nil {
		return nil, fmt.Errorf("core: AttestationRequest sign: %w", err)
	}
	return opcredsdef.AttestationResponse{
		AttestationElements:  elements,
		AttestationSignature: sig,
	}, nil
}

// encodeAttestationElements assembles the AttestationElements TLV per
// Matter §11.18.4.7 — anonymous-tagged Structure with three or four fields:
//
//	[1] CertificationDeclaration (octets)
//	[2] AttestationNonce         (octets, 32 bytes)
//	[3] Timestamp                (uint32, in its shortest width; 0 per matter.js
//	                              OperationalCredentialsServer.ts:111)
//	[4] FirmwareInformation      (octets, optional — omitted when empty per
//	                              matter.js protocol/src/common/
//	                              OperationalCredentialsTypes.ts:14)
//
// The bytes returned are the inner Structure encoding (no outer
// wrapper); chip decodes them directly (DeconstructAttestationElements,
// src/credentials/DeviceAttestationConstructor.cpp:73 at 043d5633).
func encodeAttestationElements(cd, nonce []byte) []byte {
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutOctets(tlv.ContextTag(1), cd)
	enc.PutOctets(tlv.ContextTag(2), nonce)
	// Matter §11.18.4.7 — Timestamp is uint32 epoch-seconds, 0 as in
	// matter.js (OperationalCredentialsServer.ts:111), written in the
	// shortest width as there, 1 byte for 0
	// (packages/types/src/tlv/TlvNumber.ts:289-294 at 2fc8945be); chip reads
	// any width (src/lib/core/TLVReader.cpp:231-258 at 043d5633).
	enc.PutUint(tlv.ContextTag(3), 0)
	// FirmwareInformation (field 4) is TlvOptionalField per matter.js
	// OperationalCredentialsTypes.ts:14. matter.js omits it when empty;
	// emitting an empty octstr produces a spurious TLV field that some
	// strict decoders flag. Omit field 4 entirely (no PutOctets call).
	_ = enc.EndContainer()
	out, _ := enc.Bytes()
	return out
}

// signAttestationPayload computes ECDSA-SHA256(elements || challenge)
// through the DAC signer and returns the raw r || s 64-byte signature
// shape Matter §3.5.3.1 requires; [attestation.Sign] checks the signer's
// curve and parses and range-checks what it returns. dac may be nil —
// callers handle the missing-key case as "test-only daemon, attestation
// will not validate".
func signAttestationPayload(dac crypto.Signer, elements, challenge []byte) ([]byte, error) {
	if dac == nil {
		// No key wired — return a 64-byte zero-stub so the response
		// is wire-shaped. chip-tool with --bypass-attestation-verifier
		// accepts it; production deployments must wire a real DAC key.
		return make([]byte, 64), nil
	}
	msg := slices.Concat(elements, challenge)
	return attestation.Sign(dac, msg)
}

// OpcredsAttestation is the device attestation material
// [OpcredsConfig.AttestationProvider] supplies: the DAC's signer (as
// [OpcredsConfig.DACSigner]), the DAC and PAI (X.509 DER) and the
// CMS-signed Certification Declaration.
type OpcredsAttestation struct {
	DACSigner                crypto.Signer
	DAC                      []byte
	PAI                      []byte
	CertificationDeclaration []byte
}

// resolveAttestation reads the attestation material through
// [OpcredsConfig.AttestationProvider] on its first use and keeps it; with
// no provider, or once resolved, it does nothing; material without a DAC
// key, DAC, PAI or Certification Declaration is an error, retried on the
// next request (matter.js
// OperationalCredentialsServer.ts:561-573 getCertification, called by
// attestationRequest :103, csrRequest :141 and certificateChainRequest
// :154).
func (o *OperationalCredentials) resolveAttestation(ctx context.Context) error {
	o.attestationMu.Lock()
	defer o.attestationMu.Unlock()
	if o.attestationProvider == nil {
		return nil
	}
	m, err := o.attestationProvider(ctx)
	if err != nil {
		return fmt.Errorf("core: attestation material: %w", err)
	}
	// Incomplete material is a provider that is not ready: kept, it would
	// be answered with the zero signature stub for the node's lifetime. It
	// fails the request and is asked for again.
	if m.DACSigner == nil || len(m.DAC) == 0 || len(m.PAI) == 0 || len(m.CertificationDeclaration) == 0 {
		return errors.New("core: attestation material: the provider returned no DAC signer, DAC, PAI or Certification Declaration")
	}
	if err := attestation.CheckSigner(m.DACSigner); err != nil {
		return fmt.Errorf("core: attestation material: DAC signer: %w", err)
	}
	o.mu.Lock()
	o.devAttestKey = m.DACSigner
	o.dacBytes = append([]byte(nil), m.DAC...)
	o.paiBytes = append([]byte(nil), m.PAI...)
	o.cdBytes = append([]byte(nil), m.CertificationDeclaration...)
	o.mu.Unlock()
	o.attestationProvider = nil
	return nil
}

func (o *OperationalCredentials) handleCertificateChainRequest(ctx context.Context, fields any) (any, error) {
	req, ok := certificateChainRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: CertificateChainRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if err := o.resolveAttestation(ctx); err != nil {
		return nil, err
	}
	o.mu.RLock()
	dac := o.dacBytes
	pai := o.paiBytes
	o.mu.RUnlock()
	switch req.CertificateType {
	case opcredsdef.CertificateChainTypeDacCertificate:
		return opcredsdef.CertificateChainResponse{Certificate: dac}, nil
	case opcredsdef.CertificateChainTypePaiCertificate:
		return opcredsdef.CertificateChainResponse{Certificate: pai}, nil
	default:
		return nil, fmt.Errorf("%w: CertificateType=%d", errOpcredsInvalidArg, req.CertificateType)
	}
}

func (o *OperationalCredentials) handleCSRRequest(ctx context.Context, fields any) (any, error) {
	req, ok := csrRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: CSRRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.CSRNonce) != 32 {
		return nil, fmt.Errorf("%w: CSRNonce length=%d (want 32)", errOpcredsInvalidArg, len(req.CSRNonce))
	}
	// Before any pending state: without the session's challenge there is
	// nothing to sign the response with.
	challenge, err := invokeSessionChallenge(ctx, "CSRRequest")
	if err != nil {
		return nil, err
	}
	// Mirrors matter.js OperationalCredentialsServer.ts:128-130 at 2fc8945be —
	// `IsForUpdateNOC=true` with a PASE session is illegal; UpdateNOC
	// is a CASE-only operation that re-keys an existing fabric. PASE
	// is the bootstrap channel and only AddNOC is valid over it.
	//
	// PASE is the subject's AuthMode, never fabric 0 alone: a PASE session
	// AddNOC adopted carries its fabric and is still PASE, as matter.js's
	// `session.isPase`. A subject that is not a peer is no PASE session and
	// goes on to the fail-safe check, which refuses it (failSafeRequired).
	subject := contract.SubjectOf(ctx)
	if req.IsForUpdateNOC && subject.IsPASE() {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: CSRRequest: invalid command argument: IsForUpdateNOC requires CASE session (got PASE)")
	}
	// A CSRRequest requires an armed FailSafe window — the generated CSR is a
	// FailSafe-scoped ephemeral, so issuing one outside the window leaves
	// dangling pending state. Mirrors matter.js
	// OperationalCredentialsServer.ts:132-133 at 2fc8945be (the
	// `commissioner.failsafeContext` getter, packages/protocol/src/protocol/
	// DeviceCommissioner.ts:96-99, calls assertFailsafeArmed →
	// Status::FailsafeRequired, 0xCA) and chip 6170af84
	// OperationalCredentialsCluster.cpp:341 (CSRRequest's fail-safe assertion).
	// A nil accessor is a disarmed fail-safe, as in handleAddNOC /
	// handleAddTrustedRootCertificate. A window armed for another fabric
	// is not armed for this one (chip :341, failSafeRequired).
	//
	// From the fail-safe check to the record of the CSR, one with the NOC
	// commands, the commit and the rollback (nocMu): the key pair the
	// request draws and the CSR it records belong to one fail-safe context,
	// so a context that ends, or an AddNOC that consumes the pair, either
	// precedes the request or follows its record.
	//
	// The attestation material is asked for before that lock: the host's
	// provider runs with nothing of this cluster held but attestationMu, and
	// may call back into it — except into a command that resolves the
	// attestation itself (AttestationRequest, CertificateChainRequest,
	// CSRRequest), which blocks on attestationMu. Its error is answered after the fail-safe and
	// NOC checks, where matter.js asks for the certification
	// (OperationalCredentialsServer.ts:133-141 at 2fc8945be: the fail-safe
	// context, then getCertification).
	attestationErr := o.resolveAttestation(ctx)
	nocsrElements, dacKey, err := o.recordCSR(ctx, req, attestationErr)
	if err != nil {
		return nil, err
	}
	sig, err := signAttestationPayload(dacKey, nocsrElements, challenge)
	if err != nil {
		return nil, fmt.Errorf("core: CSRRequest: sign: %w", err)
	}
	return opcredsdef.CsrResponse{
		NocsrElements:        nocsrElements,
		AttestationSignature: sig,
	}, nil
}

// recordCSR is CSRRequest's part under nocMu: its checks, the key pair, and the record
// of what the NOC command that follows is held to. It returns the elements to sign and
// the key that signs them.
func (o *OperationalCredentials) recordCSR(ctx context.Context, req csrRequest, attestationErr error) (nocsrElements []byte, dacKey crypto.Signer, err error) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	o.mu.RLock()
	nocInvoked := o.pendingFabric != 0
	o.mu.RUnlock()
	if o.failSafeRequired(ctx) {
		return nil, nil, errOpcredsFailsafeRequired
	}
	// A CSRRequest after AddNOC or UpdateNOC has already run in this FailSafe
	// window is illegal — the fabric slot is already claimed and a fresh CSR
	// would orphan the installed keypair. Mirrors matter.js
	// OperationalCredentialsServer.ts:132-138 (`if (failsafeContext.fabricIndex
	// !== undefined) throw ConstraintError`). Matter §11.18.6.5.
	if nocInvoked {
		return nil, nil, spec.Errorf(contract.StatusConstraintError, "core: CSRRequest illegal after AddNOC/UpdateNOC in same FailSafe context")
	}
	if attestationErr != nil {
		return nil, nil, attestationErr
	}
	// The operational key pair belongs to the fail-safe context: the first
	// CSRRequest draws it in the keystore (New), every later one answers
	// with the CSR over the same pair until the context ends
	// (clearPendingState, revertPendingKey) or a NOC command consumes it.
	// Mirrors matter.js 2fc8945be
	// packages/protocol/src/common/FailsafeContext.ts:61 (FabricBuilder.create
	// once per context) and :180-189 (createCertificateSigningRequest over
	// the builder's pair, :185). connectedhomeip draws a new pair on every
	// CSRRequest (NewOpKeypairForFabric, crypto/OperationalKeystore.h:65, which replaces the
	// one pending for the fabric); a request for another target — the fabric an
	// UpdateNOC replaces the key of, or the fabric an AddNOC installs — draws
	// one here too.
	csr, err := o.failSafeCSR(ctx, req.IsForUpdateNOC)
	if err != nil {
		return nil, nil, err
	}
	nocsrElements = encodeNOCSRElements(csr, req.CSRNonce)

	// Store the session ID of this CSRRequest so handleAddNOC can enforce
	// that AddNOC is issued from the same session per Matter §11.18.6.8
	// (matter.js OperationalCredentialsServer.ts:241-246 at 2fc8945be). chip
	// compares no session: its AddNOC asks for a pending key only
	// (OperationalCredentialsCluster.cpp:476-478 at 043d5633).
	csrSession := invokeSessionBinding(ctx)

	o.mu.Lock()
	o.pendingCSRNonce = append([]byte(nil), req.CSRNonce...)
	o.pendingCSRSession = csrSession
	// Capture the IsForUpdateNOC flag so the follow-up AddNOC/UpdateNOC
	// handler can verify that the CSR was produced for the matching command.
	// Without this both commands happily consume any pending CSR.
	o.pendingCSRForUpdate = req.IsForUpdateNOC
	dacKey = o.devAttestKey
	o.mu.Unlock()
	return nocsrElements, dacKey, nil
}

// failSafeCSR returns the CSR over the fail-safe context's pending
// operational key, drawing the key in the keystore on the context's first
// CSRRequest, or when this one is for another target than the pending
// key's (for UpdateNOC the accessing fabric, for AddNOC NoFabric). A
// failed draw leaves no key pending, so a NOC command finds no key pair
// (MissingCsr) rather than one without a CSR session. nocMu is held.
func (o *OperationalCredentials) failSafeCSR(ctx context.Context, forUpdate bool) ([]byte, error) {
	target := datatype.NoFabric
	if forUpdate {
		target, _ = contract.SubjectOf(ctx).AccessingFabric()
	}
	o.mu.RLock()
	csr, fabric := o.pendingCSR, o.pendingCSRFabric
	o.mu.RUnlock()
	if csr != nil && fabric == target {
		return csr, nil
	}
	if csr != nil {
		o.mu.Lock()
		o.pendingCSR, o.pendingCSRKey, o.pendingCSRFabric = nil, nil, datatype.NoFabric
		o.mu.Unlock()
		o.revertPendingKey(ctx)
	}
	csr, err := o.keystore.New(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("core: CSRRequest: draw the operational key: %w", err)
	}
	pub, err := csrPublicKey(csr)
	if err != nil {
		o.revertPendingKey(ctx)
		return nil, fmt.Errorf("core: CSRRequest: the keystore's CSR: %w", err)
	}
	o.mu.Lock()
	o.pendingCSR, o.pendingCSRKey, o.pendingCSRFabric = csr, pub, target
	o.mu.Unlock()
	return csr, nil
}

// buildPKCS10CSR creates the DER-encoded PKCS#10 certification request
// with `priv` as the subject key — [mattercert.CreateCSR], the request
// matter.js's Certificate.createCertificateSigningRequest builds
// (Certificate.ts:259-272 at 2fc8945be): the placeholder subject `O=CSR`,
// which the CA replaces with the operational subject DN when issuing the
// NOC, signed ECDSA-SHA256 per Matter §6.4.6.1.
func buildPKCS10CSR(priv *ecdsa.PrivateKey) ([]byte, error) {
	return mattercert.CreateCSR(priv, rand.Reader)
}

// encodeNOCSRElements assembles the NOCSRElements TLV per Matter
// §11.18.4.8 — anonymous-tagged Structure with two octet fields:
//
//	[1] CSR        (DER-encoded PKCS#10)
//	[2] CSRNonce   (32 bytes, echoed from request)
func encodeNOCSRElements(csr, nonce []byte) []byte {
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutOctets(tlv.ContextTag(1), csr)
	enc.PutOctets(tlv.ContextTag(2), nonce)
	_ = enc.EndContainer()
	out, _ := enc.Bytes()
	return out
}

// computeCompressedFabricID derives the 8-byte compressed fabric ID
// per Matter §4.3.2.2. salt = fabricID big-endian, IKM = rootPubKey
// without the 0x04 prefix, info = "CompressedFabric", L = 8.
//
// Inlined here (instead of importing internal/.../fabric) to avoid
// the cluster package taking a dependency on the fabric package.
func computeCompressedFabricID(rootPubKey []byte, fabricID datatype.FabricID) ([]byte, error) {
	if len(rootPubKey) != 65 || rootPubKey[0] != 0x04 {
		return nil, fmt.Errorf("core: compressed fabric id: invalid root pub key (len=%d)", len(rootPubKey))
	}
	var salt [8]byte
	salt[0] = byte((fabricID >> 56) & 0xFF) // big-endian byte extraction
	salt[1] = byte((fabricID >> 48) & 0xFF) // big-endian byte extraction
	salt[2] = byte((fabricID >> 40) & 0xFF) // big-endian byte extraction
	salt[3] = byte((fabricID >> 32) & 0xFF) // big-endian byte extraction
	salt[4] = byte((fabricID >> 24) & 0xFF) // big-endian byte extraction
	salt[5] = byte((fabricID >> 16) & 0xFF) // big-endian byte extraction
	salt[6] = byte((fabricID >> 8) & 0xFF)  // big-endian byte extraction
	salt[7] = byte(fabricID & 0xFF)         // big-endian byte extraction
	out, err := hkdfSHA256(rootPubKey[1:], salt[:], []byte("CompressedFabric"), 8)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// hkdfSHA256 wraps the stdlib `crypto/hkdf.Key` so the call site
// stays terse.
func hkdfSHA256(ikm, salt, info []byte, length int) ([]byte, error) {
	return hkdfPkg.Key(sha256.New, ikm, salt, string(info), length)
}

// handleAddNOC answers AddNOC in named steps: the request's own checks
// ([validateAddNOCRequest]), the fail-safe gate, the validation against the
// fail-safe's state ([OperationalCredentials.validateAddNOC]), the staging
// of the uncommitted fabric ([OperationalCredentials.stageAddNOC]), its
// commit ([OperationalCredentials.commitAddNOC]) and the notification
// ([OperationalCredentials.notifyAddNOC]).
func (o *OperationalCredentials) handleAddNOC(ctx context.Context, fields any) (any, error) {
	req, ok := addNOCRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: AddNOCRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if err := validateAddNOCRequest(req); err != nil {
		return nil, err
	}
	// From the fail-safe check to the last write, one with the commit and
	// the rollback (nocMu). The rollbacks the command settles at its entry
	// are reported after nocMu is released, as the rule at nocMu says: the
	// report runs the host's fabric hooks.
	var settledAdded, settledUpdated []store.FabricRecord
	o.nocMu.Lock()
	defer func() {
		o.nocMu.Unlock()
		o.reportRolledBack(ctx, settledAdded, settledUpdated)
	}()
	if err := o.addNOCFailSafeGate(ctx); err != nil {
		return nil, err
	}
	// A row still pending is no command's of this fail-safe (none
	// succeeded in it): an earlier rollback could not land. It goes first,
	// so the TableFull guard and the conflict check below see the table as
	// it is once it landed.
	settledAdded, settledUpdated, _ = o.rollbackPendingLocked(ctx)
	v, reject, err := o.validateAddNOC(ctx, req)
	if err != nil {
		return nil, err
	}
	if reject != nil {
		return *reject, nil
	}
	s, reject := o.stageAddNOC(ctx, req, v)
	if reject != nil {
		return *reject, nil
	}
	o.adminEntryInstalled.Emit(o.logger(), observerPanic, "admin_entry_installed", contractACLEntry(s.adminEntry))
	hook := o.commitAddNOC(s.idx)
	o.notifyAddNOC(ctx, s, hook)
	return acceptNOC(s.idx), nil
}

// validateAddNOCRequest is the AddNOC request's own checks, ahead of the
// fail-safe: its length constraints and its AdminVendorId.
func validateAddNOCRequest(req addNOCRequest) error {
	// The request's length constraints come first: IpkValue "16",
	// NocValue and IcacValue "max 400" (matter.js 2fc8945be
	// packages/model/src/standard/elements/operational-credentials.element.ts:96-98),
	// which matter.js's request validation refuses with ConstraintError
	// before addNoc runs (packages/protocol/src/action/server/
	// CommandInvokeResponse.ts:490-493) — before the AdminVendorId and the
	// fail-safe checks of the handler. chip answers a wrong IPK length
	// INVALID_COMMAND (OperationalCredentialsCluster.cpp:469 at 043d5633);
	// matter.js wins.
	if len(req.IPKValue) != 16 {
		return spec.Errorf(contract.StatusConstraintError, "core: AddNOC IPKValue of %d bytes, want 16", len(req.IPKValue))
	}
	if len(req.NOCValue) > 400 {
		return spec.Errorf(contract.StatusConstraintError, "core: AddNOC NOCValue of %d bytes, over 400", len(req.NOCValue))
	}
	if len(req.ICACValue) > 400 {
		return spec.Errorf(contract.StatusConstraintError, "core: AddNOC ICACValue of %d bytes, over 400", len(req.ICACValue))
	}
	// A reserved AdminVendorId is an IM-level InvalidCommand, checked
	// before the fail-safe and every other guard of the handler. Mirrors matter.js
	// 2fc8945be packages/node/src/behaviors/operational-credentials/
	// OperationalCredentialsServer.ts:218-223 (`if
	// (!VendorId.isOperational(adminVendorId)) throw new
	// StatusResponseError(…, Status.InvalidCommand)`) and chip 6170af84
	// OperationalCredentialsCluster.cpp:470 (`VerifyOrExit(
	// IsVendorIdValidOperationally(adminVendorId), errorStatus =
	// Status::InvalidCommand)`).
	if !isOperationalAdminVendorID(req.AdminVendorID) {
		return spec.Errorf(contract.StatusInvalidCommand, "core: AdminVendorId 0x%04X is reserved", req.AdminVendorID)
	}
	return nil
}

// addNOCFailSafeGate is AddNOC's fail-safe gate: an armed fail-safe in
// which no NOC command ran yet. The caller holds nocMu.
func (o *OperationalCredentials) addNOCFailSafeGate(ctx context.Context) error {
	// Matter §11.18.6.8 requires Status::FailsafeRequired when AddNOC is
	// invoked outside an armed FailSafe window. Mirrors chip
	// OperationalCredentialsCluster.cpp:472 at 043d5633, armed for the
	// accessing fabric (failSafeRequired), and matter.js
	// OperationalCredentialsServer.ts:225 at 2fc8945be (#failsafeContext).
	o.mu.RLock()
	nocInvoked := o.pendingFabric != 0
	o.mu.RUnlock()
	if o.failSafeRequired(ctx) {
		return errOpcredsFailsafeRequired
	}
	// A second AddNOC — or one after UpdateNOC — in the same fail-safe
	// context is an IM-level ConstraintError. Mirrors matter.js
	// OperationalCredentialsServer.addNoc (`failsafeContext.fabricIndex !==
	// undefined` → StatusResponseError(ConstraintError)); TC-OPCREDS-3.1
	// step 25.
	if nocInvoked {
		return spec.Errorf(contract.StatusConstraintError, "core: AddNOC illegal after AddNOC/UpdateNOC in same FailSafe context")
	}
	return nil
}

// addNOCValidated is what AddNOC's validation hands its staging: the
// decoded NOC and the fail-safe's trusted root.
type addNOCValidated struct {
	noc     *mattercert.Certificate
	root    []byte
	rootDER []byte
}

// validateAddNOC is AddNOC's validation against the fail-safe's state: its
// trusted root and CSR, the fabric table's capacity and the
// CaseAdminSubject, then the certificates ([OperationalCredentials.verifyAddNOCCert]).
// A rejection answered in band is the NOCResponse; nothing is written.
func (o *OperationalCredentials) validateAddNOC(ctx context.Context, req addNOCRequest) (addNOCValidated, *opcredsdef.NocResponse, error) {
	// Mirrors matter.js 2fc8945be packages/node/src/behaviors/
	// operational-credentials/OperationalCredentialsServer.ts:234-261 and
	// FailsafeContext.ts:240-244 / Fabric.ts:623-633. Guard order: trust
	// root → CSR of this session → CSR not for UpdateNOC → TableFull →
	// CaseAdminSubject → the NOC's public key → the chain. Each failure
	// but the for-UpdateNOC one (an IM ConstraintError) is reported via
	// NOCResponse.StatusCode (in-band) per Matter §11.18.6.7.
	//
	// An administrator may invoke AddNOC over an existing CASE session.
	// matter.js makes no PASE-only check on AddNOC — the only session-related
	// guard would be `csrSessionId !== session.id` (MissingCsr), which the
	// pendingKey == nil branch covers below.
	// Enforce CSR session-ID binding per Matter §11.18.6.8 — reject
	// AddNOC from a session that did not issue the pending CSRRequest.
	// Mirrors matter.js OperationalCredentialsServer.ts:241-246 at 2fc8945be:
	// the csrSessionId of the FailsafeContext is another session's, MissingCsr.
	//
	// chip compares no session here (OperationalCredentialsCluster.cpp:476-478
	// at 043d5633).
	//
	// A CSR is consumed by the session that issued it alone — matter.js
	// compares the ids strictly (OperationalCredentialsServer.ts:241-246 at
	// 2fc8945be). The session is its identity when stamped, else its bridge
	// id ([invokeSessionBinding]); a request that names no session matches
	// only a CSR that named none (a rig without either stamp), and one that
	// names a session matches no CSR that named none.
	addNOCSession := invokeSessionBinding(ctx)

	o.mu.Lock()
	pendingKey := o.pendingCSRKey
	pendingCSRSession := o.pendingCSRSession
	pendingForUpdate := o.pendingCSRForUpdate
	root := o.pendingTrustRoot
	rootDER := o.pendingTrustRootDER
	supportedFabrics := o.supportedFabrics
	o.mu.Unlock()
	if len(root) == 0 {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "no trusted root"), nil
	}
	if pendingKey == nil {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusMissingCsr, "CSR not issued"), nil
	}
	// Session mismatch: the AddNOC session must be the CSR's, strictly —
	// a CSR on one session is consumed from no other, whichever stack
	// holds either.
	if addNOCSession != pendingCSRSession {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusMissingCsr, "no CSRRequest was made under this fail-safe"), nil
	}
	// A CSR issued with IsForUpdateNOC=true must NOT be consumed by AddNOC
	// — that would let a commissioner update an existing fabric's NOC via
	// the add path, skipping the fabric-authentication guard on UpdateNOC.
	// This is an IM-level Status::ConstraintError (0x87), NOT an in-band
	// NOCResponse. Mirrors matter.js
	// OperationalCredentialsServer.ts:248-253 (addNoc raises
	// StatusResponseError("AddNoc is illegal after CsrRequest for UpdateNOC
	// in same failsafe context", Status.ConstraintError)).
	if pendingForUpdate {
		return addNOCValidated{}, nil, spec.Errorf(contract.StatusConstraintError, "core: the CSRRequest of this fail-safe was for UpdateNOC, not for AddNOC")
	}
	// TableFull-Guard before persisting (matter.js
	// OperationalCredentialsServer.ts:255-261), and before the fabric is
	// built (CaseAdminSubject, the certificates). Without this, the store
	// fails the AddFabric INSERT and we'd surface FabricConflict —
	// semantically wrong: the fabric is not in conflict, the table is
	// exhausted.
	//
	// The one read of the table both guards judge: a table that cannot be
	// read fails the command before anything is written, since neither
	// the capacity nor a conflict can be judged (the IM layer answers
	// FAILURE).
	existing, lerr := o.store.ListFabrics(ctx)
	if lerr != nil {
		return addNOCValidated{}, nil, fmt.Errorf("core: AddNOC: list fabrics: %w", lerr)
	}
	if uint8(len(existing)) >= supportedFabrics { //nolint:gosec // ListFabrics returns ≤ supportedFabrics by spec; see #20
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusTableFull,
			fmt.Sprintf("fabric table at capacity (%d/%d)", len(existing), supportedFabrics)), nil
	}
	// Validate CaseAdminSubject BEFORE anything is persisted, and before
	// the certificates (matter.js FailsafeContext.ts:240-244 at 2fc8945be,
	// buildFabric).
	// Mirrors chip OperationalCredentialsCluster.cpp:486-487 at 043d5633:
	//   VerifyOrExit(IsOperationalNodeId(caseAdminSubject) || IsCASEAuthTag(caseAdminSubject),
	//                nocResponse = kInvalidAdminSubject)
	// Operational Node IDs: 0x0000_0000_0000_0001 .. 0xFFFF_FFEF_FFFF_FFFF.
	// CASE Auth Tag (CAT): 0xFFFF_FFFD_0000_0000 .. 0xFFFF_FFFD_FFFF_FFFF
	// with a non-zero version in the low 16 bits.
	// Reserved / group / temporary-local ranges must be rejected to
	// prevent anonymous subjects gaining Administer privilege in the ACL.
	// Rejecting here rather than after AddFabric keeps the fabric table,
	// the identity (including its private key) and the IPK key set out of
	// the store on a subject the bridge is going to refuse anyway — a
	// retry in the same fail-safe window would otherwise hit
	// fabricAlreadyInstalled and answer FabricConflict.
	//
	// The predicate is deliberately the ACL's own [aclIsValidCASESubject]
	// and not chip's looser IsCASEAuthTag: the default ACL entry written
	// below carries this subject, and chip reaches the same rejection one
	// step later, when that entry fails AccessControl::Entry validation
	// (chip src/access/AccessControl.cpp:76-88 IsValidCaseNodeId →
	// GetCASEAuthTagVersion != 0, enforced with IsValidCaseNodeId at AccessControl.cpp:736). A version-0 CAT
	// accepted here would be persisted as an Administer entry that no
	// controller can ever rewrite, because every round-trip of the ACL
	// attribute rejects it.
	if !aclIsValidCASESubject(req.CaseAdminSubject) {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidAdminSubject, "CaseAdminSubject is not a valid operational node ID or CASE auth tag"), nil
	}
	return verifyAddNOCCert(req, pendingKey, root, rootDER, existing)
}

// verifyAddNOCCert is AddNOC's judgement of the certificates: the NOC, its
// key against the fail-safe's, its chain against the trusted root, and
// whether its fabric is installed already.
func verifyAddNOCCert(req addNOCRequest, pendingKey, root, rootDER []byte, existing []store.FabricRecord) (addNOCValidated, *opcredsdef.NocResponse, error) {
	// The NOC is decoded, its CASE Authenticated Tags judged, and its
	// public key compared with the fail-safe's key pair before the chain
	// is verified: a NOC for another key is InvalidPublicKey whatever its
	// chain, unless its CATs already make it InvalidNOC. Mirrors matter.js
	// 2fc8945be packages/protocol/src/fabric/Fabric.ts:623-625
	// (#verifyOperationalCert, `Bytes.areEqual(ellipticCurvePublicKey,
	// this.#keyPair.publicKey)` → PublicKeyError) before :627-633 (the
	// chain), after Noc.fromTlv (:611-614) — a NOC that does not decode is
	// InvalidNOC — and CaseAuthenticatedTag.validateNocTagList (:619-621, a
	// ValidationError → InvalidNOC, OperationalCredentialsServer.ts:185-193).
	noc, err := mattercert.Decode(req.NOCValue)
	if err != nil {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, err.Error()), nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if !noc.IsNOC() {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "not a NOC"), nil
	}
	if err := noc.CheckCASEAuthTags(); err != nil {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, err.Error()), nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if !nocKeyIsPendingKey(noc, pendingKey) {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidPublicKey, "NOC public key does not match pending CSR key"), nil
	}

	// Verify the NOC chain against the pending trust root. The verifier
	// checks:
	//   • cert type (IsNOC / IsICA), validity window, ECDSA signatures,
	//   • chain linkage (ICAC.Issuer == Root.Subject when ICAC present).
	// Mirrors chip FabricTable.cpp:880-882 at 043d5633
	// (ValidateIncomingNOCChain) and matter.js Fabric.ts:627-633
	// (icaCert.verify, nocCert.verify).
	verifier, verr := nocVerifier(rootDER, root)
	if verr != nil {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "trust root invalid: "+verr.Error()), nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if _, verr := verifier.Verify(req.NOCValue, req.ICACValue); verr != nil {
		return addNOCValidated{}, nocVerificationFailure(verr), nil
	}
	if fabricInstalled(existing, noc.Subject.FabricID(), root) {
		return addNOCValidated{}, refuseNOC(opcredsdef.NodeOperationalCertStatusFabricConflict,
			fmt.Sprintf("fabric 0x%016X already commissioned under this root", noc.Subject.FabricID())), nil
	}
	return addNOCValidated{noc: noc, root: root, rootDER: rootDER}, nil, nil
}

// fabricInstalledHook is the host's hook a committed AddNOC calls with
// the installed fabric ([OpcredsConfig].OnFabricInstalled).
type fabricInstalledHook func(ctx context.Context, fabricIndex datatype.FabricIndex, fabricID datatype.FabricID, nodeID datatype.NodeID, rootPublicKey []byte)

// addNOCStaged is what AddNOC's staging hands its commit: the pending row's
// index and record and the default ACL entry it installed.
type addNOCStaged struct {
	idx        datatype.FabricIndex
	rec        store.FabricRecord
	adminEntry store.ACLEntry
}

// stageAddNOC writes the fabric uncommitted: the pending row, the identity,
// the IPK key set, the default ACL entry and the activated key. A failing
// step rolls the row back and answers the NOCResponse.
func (o *OperationalCredentials) stageAddNOC(ctx context.Context, req addNOCRequest, v addNOCValidated) (addNOCStaged, *opcredsdef.NocResponse) {
	noc, root, rootDER := v.noc, v.root, v.rootDER
	rec := store.FabricRecord{
		FabricID:      noc.Subject.FabricID(),
		NodeID:        noc.Subject.NodeID(),
		RootPublicKey: append([]byte(nil), root...),
		RootCert:      append([]byte(nil), rootDER...),
		VendorID:      req.AdminVendorID,
		// Empty unless the host configured one: matter.js's FabricBuilder
		// starts every fabric with label "" (Fabric.ts), and
		// TC-OPCREDS-3.7 reads exactly that after commissioning.
		Label: o.initialFabricLabel,
	}
	o.logger().DebugContext(ctx, "matter.opcreds.addnoc.params",
		slog.String("noc_subject_fabric_id", fmt.Sprintf("0x%016X", noc.Subject.FabricID())),
		slog.String("noc_subject_node_id", fmt.Sprintf("0x%016X", noc.Subject.NodeID())),
		slog.String("admin_vendor_id", fmt.Sprintf("0x%04X", req.AdminVendorID)),
		slog.String("case_admin_subject", fmt.Sprintf("0x%016X", req.CaseAdminSubject)),
		slog.Int("ipk_len", len(req.IPKValue)),
		slog.Int("noc_bytes", len(req.NOCValue)),
		slog.Int("icac_bytes", len(req.ICACValue)))
	// CompressedID = HKDF-SHA256(IKM=rootPubKey[1:], salt=fabricID-BE,
	// info="CompressedFabric", L=8) per Matter §4.3.2.2. Computed
	// here so the post-AddNOC mDNS announce can stamp the right
	// instance name.
	if cid, derr := computeCompressedFabricID(rec.RootPublicKey, rec.FabricID); derr == nil {
		copy(rec.CompressedID[:], cid)
	}
	// The row is inserted pending: it is the record that what follows is
	// uncommitted, so the fail-safe's end, or a start after a crash,
	// rolls it back with everything it owns. Every step that fails after it
	// ends in that rollback.
	rec.Pending = store.FabricPendingAdd
	idx, err := o.store.AddFabric(ctx, rec, o.held()...)
	if errors.Is(err, store.ErrFabricExhausted) {
		return addNOCStaged{}, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusTableFull, "no fabric index is free", err)
	}
	if err != nil {
		return addNOCStaged{}, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusFabricConflict, "the fabric could not be stored", err)
	}
	staged := false
	defer func() {
		if !staged { // refused, or the store or the keystore panicked
			o.rollbackFailedNOC(ctx, idx, store.FabricPendingAdd)
		}
	}()

	identity := store.IdentityRecord{
		FabricIndex: idx,
		NOC:         append([]byte(nil), req.NOCValue...),
		ICAC:        append([]byte(nil), req.ICACValue...),
		PrivateKey:  o.storedKey(),
		IPK:         append([]byte(nil), req.IPKValue...),
	}
	if err := o.store.UpsertIdentity(ctx, identity); err != nil {
		return addNOCStaged{}, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "the fabric's identity could not be stored", err)
	}

	// Install the IPK as epoch key in GroupKeyManagement KeySetID=0 per
	// Matter §11.18.6.8. chip OperationalCredentialsCluster.cpp:517-529 at
	// 043d5633 writes via groupDataProvider.SetKeySet(newFabricIndex, compressed_fabric_id,
	// keyset{id=0, policy=TrustFirst, num_keys=1, epoch_keys[0].start=0, key=ipk}).
	// matter.js 2fc8945be keeps the IPK on the fabric (FailsafeContext.ts:257,
	// setIdentityProtectionKey) and no key set 0 in its GroupKeyManagement
	// state (GroupKeyManagementServer.ts:781-785; keySetReadAllIndices
	// prepends 0, :600); we match the chip behaviour to populate the
	// GroupKeyManagement table so KeySetReadAllIndices correctly advertises the
	// IPK slot.
	ipkRec := store.GroupKeySet{
		FabricIndex:    idx,
		GroupKeySetID:  0, // kIdentityProtectionKeySetId
		SecurityPolicy: store.SecurityPolicyTrustFirst,
		EpochKey0:      append([]byte(nil), req.IPKValue...),
		EpochStart0:    0, // sentinel: IPK epoch start is 0 per Matter §11.18.6.8
	}
	if err := o.store.UpsertGroupKeySet(ctx, ipkRec); err != nil {
		// Follows connectedhomeip
		// src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp:528-529
		// and OperationalCredentialsCluster.cpp:572-584 at 043d5633: a failed write of the IPK key set fails
		// AddNOC, and the pending operational certificates, the fabric's group
		// keys and its ACL entries are reverted; the trusted root stays. matter.js
		// keeps the IPK in the fabric
		// (packages/protocol/src/common/FailsafeContext.ts:255-260 at 2fc8945be)
		// and deletes the new fabric when a later step of addNoc throws
		// (OperationalCredentialsServer.ts:301-306).
		//
		// The pending row goes with everything it owns, and the answer is
		// the NOCResponse the store failures around this step give.
		return addNOCStaged{}, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "the fabric's IPK could not be stored", err)
	}

	// Per Matter Core §11.18.6.8 the AddNOC implementation must
	// install a default Access Control entry granting the
	// CaseAdminSubject Administer privilege on every cluster of every
	// endpoint. Without it the freshly-paired controller's first read of
	// AccessControl.acl is refused, although the handshake completed cleanly.
	defaultACL := []store.ACLEntry{{
		FabricIndex: idx,
		Privilege:   datatype.PrivilegeAdminister,
		AuthMode:    datatype.AuthModeCASE,
		Subjects:    []uint64{req.CaseAdminSubject},
		Targets:     nil, // nil ⇒ all clusters / endpoints / device-types
		Position:    0,
	}}
	if err := o.store.ReplaceACL(ctx, idx, defaultACL); err != nil {
		return addNOCStaged{}, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "the administrator's ACL entry could not be stored", err)
	}

	// The key signs for the fabric from here, before it is committed:
	// connectedhomeip activates it for AddNOC and UpdateNOC, too, so that
	// CASE has it before permanent storage does
	// (OperationalKeystore.h:87-88, FabricTable.cpp:900 at 043d5633).
	// It is the last step that can fail, so a failure before it leaves the
	// key pending and unbound for a retry in this fail-safe.
	if refused := o.activateKey(ctx, idx, noc.PublicKey); refused != nil {
		return addNOCStaged{}, refused
	}
	staged = true
	return addNOCStaged{idx: idx, rec: rec, adminEntry: defaultACL[0]}, nil
}

// commitAddNOC makes the staged fabric the fail-safe context's subject,
// re-arms the fail-safe onto it and advances the DataVersion; it returns
// the fabric-installed hook to notify.
func (o *OperationalCredentials) commitAddNOC(idx datatype.FabricIndex) fabricInstalledHook {
	o.mu.Lock()
	// The fail-safe context's subject: the row CommissioningComplete
	// commits. It also marks that a NOC command was invoked, so a
	// subsequent AddTrustedRootCertificate, CSRRequest, AddNOC or
	// UpdateNOC in the same FailSafe window is rejected with
	// CONSTRAINT_ERROR.
	o.pendingFabric = idx
	o.pendingCSR, o.pendingCSRKey = nil, nil
	o.pendingTrustRoot = nil
	o.pendingTrustRootDER = nil
	o.pendingCSRNonce = nil
	o.pendingCSRForUpdate = false
	o.currentFabric = idx
	hook := o.onFabricInstalled
	o.mu.Unlock()

	// Re-arm the fail-safe onto the fabric just installed, before anything
	// else observes the new state (Matter §11.18.6.8). This is what lets
	// CommissioningComplete's ownership check be plain equality: the window
	// was armed over PASE as fabric 0, and from here it belongs to this
	// fabric and to no other.
	o.failSafe.SetCurrentFabric(idx)

	// Bump DataVersion after successful AddNOC — fabric list changed.
	// Must happen AFTER all store writes succeed (AddFabric + UpsertIdentity + ReplaceACL).
	o.dataVersion.Bump()
	return hook
}

// notifyAddNOC tells the host of the installed fabric and moves the PASE
// session the AddNOC arrived on onto it.
func (o *OperationalCredentials) notifyAddNOC(ctx context.Context, s addNOCStaged, hook fabricInstalledHook) {
	idx, rec := s.idx, s.rec
	if hook != nil {
		hook(ctx, idx, rec.FabricID, rec.NodeID, rec.RootPublicKey)
	}

	// The PASE session the AddNOC arrived on moves onto the fabric it
	// installed, so the commands that follow on it have that fabric as
	// their accessing fabric — the server calls the session's owner
	// through the command's context (contract.CommissioningSession), which
	// leaves a CASE session as it is. Without it a CommissioningComplete
	// sent over PASE after AddNOC was refused by the fabric-scoped access
	// gate (UnsupportedAccess) instead of reaching GeneralCommissioning,
	// which answers InvalidAuthentication (TC-CGEN-2.4). matter.js
	// OperationalCredentialsServer.addNoc sets `session.fabric = fabric`
	// for a PASE session, chip calls SecureSession::AdoptFabricIndex.
	if sess := contract.CommissioningSessionFromContext(ctx); sess != nil {
		if err := sess.AdoptFabric(idx); err != nil {
			o.logger().WarnContext(ctx, "matter.opcreds.addnoc.adopt_refused",
				slog.Int("fabric_index", int(idx)), slog.Any("err", err))
		}
	}
}

// nocKeyIsPendingKey reports whether the NOC's subject public key is the
// fail-safe's pending key pair's, compared as the raw uncompressed point
// matter.js compares (Fabric.ts:623, Bytes.areEqual).
func nocKeyIsPendingKey(noc *mattercert.Certificate, pendingKey []byte) bool {
	return len(pendingKey) > 0 && bytes.Equal(noc.PublicKey, pendingKey)
}

// storedKey is what the identity row of an AddNOC or UpdateNOC stores as
// its key: the default keystore's pending key (the row is its storage),
// empty under a host keystore, which keeps the key itself.
func (o *OperationalCredentials) storedKey() []byte {
	if o.storeKeys != nil {
		if k := o.storeKeys.storedKey(); k != nil {
			return k
		}
	}
	return []byte{}
}

// activateKey activates the fail-safe's pending key for fabricIndex with
// the NOC's public key ([contract.OperationalKeystore].Activate). A refusal
// is the NOCResponse connectedhomeip's ConvertToNOCResponseStatus gives the
// keystore's error
// (src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp:133-177
// at 043d5633): InvalidPublicKey for a key that is not the pending one,
// MissingCsr for an incorrect state, InvalidFabricIndex for a fabric
// without a fitting key, InvalidNOC for any other.
func (o *OperationalCredentials) activateKey(ctx context.Context, fabricIndex datatype.FabricIndex, nocPublicKey []byte) (refused *opcredsdef.NocResponse) {
	err := o.keystore.Activate(ctx, fabricIndex, nocPublicKey)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, contract.ErrKeystorePublicKey):
		return o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidPublicKey, "operational keystore: the NOC's key is not the pending one", err)
	case errors.Is(err, contract.ErrKeystoreState):
		return o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusMissingCsr, "operational keystore: incorrect state", err)
	case errors.Is(err, contract.ErrKeystoreFabric):
		return o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, "operational keystore: no key for this fabric", err)
	default:
		return o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "operational keystore: the key could not be activated", err)
	}
}

// fabricInstalled reports whether a fabric of fabrics already uses the
// (fabricID, root public key) identity pair. A fabric is identified by
// exactly this pair; AddNOC must reject a duplicate install with
// FabricConflict BEFORE the store INSERT. Mirrors matter.js
// FailsafeContext.ts:247-253 — the builder's globalId (hash over fabricId +
// root public key) checked against the installed set →
// MatterFabricConflictError.
func fabricInstalled(fabrics []store.FabricRecord, fabricID datatype.FabricID, rootPub []byte) bool {
	for i := range fabrics {
		if fabrics[i].FabricID == fabricID && bytes.Equal(fabrics[i].RootPublicKey, rootPub) {
			return true
		}
	}
	return false
}

// nocVerifier is the verifier of a NOC chain under the trust root: built
// from the root certificate when it is held, so a root-signed NOC's
// authorityKeyIdentifier is checked against the root's
// subjectKeyIdentifier (matter.js Noc.ts:174-188 at 2fc8945be); from the
// root's public key alone for a legacy fabric row without the certificate.
func nocVerifier(rcac, rootPublicKey []byte) (*mattercert.Verifier, error) {
	if len(rcac) > 0 {
		return mattercert.NewVerifierFromRCAC(rcac)
	}
	return mattercert.NewVerifier(rootPublicKey)
}

// validateUpdateNOCCert verifies an UpdateNOC certificate against the
// fabric's stored trust root and the pending CSR key pair. Returns the
// decoded NOC on success, or a non-nil rejection NOCResponse. The checks
// run in matter.js's order, as AddNOC's: decode, the public key, the
// chain, the fabric id — a request that fails more than one gets the
// status of the first. Mirrors matter.js 2fc8945be
// packages/protocol/src/common/FailsafeContext.ts:220-226
// (buildUpdatedFabric) → packages/protocol/src/fabric/Fabric.ts:588-594
// (updateOperationalCert: #verifyOperationalCert, then the fabric id):
//
//   - The NOC is decoded (Fabric.ts:611-614, Noc.fromTlv); one that does
//     not decode, or is no NOC, is InvalidNOC.
//   - Its CASE Authenticated Tags meet the NOC rules
//     ([mattercert.Certificate.CheckCASEAuthTags]; Fabric.ts:619-621,
//     validateNocTagList → ValidationError → InvalidNOC); else InvalidNOC.
//   - The NOC must certify the public key of the pending CSR key pair
//     — anything else is a certificate for a key we do not hold, whatever
//     its chain. Fabric.ts:623-625 (`Bytes.areEqual(ellipticCurvePublicKey,
//     this.#keyPair.publicKey)` → PublicKeyError → InvalidPublicKey);
//     chip compares it after the chain (FabricTable.cpp:880, :890), and
//     matter.js decides.
//   - Chain verification runs against the fabric's STORED root — there
//     is no AddTrustedRootCertificate on the update path (Fabric.ts:627-633,
//     icaCert.verify, nocCert.verify; chip FabricTable.cpp:854-882,
//     fabricIdToValidate from the existing fabric fed into
//     ValidateIncomingNOCChain). A non-operational node id is
//     InvalidNodeOpId, every other failure InvalidNOC.
//   - UpdateNOC shall not move the fabric to a different FabricID
//     (Matter §11.18.6.9; Fabric.ts:590-594, CertificateError → InvalidNOC).
func (o *OperationalCredentials) validateUpdateNOCCert(ctx context.Context, fab store.FabricRecord, pendingKey, nocValue, icacValue []byte) (*mattercert.Certificate, *opcredsdef.NocResponse) {
	noc, derr := mattercert.Decode(nocValue)
	if derr != nil {
		return nil, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, derr.Error())
	}
	if !noc.IsNOC() {
		return nil, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "not a NOC")
	}
	if err := noc.CheckCASEAuthTags(); err != nil {
		return nil, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, err.Error())
	}
	if !nocKeyIsPendingKey(noc, pendingKey) {
		return nil, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidPublicKey, "NOC public key does not match pending CSR key")
	}
	verifier, verr := nocVerifier(fab.RootCert, fab.RootPublicKey)
	if verr != nil {
		return nil, o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "the fabric's stored trust root is invalid", verr)
	}
	if _, verr := verifier.Verify(nocValue, icacValue); verr != nil {
		return nil, nocVerificationFailure(verr)
	}
	if noc.Subject.FabricID() != fab.FabricID {
		return nil, refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "NOC FabricID does not match fabric")
	}
	return noc, nil
}

func (o *OperationalCredentials) handleUpdateNOC(ctx context.Context, fields any) (any, error) { //nolint:funlen // matter.js updateNoc's validation sequence, step by step
	req, ok := updateNOCRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: UpdateNOCRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	// From the fail-safe check to the write, one with the commit and the
	// rollback (nocMu); the settled rollbacks are reported after it is
	// released, as in AddNOC.
	var settledAdded, settledUpdated []store.FabricRecord
	o.nocMu.Lock()
	defer func() {
		o.nocMu.Unlock()
		o.reportRolledBack(ctx, settledAdded, settledUpdated)
	}()
	// Matter §11.18.6.9 requires Status::FailsafeRequired when UpdateNOC is
	// invoked outside an armed FailSafe window. Mirrors chip
	// OperationalCredentialsCluster.cpp:640 at 043d5633 (HandleUpdateNOC).
	failSafe := o.failSafe
	o.mu.RLock()
	pendingKey := o.pendingCSRKey
	pendingForUpdate := o.pendingCSRForUpdate
	nocInvoked := o.pendingFabric != 0
	rootSet := o.pendingTrustRoot != nil
	o.mu.RUnlock()
	// chip OperationalCredentialsCluster.cpp:640 at 043d5633 is
	// unconditional.
	if _, armed := failSafe.FailSafeFabric(); !armed {
		return nil, errOpcredsFailsafeRequired
	}
	// matter.js updateNoc: `timedOp.fabricIndex !== undefined` →
	// ConstraintError, ahead of every other check.
	if nocInvoked {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: UpdateNOC illegal after AddNOC/UpdateNOC in same FailSafe context")
	}
	// As AddNOC: a row an earlier rollback could not land goes first, so
	// the fabric this update reads is the restored one.
	settledAdded, settledUpdated, _ = o.rollbackPendingLocked(ctx)
	if pendingKey == nil {
		return *refuseNOC(opcredsdef.NodeOperationalCertStatusMissingCsr, "CSR not issued"), nil
	}
	// UpdateNOC requires the pending CSR was issued with IsForUpdateNOC=true.
	// Otherwise the CSR belongs to AddNOC and must not be consumed here. The
	// pendingKey==nil "no CSR at all" case is handled above (in-band MissingCsr,
	// matter.js forUpdateNoc===undefined); reaching here with pendingKey!=nil and
	// !pendingForUpdate means a CSR was issued for AddNOC (forUpdateNoc===false),
	// which is an IM-level Status::ConstraintError (0x87). Mirrors matter.js
	// OperationalCredentialsServer.ts:331-336 (updateNoc raises
	// StatusResponseError("UpdateNoc is illegal after CsrRequest for AddNOC in
	// same failsafe context", Status.ConstraintError)).
	if !pendingForUpdate {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: the CSRRequest of this fail-safe was for AddNOC, not for UpdateNOC")
	}
	// A root added in this fail-safe (AddTrustedRootCertificate) belongs
	// to an AddNOC: in-band MissingCsr, matter.js's certification
	// work-around for what should be a ConstraintError. Mirrors matter.js
	// OperationalCredentialsServer.ts:338-346 (`timedOp.rootCertSet`).
	if rootSet {
		return *refuseNOC(opcredsdef.NodeOperationalCertStatusMissingCsr, "AddTrustedRootCertificate was invoked in this FailSafe context"), nil
	}
	// The session must belong to the fabric the fail-safe was armed for:
	// another fabric's window (or one armed over PASE) answers
	// ConstraintError. Mirrors matter.js
	// OperationalCredentialsServer.ts:356-361
	// (`session.associatedFabric.fabricIndex !==
	// timedOp.associatedFabric?.fabricIndex`).
	sessionFabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if armedFabric, _ := failSafe.FailSafeFabric(); armedFabric != sessionFabric {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: UpdateNOC: session fabric %d does not match the FailSafe context's fabric %d", sessionFabric, armedFabric)
	}
	// UpdateNOC is fabric-scoped (Matter §11.18.6.9 — the NOC update
	// shall target the fabric of the invoking session). Read the
	// FabricIndex from the IM context, NOT a globally stamped
	// currentFabric (only ever set on a successful AddNOC). Mirrors
	// matter.js OperationalCredentialsServer.ts:356 (updateNoc), which
	// reads `session.associatedFabric.fabricIndex`.
	// A request without an accessing fabric is refused, as
	// SetVIDVerificationStatement refuses it: no server-wide fabric stands
	// in for the request's. The IM gate refuses such a request before the
	// server; this is the answer on a direct call.
	idx, _ := contract.SubjectOf(ctx).AccessingFabric()
	if idx == 0 {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: UpdateNOC needs an accessing fabric")
	}
	// Validate the new NOC before persisting anything. UpdateNOC has no
	// AddTrustedRootCertificate step — the trust anchor is the fabric's
	// STORED root, so the chain must verify against it.
	fab, err := o.store.GetFabric(ctx, idx)
	if err != nil {
		return opcredsFabricReadFailure("UpdateNOC", idx, err, store.ErrFabricNotFound)
	}
	noc, rejected := o.validateUpdateNOCCert(ctx, fab, pendingKey, req.NOCValue, req.ICACValue)
	if rejected != nil {
		return *rejected, nil
	}
	// The fabric must hold an identity to update (its IPK stays: the
	// store's UpdateFabricCredentials keeps it).
	if _, err := o.store.GetIdentity(ctx, idx); err != nil {
		return opcredsFabricReadFailure("UpdateNOC", idx, err, store.ErrIdentityNotFound)
	}
	// One atomic write: the new NOC, ICAC, key and node id, and the row
	// marked pending with the values it replaced, so nothing half-applied
	// can exist — the fail-safe's end or a start rolls the whole update
	// back, CommissioningComplete commits the whole of it. The vendor id and
	// VID verification data are not part of the write — the store keeps them
	// as the row holds them when it lands, so a SetVIDVerificationStatement
	// between the read above and this write is not overwritten with the
	// values read; what one writes inside this fail-safe belongs to the
	// pending update and leaves with its rollback (TC-OPCREDS-3.8 step 24).
	// matter.js restores the old fabric when a step after the replace throws
	// (OperationalCredentialsServer.ts:363-388 at 2fc8945be); here only the
	// keystore's activation follows the one write, and its refusal rolls the
	// write back.
	if err := o.store.UpdateFabricCredentials(ctx, idx, store.FabricCredentials{
		NOC:        append([]byte(nil), req.NOCValue...),
		ICAC:       append([]byte(nil), req.ICACValue...),
		PrivateKey: o.storedKey(),
		NodeID:     noc.Subject.NodeID(),
	}); err != nil {
		return *o.failNOC(ctx, opcredsdef.NodeOperationalCertStatusInvalidNoc, "the fabric's credentials could not be stored", err), nil
	}
	// The new key signs for the fabric from here, as after AddNOC
	// (OperationalKeystore.h:87-88): after the write, so a keystore that
	// refuses it leaves nothing — the write is rolled back unannounced —
	// and a write that fails leaves the key pending for a retry.
	activated := false
	defer func() {
		if !activated { // refused, or the keystore panicked
			o.rollbackFailedNOC(ctx, idx, store.FabricPendingUpdate)
		}
	}()
	if refused := o.activateKey(ctx, idx, noc.PublicKey); refused != nil {
		return *refused, nil
	}
	activated = true
	// Track a NodeID change on the operational mDNS instance. The old
	// <compressedID>-<oldNodeID> record must be withdrawn explicitly — a
	// republish alone leaves it answering until TTL. Mirrors matter.js
	// Fabric.ts:611-614, :645 (nodeId lifted from the new NOC) +
	// DeviceAdvertiser.ts:87-114 at 2fc8945be (close the fabric's
	// advertisement when nodeId changed, then re-advertise).
	if noc.Subject.NodeID() != fab.NodeID {
		o.mu.RLock()
		withdraw := o.onFabricWithdraw
		o.mu.RUnlock()
		if withdraw != nil {
			withdraw(ctx, fab.CompressedID, fab.NodeID)
		}
	}
	o.mu.Lock()
	// The fail-safe context's subject, and the mark that a NOC command
	// was invoked in this FailSafe window.
	o.pendingFabric = idx
	o.pendingCSR, o.pendingCSRKey = nil, nil
	o.pendingCSRForUpdate = false
	o.mu.Unlock()
	// Bump DataVersion after successful UpdateNOC — fabric list changed.
	o.dataVersion.Bump()
	// Abort all CASE sessions for the updated fabric (except the invoking
	// one). The commissioner must re-CASE with the new NOC. Mirrors chip
	// OperationalCredentialsCluster.cpp:689 at 043d5633
	// (AbortAllOtherCommunicationOnFabric) and matter.js Fabric.replaced
	// (packages/protocol/src/fabric/Fabric.ts:441-448 at 2fc8945be). No
	// callback is registered in test environments and bridge setups that
	// handle session cleanup elsewhere.
	o.fabricUpdated.emit(ctx, o.logger(), "fabric_updated", idx)
	return acceptNOC(idx), nil
}

func (o *OperationalCredentials) handleUpdateFabricLabel(ctx context.Context, fields any) (any, error) {
	req, ok := updateFabricLabelRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: UpdateFabricLabelRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.Label) > 32 {
		// Label carries "max 32" in the model and matter.js's request
		// validation refuses a longer one with ConstraintError before the
		// handler runs. Mirrors matter.js 2fc8945be
		// packages/model/src/standard/elements/operational-credentials.element.ts:124
		// and packages/protocol/src/action/server/CommandInvokeResponse.ts:490-492
		// (requestTlv.validate; ValidationError's status,
		// packages/types/src/common/ValidationError.ts:16-22).
		// connectedhomeip 6170af84 answers InvalidCommand here under a TODO
		// that names ConstraintError (OperationalCredentialsCluster.cpp:711-717).
		return nil, spec.Errorf(contract.StatusConstraintError, "UpdateFabricLabel: label exceeds 32 UTF-8 bytes")
	}
	// Fabric-scoped command (Matter §11.18.6.11): shall target the
	// fabric of the session that issued the Invoke, NOT a globally
	// stamped `currentFabric` (which is only ever set on a successful
	// AddNOC and on ACL writes — zero on every other CASE session
	// touching this cluster). Mirrors matter.js
	// OperationalCredentialsServer.ts:391-395 (updateFabricLabel), where
	// the FabricIndex is read from `session.associatedFabric`.
	//
	// Strict controllers invoke UpdateFabricLabel right after CASE
	// re-connect with the human-set hub label. The pre-fix path
	// returned NodeOperationalCertStatusInvalidFabricIndex ("no current fabric") on
	// every retry — the controller kept retransmitting the same
	// Invoke at the MRP retry cadence because the bridge never
	// confirmed the label-write with StatusCode=OK.
	//
	// A request without an accessing fabric is refused with
	// UnsupportedAccess: no server-wide fabric stands in for it.
	idx, _ := contract.SubjectOf(ctx).AccessingFabric()
	o.logger().DebugContext(ctx, "matter.opcreds.update_fabric_label",
		slog.Int("fabric_index", int(idx)),
		slog.String("label", req.Label))
	if idx == 0 {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: UpdateFabricLabel needs an accessing fabric")
	}
	resp, relabelled, err := o.relabel(ctx, idx, req.Label)
	// The fabric changed: matter.js Fabric.setLabel persists it and the
	// node reports an "updated" fabric (Fabric.ts:193-204 and
	// OperationalCredentialsServer.ts:405 at 2fc8945be;
	// FabricManager.ts:265-275 at 2fc8945be). The hook runs after nocMu is
	// released.
	if relabelled {
		o.notifyFabricChanged(ctx, idx)
	}
	return resp, err
}

// relabel is UpdateFabricLabel's LabelConflict check and its write, as one
// step under nocMu: of two fabrics relabelled to one label at once, the
// second sees the first one's label and is answered LabelConflict.
// matter.js does the find and setLabel in one handler
// (OperationalCredentialsServer.ts:396-405 at 2fc8945be). relabelled
// reports a label that changed.
func (o *OperationalCredentials) relabel(ctx context.Context, idx datatype.FabricIndex, label string) (resp any, relabelled bool, err error) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	// A label another fabric on this node already carries — the empty
	// label every fabric starts with included — is answered LabelConflict.
	// Mirrors matter.js 2fc8945be packages/node/src/behaviors/
	// operational-credentials/OperationalCredentialsServer.ts:397-403
	// (`fabrics.find(f => f.label === label && f.fabricIndex !==
	// currentFabricIndex)`, no exception for ""); connectedhomeip 043d5633
	// OperationalCredentialsCluster.cpp:719-726 compares the same way.
	// A list the store cannot read is the command's FAILURE: the check is
	// not skipped, so no conflicting label is written past it. FAILURE is
	// the command's status, whatever the store's error carries:
	// storeFailure keeps a host status in it from the wire.
	fabrics, err := o.store.ListFabrics(ctx)
	if err != nil {
		return nil, false, spec.Errorf(contract.StatusFailure, "core: UpdateFabricLabel: the fabric list: %w", storeFailure(err))
	}
	for i := range fabrics {
		f := &fabrics[i]
		if f.FabricIndex != idx && f.Label == label {
			return *refuseNOC(opcredsdef.NodeOperationalCertStatusLabelConflict,
				fmt.Sprintf("label %q already used by fabric %d", label, f.FabricIndex)), false, nil
		}
	}
	// matter.js Fabric.setLabel persists, and so reports, only a label
	// that changed (Fabric.ts:199-201 at 2fc8945be).
	prev, prevErr := o.store.GetFabric(ctx, idx)
	relabelled = prevErr != nil || prev.Label != label
	if err := o.store.UpdateFabricLabel(ctx, idx, label); err != nil {
		resp, err := opcredsFabricReadFailure("UpdateFabricLabel", idx, err, store.ErrFabricNotFound)
		return resp, false, err
	}
	if relabelled {
		o.dataVersion.Bump()
	}
	return acceptNOC(idx), relabelled, nil
}

// opcredsFabricReadFailure answers a store error on the accessing fabric:
// NOCResponse InvalidFabricIndex only when the store does not hold what
// was asked for (notFound), any other error — the fabric exists, the
// store failed — the command's FAILURE, as handleRemoveFabric answers it.
// FAILURE is the command's status, whatever the store's error carries:
// storeFailure keeps a host status in it from the wire.
func opcredsFabricReadFailure(cmd string, idx datatype.FabricIndex, err, notFound error) (any, error) {
	if !errors.Is(err, notFound) {
		return nil, spec.Errorf(contract.StatusFailure, "core: %s on fabric %d: %w", cmd, idx, storeFailure(err))
	}
	return *refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, fmt.Sprintf("fabric %d is not installed", idx)), nil
}

func (o *OperationalCredentials) handleRemoveFabric(ctx context.Context, fields any) (any, error) {
	req, ok := removeFabricRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: RemoveFabricRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if err := o.RemoveFabric(ctx, req.FabricIndex); err != nil {
		// matter.js answers InvalidFabricIndex for a fabric it does not
		// hold (OperationalCredentialsServer.ts:413-420). Any other error —
		// the store could not remove a fabric it holds — is the command's
		// FAILURE: the fabric exists, and the controller may retry. FAILURE
		// whatever the store's error carries: storeFailure keeps a host status
		// in it from the wire.
		if !errors.Is(err, store.ErrFabricNotFound) {
			return nil, spec.Errorf(contract.StatusFailure, "core: RemoveFabric %d: %w", req.FabricIndex, storeFailure(err))
		}
		return *refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, fmt.Sprintf("fabric %d is not installed", req.FabricIndex)), nil
	}
	return acceptNOC(req.FabricIndex), nil
}

// RemoveFabric removes fabricIndex as the RemoveFabric command does, for a
// host surface that has no commissioner behind it — a revoke, a factory
// reset: the persisted rows, this cluster's own consequences
// ([OperationalCredentials.NotifyFabricRemoved]) and every hook the wire
// command fires, in its order — the fabric-removed hook, the mDNS
// withdraw of the fabric's operational instance, the re-announce of the
// remaining set. matter.js reaches the same path from the host through
// Fabric.leave() (packages/protocol/src/fabric/Fabric.ts:456-466 at
// 2fc8945be), the call the command itself makes
// (OperationalCredentialsServer.ts:426):
// the fabric's sessions close with their subscriptions, and the
// FabricManager's deleting / deleted events fan out to every
// fabric-scoped holder. A fabric the store does not hold is
// store.ErrFabricNotFound. A store that fails although it removed the row has removed
// the fabric: the removal is finished as any other.
func (o *OperationalCredentials) RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	// Snapshot the doomed fabric's operational identity BEFORE the row
	// is gone — the mDNS withdraw below needs (compressedID, nodeID) to
	// name the stale <compressedID>-<nodeID> instance, and after
	// RemoveFabric there is nothing left to compute it from.
	removedFab, gerr := o.store.GetFabric(ctx, fabricIndex)
	if gerr == nil {
		// The fabric leaves before its rows go: the Leave event and the
		// flush of its subscriptions run while the store still holds the
		// fabric and its ACL (Fabric.leave, Fabric.ts:456-466 at 2fc8945be:
		// the leaving event, the sessions' closeSubscriptions(true), then
		// delete). An index the store does not hold leaves nothing.
		o.fabricLeaving.emit(ctx, o.logger(), "fabric_leaving", fabricIndex)
	} else if fab, ok := o.unsettledRemoval(fabricIndex); ok {
		removedFab, gerr = fab, nil // its leaving was told by the removal that failed
	}
	if err := o.removeFabricRow(ctx, fabricIndex, removedFab, errors.Is(gerr, store.ErrFabricNotFound)); err != nil {
		if gerr == nil {
			// The leaving hook ran: the Leave event is out and the fabric's
			// subscriptions are flushed, yet the fabric, its sessions and its
			// ACL stay. That cannot be taken back; it is said, and the caller
			// (the host, or the controller through the command's answer) may
			// retry.
			o.logger().ErrorContext(ctx, "matter.opcreds.remove_fabric.store_failed",
				slog.Int("fabric_index", int(fabricIndex)),
				slog.Any("err", err))
			o.tellFabricStays(fabricIndex)
		}
		return err
	}
	// removeFabricRow holds the index: no AddNOC takes it before what
	// follows here has run, a hook that panics included.
	defer o.releaseIndex(fabricIndex)

	// Explicit in-memory cleanup for the removed fabric. FK CASCADE has
	// already wiped the DB rows (matter_node_identities, matter_group_keys,
	// matter_group_key_map, matter_acl_entries). Clear any pending
	// commissioning state that belongs to this fabric so a subsequent pair
	// attempt does not reuse stale CSR / trust-root state. matter.js drops
	// the fabric and clears its storage in FabricManager.ts:291-302 at
	// 2fc8945be (#handleFabricDeleted).
	// Also bumps DataVersion — see [OperationalCredentials.NotifyFabricRemoved],
	// which every fabric-removal surface (this wire command, REST revoke,
	// factory reset) runs so none of them skip a consequence the others apply.
	// The change notification is owed whoever asked for the removal: a
	// host's revoke has no invoke path that would report Fabrics and
	// CommissionedFabrics for it. nocMu is released here (removeFabricRow), as
	// the lock rule asks of a removal's report.
	o.notifyFabricRemoved(fabricIndex)
	o.notifyChanged(ctx)

	o.mu.Lock()
	withdrawHook := o.onFabricWithdraw
	o.mu.Unlock()

	// Fires AFTER fabric persistence is gone but BEFORE we return
	// NOCResponse to the controller. The node facade registers the first
	// callback (node.observedFabricRemoved) to evict the operational
	// sessions, subscriptions and resumption records bound to the removed
	// fabric — without the eviction stale state survives the fabric's
	// death and a subsequent pair retry collides on session-id 1. A later
	// callback's panic is contained and does not stop it.
	// matter.js closes a deleted fabric's sessions in Fabric.ts:487-491
	// (#delete) and drops its resumption records on the deleting event
	// (SessionManager.ts:318 at 2fc8945be).
	o.fabricRemoved.emit(ctx, o.logger(), "fabric_removed", fabricIndex)
	if withdrawHook != nil && gerr == nil {
		// Withdraw the removed fabric's operational _matter._tcp
		// instance; the stale <compressedID>-<nodeID> record would
		// otherwise keep answering until its TTL and commissioners
		// resolve an identity that no longer exists. Mirrors matter.js
		// DeviceAdvertiser.ts:116-118 at 2fc8945be (fabrics.events.deleting
		// → Advertisement.cancelAll); matter.js republishes no other
		// fabric on a removal, and neither does this server (the
		// remaining fabrics' records are untouched).
		withdrawHook(ctx, removedFab.CompressedID, removedFab.NodeID)
	}
	return nil
}

func (o *OperationalCredentials) handleAddTrustedRootCertificate(ctx context.Context, fields any) (any, error) {
	req, ok := addTrustedRootCertificateRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: AddTrustedRootCertificateRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	// Matter §11.18.6.13 requires Status::FailsafeRequired when the cluster
	// command is invoked outside an armed FailSafe window. Mirrors chip
	// OperationalCredentialsCluster.cpp:760 at 043d5633
	// (HandleAddTrustedRootCertificate), armed for the accessing fabric
	// (failSafeRequired).
	//
	// From the fail-safe check to the store of the root, one with the NOC
	// commands, the commit and the rollback (nocMu), as CSRRequest: a
	// fail-safe that ends in between rolls back after the root is stored
	// and clears it, and a second command sees the first one's root.
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	if o.failSafeRequired(ctx) {
		return nil, errOpcredsFailsafeRequired
	}
	// Guards per Matter §11.18.6.13:
	//
	//   (a) pendingTrustRoot != nil → the root was already set for this
	//       FailSafe window; a second call is a CONSTRAINT_ERROR. Mirrors
	//       matter.js OperationalCredentialsServer.ts:442-447
	//       `if (failsafeContext.rootCertSet) throw ConstraintError` and
	//       chip HandleAddTrustedRootCertificate
	//       `VerifyOrExit(!failsafeContext.AddTrustedRootCertHasBeenInvoked(),
	//       ConstraintError)`.
	//
	//   (b) pendingFabric != 0 → AddNOC or UpdateNOC was already called in
	//       this FailSafe window; adding a different root afterwards is
	//       illegal. Mirrors chip
	//       `VerifyOrExit(!failsafeContext.NocCommandHasBeenInvoked(),
	//       ConstraintError)` and matter.js
	//       `if (failsafeContext.fabricIndex !== undefined) throw ConstraintError`.
	o.mu.RLock()
	dupRoot := o.pendingTrustRoot != nil
	nocInvoked := o.pendingFabric != 0
	o.mu.RUnlock()
	if dupRoot {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: AddTrustedRootCertificate: constraint error: root already set for this FailSafe window")
	}
	if nocInvoked {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: AddTrustedRootCertificate: constraint error: NOC command already invoked in this FailSafe window")
	}

	root, err := mattercert.Decode(req.RootCACertificate)
	if err != nil {
		return nil, fmt.Errorf("%w: decode root: %w", errOpcredsInvalidArg, err)
	}
	if !root.IsRoot() {
		return nil, fmt.Errorf("%w: cert is not a root CA", errOpcredsInvalidArg)
	}
	// Validate RCAC structural invariants, as mattercert.ValidateRCAC
	// states them: a root subject, self-signed (subject and issuer
	// RCAC-ID equal), SubjectKeyId and AuthorityKeyId of 20 bytes and
	// equal, BasicConstraints is-ca with a PathLenConstraint of at most 1
	// when present, KeyUsage with keyCertSign (cRLSign not required), no
	// extendedKeyUsage, and a valid self-signature.
	// Mirrors chip OperationalCredentialsCluster.cpp HandleAddTrustedRootCertificate
	// which calls ValidateChipRCAC before storing the root.
	if err := mattercert.ValidateRCAC(root); err != nil {
		return nil, fmt.Errorf("%w: RCAC validation: %w", errOpcredsInvalidArg, err)
	}
	// Stash both representations for the next AddNOC:
	//   - pendingTrustRoot: 65-byte uncompressed EC-P256 pubkey, fed into
	//     CASE responder + CompressedFabricID HKDF (Matter §4.3.2.2).
	//   - pendingTrustRootDER: full Matter RCAC TLV bytes, served verbatim
	//     by OperationalCredentials.TrustedRootCertificates (Matter
	//     §11.18.5.5). Mirrors matter.js Fabric.rootCert
	//     (Fabric.ts:70); Apple validates each list entry as a Matter
	//     Certificate TLV, not a bare public key (assumed; no record).
	o.mu.Lock()
	o.pendingTrustRoot = append([]byte(nil), root.PublicKey...)
	o.pendingTrustRootDER = append([]byte(nil), req.RootCACertificate...)
	o.mu.Unlock()
	return nil, nil
}

// NotifyFabricRemoved runs the in-process consequences a removed fabric
// owes on THIS cluster instance, regardless of which surface deleted the
// persisted row: [OperationalCredentials.RemoveFabric] — the wire command
// and a host's revoke alike — calls it directly, and a surface that
// deletes the row without going through the cluster at all must call it
// too, or the cluster keeps answering stale data:
//
//   - Bumps DataVersion. A commissioner that cached CurrentFabricIndex /
//     Fabrics / CommissionedFabricCount behind a DataVersionFilter compares
//     against this value; without the bump it reads "unchanged" and keeps
//     showing the removed fabric until something unrelated bumps the
//     cluster.
//   - Fires the change notification ([OperationalCredentials.OnMatterValueChanged]),
//     so a running subscription to Fabrics or CommissionedFabrics is
//     reported the removal — no invoke path reports it for a removal that
//     no command asked for.
//   - Clears currentFabric and any pending commissioning state when they
//     belonged to the removed fabric, mirroring the wire path's own
//     cleanup so a subsequent CSR/AddNOC does not reuse stale state tied
//     to a fabric that no longer exists.
//
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the change listeners see it.
func (o *OperationalCredentials) NotifyFabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	o.notifyFabricRemoved(fabricIndex)
	o.notifyChanged(hostcall.Enter(ctx))
}

// notifyFabricRemoved is [OperationalCredentials.NotifyFabricRemoved].
func (o *OperationalCredentials) notifyFabricRemoved(fabricIndex datatype.FabricIndex) {
	// The fabric's vendor verification data is part of its row and left
	// with it. The fail-safe context is the removal's to clear when it is
	// the context's own fabric (removeFabricRow), never by currentFabric:
	// that is the fabric the last AddNOC of this run installed, not the
	// fail-safe's.
	o.mu.Lock()
	if o.currentFabric == fabricIndex {
		o.currentFabric = 0
	}
	o.mu.Unlock()
	o.dataVersion.Bump()
}

// holdIndex keeps the index of a fabric whose row just went from the next
// AddNOC until releaseIndex: what the removal entails — the servers' state,
// the event log, the sessions, the host's hooks — is told after nocMu is
// released, by index, and must not meet the next fabric at the index.
// Nothing waits for a held index, so a hook of the removal may remove or
// add a fabric; the next one gets another index. The caller holds nocMu.
//
// matter.js keeps the index taken as well: the fabric stays in the table
// while the deleting event is awaited (packages/protocol/src/fabric/
// Fabric.ts:487-491 at 2fc8945be), which removes its state and events
// (packages/node/src/node/server/ServerEnvironment.ts:187-195), and
// allocateFabricIndex passes over every fabric of the table
// (packages/protocol/src/fabric/FabricManager.ts:203-214); the fabric
// leaves the table afterwards, before the deleted event (:291-302).
func (o *OperationalCredentials) holdIndex(index datatype.FabricIndex) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.heldIndexes == nil {
		o.heldIndexes = map[datatype.FabricIndex]bool{}
	}
	o.heldIndexes[index] = true
}

// releaseIndex ends holdIndex, a removal left unsettled under the index included.
func (o *OperationalCredentials) releaseIndex(index datatype.FabricIndex) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.heldIndexes, index)
	delete(o.unsettledRemovals, index)
}

// unsettledRemoval is the row of a fabric whose removal is not settled.
func (o *OperationalCredentials) unsettledRemoval(index datatype.FabricIndex) (store.FabricRecord, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	fab, ok := o.unsettledRemovals[index]
	return fab, ok
}

// settleRemoval forgets that the removal of index is unsettled.
func (o *OperationalCredentials) settleRemoval(index datatype.FabricIndex) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.unsettledRemovals, index)
}

// held are the held indexes, in order.
func (o *OperationalCredentials) held() []datatype.FabricIndex {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return slices.Sorted(maps.Keys(o.heldIndexes))
}

// removeFabricRow is RemoveFabric's store removal, serialised with the
// NOC commands, the commit and the rollback (nocMu): a removal never lands
// between a command's writes. A removal stands also against the holder of the
// fail-safe (matter.js CommissioningServer.ts:119-121 at 2fc8945be): the
// fail-safe context goes with it only when its fabric is the removed one —
// another fabric's removal leaves an armed fail-safe and its pending row
// alone. fab is the fabric's row as it was; absent: the store held none before.
//
// A store that fails, an error or a panic, is asked whether the row is gone. If it is,
// the removal landed; if the store cannot say, the removal stays unsettled.
func (o *OperationalCredentials) removeFabricRow(ctx context.Context, fabricIndex datatype.FabricIndex, fab store.FabricRecord, absent bool) error {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	if err := observe.Caught(func() error { return o.store.RemoveFabric(ctx, fabricIndex) }); err != nil {
		_, unsettled := o.unsettledRemoval(fabricIndex)
		if !unsettled && (absent || errors.Is(err, store.ErrFabricNotFound)) {
			return err
		}
		gerr := observe.Caught(func() error {
			_, err := o.store.GetFabric(context.WithoutCancel(ctx), fabricIndex)
			return err
		})
		switch {
		case gerr == nil: // it stays
			if unsettled {
				o.releaseIndex(fabricIndex)
			}
			return err
		case !errors.Is(gerr, store.ErrFabricNotFound):
			o.holdIndex(fabricIndex)
			o.mu.Lock()
			if o.unsettledRemovals == nil {
				o.unsettledRemovals = map[datatype.FabricIndex]store.FabricRecord{}
			}
			o.unsettledRemovals[fabricIndex] = fab
			o.mu.Unlock()
			return err
		}
		if !errors.Is(err, store.ErrFabricNotFound) {
			o.logger().WarnContext(ctx, "matter.opcreds.remove_fabric.failed_after_removal",
				slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
			observe.LogPanic(o.logger(), "matter.opcreds.panic", "remove_fabric", err)
		}
	}
	o.holdIndex(fabricIndex)
	o.settleRemoval(fabricIndex)
	o.mu.Lock()
	own := o.pendingFabric == fabricIndex
	if own {
		o.clearPendingState()
	}
	o.mu.Unlock()
	if own {
		o.revertPendingKey(ctx)
	}
	o.removeKey(ctx, fabricIndex)
	return nil
}

// encodePrivateKey returns the 32-byte raw P-256 scalar via the
// crypto/ecdh shim (avoids the Go 1.26 deprecation of
// ecdsa.PrivateKey.D for raw access).
func encodePrivateKey(priv *ecdsa.PrivateKey) []byte {
	ek, err := priv.ECDH()
	if err != nil {
		// Falls the input is not a P-256 key. Caller passes only
		// keys generated by ecdsa.GenerateKey(elliptic.P256, ...),
		// so this path is unreachable in production.
		return nil
	}
	return ek.Bytes()
}

// EncodeECDHFromPrivate is exposed for tests / commissioning code
// that need the ECDH-formatted private key (for HKDF derivations).
func EncodeECDHFromPrivate(priv *ecdsa.PrivateKey) (*ecdh.PrivateKey, error) {
	return ecdh.P256().NewPrivateKey(encodePrivateKey(priv))
}

// rollbackFailedNOC rolls back the row of an AddNOC that fails after
// AddFabric, with everything it owns, in one write (store.RollbackFabric).
// Mirrors chip's `needRevert` exit block in
// OperationalCredentialsCluster.cpp::HandleAddNOC (fabric table revert,
// group keys, ACL entries). A rollback that fails is logged: the row stays
// pending, and the fail-safe's end or the next start rolls it back. The
// fabric was not announced yet, so the removal the rollback records as
// owed is acknowledged at once; a crash between the two leaves it owed,
// and the next start reports the removal of a fabric no hook announced.
// Only that removal is acknowledged: an owed event the store held before
// the rollback is an earlier rollback's of a reused index, whose delivery
// may still wait in the node's queue. A failed read of the owed events, or
// a failed acknowledgement, is logged and leaves the removal owed.
//
// An UpdateNOC whose key the keystore does not activate after its write
// (kind [store.FabricPendingUpdate]) is rolled back the same way: the
// update was not announced either, so its owed update is acknowledged.
func (o *OperationalCredentials) rollbackFailedNOC(ctx context.Context, fabricIndex datatype.FabricIndex, kind store.FabricPending) {
	observe.Contain(o.logger(), "matter.opcreds.panic", "rollback_noc", func() { o.rollbackNOC(ctx, fabricIndex, kind) })
}

// rollbackNOC is rollbackFailedNOC without its net.
func (o *OperationalCredentials) rollbackNOC(ctx context.Context, fabricIndex datatype.FabricIndex, kind store.FabricPending) {
	before, listErr := o.store.OwedFabricEvents(context.WithoutCancel(ctx))
	was, err := o.store.RollbackFabric(context.WithoutCancel(ctx), fabricIndex)
	if err != nil && !errors.Is(err, store.ErrFabricNotFound) {
		o.logger().ErrorContext(ctx, "matter.opcreds.noc.rollback_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
		return
	}
	if was != kind {
		return
	}
	if listErr != nil {
		o.logger().WarnContext(ctx, "matter.opcreds.owed_fabric_event.list_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", listErr))
		return
	}
	ids := slices.DeleteFunc(o.owedFabricEventIDs(ctx, kind, fabricIndex), func(id uint64) bool {
		return slices.ContainsFunc(before, func(ev store.OwedFabricEvent) bool { return ev.ID == id })
	})
	o.ackOwedFabricEventIDs(ctx, fabricIndex, ids)
}

// nocVerificationFailure maps a failed NOC chain verification to its
// NOCResponse: a node id that no operational node can have is
// InvalidNodeOpId, every other certificate failure InvalidNOC. Mirrors
// matter.js 2fc8945be packages/node/src/behaviors/operational-credentials/
// OperationalCredentialsServer.ts:180-184 (#mapNocErrors:
// OperationalNodeIdError → InvalidNodeOpId, checked before the
// CertificateError → InvalidNoc branch at :185-194), applied to addNoc
// (:272-274) and updateNoc (:380-387) alike; the error is thrown by
// packages/protocol/src/certificate/kinds/Noc.ts:86-88.
func nocVerificationFailure(err error) *opcredsdef.NocResponse {
	if errors.Is(err, mattercert.ErrNonOperationalNodeID) {
		return refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNodeOpId, "the NOC names a node id no node can have: "+err.Error())
	}
	return refuseNOC(opcredsdef.NodeOperationalCertStatusInvalidNoc, "NOC chain verification failed: "+err.Error())
}

// isOperationalAdminVendorID reports whether v is a Vendor-ID a
// commissioner may legitimately bind into a fabric's admin subject.
// Mirrors matter.js 2fc8945be packages/types/src/datatype/VendorId.ts:44
// `isOperational` (non-zero and valid, valid being 0..0xFFF4 at :21-26)
// and chip's `IsVendorIdValidOperationally` (invoked at 043d5633
// OperationalCredentialsCluster.cpp:470):
//
//   - 0x0000 is the "anonymous / unspecified" placeholder — rejected.
//   - 0xFFFF is the "not-applicable" reserved value — rejected.
//   - 0xFFF5..0xFFFE are rejected, as both references do (chip
//     CHIPVendorIdentifiers.hpp:62 at 043d5633).
//   - 0xFFF1..0xFFF4 (Test-VID range) are INTENTIONALLY accepted:
//     chip-tool commissions with VID 0xFFF1 by default. Rejecting the
//     Test-VID range would break every development and CSA-cert path.
//     The vendor of the device is checked through the DAC chain, not the
//     AdminVendorID field (connectedhomeip
//     src/credentials/attestation_verifier/DefaultDeviceAttestationVerifier.cpp:550-564
//     at 043d5633).
//
// Returns false for the two universal placeholders and the reserved
// 0xFFF5..0xFFFE range; returns true for everything else including
// the Test-VID range 0xFFF1..0xFFF4.
func isOperationalAdminVendorID(v datatype.VendorID) bool {
	if v == 0x0000 || v == 0xFFFF {
		return false
	}
	// Reserved range per CHIPVendorIdentifiers.hpp.
	if v >= 0xFFF5 && v <= 0xFFFE {
		return false
	}
	return true
}

// logger is the server's logger ([OpcredsConfig.Logger]); a value built
// without its constructor logs through slog.Default() (ADR 0026 P9).
func (o *OperationalCredentials) logger() *slog.Logger {
	if o.log != nil {
		return o.log
	}
	return slog.Default()
}
