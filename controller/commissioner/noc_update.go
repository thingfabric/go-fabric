// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/OperationalCertificateUpdate.ts (matter.js) — pin lifts are followed function by function.

package commissioner

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/commissionbound"
	"thingfabric.dev/go-fabric/tlv"
)

// The fail-safe bounds of [Commissioner.UpdateOperationalCertificate].
// Mirrors matter.js packages/protocol/src/peer/OperationalCertificateUpdate.ts:56
// (COMMISSIONING_COMPLETE_MARGIN), :59 (MIN_FAILSAFE), :62 (MAX_FAILSAFE)
// and :108 (DEFAULT_FAILSAFE) at 2fc8945be.
const (
	// DefaultCertificateUpdateFailsafe is what
	// [CertificateUpdateOptions].Failsafe 0 means.
	DefaultCertificateUpdateFailsafe = time.Minute
	// MinCertificateUpdateFailsafe is the shortest one accepted. Less than
	// that, and nothing would be left for the CASE reconnect once
	// commissioningCompleteMargin is taken off.
	MinCertificateUpdateFailsafe = 30 * time.Second
	// MaxCertificateUpdateFailsafe is the longest one accepted:
	// ExpiryLengthSeconds is a uint16 (§ 11.10.7.2).
	MaxCertificateUpdateFailsafe = 0xffff * time.Second

	// commissioningCompleteMargin is not given to the reconnect; it is for
	// CommissioningComplete, which has to arrive before the fail-safe ends.
	commissioningCompleteMargin = 10 * time.Second
)

// forgetDisconnectBound bounds forgetSessions' wait for the peer's
// connection process to stop: this module's, matter.js awaits
// Peer.disconnect without one. A variable for the tests.
var forgetDisconnectBound = 5 * time.Second

// CertificateUpdateOptions configures
// [Commissioner.UpdateOperationalCertificate] — matter.js
// OperationalCertificateUpdate.Options (OperationalCertificateUpdate.ts:121-138
// at 2fc8945be); the abort signal is the call's context.
type CertificateUpdateOptions struct {
	// Address is the peer whose certificate to replace. Required.
	Address exchange.PeerAddress
	// Fabric is the fabric of Address — matter.js peer.fabric; nil looks it
	// up among the commissioner's [Context].Fabrics by the address's
	// fabric index.
	Fabric *Fabric
	// Failsafe has to cover the update from ArmFailSafe to
	// CommissioningComplete, with a new CASE session in between. 0 is
	// [DefaultCertificateUpdateFailsafe]; other values lie between
	// [MinCertificateUpdateFailsafe] and [MaxCertificateUpdateFailsafe]. The
	// peer's MaxCumulativeFailsafeSeconds can make it shorter, without notice.
	Failsafe time.Duration
}

// CertificateUpdateResult is the result of a successful
// [Commissioner.UpdateOperationalCertificate] — matter.js
// OperationalCertificateUpdate.Result (OperationalCertificateUpdate.ts:145-154
// at 2fc8945be).
type CertificateUpdateResult struct {
	// FabricIndexOnPeer is the peer's CurrentFabricIndex, which it stated
	// before the update. The NOCResponse confirms it, unless that was lost.
	FabricIndexOnPeer datatype.FabricIndex
	// OperationalPublicKey is the key the new NOC is for.
	OperationalPublicKey []byte
}

// CertificateUpdateOutcome is which certificate the peer holds after a
// failed update, as far as the update could determine it. matter.js
// states it only in the error's message
// (OperationalCertificateUpdate.ts:281-284, :329-352 at 2fc8945be); this
// module carries it as a value, so a host decides retry or alarm without
// parsing English (the Ahead of matter.js register).
type CertificateUpdateOutcome int

// The outcomes of a failed update. The zero value is unset: the error is
// the cause of another [*CertificateUpdateError], a step's failure whose
// outcome the outer error states.
const (
	// CertificateUpdatePreviousKept: the peer never got as far as the new
	// certificate; the old one is valid
	// (OperationalCertificateUpdate.ts:281-284).
	CertificateUpdatePreviousKept CertificateUpdateOutcome = iota + 1
	// CertificateUpdateReverted: the peer had the new certificate and is back
	// at the old one (OperationalCertificateUpdate.ts:340-344).
	CertificateUpdateReverted
	// CertificateUpdateNewInPlace: the update was not to commit the new
	// certificate and yet it is valid. Somebody else on the fabric did it
	// (OperationalCertificateUpdate.ts:329-334).
	CertificateUpdateNewInPlace
	// CertificateUpdateUnknown: the last read was not possible or does not
	// settle it. The old certificate comes back with the end of the fail-safe,
	// unless the new one was made final before, by the update or by another on
	// the fabric (OperationalCertificateUpdate.ts:346-351).
	CertificateUpdateUnknown
)

func (o CertificateUpdateOutcome) String() string {
	switch o {
	case CertificateUpdatePreviousKept:
		return "previous certificate kept"
	case CertificateUpdateReverted:
		return "reverted to the previous certificate"
	case CertificateUpdateNewInPlace:
		return "new certificate in place"
	case CertificateUpdateUnknown:
		return "unknown"
	}
	return "unset"
}

// The kinds of a refused start, which errors.Is finds in a
// [*CertificateUpdateError]. Nothing changed on the peer; the error's
// Outcome is [CertificateUpdatePreviousKept].
var (
	// ErrCertificateUpdateBusy: not now. Either Breadcrumb was other than 0,
	// or ArmFailSafe was answered with BusyWithOtherAdmin; both hint at a
	// fail-safe of somebody else. A later try can succeed. Mirrors matter.js
	// OperationalCertificateUpdateBusyError
	// (OperationalCertificateUpdate.ts:89-93 at 2fc8945be).
	ErrCertificateUpdateBusy = errors.New("commissioner: the peer's fail-safe is possibly taken")
	// ErrCertificateUpdateRefused: not until something changes on the peer. It
	// answered ArmFailSafe with another error code than BusyWithOtherAdmin, or
	// it showed a certificate as its own that does not verify. Mirrors
	// matter.js OperationalCertificateUpdateRefusedError
	// (OperationalCertificateUpdate.ts:95-100).
	ErrCertificateUpdateRefused = errors.New("commissioner: the peer refused the operational certificate update")
)

