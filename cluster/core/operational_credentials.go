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
	"encoding/asn1"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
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
	pendingTrustRootDER []byte               // last AddTrustedRootCertificate full Matter RCAC TLV bytes (verbatim); served by TrustedRootCertificates read — Apple validates per-entry, see Bug-I memory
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
	// facadeOwedFabricEvent is the node facade's delivery of an owed
	// fabric event a run-time rollback landed (deliverOwedFabricEvent,
	// internal/facadeseam).
	facadeOwedFabricEvent func(ctx context.Context, hooks, ack func(context.Context))
	// adminEntryInstalled are the callbacks of the default Administer
	// entry AddNOC installed ([OperationalCredentials.OnAdminEntryInstalled]).
	adminEntryInstalled observe.Listeners[contract.ACLEntry]

	// pendingCSRSession is the session that issued the pending
	// CSRRequest ([invokeSessionBinding]): set in handleCSRRequest,
	// compared strictly in handleAddNOC — the matter.js
	// csrSessionId !== session.id guard of addNoc per Matter §11.18.6.8
	// (OperationalCredentialsServer.ts:241-246 at effbe2151). UpdateNOC
	// compares no session: its CSR is consumed by any session of the
	// fail-safe's fabric (matter.js updateNoc, :318-389, reads no
	// csrSessionId; review II, Fable R3-1).
	pendingCSRSession any

	// pendingCSRForUpdate captures `IsForUpdateNOC` from the CSRRequest
	// that produced [pendingCSR]. handleUpdateNOC requires it to be
	// true, handleAddNOC requires it to be false — otherwise the CSR
	// was issued for the wrong follow-up command.
	// Mirrors matter.js FailsafeContext.forUpdateNoc, which
	// OperationalCredentialsServer.ts:248-253 and :331-336 at effbe2151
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
	// start read and move the row, never this field alone (review II,
	// owner decision 36). Cleared by clearPendingState.
	pendingFabric datatype.FabricIndex

	// nocMu serialises AddNOC, UpdateNOC, CSRRequest's draw and record of
	// the fail-safe's key pair, AddTrustedRootCertificate from its
	// fail-safe check to its store of the root, RemoveFabric's store removal,
	// UpdateFabricLabel from its LabelConflict check to its write
	// (R4-conc-4053), SetVIDVerificationStatement from its read of the
	// fabric to its write (R3-conc-3056), the
	// fail-safe's commit ([FailSafeControl.CommitCredentials]) and
	// its rollback ([FailSafeControl.RollBackCredentials]): a fail-safe
	// that ends while a NOC command is between its fail-safe check and its
	// last write waits for the command and then rolls its row back (review
	// II, R2-P1-core-03), and a removal never lands between a command's
	// writes. matter.js runs all of them on one thread. It is taken before
	// GeneralCommissioning's lock, never under it — CommissioningComplete
	// takes it first, through commitFailSafe — and before mu. Hooks that
	// report a removal or an update of the rollback and of RemoveFabric run
	// after it is released.
	nocMu sync.Mutex
	// keystore holds the operational keys ([OpcredsConfig.Keystore]);
	// storeKeys is it when it is the default one over the store, nil when
	// the host brought its own.
	keystore  contract.OperationalKeystore
	storeKeys *storeKeystore
	// nocContended, when set, runs when the rollback finds nocMu held by
	// a NOC command and is about to wait for it: a test's observation
	// point (export_test.go), so a race test decides on the wait itself
	// rather than on a timeout (review II, R2-P1-dr-sec-05).
	nocContended func()

	// rolledBack are the fabrics construction rolled back: the rows an
	// AddNOC installed that no CommissioningComplete committed before the
	// node went down ([OperationalCredentials.RolledBackFabrics]).
	rolledBack []store.FabricRecord
	// rolledBackUpdates are the fabrics whose UpdateNOC construction
	// rolled back, each row as the update left it
	// ([OperationalCredentials.RolledBackUpdates]).
	rolledBackUpdates []store.FabricRecord

	// changeListeners receive [OperationalCredentials.OnMatterValueChanged]
	// notifications.
	changeListeners    map[uint64]func(context.Context)
	nextChangeListener uint64

	// failSafe is the control of [GeneralCommissioning]'s fail-safe —
	// armed, for which fabric, and AddNOC's re-stamp — given at
	// construction ([OpcredsConfig].FailSafe), never nil, never replaced.
	failSafe *FailSafeControl

	// fabricUpdated are the callbacks of a successful UpdateNOC and of
	// its rollback ([OperationalCredentials.OnFabricUpdated]). The daemon
	// registers one to close all CASE sessions for the updated fabric
	// except the invoking one, so the commissioner must re-CASE with the
	// new NOC. Mirrors matter.js Fabric.replaced
	// (packages/protocol/src/fabric/Fabric.ts:441-448 at effbe2151) and
	// chip's AbortAllOtherCommunicationOnFabric in HandleUpdateNOC
	// (OperationalCredentialsCluster.cpp:689 at 043d5633). May be empty —
	// the cluster works without session teardown; callers that need strict
	// re-CASE enforcement must register one.
	fabricUpdated fabricHooks

	// onFabricChanged fires after UpdateFabricLabel or
	// SetVIDVerificationStatement changed a fabric the node keeps under
	// the same operational identity. Mirrors matter.js Fabric.setLabel and
	// updateVendorVerificationData persisting the fabric, at effbe2151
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
	// packages/protocol/src/protocol/DeviceAdvertiser.ts:109-111 at
	// effbe2151 (fabrics.events.deleting → Advertisement.cancelAll of the
	// fabric's operational advertisements); matter.js republishes nothing
	// else on a removal. May be nil.
	onFabricWithdraw func(ctx context.Context, compressedID [8]byte, nodeID datatype.NodeID)

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped after every successful fabric mutation (AddNOC,
	// UpdateNOC, UpdateFabricLabel, RemoveFabric) so DataVersionFilter
	// evaluation correctly detects the cluster changed.
	// Satisfies [contract.ClusterDataVersion].
	dataVersion contract.DataVersionTracker
}

// OnFabricRemoved registers fn to run after a fabric's removal, and
// returns the function that removes it. It fires after a successful
// RemoveFabric — the wire command, a host's revoke, a factory reset — has
// dropped the fabric from persistent storage, and after an expired
// fail-safe reverted a fabric AddNOC installed (Core §11.10.7.2 step 7: as
// a RemoveFabric would leave the node). The daemon
// uses it to evict every operational session, every active subscription
// and every resumption record bound to the gone fabric — without the
// eviction stale state survives the fabric's death and a subsequent pair
// retry collides on session-id 1 with `aesccm: authentication failed`,
// the chip-tool / Apple Home pair retry chain abort.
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
// delete (packages/protocol/src/fabric/Fabric.ts:456-466 at effbe2151;
// BasicInformationServer.ts:175, :186-188 emits Leave on it). A fail-safe's
// revert of an AddNOC deletes without leaving (FailsafeContext.ts:276-279,
// :313-315 at effbe2151) and does not run it.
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
// at effbe2151.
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
// It sits beside [WithInvokeSessionID], whose session id names a session of the
// bridge's registry only: a request on a client-stack session carries the
// identity and no id. The key is a pointer — always comparable, and stable
// for the session's life when the stack keeps one object per session; nil
// or any other kind of key stamps nothing, and the request is bound by its
// id alone (review II, Fable R3-1c).
//
// The CSR of a fail-safe is bound to it (OperationalCredentials): matter.js
// binds the CSR to the requesting session whoever opened it
// (OperationalCredentialsServer.ts:144-147 → FailsafeContext.ts:180-189,
// compared at OperationalCredentialsServer.ts:241-246), its ids drawn from
// one SessionManager for every session (SessionManager.ts:627-652).
//
// A key that is neither nil nor a pointer is a stack's wiring mistake: it
// stamps nothing as before, and is logged, since a request bound by no id
// either matches only a CSR that named none (review II, 5b-peer R4-1b).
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
	AddFabric(ctx context.Context, rec store.FabricRecord) (datatype.FabricIndex, error)
	UpdateFabricLabel(ctx context.Context, fabricIndex datatype.FabricIndex, label string) error
	// UpdateFabricNodeID follows an UpdateNOC whose new NOC carries a
	// different operational NodeID; the fabric row must track it so
	// destinationID resolution and the mDNS instance name stay in sync
	// with the installed certificate (matter.js Fabric.ts:588-605 at
	// effbe2151, updateOperationalCert).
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

// Cluster ID + revision per Matter §11.18.
const (
	opcredsClusterID       datatype.ClusterID = 0x003E
	opcredsClusterRevision uint16             = 2 // 1.5.1 baseline

	opcredsAttrNOCs                    datatype.AttributeID = 0x0000
	opcredsAttrFabrics                 datatype.AttributeID = 0x0001
	opcredsAttrSupportedFabrics        datatype.AttributeID = 0x0002
	opcredsAttrCommissionedFabrics     datatype.AttributeID = 0x0003
	opcredsAttrTrustedRootCertificates datatype.AttributeID = 0x0004
	opcredsAttrCurrentFabricIndex      datatype.AttributeID = 0x0005

	opcredsCmdAttestationRequest          datatype.CommandID = 0x00
	opcredsCmdAttestationResponse         datatype.CommandID = 0x01
	opcredsCmdCertificateChainRequest     datatype.CommandID = 0x02
	opcredsCmdCertificateChainResponse    datatype.CommandID = 0x03
	opcredsCmdCSRRequest                  datatype.CommandID = 0x04
	opcredsCmdCSRResponse                 datatype.CommandID = 0x05
	opcredsCmdAddNOC                      datatype.CommandID = 0x06
	opcredsCmdUpdateNOC                   datatype.CommandID = 0x07
	opcredsCmdNOCResponse                 datatype.CommandID = 0x08
	opcredsCmdUpdateFabricLabel           datatype.CommandID = 0x09
	opcredsCmdRemoveFabric                datatype.CommandID = 0x0A
	opcredsCmdAddTrustedRootCertificate   datatype.CommandID = 0x0B
	opcredsCmdSetVidVerificationStatement datatype.CommandID = 0x0C
	opcredsCmdSignVidVerificationRequest  datatype.CommandID = 0x0D
	opcredsCmdSignVidVerificationResponse datatype.CommandID = 0x0E
)

// Errors.

