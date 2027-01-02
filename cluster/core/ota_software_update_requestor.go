// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/destguard"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// OTASoftwareUpdateRequestor is the OTA Software Update Requestor (0x002A)
// on the root endpoint: it asks the OTA providers it knows for a newer
// image, downloads one over BDX — or over HTTPS where the host announces
// it — has the host apply it and reports the outcome (ADR 0019).
//
// A port of matter.js packages/node/src/behaviors/
// ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts at
// 2fc8945be, rule for rule; each method names the lines it transcribes.
// ota_requestor_query.go holds the query, download and apply half. Where the Go
// surface differs:
//
//   - matter.js's behavior state and transactions become a mutex; a query
//     runs on its own goroutine, as matter.js's reactor timer runs it.
//   - The host's extension interface (OtaSoftwareUpdateRequestorServer.ts:1483-1487, requestUserConsent and
//     applyUpdate) is the [OTAApplier] port; validateUpdateFile is not
//     overridable — the host validates further in ApplyUpdate.
//   - The download location (OtaSoftwareUpdateRequestorServer.ts:210-226, a blob "ota-<vendor>-<product>" in
//     the node's BDX store) is the file of that name in a host-provided
//     directory, written through a temporary file ([bdx.FileSink]).
//   - An HTTPS download (#handleHttpsDownload, OtaSoftwareUpdateRequestorServer.ts:1032-1106) goes through
//     the host's [OTAHTTPClient] and is bounded in size and time, which
//     matter.js's fetch is not (BD-Matter-OTARequestor-HTTPS).
//   - DefaultOTAProviders is fabric-scoped, which specserver.Server refuses
//     (specserver.ErrFabricScoped), so the server is built on [specserver.Elements] as
//     EcosystemInformation is.
//   - The OtaRequestor device type that initialize adds to the endpoint
//     (OtaSoftwareUpdateRequestorServer.ts:190) is the host's to list in the root Descriptor:
//     [OTARequestorDeviceType].
type OTASoftwareUpdateRequestor struct {
	*specserver.Elements
	changes cluster.AttributeChanges

	cfg    OTARequestorConfig
	clock  clock.Clock
	rnd    func(int) int
	logger *slog.Logger
	dv     contract.DataVersionTracker

	// writeMu serialises a controller's DefaultOTAProviders writes: one
	// write's read of the fabric's held entries, its comparison and its
	// store are one step, so a write that answers unchanged has stored
	// nothing and the stores land in the order the writes commit (matter.js
	// holds the datasource across a write's change and the commit's
	// comparison, packages/node/src/behavior/state/managed/
	// Datasource.ts:1554-1559 and :1662-1673 at 2fc8945be). It is taken
	// before mu, never under it, and the store is called under it.
	writeMu sync.Mutex
	// mu guards the emitter, the endpoint, the attribute state, the
	// persisted state and the query state: every field below it up to
	// stopped, work aside (it has its own).
	mu sync.Mutex
	// persistSem serialises persist: snapshot and save are one step. Taken
	// before mu, never under it. A one-slot channel rather than a
	// sync.Mutex: a persist waiting behind a save held up in the store is
	// then durably blocked, which a synctest bubble can observe.
	persistSem chan struct{}
	emitter    contract.EventEmitter
	endpoint   datatype.EndpointNumber

	// Attribute state.
	defaults       []otadef.ProviderLocation
	updatePossible bool
	state          otadef.UpdateStateEnum
	progress       *uint8

	// Persisted state beside the attributes (OtaSoftwareUpdateRequestorServer.ts:1398, OtaSoftwareUpdateRequestorServer.ts:1406).
	active     []activeProvider
	inProgress *updateInProgress
	// dropOwed names each fabric whose drop removed active providers from
	// memory while the store refused the state without them: the store
	// may still hold them. It is listed as held, and the next save that
	// lands — the reconcile's drop, any other persist — settles it.
	dropOwed map[datatype.FabricIndex]bool
	// saveOwed is set by every save the store refused, a drop's or any
	// other: the store may hold active providers memory no longer does,
	// so the next drop saves even when memory does not change; the next
	// save that lands clears it.
	saveOwed bool

	// Internal state (OtaSoftwareUpdateRequestorServer.ts:1449-1481).
	timer        *queryTimer
	queryRunning bool
	// queryFabric is the fabric of the provider the running query asks, and
	// queryFabricGone whether that fabric was dropped since.
	queryFabric     datatype.FabricIndex
	queryFabricGone bool
	// reporting is the previous update whose report runs (online).
	reporting       *updateInProgress
	selected        *otadef.ProviderLocation
	providerRetries int
	pendingApply    *pendingApply
	// announcedDuringQuery are the announcements that arrived while a
	// query ran, handled once it ends (announceOtaProvider).
	announcedDuringQuery []otaAnnouncement
	// runCtx is the background work's context (goRun) and cancelRun ends
	// it; Start replaces both, Stop calls cancelRun. Guarded by mu.
	runCtx           context.Context //nolint:containedctx // the background work's lifetime, from construction (then Start) to Stop
	cancelRun        context.CancelFunc
	work             serverlife.Life
	started, stopped bool
	// diagSink is the node's ota recorder (internal/coreseam
	// ObserveOTARequestor); nil records nothing.
	diagSink atomic.Pointer[pairsignal.Sink]
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (r *OTASoftwareUpdateRequestor) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return r.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (r *OTASoftwareUpdateRequestor) SettleChanges(ctx context.Context) { r.changes.SettleChanges(ctx) }

// signal hands e to the ota recorder, stamped with the requestor's
// clock; never under mu.
func (r *OTASoftwareUpdateRequestor) signal(e pairsignal.Event) {
	if sink := r.diagSink.Load(); sink != nil {
		e.At = r.clock.Now()
		(*sink)(e)
	}
}

// OTARequestorConfig configures [NewOTASoftwareUpdateRequestor].
type OTARequestorConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// NodeInformation reads the root's BasicInformation, as matter.js's
	// #basicInformationState does (OtaSoftwareUpdateRequestorServer.ts:1258-1264). Required;
	// [BasicInformation.OTANodeInformation] is the usual source.
	NodeInformation func() OTANodeInformation
	// Connector reaches a provider; nil fails every query as a provider
	// that cannot be reached (*bridge.Bridge implements it).
	Connector OTAProviderConnector
	// Applier is the host's extension interface; nil makes consent and
	// apply fail as matter.js's unimplemented defaults do (OtaSoftwareUpdateRequestorServer.ts:1337-1348).
	Applier OTAApplier
	// Store persists DefaultOTAProviders and the requestor state; nil keeps
	// both in memory. Every store.Port implements it.
	Store OTARequestorStore
	// DownloadDir is the directory the image is downloaded to. Required.
	DownloadDir string
	// UpdatesDisabled starts the requestor with the UpdatePossible attribute
	// false, whose default is true; [OTASoftwareUpdateRequestor.SetUpdatePossible]
	// changes it.
	UpdatesDisabled bool
	// CanConsent says the host can ask the user for consent (OtaSoftwareUpdateRequestorServer.ts:1425,
	// default false).
	CanConsent bool
	// TransferProtocols are the download protocols QueryImage announces
	// (transferProtocolsSupported, OtaSoftwareUpdateRequestorServer.ts:1411-1416); empty is BDX synchronous
	// alone, matter.js's default. Add [provdef.DownloadProtocolHttps] only where
	// the node reaches the image hosts, as matter.js advises there. A list
	// without [provdef.DownloadProtocolBdxSynchronous] does not conform and is
	// refused, as is another protocol.
	TransferProtocols []provdef.DownloadProtocolEnum
	// HTTPClient sends the GET of an HTTPS download; *http.Client
	// implements it. The provider names the URL, so nil is a client of the
	// module that connects to public addresses only: a loopback, private,
	// link-local, unspecified or multicast address is refused when it is
	// dialled, for the URL and every redirect, and a redirect is followed
	// only to an https:// target, ten at most. The environment's proxy is
	// used, which resolves the names it is handed. A host whose provider
	// names images on the local network passes a client of its own; that one
	// — proxy, TLS roots, addresses — is the host's policy, redirects
	// included.
	HTTPClient OTAHTTPClient
	// MaxDownloadSize is the size in bytes up to which an image is
	// downloaded, over BDX as over HTTPS: the room the device has for one.
	// For a larger one there is one attempt, and a BDX provider
	// is answered LengthTooLarge — a definite length above it at the
	// transfer's negotiation, before the first block; an HTTPS
	// Content-Length above it before the body is read. 0 is
	// [bdx.DefaultMaxTransferSize], 102,400,000 bytes; a negative value
	// fails the constructor.
	// Mirrors matter.js
	// packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:1435-1441 (at 2fc8945be)
	// (maxDownloadSize), its validation :176-181.
	MaxDownloadSize int64
	// HTTPSIdleTimeout is how long an HTTPS download may receive nothing —
	// from the request to the response, and between two reads of its body
	// — on TimeSource; 0 is 60 seconds. A download stalled that long
	// fails; a slow link that keeps delivering has 24 hours in all, as a
	// download over BDX has.
	HTTPSIdleTimeout time.Duration
	// UpdateQueryInterval is how often a provider is queried (OtaSoftwareUpdateRequestorServer.ts:1409,
	// default 24 h).
	UpdateQueryInterval time.Duration
	// MinimumQueryInterval floors the delay a Busy answer names (OtaSoftwareUpdateRequestorServer.ts:1379,
	// default 120 s; lowering it does not conform).
	MinimumQueryInterval time.Duration
	// MinimumApplyDelay floors the delay an AwaitNextAction answer names
	// (OtaSoftwareUpdateRequestorServer.ts:1390, default 2 min; lowering it does not conform).
	MinimumApplyDelay time.Duration
	// AnnouncedUpdateQueryDelay is the wait after an announcement other than a
	// simple one; 0 is a random 1-600 s, which spreads the queries of many nodes that
	// hear the same announcement. In matter.js only an unset delay is random and 0
	// asks at once (OtaSoftwareUpdateRequestorServer.ts:419 at 2fc8945be); a wait of a
	// nanosecond does so here (BD-Matter-OTARequestor-AnnouncedDelayZero).
	AnnouncedUpdateQueryDelay time.Duration
	// TimeSource is the requestor's clock; nil is [clock.System].
	TimeSource clock.Clock
	// Rand replaces the random source (tests).
	Rand func(n int) int
	// Logger receives the requestor's log lines; nil is slog.Default.
	Logger *slog.Logger
}

