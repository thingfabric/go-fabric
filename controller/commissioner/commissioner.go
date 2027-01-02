// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/ControllerCommissioner.ts (matter.js) — pin lifts are followed function by function.

package commissioner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/commissionbound"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// Defaults of the commissioner. Mirrors matter.js
// packages/protocol/src/peer/ControllerCommissioner.ts:130
// (DEFAULT_CASE_CONNECTION_TIMEOUT = 255 s), :287 (the PASE budget,
// 30 s), :679-680 (regulatory location Outdoor, country "XX") and :768
// (a NoSharedTrustRoots retry after 15 s) at 2fc8945be.
const (
	DefaultCASEConnectionTimeout = 255 * time.Second
	DefaultPASETimeout           = 30 * time.Second
	DefaultRegulatoryLocation    = gencomm.RegulatoryLocationTypeOutdoor
	DefaultRegulatoryCountryCode = "XX"
	noSharedTrustRootsRetry      = 15 * time.Second
)

// Context is what a [Commissioner] works with — matter.js
// ControllerCommissionerContext (ControllerCommissioner.ts:230-237).
type Context struct {
	// Exchanges is the controller's exchange manager. Required.
	Exchanges *exchange.Manager
	// Peers is the peer set the commissioned node joins. Required.
	Peers *peer.Set
	// Attestation is the trust store of the attestation check. Required:
	// attestation.Unchecked() checks without one (matter.js without a
	// DclCertificateService); nil is refused, so checking no chain is
	// never the result of a field left unset.
	Attestation attestation.PAAStore
	// Logger receives the commissioning log; nil discards it.
	Logger *slog.Logger
	// Clock paces the PASE connection and the failsafe; nil is the system
	// clock.
	Clock clock.Clock
	// Rand is the randomness of the nonces and the node ids; nil is
	// crypto/rand.
	Rand io.Reader
	// Subscriptions is the controller's subscription registry: when set,
	// New registers its handler of the reports peers push on Exchanges
	// (matter.js Peers.#configureInteractionServer,
	// packages/node/src/node/client/Peers.ts:579) and [Commissioner.Interaction]
	// binds it.
	Subscriptions *interaction.Subscriptions
	// Fabrics are the fabrics a peer may open CASE to us on: when set, New
	// registers a CASE responder answering for them (matter.js's
	// SecureChannelProtocol creates the CaseServer,
	// securechannel/SecureChannelProtocol.ts:95-99), and every session it
	// establishes joins Peers (Set.Adopt) — the session a restarted node
	// re-establishes its subscriptions on.
	Fabrics []*Fabric
	// Resumption holds the CASE responder's resumption records, usually the
	// peer set's store; nil keeps none.
	Resumption handshake.ResumptionStore
	// Scanners are the scanners that may still hold a commissioned
	// device's advertisement — matter.js's ScannerSet
	// (ControllerCommissioner.ts:348-365 at 2fc8945be); nil is none.
	Scanners []CommissionedScanner
}

// CommissionedScanner is a scanner with a memory of the devices it saw, which
// a commissioned one should leave: until it opens a window again there is
// nothing to commission. Mirrors matter.js Scanner.forgetCommissionedDevice
// (common/Scanner.ts); of its scanners the BLE one has it, here
// controller/ble.Scanner.ForgetCommissioned, and the mDNS one does not.
type CommissionedScanner interface {
	ForgetCommissioned(peripheralAddresses []string, identity *discovery.CommissionedIdentity)
}

// Channel is a commissioning channel other than the controller's UDP
// socket: a BLE connection's BTP session (controller/ble.Channel) —
// matter.js's BLE paseChannel (ControllerCommissioner.ts:465-472). PASE
// runs on its exchange manager over the channel's BLE route, whose carrier
// is reliable, so no MRP runs (exchange.Session.UsesMRP).
type Channel interface {
	// Exchanges is the manager whose sessions run over the channel. When
	// the channel is lost during PASE the commissioner closes it, which
	// ends the handshake at once (establishOverChannel).
	Exchanges() *exchange.Manager
	// Route is the BLE route that manager names the peer by.
	Route() route.Route
	// Closed is closed when the channel is gone.
	Closed() <-chan struct{}
	// ClosedCause is the error the PASE session over a lost channel ends
	// with (matter.js BleChannelClosedError, packages/protocol/src/ble/Ble.ts:25-30).
	ClosedCause() error
	// Close closes the channel, releasing it even when ctx is already
	// done; ctx bounds only the wait for the channel's goroutines
	// (exchange.Channel's contract, ADR 0026 principle 5).
	Close(ctx context.Context) error
	// PeripheralAddress is the BLE address the peripheral was reached at
	// (controller/ble.Channel), empty when the channel names none. The
	// scanners forget a commissioned device by it
	// (Commissioner.forgetCommissioned); a method of the channel, so a
	// wrapper cannot drop it.
	PeripheralAddress() string
}

