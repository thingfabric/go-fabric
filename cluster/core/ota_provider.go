// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/caseauth"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// OTAProvider is the OTA Software Update Provider (0x0029): it answers an
// OTA requestor's QueryImage with an image its host's [OTAImageSource]
// names, serves the image over BDX as the following sender of the
// requestor's receiver-driven download, decides ApplyUpdateRequest and
// records NotifyUpdateApplied.
//
// This file ports parts of matter.js
// packages/node/src/behaviors/ota-software-update-provider/
// OtaSoftwareUpdateProviderServer.ts at 2fc8945be. What matter.js
// decides in its SoftwareUpdateManager — which query is admitted, whether
// an apply proceeds, what a status moves — is the [OTAUpdateManager]'s
// ([OTAProviderConfig].Manager, by default [NewOTAStandaloneManager]); the
// host's ports are the image catalogue ([OTAImageSource],
// checkUpdateAvailable, OtaSoftwareUpdateProviderServer.ts:402-421) and the user's consent ([OTAConsent],
// requestUserConsentForUpdate, OtaSoftwareUpdateProviderServer.ts:389-400). The DCL lookups and the
// peer's BasicInformation validation of SoftwareUpdateManager.updateExistsFor
// are the image source's to do, or not.
type OTAProvider struct {
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements

	*specserver.Server

	cfg     OTAProviderConfig
	mgr     OTAUpdateManager
	storage *otaImageStorage
	logger  *slog.Logger

	// scopeMu guards scopeOwner: the attempt whose query last enabled a
	// requestor's BDX scope and has not yet checked whether it ended
	// meanwhile (settleScope). Only that attempt withdraws the scope, so
	// a superseded query does not withdraw the scope a newer query of the
	// same requestor enabled.
	scopeMu    sync.Mutex
	scopeOwner map[OTAPeer]*OTAUpdateAttempt
	// scoped holds every requestor whose BDX scope this provider enabled
	// and has not withdrawn since, whatever ended its attempt — an
	// eviction by the per-fabric share, a newer query, an attempt that
	// ended after settleScope: the fabric's drop withdraws them all
	// (withdrawScopes). Guarded by scopeMu.
	scoped map[OTAPeer]struct{}

	// diagSink is the ota recorder's sink (internal/coreseam
	// ObserveOTAProvider); nil records nothing.
	diagSink atomic.Pointer[pairsignal.Sink]
}

// OTAPeer is the requestor a provider talks to: matter.js PeerAddress, its
// node on one of this node's fabrics.
type OTAPeer struct {
	FabricIndex datatype.FabricIndex
	NodeID      datatype.NodeID
}

// OTAImage is the update an [OTAImageSource] offers: matter.js
// OtaUpdateAvailableDetails (SoftwareUpdateManager.ts:161-168 at 2fc8945be).
type OTAImage struct {
	// FileDesignator names the image in the provider's "ota" storage scope
	// — matter.js names it `ota/${filename}` (SoftwareUpdateManager.ts:711)
	// — and is what [OTAImageSource.Open] is asked for. It is a plain name:
	// the characters A-Z a-z 0-9 . - _, no "/".
	FileDesignator bdx.FileDesignator
	// SoftwareVersion and SoftwareVersionString are the image's version.
	SoftwareVersion       uint32
	SoftwareVersionString string
	// HTTPSURI is offered to a requestor that does not support BDX
	// synchronous download but HTTPS (OtaSoftwareUpdateProviderServer.ts:234-245); empty offers none.
	HTTPSURI string
	// ConsentRequired asks the user's consent before the update: the
	// provider asks [OTAConsent] when the requestor cannot consent itself
	// (OtaSoftwareUpdateProviderServer.ts:200-232), and tells the requestor it is needed only when it
	// delegates the consent to it (OtaSoftwareUpdateProviderServer.ts:319).
	// false states that the consent exists, as SoftwareUpdateManager does
	// for a peer it holds one for.
	ConsentRequired bool
	// MetadataForRequestor is passed back in the QueryImageResponse
	// (OtaSoftwareUpdateProviderServer.ts:320); at most 512 bytes.
	MetadataForRequestor []byte
}

// OTAImageSource is the host's image catalogue: matter.js's
// checkUpdateAvailable extension point (OtaSoftwareUpdateProviderServer.ts:402-421) and the blob storage
// behind the "ota" scope (SoftwareUpdateManager.storage, OtaSoftwareUpdateProviderServer.ts:93-98).
type OTAImageSource interface {
	// QueryImage returns the image for the requestor's vendor, product and
	// version — false when there is none (NotAvailable, OtaSoftwareUpdateProviderServer.ts:174-179).
	QueryImage(ctx context.Context, peer OTAPeer, req provdef.QueryImageRequest) (OTAImage, bool, error)
	// Open returns the bytes of an image QueryImage offered, named by its
	// FileDesignator text; an error wrapping fs.ErrNotExist is answered
	// FileDesignatorUnknown on the BDX exchange. A returned blob that
	// implements io.Closer is closed when the transfer ends.
	Open(ctx context.Context, file string) (bdx.Blob, error)
}