// errOpcredsInvalidArg answers a malformed OperationalCredentials command
// argument — a wrong-length nonce, an unknown CertificateChainType, an
// undecodable root certificate, or a mis-typed TLV payload — with IM
// Status::InvalidCommand (0x85), NOT a generic Failure. Mirrors matter.js
// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:98-100
// (bad attestation-nonce length), :121-123 (bad CSR-nonce length),
// :160-164 (unknown certificate type) and :456-469 (undecodable root
// cert, :467) — each raises StatusResponseError(..., Status.InvalidCommand).
//
// A security-path server refuses a request whose payload is of the wrong
// Go type, a class only a host calling MatterWrite or MatterInvoke
// directly reaches (the dispatcher hands the generated type), with one
// status for the class on every such server, INVALID_COMMAND, as
// errOpcredsInvalidArg answers it (review II, W6-test-17,
// R2-P6-err-3112).
var errOpcredsInvalidArg error = spec.Errorf(contract.StatusInvalidCommand, "core: OperationalCredentials invalid argument")

// OpcredsConfig drives [NewOperationalCredentials].
type OpcredsConfig struct {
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
	// admits. Mirrors matter.js's default 254 when unset; legal
	// range per Matter §11.18.5.3 is 1..254.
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
	// OperationalCredentialsServer.ts:560-572 (getCertification builds the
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
	// installation before a rollback's removal of it (review II,
	// R4-conc-4054, decision 660): it must not call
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
	// fail-safe SHALL then belong to that fabric (Core §11.18.6.8). Both
	// references do it inside the cluster — chip
	// OperationalCredentialsCluster.cpp:558 SetAddNocCommandInvoked at
	// 043d5633 and matter.js packages/protocol/src/common/
	// FailsafeContext.ts:255-264 at effbe2151 — and both can therefore keep
	// CommissioningComplete's ownership check as plain equality.
	FailSafe *FailSafeControl
	// OnFabricWithdraw, when non-nil, receives the (compressedID,
	// nodeID) of an operational mDNS instance that must be withdrawn —
	// see the field doc on [OperationalCredentials]. May be nil.
	//
	// From UpdateNOC it runs under the server's NOC lock, as
	// OnFabricInstalled does (review II, R4-conc-4054, decision 660): it
	// must not call [OperationalCredentials.RemoveFabric],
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
	s := cfg.Store
	if s == nil {
		return nil, errors.New("core: OperationalCredentials store is required")
	}
	if !cfg.FailSafe.valid() {
		return nil, errNoFailSafeControl
	}
	if len(cfg.InitialFabricLabel) > 32 {
		return nil, fmt.Errorf("core: OperationalCredentials InitialFabricLabel %q exceeds 32 bytes", cfg.InitialFabricLabel)
	}
	if cfg.SupportedFabrics == 0 {
		// Mirrors matter.js packages/node/src/behaviors/
		// operational-credentials/OperationalCredentialsServer.ts:88 —
		// when no SupportedFabrics is configured, advertise the spec
		// maximum (254). The previous "floor 5" was a non-spec
		// invention; multi-admin commissioners (Apple iCloud Hub +
		// iPhone + AppleTV) routinely install 3+ fabrics, so capping
		// near the floor causes the 6th admin to see
		// `TableFull` and abort.
		cfg.SupportedFabrics = 254
	}
	if cfg.DACSigner != nil {
		if err := attestation.CheckSigner(cfg.DACSigner); err != nil {
			return nil, fmt.Errorf("core: OperationalCredentials DACSigner: %w", err)
		}
	}
	o := &OperationalCredentials{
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
	// wrote uncommitted; it goes before anything reads the stored fabrics
	// (review II, R2-P1-core-01, owner decision 36). Fails closed: a
	// fabric that never passed CommissioningComplete is not served.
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
	// does not (Fable W6 H1).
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
// (FailsafeContext.ts:145-147 at effbe2151) — and wherever else it writes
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
// fabric-updated fan-out and the host's hook for each before it serves
// (review II, R2-P2-dr-noc-05). The slice is the caller's.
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
// at effbe2151, the DeviceCommissioner's one failsafeContext;
// Ahead-of-matter.js row in notes/parity/by_design.md). There is no unguarded case: chip's guard
// is unconditional, and the control is required at construction (review
// II, W2-sec-06; #64).
func (o *OperationalCredentials) failSafeRequired(ctx context.Context) bool {
	return !FailSafeArmedFor(o.failSafe.FailSafeFabric, contract.SubjectOf(ctx))
}

// OnFabricUpdated registers fn to run after a successful UpdateNOC has
// persisted the new operational certificate, and after the rollback of
// one, and returns the function that removes it. The daemon registers one
// to abort all CASE sessions for the updated fabric (except the invoking
// one) so the commissioner must re-establish CASE with the new NOC.
// Mirrors matter.js Fabric.replaced
// (packages/protocol/src/fabric/Fabric.ts:441-448 at effbe2151) and chip's
// AbortAllOtherCommunicationOnFabric in HandleUpdateNOC
// (OperationalCredentialsCluster.cpp:689 at 043d5633).
//
// From UpdateNOC the callbacks run under the server's NOC lock, as
// OnFabricInstalled does (review II, R4-conc-4054, decision 660): they
// must not call [OperationalCredentials.RemoveFabric],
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
// FailSafe expiry (D2), RemoveFabric for the current fabric (D6), and
// CommissioningComplete. Caller must hold o.mu or call without contention.
// The keystore's pending key goes with it: the caller reverts it once o.mu
// is released ([OperationalCredentials.revertPendingKey]).
//
// Mirrors matter.js OperationalCredentialsServer.ts:#handleFailsafeClosed
// which calls #updateFabrics (re-derives from FabricManager) and drops the
// ephemeral FabricBuilder; chip FailSafeContext::Reset() deallocates the
// PendingFabric pointer.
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
// new one (FailsafeContext.ts:61 at effbe2151). Called without o.mu.
func (o *OperationalCredentials) revertPendingKey(ctx context.Context) {
	o.keystore.RevertPending(context.WithoutCancel(ctx))
}

// removeKey removes a fabric's keys from the keystore with its row — the
// fabric's removal and the rollback of an AddNOC; connectedhomeip removes
// them when it deletes a fabric (FabricTable.cpp:988 at 043d5633). A
// fabric the keystore holds no key for is no error.
func (o *OperationalCredentials) removeKey(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if err := o.keystore.Remove(context.WithoutCancel(ctx), fabricIndex); err != nil && !errors.Is(err, contract.ErrKeystoreFabric) {
		o.logger().ErrorContext(ctx, "matter.opcreds.keystore.remove_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
}

// commitKey follows CommissioningComplete's commit of one row into the
// keystore, right after the store committed it, so no later failure of the
// commit leaves a committed row whose key is still pending (review W2 B2):
// the key the fail-safe's AddNOC or UpdateNOC activated for pendingFabric
// is committed (connectedhomeip commits it in the fabric's commit,
// FabricTable.cpp:1996 at 043d5633). A keystore that refuses the commit
// reports false: the caller deletes that fabric (commitLocked), as a
// fabric without its key is the worse state. A row the commit named that
// no NOC command of this fail-safe wrote (an earlier end left it pending)
// has no key pending here: the default keystore reads that row's key
// again, now that it is committed.
func (o *OperationalCredentials) commitKey(ctx context.Context, pendingFabric, fabricIndex datatype.FabricIndex) (ok bool) {
	ctx = context.WithoutCancel(ctx)
	if fabricIndex == pendingFabric && o.keystore.HasPending(ctx) {
		if err := o.keystore.Commit(ctx, fabricIndex); err != nil {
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
// [FailSafeContext].FailSafeStarting): Matter §11.10.7.2 and matter.js
// OperationalCredentialsServer.ts require a fresh fail-safe context for
// every commissioning attempt, so Apple's multi-admin "SystemCommissioner"
// flow (a second CSRRequest + AddTrustedRootCertificate + AddNOC on the
// same CASE session after the iPhone fabric is installed) does not trip
// on the pendingFabric / pendingTrustRoot of the previous arm. It takes
// the cluster lock itself.
//
// A row still pending when a fresh fail-safe starts is no NOC command's
// of the new one: an earlier end could not roll it back. It is rolled back
// here, before the new window's commands read the table — so its TableFull
// guard, its conflict check and an UpdateNOC's prior values see the table
// as it is once that landed (review II, R2-P1-rw-01) — and reported as the
// fail-safe's end reports it. One that does not land stays pending for the
// next end, CommissioningComplete's commit or the next start. It runs
// before the arm is recorded and returns the fabrics a fail-safe must not be armed for —
// those whose pending AddNOC it rolled back, which it removed (review II,
// R2-P2-dr-noc-04), and those whose pending row it could not roll back,
// which stay pending: an arm for one would arm a fail-safe over a row no
// NOC command of it wrote, which its CommissioningComplete could not
// truthfully complete (review II, R2-P2-rr-dev-01). The arm of such a
// fabric's administrator arms nothing.
func (o *OperationalCredentials) prepareFreshFailSafe(ctx context.Context) (removedFabrics []datatype.FabricIndex) {
	o.nocMu.Lock()
	o.mu.Lock()
	o.clearPendingState()
	o.mu.Unlock()
	o.revertPendingKey(ctx)
	added, updated, unsettled := o.rollbackPendingLocked(ctx)
	o.nocMu.Unlock()
	o.reportRolledBack(ctx, added, updated)
	for i := range added {
		removedFabrics = append(removedFabrics, added[i].FabricIndex)
	}
	return append(removedFabrics, unsettled...)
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
// closes the context (FailsafeContext.ts:145-147, :159 at effbe2151).
func (o *OperationalCredentials) commitFailSafe(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	var (
		added, updated []store.FabricRecord
		keyless        datatype.FabricIndex
	)
	o.nocMu.Lock()
	complete(func(ctx context.Context) error {
		var err error
		added, updated, keyless, err = o.commitLocked(ctx)
		return err
	})
	o.nocMu.Unlock()
	o.reportRolledBack(ctx, added, updated)
	if keyless != 0 {
		o.deleteKeylessFabric(ctx, keyless)
	}
}

// deleteKeylessFabric deletes a fabric whose key the keystore did not
// commit (commitLocked) the way RemoveFabric deletes one: it leaves first
// — the Leave event and the flush of its subscriptions, while the store
// still holds it — then its row and every row it owns and its keys go, and
// the removal's consequences run (review W2 B4). connectedhomeip deletes
// such a fabric through FabricTable::Delete (FabricTable.cpp:2064-2071 at
// 043d5633), which tells every delegate that the fabric will be removed
// before it goes (FabricTable.cpp:955-970). It runs after nocMu is
// released, as the leaving hook must; until it lands the committed row has
// no key and signs nothing. A deletion that fails is logged and leaves
// that keyless row.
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
// commissioner was told is committed (review II, R2-P2-rr-dev-01). A row
// that cannot be read or committed fails the commit.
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
	// key (FabricTable.cpp:1905-1912 at 043d5633; review W2 B5).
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
// back (owner decision 36).
//
// The node's [FailSafeContext].FailSafeExpired reaches it through the
// control. It is idempotent and acquires its own lock.
func (o *OperationalCredentials) onFailSafeExpiry(ctx context.Context, _ datatype.FabricIndex) {
	o.lockNOCForRollback()
	o.mu.Lock()
	o.clearPendingState()
	o.mu.Unlock()
	o.revertPendingKey(ctx)
	added, updated, _ := o.rollbackPendingLocked(ctx)
	o.nocMu.Unlock()
	o.reportRolledBack(ctx, added, updated)
}

// reportRolledBack reports the rollbacks rollbackPendingLocked landed.
// Each is reported when it landed, and only then: one that did not land
// leaves its row pending, still listed and still served, and the next
// fail-safe's end — or the next start — rolls it back and reports it
// (review II, R2-P2-fabric-07). nocMu is not held.
func (o *OperationalCredentials) reportRolledBack(ctx context.Context, added, updated []store.FabricRecord) {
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
		// which matter.js reaches by deleting the
		// fabric (packages/protocol/src/common/FailsafeContext.ts:rollback
		// → #associatedFabric.delete(), whose FabricManager deleting/deleted
		// events fan out to every fabric-scoped holder, the group state
		// among them). So the same consequences run as for the wire
		// RemoveFabric: this cluster's own (NotifyFabricRemoved) and the
		// host's fan-out (the OnFabricRemoved hook — sessions,
		// subscriptions and, through Bridge.EmitFabricRemoved, the
		// fabric's group keys, group table and multicast memberships).
		o.notifyFabricRemoved(f.FabricIndex)
		o.notifyChanged(ctx)
		o.deliverOwedFabricEvent(ctx, store.FabricPendingAdd, f.FabricIndex, func(ctx context.Context) {
			o.fabricRemoved.emit(ctx, o.logger(), "fabric_removed", f.FabricIndex)
		})
	}
}

// owedFabricEventIDs lists the IDs of the owed events of kind the store
// holds for fabricIndex. A delivery lists them before its hooks run and
// acknowledges those only ([OperationalCredentials.ackOwedFabricEventIDs]):
// a later rollback of the same fabric records its own event while the
// first delivery's hooks still wait in the node's queue, and that event
// stays owed until its own delivery's hooks ran (review II,
// R5-err-5201). A failed read is logged and lists none, which leaves the
// events owed.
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
// not land (unsettled). A failed list or rollback is logged and leaves the
// row pending. nocMu is held.
func (o *OperationalCredentials) rollbackPendingLocked(ctx context.Context) (added, updated []store.FabricRecord, unsettled []datatype.FabricIndex) {
	ctx = context.WithoutCancel(ctx)
	fabrics, err := o.store.ListFabrics(ctx)
	if err != nil {
		o.logger().ErrorContext(ctx, "matter.opcreds.pending_fabric.list_failed", slog.Any("err", err))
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
		was, err := o.store.RollbackFabric(ctx, f.FabricIndex)
		if err != nil {
			if !errors.Is(err, store.ErrFabricNotFound) {
				o.logger().ErrorContext(ctx, "matter.opcreds.pending_fabric.rollback_failed", slog.Int("fabric_index", int(f.FabricIndex)), slog.Any("err", err))
				unsettled = append(unsettled, f.FabricIndex)
			}
			continue
		}
		switch was {
		case store.FabricPendingAdd:
			added = append(added, *f)
			o.removeKey(ctx, f.FabricIndex)
		case store.FabricPendingUpdate:
			updated = append(updated, *f)
		case store.FabricCommitted:
			// Committed meanwhile: nothing was rolled back.
		}
	}
	return added, updated, unsettled
}

// reportUpdateRolledBack lets the node follow a rolled-back UpdateNOC:
// the record of the node id the update installed is withdrawn when the
// rollback moved the node id back, the cluster reports the change, and
// the host re-reads the fabric (OnFabricUpdated: CASE identity,
// operational record). before is the row as the update left it. Mirrors
// matter.js FailsafeContext rollback, which restores the fabric the update
// replaced (FailsafeContext.ts:303-309 at effbe2151).
//
// The invoke session ctx names is passed on only when it is the rolled-back
// fabric's: the node's hook closes that session after its response
// (bridge.CloseFabricSessionsAfterUpdate), and a fresh start, a settle or a
// commit that rolls back another fabric's orphan update runs in an invoke
// of a session the update never touched (review II, R2-P2-rr-dev-06).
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
	o.notifyChanged(ctx)
	o.fabricUpdated.emit(ctx, o.logger(), "fabric_updated", before.FabricIndex)
}

// lockNOCForRollback takes nocMu for the fail-safe's rollback, running
// the nocContended hook first when a NOC command holds it.
func (o *OperationalCredentials) lockNOCForRollback() {
	if o.nocMu.TryLock() {
		return
	}
	o.mu.RLock()
	contended := o.nocContended
	o.mu.RUnlock()
	if contended != nil {
		contended()
	}
	o.nocMu.Lock()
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
// removal.
func (o *OperationalCredentials) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	o.mu.Lock()
	if o.changeListeners == nil {
		o.changeListeners = map[uint64]func(context.Context){}
	}
	o.nextChangeListener++
	id := o.nextChangeListener
	o.changeListeners[id] = cb
	o.mu.Unlock()
	return func() {
		o.mu.Lock()
		delete(o.changeListeners, id)
		o.mu.Unlock()
	}
}

func (o *OperationalCredentials) notifyChanged(ctx context.Context) {
	ctx = committed(ctx)
	o.mu.RLock()
	fns := make([]func(context.Context), 0, len(o.changeListeners))
	for _, fn := range o.changeListeners {
		fns = append(fns, fn)
	}
	o.mu.RUnlock()
	for _, fn := range fns {
		fn(ctx)
	}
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
// RemoveFabric). Mirrors matter.js OperationalCredentialsServer.ts
// DataVersion tracking on fabric-list attribute mutations.
func (o *OperationalCredentials) MatterDataVersion() datatype.DataVersion {
	return o.dataVersion.Current()
}

// FabricDescriptorStruct mirrors Matter §11.18.4.5.
type FabricDescriptorStruct struct {
	RootPublicKey            []byte
	VendorID                 datatype.VendorID
	FabricID                 datatype.FabricID
	NodeID                   datatype.NodeID
	Label                    string
	VidVerificationStatement []byte // optional (field 0x06, max 85 bytes); nil when not set
	FabricIndex              datatype.FabricIndex
}

// NOCStruct mirrors Matter §11.18.4.4.
// Vvsc (Tag 3) is the VID Verification Signed Credential blob; nil when no
// VID-Verification Statement has been installed for this fabric via
// SetVidVerificationStatement.
type NOCStruct struct {
	NOC         []byte
	ICAC        []byte
	Vvsc        []byte // optional; nil when not set
	FabricIndex datatype.FabricIndex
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
		out := make([]NOCStruct, 0, len(fabrics))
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
				// entry (review II, R2-P4-fr-sec-04). matter.js derives
				// every fabric's NOCStruct from the fabric it holds
				// (packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:541-546
				// at effbe2151, #updateFabrics), so its list always
				// carries every fabric.
				return nil, false
			}
			out = append(out, NOCStruct{
				NOC:         id.NOC,
				ICAC:        id.ICAC,
				Vvsc:        f.VVSC,
				FabricIndex: f.FabricIndex,
			})
		}
		return out, true
	case opcredsAttrFabrics:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]FabricDescriptorStruct, 0, len(fabrics))
		for i := range fabrics {
			f := &fabrics[i]
			out = append(out, FabricDescriptorStruct{
				RootPublicKey: f.RootPublicKey,
				VendorID:      f.VendorID,
				FabricID:      f.FabricID,
				NodeID:        f.NodeID,
				Label:         f.Label,
				FabricIndex:   f.FabricIndex,

				VidVerificationStatement: f.VIDVerificationStatement,
			})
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
		// matter.js OperationalCredentialsServer.ts:472-474 at effbe2151. Apple Home
		// validates every entry as a Matter Certificate TLV and silently
		// drops the entire Subscribe-Initial ReportData stream on schema
		// mismatch — see Bug-I memory.
		//
		// Legacy fabric rows (persisted before migration 012) carry
		// RootCert == nil; those are omitted from the list rather than
		// re-served as the 65-byte EC pubkey, which would re-trigger
		// Bug I. Affected commissioners must re-pair.
		//
		// Include the pending root (set by AddTrustedRootCertificate but not
		// yet committed by AddNOC) so a second commissioner reading 0x0004
		// between AddTrustedRootCertificate and AddNOC sees the same view as
		// matter.js: the installed fabrics' roots, then the pending one.
		// Mirrors matter.js effbe2151 packages/node/src/behaviors/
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
	case spec.AttrFeatureMap:
		return uint32(0), true
	case spec.AttrClusterRevision:
		return opcredsClusterRevision, true
	// Global attributes 0xFFF8, 0xFFF9, 0xFFFB: Apple Home caches
	// GeneratedCommandList / AcceptedCommandList / AttributeList during
	// the initial subscribe sweep and marks the
	// cluster unknown when they return UnsupportedAttribute. Adding these
	// cases mirrors matter.js, whose cluster backing fills them for every
	// server (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:109-140
	// at effbe2151), and chip OperationalCredentialsCluster.cpp:1216-1284 at
	// 043d5633 (Attributes, AcceptedCommands, GeneratedCommands).
	case spec.AttrGeneratedCommandList:
		// OpCreds generated commands: AttestationResponse (0x01),
		// CertificateChainResponse (0x03), CSRResponse (0x05),
		// NOCResponse (0x08), SignVidVerificationResponse (0x0E).
		return []datatype.CommandID{
			opcredsCmdAttestationResponse,         // 0x01
			opcredsCmdCertificateChainResponse,    // 0x03
			opcredsCmdCSRResponse,                 // 0x05
			opcredsCmdNOCResponse,                 // 0x08
			opcredsCmdSignVidVerificationResponse, // 0x0E
		}, true
	case spec.AttrAcceptedCommandList:
		// OpCreds accepted commands per Matter §11.18.
		// SetVidVerificationStatement (0x0C) and SignVidVerificationRequest
		// (0x0D) are mandatory in the current cluster revision.
		return []datatype.CommandID{
			opcredsCmdAttestationRequest,          // 0x00
			opcredsCmdCertificateChainRequest,     // 0x02
			opcredsCmdCSRRequest,                  // 0x04
			opcredsCmdAddNOC,                      // 0x06
			opcredsCmdUpdateNOC,                   // 0x07
			opcredsCmdUpdateFabricLabel,           // 0x09
			opcredsCmdRemoveFabric,                // 0x0A
			opcredsCmdAddTrustedRootCertificate,   // 0x0B
			opcredsCmdSetVidVerificationStatement, // 0x0C
			opcredsCmdSignVidVerificationRequest,  // 0x0D
		}, true
	case spec.AttrAttributeList:
		// Full attribute list per Matter §11.18.4 + global attrs.
		return []datatype.AttributeID{
			opcredsAttrNOCs,                    // 0x0000
			opcredsAttrFabrics,                 // 0x0001
			opcredsAttrSupportedFabrics,        // 0x0002
			opcredsAttrCommissionedFabrics,     // 0x0003
			opcredsAttrTrustedRootCertificates, // 0x0004
			opcredsAttrCurrentFabricIndex,      // 0x0005
			spec.AttrFeatureMap,                // 0xFFFC
			spec.AttrClusterRevision,           // 0xFFFD
			spec.AttrGeneratedCommandList,      // 0xFFF8
			spec.AttrAcceptedCommandList,       // 0xFFF9
			spec.AttrAttributeList,             // 0xFFFB
		}, true
	}
	return nil, false
}

// readScoped is MatterRead's read by its reader.
// When the request carries FabricFiltered=true and a non-zero
// FabricIndex, fabric-sensitive list attributes (Fabrics, NOCs) are
// projected to only the entries owned by the requesting fabric.
// Non-fabric attributes fall through to (nil, false) so that MatterRead
// handles them on the regular path.
//
// Mirrors matter.js OperationalCredentialsServer.ts:fabrics getter —
// packages/node/src/behaviors/operational-credentials/
// OperationalCredentialsServer.ts — which returns a filtered list when
// fabric-filtered is true.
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
	// the requesting session. On CASE (fabricIndex > 0) we MUST return
	// the session-fabric — Apple Multi-Admin Hub#1 reads on its CASE
	// session 1 and expects `1`, not Hub#2's `2` (which the global
	// `o.currentFabric` would leak after a second AddNOC). Apple's Hub#1
	// also reads it on its PASE session right after AddNOC to confirm the
	// install: AddNOC has by then bound the session to the new fabric
	// (operational.Manager.AdoptFabricIndex, matter.js
	// OperationalCredentialsServer addNoc), so that read is a
	// fabricIndex > 0 read too. Only a session that has no fabric reads 0.
	if attrID == opcredsAttrCurrentFabricIndex {
		return fabricIndex, true
	}
	if fabricIndex == 0 && filtered {
		switch attrID {
		case opcredsAttrFabrics:
			return []FabricDescriptorStruct{}, true
		case opcredsAttrNOCs:
			return []NOCStruct{}, true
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
		out := make([]FabricDescriptorStruct, 0, 1)
		for i := range fabrics {
			f := &fabrics[i]
			if f.FabricIndex != fabricIndex {
				continue // filter to requesting fabric per Matter §11.18.5.2
			}
			out = append(out, FabricDescriptorStruct{
				RootPublicKey: f.RootPublicKey,
				VendorID:      f.VendorID,
				FabricID:      f.FabricID,
				NodeID:        f.NodeID,
				Label:         f.Label,
				FabricIndex:   f.FabricIndex,

				VidVerificationStatement: f.VIDVerificationStatement,
			})
		}
		return out, true
	case opcredsAttrNOCs:
		fabrics, err := o.store.ListFabrics(ctx)
		if err != nil {
			return nil, false
		}
		out := make([]NOCStruct, 0, 1)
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
			// at effbe2151, #updateFabrics), so its list always carries it.
			id, err := o.store.GetIdentity(ctx, f.FabricIndex)
			if err != nil {
				return nil, false
			}
			out = append(out, NOCStruct{
				NOC:         id.NOC,
				ICAC:        id.ICAC,
				Vvsc:        f.VVSC,
				FabricIndex: f.FabricIndex,
			})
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
	if cluster.ScopedReadFailed(ctx, o.MatterDescribe().ID, attrID) {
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
// form, O6); each handler reads one through its converter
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

// CertificateChainResponse (Matter §11.18.6.4).
type CertificateChainResponse struct {
	Certificate []byte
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

// NOCResponse (Matter §11.18.6.10).
type NOCResponse struct {
	StatusCode  opcredsdef.NodeOperationalCertStatusEnum
	FabricIndex datatype.FabricIndex
	DebugText   string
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

// setVidVerificationStatementRequest is the server's reading of SetVIDVerificationStatement (Matter §11.18.6.14, command 0x0C).
// The controller may supply a VendorId, a VidVerificationStatement (max 85
// bytes), or a Vvsc (VID Verification Signed Credential, max 400 bytes).
// All three fields are optional per the "O.a+" conformance rule.
type setVidVerificationStatementRequest struct {
	VendorID                 datatype.VendorID
	VidVerificationStatement []byte // max 85 bytes
	Vvsc                     []byte // max 400 bytes
	// HasVendorID, HasVidVerificationStatement and HasVvsc report which
	// optional fields the request carried — an empty statement or VVSC
	// that is present clears the stored one.
	HasVendorID                 bool
	HasVidVerificationStatement bool
	HasVvsc                     bool
}

// signVidVerificationRequest is the server's reading of SignVIDVerificationRequest (Matter §11.18.6.15, command 0x0D).
type signVidVerificationRequest struct {
	FabricIndex     datatype.FabricIndex
	ClientChallenge []byte // 32 bytes
}

// SignVidVerificationResponse (Matter §11.18.6.16, command 0x0E).
type SignVidVerificationResponse struct {
	FabricIndex          datatype.FabricIndex
	FabricBindingVersion uint8
	Signature            []byte
}

// MatterInvoke implements [contract.ClusterServer].
func (o *OperationalCredentials) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	cmdName := opcredsCmdName(cmdID)
	o.logger().InfoContext(ctx, "matter.opcreds.cmd",
		slog.String("command_name", cmdName),
		slog.String("command", fmt.Sprintf("0x%02X", cmdID)))
	resp, err := o.dispatchCmd(ctx, cmdID, fields)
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
// so wildcard subscribe enumerates every attribute. Apple Home reads
// the full set during HAP-service construction — without NOCs +
// SupportedFabrics + TrustedRootCertificates Apple cannot validate
// the fabric-credentials chain.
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
// are mandatory per the cluster schema and return InvalidCommand when
// VID-Verification mode is not supported.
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
func (*OperationalCredentials) MatterDescribe() contract.ClusterDescription {
	return opcredsDescription
}

// opcredsDescription is [OperationalCredentials.MatterDescribe]'s value, built once: the cluster serves the same elements on every node.
var opcredsDescription = contract.ClusterDescription{
	ID:           opcredsClusterID,
	FilteredRead: true,
	Attributes: []datatype.AttributeID{
		opcredsAttrNOCs,
		opcredsAttrFabrics,
		opcredsAttrSupportedFabrics,
		opcredsAttrCommissionedFabrics,
		opcredsAttrTrustedRootCertificates,
		opcredsAttrCurrentFabricIndex,
		spec.AttrFeatureMap,
		spec.AttrClusterRevision,
		spec.AttrGeneratedCommandList,
		spec.AttrAcceptedCommandList,
		spec.AttrAttributeList,
	},
	AcceptedCommands: []datatype.CommandID{
		opcredsCmdAttestationRequest,          // 0x00
		opcredsCmdCertificateChainRequest,     // 0x02
		opcredsCmdCSRRequest,                  // 0x04
		opcredsCmdAddNOC,                      // 0x06
		opcredsCmdUpdateNOC,                   // 0x07
		opcredsCmdUpdateFabricLabel,           // 0x09
		opcredsCmdRemoveFabric,                // 0x0A
		opcredsCmdAddTrustedRootCertificate,   // 0x0B
		opcredsCmdSetVidVerificationStatement, // 0x0C
		opcredsCmdSignVidVerificationRequest,  // 0x0D
	},
	GeneratedCommands: []datatype.CommandID{
		opcredsCmdAttestationResponse,         // 0x01
		opcredsCmdCertificateChainResponse,    // 0x03
		opcredsCmdCSRResponse,                 // 0x05
		opcredsCmdNOCResponse,                 // 0x08
		opcredsCmdSignVidVerificationResponse, // 0x0E
	},
	Reportable:    []datatype.AttributeID{opcredsAttrFabrics, opcredsAttrCommissionedFabrics, opcredsAttrCurrentFabricIndex},
	ReadPrivilege: map[datatype.AttributeID]datatype.Privilege{opcredsAttrNOCs: datatype.PrivilegeAdminister},
	InvokePrivilege: map[datatype.CommandID]datatype.Privilege{
		opcredsCmdAttestationRequest:          datatype.PrivilegeAdminister,
		opcredsCmdCertificateChainRequest:     datatype.PrivilegeAdminister,
		opcredsCmdCSRRequest:                  datatype.PrivilegeAdminister,
		opcredsCmdAddNOC:                      datatype.PrivilegeAdminister,
		opcredsCmdUpdateNOC:                   datatype.PrivilegeAdminister,
		opcredsCmdUpdateFabricLabel:           datatype.PrivilegeAdminister,
		opcredsCmdRemoveFabric:                datatype.PrivilegeAdminister,
		opcredsCmdAddTrustedRootCertificate:   datatype.PrivilegeAdminister,
		opcredsCmdSetVidVerificationStatement: datatype.PrivilegeAdminister,
		opcredsCmdSignVidVerificationRequest:  datatype.PrivilegeAdminister,
	},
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
//	[3] Timestamp                (uint32, fixed-width 4 bytes; 0 per matter.js
//	                              OperationalCredentialsServer.ts:110)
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
	// Matter §11.18.4.7 — Timestamp is uint32 epoch-seconds. PutUint
	// auto-downsizes a value < 65536 to uint16 (or uint8); chip-tool's
	// AttestationVerifier reads exactly 4 bytes per the spec schema and
	// rejects a narrower encoding with `WrongTLVType`. matter.js sets
	// timestamp to 0; wire-byte parity requires PutUint32 with value 0.
	enc.PutUint32(tlv.ContextTag(3), 0)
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
// OperationalCredentialsServer.ts:560-572 getCertification, called by
// attestationRequest :102, csrRequest :140 and certificateChainRequest
// :153).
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
	// fails the request and is asked for again (review II, R2-P1-core-12).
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
		return CertificateChainResponse{Certificate: dac}, nil
	case opcredsdef.CertificateChainTypePaiCertificate:
		return CertificateChainResponse{Certificate: pai}, nil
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
	// Mirrors matter.js OperationalCredentialsServer.ts:128-130 at effbe2151 —
	// `IsForUpdateNOC=true` with a PASE session is illegal; UpdateNOC
	// is a CASE-only operation that re-keys an existing fabric. PASE
	// is the bootstrap channel and only AddNOC is valid over it.
	//
	// PASE is the subject's AuthMode, never fabric 0 alone: a PASE session
	// AddNOC adopted carries its fabric and is still PASE, as matter.js's
	// `session.isPase`. A subject that is not a peer is no PASE session and
	// goes on to the fail-safe check, which refuses it (failSafeRequired,
	// Fable W7 C6 A60-R).
	subject := contract.SubjectOf(ctx)
	if req.IsForUpdateNOC && subject.IsPASE() {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: CSRRequest: invalid command argument: IsForUpdateNOC requires CASE session (got PASE)")
	}
	// A CSRRequest requires an armed FailSafe window — the generated CSR is a
	// FailSafe-scoped ephemeral, so issuing one outside the window leaves
	// dangling pending state. Mirrors matter.js
	// OperationalCredentialsServer.ts:132-133 at effbe2151 (the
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
	// (OperationalCredentialsServer.ts:133-141 at effbe2151: the fail-safe
	// context, then getCertification).
	attestationErr := o.resolveAttestation(ctx)
	o.nocMu.Lock()
	o.mu.RLock()
	nocInvoked := o.pendingFabric != 0
	o.mu.RUnlock()
	if o.failSafeRequired(ctx) {
		o.nocMu.Unlock()
		return nil, errOpcredsFailsafeRequired
	}
	// A CSRRequest after AddNOC or UpdateNOC has already run in this FailSafe
	// window is illegal — the fabric slot is already claimed and a fresh CSR
	// would orphan the installed keypair. Mirrors matter.js
	// OperationalCredentialsServer.ts:132-138 (`if (failsafeContext.fabricIndex
	// !== undefined) throw ConstraintError`). Matter §11.18.6.5.
	if nocInvoked {
		o.nocMu.Unlock()
		return nil, spec.Errorf(contract.StatusConstraintError, "core: CSRRequest illegal after AddNOC/UpdateNOC in same FailSafe context")
	}
	if attestationErr != nil {
		o.nocMu.Unlock()
		return nil, attestationErr
	}
	// The operational key pair belongs to the fail-safe context: the first
	// CSRRequest draws it in the keystore (New), every later one answers
	// with the CSR over the same pair until the context ends
	// (clearPendingState, revertPendingKey) or a NOC command consumes it.
	// Mirrors matter.js effbe2151
	// packages/protocol/src/common/FailsafeContext.ts:61 (FabricBuilder.create
	// once per context) and :180-189 (createCertificateSigningRequest over
	// the builder's pair, :185). connectedhomeip draws a new pair on every
	// CSRRequest (crypto/OperationalKeystore.h:65, "If a pending keypair already
	// existed for the given fabricIndex, it is replaced by this call"); a
	// request for another target — the fabric an UpdateNOC replaces the
	// key of, or the fabric an AddNOC installs — draws one here too.
	csr, err := o.failSafeCSR(ctx, req.IsForUpdateNOC)
	if err != nil {
		o.nocMu.Unlock()
		return nil, err
	}
	nocsrElements := encodeNOCSRElements(csr, req.CSRNonce)

	// Store the session ID of this CSRRequest so handleAddNOC can enforce
	// that AddNOC is issued from the same session per Matter §11.18.6.8
	// (matter.js OperationalCredentialsServer.ts:241-246 at effbe2151). chip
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
	dacKey := o.devAttestKey
	o.mu.Unlock()
	o.nocMu.Unlock()

	sig, err := signAttestationPayload(dacKey, nocsrElements, challenge)
	if err != nil {
		return nil, fmt.Errorf("core: CSRRequest: sign: %w", err)
	}
	return opcredsdef.CsrResponse{
		NocsrElements:        nocsrElements,
		AttestationSignature: sig,
	}, nil
}

// failSafeCSR returns the CSR over the fail-safe context's pending
// operational key, drawing the key in the keystore on the context's first
// CSRRequest, or when this one is for another target than the pending
// key's (for UpdateNOC the accessing fabric, for AddNOC NoFabric). A
// failed draw leaves no key pending, so a NOC command finds no key pair
// (MissingCsr) rather than one without a CSR session (review II,
// N4-coresec-2). nocMu is held.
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
// (Certificate.ts:259-272 at effbe2151): the placeholder subject `O=CSR`,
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

// _ swallow unused-import false-positives when only specific helpers
// from `asn1` get exercised in tests.
var _ = asn1.NullBytes

// computeCompressedFabricID derives the 8-byte compressed fabric ID
// per Matter §4.3.2.2. salt = fabricID big-endian, IKM = rootPubKey
// without the 0x04 prefix, info = "CompressedFabric", L = 8.
//
// Inlined here (instead of importing internal/.../fabric) to avoid
// the cluster package taking a dependency on the fabric package
// — the fabric package historically pulled in the broader Matter
// runtime stack.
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
	// report runs the host's fabric hooks (review II, R2-P6-conc-1003).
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
	// it is once it landed (review II, R2-P1-rw-01).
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
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: s.idx}, nil
}

// validateAddNOCRequest is the AddNOC request's own checks, ahead of the
// fail-safe: its length constraints and its AdminVendorId.
func validateAddNOCRequest(req addNOCRequest) error {
	// The request's length constraints come first: IpkValue "16",
	// NocValue and IcacValue "max 400" (matter.js effbe2151
	// packages/model/src/standard/elements/operational-credentials.element.ts:96-98),
	// which matter.js's request validation refuses with ConstraintError
	// before addNoc runs (packages/protocol/src/action/server/
	// CommandInvokeResponse.ts:484-487) — before the AdminVendorId and the
	// fail-safe checks of the handler. chip answers a wrong IPK length
	// INVALID_COMMAND (OperationalCredentialsCluster.cpp:469 at 043d5633);
	// matter.js wins (review 2026-11 W3-clusec-07).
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
	// effbe2151 packages/node/src/behaviors/operational-credentials/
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
	// OperationalCredentialsServer.ts:225 at effbe2151 (#failsafeContext).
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
func (o *OperationalCredentials) validateAddNOC(ctx context.Context, req addNOCRequest) (addNOCValidated, *NOCResponse, error) {
	// Mirrors matter.js effbe2151 packages/node/src/behaviors/
	// operational-credentials/OperationalCredentialsServer.ts:234-261 and
	// FailsafeContext.ts:240-244 / Fabric.ts:623-633. Guard order: trust
	// root → CSR of this session → CSR not for UpdateNOC → TableFull →
	// CaseAdminSubject → the NOC's public key → the chain. Each failure
	// but the for-UpdateNOC one (an IM ConstraintError) is reported via
	// NOCResponse.StatusCode (in-band) per Matter §11.18.6.7.
	//
	// Apple's Multi-Admin flow legitimately invokes AddNOC over an
	// existing CASE session (Hub#1 facilitates Hub#2's commissioning).
	// matter.js makes no PASE-only check on AddNOC for this reason —
	// the only session-related guard would be `csrSessionId !==
	// session.id` (MissingCsr), which the pendingKey == nil
	// branch covers below.
	// Enforce CSR session-ID binding per Matter §11.18.6.8 — reject
	// AddNOC from a session that did not issue the pending CSRRequest.
	// Mirrors matter.js OperationalCredentialsServer.ts:241-246 at effbe2151:
	//   if (failsafeContext.csrSessionId !== this.context.session.id)
	//       return { statusCode: MissingCsr, debugText: "CSR not found in failsafe context" }
	//
	// chip compares no session here (OperationalCredentialsCluster.cpp:476-478
	// at 043d5633).
	//
	// A CSR is consumed by the session that issued it alone — matter.js
	// compares the ids strictly (OperationalCredentialsServer.ts:241-246 at
	// effbe2151). The session is its identity when stamped, else its bridge
	// id ([invokeSessionBinding]); a request that names no session matches
	// only a CSR that named none (a rig without either stamp), and one that
	// names a session matches no CSR that named none (review 2026-11
	// W3-clusec-04; review II, Fable R2-1).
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
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "no trusted root"}, nil
	}
	if pendingKey == nil {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusMissingCsr, DebugText: "CSR not issued"}, nil
	}
	// Session mismatch: the AddNOC session must be the CSR's, strictly —
	// a CSR on one session is consumed from no other, whichever stack
	// holds either (review II, Fable R2-1).
	if addNOCSession != pendingCSRSession {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusMissingCsr, DebugText: "CSR not found in failsafe context"}, nil
	}
	// A CSR issued with IsForUpdateNOC=true must NOT be consumed by AddNOC
	// — that would let a commissioner update an existing fabric's NOC via
	// the add path, skipping the fabric-authentication guard on UpdateNOC.
	// This is an IM-level Status::ConstraintError (0x87), NOT an in-band
	// NOCResponse. Mirrors matter.js
	// OperationalCredentialsServer.ts:247-252 (addNoc raises
	// StatusResponseError("AddNoc is illegal after CsrRequest for UpdateNOC
	// in same failsafe context", Status.ConstraintError)).
	if pendingForUpdate {
		return addNOCValidated{}, nil, spec.Errorf(contract.StatusConstraintError, "core: AddNOC illegal after CSRRequest for UpdateNOC in same FailSafe context")
	}
	// TableFull-Guard before persisting (matter.js
	// OperationalCredentialsServer.ts:254-260), and before the fabric is
	// built (CaseAdminSubject, the certificates). Without this, the store
	// fails the AddFabric INSERT and we'd surface FabricConflict —
	// semantically wrong: the fabric is not in conflict, the table is
	// exhausted.
	//
	// The one read of the table both guards judge: a table that cannot be
	// read fails the command before anything is written, since neither
	// the capacity nor a conflict can be judged (review II, R2-P2-comm-10;
	// the IM layer answers FAILURE).
	existing, lerr := o.store.ListFabrics(ctx)
	if lerr != nil {
		return addNOCValidated{}, nil, fmt.Errorf("core: AddNOC: list fabrics: %w", lerr)
	}
	if uint8(len(existing)) >= supportedFabrics { //nolint:gosec // ListFabrics returns ≤ supportedFabrics by spec; see #20
		return addNOCValidated{}, &NOCResponse{
			StatusCode: opcredsdef.NodeOperationalCertStatusTableFull,
			DebugText:  fmt.Sprintf("fabric table at capacity (%d/%d)", len(existing), supportedFabrics),
		}, nil
	}
	// Validate CaseAdminSubject BEFORE anything is persisted, and before
	// the certificates (matter.js FailsafeContext.ts:240-244 at effbe2151,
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
	// GetCASEAuthTagVersion != 0, enforced at :736). A version-0 CAT
	// accepted here would be persisted as an Administer entry that no
	// controller can ever rewrite, because every round-trip of the ACL
	// attribute rejects it.
	if !aclIsValidCASESubject(req.CaseAdminSubject) {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidAdminSubject, DebugText: "CaseAdminSubject is not a valid operational node ID or CASE auth tag"}, nil
	}
	return verifyAddNOCCert(req, pendingKey, root, rootDER, existing)
}

// verifyAddNOCCert is AddNOC's judgement of the certificates: the NOC, its
// key against the fail-safe's, its chain against the trusted root, and
// whether its fabric is installed already.
func verifyAddNOCCert(req addNOCRequest, pendingKey, root, rootDER []byte, existing []store.FabricRecord) (addNOCValidated, *NOCResponse, error) {
	// The NOC is decoded, its CASE Authenticated Tags judged, and its
	// public key compared with the fail-safe's key pair before the chain
	// is verified: a NOC for another key is InvalidPublicKey whatever its
	// chain, unless its CATs already make it InvalidNOC. Mirrors matter.js
	// effbe2151 packages/protocol/src/fabric/Fabric.ts:623-625
	// (#verifyOperationalCert, `Bytes.areEqual(ellipticCurvePublicKey,
	// this.#keyPair.publicKey)` → PublicKeyError) before :627-633 (the
	// chain), after Noc.fromTlv (:611-614) — a NOC that does not decode is
	// InvalidNOC — and CaseAuthenticatedTag.validateNocTagList (:619-621, a
	// ValidationError → InvalidNOC, OperationalCredentialsServer.ts:185-193).
	noc, err := mattercert.Decode(req.NOCValue)
	if err != nil {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if !noc.IsNOC() {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "not a NOC"}, nil
	}
	if err := noc.CheckCASEAuthTags(); err != nil {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if !nocKeyIsPendingKey(noc, pendingKey) {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidPublicKey, DebugText: "NOC public key does not match pending CSR key"}, nil
	}

	// Verify the NOC chain against the pending trust root. The verifier
	// checks:
	//   • cert type (IsNOC / IsICA), validity window, ECDSA signatures,
	//   • chain linkage (ICAC.Issuer == Root.Subject when ICAC present).
	// Mirrors chip OperationalCredentialsCluster.cpp:496-501 and
	// matter.js Fabric.ts:627-633 (icaCert.verify, nocCert.verify).
	verifier, verr := nocVerifier(rootDER, root)
	if verr != nil {
		return addNOCValidated{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "trust root invalid: " + verr.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	if _, verr := verifier.Verify(req.NOCValue, req.ICACValue); verr != nil {
		resp := nocVerificationFailure(verr)
		return addNOCValidated{}, &resp, nil
	}
	if fabricInstalled(existing, noc.Subject.MatterFabricID, root) {
		return addNOCValidated{}, &NOCResponse{
			StatusCode: opcredsdef.NodeOperationalCertStatusFabricConflict,
			DebugText:  fmt.Sprintf("fabric 0x%016X already commissioned under this root", noc.Subject.MatterFabricID),
		}, nil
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
func (o *OperationalCredentials) stageAddNOC(ctx context.Context, req addNOCRequest, v addNOCValidated) (addNOCStaged, *NOCResponse) {
	noc, root, rootDER := v.noc, v.root, v.rootDER
	rec := store.FabricRecord{
		FabricID:      noc.Subject.MatterFabricID,
		NodeID:        noc.Subject.MatterNodeID,
		RootPublicKey: append([]byte(nil), root...),
		RootCert:      append([]byte(nil), rootDER...),
		VendorID:      req.AdminVendorID,
		// Empty unless the host configured one: matter.js's FabricBuilder
		// starts every fabric with label "" (Fabric.ts), and
		// TC-OPCREDS-3.7 reads exactly that after commissioning.
		Label: o.initialFabricLabel,
	}
	o.logger().DebugContext(ctx, "matter.opcreds.addnoc.params",
		slog.String("noc_subject_fabric_id", fmt.Sprintf("0x%016X", noc.Subject.MatterFabricID)),
		slog.String("noc_subject_node_id", fmt.Sprintf("0x%016X", noc.Subject.MatterNodeID)),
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
	// rolls it back with everything it owns (owner decision 36). Every
	// step that fails after it ends in that rollback.
	rec.Pending = store.FabricPendingAdd
	idx, err := o.store.AddFabric(ctx, rec)
	if err != nil {
		return addNOCStaged{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusFabricConflict, DebugText: err.Error()}
	}

	identity := store.IdentityRecord{
		FabricIndex: idx,
		NOC:         append([]byte(nil), req.NOCValue...),
		ICAC:        append([]byte(nil), req.ICACValue...),
		PrivateKey:  o.storedKey(),
		IPK:         append([]byte(nil), req.IPKValue...),
	}
	if err := o.store.UpsertIdentity(ctx, identity); err != nil {
		o.rollbackFailedNOC(ctx, idx, store.FabricPendingAdd)
		return addNOCStaged{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}
	}

	// Install the IPK as epoch key in GroupKeyManagement KeySetID=0 per
	// Matter §11.18.6.8. chip OperationalCredentialsCluster.cpp:517-529 at
	// 043d5633 writes via groupDataProvider.SetKeySet(newFabricIndex, compressed_fabric_id,
	// keyset{id=0, policy=TrustFirst, num_keys=1, epoch_keys[0].start=0, key=ipk}).
	// matter.js effbe2151 keeps the IPK on the fabric (FailsafeContext.ts:257,
	// setIdentityProtectionKey) and no key set 0 in its GroupKeyManagement
	// state (GroupKeyManagementServer.ts:781-785; keySetReadAllIndices
	// prepends 0, :600);
	// we match the chip behaviour to populate the GroupKeyManagement table so
	// KeySetReadAllIndices correctly advertises the IPK slot.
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
		// and :572-584 at 043d5633: a failed write of the IPK key set fails
		// AddNOC, and the pending operational certificates, the fabric's group
		// keys and its ACL entries are reverted; the trusted root stays. matter.js
		// keeps the IPK in the fabric
		// (packages/protocol/src/common/FailsafeContext.ts:255-260 at effbe2151)
		// and deletes the new fabric when a later step of addNoc throws
		// (OperationalCredentialsServer.ts:301-306).
		//
		// The pending row goes with everything it owns, and the answer is
		// the NOCResponse the store failures around this step give (review
		// II, R2-P6-err-1004).
		o.logger().WarnContext(ctx, "matter.opcreds.addnoc.ipk_gkm_write_failed",
			slog.Int("fabric_index", int(idx)),
			slog.Any("err", err))
		o.rollbackFailedNOC(ctx, idx, store.FabricPendingAdd)
		return addNOCStaged{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}
	}

	// Per Matter Core §11.18.6.8 the AddNOC implementation MUST
	// install a default Access Control entry granting the
	// CaseAdminSubject Administer privilege on every cluster of every
	// endpoint. Without it the freshly-paired controller's first read
	// of AccessControl.acl returns empty / ACCESS_DENIED, and Apple
	// Home tears the fabric down via RemoveFabric immediately after
	// CommissioningComplete — surfaces in the controller UI as a generic
	// add-failed error even though the handshake completed cleanly.
	defaultACL := []store.ACLEntry{{
		FabricIndex: idx,
		Privilege:   datatype.PrivilegeAdminister,
		AuthMode:    datatype.AuthModeCASE,
		Subjects:    []uint64{req.CaseAdminSubject},
		Targets:     nil, // nil ⇒ all clusters / endpoints / device-types
		Position:    0,
	}}
	if err := o.store.ReplaceACL(ctx, idx, defaultACL); err != nil {
		o.rollbackFailedNOC(ctx, idx, store.FabricPendingAdd)
		return addNOCStaged{}, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}
	}

	// The key signs for the fabric from here, before it is committed:
	// connectedhomeip activates it for AddNOC and UpdateNOC so it "can be
	// used for CASE while not committing it yet to permanent storage"
	// (OperationalKeystore.h:87-88, FabricTable.cpp:900 at 043d5633).
	// It is the last step that can fail, so a failure before it leaves the
	// key pending and unbound for a retry in this fail-safe.
	if resp, failed := o.activateKey(ctx, idx, noc.PublicKey); failed {
		o.rollbackFailedNOC(ctx, idx, store.FabricPendingAdd)
		return addNOCStaged{}, &resp
	}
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
// the NOC's public key ([contract.OperationalKeystore].Activate); failed
// reports a refusal and the NOCResponse it answers, mapped as
// connectedhomeip's ConvertToNOCResponseStatus maps the keystore's errors
// (OperationalCredentialsCluster.cpp:133-177 at 043d5633):
// InvalidPublicKey for a key that is not the pending one (:139-142),
// MissingCsr for an incorrect state (:155-158), InvalidFabricIndex for a
// fabric without a fitting key (:167-170), InvalidNOC for any other
// (:176).
func (o *OperationalCredentials) activateKey(ctx context.Context, fabricIndex datatype.FabricIndex, nocPublicKey []byte) (resp NOCResponse, failed bool) {
	err := o.keystore.Activate(ctx, fabricIndex, nocPublicKey)
	switch {
	case err == nil:
		return NOCResponse{}, false
	case errors.Is(err, contract.ErrKeystorePublicKey):
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidPublicKey, DebugText: err.Error()}, true
	case errors.Is(err, contract.ErrKeystoreState):
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusMissingCsr, DebugText: "operational keystore: " + err.Error()}, true
	case errors.Is(err, contract.ErrKeystoreFabric):
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, DebugText: "operational keystore: " + err.Error()}, true
	default:
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "operational keystore: " + err.Error()}, true
	}
}

// fabricInstalled reports whether a fabric of fabrics already uses the
// (fabricID, root public key) identity pair. A fabric is identified by
// exactly this pair; AddNOC must reject a duplicate install with
// FabricConflict BEFORE the store INSERT. Mirrors matter.js
// FailsafeContext.ts:243-249 — the builder's globalId (hash over fabricId +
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
// subjectKeyIdentifier (matter.js Noc.ts:174-188 at effbe2151); from the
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
// status of the first. Mirrors matter.js effbe2151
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
//   - UpdateNOC SHALL NOT move the fabric to a different FabricID
//     (Matter §11.18.6.9; Fabric.ts:581-585, CertificateError → InvalidNOC).
func validateUpdateNOCCert(fab store.FabricRecord, pendingKey, nocValue, icacValue []byte) (*mattercert.Certificate, *NOCResponse) {
	noc, derr := mattercert.Decode(nocValue)
	if derr != nil {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: derr.Error()}
	}
	if !noc.IsNOC() {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "not a NOC"}
	}
	if err := noc.CheckCASEAuthTags(); err != nil {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}
	}
	if !nocKeyIsPendingKey(noc, pendingKey) {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidPublicKey, DebugText: "NOC public key does not match pending CSR key"}
	}
	verifier, verr := nocVerifier(fab.RootCert, fab.RootPublicKey)
	if verr != nil {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "stored trust root invalid: " + verr.Error()}
	}
	if _, verr := verifier.Verify(nocValue, icacValue); verr != nil {
		resp := nocVerificationFailure(verr)
		return nil, &resp
	}
	if noc.Subject.MatterFabricID != fab.FabricID {
		return nil, &NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "NOC FabricID does not match fabric"}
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
	// released, as in AddNOC (R2-P6-conc-1003).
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
	// unconditional (review II, W2-sec-06).
	if _, armed := failSafe.FailSafeFabric(); !armed {
		return nil, errOpcredsFailsafeRequired
	}
	// matter.js updateNoc: `timedOp.fabricIndex !== undefined` →
	// ConstraintError, ahead of every other check.
	if nocInvoked {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: UpdateNOC illegal after AddNOC/UpdateNOC in same FailSafe context")
	}
	// As AddNOC: a row an earlier rollback could not land goes first, so
	// the fabric this update reads is the restored one (review II,
	// R2-P1-rw-01).
	settledAdded, settledUpdated, _ = o.rollbackPendingLocked(ctx)
	if pendingKey == nil {
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusMissingCsr, DebugText: "CSR not issued"}, nil
	}
	// UpdateNOC requires the pending CSR was issued with IsForUpdateNOC=true.
	// Otherwise the CSR belongs to AddNOC and must not be consumed here. The
	// pendingKey==nil "no CSR at all" case is handled above (in-band MissingCsr,
	// matter.js forUpdateNoc===undefined); reaching here with pendingKey!=nil and
	// !pendingForUpdate means a CSR was issued for AddNOC (forUpdateNoc===false),
	// which is an IM-level Status::ConstraintError (0x87). Mirrors matter.js
	// OperationalCredentialsServer.ts:329-332 (updateNoc raises
	// StatusResponseError("UpdateNoc is illegal after CsrRequest for AddNOC in
	// same failsafe context", Status.ConstraintError)).
	if !pendingForUpdate {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: UpdateNOC illegal after CSRRequest for AddNOC in same FailSafe context")
	}
	// A root added in this fail-safe (AddTrustedRootCertificate) belongs
	// to an AddNOC: in-band MissingCsr, matter.js's certification
	// work-around for what should be a ConstraintError. Mirrors matter.js
	// OperationalCredentialsServer.ts:337-345 (`timedOp.rootCertSet`).
	if rootSet {
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusMissingCsr, DebugText: "AddTrustedRootCertificate was invoked in this FailSafe context"}, nil
	}
	// The session must belong to the fabric the fail-safe was armed for:
	// another fabric's window (or one armed over PASE) answers
	// ConstraintError. Mirrors matter.js
	// OperationalCredentialsServer.ts:355-360
	// (`session.associatedFabric.fabricIndex !==
	// timedOp.associatedFabric?.fabricIndex`).
	sessionFabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if armedFabric, _ := failSafe.FailSafeFabric(); armedFabric != sessionFabric {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: UpdateNOC: session fabric %d does not match the FailSafe context's fabric %d", sessionFabric, armedFabric)
	}
	// UpdateNOC is fabric-scoped (Matter §11.18.6.9 — the NOC update
	// SHALL target the fabric of the invoking session). Read the
	// FabricIndex from the IM context, NOT a globally stamped
	// currentFabric (only ever set on a successful AddNOC). Mirrors
	// matter.js OperationalCredentialsServer.ts:#updateNoc which reads
	// `session.fabric.fabricIndex`.
	// A request without an accessing fabric is refused, as
	// SetVIDVerificationStatement refuses it: no server-wide fabric stands
	// in for the request's (review II, R2-P6-sec-1006). The IM gate
	// refuses such a request before the server; this is the answer on a
	// direct call.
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
	noc, rejected := validateUpdateNOCCert(fab, pendingKey, req.NOCValue, req.ICACValue)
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
	// back, CommissioningComplete commits the whole of it (owner decision
	// 36; review II, R2-P2-comm-04, R2-P2-comm-06). The vendor id and VID
	// verification data are not part of the write — the store keeps them
	// as the row holds them when it lands, so a SetVIDVerificationStatement
	// between the read above and this write is not overwritten with the
	// values read (review II, R2-P2-dr-noc-02); what one writes inside this
	// fail-safe belongs to the pending update and leaves with its rollback
	// (TC-OPCREDS-3.8 step 24). matter.js restores the old fabric when a
	// step after the replace throws (OperationalCredentialsServer.ts:363-388
	// at effbe2151); here only the keystore's activation follows the one
	// write, and its refusal rolls the write back.
	if err := o.store.UpdateFabricCredentials(ctx, idx, store.FabricCredentials{
		NOC:        append([]byte(nil), req.NOCValue...),
		ICAC:       append([]byte(nil), req.ICACValue...),
		PrivateKey: o.storedKey(),
		NodeID:     noc.Subject.MatterNodeID,
	}); err != nil {
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: err.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	// The new key signs for the fabric from here, as after AddNOC
	// (OperationalKeystore.h:87-88): after the write, so a keystore that
	// refuses it leaves nothing — the write is rolled back unannounced —
	// and a write that fails leaves the key pending for a retry.
	if resp, failed := o.activateKey(ctx, idx, noc.PublicKey); failed {
		o.rollbackFailedNOC(ctx, idx, store.FabricPendingUpdate)
		return resp, nil
	}
	// Track a NodeID change on the operational mDNS instance. The old
	// <compressedID>-<oldNodeID> record must be withdrawn explicitly — a
	// republish alone leaves it answering until TTL. Mirrors matter.js
	// Fabric.ts:611-614, :645 (nodeId lifted from the new NOC) +
	// DeviceAdvertiser.ts:80-107 at effbe2151 (close the fabric's
	// advertisement when nodeId changed, then re-advertise).
	if noc.Subject.MatterNodeID != fab.NodeID {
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
	// (packages/protocol/src/fabric/Fabric.ts:441-448 at effbe2151). No
	// callback is registered in test environments and bridge setups that
	// handle session cleanup elsewhere.
	o.fabricUpdated.emit(ctx, o.logger(), "fabric_updated", idx)
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: idx}, nil
}