// OTANodeInformation is what the requestor reads from BasicInformation.
type OTANodeInformation struct {
	VendorID              datatype.VendorID
	ProductID             uint16
	SoftwareVersion       uint32
	SoftwareVersionString string
	HardwareVersion       uint16
	Location              string
	LocalConfigDisabled   bool
}

// OTAProviderConnector reaches an OTA provider over a secure session this
// node initiates (matter.js #connectOtaProviderFor, OtaSoftwareUpdateRequestorServer.ts:562-574).
type OTAProviderConnector interface {
	ConnectOTAProvider(ctx context.Context, fabricIndex datatype.FabricIndex, providerNodeID datatype.NodeID) (OTAProviderSession, error)
}

// OTAHTTPClient sends the GET of an HTTPS download (matter.js's fetch,
// OtaSoftwareUpdateRequestorServer.ts:1033); *http.Client implements it. The request carries the download's
// context, which ends when the download stalls for
// [OTARequestorConfig].HTTPSIdleTimeout. Its redirect policy is its own:
// only the module's client, used when [OTARequestorConfig].HTTPClient is
// nil, refuses a redirect to a target other than https:// and an address
// that is not public.
type OTAHTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// OTAProviderSession is a secure session with a provider.
type OTAProviderSession interface {
	// Invoke sends one command and returns the fields of the response
	// command, nil for a status-only Success; another status is an error.
	Invoke(ctx context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID, fields spec.Encodable) (*spec.Node, error)
	// OpenExchange opens a new exchange on the session for a BDX transfer.
	// An exchange that also has a `Reliable() bool` method reporting true
	// runs over TCP, and the requestor asks for 8192-byte blocks on it
	// instead of 1024 (matter.js `messenger.channel.type === "tcp"`,
	// OtaSoftwareUpdateRequestorServer.ts:986-989); the bridge's exchanges have it.
	OpenExchange(ctx context.Context) (bdx.Exchange, error)
}

// reliableExchange is the optional capability of an [OTAProviderSession]
// exchange that runs over a reliable (TCP) channel.
type reliableExchange interface {
	Reliable() bool
}

// OTAApplier is the host's part of an update: matter.js's extension
// interface (OtaSoftwareUpdateRequestorServer.ts:1483-1487).
type OTAApplier interface {
	// RequestUserConsent asks the user whether to update to the version;
	// asked only when CanConsent is set and the provider wants consent
	// (requestUserConsent, OtaSoftwareUpdateRequestorServer.ts:1341-1348).
	// newSoftwareVersionString is the provider's text as sent, of any length
	// and possibly empty: nothing holds it to the model's 1 to 64.
	RequestUserConsent(ctx context.Context, newSoftwareVersion uint32, newSoftwareVersionString string) (bool, error)
	// ApplyUpdate applies the downloaded image at file
	// (applyUpdate, OtaSoftwareUpdateRequestorServer.ts:1337-1339). A product restarts into the new version,
	// after which [OTASoftwareUpdateRequestor.Start] reports it applied.
	//
	// The requestor has checked that the image's header parses, that the
	// payload has the size and the digest the header states, and that the
	// header's version is the one offered. The digest shows a damaged image,
	// not who made it: whoever makes an image writes its header too. The
	// requestor has not checked the header's vendor and product against the
	// node's, nor a signature. The image comes from a provider any
	// administrator can name, so before it installs anything the host verifies
	// its vendor's signature over the payload, and the vendor and product ids;
	// matter.js leaves the signature to the product too (validateUpdateFile,
	// OtaSoftwareUpdateRequestorServer.ts:1161-1168 at 2fc8945be).
	//
	// The file is the host's from here: move it away or delete it. The next
	// query deletes one it still finds, never applies it, and asks again.
	ApplyUpdate(ctx context.Context, newSoftwareVersion uint32, file string) error
}

// OTARequestorStore persists the requestor: the store.OTA area, which every
// store.Port implements.
type OTARequestorStore interface {
	ListDefaultOTAProviders(ctx context.Context) ([]store.OTAProviderLocation, error)
	ReplaceDefaultOTAProviders(ctx context.Context, fabricIndex datatype.FabricIndex, entries []store.OTAProviderLocation) error
	LoadOTARequestorState(ctx context.Context) ([]byte, bool, error)
	SaveOTARequestorState(ctx context.Context, state []byte) error
}

// activeProvider is an ActiveProviderLocation (OtaSoftwareUpdateRequestorServer.ts:67-71).
type activeProvider struct {
	Location otadef.ProviderLocation
	// PreviousQueryTimestamp is milliseconds since the epoch, nil before
	// the provider was queried.
	PreviousQueryTimestamp *int64
	MetadataForNode        []byte
}

// updateInProgress is UpdateInProgressDetails (OtaSoftwareUpdateRequestorServer.ts:73-77).
type updateInProgress struct {
	NewSoftwareVersion uint32
	Location           *otadef.ProviderLocation
	UpdateToken        []byte
}

// pendingApply is an update #prepareApplyUpdate recorded, applied once the
// query that prepared it ends (OtaSoftwareUpdateRequestorServer.ts:1302-1303, transaction.onFinalize).
type pendingApply struct {
	version uint32
	file    string
	// hasProvider: a provider offered the update, whose fabric's drop takes it.
	hasProvider bool
}