// OTAConsentState is matter.js OtaSoftwareUpdateConsentState (OtaSoftwareUpdateProviderServer.ts:44-49).
type OTAConsentState uint8

// The consent states.
const (
	OTAConsentGranted OTAConsentState = iota
	OTAConsentDenied
	OTAConsentObtaining
	OTAConsentUnknown
)

// OTAConsent asks the user's consent for an update the requestor cannot
// consent to itself: matter.js's requestUserConsentForUpdate extension
// point (OtaSoftwareUpdateProviderServer.ts:389-400). The delay is how long a requestor told
// Obtaining waits before it asks again; zero is matter.js's 120 s
// (OtaSoftwareUpdateProviderServer.ts:206). A nil OTAConsent answers Unknown, which declines (OtaSoftwareUpdateProviderServer.ts:399).
type OTAConsent interface {
	RequestConsent(ctx context.Context, peer OTAPeer, req provdef.QueryImageRequest, img OTAImage) (OTAConsentState, time.Duration, error)
}

// OTAUpdateStatus is matter.js OtaUpdateStatus (OtaProgress.ts:16-25 at
// 2fc8945be): where a requestor's update stands.
type OTAUpdateStatus uint8

// The update states.
const (
	OTAUpdateUnknown OTAUpdateStatus = iota
	OTAUpdateWaitForConsent
	OTAUpdateQuerying
	OTAUpdateDownloading
	OTAUpdateWaitForApply
	OTAUpdateApplying
	OTAUpdateDone
	OTAUpdateCancelled
)

func (s OTAUpdateStatus) String() string {
	switch s {
	case OTAUpdateWaitForConsent:
		return "WaitForConsent"
	case OTAUpdateQuerying:
		return "Querying"
	case OTAUpdateDownloading:
		return "Downloading"
	case OTAUpdateWaitForApply:
		return "WaitForApply"
	case OTAUpdateApplying:
		return "Applying"
	case OTAUpdateDone:
		return "Done"
	case OTAUpdateCancelled:
		return "Cancelled"
	case OTAUpdateUnknown:
	}
	return "Unknown"
}

// OTAProviderConfig configures [NewOTAProvider].
type OTAProviderConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// ImageSource is the host's image catalogue; mandatory.
	ImageSource OTAImageSource
	// Consent asks the user; nil declines what needs a consent.
	Consent OTAConsent
	// Manager owns the requestors' update attempts and decides the queries
	// and applies the provider takes ([OTAUpdateManager]); nil is
	// [NewOTAStandaloneManager] over this configuration's BDX,
	// BDXMaxBlockSize, DelegateConsentToRequestor, Clock and Logger,
	// without the sessions' activity
	// ([OTAStandaloneManagerConfig].SessionActivity): a host that knows it
	// builds the manager itself.
	Manager OTAUpdateManager
	// ApplyDelay is the wait between the permission to apply and the apply:
	// the DelayedActionTime of the Proceed answer, which the manager records
	// with Applying. It is rounded up to a whole second and capped at 24
	// hours. Zero applies at once.
	//
	// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:433-442 at 2fc8945be
	// (State.applyDelay, default 0; rounded at :353-358).
	ApplyDelay time.Duration
	// DelegateConsentToRequestor lets the default manager delegate the
	// consent of an image that needs one to a requestor whose QueryImage
	// says it can consent (RequestorCanConsent): it gets the offer without
	// the [OTAConsent] port being asked, with UserConsentNeeded, and may
	// apply it. Off — matter.js's default — the port is asked. A [Manager]
	// decides the delegation itself: [NewOTAProvider] refuses the two
	// together.
	//
	// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2174-2187 at 2fc8945be
	// (State.delegateConsentToRequestor, default false).
	DelegateConsentToRequestor bool
	// BDX is the node's BDX responder the images are served through
	// (matter.js BdxProtocol, OtaSoftwareUpdateProviderServer.ts:255-303); nil offers no BDX download.
	BDX *bdx.Responder
	// BDXMaxBlockSize, when set, caps the block size of the image
	// transfers the default manager offers (bdxTransferOptionsFor
	// maxBlockSize, SoftwareUpdateManager.ts:1530-1536 at 2fc8945be).
	BDXMaxBlockSize uint16
	// NodeID returns this node's id on a fabric, which the BDX URI names
	// (OtaSoftwareUpdateProviderServer.ts:307: the session's associatedFabric.rootNodeId); mandatory with
	// BDX.
	NodeID func(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool)
	// OnAttemptStatus observes the requestors' update statuses, whichever
	// manager runs: each status the provider reports and its manager
	// records ([OTAUpdateManager].ReportAttemptStatus), the outcome of an
	// ApplyUpdateRequest — Applying, or Cancelled for a refused apply of a
	// known attempt — and Done with the reported version at every
	// NotifyUpdateApplied; each with the version the attempt concerns. A
	// status the manager moves on its own (a failed queued update) is the
	// manager's to report. nil observes nothing. It runs with no lock held,
	// and the WaitForApply of a transfer runs on the receive path — the
	// final BlockAckEof finishes the download at its arrival — so it must
	// not block. matter.js's provider has no observer: its
	// SoftwareUpdateManager emits the queue's events. ctx is the command's
	// — QueryImage, ApplyUpdateRequest, NotifyUpdateApplied — or, for a
	// transfer's status, the values of the query that offered it, each
	// without its cancellation.
	OnAttemptStatus func(ctx context.Context, peer OTAPeer, status OTAUpdateStatus, version uint32)
	// Clock is the provider's clock. Nil is [clock.System].
	Clock clock.Clock
	// Rand stands in for crypto/rand in tests.
	Rand io.Reader
	// Logger is the provider's logger; nil is slog.Default().
	Logger *slog.Logger
}