// CertificateUpdateError is a failed
// [Commissioner.UpdateOperationalCertificate] once the update reached the
// peer over CASE — matter.js OperationalCertificateUpdateError with its
// Busy and Refused subclasses (OperationalCertificateUpdate.ts:64-100 at
// 2fc8945be), the subclass an errors.Is kind ([ErrCertificateUpdateBusy],
// [ErrCertificateUpdateRefused]).
type CertificateUpdateError struct {
	// Outcome is which certificate the peer holds afterwards; zero on an
	// error that is the cause of another.
	Outcome CertificateUpdateOutcome
	// FabricIndexOnPeer is the peer's CurrentFabricIndex, read first of all; 0
	// if that read did not come about or gave no valid index.
	FabricIndexOnPeer datatype.FabricIndex
	// Message is matter.js's message.
	Message string
	// Cause is the underlying error, nil when there is none.
	Cause error

	// kind is ErrCertificateUpdateBusy or ErrCertificateUpdateRefused, nil
	// for the base class.
	kind error
}

func (e *CertificateUpdateError) Error() string {
	if e.Cause != nil {
		return "commissioner: " + e.Message + ": " + e.Cause.Error()
	}
	return "commissioner: " + e.Message
}

// Unwrap makes the kind and the cause match errors.Is and errors.As.
func (e *CertificateUpdateError) Unwrap() []error {
	var out []error
	if e.kind != nil {
		out = append(out, e.kind)
	}
	if e.Cause != nil {
		out = append(out, e.Cause)
	}
	return out
}

// armRefusal reports whether err, a Busy or a Refused error, came before there
// was a fail-safe. Then there is no rollback to wait for. Mirrors matter.js
// OperationalCertificateUpdate.ts:842-847 at 2fc8945be (isArmRefusal).
func armRefusal(err error) bool {
	var e *CertificateUpdateError
	return errors.As(err, &e) && (e.kind == ErrCertificateUpdateBusy || e.kind == ErrCertificateUpdateRefused) //nolint:errorlint // the identity of the kind
}

// ErrFabricChanged reports that the fabric associated with the peer's session has
// changed — the cause an operational certificate update force-closes the
// peer's sessions with (forgetSessions). A request pending on one of
// them fails with an error that matches it under errors.Is; the error's
// text carries the update's reason. It is not transient: it does not match exchange.ErrTransient.
// Mirrors matter.js FabricChangedError, which extends PeerCommunicationError,
// not TransientPeerCommunicationError:
// packages/protocol/src/peer/PeerCommunicationError.ts:105-112 at 2fc8945be (FabricChangedError)
// packages/protocol/src/peer/OperationalCertificateUpdate.ts:790 at 2fc8945be (forgetSessions' disconnect cause)
var ErrFabricChanged = errors.New("commissioner: the session is on another fabric now")

// fabricChangedError is the reason-carrying form of ErrFabricChanged the
// update force-closes the peer's sessions with, the update's reason as
// its text (OperationalCertificateUpdate.ts:790 passes the reason as the
// message).
type fabricChangedError struct{ reason string }

func (e fabricChangedError) Error() string { return "commissioner: " + e.reason }

// Is makes the error match ErrFabricChanged; it matches no other target,
// exchange.ErrTransient among them.
func (fabricChangedError) Is(target error) bool { return target == ErrFabricChanged }

// nocUpdateSeam is what the update reaches the peer through: its invokes
// and reads, the CASE connection, the resumption record's delete and the
// subscriptions' restart. A test replaces them to inject the faults
// matter.js injects in packages/node/test/node/OperationalCertificateUpdateTest.ts
// at 2fc8945be, by replacing
// ClientInteraction.prototype.invoke and read (:304-355,
// :465-498),
// Peer.prototype.connect (:741-749),
// SessionManager.prototype.deleteResumptionRecord (:1567-1570),
// ClientSubscriptions.prototype.closeForPeer (:1571-1576).
// disconnect is the peer's Disconnect; opened, when set, sees each
// interaction the update binds to a session.
type nocUpdateSeam struct {
	invoke                 func(ctx context.Context, ia *interaction.Interaction, ep datatype.EndpointNumber, req spec.RequestPayload, opts interaction.InvokeOptions) (interaction.Result, error)
	read                   func(ctx context.Context, ia *interaction.Interaction, paths []im.ConcreteAttributePath) ([]spec.Node, []bool, error)
	connect                func(ctx context.Context, p *peer.Peer, opts peer.ConnectOptions) (*exchange.Session, error)
	deleteResumptionRecord func(ctx context.Context, a exchange.PeerAddress) error
	closeForPeer           func(a exchange.PeerAddress)
	disconnect             func(ctx context.Context, p *peer.Peer, cause error)
	opened                 func(ia *interaction.Interaction)
}

// defaultNOCUpdateSeam is the seam of c without a test's replacement.
func (c *Commissioner) defaultNOCUpdateSeam() nocUpdateSeam {
	return nocUpdateSeam{
		invoke: func(ctx context.Context, ia *interaction.Interaction, ep datatype.EndpointNumber, req spec.RequestPayload, opts interaction.InvokeOptions) (interaction.Result, error) {
			return ia.Invoke(ctx, ep, req, opts)
		},
		read: func(ctx context.Context, ia *interaction.Interaction, paths []im.ConcreteAttributePath) ([]spec.Node, []bool, error) {
			report, err := ia.Read(ctx, interaction.ReadRequest{Attributes: paths})
			if err != nil {
				return nil, nil, err
			}
			values, ok := valuesAt(report, paths)
			return values, ok, nil
		},
		connect: func(ctx context.Context, p *peer.Peer, opts peer.ConnectOptions) (*exchange.Session, error) {
			return p.Connect(ctx, opts)
		},
		deleteResumptionRecord: func(ctx context.Context, a exchange.PeerAddress) error {
			if c.cfg.Resumption == nil {
				return nil
			}
			_, err := c.cfg.Resumption.DeleteResumptionRecord(ctx, a)
			return err
		},
		disconnect: func(ctx context.Context, p *peer.Peer, cause error) { p.Disconnect(ctx, cause) },
		closeForPeer: func(a exchange.PeerAddress) {
			if c.cfg.Subscriptions != nil {
				c.cfg.Subscriptions.CloseForPeer(a)
			}
		},
	}
}

// nocSeam is the seam the update runs on.
func (c *Commissioner) nocSeam() nocUpdateSeam {
	if s := c.nocSeamOverride.Load(); s != nil {
		return *s
	}
	return c.defaultNOCUpdateSeam()
}