// The matter.js constants of the requestor.
const (
	// otaBdxMaxBlockSizeTCP: OTA_BDX_MAX_BLOCK_SIZE_TCP (OtaSoftwareUpdateRequestorServer.ts:56), asked for
	// over a TCP channel (OtaSoftwareUpdateRequestorServer.ts:986-989).
	otaBdxMaxBlockSizeTCP = 8192
	// otaBdxMaxBlockSizeNonTCP: OTA_BDX_MAX_BLOCK_SIZE_NON_TCP (OtaSoftwareUpdateRequestorServer.ts:57).
	otaBdxMaxBlockSizeNonTCP = 1024
	// otaMaxBusyRetries: MAX_BUSY_RETRIES (OtaSoftwareUpdateRequestorServer.ts:63).
	otaMaxBusyRetries = 3
	// otaBdxDownloadAttempts: "We try up to 3 times" (OtaSoftwareUpdateRequestorServer.ts:974, OtaSoftwareUpdateRequestorServer.ts:1010).
	otaBdxDownloadAttempts = 3
	// otaMaxDelay caps every delay a provider requests (OtaSoftwareUpdateRequestorServer.ts:818, OtaSoftwareUpdateRequestorServer.ts:839, OtaSoftwareUpdateRequestorServer.ts:922).
	otaMaxDelay = 24 * time.Hour
	// otaMaxDownloadTime is how long one image's download may take, all its
	// attempts together, over BDX as over HTTPS. A provider that keeps moving a
	// byte in time restarts the idle windows, so without it one download holds
	// the requestor, which updates from no other provider meanwhile. The number
	// is this module's judgement, the delay a provider may ask for: at the
	// default size cap it needs some 1.2 kB a second. matter.js has no such
	// bound (BD-Matter-OTARequestor-HTTPS).
	otaMaxDownloadTime = 24 * time.Hour
	// otaCommissionedQueryDelay: #scheduleInitialQuery (OtaSoftwareUpdateRequestorServer.ts:260-262).
	otaCommissionedQueryDelay = 30 * time.Second
)

// defaultOtaMaxDownloadSize is the default of
// [OTARequestorConfig].MaxDownloadSize: [bdx.DefaultMaxTransferSize],
// 102,400,000 bytes, as matter.js's requestor defaults it to
// BdxSessionConfiguration.DEFAULT_MAX_TRANSFER_SIZE
// (OtaSoftwareUpdateRequestorServer.ts:1441 at 2fc8945be).
const defaultOtaMaxDownloadSize = bdx.DefaultMaxTransferSize

// defaultOtaHTTPSIdleTimeout bounds the stall of an HTTPS download, which
// matter.js's fetch does not (BD-Matter-OTARequestor-HTTPS);
// [OTARequestorConfig].HTTPSIdleTimeout overrides it.
const defaultOtaHTTPSIdleTimeout = 60 * time.Second

// scheduleReason is ScheduleReason (OtaSoftwareUpdateRequestorServer.ts:91-97).
type scheduleReason uint8

const (
	reasonNewQuery scheduleReason = iota
	reasonNoUpdateAvailable
	reasonBusy
	reasonAnnounced
	reasonCommissioned
)

func (r scheduleReason) String() string {
	return [...]string{"NewQuery", "NoUpdateAvailable", "Busy", "Announced", "Commissioned"}[r]
}

// Cluster identity and attribute ids, the generated definition's.
const (
	otaRequestorClusterID = otadef.ClusterID

	otaRequestorAttrDefaultOTAProviders = otadef.AttrDefaultOtaProviders
	otaRequestorAttrUpdatePossible      = otadef.AttrUpdatePossible
	otaRequestorAttrUpdateState         = otadef.AttrUpdateState
	otaRequestorAttrUpdateStateProgress = otadef.AttrUpdateStateProgress
)

// otaRequestorInst is the definition bound with AnnounceOtaProvider, which
// matter.js's server implements (OtaSoftwareUpdateRequestorServer.ts:385).
var otaRequestorInst = derived(otadef.Definition, specserver.Selection{Commands: []datatype.CommandID{otadef.CmdAnnounceOtaProvider}})

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*OTASoftwareUpdateRequestor)(nil)
	_ contract.ClusterDataVersion      = (*OTASoftwareUpdateRequestor)(nil)
	_ contract.AttributeChangeNotifier = (*OTASoftwareUpdateRequestor)(nil)
	_ contract.EventReceiver           = (*OTASoftwareUpdateRequestor)(nil)
	_ contract.FabricScopedState       = (*OTASoftwareUpdateRequestor)(nil)
)

// OTARequestorDeviceType is the OtaRequestor device type the requestor's
// endpoint lists (matter.js initialize, OtaSoftwareUpdateRequestorServer.ts:190:
// `addDeviceTypes("OtaRequestor")`), with the revision it has at version.
func OTARequestorDeviceType(version *schema.VersionProfile) descdef.DeviceTypeStruct {
	const id = 0x0012 // OtaRequestor (ota-requestor.element.ts)
	rev, _ := version.DeviceTypeRevision(id)
	return descdef.DeviceTypeStruct{DeviceType: id, Revision: rev}
}

// NewOTASoftwareUpdateRequestor builds the requestor. It does nothing on
// the network until [OTASoftwareUpdateRequestor.Start].
func NewOTASoftwareUpdateRequestor(cfg OTARequestorConfig) (*OTASoftwareUpdateRequestor, error) {
	if err := versiondef.Check(cfg.Version, "core.OTARequestorConfig"); err != nil {
		return nil, err
	}
	if cfg.NodeInformation == nil {
		return nil, errors.New("core: OTA requestor needs NodeInformation")
	}
	if cfg.DownloadDir == "" {
		return nil, errors.New("core: OTA requestor needs a DownloadDir")
	}
	if cfg.UpdateQueryInterval <= 0 {
		cfg.UpdateQueryInterval = 24 * time.Hour
	}
	if cfg.MinimumQueryInterval <= 0 {
		cfg.MinimumQueryInterval = 120 * time.Second
	}
	if cfg.MinimumApplyDelay <= 0 {
		cfg.MinimumApplyDelay = 2 * time.Minute
	}
	for _, p := range cfg.TransferProtocols {
		if p != provdef.DownloadProtocolBdxSynchronous && p != provdef.DownloadProtocolHttps {
			return nil, fmt.Errorf("core: OTA requestor cannot download over protocol %d", p)
		}
	}
	if len(cfg.TransferProtocols) == 0 {
		cfg.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous}
	} else if !slices.Contains(cfg.TransferProtocols, provdef.DownloadProtocolBdxSynchronous) {
		// matter.js's query carries BDX synchronous by default
		// (OtaSoftwareUpdateRequestorServer.ts:1411-1416 at 2fc8945be).
		return nil, errors.New("core: OTA requestor TransferProtocols must include otasoftwareupdateprovider.DownloadProtocolBdxSynchronous")
	} else {
		cfg.TransferProtocols = slices.Clone(cfg.TransferProtocols)
	}
	if cfg.HTTPClient == nil && slices.Contains(cfg.TransferProtocols, provdef.DownloadProtocolHttps) {
		cfg.HTTPClient = otaDefaultHTTPClient(destguard.Default())
	}
	switch {
	case cfg.MaxDownloadSize < 0:
		return nil, fmt.Errorf("core: OTA requestor MaxDownloadSize is %d, not a size", cfg.MaxDownloadSize)
	case cfg.MaxDownloadSize == 0:
		cfg.MaxDownloadSize = defaultOtaMaxDownloadSize
	}
	if cfg.HTTPSIdleTimeout <= 0 {
		cfg.HTTPSIdleTimeout = defaultOtaHTTPSIdleTimeout
	}
	inst, err := otaRequestorInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	r := &OTASoftwareUpdateRequestor{
		Elements:       inst,
		persistSem:     make(chan struct{}, 1),
		cfg:            cfg,
		rnd:            cfg.Rand,
		logger:         cfg.Logger,
		updatePossible: !cfg.UpdatesDisabled,
		// initialize (OtaSoftwareUpdateRequestorServer.ts:184-187): an Unknown state becomes Idle.
		state: otadef.UpdateStateIdle,
	}
	r.clock = clock.Or(cfg.TimeSource)
	if r.rnd == nil {
		r.rnd = rand.IntN
	}
	if r.logger == nil {
		r.logger = slog.Default()
	}
	r.runCtx, r.cancelRun = context.WithCancel(context.Background())
	return r, nil
}