func (o *OperationalCredentials) handleUpdateFabricLabel(ctx context.Context, fields any) (any, error) {
	req, ok := updateFabricLabelRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: UpdateFabricLabelRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.Label) > 32 {
		// Label carries "max 32" in the model and matter.js's request
		// validation refuses a longer one with ConstraintError before the
		// handler runs. Mirrors matter.js effbe2151
		// packages/model/src/standard/elements/operational-credentials.element.ts:124
		// and packages/protocol/src/action/server/CommandInvokeResponse.ts:484-486
		// (requestTlv.validate; ValidationError's status,
		// packages/types/src/common/ValidationError.ts:16-22).
		// connectedhomeip 6170af84 answers InvalidCommand here under a TODO
		// that names ConstraintError (OperationalCredentialsCluster.cpp:711-717).
		return nil, spec.Errorf(contract.StatusConstraintError, "UpdateFabricLabel: label exceeds 32 UTF-8 bytes")
	}
	// Fabric-scoped command (Matter §11.18.6.11): SHALL target the
	// fabric of the session that issued the Invoke, NOT a globally
	// stamped `currentFabric` (which is only ever set on a successful
	// AddNOC and on ACL writes — zero on every other CASE session
	// touching this cluster). Mirrors matter.js
	// OperationalCredentialsServer.ts:#updateFabricLabel where the
	// FabricIndex is read from `session.fabric.fabricIndex`.
	//
	// Strict controllers invoke UpdateFabricLabel right after CASE
	// re-connect with the human-set hub label. The pre-fix path
	// returned NodeOperationalCertStatusInvalidFabricIndex ("no current fabric") on
	// every retry — the controller kept retransmitting the same
	// Invoke at the MRP retry cadence because the bridge never
	// confirmed the label-write with StatusCode=OK.
	//
	// A request without an accessing fabric is refused with
	// UnsupportedAccess: no server-wide fabric stands in for it (review II,
	// R2-P6-sec-1006).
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
	// OperationalCredentialsServer.ts:405 at effbe2151;
	// FabricManager.ts:265-275 at effbe2151). The hook runs after nocMu is
	// released.
	if relabelled {
		o.notifyFabricChanged(ctx, idx)
	}
	return resp, err
}