// UpdateOperationalCertificate gives a peer a new key pair and the NOC for it,
// which this controller, as the fabric's CA, issues. What the peer is on the
// fabric does not change: node id, CASE Authenticated Tags, fabric-scoped
// data.
// Mirrors matter.js packages/protocol/src/peer/OperationalCertificateUpdate.ts:158-353
// at 2fc8945be (OperationalCertificateUpdate.update); which situation leads to
// which step is its table (OperationalCertificateUpdate.ts:185-214).
//
// Nothing is armed before one fabric-filtered read of Breadcrumb, NOCs and
// CurrentFabricIndex. A Breadcrumb other than 0 may mean a fail-safe in use on
// the fabric ([ErrCertificateUpdateBusy]). The NOC read has to verify against
// the fabric's root, the fabric id and the peer's node id, and to have the
// CASE Authenticated Tags of the peer's session
// ([ErrCertificateUpdateRefused]).
//
// Then two CASE sessions, each with an interaction of its own that is closed
// after its steps. On the first the fail-safe is armed, with a random
// Breadcrumb other than 0; the DAC is read, for the signature under the CSR;
// then follow CSRRequest (IsForUpdateNOC) and UpdateNOC, which belong on one
// session (§ 11.18.6.7.2). That session is lost with the change of the NOC, so
// the second one is by the new NOC. It reads the three attributes again and
// sends CommissioningComplete only if they show the Breadcrumb it armed with and
// the new NOC, and if UpdateNOC had named our fabric index. If they show
// Breadcrumb 0 and the old NOC, the fail-safe has ended and nothing is sent.
// In any other case, and when CommissioningComplete is refused, the fail-safe
// is ended and a further session reads which NOC the peer has. UpdateNOC, or a
// step after it, may stay without an answer: then the second session's steps
// are tried once more.
//
// After UpdateNOC, after a rollback and on an unknown outcome the peer's
// sessions are given up, its resumption record is dropped and its
// subscriptions are restarted.
//
// ctx is matter.js's abort: it ends the waits for a CASE session and
// decides whether a recovery pass runs (an abort after UpdateNOC skips
// it and reports [CertificateUpdateUnknown]). The commands, the reads and
// every disarm run without ctx's cancel to their own response timeouts, each
// at most commissionbound.UncancelableWait, so a cancel never leaves the peer's fail-safe armed by
// cutting a disarm or UpdateNOC short.
//
// The call is not serialized per peer: two concurrent updates of one peer
// would arm over each other. [client.Registry.UpdateOperationalCertificate]
// is the serialized entry, under the node's fabric-operation lock, as for
// a commission.
//
// Errors: a plain error is for what ends the call before the peer was read.
// Address is not a peer, the commissioner is not the CA of its fabric,
// Failsafe is out of range, there was no CASE session, or ctx ended (the error
// is its cause). From then on it is a [*CertificateUpdateError] with the
// outcome and the peer's CurrentFabricIndex, 0 if that read failed.
func (c *Commissioner) UpdateOperationalCertificate(ctx context.Context, o CertificateUpdateOptions) (CertificateUpdateResult, error) {
	address := o.Address
	// OperationalCertificateUpdate.ts:249-263: the unknown peer, the CA and
	// the fail-safe range, each an ImplementationError.
	p := c.cfg.Peers.Get(address)
	if p == nil {
		return CertificateUpdateResult{}, fmt.Errorf("commissioner: no certificate update for %s, which is no peer of this controller", peerName(address))
	}
	f, err := c.fabricOf(address, o.Fabric)
	if err != nil {
		return CertificateUpdateResult{}, err
	}
	// The root of the fabric must be the CA's (OperationalCertificateUpdate.ts:254-258): matter.js
	// compares the root certificates, this module the root public keys,
	// which a fabric keeps.
	if f.CA == nil || !bytes.Equal(f.CA.RootPublicKey(), f.RootPublicKey) {
		return CertificateUpdateResult{}, fmt.Errorf("commissioner: no certificate update for %s: another controller is the CA of fabric %d", peerName(address), f.FabricIndex)
	}
	failsafe := o.Failsafe
	if failsafe == 0 {
		failsafe = DefaultCertificateUpdateFailsafe
	}
	if failsafe < MinCertificateUpdateFailsafe || failsafe > MaxCertificateUpdateFailsafe {
		return CertificateUpdateResult{}, fmt.Errorf("commissioner: a fail-safe of %s for the certificate update of %s, want %s to %s",
			failsafe, peerName(address), MinCertificateUpdateFailsafe, MaxCertificateUpdateFailsafe)
	}

	u := &nocUpdate{c: c, seam: c.nocSeam(), peer: p, address: address, fabric: f, failsafe: failsafe}
	// OperationalCertificateUpdate.ts:265-269: the first session, then the fail-safe's clock starts —
	// after the connect, before the reads.
	first, err := u.connectCase(ctx, 0)
	if err != nil {
		return CertificateUpdateResult{}, err
	}
	armedAt := c.cfg.Clock.Now()
	failsafeLeft := func() time.Duration {
		return max(failsafe-c.cfg.Clock.Now().Sub(armedAt), 0)
	}
	if u.breadcrumb, err = randomBreadcrumb(c.cfg.Rand); err != nil {
		first.ia.Close(nil)
		return CertificateUpdateResult{}, err
	}
	installed := u.installNewCertificate(ctx, first)
	// OperationalCertificateUpdate.ts:273-275: the first interaction is closed however the steps ended.
	first.ia.Close(nil)

	// OperationalCertificateUpdate.ts:277-285: a refused start throws a Busy or Refused error as it is,
	// anything else the base error: the previous certificate kept.
	if installed.kind == installRefused {
		if armRefusal(installed.cause) {
			var e *CertificateUpdateError
			errors.As(installed.cause, &e)
			e.Outcome = CertificateUpdatePreviousKept
			return CertificateUpdateResult{}, installed.cause
		}
		return CertificateUpdateResult{}, &CertificateUpdateError{
			Outcome: CertificateUpdatePreviousKept, FabricIndexOnPeer: installed.fabricIndex, Cause: installed.cause,
			Message: fmt.Sprintf("The certificate update of %s failed. Its old certificate stays valid", peerName(address)),
		}
	}
	return u.complete(ctx, installed, failsafeLeft)
}

// nocUpdate is one run of the update.
type nocUpdate struct {
	c          *Commissioner
	seam       nocUpdateSeam
	peer       *peer.Peer
	address    exchange.PeerAddress
	fabric     *Fabric
	failsafe   time.Duration
	breadcrumb uint64
}