// The constants of the provider.
const (
	// otaMaxDelayedActionTime caps DelayedActionTime (OtaSoftwareUpdateProviderServer.ts:35-40,
	// MAX_DELAYED_ACTION_TIME = 86_400 s).
	otaMaxDelayedActionTime = 86_400
	// otaUpdateTokenLength is OTA_UPDATE_TOKEN_LENGTH_BYTES (OtaSoftwareUpdateProviderServer.ts:42).
	otaUpdateTokenLength = 32
	// otaBusyRetry is the Busy answer's DelayedActionTime of a query the
	// manager does not admit (OtaSoftwareUpdateProviderServer.ts:193: Seconds.of(Minutes(2))) and the
	// Discontinue answer's (OtaSoftwareUpdateProviderServer.ts:363).
	otaBusyRetry = 2 * time.Minute
	// otaBdxBusyRetry is the Busy answer when BDX could not be enabled
	// (OtaSoftwareUpdateProviderServer.ts:271: Minutes(5)).
	otaBdxBusyRetry = 5 * time.Minute
	// otaConsentRetry is the default delay of an Obtaining consent
	// (OtaSoftwareUpdateProviderServer.ts:206: Seconds(120)).
	otaConsentRetry = 120 * time.Second
	// otaProgressTimeout makes an update attempt stale: matter.js
	// OTA_PROGRESS_TIMEOUT (OtaProgress.ts:14 at 2fc8945be, Minutes(15),
	// read at OtaUpdateAttempts.ts:109).
	otaProgressTimeout = 15 * time.Minute
	// otaBdxMessageTimeout is the image transfer's idle timeout (OtaSoftwareUpdateProviderServer.ts:262:
	// Minutes(5)).
	otaBdxMessageTimeout = 5 * time.Minute
	// otaScope is the storage scope the images are served under
	// (ScopedStorage.ts:14, "ota").
	otaScope = "ota"
)

// Errors of the provider.
var (
	ErrNoImageSource = errors.New("core: OTA provider needs an image source")
	ErrNoNodeID      = errors.New("core: OTA provider with BDX needs the node id lookup")
)

// The provider's update attempts are fabric-scoped state, held by its
// manager.
var _ contract.FabricScopedState = (*OTAProvider)(nil)

// errOTAManagerHooks refuses a Manager beside the delegation only the
// default manager runs (DelegateConsentToRequestor).
var errOTAManagerHooks = errors.New("core: OTA provider with a Manager takes no DelegateConsentToRequestor: it configures the default manager")

// otaProviderInst is the definition the provider serves: no attribute but
// the globals, the three commands and their responses.
var otaProviderInst = derived(provdef.Definition, specserver.Selection{})

// NewOTAProvider builds the provider.
func NewOTAProvider(cfg OTAProviderConfig) (*OTAProvider, error) {
	if err := versiondef.Check(cfg.Version, "core.OTAProviderConfig"); err != nil {
		return nil, err
	}
	inst, err := otaProviderInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	if cfg.ImageSource == nil {
		return nil, ErrNoImageSource
	}
	if cfg.BDX != nil && cfg.NodeID == nil {
		return nil, ErrNoNodeID
	}
	if cfg.Manager != nil && cfg.DelegateConsentToRequestor {
		return nil, errOTAManagerHooks
	}
	cfg.Clock = clock.Or(cfg.Clock)
	if cfg.Rand == nil {
		cfg.Rand = rand.Reader
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	mgr := cfg.Manager
	if mgr == nil {
		mgr = NewOTAStandaloneManager(OTAStandaloneManagerConfig{
			BDX: cfg.BDX, BDXMaxBlockSize: cfg.BDXMaxBlockSize, DelegateConsentToRequestor: cfg.DelegateConsentToRequestor,
			Clock: cfg.Clock, Logger: cfg.Logger,
		})
	}
	p := &OTAProvider{inst: inst, cfg: cfg, mgr: mgr, logger: logger, storage: &otaImageStorage{source: cfg.ImageSource}}
	srv, err := specserver.New(provdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{
		provdef.CmdQueryImage: func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.QueryImageRequest](fields)
			if err != nil {
				return nil, err
			}
			return p.QueryImage(ctx, req)
		},
		provdef.CmdApplyUpdateRequest: func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.ApplyUpdateRequestRequest](fields)
			if err != nil {
				return nil, err
			}
			return p.ApplyUpdateRequest(ctx, req)
		},
		provdef.CmdNotifyUpdateApplied: func(ctx context.Context, fields any) (any, error) {
			req, err := fieldsAs[provdef.NotifyUpdateAppliedRequest](fields)
			if err != nil {
				return nil, err
			}
			return nil, p.NotifyUpdateApplied(ctx, req)
		},
	}})
	if err != nil {
		return nil, fmt.Errorf("core: OtaSoftwareUpdateProvider: %w", err)
	}
	p.Server = srv
	return p, nil
}