// relabel is UpdateFabricLabel's LabelConflict check and its write, as one
// step under nocMu: of two fabrics relabelled to one label at once, the
// second sees the first one's label and is answered LabelConflict (review
// II, R4-conc-4053). matter.js does the find and setLabel in one handler
// (OperationalCredentialsServer.ts:396-405 at effbe2151). relabelled
// reports a label that changed.
func (o *OperationalCredentials) relabel(ctx context.Context, idx datatype.FabricIndex, label string) (resp any, relabelled bool, err error) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	// A label another fabric on this node already carries — the empty
	// label every fabric starts with included — is answered LabelConflict.
	// Mirrors matter.js effbe2151 packages/node/src/behaviors/
	// operational-credentials/OperationalCredentialsServer.ts:397-403
	// (`fabrics.find(f => f.label === label && f.fabricIndex !==
	// currentFabricIndex)`, no exception for ""); connectedhomeip 043d5633
	// OperationalCredentialsCluster.cpp:719-726 compares the same way.
	// A list the store cannot read is the command's FAILURE: the check is
	// not skipped, so no conflicting label is written past it (review II,
	// R2-C2-err-1003). FAILURE is the command's status, whatever the
	// store's error carries: storeFailure keeps a host status in it from
	// the wire (R2-P6-err-1027).
	fabrics, err := o.store.ListFabrics(ctx)
	if err != nil {
		return nil, false, spec.Errorf(contract.StatusFailure, "core: UpdateFabricLabel: the fabric list: %w", storeFailure(err))
	}
	for i := range fabrics {
		f := &fabrics[i]
		if f.FabricIndex != idx && f.Label == label {
			return NOCResponse{
				StatusCode: opcredsdef.NodeOperationalCertStatusLabelConflict,
				DebugText:  fmt.Sprintf("label %q already used by fabric %d", label, f.FabricIndex),
			}, false, nil
		}
	}
	// matter.js Fabric.setLabel persists, and so reports, only a label
	// that changed (Fabric.ts:199-201 at effbe2151).
	prev, prevErr := o.store.GetFabric(ctx, idx)
	relabelled = prevErr != nil || prev.Label != label
	if err := o.store.UpdateFabricLabel(ctx, idx, label); err != nil {
		resp, err := opcredsFabricReadFailure("UpdateFabricLabel", idx, err, store.ErrFabricNotFound)
		return resp, false, err
	}
	// Bump DataVersion after successful label update — fabric list changed.
	o.dataVersion.Bump()
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: idx}, relabelled, nil
}