// complete runs the passes after UpdateNOC and turns their completion
// into the result. Mirrors matter.js OperationalCertificateUpdate.ts:288-352
// at 2fc8945be: pass 1 within the fail-safe left after the margin; one
// recovery pass unless ctx ended; the final switch.
func (u *nocUpdate) complete(ctx context.Context, installed installed, failsafeLeft func() time.Duration) (CertificateUpdateResult, error) {
	address, fabricIndex := u.address, installed.fabricIndex
	var cause error
	if installed.kind == installUnconfirmed {
		cause = installed.cause
	}
	var done *completion
	var err error
	if installed.kind == installInstalled {
		done, err = u.completeUpdate(ctx, installed, connectionTimeoutOf(failsafeLeft()-commissioningCompleteMargin))
		if err != nil {
			cause = err
			done = nil
		}
	}
	recovered := done == nil
	if done == nil && ctx.Err() != nil {
		done = &completion{kind: completionUnknown}
	}
	if done == nil {
		done, err = u.completeUpdate(ctx, installed, 0)
		if err != nil {
			if cause != nil {
				err = &aggregateError{
					message: fmt.Sprintf("A step of the certificate update of %s failed, and so did the recovery", peerName(address)),
					errs:    []error{cause, err},
				}
			}
			done = &completion{kind: completionUnknown, cause: err}
		}
	}

	stepCause := done.cause
	if stepCause == nil {
		stepCause = cause
	}
	switch done.kind {
	case completionCompleted:
		u.c.log.InfoContext(ctx, "matter.controller.noc_update.updated", slog.String("peer", peerName(address)), slog.Bool("recovered", recovered))
		if installed.refusal != nil {
			return CertificateUpdateResult{}, &CertificateUpdateError{
				Outcome: CertificateUpdateNewInPlace, FabricIndexOnPeer: fabricIndex, Cause: installed.refusal,
				Message: fmt.Sprintf("The certificate update of %s failed, and yet the new certificate is valid: somebody else on the fabric sent CommissioningComplete", peerName(address)),
			}
		}
		return CertificateUpdateResult{FabricIndexOnPeer: fabricIndex, OperationalPublicKey: installed.operationalPublicKey}, nil
	case completionReverted:
		return CertificateUpdateResult{}, &CertificateUpdateError{
			Outcome: CertificateUpdateReverted, FabricIndexOnPeer: fabricIndex, Cause: stepCause,
			Message: fmt.Sprintf("The certificate update of %s failed. It has gone back to its old certificate", peerName(address)),
		}
	default:
		u.forgetSessions(ctx, "Nobody knows how the certificate update ended")
		return CertificateUpdateResult{}, &CertificateUpdateError{
			Outcome: CertificateUpdateUnknown, FabricIndexOnPeer: fabricIndex, Cause: stepCause,
			Message: fmt.Sprintf("The certificate update of %s failed, and which certificate it will use is not known. It is the old one after the fail-safe expires, or the new one if a CommissioningComplete, ours or another's on the fabric, arrived before", peerName(address)),
		}
	}
}

// fabricOf is the fabric of address: f when given (it must be the
// address's), else the commissioner's fabric of that index.
func (c *Commissioner) fabricOf(address exchange.PeerAddress, f *Fabric) (*Fabric, error) {
	if f == nil {
		for _, cand := range c.cfg.Fabrics {
			if cand.FabricIndex == address.FabricIndex {
				f = cand
				break
			}
		}
		if f == nil {
			return nil, fmt.Errorf("commissioner: no certificate update for %s: there is no fabric %d", peerName(address), address.FabricIndex)
		}
	}
	if f.FabricIndex != address.FabricIndex {
		return nil, fmt.Errorf("commissioner: no certificate update for %s: it is not on fabric %d", peerName(address), f.FabricIndex)
	}
	return f, nil
}

// connectionTimeoutOf is the connection timeout of a fail-safe budget d.
// matter.js connects with max(d, 0) (OperationalCertificateUpdate.ts:292-295
// at 2fc8945be), where 0 gives up at once (Peer.ts:461-462); a zero
// ConnectionTimeout is the peer set's default here, so an exhausted
// budget is the shortest positive one.
func connectionTimeoutOf(d time.Duration) time.Duration {
	return max(d, time.Nanosecond)
}

// peerName is matter.js PeerAddress.toString, "@<fabric index>:<node id>"
// in hex (packages/protocol/src/peer/PeerAddress.ts:59-62 at 2fc8945be).
func peerName(a exchange.PeerAddress) string {
	return fmt.Sprintf("@%x:%x", a.FabricIndex, a.NodeID)
}

// randomBreadcrumb marks a fail-safe as this update's: a later read of another
// value, or of 0, is not ours. Never 0, which is no mark. Mirrors matter.js
// OperationalCertificateUpdate.ts:540-544 at 2fc8945be (randomBreadcrumb).
func randomBreadcrumb(r io.Reader) (uint64, error) {
	var b [8]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return max(binary.BigEndian.Uint64(b[:]), 1), nil
}

// aggregateError is matter.js MatterAggregateError: a message over the
// errors it holds, each found by errors.Is and errors.As.
type aggregateError struct {
	message string
	errs    []error
}

func (e *aggregateError) Error() string {
	parts := make([]string, 0, len(e.errs)+1)
	parts = append(parts, "commissioner: "+e.message)
	for _, err := range e.errs {
		parts = append(parts, err.Error())
	}
	return strings.Join(parts, "; ")
}

func (e *aggregateError) Unwrap() []error { return e.errs }

// adminSession is a CASE session with the interaction bound to exactly
// it — matter.js AdministratorSession (OperationalCertificateUpdate.ts:802-805
// at 2fc8945be).
type adminSession struct {
	session *exchange.Session
	ia      *interaction.Interaction
}

// connectCase obtains a CASE session with the peer within timeout (0 the
// peer set's default) and binds an interaction to it; a cancel of ctx
// while or before the session is obtained returns its cause and sends
// nothing. Mirrors matter.js OperationalCertificateUpdate.ts:807-824 at
// 2fc8945be (connectCase): the abort is checked again after the connect
// (:814).
func (u *nocUpdate) connectCase(ctx context.Context, timeout time.Duration) (adminSession, error) {
	s, err := u.seam.connect(ctx, u.peer, peer.ConnectOptions{ConnectionTimeout: timeout})
	if ctx.Err() != nil {
		return adminSession{}, context.Cause(ctx)
	}
	if err != nil {
		return adminSession{}, err
	}
	if !s.IsSecure() || s.FabricIndex() == 0 {
		return adminSession{}, fmt.Errorf("commissioner: no CASE session with %s", peerName(u.address))
	}
	ia := u.c.sessionInteraction(u.peer.Exchanges(), s)
	if u.seam.opened != nil {
		u.seam.opened(ia)
	}
	return adminSession{session: s, ia: ia}, nil
}