// fieldsAs takes a command's decoded request, as a value or a pointer.
func fieldsAs[T any](fields any) (T, error) {
	switch f := fields.(type) {
	case *T:
		if f != nil {
			return *f, nil
		}
	case T:
		return f, nil
	}
	var zero T
	return zero, spec.Errorf(contract.StatusInvalidCommand, "core: OtaSoftwareUpdateRequestor: command fields %T", fields)
}

// otaImageStorage is the provider's "ota" scope over the image source
// (one value for the provider's life, so the responder sees the same
// storage on every QueryImage, BdxProtocol.ts:106).
type otaImageStorage struct{ source OTAImageSource }

func (s *otaImageStorage) Open(ctx context.Context, name string) (bdx.Blob, error) {
	return s.source.Open(ctx, name)
}

// remotePeer is matter.js's assertRemoteActor + NodeSession.assert: the
// requestor of a command, its fabric and node, and the session id the
// command arrived on. CASE is told apart by internal/caseauth, the one
// rule every CASE-only server of the module shares.
func remotePeer(ctx context.Context) (OTAPeer, datatype.SessionID, error) {
	if !caseauth.IsCASE(ctx) {
		return OTAPeer{}, 0, spec.Errorf(contract.StatusUnsupportedAccess, "core: OtaSoftwareUpdateRequestor: OTA provider commands need a CASE session")
	}
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	node := contract.SubjectOf(ctx).NodeID
	return OTAPeer{FabricIndex: fabric, NodeID: node}, InvokeSessionIDFromContext(ctx), nil
}

func (p OTAPeer) bdx() bdx.Peer { return bdx.Peer{FabricIndex: p.FabricIndex, NodeID: p.NodeID} }

func seconds(d time.Duration) *uint32 {
	s := uint32(min(max(math.Ceil(d.Seconds()), 0), math.MaxUint32))
	return &s
}

// QueryImage answers a requestor's QueryImage: the manager holds an
// attempt for the query, which ends with it unless the provider answers
// with an offer.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:144-160 at 2fc8945be
// (queryImage).
func (p *OTAProvider) QueryImage(ctx context.Context, req provdef.QueryImageRequest) (provdef.QueryImageResponse, error) {
	peer, sessionID, err := remotePeer(ctx)
	if err != nil {
		return provdef.QueryImageResponse{}, err
	}
	p.logQuery(ctx, peer, req)
	attempt := p.mgr.BeginQuery(ctx, peer)
	defer p.mgr.EndQuery(ctx, attempt)
	start := p.cfg.Clock.Now()
	var q queryNote
	resp, err := p.answerQuery(ctx, req, peer, sessionID, attempt, &q)
	if err == nil {
		p.logQueryAnswer(ctx, peer, resp)
		p.signalQuery(peer, req, resp, q.why, p.cfg.Clock.Now().Sub(start))
	}
	if q.cancel {
		// After the answer's signal: the status ends the attempt's record,
		// which then holds the reason.
		p.reportStatus(ctx, attempt, OTAUpdateCancelled)
	}
	return resp, err
}

// queryNote is what answerQuery leaves its caller beside the answer: the
// reason (the diagreport Reason… names), and whether the attempt is to be
// reported cancelled once the answer is signalled.
type queryNote struct {
	why    string
	cancel bool
}

// signalQuery hands the answer of a query to the ota recorder with the
// reason it was given (the wire carries NotAvailable and Busy for several
// reasons).
func (p *OTAProvider) signalQuery(peer OTAPeer, req provdef.QueryImageRequest, resp provdef.QueryImageResponse, why string, took time.Duration) {
	sink := p.diagSink.Load()
	if sink == nil {
		return
	}
	e := pairsignal.Event{
		At: p.cfg.Clock.Now(), Kind: pairsignal.OTAQuery, FabricIndex: uint8(peer.FabricIndex), PeerNodeID: uint64(peer.NodeID),
		Status: uint8(resp.Status), HasStatus: true, Cause: why, Version: req.SoftwareVersion, VendorID: uint16(req.VendorId),
		ProductID: req.ProductId, CanConsent: req.RequestorCanConsent != nil && *req.RequestorCanConsent, Duration: took,
	}
	if resp.DelayedActionTime != nil {
		e.Seconds, e.HasDelay = *resp.DelayedActionTime, true
	}
	if resp.SoftwareVersion != nil {
		e.TargetVersion = *resp.SoftwareVersion
	}
	if resp.ImageUri != nil {
		e.URI = *resp.ImageUri
	}
	if resp.UpdateToken != nil {
		e.TokenID, e.TokenBytes = pairsignal.TokenID(*resp.UpdateToken), len(*resp.UpdateToken)
	}
	e.Extended = resp.UserConsentNeeded != nil && *resp.UserConsentNeeded
	(*sink)(e)
}