// Options configures [Commissioner.Commission] — matter.js
// LocatedNodeCommissioningOptions (ControllerCommissioner.ts:139-175)
// with CommissioningOptions (:69-125), without the OTA provider option.
type Options struct {
	// Fabric is the fabric to commission into. Required.
	Fabric *Fabric
	// Logger, when set, receives this commissioning's log in place of the
	// commissioner's: PASE and the flow. A host binds it to the attempt
	// (the controller's diagnostic report does); nil is the
	// commissioner's logger.
	Logger *slog.Logger
	// Passcode is the device's setup passcode. Required.
	Passcode uint32
	// NodeID is the node id to assign; 0 draws a random operational node
	// id no peer of the fabric has (ControllerCommissioner.ts:645-658). A
	// peer's id, and the fabric's RootNodeID, is [ErrNodeIDConflict]. Do not
	// reuse the id of a device that was forgotten and may still be on the
	// fabric: when the new device's commissioning stays unfinished
	// ([UnconfirmedError]), client.Registry.ResumeCommissioning may reach the
	// former device at that id and adopt it as the new one.
	NodeID datatype.NodeID
	// Addresses are the device's addresses. Required unless Channel is set.
	Addresses []*net.UDPAddr
	// AddressChanges, when set, streams the device's addresses while PASE is
	// attempted ([discovery.Scanner.AddressChanges]): one that is added joins
	// Addresses, behind them and once, so a device found with an address that
	// does not work is commissioned at one learned later. ctx ends with the
	// attempts. While the channel is open and no address has answered, PASE
	// waits for a further one until Timeout; a source with nothing to offer
	// returns a closed channel. It is used only with DiscoveryData that names
	// the device.
	AddressChanges func(ctx context.Context) <-chan discovery.AddressChange
	// Channel, when set, is the commissioning channel PASE runs over
	// instead of Addresses: a BLE peripheral's (matter.js's BLE address,
	// ControllerCommissioner.ts:465-472). The flow then configures the
	// operational network (ControllerCommissioningFlow.ts:624-649), and
	// Commission closes the channel with the PASE session.
	Channel Channel
	// WiFiNetwork, when set, is the Wi-Fi network the device is to join
	// (wifiNetwork, ControllerCommissioningFlow.ts:102-105).
	WiFiNetwork *WiFiNetwork
	// ThreadNetwork, when set, is the Thread network the device is to
	// join (threadNetwork, ControllerCommissioningFlow.ts:110-113).
	ThreadNetwork *ThreadNetwork
	// DiscoveryData is the device as discovery found it, nil when unknown. Its
	// TXT parameters seed the PASE session
	// (ControllerCommissioner.ts:477-486), and its instance id makes the
	// addresses one device's (:623-642).
	DiscoveryData *discovery.Device
	// Timeout is the PASE budget across every address; 0 is
	// [DefaultPASETimeout].
	Timeout time.Duration
	// ClaimNodeIDAfterPASE, when set, returns the node id once PASE is
	// established; false cancels the commissioning (ControllerCommissioner.ts:306-315). ctx is
	// Commission's, with its cancellation: a provider whose answer the
	// commissioning waits for.
	ClaimNodeIDAfterPASE func(ctx context.Context) (datatype.NodeID, bool)
	// RegulatoryLocation is used when the device is IndoorOutdoor; nil is
	// [DefaultRegulatoryLocation].
	RegulatoryLocation *gencomm.RegulatoryLocationTypeEnum
	// RegulatoryCountryCode is the country; "" is
	// [DefaultRegulatoryCountryCode].
	RegulatoryCountryCode string
	// Time, when set, is the time step 8.2 gives a device that has the
	// TimeSynchronization cluster, so that it can judge certificates and
	// schedules from the start. nil sends nothing, as matter.js, whose step
	// is a stub (#synchronizeTime, ControllerCommissioningFlow.ts:1306-1318
	// at 2fc8945be).
	// Here it is connectedhomeip's (BD-chip-Commissioner-SynchronizeTime). A
	// device that refuses the time or does not answer is commissioned all
	// the same. Its Floor is the only lower bound of the clock here: that
	// of the root certificate is the controller's, which sets it.
	Time *timesync.Source
	// TermsAndConditions, when set, is the acknowledgement the flow sends
	// with SetTCAcknowledgements after the regulatory configuration — a
	// device that serves GeneralCommissioning's TC feature refuses
	// CommissioningComplete without one. matter.js's flow has no such
	// step (ControllerCommissioningFlow.ts:585-599 at 2fc8945be goes from
	// ConfigureRegulatoryInformation to SynchronizeTime and leaves the
	// consent a TODO); the step is connectedhomeip's
	// kConfigureTCAcknowledgments, skipped without the parameter (register
	// row BD-chip-GeneralCommissioning-TermsAndConditions). A device whose
	// requirement this does not meet — nil, or a Version below its
	// TCMinRequiredVersion, while it holds no satisfying acceptance — ends
	// the commissioning after step 0.1 with a [*TermsRequiredError]
	// (BD-Matter-Commissioner-TermsRequirementRead).
	TermsAndConditions *TermsAndConditionsAcknowledgement
	// OnAttestationFailure decides about a device whose attestation has
	// findings; the zero value rejects it
	// (BD-Matter-AttestationPolicy-ZeroRejects).
	OnAttestationFailure attestation.Policy
	// FinalizeCommissioning, when set, replaces the built-in operational CASE
	// connection. The flow ends with it (ControllerCommissioner.ts:747-751,
	// ControllerCommissioningFlow.ts:2149-2155). It sends no
	// CommissioningComplete then, and no [StepUncancelable] is reported: ctx
	// ends the commissioning until FinalizeCommissioning returned nil.
	FinalizeCommissioning func(ctx context.Context, addr exchange.PeerAddress, dd *discovery.Device, params *sessionparams.Parameters) error
	// BeforeComplete, when set, is called once the device answers on its
	// operational address, right before CommissioningComplete goes out, with
	// the result the commissioning has if the device confirms it: from that
	// answer on the device keeps the fabric, also when this process ends
	// before it could store whom it commissioned. An error ends the
	// commissioning with the command unsent and the fail-safe ended, so the
	// device drops the fabric. ctx still ends with the caller's. It is not
	// called with FinalizeCommissioning.
	BeforeComplete func(ctx context.Context, res Result) error
	// CASEConnectionTimeout bounds the operational CASE connection; 0 is
	// [DefaultCASEConnectionTimeout]; it must be finite (ControllerCommissioner.ts:583-591).
	CASEConnectionTimeout time.Duration
	// CASEConnectionTiming overrides the peer set's timing for that
	// connection (ControllerCommissioner.ts:102-108).
	CASEConnectionTiming *peer.Timing
	// Progress, when set, is called on the commissioning goroutine as
	// each step starts and ends: [StepPASE] first, then the flow's steps
	// in matter.js's order and names ([Step]). From the report
	// [StepUncancelable] on ctx no longer ends the commissioning.
	// Commission waits for each call, and the device's fail-safe runs on
	// meanwhile, so it must not block. No
	// cancel, and no close of the controller, ends the one call that reports
	// StepUncancelable. It holds no lock of this module. ctx is Commission's without its
	// cancellation: a notification, which the commissioning's own ctx
	// keeps governing.
	Progress func(ctx context.Context, s Step)
	// CATs are the CASE Authenticated Tags of the device's NOC — a Joint
	// Fabric administrator's administrator and anchor CATs, as
	// connectedhomeip's credential issuer sets them
	// (SetCredentialIssuerCATValues;
	// examples/jf-control-app/commands/pairing/PairingCommand.cpp:120-121,
	// :163-174 at 043d5633). nil issues none.
	CATs []uint32
	// JointFabric, when set, runs Joint Commissioning: the device's Joint
	// Fabric administrator is verified, and the host consents, before its
	// NOC is issued ([JointFabricOptions], step [StepJointFabric]).
	JointFabric *JointFabricOptions

	// lifetime ends the wait for the answer to CommissioningComplete, nil for
	// never ([commissionbound.WithLifetime]).
	lifetime context.Context
}