// downloadPath is the download location (OtaSoftwareUpdateRequestorServer.ts:210-226): "ota-<vendor>-<product>"
// in the download directory.
func (r *OTASoftwareUpdateRequestor) downloadPath() string {
	info := r.cfg.NodeInformation()
	return filepath.Join(r.cfg.DownloadDir, fmt.Sprintf("ota-%d-%d", info.VendorID, info.ProductID))
}

// SetEndpoint is told the endpoint the server lives on; its events carry it.
func (r *OTASoftwareUpdateRequestor) SetEndpoint(endpoint datatype.EndpointNumber) {
	r.mu.Lock()
	r.endpoint = endpoint
	r.mu.Unlock()
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (r *OTASoftwareUpdateRequestor) SetMatterEventEmitter(emitter contract.EventEmitter) {
	r.mu.Lock()
	r.emitter = emitter
	r.mu.Unlock()
}

func (r *OTASoftwareUpdateRequestor) emit(ctx context.Context, eventID datatype.EventID, data any) {
	r.mu.Lock()
	emitter, ep := r.emitter, r.endpoint
	r.mu.Unlock()
	if emitter != nil {
		emitter.MatterEmitEvent(ctx, ep, otadef.ClusterID, eventID, data, r.EventPriority(eventID))
	}
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (r *OTASoftwareUpdateRequestor) MatterDataVersion() datatype.DataVersion { return r.dv.Current() }

// valueLocked is what a read without a request answers for attrID; mu is
// held.
func (r *OTASoftwareUpdateRequestor) valueLocked(attrID datatype.AttributeID) any {
	v, _ := r.readLocked(attrID, false, 0)
	return v
}

// storeLocked runs change, which changes attrID in the hold st of mu, and
// queues the change with an advance of the data version; one that leaves the
// value as it was is none.
func (r *OTASoftwareUpdateRequestor) storeLocked(ctx context.Context, st *cluster.Storing, origin contract.Origin, attrID datatype.AttributeID, change func()) {
	before := changetx.Snapshot([]datatype.AttributeID{attrID}, r.valueLocked)
	change()
	if changed := changetx.Changed(before, r.valueLocked); len(changed) > 0 {
		r.dv.Bump()
		st.NotifyValues(ctx, origin, changed)
	}
}

// readPlain answers a read without a request: every fabric's providers.
func (r *OTASoftwareUpdateRequestor) readPlain(attrID datatype.AttributeID) (any, bool) {
	return r.read(attrID, false, 0)
}

// readScoped is MatterRead's read by its reader: a
// fabric-filtered read of DefaultOTAProviders sees the reading fabric's
// entries, an unfiltered one every fabric's (ProviderLocation has no
// fabric-sensitive field).
func (r *OTASoftwareUpdateRequestor) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, request := subject.FabricView()
	if !request {
		return r.readPlain(attrID) //nolint:contextcheck // MatterRead is the cluster-interface read without a request; it takes no ctx by contract
	}
	return r.read(attrID, filtered, fabric)
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (r *OTASoftwareUpdateRequestor) MatterDescribe() contract.ClusterDescription {
	d := r.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [OTASoftwareUpdateRequestor.readScoped] for a reader its value depends on, and
// [OTASoftwareUpdateRequestor.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (r *OTASoftwareUpdateRequestor) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := r.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, r.cfg.Version, r.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return r.readPlain(attrID)
}

func (r *OTASoftwareUpdateRequestor) read(attrID datatype.AttributeID, filtered bool, fabric datatype.FabricIndex) (any, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readLocked(attrID, filtered, fabric)
}

// readLocked is read with mu held.
func (r *OTASoftwareUpdateRequestor) readLocked(attrID datatype.AttributeID, filtered bool, fabric datatype.FabricIndex) (any, bool) {
	switch attrID {
	case otadef.AttrDefaultOtaProviders:
		out := spec.List[otadef.ProviderLocation]{}
		for _, p := range r.defaults {
			if !filtered || p.FabricIndex == fabric {
				out = append(out, p)
			}
		}
		return out, true
	case otadef.AttrUpdatePossible:
		return r.updatePossible, true
	case otadef.AttrUpdateState:
		return uint8(r.state), true
	case otadef.AttrUpdateStateProgress:
		if r.progress == nil {
			return nil, true
		}
		return *r.progress, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return r.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite implements [contract.ClusterServer]. Only DefaultOTAProviders
// is writable: a fabric-scoped list, so the written entries replace the
// accessing fabric's, stamped with its FabricIndex.
//
// It names the written attribute when it
// stored the entries — they differed from the accessing fabric's held
// ones, wherever those sit in the list. Entries equal to the held ones
// are not stored, advance no version and report nothing; the read, the
// comparison and the store hold writeMu, and the entries replace the
// fabric's own in the list as it is when the write commits.
func (r *OTASoftwareUpdateRequestor) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	if attrID != otadef.AttrDefaultOtaProviders {
		_, err := r.ValidateWrite(attrID, value, nil)
		return nil, refusedWrite(fmt.Errorf("core: OtaSoftwareUpdateRequestor attribute 0x%04X is not writable", attrID), err)
	}
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: OtaSoftwareUpdateRequestor: DefaultOTAProviders written without an accessing fabric")
	}
	written, ok := value.(spec.List[otadef.ProviderLocation])
	if !ok {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: OtaSoftwareUpdateRequestor: DefaultOTAProviders value %T", value)
	}
	entries := make(spec.List[otadef.ProviderLocation], len(written))
	for i, e := range written {
		e.FabricIndex = fabric
		entries[i] = e
	}
	if _, err := r.ValidateWrite(attrID, entries, nil); err != nil {
		return nil, err
	}

	r.writeMu.Lock()
	r.mu.Lock()
	next := make([]otadef.ProviderLocation, 0, len(r.defaults)+len(entries))
	var held []otadef.ProviderLocation
	for _, p := range r.defaults {
		if p.FabricIndex != fabric {
			next = append(next, p)
		} else {
			held = append(held, p)
		}
	}
	next = append(next, entries...)
	r.mu.Unlock()
	// The fabric's entries as they are: nothing is stored, nothing
	// reported and nothing scheduled — matter.js reacts to
	// defaultOtaProviders$Changed (OtaSoftwareUpdateRequestorServer.ts:197),
	// which a commit emits only for a changed value (Datasource.ts:1692-1708
	// at 2fc8945be, #noteIfChanged).
	if slices.Equal(held, entries) {
		r.writeMu.Unlock()
		return nil, nil
	}

	// #assertDefaultOtaProviders (OtaSoftwareUpdateRequestorServer.ts:348-358): one entry per FabricIndex.
	seen := map[datatype.FabricIndex]bool{}
	for _, p := range next {
		if seen[p.FabricIndex] {
			r.writeMu.Unlock()
			return nil, spec.Errorf(contract.StatusConstraintError, "core: OtaSoftwareUpdateRequestor: fabric %d has two DefaultOTAProviders entries, one is allowed", p.FabricIndex)
		}
		seen[p.FabricIndex] = true
	}

	if r.cfg.Store != nil {
		rows := make([]store.OTAProviderLocation, len(entries))
		for i, e := range entries {
			rows[i] = store.OTAProviderLocation{FabricIndex: fabric, ProviderNodeID: e.ProviderNodeId, Endpoint: e.Endpoint}
		}
		if err := observe.Caught(func() error { return r.cfg.Store.ReplaceDefaultOTAProviders(context.WithoutCancel(ctx), fabric, rows) }); err != nil {
			r.writeMu.Unlock()
			observe.Raise(err)
			return nil, spec.Errorf(contract.StatusFailure, "core: OtaSoftwareUpdateRequestor: %s", err.Error())
		}
	}
	// The entries replace the fabric's own in the list as it is now: a
	// change another path made to another fabric's entries since the read
	// above (a provider removed, a fabric dropped) stands.
	r.mu.Lock()
	st := r.changes.Locked(&r.mu)
	r.storeLocked(ctx, st, contract.OriginControllerWrite, otadef.AttrDefaultOtaProviders, func() {
		others := slices.DeleteFunc(slices.Clone(r.defaults), func(p otadef.ProviderLocation) bool { return p.FabricIndex == fabric })
		r.defaults = slices.Concat(others, entries)
	})
	r.mu.Unlock()
	r.writeMu.Unlock()
	st.Unlock()
	r.handleUpdatedDefaultOtaProviders(ctx, fabric, entries)
	return []datatype.AttributeID{attrID}, nil
}

// handleUpdatedDefaultOtaProviders mirrors #handleUpdatedDefaultOtaProviders
// (OtaSoftwareUpdateRequestorServer.ts:361-377): the writing fabric's new provider becomes active, and a
// requestor without a query timer schedules one 1-11 minutes out.
func (r *OTASoftwareUpdateRequestor) handleUpdatedDefaultOtaProviders(ctx context.Context, fabric datatype.FabricIndex, entries []otadef.ProviderLocation) {
	for _, p := range entries {
		if p.FabricIndex == fabric {
			r.logger.InfoContext(ctx, "matter.ota.default_provider_changed", slog.Int("fabric_index", int(fabric)), slog.Uint64("provider", uint64(p.ProviderNodeId)))
			r.addActiveOtaProvider(ctx, p, nil)
			break
		}
	}
	r.mu.Lock()
	noTimer := r.timer == nil
	hasActive := len(r.active) > 0
	r.mu.Unlock()
	if noTimer && hasActive {
		d := time.Duration(r.rnd(599)+60) * time.Second // OtaSoftwareUpdateRequestorServer.ts:375, random delay 1..11 min
		r.scheduleUpdateQuery(&d, reasonAnnounced, nil)
	}
}

// MatterInvoke implements [contract.ClusterServer]: AnnounceOTAProvider.
func (r *OTASoftwareUpdateRequestor) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if cmdID != otadef.CmdAnnounceOtaProvider || !r.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("core: OtaSoftwareUpdateRequestor command 0x%02X not supported", cmdID)
	}
	req, ok := fields.(otadef.AnnounceOtaProviderRequest)
	if !ok {
		if p, isPtr := fields.(*otadef.AnnounceOtaProviderRequest); isPtr && p != nil {
			req, ok = *p, true
		}
	}
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: OtaSoftwareUpdateRequestor: AnnounceOTAProvider fields %T", fields)
	}
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return nil, r.announceOtaProvider(ctx, fabric, req)
	}
	// An announcement that arrives while a query runs is handled once the
	// query ended, so the query it schedules neither overlaps the running
	// one nor is skipped by it (performUpdateQuery). matter.js handles it
	// after the query because the announcement's state change
	// (#addActiveOtaProvider) waits for the transaction the running query
	// holds (OtaSoftwareUpdateRequestorServer.ts:385-429, :577-591 at
	// 2fc8945be; OtaTest.ts:716); the Go requestor answers the
	// command at once and defers the handling, rather than holding the
	// answer for as long as a query runs.
	r.mu.Lock()
	if r.queryRunning {
		r.deferAnnouncementLocked(otaAnnouncement{ctx: hostcall.Enter(ctx), fabric: fabric, req: req})
		r.mu.Unlock()
		r.logger.InfoContext(ctx, "matter.ota.announcement_after_query", slog.Uint64("provider", uint64(req.ProviderNodeId)))
		return nil, nil
	}
	r.mu.Unlock()
	return nil, r.announceOtaProvider(ctx, fabric, req)
}