// answerQuery is the answer to a QueryImage. The offer is recorded only when
// no host port is left to wait for, and so still holds when the answer goes.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:162-322 at 2fc8945be
// (#answerQuery).
//
// why receives the reason of the answer (the diagreport Reason… names)
// and whether the attempt is to be reported cancelled after it,
// for the ota recorder.
func (p *OTAProvider) answerQuery(ctx context.Context, req provdef.QueryImageRequest, peer OTAPeer, sessionID datatype.SessionID, attempt *OTAUpdateAttempt, why *queryNote) (provdef.QueryImageResponse, error) {
	img, ok, err := p.cfg.ImageSource.QueryImage(ctx, peer, req)
	if err != nil {
		return provdef.QueryImageResponse{}, err
	}
	if !ok {
		why.why = "no-image"
		return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, nil // OtaSoftwareUpdateProviderServer.ts:174-179
	}
	if fd := img.FileDesignator; len(fd) == 0 || fd.Text() != string(fd) || slices.Contains(fd, '/') {
		return provdef.QueryImageResponse{}, fmt.Errorf("core: OTA image designator %q is not a plain file name", fd.Text())
	}
	if !p.mgr.AdmitQuery(ctx, peer, sessionID, req.SoftwareVersion) { // OtaSoftwareUpdateProviderServer.ts:189-195
		why.why = "transfer-running"
		return provdef.QueryImageResponse{Status: provdef.StatusBusy, DelayedActionTime: seconds(otaBusyRetry)}, nil
	}
	token := make([]byte, otaUpdateTokenLength) // OtaSoftwareUpdateProviderServer.ts:197-198
	if _, err := io.ReadFull(p.cfg.Rand, token); err != nil {
		return provdef.QueryImageResponse{}, err
	}

	// OtaSoftwareUpdateProviderServer.ts:200-232: the consent is left to a requestor that may obtain it;
	// for another one it is asked here, if it is required.
	delegated := img.ConsentRequired && p.mgr.MayDelegateConsentTo(ctx, peer, req)
	if img.ConsentRequired && !delegated {
		if resp, answered, err := p.askConsent(ctx, req, peer, img, token, attempt, why); answered || err != nil {
			return resp, err
		}
	}

	// OtaSoftwareUpdateProviderServer.ts:234-245: BDX synchronous preferred, HTTPS when that is all the
	// requestor supports and the image has a URI.
	viaBDX := p.cfg.BDX != nil && slices.Contains(req.ProtocolsSupported, provdef.DownloadProtocolBdxSynchronous)
	httpsURI := ""
	if !viaBDX && slices.Contains(req.ProtocolsSupported, provdef.DownloadProtocolHttps) {
		httpsURI = img.HTTPSURI
	}
	if !viaBDX && httpsURI == "" {
		why.why = "no-common-protocol"
		return provdef.QueryImageResponse{Status: provdef.StatusDownloadProtocolNotSupported}, nil
	}

	if !p.mgr.OfferUpdate(ctx, attempt, token, img.SoftwareVersion) { // OtaSoftwareUpdateProviderServer.ts:247-249
		why.why = "offer-refused"
		return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, nil
	}
	p.reportStatus(ctx, attempt, OTAUpdateQuerying) // OtaSoftwareUpdateProviderServer.ts:250

	imageURI := httpsURI
	if viaBDX {
		uri, busy := p.offerBDX(ctx, peer, img, attempt)
		if busy {
			why.why = "bdx-scope-busy"
			return provdef.QueryImageResponse{Status: provdef.StatusBusy, DelayedActionTime: seconds(otaBdxBusyRetry)}, nil
		}
		imageURI = uri
	}
	// The attempt may have ended since OfferUpdate — its fabric removed,
	// or a newer query of the requestor — while the host's observer and
	// the transfer options ran: an ended attempt is offered nothing.
	if attempt.Ended() {
		why.why = "attempt-ended"
		return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, nil
	}

	// OtaSoftwareUpdateProviderServer.ts:312-321.
	why.why = "offered"
	if delegated {
		why.why = "consent-delegated" // diagreport.ReasonConsentDelegated
	}
	p.mgr.OfferAnswered(ctx, attempt)
	version, versionString := img.SoftwareVersion, img.SoftwareVersionString
	resp := provdef.QueryImageResponse{
		Status:                provdef.StatusUpdateAvailable,
		ImageUri:              &imageURI,
		SoftwareVersion:       &version,
		SoftwareVersionString: &versionString,
		UpdateToken:           &token,
	}
	if delegated {
		yes := true
		resp.UserConsentNeeded = &yes // OtaSoftwareUpdateProviderServer.ts:319: only a delegated consent is the requestor's to obtain
	}
	if len(img.MetadataForRequestor) > 0 {
		md := slices.Clone(img.MetadataForRequestor)
		resp.MetadataForRequestor = &md
	}
	return resp, nil
}