// Result is a successful commissioning — matter.js CommissionResult
// (ControllerCommissioner.ts:802-808).
type Result struct {
	// Address is the node's peer address.
	Address exchange.PeerAddress
	// FabricIndexOnPeer is the fabric index the node assigned us, 0 when
	// unknown.
	FabricIndexOnPeer datatype.FabricIndex
	// AttestedVendorID and AttestedProductID are the node's
	// BasicInformation VendorID and ProductID when device attestation
	// validated them — [attestation.Validate] returned no error, so the
	// Certification Declaration's vendor_id is that VendorID and its
	// product_id_array holds that ProductID — and the DAC chain was
	// verified against the trust store, ends in a production root, the
	// declaration is not the Matter test CD signer's and no error finding
	// stands. Both nil otherwise, also when the OnAttestationFailure
	// policy let commissioning go on: an error of Validate, a check that
	// did not run for want of a trust store
	// (attestation.DclServiceUnavailable), an accepted
	// attestation.LevelError finding, a test root or the test CD signer
	// (attestation.Result.TestPAA, TestCDSigner); the commissioning log
	// names the reason
	// (matter.controller.commissioning.attested_identity_not_recorded).
	// client.Record keeps them.
	AttestedVendorID  *datatype.VendorID
	AttestedProductID *uint16
}

// PASEOptions configures [Commissioner.EstablishPASE] — matter.js
// EstablishPaseOptions (ControllerCommissioner.ts:190-219).
type PASEOptions struct {
	Addresses []*net.UDPAddr
	// AddressChanges is [Options].AddressChanges.
	AddressChanges func(ctx context.Context) <-chan discovery.AddressChange
	DiscoveryData  *discovery.Device
	Passcode       uint32
	Timeout        time.Duration
	// ContinueAfterPASE, when set, decides whether the session is kept
	// (ControllerCommissioner.ts:209-218). A session not kept has the fail-safe its device armed
	// with it expired before it is closed, so the device accepts the next
	// PASE at once. ctx is EstablishPASE's, with its cancellation.
	ContinueAfterPASE func(ctx context.Context) bool
}

// Commissioner commissions nodes onto a fabric — matter.js
// ControllerCommissioner (ControllerCommissioner.ts:242-799) at 2fc8945be.
// It is safe for concurrent use.
type Commissioner struct {
	cfg        Context
	log        *slog.Logger
	caseServer *handshake.CASEServer

	// claimMu guards claimed: the addresses commissionings hold from
	// determineAddress until commissionConnectedNode returns, so two
	// concurrent commissionings never get one node id.
	claimMu sync.Mutex
	claimed map[exchange.PeerAddress]bool

	// afterPASE, a test's, runs when PASE over a Channel returned and the
	// watch during PASE ended, before the channel's close is checked
	// (establishOverChannel); nil in production.
	afterPASE func()

	// nocSeamOverride, a test's, replaces what the operational
	// certificate update reaches the peer through (nocUpdateSeam); nil in
	// production.
	nocSeamOverride atomic.Pointer[nocUpdateSeam]

	// trace is the tracer port of [Context].Exchanges (tracing.go).
	trace tracing.Port
}