// opcredsFabricReadFailure answers a store error on the accessing fabric:
// NOCResponse InvalidFabricIndex only when the store does not hold what
// was asked for (notFound), any other error — the fabric exists, the
// store failed — the command's FAILURE, as handleRemoveFabric answers it
// (review II, R2-P6-err-1027, R2-C2-err-1003). FAILURE is the command's
// status, whatever the store's error carries: storeFailure keeps a host
// status in it from the wire.
func opcredsFabricReadFailure(cmd string, idx datatype.FabricIndex, err, notFound error) (any, error) {
	if !errors.Is(err, notFound) {
		return nil, spec.Errorf(contract.StatusFailure, "core: %s on fabric %d: %w", cmd, idx, storeFailure(err))
	}
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, DebugText: err.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
}

func (o *OperationalCredentials) handleRemoveFabric(ctx context.Context, fields any) (any, error) {
	req, ok := removeFabricRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: RemoveFabricRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if err := o.RemoveFabric(ctx, req.FabricIndex); err != nil {
		// matter.js answers InvalidFabricIndex for a fabric it does not
		// hold (OperationalCredentialsServer.ts:412-419). Any other error —
		// the store could not remove a fabric it holds — is the command's
		// FAILURE: the fabric exists, and the controller may retry (review
		// II, R2-P6-err-1027). FAILURE whatever the store's error
		// carries: storeFailure keeps a host status in it from the wire.
		if !errors.Is(err, store.ErrFabricNotFound) {
			return nil, spec.Errorf(contract.StatusFailure, "core: RemoveFabric %d: %w", req.FabricIndex, storeFailure(err))
		}
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidFabricIndex, DebugText: err.Error()}, nil //nolint:nilerr // cluster-command failure encoded in NOCResponse.StatusCode, not via the IM-error channel
	}
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: req.FabricIndex}, nil
}