// askConsent asks the host for the consent the requestor cannot give: it
// reports whether the query is answered — Busy while the consent is being
// obtained, NotAvailable when it is not granted — and nothing when it is
// granted, which lets the offer go on.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:203-232 at 2fc8945be
// (the consent of the query's answer).
func (p *OTAProvider) askConsent(ctx context.Context, req provdef.QueryImageRequest, peer OTAPeer, img OTAImage, token []byte, attempt *OTAUpdateAttempt, why *queryNote) (provdef.QueryImageResponse, bool, error) {
	p.reportStatus(ctx, attempt, OTAUpdateWaitForConsent)
	state, delay := OTAConsentUnknown, time.Duration(0)
	if p.cfg.Consent != nil {
		var err error
		if state, delay, err = p.cfg.Consent.RequestConsent(ctx, peer, req, img); err != nil {
			return provdef.QueryImageResponse{}, true, err
		}
	}
	if delay == 0 {
		delay = otaConsentRetry
	}
	p.logger.InfoContext(ctx, "ota.provider.consent", slog.Uint64("node_id", uint64(peer.NodeID)), slog.Int("token_bytes", len(token)), slog.Int("state", int(state)))
	switch state {
	case OTAConsentGranted:
		return provdef.QueryImageResponse{}, false, nil
	case OTAConsentObtaining:
		why.why = "consent-obtaining"
		return provdef.QueryImageResponse{Status: provdef.StatusBusy, DelayedActionTime: seconds(delay)}, true, nil
	default:
		why.why = "consent-unknown"
		if state == OTAConsentDenied {
			why.why = "consent-denied"
		}
		why.cancel = true
		return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, true, nil
	}
}

// offerBDX enables the requestor for the "ota" scope as the following
// sender of a receiver-driven transfer with a five-minute idle timeout and
// the manager's transfer options, limited to reading the offered image, since
// other requestors' images are in the same storage, and reports the
// transfers of the scope as the attempt's statuses until the attempt ends,
// which releases the registration. It reports busy when the scope is held
// with other details.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:252-307 at 2fc8945be
// (the BDX offer of the query's answer).
func (p *OTAProvider) offerBDX(ctx context.Context, peer OTAPeer, img OTAImage, attempt *OTAUpdateAttempt) (string, bool) {
	responder := p.cfg.BDX
	// The image is `ota/<file>` (SoftwareUpdateManager.ts:711 at 2fc8945be).
	fd := bdx.FileDesignator(otaScope + "/" + string(img.FileDesignator))
	opts := p.mgr.BDXTransferOptionsFor(ctx, peer)
	opts.PreferredDriverModes = []bdx.DriverMode{bdx.ReceiverDrive}
	opts.MessageTimeout = otaBdxMessageTimeout
	// OtaSoftwareUpdateProviderServer.ts:256-260: the requestor only reads, and only the offered image; the
	// manager's options, spread last in matter.js, keep theirs.
	if opts.AllowedInitMessages == nil {
		opts.AllowedInitMessages = []bdx.MessageType{bdx.MessageReceiveInit}
	}
	if opts.FileDesignators == nil {
		opts.FileDesignators = []string{fd.Text()}
	}
	p.scopeMu.Lock()
	if attempt.Ended() {
		// Ended since OfferUpdate: nothing is enabled for it, and the
		// query answers NotAvailable. Checked under scopeMu, so a newer query's
		// scope enabled before this point is not withdrawn by this attempt's
		// settleScope.
		p.scopeMu.Unlock()
		return "", false
	}
	reg := responder.EnablePeerForScope(peer.bdx(), otaScope, p.storage, opts)
	if reg == nil {
		p.scopeMu.Unlock()
		p.logger.Info("ota.provider.bdx_not_enabled", slog.Uint64("node_id", uint64(peer.NodeID)))
		return "", true
	}
	if p.scopeOwner == nil {
		p.scopeOwner = make(map[OTAPeer]*OTAUpdateAttempt)
		p.scoped = make(map[OTAPeer]struct{})
	}
	p.scopeOwner[peer] = attempt
	p.scoped[peer] = struct{}{}
	p.scopeMu.Unlock()
	defer p.settleScope(peer, attempt)
	// The transfer's statuses are reported under the host values of the
	// query that enabled its scope, none of its request's (hostcall.Enter)
	// — the attempt's operation, not the BDX exchange's whose context the
	// session's observers are handed.
	armed := hostcall.Enter(ctx)
	off := responder.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, scope string) {
		sp := s.Peer()
		if scope != otaScope || sp.FabricIndex != peer.FabricIndex || sp.NodeID != peer.NodeID {
			return
		}
		// The listener stays until the attempt ends: after a failure the
		// requestor downloads again, on another session (OtaSoftwareUpdateProviderServer.ts:281-287); a transfer in flight
		// keeps the attempt alive.
		p.reportStatus(armed, attempt, OTAUpdateDownloading)
		s.OnProgress(func(context.Context, uint64, *uint64) { attempt.Touch() })
		s.OnFinished(func(context.Context, uint64) { p.reportStatus(armed, attempt, OTAUpdateWaitForApply) })
		s.OnCancelled(func(context.Context) { p.reportStatus(armed, attempt, OTAUpdateCancelled) })
		// OtaSoftwareUpdateProviderServer.ts:288-297: the closed transfer cancels an attempt not yet
		// settled; the check and the report are one step of the manager.
		s.OnClosed(func(context.Context) {
			p.reportStatus(armed, attempt, OTAUpdateCancelled,
				OTAUpdateWaitForApply, OTAUpdateApplying, OTAUpdateDone, OTAUpdateCancelled)
		})
	})
	// OtaSoftwareUpdateProviderServer.ts:300-303: the attempt's end removes the listener and releases the
	// registration, which cancels a transfer still running; a newer
	// query's registration is not released.
	attempt.onEnd(func() {
		off()
		reg.Release()
	})

	nodeID, ok := p.cfg.NodeID(peer.FabricIndex)
	if !ok {
		nodeID = 0
	}
	return fd.BdxURI(nodeID), false // OtaSoftwareUpdateProviderServer.ts:307
}