// New returns a commissioner over c.
func New(c Context) (*Commissioner, error) {
	if c.Exchanges == nil || c.Peers == nil {
		return nil, errors.New("commissioner: Context needs Exchanges and Peers")
	}
	if c.Attestation == nil {
		return nil, errors.New("commissioner: Context needs Attestation (attestation.Unchecked() checks no chain)")
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Clock == nil {
		c.Clock = clock.System{}
	}
	if c.Rand == nil {
		c.Rand = rand.Reader
	}
	com := &Commissioner{cfg: c, log: c.Logger, trace: managerTracer(c.Exchanges)}
	if c.Subscriptions != nil {
		c.Subscriptions.Register(c.Exchanges)
	}
	if len(c.Fabrics) > 0 {
		fabrics := make(handshake.FabricList, 0, len(c.Fabrics))
		for _, f := range c.Fabrics {
			fabrics = append(fabrics, f.Fabric)
		}
		server, err := handshake.NewCASEServer(c.Exchanges, handshake.CASEServerConfig{
			Fabrics:    fabrics,
			Resumption: c.Resumption,
			OnSession:  func(s *exchange.Session, _ datatype.FabricIndex) { c.Peers.Adopt(s) },
			Logger:     c.Logger,
		})
		if err != nil {
			return nil, err
		}
		server.Register()
		com.caseServer = server
	}
	return com, nil
}

// Close removes the handlers New registered: the CASE responder (its
// handshakes in flight ended) and the report handler.
func (c *Commissioner) Close() {
	if c.caseServer != nil {
		c.caseServer.Close()
	}
	if c.cfg.Subscriptions != nil {
		c.cfg.Exchanges.SetProtocolHandler(im.InteractionModelProtocolID, nil)
	}
}

// Interaction is the interaction with peer p over its sessions, bound to
// the commissioner's subscription registry (interaction.ForPeer).
func (c *Commissioner) Interaction(p *peer.Peer) *interaction.Interaction {
	return interaction.ForPeer(p, interaction.Config{Subscriptions: c.cfg.Subscriptions, Logger: c.log, Clock: c.cfg.Clock})
}

// Commission commissions the node at opts.Addresses. Mirrors matter.js
// ControllerCommissioner.commission (ControllerCommissioner.ts:278-331):
// the requested node id must not be a peer (:290, :571-581), the options
// are validated (:291), the addresses become candidates (:293); PASE over
// the connection with suppressed peer loss (:295-303); the node id claimed
// (:306-315); the connected node commissioned (:317-321); the PASE session
// closed on every path, with a CommissioningTransitionError on success and
// the error on failure (:322-330, #closePaseSession :336-342).
//
// ctx bounds the call until CommissioningComplete is started. The flow's
// own bounds are the ones the device states: each step's timeout, and the
// total by the device's MaxCumulativeFailsafeSeconds (up to about 18
// hours), so a device that answers every step just inside its timeout
// keeps Commission running that long unless ctx ends first. A step's timeout
// starts once the device acknowledged the request, and the retransmissions
// before it follow the intervals the device states, however long; ctx ends
// those too. A caller that wants a bound of its own gives ctx a deadline. Once
// CommissioningComplete is started ctx no longer ends the call: the device's
// answer and each exchange's response timeout bound steps 20.1 and 98.1, and
// five minutes per request whatever the device states.
//
// A node id the call determines is held until it returns: a concurrent
// Commission with the same NodeID is [ErrNodeIDConflict].
//
// The call is the span matter.commissioning of the exchanges' tracer:
// our fabric's index and the node's id — the commissioned node's, or on
// failure the one requested or claimed after PASE — failed with every
// error Commission returns; each step reported through opts.Progress
// from PASE on is a matter.commissioning.step under it.
func (c *Commissioner) Commission(ctx context.Context, opts Options) (Result, error) {
	ctx, sp := c.trace.Start(ctx, contract.SpanCommissioning, contract.SpanInternal)
	defer tracing.EndOnPanic(&sp)
	ctx, opts.lifetime = commissionbound.TakeLifetime(ctx)
	res, err := c.commission(ctx, &opts)
	if sp.Recording() {
		if opts.Fabric != nil {
			sp.SetAttributes(slog.Int(contract.TraceFabricIndex, int(opts.Fabric.FabricIndex)))
		}
		nodeID := opts.NodeID
		if err == nil {
			nodeID = res.Address.NodeID
		}
		if nodeID != 0 {
			sp.SetAttributes(slog.Uint64(contract.TraceNodeID, uint64(nodeID)))
		}
	}
	sp.Fail(err)
	sp.End()
	sp = tracing.Span{}
	return res, err
}

// commission is [Commissioner.Commission] without its span; it leaves
// the node id requested or claimed after PASE in opts.NodeID.
func (c *Commissioner) commission(ctx context.Context, opts *Options) (Result, error) {
	if opts.Fabric == nil {
		return Result{}, errors.New("commissioner: Options.Fabric is required")
	}
	if opts.NodeID != 0 {
		if err := c.assertNodeID(opts.Fabric, opts.NodeID); err != nil {
			return Result{}, err
		}
	}
	if opts.CASEConnectionTimeout < 0 {
		return Result{}, fmt.Errorf("commissioner: CASEConnectionTimeout must be finite, not %v", opts.CASEConnectionTimeout)
	}
	if opts.Timeout == 0 {
		opts.Timeout = DefaultPASETimeout
	}
	session, err := c.runPASE(ctx, opts)
	if err != nil {
		return Result{}, err
	}
	nodeID := opts.NodeID
	if opts.ClaimNodeIDAfterPASE != nil {
		id, ok := opts.ClaimNodeIDAfterPASE(ctx)
		if !ok {
			err := newError(ErrCommissioning, "stopped, another device was faster to connect", nil)
			c.disarmPASE(ctx, session, opts.Channel)
			c.closePASE(ctx, session, opts.Channel, err)
			return Result{}, err
		}
		nodeID = id
	}
	opts.NodeID = nodeID
	result, err := c.commissionConnectedNode(ctx, session, *opts)
	if err != nil {
		c.closePASE(ctx, session, opts.Channel, err)
		return Result{}, err
	}
	c.closePASE(ctx, session, opts.Channel, &CommissioningTransitionError{Message: "Commissioning over PASE completed"})
	return result, nil
}

// runPASE is the step [StepPASE], reported and traced as the flow's steps
// are: the PASE session over opts.Channel, or to one of the device's
// addresses.
func (c *Commissioner) runPASE(ctx context.Context, opts *Options) (*exchange.Session, error) {
	ctx, sp := startStep(ctx, c.trace, PASEStep)
	defer tracing.EndOnPanic(&sp)
	PASEStep.Report(ctx, opts.Progress, StepStarted, nil)
	var session *exchange.Session
	var err error
	if opts.Channel != nil {
		if session, err = c.establishOverChannel(ctx, opts.Channel, opts.Timeout, opts.Passcode, c.logFor(*opts)); err != nil {
			err = channelFailure(ctx, opts.Channel, err)
			_ = opts.Channel.Close(ctx)
		}
	} else {
		var res connectionResult
		res, err = c.establishAt(ctx, opts.Addresses, opts.AddressChanges, opts.DiscoveryData, opts.Timeout, opts.Passcode, true, c.logFor(*opts))
		session = res.session
	}
	phase := StepSucceeded
	if err != nil {
		phase = StepFailed
	}
	PASEStep.Report(ctx, opts.Progress, phase, err)
	endStep(&sp, phase, err)
	return session, err
}

// disarmPASE expires the fail-safe the device armed when the PASE session
// s was established, for a commissioning that gives up after PASE and
// before its flow runs, a PASE session that lost the connection's race
// (establishFromCandidates) and one [Commissioner.EstablishPASE]'s
// ContinueAfterPASE refuses: the device's rollback ends the PASE session
// (matter.js packages/protocol/src/common/FailsafeContext.ts:281-283 at
// 2fc8945be), and until it ends the device accepts no new PASE exchange
// (PaseServer.ts:86-88 at 2fc8945be). The flow's own failures and cancels
// expire it themselves (flow.expireFailsafe). It sends the request of the
// flow's expiry (flow.sendFailsafeExpiry, without its response check) with
// the breadcrumb the flow starts with (initialBreadcrumb), bounded by ctx
// and the exchange's response timeout or, ctx having ended, by
// canceledExpiryWait as the flow's expiry after a cancel; nothing on a
// closed session, a failure logged. Ahead of matter.js, whose commission
// only force-closes such a session (packages/protocol/src/peer/ControllerCommissioner.ts:322-325,
// :327-329, #closePaseSession :336-342 at 2fc8945be; a race loser,
// CommissioningConnection.ts:144-157): BD-Matter-Commissioner-GivenUpPASEDisarmed.
func (c *Commissioner) disarmPASE(ctx context.Context, s *exchange.Session, ch Channel) {
	if s.IsClosed() {
		return
	}
	mgr := c.cfg.Exchanges
	if ch != nil {
		mgr = ch.Exchanges()
	}
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithTimeout(context.WithoutCancel(ctx), c.cfg.Clock, canceledExpiryWait)
		defer cancel()
	}
	if _, err := c.sessionInteraction(mgr, s).Invoke(ctx, rootEndpoint, gencomm.ArmFailSafeRequest{Breadcrumb: initialBreadcrumb}, interaction.InvokeOptions{}); err != nil {
		c.log.ErrorContext(ctx, "matter.controller.commissioning.reset_failsafe_failed", slog.Any("err", err))
	}
}