// forgetSessions is for a peer that has just dropped its sessions with us, or
// may have, and does not say so. Ours are closed, the resumption record
// belongs to a certificate that is gone, and the subscriptions start anew at
// once, not after a timeout. A step that fails is logged and the next runs.
// Mirrors matter.js OperationalCertificateUpdate.ts:784-800 at 2fc8945be
// (forgetSessions).
//
// The disconnect waits for the peer's connection process to end after its
// cancel (client/peer stopConnecting) under a context no cancel of ctx ends,
// bounded by forgetDisconnectBound so a process slow to stop cannot hold the
// update; the sessions are given up either way.
func (u *nocUpdate) forgetSessions(ctx context.Context, reason string) {
	dctx, cancel := clock.WithTimeout(context.WithoutCancel(ctx), u.c.cfg.Clock, forgetDisconnectBound)
	u.seam.disconnect(dctx, u.peer, fabricChangedError{reason: reason})
	cancel()
	if err := u.seam.deleteResumptionRecord(context.WithoutCancel(ctx), u.address); err != nil {
		u.c.log.InfoContext(dctx, "matter.controller.noc_update.resumption_delete_failed", slog.String("peer", peerName(u.address)), slog.Any("err", err))
	}
	u.seam.closeForPeer(u.address)
}

// installKind is how far installNewCertificate came: not to a new NOC, perhaps
// to one, or to one. Mirrors matter.js InstalledCertificate
// (OperationalCertificateUpdate.ts:356-360 at 2fc8945be).
type installKind int

const (
	installRefused installKind = iota
	installUnconfirmed
	installInstalled
)

// installed is the result of installNewCertificate.
type installed struct {
	kind  installKind
	cause error
	// fabricIndex is the CurrentFabricIndex read before arming, 0 when
	// the read failed.
	fabricIndex datatype.FabricIndex
	// nocValue is the new NOC and operationalPublicKey its key; previousNOC is
	// the one that was verified before (all set unless refused).
	nocValue, operationalPublicKey, previousNOC []byte
	// refusal is why the update must not commit the new NOC;
	// CommissioningComplete is then never sent.
	refusal error
}

// invoke sends one command on the root endpoint over ia, under a context
// no cancel ends (commissionbound.Uncancelable).
func (u *nocUpdate) invoke(ctx context.Context, ia *interaction.Interaction, req spec.RequestPayload, extended bool) (interaction.Result, error) {
	return commissionbound.Uncancelable(ctx, u.c.cfg.Clock, func(ctx context.Context) (interaction.Result, error) {
		return u.seam.invoke(ctx, ia, rootEndpoint, req, interaction.InvokeOptions{ExtendedFailSafeTimeout: extended})
	})
}

// responseOf decodes a command's response fields; a bare success status
// in its place is unexpected data. Mirrors matter.js
// OperationalCertificateUpdate.ts:913-922 at 2fc8945be (responseOf).
func responseOf(res interaction.Result, command string, decode func(spec.Node) error) error {
	if !res.HasFields {
		return fmt.Errorf("%w: only a status came back for %s", errUnexpectedResponse, command)
	}
	return response(res, command, decode)
}

// receivedStatus reports whether err is a status the peer sent in place
// of the response — matter.js ReceivedStatusResponseError
// (packages/protocol/src/action/response/ResultStatus.ts:26-35 at
// 2fc8945be): the client's *interaction.StatusError, which only a status
// decoded from the peer's message produces.
func receivedStatus(err error) bool {
	var se *interaction.StatusError
	return errors.As(err, &se)
}

// installNewCertificate is everything on the first session, from the read
// before the fail-safe to UpdateNOC. The CASE Authenticated Tags of the new
// NOC are those of the old one, which is why the old one has to verify first.
// What goes wrong up to there, a Breadcrumb other than 0 included, leaves no
// fail-safe; what goes wrong between ArmFailSafe and UpdateNOC, or is
// UpdateNOC's refusal, ends the fail-safe on s. Mirrors matter.js
// OperationalCertificateUpdate.ts:382-532 at 2fc8945be
// (installNewCertificate).
func (u *nocUpdate) installNewCertificate(ctx context.Context, s adminSession) installed {
	addr := peerName(u.address)
	// OperationalCertificateUpdate.ts:388-395: the start read; nothing armed.
	state, err := u.certificateState(ctx, s.ia)
	if err == nil {
		err = state.startState(addr)
	}
	if err != nil {
		return installed{kind: installRefused, cause: err}
	}
	fabricIndex := state.fabricIndex
	// OperationalCertificateUpdate.ts:397-408: the reported NOC verified first.
	previousNOC, previousCATs, err := u.verifiedCurrentNOC(state.nocs, s.session.CaseAuthenticatedTags())
	if err != nil {
		return installed{kind: installRefused, fabricIndex: fabricIndex, cause: &CertificateUpdateError{
			kind: ErrCertificateUpdateRefused, FabricIndexOnPeer: fabricIndex, Cause: err,
			Message: fmt.Sprintf("No certificate update for %s: the certificate it shows as its own does not verify", addr),
		}}
	}
	// OperationalCertificateUpdate.ts:410-419: Breadcrumb not 0 — another operation may hold the fail-safe.
	if *state.breadcrumb != 0 {
		return installed{kind: installRefused, fabricIndex: fabricIndex, cause: &CertificateUpdateError{
			kind: ErrCertificateUpdateBusy, FabricIndexOnPeer: fabricIndex,
			Message: fmt.Sprintf("No certificate update for %s now: its Breadcrumb is %d, a sign that its fail-safe is in use on this fabric. Try again later", addr, *state.breadcrumb),
		}}
	}

	// The arm (OperationalCertificateUpdate.ts:421-428): an error code armed
	// nothing, any other failure owes a disarm.
	if err := u.armFailsafe(ctx, s.ia, fabricIndex); err != nil {
		if !armRefusal(err) {
			u.disarmFailsafe(ctx, s.ia)
		}
		return installed{kind: installRefused, fabricIndex: fabricIndex, cause: err}
	}

	// OperationalCertificateUpdate.ts:431-480: the DAC, the CSR, its check against the DAC and the session's
	// challenge, the NOC; a failure disarms.
	nocValue, operationalKey, err := u.issueCertificate(ctx, s, previousCATs)
	if err != nil {
		u.disarmFailsafe(ctx, s.ia)
		return installed{kind: installRefused, fabricIndex: fabricIndex, cause: err}
	}
	cert := installed{fabricIndex: fabricIndex, nocValue: nocValue, operationalPublicKey: operationalKey, previousNOC: previousNOC}

	// UpdateNOC (OperationalCertificateUpdate.ts:482-504). If the peer answers
	// with a status it refused, and the fail-safe is ended. With any other
	// error it is open which NOC the peer has: the answer can be lost with the
	// session after the new one was taken.
	var icac *[]byte
	if v := u.fabric.CA.ICACCert(); v != nil {
		icac = &v
	}
	res, err := u.invoke(ctx, s.ia, opcredsdef.UpdateNocRequest{NocValue: nocValue, IcacValue: icac}, true)
	var nr nocResponse
	if err == nil {
		err = responseOf(res, "UpdateNOC", func(n spec.Node) (err error) {
			nr, err = decodeNOCResponse(n)
			return err
		})
	}
	if err != nil {
		if receivedStatus(err) {
			u.disarmFailsafe(ctx, s.ia)
			return installed{kind: installRefused, fabricIndex: fabricIndex, cause: err}
		}
		cert.kind, cert.cause = installUnconfirmed, err
		return cert
	}

	// OperationalCertificateUpdate.ts:506-518: a status code other than OK refused it.
	if nr.status != nocStatusOk {
		u.disarmFailsafe(ctx, s.ia)
		msg := fmt.Sprintf("UpdateNOC failed with %s (%d)", nocStatusName(nr.status), nr.status)
		if nr.debugText != nil && *nr.debugText != "" {
			msg += ", " + deviceText(*nr.debugText)
		}
		return installed{kind: installRefused, fabricIndex: fabricIndex, cause: &CertificateUpdateError{FabricIndexOnPeer: fabricIndex, Message: msg}}
	}

	// UpdateNOC leaves the fabric index as it is (§ 11.18.6.9), so an OK with
	// another one, or with none, was not for our fabric
	// (OperationalCertificateUpdate.ts:520-529).
	cert.kind = installInstalled
	if nr.fabricIndex == nil || *nr.fabricIndex != fabricIndex {
		answered := "none"
		if nr.fabricIndex != nil {
			answered = strconv.FormatUint(uint64(*nr.fabricIndex), 10)
		}
		cert.refusal = &CertificateUpdateError{
			FabricIndexOnPeer: fabricIndex,
			Message:           fmt.Sprintf("UpdateNOC succeeded on fabric index %s, but CurrentFabricIndex was %d", answered, fabricIndex),
		}
	}
	return cert
}