// otaActiveProvidersPerFabric is the share of the active provider list one
// fabric's announcements hold, and of the announcements deferred behind a
// query. matter.js bounds the list nowhere (#addActiveOtaProvider pushes,
// OtaSoftwareUpdateRequestorServer.ts:432-447 at 2fc8945be) and handles an
// announcement inline (:385-429); one fabric's Administer subject could
// grow the list —
// and the state stored with each announcement — for every fabric. The
// number is the module's: one DefaultOTAProviders entry per fabric and
// room for three announced providers beside it.
const otaActiveProvidersPerFabric = 4

// otaAnnouncement is an AnnounceOTAProvider handled after the running
// query.
type otaAnnouncement struct {
	ctx    context.Context // the announcing call's, entered (hostcall.Enter)
	fabric datatype.FabricIndex
	req    otadef.AnnounceOtaProviderRequest
}

// deferAnnouncementLocked queues a for the end of the running query: the
// latest announcement of a (fabric, provider) replaces an earlier one, and
// a fabric's deferred announcements are held to
// otaActiveProvidersPerFabric, the oldest dropped. Caller holds mu.
func (r *OTASoftwareUpdateRequestor) deferAnnouncementLocked(a otaAnnouncement) {
	q := slices.DeleteFunc(r.announcedDuringQuery, func(e otaAnnouncement) bool {
		return e.fabric == a.fabric && e.req.ProviderNodeId == a.req.ProviderNodeId
	})
	n := 0
	for _, e := range q {
		if e.fabric == a.fabric {
			n++
		}
	}
	if n >= otaActiveProvidersPerFabric {
		if i := slices.IndexFunc(q, func(e otaAnnouncement) bool { return e.fabric == a.fabric }); i >= 0 {
			q = slices.Delete(q, i, i+1)
		}
	}
	r.announcedDuringQuery = q
	r.announcedDuringQuery = append(r.announcedDuringQuery, a)
}

// announceOtaProvider mirrors announceOtaProvider (OtaSoftwareUpdateRequestorServer.ts:385-429).
func (r *OTASoftwareUpdateRequestor) announceOtaProvider(ctx context.Context, fabric datatype.FabricIndex, req otadef.AnnounceOtaProviderRequest) error {
	// OtaSoftwareUpdateRequestorServer.ts:392-398: an accessing fabric is required.
	if fabric == 0 {
		return spec.Errorf(contract.StatusUnsupportedAccess, "core: OtaSoftwareUpdateRequestor: an AnnounceOTAProvider without a fabric is refused")
	}
	provider := otadef.ProviderLocation{FabricIndex: fabric, ProviderNodeId: req.ProviderNodeId, Endpoint: req.Endpoint}
	var metadata []byte
	if req.MetadataForNode != nil {
		metadata = *req.MetadataForNode
	}
	r.addActiveOtaProvider(ctx, provider, metadata)
	r.logger.InfoContext(ctx, "matter.ota.provider_announced",
		slog.Int("reason", int(req.AnnouncementReason)), slog.Int("fabric_index", int(fabric)),
		slog.Uint64("provider", uint64(req.ProviderNodeId)), slog.Int("endpoint", int(req.Endpoint)), slog.Int("vendor_id", int(req.VendorId)))
	// OtaSoftwareUpdateRequestorServer.ts:417-425: Urgent or UpdateAvailable query soon, a simple announcement
	// only makes sure a query is scheduled.
	if req.AnnouncementReason != otadef.AnnouncementReasonSimpleAnnouncement {
		d := r.cfg.AnnouncedUpdateQueryDelay
		if d <= 0 {
			d = time.Duration(r.rnd(600)+1) * time.Second
		}
		r.scheduleUpdateQuery(&d, reasonAnnounced, &provider)
	} else {
		r.scheduleUpdateQuery(nil, reasonNewQuery, nil)
	}
	return nil
}