// giveUpPASE is the connection's end of a PASE session that lost its race
// (connectionConfig.giveUp): disarmed with ctx, then force-closed.
func (c *Commissioner) giveUpPASE(ctx context.Context) func(*exchange.Session, error) {
	return func(s *exchange.Session, cause error) {
		c.disarmPASE(ctx, s, nil)
		s.HandlePeerLoss(cause)
	}
}

// closePASE closes the PASE session and the channel it ran over, as
// closing a BLE session's MessageChannel closes its BLE channel
// (matter.js packages/protocol/src/protocol/MessageChannel.ts:191-206, the
// channel's close MessageChannel.ts:199-201). The session is given up without a
// CloseSession on the wire, as matter.js's initiateForceClose does
// (NodeSession.ts:457-460), so a close that fails never masks the error that
// ended the commissioning.
// The channel is released even when ctx is done; ctx bounds only the
// wait for its goroutines, which end with the channel's life.
func (c *Commissioner) closePASE(ctx context.Context, s *exchange.Session, ch Channel, cause error) {
	s.HandlePeerLoss(cause)
	if ch != nil {
		_ = ch.Close(ctx)
	}
}

// establishOverChannel is PASE over a commissioning channel
// (ControllerCommissioner.ts:465-531 at 2fc8945be, for a BLE address): the
// unsecured
// session on the channel's manager, PASE with the passcode within
// timeout, peer loss suppressed. The device's PBKDFParamResponse marks a
// discovery race's attempt that runs with ctx as answered
// (discovery.AttemptAnswered).
//
// The channel's loss ends the PASE session for its whole lifetime.
// Mirrors matter.js packages/protocol/src/peer/ControllerCommissioner.ts:436-568
// at 2fc8945be (#establishEphemeralNodeSession, #closeOnBleLoss; #4908, #4922):
//   - while PASE runs, a lost channel ends the handshake at once rather
//     than after its response timeout (:492-493): here the channel's
//     manager is closed, which ends every exchange on it — handshake.PASE
//     keeps its unsecured session to itself, and nothing else runs over a
//     lost channel — and the attempt fails with the channel's close as its
//     cause;
//   - a channel that closed before PASE returned — also while the session
//     was created — fails the attempt with that cause instead of handing
//     on a session on a dead channel (ControllerCommissioner.ts:524-530), the session force-closed;
//   - afterwards the session is force-closed with the channel's
//     ClosedCause when the channel goes (Ble.ts:25-30), until it closes
//     (ControllerCommissioner.ts:533-568), so its exchanges end at once.
//
// In matter.js a BLE address is one of the device's candidates, and its close
// lets the next one start (CommissioningConnection.ts:180-186). A Channel is the
// attempt's only address; what is left of that is the class of the error
// (channelFailure).
func (c *Commissioner) establishOverChannel(ctx context.Context, ch Channel, timeout time.Duration, passcode uint32, log *slog.Logger) (*exchange.Session, error) {
	log.InfoContext(ctx, "matter.controller.commissioning.establish_pase", slog.String("peer", ch.Route().String()), slog.String("channel", "ble"))
	pctx, cancel := clock.WithTimeout(ctx, c.cfg.Clock, timeout)
	defer cancel()
	paired := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ch.Closed():
			_ = ch.Exchanges().Close(pctx)
		case <-paired:
		}
	}()
	s, err := handshake.PASE(pctx, ch.Exchanges(), ch.Route(), passcode, handshake.PASEOptions{
		SuppressPeerLoss: true, Logger: log,
		OnPBKDFParamResponse: func() { discovery.AttemptAnswered(pctx) },
	})
	close(paired)
	<-watched
	if c.afterPASE != nil {
		c.afterPASE()
	}
	// Kept after the last wait: a session whose channel closed is not
	// handed on (ControllerCommissioner.ts:524-530).
	select {
	case <-ch.Closed():
		if s != nil {
			s.HandlePeerLoss(ch.ClosedCause())
		}
		if err == nil {
			err = errors.New("commissioner: the BLE link was lost at the end of PASE")
		}
		if cause := ch.ClosedCause(); cause != nil {
			err = fmt.Errorf("%w: %w", err, cause)
		}
		return nil, fmt.Errorf("commissioner: commissioning channel closed during PASE: %w", err)
	default:
	}
	if err != nil {
		return nil, err
	}
	go func() {
		select {
		case <-ch.Closed():
			s.HandlePeerLoss(ch.ClosedCause())
		case <-s.Closing():
		}
	}()
	return s, nil
}

// channelFailure is what a commission reports when PASE over ch, its only
// address, failed with err: a [PeerCommunicationError], as for a device none of
// whose UDP addresses answered. That goes for a lost link, a device that did
// not answer and the budget at its end. The caller's cancel and what the
// device's PASE messages say, a wrong passcode above all, stay as they are.
// ctx is the caller's. Mirrors matter.js
// packages/protocol/src/peer/CommissioningConnection.ts:165-194 at 2fc8945be,
// packages/protocol/src/peer/CommissioningConnection.ts:227-244 at 2fc8945be
// and packages/protocol/src/peer/ControllerCommissioner.ts:424-432 at
// 2fc8945be, where a BLE address is a candidate like any other.
func channelFailure(ctx context.Context, ch Channel, err error) error {
	switch {
	case errors.Is(err, handshake.ErrPasscodeMismatch), errors.Is(err, handshake.ErrUnexpectedData), ctx.Err() != nil:
		return err
	case isRetryable(err), errors.Is(err, context.DeadlineExceeded):
	default:
		select {
		case <-ch.Closed():
		default:
			return err
		}
	}
	return &PeerCommunicationError{
		Message: "Could not connect to device",
		Cause:   &PairRetransmissionLimitReachedError{Message: "PASE over the device's commissioning channel failed", Cause: err},
	}
}

// logFor is the logger of one commissioning: opts.Logger, else the
// commissioner's.
func (c *Commissioner) logFor(opts Options) *slog.Logger {
	if opts.Logger != nil {
		return opts.Logger
	}
	return c.log
}