// issueCertificate is the DAC, the CSR and the NOC of
// OperationalCertificateUpdate.ts:431-475 at 2fc8945be: the DAC's key
// (:432-445), a CSRRequest with a 32-byte nonce and IsForUpdateNOC
// (:447-460), the CSR checked against the session's attestation
// challenge, the nonce and the DAC key (:461-464, NocsrValidator.validate),
// and a NOC for the CSR's key with the peer's node id, the fabric id and
// the previous NOC's CASE Authenticated Tags (:465-475).
func (u *nocUpdate) issueCertificate(ctx context.Context, s adminSession, cats []uint32) (noc, operationalKey []byte, err error) {
	res, err := u.invoke(ctx, s.ia, opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeDacCertificate}, true)
	if err != nil {
		return nil, nil, err
	}
	var dac []byte
	if err := responseOf(res, "CertificateChainRequest", func(n spec.Node) (err error) {
		dac, err = decodeCertificateChainResponse(n)
		return err
	}); err != nil {
		return nil, nil, err
	}
	dacKey, err := dacKeyOf(dac)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, csrNonceSize)
	if _, err := io.ReadFull(u.c.cfg.Rand, nonce); err != nil {
		return nil, nil, err
	}
	forUpdate := true
	res, err = u.invoke(ctx, s.ia, opcredsdef.CsrRequestRequest{CsrNonce: nonce, IsForUpdateNoc: &forUpdate}, true)
	if err != nil {
		return nil, nil, err
	}
	var csr attestation.NOCSRResponse
	if err := responseOf(res, "CSRRequest", func(n spec.Node) (err error) {
		csr, err = decodeCSRResponse(n)
		return err
	}); err != nil {
		return nil, nil, err
	}
	operationalKey, err = attestation.ValidateNOCSR(
		attestation.NOCSRContext{Challenge: s.session.AttestationChallenge(), CSRNonce: nonce, DACPublicKey: dacKey},
		csr,
	)
	if err != nil {
		return nil, nil, err
	}
	noc, err = u.fabric.CA.GenerateNOC(ctx, operationalKey, u.fabric.FabricID, u.address.NodeID, cats)
	if err != nil {
		return nil, nil, err
	}
	return noc, operationalKey, nil
}

// armFailsafe arms the update's fail-safe with its Breadcrumb; an error
// code is a Busy (BusyWithOtherAdmin) or Refused error carrying
// fabricIndex. Mirrors matter.js OperationalCertificateUpdate.ts:849-877
// at 2fc8945be (armFailsafe): the expiry in whole seconds, rounded up, and
// no extended response timeout.
func (u *nocUpdate) armFailsafe(ctx context.Context, ia *interaction.Interaction, fabricIndex datatype.FabricIndex) error {
	expiry := uint16((u.failsafe + time.Second - 1) / time.Second) //nolint:gosec // bounded by MaxCertificateUpdateFailsafe
	res, err := u.invoke(ctx, ia, gencomm.ArmFailSafeRequest{ExpiryLengthSeconds: expiry, Breadcrumb: u.breadcrumb}, false)
	if err != nil {
		return err
	}
	var resp gencomm.ArmFailSafeResponse
	if err := responseOf(res, "ArmFailSafe", resp.DecodeTLV); err != nil {
		return err
	}
	addr := peerName(u.address)
	if resp.ErrorCode == gencomm.CommissioningErrorOk {
		return nil
	}
	if resp.ErrorCode == gencomm.CommissioningErrorBusyWithOtherAdmin {
		return &CertificateUpdateError{
			kind: ErrCertificateUpdateBusy, FabricIndexOnPeer: fabricIndex,
			Message: fmt.Sprintf("No certificate update for %s now: it answered BusyWithOtherAdmin, for a fail-safe of another administrator or an open commissioning window. Try again later", addr),
		}
	}
	return &CertificateUpdateError{
		kind: ErrCertificateUpdateRefused, FabricIndexOnPeer: fabricIndex,
		Message: fmt.Sprintf("No certificate update for %s: it refused ArmFailSafe with %s", addr, commissioningErrorText(resp.ErrorCode, resp.DebugText)),
	}
}

// disarmFailsafe has the peer roll back now, by ArmFailSafe with expiry 0 and
// Breadcrumb 0 and with no extended response timeout, and reports whether it
// agreed. If it did not, the peer rolls back later, by the fail-safe's timer,
// so that is logged and no more. Mirrors matter.js
// OperationalCertificateUpdate.ts:879-907 at 2fc8945be (disarmFailsafe).
func (u *nocUpdate) disarmFailsafe(ctx context.Context, ia *interaction.Interaction) bool {
	res, err := u.invoke(ctx, ia, gencomm.ArmFailSafeRequest{}, false)
	var resp gencomm.ArmFailSafeResponse
	if err == nil {
		err = responseOf(res, "ArmFailSafe", resp.DecodeTLV)
	}
	if err == nil {
		if resp.ErrorCode == gencomm.CommissioningErrorOk {
			return true
		}
		err = errors.New(commissioningErrorText(resp.ErrorCode, resp.DebugText))
	}
	u.c.log.InfoContext(ctx, "matter.controller.noc_update.disarm_failed", slog.String("peer", peerName(u.address)), slog.Any("err", err))
	return false
}