// addActiveOtaProvider mirrors #addActiveOtaProvider (OtaSoftwareUpdateRequestorServer.ts:432-451): the entry
// for (fabric, node) is added or replaced, with no query timestamp so it is
// tried first.
func (r *OTASoftwareUpdateRequestor) addActiveOtaProvider(ctx context.Context, p otadef.ProviderLocation, metadata []byte) {
	r.mu.Lock()
	entry := activeProvider{Location: p, MetadataForNode: metadata}
	i := r.activeIndexLocked(p)
	if i < 0 {
		r.evictForLocked(p)
		r.active = append(r.active, entry)
	} else {
		r.active[i] = entry
	}
	r.mu.Unlock()
	r.persist(ctx)
}

// evictForLocked makes room for a new active provider of p's fabric when
// the fabric holds its otaActiveProvidersPerFabric share: the entry queried
// longest ago leaves, or — none queried yet — the earliest added; the
// fabric's DefaultOTAProviders entry stays. Caller holds mu.
func (r *OTASoftwareUpdateRequestor) evictForLocked(p otadef.ProviderLocation) {
	held, victim := 0, -1
	for i, a := range r.active {
		if a.Location.FabricIndex != p.FabricIndex {
			continue
		}
		held++
		if slices.ContainsFunc(r.defaults, func(d otadef.ProviderLocation) bool {
			return d.FabricIndex == p.FabricIndex && d.ProviderNodeId == a.Location.ProviderNodeId
		}) {
			continue
		}
		switch {
		case victim < 0:
			victim = i
		case a.PreviousQueryTimestamp == nil:
		case r.active[victim].PreviousQueryTimestamp == nil || *a.PreviousQueryTimestamp < *r.active[victim].PreviousQueryTimestamp:
			victim = i
		}
	}
	if held >= otaActiveProvidersPerFabric && victim >= 0 {
		r.active = slices.Delete(r.active, victim, victim+1)
	}
}

func (r *OTASoftwareUpdateRequestor) activeIndexLocked(p otadef.ProviderLocation) int {
	for i, a := range r.active {
		if a.Location.FabricIndex == p.FabricIndex && a.Location.ProviderNodeId == p.ProviderNodeId {
			return i
		}
	}
	return -1
}

// removeOtaProvider mirrors #removeOtaProvider (OtaSoftwareUpdateRequestorServer.ts:454-469): out of the active
// and the default list.
func (r *OTASoftwareUpdateRequestor) removeOtaProvider(ctx context.Context, p otadef.ProviderLocation) {
	r.mu.Lock()
	st := r.changes.Locked(&r.mu)
	if i := r.activeIndexLocked(p); i >= 0 {
		r.active = append(r.active[:i], r.active[i+1:]...)
	}
	removedDefault := false
	var remaining []otadef.ProviderLocation
	for i, d := range r.defaults {
		if d.FabricIndex == p.FabricIndex && d.ProviderNodeId == p.ProviderNodeId {
			r.storeLocked(ctx, st, contract.OriginUnknown, otadef.AttrDefaultOtaProviders, func() {
				r.defaults = append(r.defaults[:i:i], r.defaults[i+1:]...)
			})
			removedDefault = true
			break
		}
	}
	if removedDefault {
		for _, d := range r.defaults {
			if d.FabricIndex == p.FabricIndex {
				remaining = append(remaining, d)
			}
		}
	}
	r.mu.Unlock()
	if removedDefault {
		if r.cfg.Store != nil {
			rows := make([]store.OTAProviderLocation, len(remaining))
			for i, d := range remaining {
				rows[i] = store.OTAProviderLocation{FabricIndex: d.FabricIndex, ProviderNodeID: d.ProviderNodeId, Endpoint: d.Endpoint}
			}
			if err := observe.Caught(func() error {
				return r.cfg.Store.ReplaceDefaultOTAProviders(context.WithoutCancel(ctx), p.FabricIndex, rows)
			}); err != nil {
				r.logger.WarnContext(ctx, "matter.ota.persist_defaults", slog.Any("err", err))
				observe.LogPanic(r.logger, "matter.ota.panic", "persist_defaults", err)
			}
		}
	}
	st.Unlock()
	r.persist(ctx)
}

// markActiveOtaProviderNoUpdate mirrors #markActiveOtaProviderNoUpdate
// (OtaSoftwareUpdateRequestorServer.ts:472-485): the provider was asked now.
func (r *OTASoftwareUpdateRequestor) markActiveOtaProviderNoUpdate(ctx context.Context, p otadef.ProviderLocation) {
	now := r.clock.Now().UnixMilli()
	r.mu.Lock()
	if r.queryFabricGone && p.FabricIndex == r.queryFabric {
		r.mu.Unlock()
		return // its fabric's drop took it out of the list
	}
	if i := r.activeIndexLocked(p); i >= 0 {
		r.active[i].PreviousQueryTimestamp = &now
	} else {
		r.active = append(r.active, activeProvider{Location: p, PreviousQueryTimestamp: &now})
	}
	r.mu.Unlock()
	r.persist(ctx)
}