// EstablishPASE establishes a PASE session without running the flow.
// Mirrors matter.js ControllerCommissioner.establishPase (ControllerCommissioner.ts:375-399): the
// candidates, the connection, then ContinueAfterPASE's decision; a session
// it refuses is disarmed (disarmPASE) before it is closed, ahead of
// matter.js, which only force-closes it (ControllerCommissioner.ts:391-396
// at 2fc8945be).
func (c *Commissioner) EstablishPASE(ctx context.Context, opts PASEOptions) (*exchange.Session, *discovery.Device, error) {
	if opts.Timeout == 0 {
		opts.Timeout = DefaultPASETimeout
	}
	res, err := c.establishAt(ctx, opts.Addresses, opts.AddressChanges, opts.DiscoveryData, opts.Timeout, opts.Passcode, false, c.log)
	if err != nil {
		return nil, nil, err
	}
	if opts.ContinueAfterPASE != nil && !opts.ContinueAfterPASE(ctx) {
		c.disarmPASE(ctx, res.session, nil)
		res.session.HandlePeerLoss(newError(ErrCommissioning, "PASE done, but too late: another device is taken already", nil))
		return nil, nil, newError(ErrCommissioning, "PASE stopped, another device is taken already", nil)
	}
	return res.session, opts.DiscoveryData, nil
}

// establishAt is establishFromCandidates at the addresses of addrs the peer
// set dials (peer.Set.Dialable). A device all of whose addresses lie on other
// interfaces fails at once, naming them.
func (c *Commissioner) establishAt(ctx context.Context, addrs []*net.UDPAddr, changes func(context.Context) <-chan discovery.AddressChange, dd *discovery.Device, timeout time.Duration, passcode uint32, suppressPeerLoss bool, log *slog.Logger) (connectionResult, error) {
	dialable := slices.DeleteFunc(slices.Clone(addrs), func(a *net.UDPAddr) bool {
		return a != nil && !c.cfg.Peers.Dialable(a.AddrPort().Addr())
	})
	if len(addrs) > 0 && len(dialable) == 0 {
		return connectionResult{}, &PeerCommunicationError{Message: "Could not connect to device", Cause: fmt.Errorf("commissioner: not on an interface the controller is held to: %v", addrs)}
	}
	if dd == nil || dd.InstanceID == "" {
		changes = nil
	}
	return c.establishFromCandidates(ctx, addressesToCandidates(dialable, dd), changes, timeout, passcode, suppressPeerLoss, log)
}

// establishFromCandidates is #establishPaseFromCandidates
// (ControllerCommissioner.ts:401-433 at 2fc8945be): the connection, a
// PairRetransmissionLimitReachedError becoming PeerCommunicationError("Could
// not connect to device"). A PBKDFParamResponse marks a discovery race's
// attempt that runs with ctx as answered (discovery.AttemptAnswered). A
// session established after the connection was decided is disarmed before it
// is force-closed (disarmPASE), as every PASE session this commissioner gives
// up is. A device that follows matter.js's PaseServer accepts no second PASE
// while one is being established or exists (PaseServer.ts:82-92 at
// 2fc8945be), so a losing session is not one to the winner's device.
func (c *Commissioner) establishFromCandidates(ctx context.Context, devices []*candidate, changes func(context.Context) <-chan discovery.AddressChange, timeout time.Duration, passcode uint32, suppressPeerLoss bool, log *slog.Logger) (connectionResult, error) {
	res, err := connectPASE(ctx, connectionConfig{
		devices:        devices,
		addressChanges: changes,
		dialable:       c.cfg.Peers.Dialable,
		timeout:        timeout,
		clock:          c.cfg.Clock,
		log:            log,
		giveUp:         c.giveUpPASE(ctx),
		establish: func(actx context.Context, addr *net.UDPAddr, cand *candidate, onPBKDF func()) (*exchange.Session, error) {
			return c.establishEphemeralNodeSession(actx, addr, passcode, cand, suppressPeerLoss, log, func() {
				onPBKDF()
				discovery.AttemptAnswered(actx)
			})
		},
	})
	var pr *PairRetransmissionLimitReachedError
	if errors.As(err, &pr) {
		return connectionResult{}, &PeerCommunicationError{Message: "Could not connect to device", Cause: err}
	}
	return res, err
}

// establishEphemeralNodeSession is #establishEphemeralNodeSession
// (ControllerCommissioner.ts:436-568): PASE over UDP with the device's TXT session parameters
// (:477-486); a wrong passcode is handshake.ErrPasscodeMismatch.
func (c *Commissioner) establishEphemeralNodeSession(ctx context.Context, addr *net.UDPAddr, passcode uint32, cand *candidate, suppressPeerLoss bool, log *slog.Logger, onPBKDF func()) (*exchange.Session, error) {
	log.InfoContext(ctx, "matter.controller.commissioning.establish_pase", slog.String("peer", addr.String()), slog.String("candidate", cand.identifier))
	return handshake.PASE(ctx, c.cfg.Exchanges, route.FromUDPAddr(addr), passcode, handshake.PASEOptions{
		PeerParameters:       txtParameters(cand.device.TXTData),
		SuppressPeerLoss:     suppressPeerLoss,
		OnPBKDFParamResponse: onPBKDF,
		Logger:               log,
	})
}

// txtParameters are the session intervals a TXT record announces (ControllerCommissioner.ts:480-484).
func txtParameters(t discovery.TXTData) *sessionparams.Parameters {
	var p sessionparams.Parameters
	if t.SII != nil {
		p.SessionIdleInterval = uint32(t.SII.Milliseconds()) //nolint:gosec // TXTData bounds SII to one hour
	}
	if t.SAI != nil {
		p.SessionActiveInterval = uint32(t.SAI.Milliseconds()) //nolint:gosec // TXTData bounds SAI to one hour
	}
	if t.SAT != nil {
		p.SessionActiveThreshold = uint16(t.SAT.Milliseconds()) //nolint:gosec // TXTData bounds SAT to 65535 ms
	}
	if p.IsEmpty() {
		return nil
	}
	return &p
}

// assertNodeID refuses a node id no device of f can get: a peer's
// (#assertPeerAddress, ControllerCommissioner.ts:571-575 at 2fc8945be), and by
// the module's own rule one another commissioning holds, the controller's own
// and one that is no node's
// (BD-Matter-Controller-OwnNodeIDRefused).
func (c *Commissioner) assertNodeID(f *Fabric, id datatype.NodeID) error {
	if err := assertDeviceNodeID(f, id); err != nil {
		return err
	}
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	return c.assertPeerAddressLocked(f.AddressOf(id))
}

// assertDeviceNodeID refuses an id outside the operational range, which no
// operational certificate names, and the fabric's root node id: every device
// lists it as its administrator, so a device with that id would be one.
func assertDeviceNodeID(f *Fabric, id datatype.NodeID) error {
	if !isOperationalNodeID(id) {
		return newError(ErrCommissioning, fmt.Sprintf("node ID %d lies outside the operational node ids", id), nil)
	}
	if id == f.RootNodeID {
		return newError(ErrNodeIDConflict, fmt.Sprintf("node ID %d is the controller's own", id), nil)
	}
	return nil
}