// settleScope ends attempt's claim on peer's BDX scope once its offer is
// in place: when the attempt ended meanwhile — a fabric removal ran
// before the scope existed, so its withdrawal missed it — and no newer
// query of the requestor enabled the scope since, the scope is withdrawn,
// or a later fabric on the index with the same node id could fetch from
// it. A scope this leaves enabled — the attempt ends later, for any
// reason — stays in scoped, and the fabric's drop withdraws it
// (withdrawScopes).
func (p *OTAProvider) settleScope(peer OTAPeer, attempt *OTAUpdateAttempt) {
	p.scopeMu.Lock()
	defer p.scopeMu.Unlock()
	if p.scopeOwner[peer] != attempt {
		return // a newer query of the requestor holds the scope
	}
	delete(p.scopeOwner, peer)
	if !attempt.Ended() {
		return
	}
	p.disableScopeLocked(peer, true)
}

// disableScopeLocked withdraws peer's BDX scope — a transfer of it that
// runs is closed when force — and forgets peer in scoped once the
// responder took it. Caller holds scopeMu.
func (p *OTAProvider) disableScopeLocked(peer OTAPeer, force bool) {
	if err := p.cfg.BDX.DisablePeerForScope(peer.bdx(), otaScope, force); err != nil {
		p.logger.Info("ota.provider.bdx_close_failed", slog.Any("err", err))
		return
	}
	delete(p.scoped, peer)
}

// withdrawScopes withdraws the BDX scope of every requestor of
// fabricIndex this provider enabled and has not withdrawn since, a
// running transfer closed.
func (p *OTAProvider) withdrawScopes(fabricIndex datatype.FabricIndex) {
	if p.cfg.BDX == nil {
		return
	}
	p.scopeMu.Lock()
	defer p.scopeMu.Unlock()
	for peer := range p.scoped {
		if peer.FabricIndex == fabricIndex {
			p.disableScopeLocked(peer, true)
		}
	}
}

// ApplyUpdateRequest decides a requestor's ApplyUpdateRequest: the
// transfer of the scope is closed — forced unless the attempt of the token
// waits for its apply — and the manager's apply table decides, Proceed
// after the apply delay or Discontinue for two minutes.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:324-370 at 2fc8945be
// (applyUpdateRequest).
func (p *OTAProvider) ApplyUpdateRequest(ctx context.Context, req provdef.ApplyUpdateRequestRequest) (provdef.ApplyUpdateResponse, error) {
	peer, _, err := remotePeer(ctx)
	if err != nil {
		return provdef.ApplyUpdateResponse{}, err
	}
	p.logApply(ctx, peer, req)
	attempt := p.mgr.AttemptFor(ctx, peer, req.UpdateToken)
	if p.cfg.BDX != nil {
		// OtaSoftwareUpdateProviderServer.ts:341-351: a transfer not known as completed is forced closed. A
		// completed transfer is known: its final BlockAckEof finished it —
		// WaitForApply — at its arrival, before the receive path took the
		// ApplyUpdateRequest sent after it.
		force := attempt == nil || attempt.Status() != OTAUpdateWaitForApply
		// Under scopeMu, so a query's enable of the scope does not fall
		// between the withdrawal and scoped's update.
		p.scopeMu.Lock()
		p.disableScopeLocked(peer, force)
		p.scopeMu.Unlock()
	}
	delay := p.cfg.ApplyDelay
	// OtaSoftwareUpdateProviderServer.ts:353-358: whole seconds rounded up, at most a day.
	delayed := min(*seconds(delay), otaMaxDelayedActionTime)
	version := req.NewVersion
	if version == 0 && attempt != nil {
		version, _ = attempt.Version()
	}
	if !p.mgr.ApplyUpdate(ctx, peer, req.UpdateToken, req.NewVersion, time.Duration(delayed)*time.Second) { // OtaSoftwareUpdateProviderServer.ts:359-365
		resp := provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionDiscontinue, DelayedActionTime: *seconds(otaBusyRetry)}
		// The signal before the status: the status ends the attempt's
		// record, which then holds the refusal's reason.
		p.logApplyAnswer(ctx, peer, resp)
		p.signalApply(peer, req, resp, applyRefusal(attempt, req.NewVersion))
		if attempt != nil {
			p.observe(ctx, peer, OTAUpdateCancelled, version)
		}
		return resp, nil
	}
	resp := provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: delayed}
	p.logApplyAnswer(ctx, peer, resp)
	p.signalApply(peer, req, resp, "allowed")
	p.observe(ctx, peer, OTAUpdateApplying, version)
	return resp, nil
}