// MatterDropFabric drops what a removed fabric left in the requestor: its
// DefaultOTAProviders entry, whose stored row goes with the fabric's own, its active
// providers, the provider to ask next and the announcements deferred behind a query.
// The stored state is written without them, so a later fabric on the index inherits
// none.
//
// A query under way against a provider of the fabric ends without bringing it back,
// and an update it was offered is not applied, up to the moment the host is handed it.
// An update the host has stays recorded by its version, without the provider: once
// the node runs it, VersionApplied says so, and nobody is notified.
//
// matter.js has no rule for it. connectedhomeip has: its cluster removes the
// fabric's default provider (src/app/clusters/ota-requestor/OTARequestorCluster.cpp:68-78
// at 043d5633), and its requestor, when the provider in hand is of the fabric, ends
// the download, cancels the driver's timers and clears provider, token and target
// version (src/app/clusters/ota-requestor/DefaultOTARequestor.cpp:408-423, :312-324
// at 043d5633). Two things differ here: the query ends in Idle with reason Failure
// where connectedhomeip gives Success, as every query that failed does
// (BD-Spec-OTARequestor-QueryFailureReason); and the version of an update the host
// has is kept, for it names no fabric and says what the node runs
// (BD-Matter-OTARequestor-FabricRemoval).
//
// It implements [contract.FabricScopedState], the one way a removed fabric
// leaves the server. The error is a refused save of the state without the
// fabric's active providers, which stays owed:
// [OTASoftwareUpdateRequestor.MatterHeldFabrics] lists the fabric until a
// save lands, and the next drop of it saves again even though memory no
// longer changes.
func (r *OTASoftwareUpdateRequestor) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	st := r.changes.Lock(&r.mu)
	r.storeLocked(ctx, st, contract.OriginUnknown, otadef.AttrDefaultOtaProviders, func() {
		r.defaults = slices.DeleteFunc(slices.Clone(r.defaults), func(d otadef.ProviderLocation) bool { return d.FabricIndex == fabricIndex })
	})
	n := len(r.active)
	r.active = slices.DeleteFunc(r.active, func(a activeProvider) bool { return a.Location.FabricIndex == fabricIndex })
	stateChanged := len(r.active) != n
	if r.selected != nil && r.selected.FabricIndex == fabricIndex {
		r.selected = nil
	}
	if r.queryRunning && r.queryFabric == fabricIndex {
		r.queryFabricGone = true
	}
	if d := r.inProgress; d != nil && d.Location != nil && d.Location.FabricIndex == fabricIndex {
		r.inProgress = &updateInProgress{NewSoftwareVersion: d.NewSoftwareVersion}
		if r.reporting == d {
			r.reporting = r.inProgress
		}
		stateChanged = true
	}
	r.announcedDuringQuery = slices.DeleteFunc(r.announcedDuringQuery, func(a otaAnnouncement) bool { return a.fabric == fabricIndex })
	owed := r.dropOwed[fabricIndex] || r.saveOwed
	st.Unlock()
	if !stateChanged && !owed {
		return nil
	}
	// A refused save keeps the drop owed: the fabric stays listed as held,
	// so the node's reconcile drops it again and this save is retried.
	if err := r.persistOwing(ctx, fabricIndex, true); err != nil {
		return fmt.Errorf("core: OTA requestor: store the state without fabric %d: %w", fabricIndex, err)
	}
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabric of
// everything [OTASoftwareUpdateRequestor.MatterDropFabric] would take, and every
// fabric whose drop is owed to the store. The node finds a fabric that was removed
// before a crash by this list alone.
func (r *OTASoftwareUpdateRequestor) MatterHeldFabrics() []datatype.FabricIndex {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := fabricsOf(r.defaults, func(d otadef.ProviderLocation) datatype.FabricIndex { return d.FabricIndex })
	out = append(out, fabricsOf(r.active, func(a activeProvider) datatype.FabricIndex { return a.Location.FabricIndex })...)
	for f := range r.dropOwed {
		out = append(out, f)
	}
	if r.selected != nil {
		out = append(out, r.selected.FabricIndex)
	}
	if d := r.inProgress; d != nil && d.Location != nil {
		out = append(out, d.Location.FabricIndex)
	}
	for _, a := range r.announcedDuringQuery {
		out = append(out, a.fabric)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// SetUpdatePossible changes UpdatePossible, which starts or stops the
// queries (#enableOrDisableUpdates, OtaSoftwareUpdateRequestorServer.ts:325-345). ctx is the host's, entered
// as every host call that changes module state is
// (internal/hostcall.Enter): not abortable, no module request value; the
// listeners and the event emitter see it.
func (r *OTASoftwareUpdateRequestor) SetUpdatePossible(ctx context.Context, v bool) {
	ctx = hostcall.Enter(ctx)
	st := r.changes.Lock(&r.mu)
	if r.updatePossible == v {
		st.Unlock()
		return
	}
	r.storeLocked(ctx, st, contract.OriginUnknown, otadef.AttrUpdatePossible, func() { r.updatePossible = v })
	st.Unlock()
	r.enableOrDisableUpdates(ctx, v)
}

func (r *OTASoftwareUpdateRequestor) enableOrDisableUpdates(ctx context.Context, v bool) {
	if v {
		r.mu.Lock()
		running := r.timer != nil && r.timer.running
		idle := r.state == otadef.UpdateStateIdle
		r.mu.Unlock()
		if !running || idle {
			d := time.Duration(r.rnd(599)+60) * time.Second // OtaSoftwareUpdateRequestorServer.ts:331, random delay 1..11 min
			r.logger.Info("matter.ota.updates_enabled", slog.Duration("next_query", d))
			r.scheduleUpdateQuery(&d, reasonNewQuery, nil)
		}
		return
	}
	r.logger.Info("matter.ota.updates_disabled")
	r.mu.Lock()
	r.stopTimerLocked()
	r.timer = nil
	delayed := r.state == otadef.UpdateStateDelayedOnQuery
	r.mu.Unlock()
	// OtaSoftwareUpdateRequestorServer.ts:340-343: the retry a Busy provider asked for is dropped with the
	// schedule.
	if delayed {
		r.resetStateToIdle(ctx, otadef.ChangeReasonSuccess)
	}
}

// Start brings the requestor online: it loads what was persisted and runs
// matter.js's #online (OtaSoftwareUpdateRequestorServer.ts:229-254) — the default providers join the active
// ones when there are none, a query is scheduled 2-12 minutes out (or at
// the regular interval right after an update), and an update that was in
// progress is reported as applied or failed.
//
// A Start whose load fails returns its error and leaves the requestor not
// started, so the host or the node may call Start again.
//
// Start is not for concurrent use: a second call while the first loads
// answers "already started" even when the first's load then fails and
// leaves the requestor not started. The node calls it from its own
// Start.
func (r *OTASoftwareUpdateRequestor) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return errors.New("core: OTA requestor already started")
	}
	r.started = true
	// From Start on the background work — the scheduled queries, the
	// report of the previous update — runs under Start's values without its
	// cancellation, so a host's store and provider ports see them; Stop
	// still ends it (#814). Work begun before Start keeps the constructor's
	// context, which Stop ends as well.
	prevCancel := r.cancelRun
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	r.runCtx, r.cancelRun = runCtx, func() { prevCancel(); cancelRun() }
	if r.stopped {
		cancelRun()
	}
	r.mu.Unlock()
	if err := observe.Caught(func() error { return r.load(ctx) }); err != nil {
		r.mu.Lock()
		r.started = false
		r.mu.Unlock()
		observe.Raise(err)
		return err
	}
	r.online(ctx)
	return nil
}

// Restarted runs #online again without a process restart: what a host
// calls when it now runs the version it just applied in place — the
// reference daemon's harness mode does — so the requestor reports the
// update as it would after a reboot.
func (r *OTASoftwareUpdateRequestor) Restarted(ctx context.Context) { r.online(ctx) }

func (r *OTASoftwareUpdateRequestor) online(ctx context.Context) {
	r.mu.Lock()
	addDefaults := len(r.active) == 0 && len(r.defaults) > 0
	defaults := append([]otadef.ProviderLocation(nil), r.defaults...)
	r.mu.Unlock()
	if addDefaults {
		// OtaSoftwareUpdateRequestorServer.ts:232-237: retry removed default providers at least once after a
		// restart.
		for _, p := range defaults {
			r.addActiveOtaProvider(ctx, p, nil)
		}
	}
	r.mu.Lock()
	hasActive := len(r.active) > 0
	details := r.inProgress
	report := details != nil && r.reporting == nil
	if report {
		r.reporting = details
	}
	r.mu.Unlock()
	if hasActive {
		// OtaSoftwareUpdateRequestorServer.ts:241-247: 2-12 minutes, never sooner than the 120 s the
		// specification allows between queries; right after an update the
		// regular interval.
		if details == nil {
			d := time.Duration(r.rnd(599)+120) * time.Second
			r.scheduleUpdateQuery(&d, reasonNewQuery, nil)
		} else {
			r.scheduleUpdateQuery(nil, reasonNewQuery, nil)
		}
	}
	if report {
		r.goRun(func(ctx context.Context) {
			r.handlePreviousUpdateOnStart(ctx, *details)
			r.mu.Lock()
			if r.inProgress == r.reporting {
				r.inProgress = nil
			}
			r.reporting = nil
			r.mu.Unlock()
			r.persist(ctx)
		})
	}
}

// Commissioned schedules the query 30 s after a successful commissioning
// (#scheduleInitialQuery, OtaSoftwareUpdateRequestorServer.ts:260-262).
func (r *OTASoftwareUpdateRequestor) Commissioned() {
	d := otaCommissionedQueryDelay
	r.scheduleUpdateQuery(&d, reasonCommissioned, nil)
}