func (c *Commissioner) assertPeerAddressLocked(a exchange.PeerAddress) error {
	if c.cfg.Peers.Has(a) {
		return newError(ErrNodeIDConflict, fmt.Sprintf("node ID %d belongs to a commissioned node", a.NodeID), nil)
	}
	if c.claimed[a] {
		return newError(ErrNodeIDConflict, fmt.Sprintf("node ID %d is in use by a commissioning under way", a.NodeID), nil)
	}
	return nil
}

// claimAddress holds a for one commissioning, in one step with the check,
// unless it is a peer or held already.
func (c *Commissioner) claimAddress(a exchange.PeerAddress) error {
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	if err := c.assertPeerAddressLocked(a); err != nil {
		return err
	}
	if c.claimed == nil {
		c.claimed = map[exchange.PeerAddress]bool{}
	}
	c.claimed[a] = true
	return nil
}

// releaseAddress ends a commissioning's hold of a.
func (c *Commissioner) releaseAddress(a exchange.PeerAddress) {
	c.claimMu.Lock()
	delete(c.claimed, a)
	c.claimMu.Unlock()
}

// addressesToCandidates is #addressesToCandidates (ControllerCommissioner.ts:623-642): the distinct
// addresses sorted by desirability (stable); one candidate carrying every
// address when the device identifier is known, else one per address with
// a synthetic identifier.
func addressesToCandidates(addrs []*net.UDPAddr, dd *discovery.Device) []*candidate {
	type entry struct {
		udp *net.UDPAddr
		da  discovery.Address
	}
	seen := map[string]bool{}
	var distinct []entry
	for _, a := range addrs {
		if a == nil || seen[a.String()] {
			continue
		}
		seen[a.String()] = true
		ip, _ := netip.AddrFromSlice(a.IP)
		ip = ip.Unmap().WithZone(a.Zone)
		distinct = append(distinct, entry{udp: a, da: discovery.Address{IP: ip, Port: uint16(a.Port)}}) //nolint:gosec // a UDP port fits 16 bits
	}
	slices.SortStableFunc(distinct, func(x, y entry) int { return cmp.Compare(discovery.CompareDesirability(x.da, y.da), 0) })
	var device discovery.Device
	if dd != nil {
		device = *dd
	}
	if dd != nil && dd.InstanceID != "" {
		c := &candidate{identifier: dd.InstanceID, device: device}
		for _, e := range distinct {
			c.addrs = append(c.addrs, e.udp)
		}
		return []*candidate{c}
	}
	out := make([]*candidate, 0, len(distinct))
	for i, e := range distinct {
		out = append(out, &candidate{identifier: fmt.Sprintf("known-address-%d-%s", i, e.udp), device: device, addrs: []*net.UDPAddr{e.udp}})
	}
	return out
}

// determineAddress is #determineAddress (ControllerCommissioner.ts:645-658): the requested node id,
// or a random operational node id no peer of the fabric has — claimed for
// the caller, who releases it ([Commissioner.releaseAddress]) when its
// commissioning returns; a second claim is ErrNodeIDConflict, and so is the
// controller's own id ([assertDeviceNodeID]).
func (c *Commissioner) determineAddress(f *Fabric, nodeID datatype.NodeID) (exchange.PeerAddress, error) {
	for {
		id := nodeID
		if id == 0 {
			var b [8]byte
			if _, err := io.ReadFull(c.cfg.Rand, b[:]); err != nil {
				return exchange.PeerAddress{}, err
			}
			if id = datatype.NodeID(binary.BigEndian.Uint64(b[:])); assertDeviceNodeID(f, id) != nil {
				continue
			}
		} else if err := assertDeviceNodeID(f, id); err != nil {
			return exchange.PeerAddress{}, err
		}
		addr := f.AddressOf(id)
		if err := c.claimAddress(addr); err != nil {
			if nodeID != 0 {
				return exchange.PeerAddress{}, err
			}
			continue
		}
		return addr, nil
	}
}

// commissionConnectedNode is #commissionConnectedNode (ControllerCommissioner.ts:664-798): the
// defaults (:677-681), the address (:709), the flow over the PASE session
// with the attestation context (:713-730) and the CASE transition
// (:731-778); after the flow the fabric index (:781-788); on any error
// the peer at the address deleted (:789-792).
func (c *Commissioner) commissionConnectedNode(ctx context.Context, pase *exchange.Session, opts Options) (Result, error) {
	if opts.RegulatoryLocation == nil {
		l := DefaultRegulatoryLocation
		opts.RegulatoryLocation = &l
	}
	if opts.RegulatoryCountryCode == "" {
		opts.RegulatoryCountryCode = DefaultRegulatoryCountryCode
	}
	if opts.CASEConnectionTimeout == 0 {
		opts.CASEConnectionTimeout = DefaultCASEConnectionTimeout
	}
	address, err := c.determineAddress(opts.Fabric, opts.NodeID)
	if err != nil {
		c.disarmPASE(ctx, pase, opts.Channel)
		return Result{}, err
	}
	defer c.releaseAddress(address)
	c.logFor(opts).InfoContext(ctx, "matter.controller.commissioning.start", slog.Uint64("node_id", uint64(address.NodeID)), slog.Uint64("fabric_id", uint64(opts.Fabric.FabricID)))
	mgr := c.cfg.Exchanges
	if opts.Channel != nil {
		mgr = opts.Channel.Exchanges()
	}
	f := newFlow(c, c.sessionInteraction(mgr, pase), opts, address, pase.AttestationChallenge(),
		func(ctx context.Context, addr exchange.PeerAddress, concurrent bool) (*interaction.Interaction, error) {
			return c.transitionToCase(ctx, pase, addr, concurrent, opts)
		})
	// The reconnect probe's addresses go to the peer's running connection
	// process; before the transition added the peer, or once it ended,
	// they go nowhere.
	f.hint = func(addrs []netip.AddrPort) {
		if p := c.cfg.Peers.Get(address); p != nil {
			p.HintAddresses(addrs...)
		}
	}
	if err := f.execute(ctx); err != nil {
		if p := c.cfg.Peers.Get(address); p != nil {
			p.Delete(context.WithoutCancel(ctx))
		}
		if f.unconfirmed {
			err = &UnconfirmedError{Address: address, Cause: err}
		}
		return Result{}, err
	}
	// Nobody can commission it again by what the scanners saw of it
	// (ControllerCommissioner.ts:784-786).
	c.forgetCommissioned(opts)
	return f.result(), nil
}