// RemoveFabric removes fabricIndex as the RemoveFabric command does, for a
// host surface that has no commissioner behind it — a revoke, a factory
// reset: the persisted rows, this cluster's own consequences
// ([OperationalCredentials.NotifyFabricRemoved]) and every hook the wire
// command fires, in its order — the fabric-removed hook, the mDNS
// withdraw of the fabric's operational instance, the re-announce of the
// remaining set. matter.js reaches the same path from the host through
// Fabric.leave() (packages/protocol/src/fabric/Fabric.ts:456-466 at
// effbe2151), the call the command itself makes
// (OperationalCredentialsServer.ts:426):
// the fabric's sessions close with their subscriptions, and the
// FabricManager's deleting / deleted events fan out to every
// fabric-scoped holder. A fabric the store does not hold is
// store.ErrFabricNotFound.
func (o *OperationalCredentials) RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	// Snapshot the doomed fabric's operational identity BEFORE the row
	// is gone — the mDNS withdraw below needs (compressedID, nodeID) to
	// name the stale <compressedID>-<nodeID> instance, and after
	// RemoveFabric there is nothing left to compute it from.
	removedFab, gerr := o.store.GetFabric(ctx, fabricIndex)
	if gerr == nil {
		// The fabric leaves before its rows go: the Leave event and the
		// flush of its subscriptions run while the store still holds the
		// fabric and its ACL (Fabric.leave, Fabric.ts:456-466 at effbe2151:
		// the leaving event, the sessions' closeSubscriptions(true), then
		// delete). An index the store does not hold leaves nothing.
		o.fabricLeaving.emit(ctx, o.logger(), "fabric_leaving", fabricIndex)
	}
	if err := o.removeFabricRow(ctx, fabricIndex); err != nil {
		if gerr == nil {
			// The leaving hook ran: the Leave event is out and the fabric's
			// subscriptions are flushed, yet the fabric, its sessions and its
			// ACL stay. That cannot be taken back; it is said, and the caller
			// (the host, or the controller through the command's answer) may
			// retry (review II, R2-P1-core-11).
			o.logger().ErrorContext(ctx, "matter.opcreds.remove_fabric.store_failed",
				slog.Int("fabric_index", int(fabricIndex)),
				slog.Any("err", err))
		}
		return err
	}

	// Explicit in-memory cleanup for the removed fabric. FK CASCADE has
	// already wiped the DB rows (matter_node_identities, matter_group_keys,
	// matter_group_key_map, matter_acl_entries). Clear any pending
	// commissioning state that belongs to this fabric so a subsequent pair
	// attempt does not reuse stale CSR / trust-root state. Mirrors matter.js
	// FabricManager.ts:291-302 #handleFabricDeleted (at effbe2151) which calls
	// fabric.storage?.clearAll() for all fabric-scoped in-memory state.
	// Also bumps DataVersion — see [OperationalCredentials.NotifyFabricRemoved],
	// which every fabric-removal surface (this wire command, REST revoke,
	// factory reset) runs so none of them skip a consequence the others apply.
	// The change notification is owed whoever asked for the removal: a
	// host's revoke has no invoke path that would report Fabrics and
	// CommissionedFabrics for it (review II, R4-par-4052). nocMu is released
	// here (removeFabricRow), as the lock rule asks of a removal's report.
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
	// Mirrors matter.js packages/protocol/src/fabric/FabricManager.ts
	// removeFabric (which fans out to SessionManager + InteractionServer).
	o.fabricRemoved.emit(ctx, o.logger(), "fabric_removed", fabricIndex)
	if withdrawHook != nil && gerr == nil {
		// Withdraw the removed fabric's operational _matter._tcp
		// instance; the stale <compressedID>-<nodeID> record would
		// otherwise keep answering until its TTL and commissioners
		// resolve an identity that no longer exists. Mirrors matter.js
		// DeviceAdvertiser.ts:109-111 at effbe2151 (fabrics.events.deleting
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
	// and clears it, and a second command sees the first one's root
	// (review II, R2-P6-conc-1005).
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
	//     (Fabric.ts:68); Apple validates each list entry as a Matter
	//     Certificate TLV — bare pubkey trips Bug I.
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
	// fail-safe's (review II, R2-P2-comm-01).
	o.mu.Lock()
	if o.currentFabric == fabricIndex {
		o.currentFabric = 0
	}
	o.mu.Unlock()
	o.dataVersion.Bump()
}