// Stop takes the requestor offline: the query timer stops (#goingOffline,
// OtaSoftwareUpdateRequestorServer.ts:256-258) and a running query's delays are cancelled (asyncDispose,
// OtaSoftwareUpdateRequestorServer.ts:1350-1353). It waits for that work
// until ctx ends, which is the error: an [OTAApplier] that does not end with
// its context then still runs. Idempotent: a later Stop waits again.
func (r *OTASoftwareUpdateRequestor) Stop(ctx context.Context) error {
	r.mu.Lock()
	r.stopped = true
	r.stopTimerLocked()
	cancelRun := r.cancelRun
	r.mu.Unlock()
	cancelRun()
	if err := r.work.Wait(ctx); err != nil {
		return fmt.Errorf("core: OTA requestor: stop: an update still runs: %w", err)
	}
	return nil
}

// goRun runs fn in the background under runCtx — the requestor's own
// context, never a caller's.
//
//nolint:contextcheck // runCtx is the background work's context by design (#814)
func (r *OTASoftwareUpdateRequestor) goRun(fn func(ctx context.Context)) {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	defer r.mu.Unlock()
	ctx := r.runCtx
	// Under mu, so a Stop that has set stopped waits for it.
	_ = r.work.Go(func() { // never closed: Go refuses nothing
		observe.Contain(r.logger, "matter.ota.panic", "run", func() { fn(ctx) })
	})
}

// OTAUpdateApplied reports whether the requestor state in st records an
// update in progress to running, the version that now runs: the update the
// requestor's [OTASoftwareUpdateRequestor.Start] reports as applied
// (VersionApplied). Mirrors the condition of matter.js
// OtaSoftwareUpdateRequestorServer.ts #handlePreviousUpdateOnStart
// (:264-292 at 2fc8945be, newSoftwareVersion equal to the running
// softwareVersion). A node reads it before the requestor starts, to state
// GeneralDiagnostics BootReason SoftwareUpdateCompleted for the start the
// update brought about. No record is false.
func OTAUpdateApplied(ctx context.Context, st OTARequestorStore, running uint32) (bool, error) {
	raw, ok, err := st.LoadOTARequestorState(ctx)
	if err != nil {
		return false, fmt.Errorf("core: OTA requestor: %w", err)
	}
	if !ok {
		return false, nil
	}
	var ps persistedState
	if err := json.Unmarshal(raw, &ps); err != nil {
		return false, fmt.Errorf("core: OTA requestor state: %w", err)
	}
	d := ps.UpdateInProgressDetails
	return d != nil && d.NewSoftwareVersion == running, nil
}

// persistedState is the requestor state kept beside the attributes.
type persistedState struct {
	ActiveOtaProviders      []persistedActive    `json:"activeOtaProviders"`
	UpdateInProgressDetails *persistedInProgress `json:"updateInProgressDetails"`
}

type persistedLocation struct {
	FabricIndex    datatype.FabricIndex    `json:"fabricIndex"`
	ProviderNodeID datatype.NodeID         `json:"providerNodeId"`
	Endpoint       datatype.EndpointNumber `json:"endpoint"`
}

type persistedActive struct {
	Location               persistedLocation `json:"location"`
	PreviousQueryTimestamp *int64            `json:"previousQueryTimestamp"`
	MetadataForNode        []byte            `json:"metadataForNode,omitempty"`
}

type persistedInProgress struct {
	NewSoftwareVersion uint32             `json:"newSoftwareVersion"`
	Location           *persistedLocation `json:"location,omitempty"`
	UpdateToken        []byte             `json:"updateToken,omitempty"`
}

func toPersisted(l otadef.ProviderLocation) persistedLocation {
	return persistedLocation{FabricIndex: l.FabricIndex, ProviderNodeID: l.ProviderNodeId, Endpoint: l.Endpoint}
}

func fromPersisted(l persistedLocation) otadef.ProviderLocation {
	return otadef.ProviderLocation{FabricIndex: l.FabricIndex, ProviderNodeId: l.ProviderNodeID, Endpoint: l.Endpoint}
}

func (r *OTASoftwareUpdateRequestor) load(ctx context.Context) error {
	if r.cfg.Store == nil {
		return nil
	}
	rows, err := r.cfg.Store.ListDefaultOTAProviders(ctx)
	if err != nil {
		return fmt.Errorf("core: OTA requestor: %w", err)
	}
	defaults := make([]otadef.ProviderLocation, len(rows))
	for i, row := range rows {
		defaults[i] = otadef.ProviderLocation{FabricIndex: row.FabricIndex, ProviderNodeId: row.ProviderNodeID, Endpoint: row.Endpoint}
	}
	raw, ok, err := r.cfg.Store.LoadOTARequestorState(ctx)
	if err != nil {
		return fmt.Errorf("core: OTA requestor: %w", err)
	}
	var st persistedState
	if ok {
		if err := json.Unmarshal(raw, &st); err != nil {
			r.logger.WarnContext(ctx, "matter.ota.state_unreadable", slog.Any("err", err))
			st = persistedState{}
		}
	}
	r.mu.Lock()
	r.defaults = defaults
	r.active = nil
	for _, a := range st.ActiveOtaProviders {
		r.active = append(r.active, activeProvider{Location: fromPersisted(a.Location), PreviousQueryTimestamp: a.PreviousQueryTimestamp, MetadataForNode: a.MetadataForNode})
	}
	r.inProgress = nil
	if d := st.UpdateInProgressDetails; d != nil {
		p := &updateInProgress{NewSoftwareVersion: d.NewSoftwareVersion, UpdateToken: d.UpdateToken}
		if d.Location != nil {
			l := fromPersisted(*d.Location)
			p.Location = &l
		}
		r.inProgress = p
	}
	r.mu.Unlock()
	return nil
}

// persist stores the active providers and the update in progress. The
// snapshot and its save are one step under persistSem: two persists store
// in the order of their snapshots, so an older one held up in the store
// never lands after a newer one.
func (r *OTASoftwareUpdateRequestor) persist(ctx context.Context) {
	_ = r.persistOwing(ctx, 0, false)
}

// persistOwing is persist, returning the store's answer. A save that
// lands stores memory, which holds no dropped fabric's active provider, so
// it settles every owed drop; a refused one marks the save owed
// (saveOwed) and dropped as owed when drop is set (dropOwed). Both under persistSem, so a save that landed
// before the refused one never clears the mark it sets.
func (r *OTASoftwareUpdateRequestor) persistOwing(ctx context.Context, dropped datatype.FabricIndex, drop bool) error {
	if r.cfg.Store == nil {
		return nil
	}
	r.persistSem <- struct{}{}
	defer func() { <-r.persistSem }()
	r.mu.Lock()
	st := persistedState{}
	for _, a := range r.active {
		st.ActiveOtaProviders = append(st.ActiveOtaProviders, persistedActive{Location: toPersisted(a.Location), PreviousQueryTimestamp: a.PreviousQueryTimestamp, MetadataForNode: a.MetadataForNode})
	}
	if d := r.inProgress; d != nil {
		p := &persistedInProgress{NewSoftwareVersion: d.NewSoftwareVersion, UpdateToken: d.UpdateToken}
		if d.Location != nil {
			l := toPersisted(*d.Location)
			p.Location = &l
		}
		st.UpdateInProgressDetails = p
	}
	r.mu.Unlock()
	b, err := json.Marshal(st)
	if err == nil {
		err = observe.Caught(func() error { return r.cfg.Store.SaveOTARequestorState(context.WithoutCancel(ctx), b) })
	}
	r.mu.Lock()
	switch {
	case err == nil:
		r.dropOwed = nil
		r.saveOwed = false
	case drop:
		r.saveOwed = true
		if r.dropOwed == nil {
			r.dropOwed = map[datatype.FabricIndex]bool{}
		}
		r.dropOwed[dropped] = true
	default:
		r.saveOwed = true
	}
	r.mu.Unlock()
	if err != nil {
		r.logger.WarnContext(ctx, "matter.ota.persist_state", slog.Any("err", err))
		if !drop { // a drop's caller reports it, the stack with it
			observe.LogPanic(r.logger, "matter.ota.panic", "persist_state", err)
		}
	}
	return err
}