// commissioningErrorText is "<name> (<code>)[, <debug text>]" —
// OperationalCertificateUpdate.ts:909-911 at 2fc8945be.
func commissioningErrorText(code gencomm.CommissioningErrorEnum, debugText string) string {
	text := fmt.Sprintf("%s (%d)", enumName(gencomm.CommissioningErrorEnumDef, uint64(code)), code)
	if debugText != "" {
		text += ", " + deviceText(debugText)
	}
	return text
}

// completionKind is matter.js Completion's kind
// (OperationalCertificateUpdate.ts:547 at 2fc8945be).
type completionKind int

const (
	completionCompleted completionKind = iota
	completionReverted
	completionUnknown
)

// completion is the result of completeUpdate.
type completion struct {
	kind  completionKind
	cause error
}

// disarmed is the fail-safe ended while the peer had the new NOC: whether it
// is still there has to be read (OperationalCertificateUpdate.ts:549-554).
type disarmed struct {
	confirmed bool
	cause     error
}

// completeUpdate commits the new NOC or disarms (commitOrDisarm). A disarm
// leaves the outcome open; the certificate the peer then reports over a further
// session settles it. An error is a peer out of reach, a failed read or an
// unanswered CommissioningComplete; where the peer had refused to commit and
// the later read failed too, it holds both. timeout is the connection timeout,
// 0 the default. Mirrors matter.js OperationalCertificateUpdate.ts:556-628 at
// 2fc8945be (completeUpdate).
func (u *nocUpdate) completeUpdate(ctx context.Context, cert installed, timeout time.Duration) (*completion, error) {
	u.forgetSessions(ctx, "The peer has a new certificate")
	done, ended, err := u.commitOrDisarm(ctx, cert, timeout)
	if err != nil || done != nil {
		return done, err
	}
	// Nothing is sent but the read, also after a disarm the peer did not
	// confirm, as in matter.js.
	u.forgetSessions(ctx, "The peer may be back at its old certificate")
	state, err := u.readState(ctx, timeout)
	if err != nil {
		if ended.cause == nil {
			return nil, err
		}
		return nil, &aggregateError{
			message: fmt.Sprintf("CommissioningComplete failed, and %s did not tell which certificate it has now", peerName(u.address)),
			errs:    []error{ended.cause, err},
		}
	}
	held := state.heldNOC(cert)
	zero := state.breadcrumb != nil && *state.breadcrumb == 0
	switch {
	case zero && held == heldPrevious:
		return &completion{kind: completionReverted, cause: ended.cause}, nil
	case zero && held == heldNew && ended.confirmed:
		return &completion{kind: completionCompleted}, nil
	}
	return &completion{kind: completionUnknown, cause: ended.cause}, nil
}

// commitOrDisarm opens a CASE session and reads on it what the peer holds. It
// sends CommissioningComplete when that is the new NOC, under the Breadcrumb
// this update armed with, and nothing speaks against the NOC. done is the outcome where this session tells
// it: the peer committed, or it holds its previous NOC and no fail-safe is
// left. In every other case the fail-safe is disarmed, done is nil and ended
// says how that went. matter.js asks for the new NOC first; a peer holds one or
// the other, so the order decides nothing.
func (u *nocUpdate) commitOrDisarm(ctx context.Context, cert installed, timeout time.Duration) (done *completion, ended disarmed, err error) {
	s, err := u.connectCase(ctx, timeout)
	if err != nil {
		return nil, disarmed{}, err
	}
	defer s.ia.Close(nil)
	state, err := u.certificateState(ctx, s.ia)
	if err != nil {
		return nil, disarmed{}, err
	}
	held := state.heldNOC(cert)
	if state.breadcrumb != nil && *state.breadcrumb == 0 && held == heldPrevious {
		return &completion{kind: completionReverted}, disarmed{}, nil
	}
	if state.breadcrumb != nil && *state.breadcrumb == u.breadcrumb && held == heldNew {
		ended.cause = cert.refusal
		if ended.cause == nil {
			resp, refusal, err := u.commissioningComplete(ctx, s.ia)
			switch {
			case err != nil:
				return nil, disarmed{}, err
			case refusal != nil:
				ended.cause = refusal
			case resp.ErrorCode == gencomm.CommissioningErrorOk:
				return &completion{kind: completionCompleted}, disarmed{}, nil
			default:
				ended.cause = &CertificateUpdateError{
					FabricIndexOnPeer: cert.fabricIndex,
					Message:           "CommissioningComplete failed with " + commissioningErrorText(resp.ErrorCode, resp.DebugText),
				}
			}
		}
	}
	ended.confirmed = u.disarmFailsafe(ctx, s.ia)
	return nil, ended, nil
}

// readState reads the certificate state over a new CASE session.
func (u *nocUpdate) readState(ctx context.Context, timeout time.Duration) (certificateState, error) {
	s, err := u.connectCase(ctx, timeout)
	if err != nil {
		return certificateState{}, err
	}
	defer s.ia.Close(nil)
	return u.certificateState(ctx, s.ia)
}

// commissioningComplete sends CommissioningComplete with the extended
// response timeout; a status the peer sent in place of the response is
// returned as refusal, not as error. It fails when no answer arrives, the
// answer lacks the command's response or is a bare success status.
// Mirrors matter.js OperationalCertificateUpdate.ts:630-651 at 2fc8945be
// (commissioningComplete).
func (u *nocUpdate) commissioningComplete(ctx context.Context, ia *interaction.Interaction) (resp gencomm.CommissioningCompleteResponse, refusal, err error) {
	res, err := u.invoke(ctx, ia, gencomm.CommissioningCompleteRequest{}, true)
	if err == nil {
		err = responseOf(res, "CommissioningComplete", resp.DecodeTLV)
	}
	if err != nil && receivedStatus(err) {
		return resp, err, nil
	}
	return resp, nil, err
}

// certificateState is what the update reads of the accessing fabric:
// Breadcrumb, the NOCs and CurrentFabricIndex, each nil when the peer
// reported no value — matter.js CertificateState
// (OperationalCertificateUpdate.ts:659-668 at 2fc8945be).
type certificateState struct {
	breadcrumb  *uint64
	nocs        []operationalCertificate
	hasNOCs     bool
	fabricIndex datatype.FabricIndex
	// hasFabricIndex is CurrentFabricIndex reported as a number.
	hasFabricIndex bool
}

// operationalCertificate is one entry of the NOCs attribute.
type operationalCertificate struct {
	noc, icac []byte
}