// forgetCommissioned is #forgetCommissionedDevice (ControllerCommissioner.ts:344-364): every
// scanner forgets the device by the BLE address it was reached at and,
// with discovery data that carries D and VP, by its identity. The mDNS
// scanner implements none of it; the node withdraws its record.
func (c *Commissioner) forgetCommissioned(opts Options) {
	if len(c.cfg.Scanners) == 0 {
		return
	}
	var addresses []string
	if opts.Channel != nil {
		if a := opts.Channel.PeripheralAddress(); a != "" {
			addresses = append(addresses, a)
		}
	}
	var identity *discovery.CommissionedIdentity
	if opts.DiscoveryData != nil {
		if id, ok := opts.DiscoveryData.Identity(); ok {
			identity = &id
		}
	}
	for _, s := range c.cfg.Scanners {
		c.forgetIn(s, addresses, identity)
	}
}

// forgetIn is for one scanner. The commissioning has succeeded by now and
// stays so: a scanner that panics is logged, and the others get their turn.
// Mirrors the catch in matter.js
// ControllerCommissioner.#forgetCommissionedDevice
// (packages/protocol/src/peer/ControllerCommissioner.ts:358-362 at 2fc8945be).
func (c *Commissioner) forgetIn(s CommissionedScanner, addresses []string, identity *discovery.CommissionedIdentity) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Warn("matter.controller.commissioning.scanner_forget_failed", slog.Any("err", r))
		}
	}()
	s.ForgetCommissioned(addresses, identity)
}

// transitionToCase is the flow's transition (ControllerCommissioner.ts:731-778): a non-concurrent
// device's PASE session closes first; FinalizeCommissioning when given,
// the flow then stopping; else the peer — its discovery data and the
// parameters the PASE session reported — connects over CASE with the
// connection timeout and timing, a NoSharedTrustRoots refusal retried
// after 15 s, and the CASE session is the interaction's from then on.
// A cancel that came before the hand-off starts no FinalizeCommissioning:
// the cancel's reason is returned (matter.js `options.abort?.throwIfAborted()`
// before performCaseCommissioning, ControllerCommissioner.ts:747-750 at
// 2fc8945be), after the PASE close (:733-744). FinalizeCommissioning gets
// ctx, where matter.js's performCaseCommissioning gets no signal (:749) —
// a Go context is how a callback is told; one that ignores it completes
// the commissioning despite a later cancel, as matter.js's does. The
// operational connection waits on ctx (`peer.connect({ abort: options.abort })`, :758-759).
func (c *Commissioner) transitionToCase(ctx context.Context, pase *exchange.Session, addr exchange.PeerAddress, concurrent bool, opts Options) (*interaction.Interaction, error) {
	if !concurrent {
		c.closePASE(ctx, pase, opts.Channel, &CommissioningTransitionError{Message: "the node is on the fabric, its PASE session is no longer needed"})
	}
	if opts.FinalizeCommissioning != nil {
		if ctx.Err() != nil {
			return nil, cancelError(ctx)
		}
		return nil, opts.FinalizeCommissioning(ctx, addr, opts.DiscoveryData, pase.ReportedParameters())
	}
	// The peer with the discovery data and the parameters the PASE session
	// reported (ControllerCommissioner.ts:753-757). The peer is new (the address was checked), so
	// AddKnownPeer's merge is matter.js's assignment.
	d := peer.Descriptor{Address: addr, ReportedSessionParameters: pase.ReportedParameters()}
	if opts.DiscoveryData != nil {
		txt := opts.DiscoveryData.TXTData
		d.DiscoveryData = &txt
	}
	p, err := c.cfg.Peers.AddKnownPeer(d) //nolint:contextcheck // the peer's service resolves under the DNS-SD cache's context
	if err != nil {
		return nil, err
	}
	s, err := p.Connect(ctx, peer.ConnectOptions{
		ConnectionTimeout: opts.CASEConnectionTimeout,
		Timing:            opts.CASEConnectionTiming,
		HandleError:       c.handleNoSharedTrustRoots,
	})
	if err != nil {
		return nil, err
	}
	return c.sessionInteraction(c.cfg.Exchanges, s), nil
}

// sessionInteraction is the interaction of a commissioning step over
// session s of mgr: interaction.SessionProvider with the report bound the
// controller's subscription registry carries (Config.MaxReportBytesPerSession
// of the controller), the default without one. The registry itself is
// not attached, so the step's interaction closes no subscription of the
// peer.
func (c *Commissioner) sessionInteraction(mgr *exchange.Manager, s *exchange.Session) *interaction.Interaction {
	cfg := interaction.Config{Logger: c.log}
	if c.cfg.Subscriptions != nil {
		cfg.MaxReportBytesPerSession = c.cfg.Subscriptions.MaxReportBytesPerSession()
	}
	return interaction.Bind(interaction.SessionProvider(mgr, s), cfg)
}

// handleNoSharedTrustRoots is the CASE connection's error handler during
// commissioning. NoSharedTrustRoots is no refusal there: the fabric was added
// a moment ago, and the device can be behind. It is asked again after 15 s,
// not after the peer's default delay, which stays for every other error.
// Mirrors matter.js ControllerCommissioner.transitionToCase's handleError
// (packages/protocol/src/peer/ControllerCommissioner.ts:763-770) at 2fc8945be.
func (c *Commissioner) handleNoSharedTrustRoots(err error) (time.Duration, bool, error) {
	var sr *exchange.StatusReportError
	if errors.As(err, &sr) && mrp.SecureChannelStatusCode(sr.Report.Protocol) == mrp.SecureChannelStatusNoSharedTrustRoots {
		c.log.Warn("matter.controller.commissioning.no_shared_trust_roots", slog.String("retry", noSharedTrustRootsRetry.String()))
		return noSharedTrustRootsRetry, true, nil
	}
	return 0, false, nil
}

// TermsAndConditionsAcknowledgement is what a commissioner acknowledges
// of a device's terms and conditions: the version and the acknowledgement
// bits of SetTCAcknowledgements (chip's TermsAndConditionsAcknowledgement,
// CommissioningDelegate.h:173-177 at 043d5633).
type TermsAndConditionsAcknowledgement struct {
	Version          uint16
	Acknowledgements uint16
}