// applyRefusal is the reason the manager refused an apply as far as the
// provider sees it: no attempt holds the token, the attempt offered
// another version, or the manager's own refusal (its consent).
func applyRefusal(attempt *OTAUpdateAttempt, version uint32) string {
	if attempt == nil {
		return "unknown-token"
	}
	if v, ok := attempt.Version(); ok && v != version {
		return "version-not-offered"
	}
	return "refused" // diagreport.ReasonApplyRefused
}

// signalApply hands an apply's answer to the ota recorder.
func (p *OTAProvider) signalApply(peer OTAPeer, req provdef.ApplyUpdateRequestRequest, resp provdef.ApplyUpdateResponse, why string) {
	if sink := p.diagSink.Load(); sink != nil {
		(*sink)(pairsignal.Event{
			At: p.cfg.Clock.Now(), Kind: pairsignal.OTAApply, FabricIndex: uint8(peer.FabricIndex), PeerNodeID: uint64(peer.NodeID),
			Version: req.NewVersion, Status: uint8(resp.Action), HasStatus: true, Seconds: resp.DelayedActionTime, HasDelay: true,
			Cause: why, TokenID: pairsignal.TokenID(req.UpdateToken),
		})
	}
}

// NotifyUpdateApplied hands the requestor's NotifyUpdateApplied to the
// manager.
//
// Mirrors matter.js packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:372-387 at 2fc8945be
// (notifyUpdateApplied).
func (p *OTAProvider) NotifyUpdateApplied(ctx context.Context, req provdef.NotifyUpdateAppliedRequest) error {
	peer, _, err := remotePeer(ctx)
	if err != nil {
		return err
	}
	p.logApplied(ctx, peer, req)
	p.mgr.UpdateApplied(ctx, peer, req.UpdateToken, req.SoftwareVersion)
	// The signal before the status, which ends the attempt's record.
	if sink := p.diagSink.Load(); sink != nil {
		(*sink)(pairsignal.Event{
			At: p.cfg.Clock.Now(), Kind: pairsignal.OTANotify, FabricIndex: uint8(peer.FabricIndex), PeerNodeID: uint64(peer.NodeID),
			Version: req.SoftwareVersion, TokenID: pairsignal.TokenID(req.UpdateToken),
		})
	}
	p.observe(ctx, peer, OTAUpdateDone, req.SoftwareVersion)
	return nil
}

// reportStatus reports a status of the attempt to the manager and, when
// the manager recorded it, to [OTAProviderConfig].OnAttemptStatus.
func (p *OTAProvider) reportStatus(ctx context.Context, a *OTAUpdateAttempt, status OTAUpdateStatus, unless ...OTAUpdateStatus) {
	if p.mgr.ReportAttemptStatus(ctx, a, status, unless...) {
		v, _ := a.Version()
		p.observe(ctx, a.Peer(), status, v)
	}
}

// observe tells [OTAProviderConfig].OnAttemptStatus of a status.
func (p *OTAProvider) observe(ctx context.Context, peer OTAPeer, status OTAUpdateStatus, version uint32) {
	if fn := p.cfg.OnAttemptStatus; fn != nil {
		fn(committed(ctx), peer, status, version)
	}
}

// MatterDropFabric implements [contract.FabricScopedState]: the manager,
// when it holds fabric-scoped state ([NewOTAStandaloneManager] does),
// forgets the removed fabric's update attempts and withdraws its
// requestors' transfer scope, so a later fabric that receives the index
// inherits none of it. matter.js ends nothing at a fabric's removal. The
// provider then withdraws the scope of every requestor of the fabric it
// enabled and has not withdrawn since, whatever manager runs and whatever
// ended the requestor's attempt.
func (p *OTAProvider) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	var err error
	if fs, ok := p.mgr.(contract.FabricScopedState); ok {
		err = fs.MatterDropFabric(ctx, fabricIndex)
	}
	p.withdrawScopes(fabricIndex)
	return err
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// the manager holds update attempts of, when it reports them, and those
// of the requestors whose BDX scope the provider holds enabled.
func (p *OTAProvider) MatterHeldFabrics() []datatype.FabricIndex {
	var out []datatype.FabricIndex
	if fs, ok := p.mgr.(contract.FabricScopedState); ok {
		out = fs.MatterHeldFabrics()
	}
	p.scopeMu.Lock()
	for peer := range p.scoped {
		out = append(out, peer.FabricIndex)
	}
	p.scopeMu.Unlock()
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// MatterDescribe implements [contract.ClusterServer].
func (p *OTAProvider) MatterDescribe() contract.ClusterDescription {
	d := p.inst.MatterDescribe()
	return d
}