// certificateState reads, in one request and filtered to our fabric, what the
// decisions of the update rest on: Breadcrumb, NOCs, CurrentFabricIndex. The
// caller's cancel does not end it. What has the wrong type is as if not
// reported, and a NOCs entry without the octet string of a NOC is left out.
// Mirrors matter.js OperationalCertificateUpdate.ts:736-775 at 2fc8945be
// (certificateState).
func (u *nocUpdate) certificateState(ctx context.Context, ia *interaction.Interaction) (certificateState, error) {
	var ok []bool
	values, err := commissionbound.Uncancelable(ctx, u.c.cfg.Clock, func(ctx context.Context) (values []spec.Node, err error) {
		values, ok, err = u.seam.read(ctx, ia, []im.ConcreteAttributePath{
			rootAttr(gencomm.ClusterID, gencomm.AttrBreadcrumb),
			rootAttr(opCredsCluster, opcredsdef.AttrNocs),
			rootAttr(opCredsCluster, opcredsdef.AttrCurrentFabricIndex),
		})
		return values, err
	})
	if err != nil {
		return certificateState{}, err
	}
	var st certificateState
	if ok[0] {
		if v, err := spec.DecodeUint[uint64](64)(values[0]); err == nil {
			st.breadcrumb = &v
		}
	}
	if ok[1] && (values[1].El.Type == tlv.TypeArray || values[1].El.Type == tlv.TypeList) {
		st.hasNOCs = true
		st.nocs = []operationalCertificate{}
		for _, entry := range values[1].Children {
			if e, ok := nocEntry(entry); ok {
				st.nocs = append(st.nocs, e)
			}
		}
	}
	if ok[2] {
		if v, err := spec.DecodeUint[uint64](64)(values[2]); err == nil {
			st.hasFabricIndex = true
			// An index out of a fabric index's range is reported as
			// invalid by startState.
			st.fabricIndex = datatype.FabricIndex(min(v, 0xFF)) //nolint:gosec // bounded
		}
	}
	return st, nil
}

// nocEntry is a NOCs entry whose field 1 is an octet string, with its ICAC
// when field 2 is one.
func nocEntry(n spec.Node) (operationalCertificate, bool) {
	if n.El.Type != tlv.TypeStructure {
		return operationalCertificate{}, false
	}
	var e operationalCertificate
	var found bool
	for _, f := range n.Children {
		b, err := spec.DecodeBytes(f)
		if f.El.Tag.Kind != tlv.TagKindContext || err != nil {
			continue
		}
		switch f.El.Tag.Number {
		case 1:
			e.noc, found = b, true
		case 2:
			e.icac = b
		}
	}
	return e, found
}

// startState refuses to begin on a guess: each of the three values has to have
// been reported, and CurrentFabricIndex has to be one a fabric can have.
// Mirrors matter.js OperationalCertificateUpdate.ts:688-701 at 2fc8945be
// (readStartState).
func (st certificateState) startState(addr string) error {
	switch {
	case st.breadcrumb == nil:
		return fmt.Errorf("%w: %s reported no Breadcrumb value", errUnexpectedResponse, addr)
	case !st.hasNOCs:
		return fmt.Errorf("%w: %s reported no NOCs value", errUnexpectedResponse, addr)
	case !st.hasFabricIndex:
		return fmt.Errorf("%w: %s reported CurrentFabricIndex none", errUnexpectedResponse, addr)
	case st.fabricIndex < 1 || st.fabricIndex > 254:
		return fmt.Errorf("%w: %s reported CurrentFabricIndex %d", errUnexpectedResponse, addr, st.fabricIndex)
	}
	return nil
}

// held is which certificate a state shows as the fabric's only NOC.
type held int

const (
	heldOther held = iota
	heldNew
	heldPrevious
)

// heldNOC says which certificate st found on the peer. It is the new or the
// old one only when NOCs has a single entry that is byte for byte that
// certificate; all else is heldOther. Mirrors matter.js
// OperationalCertificateUpdate.ts:670-686 at 2fc8945be (heldNoc).
func (st certificateState) heldNOC(cert installed) held {
	if len(st.nocs) != 1 {
		return heldOther
	}
	switch noc := st.nocs[0].noc; {
	case bytes.Equal(noc, cert.nocValue):
		return heldNew
	case bytes.Equal(noc, cert.previousNOC):
		return heldPrevious
	}
	return heldOther
}

// verifiedCurrentNOC decides which CASE Authenticated Tags the new NOC gets.
// They are taken from the NOC in the peer's NOCs, and the peer can write there
// what it likes, so before our CA signs them again: there is exactly one NOC,
// it chains to the fabric's root and has the fabric's id and the peer's node
// id, or the peer could give itself a tag. And its tags are sessionCATs, those
// of the CASE session, or the peer could show an old NOC of its own, by our CA
// and valid, to get back a tag that was taken from it. Mirrors matter.js
// OperationalCertificateUpdate.ts:703-734 at 2fc8945be (verifiedCurrentNoc),
// with Fabric.verifyCredentials
// (packages/protocol/src/fabric/Fabric.ts:359-369) as the fabric's verifier.
func (u *nocUpdate) verifiedCurrentNOC(nocs []operationalCertificate, sessionCATs []uint32) (noc []byte, cats []uint32, err error) {
	if len(nocs) != 1 {
		return nil, nil, fmt.Errorf("%w: %d NOCs in the peer's list, want the one of our fabric", errUnexpectedResponse, len(nocs))
	}
	noc, icac := nocs[0].noc, nocs[0].icac
	v := u.fabric.Verifier
	if v == nil {
		return nil, nil, errors.New("commissioner: the fabric has no certificate verifier")
	}
	subject, err := v.Verify(noc, icac)
	if err != nil {
		return nil, nil, err
	}
	if subject.NodeID != u.address.NodeID || subject.FabricID != u.fabric.FabricID {
		return nil, nil, fmt.Errorf("%w: the NOC in the peer's list names node %016X of fabric %d, the peer is node %016X of fabric %d",
			errUnexpectedResponse, subject.NodeID, subject.FabricID, u.address.NodeID, u.fabric.FabricID)
	}
	cats = subject.CATs
	if len(cats) != len(sessionCATs) || slices.ContainsFunc(cats, func(t uint32) bool { return !slices.Contains(sessionCATs, t) }) {
		return nil, nil, fmt.Errorf("%w: the NOC in the peer's list has the CATs %s, the peer's CASE session %s",
			errUnexpectedResponse, catList(cats), catList(sessionCATs))
	}
	return noc, cats, nil
}

// catList is a list of CASE Authenticated Tags for a message, "none" for
// none.
func catList(cats []uint32) string {
	if len(cats) == 0 {
		return "none"
	}
	parts := make([]string, len(cats))
	for i, t := range cats {
		parts[i] = fmt.Sprintf("0x%08X", t)
	}
	return strings.Join(parts, ", ")
}