// removeFabricRow is RemoveFabric's store removal, serialised with the
// NOC commands, the commit and the rollback (nocMu): a removal never lands
// between a command's writes. A deletion is final, whoever holds the
// fail-safe (matter.js CommissioningServer.ts:119-121 at effbe2151): the
// fail-safe context goes with it only when its fabric is the removed one —
// another fabric's removal leaves an armed fail-safe and its pending row
// alone (review II, R2-P2-comm-01 = R2-P2-fabric-01).
func (o *OperationalCredentials) removeFabricRow(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	if err := o.store.RemoveFabric(ctx, fabricIndex); err != nil {
		return err
	}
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
// pending, and the fail-safe's end or the next start rolls it back
// (review II, R2-P2-comm-05). The fabric was not announced yet, so the
// removal the rollback records as owed is acknowledged at once; a crash
// between the two leaves it owed, and the next start reports the removal
// of a fabric no hook announced. Only that removal is acknowledged: an
// owed event the store held before the rollback is an earlier rollback's
// of a reused index, whose delivery may still wait in the node's queue
// (review II, P10-store-6803). A failed read of the owed events, or a
// failed acknowledgement, is logged and leaves the removal owed.
//
// An UpdateNOC whose key the keystore does not activate after its write
// (kind [store.FabricPendingUpdate]) is rolled back the same way: the
// update was not announced either, so its owed update is acknowledged.
func (o *OperationalCredentials) rollbackFailedNOC(ctx context.Context, fabricIndex datatype.FabricIndex, kind store.FabricPending) {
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
// NOCResponse: a matter-node-id outside the operational range is
// InvalidNodeOpId, every other certificate failure InvalidNOC. Mirrors
// matter.js effbe2151 packages/node/src/behaviors/operational-credentials/
// OperationalCredentialsServer.ts:180-184 (#mapNocErrors:
// OperationalNodeIdError → InvalidNodeOpId, checked before the
// CertificateError → InvalidNoc branch at :185-194), applied to addNoc
// (:272-274) and updateNoc (:380-387) alike; the error is thrown by
// packages/protocol/src/certificate/kinds/Noc.ts:86-88.
func nocVerificationFailure(err error) NOCResponse {
	if errors.Is(err, mattercert.ErrNonOperationalNodeID) {
		return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNodeOpId, DebugText: "NOC node id is not an operational node id: " + err.Error()}
	}
	return NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc, DebugText: "NOC chain verification failed: " + err.Error()}
}

// isOperationalAdminVendorID reports whether v is a Vendor-ID a
// commissioner may legitimately bind into a fabric's admin subject.
// Mirrors matter.js effbe2151 packages/types/src/datatype/VendorId.ts:44
// `isOperational` (non-zero and valid, valid being 0..0xFFF4 at :21-26)
// and chip's `IsVendorIdValidOperationally` (invoked at 043d5633
// OperationalCredentialsCluster.cpp:470):
//
//   - 0x0000 is the "anonymous / unspecified" placeholder — rejected.
//   - 0xFFFF is the "not-applicable" reserved value — rejected.
//   - 0xFFF5..0xFFFE are reserved by CHIPVendorIdentifiers.hpp and are
//     rejected by chip; the bridge matches chip's stricter gate.
//   - 0xFFF1..0xFFF4 (Test-VID range) are INTENTIONALLY accepted:
//     chip-tool commissions with VID 0xFFF1 by default. Rejecting the
//     Test-VID range would break every development and CSA-cert path.
//     Apple's production commissioner enforces VID-vs-attestation
//     alignment via the DAC chain, not the AdminVendorID field.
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
