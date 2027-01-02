// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package controller is the controller role's composition root: one call,
// [New], builds what a controller program otherwise wires from nine
// packages — the database schemas, the certificate authority, our fabric,
// the UDP socket and its exchanges, the DNS-SD browser, the peers, the
// client subscriptions, the commissioner and the registry of client
// nodes — in the order the reference controller builds them, and
// [Controller.Close] tears them down in reverse. [Controller.Pair]
// commissions a node by its QR or manual pairing code ([ByCode]), or by a
// discovery identifier and its passcode ([ByPasscode]); the nodes are
// controller/client's ([client.Node]: Read, Subscribe, Write, Invoke, the
// typed reads of the generated <cluster>def.StateFrom).
//
// It mirrors matter.js's CommissioningController
// (packages/matter.js/src/CommissioningController.ts at 2fc8945be): one
// object owns one fabric and the nodes paired into it (:315), start brings
// the stack up and connects the commissioned nodes (:859-878),
// commissionNode discovers a node by its setup identifier and commissions
// it with its passcode (:465-503), close tears it down (:815). matter.js
// marks that class as the legacy surface of its controller, whose new
// form is a ServerNode with the controller behaviour; the Go root keeps
// the role's parts reachable ([Controller.Registry],
// [Controller.Commissioner], [Controller.Fabric]) as the seams
// docs/guides/advanced-seams.md lists, ADR 0026 principle 2 (one
// composition root per role).
package controller

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/internal/updates"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/commissionbound"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/metriclabel"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/sealseam"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/udpserve"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// Errors of [New], [Controller.Pair] and every method after [Controller.Close].
var (
	// ErrConfiguration: a required [Config] field is missing.
	ErrConfiguration = errors.New("controller: configuration")
	// ErrNoDevice: no commissionable device answered for the pairing's
	// target before its deadline. A device that answered and could not be
	// commissioned, or was found as the search ended, is another error.
	ErrNoDevice = errors.New("controller: no commissionable device answered")
	// ErrClosed is the error of a method called on a controller after or
	// during [Controller.Close]. It is not an [ErrConfiguration]: a closed
	// controller is the host's state, not a configuration it got wrong.
	ErrClosed = errors.New("controller: the controller is closed")
)

// DefaultVendorID is the vendor ID of our fabric when [Config] sets none:
// 0xFFF1, one of the test vendor IDs (0xFFF1–0xFFF4).
const DefaultVendorID datatype.VendorID = 0xFFF1

// DefaultPairTimeout bounds the search of [Controller.Pair] for the
// device: a target no device answers for within it is [ErrNoDevice]. It does not bound the commissioning of a
// device that was found — that has the commissioner's own budgets
// (commissioner.DefaultPASETimeout, commissioner.DefaultCASEConnectionTimeout
// and the fail-safe), as matter.js's has: its commissionNode sets no
// overall deadline (CommissioningController.ts:465-511 at 2fc8945be), only
// the discovery's timeout, three minutes unless the caller sets one — the
// specification's minimum commissioning window, as a device that comes
// from a factory reset or moves from BLE onto Wi-Fi or Thread may take
// two minutes or more before it advertises
// (packages/node/src/behavior/system/controller/discovery/
// CommissioningDiscovery.ts:41-45 at 2fc8945be). [PairOptions].SearchTimeout
// sets another bound for one pairing.
const DefaultPairTimeout = 3 * time.Minute

// Config configures a [Controller].
type Config struct {
	// Version is the Matter version the controller speaks (required), one of
	// [surface.Versions]: its revisions are the ones the handshakes, every message
	// and the controller's own endpoints state. There is no default; ""
	// and a version the module does not serve are an [ErrConfiguration]
	// ([surface.ErrNoVersion], [surface.ErrUnsupportedVersion]). It is fixed
	// from New to Close. The nodes it controls may be at any version: each
	// states its own in its session parameters.
	Version Version
	// DB is the database the controller keeps its fabric, its CA and the
	// paired nodes in (required). The host opens it with the SQLite
	// driver of its choice; New applies the schemas (store.Apply,
	// sqlstore.Apply). The controller does not close it.
	DB *sql.DB
	// DBMustExist makes New refuse a DB that holds no store of an earlier
	// start, with store.ErrNoStore and before it writes anything into it.
	// Without it New creates a new certificate authority and fabric there,
	// which no device paired before belongs to, and logs a warning
	// (matter.controller.fabric.new), which a first start has too. A host
	// that knows it ran before sets it, so that a file that was lost, a
	// volume that is not mounted or a wrong path does not pass for a first
	// start ([OpenDB] creates a missing file). A database [Controller.Erase]
	// erased holds one. A host whose own tool creates the tables asks
	// store.Inspect itself, before that tool runs.
	DBMustExist bool
	// Attestation is the trust store of the Product Attestation
	// Authorities a node's attestation is checked against (required) —
	// [Trust] of the mode the host names, attestation.TestStore() for
	// development devices alone, a DCL-backed store (controller/dcl) in
	// production, attestation.Unchecked() to check no chain. There is no
	// default, and nil is an [ErrConfiguration]: a controller that trusts
	// the test PAAs by accident commissions counterfeit devices, and one
	// that checks nothing by accident commissions any device.
	Attestation PAAStore
	// Scanners are told to forget a device once it is commissioned — a
	// BLE scanner (controller/ble.Scanner) still holding its commissioning
	// advertisement, say: matter.js's ScannerSet, which the commissioner
	// walks after the commissioning steps succeeded
	// (packages/protocol/src/peer/ControllerCommissioner.ts:344-364,
	// :783-785 at 2fc8945be). nil is none.
	Scanners []CommissionedScanner
	// Listen is the UDP address to listen on; "" is "[::]:0".
	Listen string
	// Interfaces, when non-empty, holds the controller to the host's network
	// interfaces of these names ("eth0", "en0"), as node.MDNSResponder.Interfaces
	// takes them; empty is every interface. It holds for the
	// DNS-SD queries, which go out on each of them while an answer of any
	// other is dropped, for the group messages, for what the controller
	// announces (Advertise, the record of its own endpoints), and for the IPv6
	// link-local addresses it dials: a device's link-local address on another
	// interface is not tried, wherever it is from. Every other address is
	// reached as the host's routing table says, and what a device sends is
	// taken on every interface Listen covers.
	//
	// New fails with [ErrConfiguration], before it opens a socket, when a name
	// is empty or repeated or the host has no interface of it: a controller
	// told a wrong name would find no device and not say why. The advertiser
	// of a node accepts such a name and announces nothing until it appears. An
	// interface that is down or without an address is accepted and used from
	// when it is up. A container bridge that is named is used.
	//
	// A Names, OpenListener, Advertiser or GroupTransport of the host's own is not
	// held to them: it opens them on the interfaces it wants
	// (discovery.OpenOn, udp.Config.Interfaces).
	Interfaces []string
	// VendorID is our fabric's vendor ID on its first run; 0 is
	// [DefaultVendorID]. A loaded fabric keeps its own.
	VendorID datatype.VendorID
	// Label is our fabric's label. It is applied on every start, not only
	// the first: a loaded fabric whose label differs takes it and is
	// saved, as matter.js's FabricAuthority.defaultFabric does
	// (packages/protocol/src/fabric/FabricAuthority.ts:96-98 at 2fc8945be).
	// "" leaves a loaded fabric's label as stored.
	Label string
	// FabricID is our fabric's id on its first run; 0 draws one at
	// random. A loaded fabric keeps its own, and a non-zero FabricID that
	// differs from it fails New (commissioner.ErrFabricMismatch).
	FabricID datatype.FabricID
	// RootNodeID is our node id on our fabric on its first run, the
	// CaseAdminSubject of the nodes we commission; 0 draws one at random.
	// A loaded fabric keeps its own, and a non-zero RootNodeID that
	// differs from it fails New (commissioner.ErrFabricMismatch).
	RootNodeID datatype.NodeID
	// CATs are the CASE Authenticated Tags of our own NOC, issued anew on
	// every start (commissioner.FabricConfig.CATs); nil is none.
	CATs []uint32
	// IntermediateCA has our certificate authority issue NOCs under an
	// ICAC (a 3-tier PKI, ca.Config.IntermediateCA) on its first run; a
	// stored authority must have been made the same way.
	IntermediateCA bool
	// Logger receives the stack's logs; nil is slog.Default().
	Logger *slog.Logger
	// Node configures every client node of the registry (client.Config;
	// its Logger defaults to Logger, its Clock to Clock).
	Node client.Config
	// ManualStart leaves the commissioned nodes stopped when New returns;
	// false starts each, as matter.js's start connects them unless
	// autoConnect is false (CommissioningController.ts:878-880 at 2fc8945be). A
	// program that only pairs, or reads once, sets it; so does one that
	// observes its nodes from their start: it registers its observers on
	// [Controller.Registry] (client.Registry.OnNode…) and then starts the
	// nodes with the registry's Start.
	ManualStart bool
	// KeepOnboardingCodes keeps the QR or manual pairing code of every
	// device [Controller.Pair] commissions by it ([ByCode]) with the node
	// (client.Node.OnboardingCode), so that [Controller.Inventory] can
	// show it again when the paper is lost. It is kept when the
	// commissioning succeeded — also when the node's start then failed —
	// and the device advertised Basic commissioning mode: not for an
	// Enhanced Commissioning Window, whose code ends with it, not for a
	// pairing by PairOptions.Address, which sees no advertisement. Off by
	// default: the code is a
	// secret — with it and a factory reset anyone can commission the
	// device — and the database then holds one per node.
	KeepOnboardingCodes bool
	// Sealer seals the secrets of the controller's database at rest
	// (opt-in, off by default), the same sealer node.StorePath.Sealer and node.StoreDB.Sealer take;
	// [NewAESGCMSealer] builds the module's own.
	// New opens the store with store.NewSealed and the node registry with
	// sqlstore.NewSealed: what is sealed is the CA (controller.ca, with
	// its root and ICAC key), the controller's fabric (controller.ca.fabric,
	// with its IPK and operational key), the CASE resumption records, the
	// group key sets, and in the registry the kept onboarding codes and the
	// ICD Check-In keys. The rest — certificates, fabric and node ids, the
	// nodes' attribute values — stays readable. A database written without
	// a sealer is sealed on the way in and its file scrubbed, as a node's
	// store is (store.NewSealed): each store records the scrub it owes with
	// its sealing; a scrub that did not finish (a reader holding the -wal,
	// a full disk, or a process that ended first) does not fail New — both
	// stores open sealed, the scrub stays owed (store.Store.ScrubOwed,
	// sqlstore.Store.ScrubOwed; New logs it once) and the next New runs it.
	// To rotate the key, [Reseal] moves both stores in one transaction
	// while no controller is open on the database. The key must live
	// outside the database (docs/security.md, "Sealing at rest"). Every
	// later New needs the same sealer: under another key New fails with an
	// error that wraps [ErrUnseal] (the stores open one sealed value
	// first); without one, New fails reading the sealed CA with
	// [ErrNoSealer]. The node registry carries its own seal canary
	// (sqlstore.NewSealed).
	Sealer Sealer
	// Names opens the DNS-SD browser; nil is discovery.OpenOn Interfaces. A test
	// passes one over its own socket.
	Names func(*slog.Logger) (*DiscoveryNames, error)
	// Clock is the time source of the whole stack — the exchanges' and
	// MRP's timers, the certificate authority's issuing instant, the
	// peers' back-off, the subscriptions' liveness, the registry's
	// expiry; nil is the system clock. A test passes its fake clock
	// (fabrictest.Site.ControllerConfig).
	Clock Clock
	// OpenListener, when set, opens the UDP socket the controller serves on
	// in place of binding Listen. New calls it, and the controller again,
	// after a growing pause, whenever the socket failed for good: it has closed
	// the former one then and takes only one on the same port. Close closes
	// what it returned last, as a New that fails does. A test passes one on
	// its own network (fabrictest.Site.ControllerConfig); a program leaves it
	// nil.
	OpenListener func() (*UDPListener, error)
	// CAKey, when set, is the root key of our certificate authority, held
	// outside the database: a P-256 crypto.Signer over a key file
	// (controller/ca/keyfile), an HSM or a KMS (ca.Config.RootSigner). A
	// new CA issues its root certificate for it; a stored CA must have
	// been made under it, and a stored root private key is then dropped
	// from the database: New rewrites the record without it and scrubs the
	// file of its former bytes (store.Scrub), with or without a Sealer. A
	// scrub that does not finish (a reader holding the -wal, a full disk)
	// does not fail New: it stays owed (store.Store.ScrubOwed), is logged,
	// and the next New runs it. A copy of the database made before still
	// holds the key. nil keeps the root key in the database.
	// matter.js has no such seam: its CertificateAuthority keeps the key
	// pair in its storage (packages/protocol/src/certificate/
	// CertificateAuthority.ts:53, :169 at 2fc8945be).
	CAKey crypto.Signer
	// Advertise, when set, publishes our commissioner record
	// (`_matterd._udp`) on the controller's UDP port until Close
	// ([Advertise]); nil publishes none, as matter.js advertises a
	// commissioner only when asked.
	Advertise *Advertise
	// Networks overrides the network profiles' templates field-wise — the
	// throttles and MRP margins the peers' connections and exchanges use
	// (client/peer NetworkProfiles; matter.js NetworkServer.State.profiles,
	// packages/node/src/behavior/system/network/NetworkServer.ts:168-189,
	// :260 at 2fc8945be). nil keeps the defaults.
	Networks *NetworkProfiles
	// OwnNetworkProfile is the profile of our own network, whose margin
	// pads every exchange's sends: matter.js ownNetworkProfileId
	// (NetworkServer.ts:250-254, "fast" by default, "thread" on a Thread
	// node; applied at ServerNetworkRuntime.ts:409-410). "" is "fast"; a
	// name no profile has is [ErrConfiguration].
	OwnNetworkProfile string
	// TCP selects the controller's TCP roles ([TCPConfig]); the zero value
	// is TCP off, as matter.js's (NetworkServer.ts:218-223).
	TCP TCPConfig
	// Sessions sets the session intervals the controller reports in its
	// handshakes (PBKDFParamRequest / Sigma1 SessionParameters) —
	// matter.js's sessions.intervals fed into the SessionManager
	// (ServerNetworkRuntime.ts:363-367 at 2fc8945be), the controller-side
	// counterpart of node.Config.Sessions. nil is the Matter defaults
	// (500 ms / 300 ms / 4000 ms); an interval outside whole milliseconds
	// from 0 to the field's bound is [ErrConfiguration].
	Sessions *SessionIntervals
	// TransportPreference is the transport each peer prefers for its
	// connections: route.TransportTCP is a soft hint — a connection
	// falls back to UDP when the peer does not serve TCP — and needs
	// TCP.Outgoing; anything else is UDP (NetworkServer.ts:231-234,
	// NetworkClient.ts:73-79 at 2fc8945be).
	TransportPreference Transport
	// PeerTiming sets the connection timing of the controller's peer set,
	// every parameter [client.Timing] names: the connection timeout, the
	// address stagger, the delays after an error, the kick and probe
	// cooldowns, the address-change delays and ProvenAddressRetention. It
	// overrides client/peer's DefaultTiming field-wise, a cooldown group
	// member by member: a zero field keeps the default; nil is the
	// defaults. A negative ProvenAddressRetention retains nothing.
	PeerTiming *client.Timing
	// OTA, when set, turns on the OTA push: the update manager and the
	// OTA provider on the controller's endpoint tree ([OTAConfig],
	// [OTAProviderEndpoint]); nil runs neither.
	OTA *OTAConfig
	// Time, when set, gives the nodes the host's time: at commissioning, on
	// request ([Controller.Time]) and, with its Service, for as long as they
	// are connected ([TimeConfig]); nil gives them none.
	Time *TimeConfig
	// GroupTransport is the transport group messages leave on; nil is the
	// controller's own UDP socket, as matter.js's node sends from its own
	// interface. A test hands a redirecting transport here.
	GroupTransport GroupTransport
	// BorderRouters configures the passive Thread border-router registry
	// the controller keeps on its DNS-SD cache ([Controller.BorderRouters],
	// thread/brdiscovery); the zero value keeps one, as matterjs-server's
	// controller always does.
	BorderRouters BorderRouterConfig
	// ThreadDiagnostics turns on the diagnostics of the Thread networks
	// around ([Controller.ThreadDiagnostics], thread/netdiag); the zero value
	// has none.
	ThreadDiagnostics ThreadDiagnosticsConfig
	// Camera, when set, turns on the controller side of Matter cameras
	// ([CameraConfig]): the controller serves a Camera Controller endpoint
	// with a WebRtcTransportRequestor under its own identity; nil serves
	// none.
	Camera *CameraConfig
	// Advertiser publishes what the controller announces over DNS-SD: its
	// operational record (`_matter._tcp`) from New until Close, by which a
	// node of the fabric finds the controller without a session — a
	// long-idle-time device that restarted sends its Check-In there, a
	// device re-establishes a subscription it kept — and the Advertise
	// record. The operational record names the compressed fabric id, the
	// controller's node id and its UDP port; a host firewall has to let that
	// port in, for which Listen can fix it.
	//
	// An advertiser that refuses a record keeps no controller from starting:
	// the reason is logged at Warn once (matter.mdns.publish), stands in
	// [Controller.DiagnoseMDNS] and the startup report, and the record is
	// offered again after growing pauses, 15 seconds to 10 minutes, until the
	// advertiser takes it.
	//
	// nil is a responder of the controller's own (mdns.NewResponder), which
	// Close closes. It answers beside that of a node in the same process or on
	// the same host. Do not give one advertiser to a controller and a node: a
	// node that stops withdraws every record of the advertiser it was given,
	// the controller's too, and closes it. The controller is not told, and from
	// then on no device finds it.
	//
	// mdns.NewNoop() announces nothing, for a test, or for a host that must
	// not be found: its sleeping devices are then heard of again only when
	// the controller asks them.
	Advertiser Advertiser
	// DCL configures the controller's ledger services ([DCLConfig]); the
	// zero value is the production ledger, online.
	DCL DCLConfig
	// Diagnostics sizes the controller's diagnostic trace
	// ([Controller.DiagnosticEvents]); the zero value keeps
	// diag.DefaultDiagnosticsCapacity events.
	Diagnostics Diagnostics
	// MaxReportBytesPerSession bounds the report chunks the interactions of
	// one session hold while the rest of their chunks arrive, each charged
	// its message payload, its entries and its decoded elements (the
	// memory they hold, interaction.DefaultMaxReportBytesPerSession) —
	// reads, subscription reports and invoke responses of the paired nodes
	// together: the chunk that would pass it is answered ResourceExhausted
	// and the call returns interaction.ErrReportTooLarge. 0 is
	// interaction.DefaultMaxReportBytesPerSession (16 MiB, about 67 000
	// scalar attributes of a wildcard read); a negative
	// bound is [ErrConfiguration]. It holds for every interaction with a
	// paired node, the reads a pairing makes once the node is commissioned
	// included; the commissioning steps themselves, over PASE and the CASE
	// session they open, keep the default.
	MaxReportBytesPerSession int
	// MaxImageBytesPerNode bounds what one paired node's reports leave in
	// the controller's image of it and in DB: the image is charged the
	// bytes of its attribute values in their stored form and, for each
	// endpoint, cluster, attribute and TLV element, what that entry holds
	// in memory, so the bound holds the image's heap within a factor of
	// two and DB's rows of the node too: one row per attribute, charged at
	// least 248 bytes, and one per cluster, charged 2048. A report that
	// would raise the image above it is not applied (the image stays as it
	// was), and an image stored above it is cut back to what the node's
	// own structure names when it loads. Below it, the image keeps only
	// what the node's structure names or the interaction asked for. 0 is
	// client.DefaultMaxImageBytesPerNode (32 MiB); a negative bound is
	// [ErrConfiguration].
	MaxImageBytesPerNode int
	// Metrics receives the controller's named counters and gauges
	// (controller/metrics.go: sessions.open, mrp.retransmits,
	// pair.failures, case.unresponsive, reachability.probes,
	// icd.checkins_missed); nil records nothing. node/metrics/expvar
	// implements it.
	Metrics contract.Metrics
	// Tracer receives the controller's spans: matter.controller.pair around
	// each Pair, matter.commissioning and its steps
	// under it, and the client stack's — the handshakes, the Interaction
	// Model requests sent and served, every reliable send — over the
	// controller's socket and a BLE commissioning channel alike. nil traces
	// nothing.
	Tracer contract.Tracer
	// HandlerContext, when set, derives the context the controller's
	// handlers run under from the base the controller would use without it
	// (context.Background()) — net/http's Server.BaseContext for Matter,
	// the controller's twin of [thingfabric.dev/go-fabric/node.Config].HandlerContext.
	// Every request a node sends to what the controller serves under its
	// own identity (the camera requestor, the OTA provider) and every
	// report a node pushes on a subscription is handled under a context
	// that carries the values the hook added. It is called once, by
	// [New], before the controller opens its socket. Only its values
	// count: the controller derives its own cancellation from
	// context.WithoutCancel of the result and ends it at [Controller.Close],
	// so a hook cannot end serving. nil keeps context.Background(); a hook
	// that returns nil fails New with [ErrConfiguration].
	HandlerContext func(context.Context) context.Context

	// editRegistry, set only through the test seam
	// internal/controllerseam.EditRegistry, edits the node registry's
	// configuration before New builds it (openRegistry). A program has no
	// way to set it.
	editRegistry func(*client.RegistryConfig)
}

// Controller is a running controller: one fabric, the nodes paired into
// it, and the stack under them. Its methods are safe for concurrent use,
// [Controller.Close] included: once Close has begun, a method that
// returns an error returns one wrapping [ErrClosed], and one that
// does not returns its zero result — no component, an empty list, an
// unsubscribe that does nothing. Fabric, Clock, TCP, Addr and TCPAddr,
// fixed at New, keep answering, and Erase is the reset that runs after a
// Close.
type Controller struct {
	// version is the profile of Config.Version.
	version *schema.VersionProfile
	db      *sql.DB
	// sealed is whether Config.Sealer seals db (ota_provider.go
	// retireOwnNode scrubs after the delete it makes).
	sealed bool
	// st is the controller's store on db, sealed with Config.Sealer when
	// one is set: every read and write of the store tables goes through it.
	st *store.Store
	// nodeStore is the node registry's store on db, sealed with
	// Config.Sealer when one is set.
	nodeStore *sqlstore.Store
	log       *slog.Logger
	// captures are the running pairing recorders the log handler copies
	// records to, reports the kept diagnostic reports (diagreport.go,
	// diagreport_keep.go); injectedClock is Config.Clock set.
	captures      *diagrecord.Hub
	reports       *diagrecord.Keeper
	injectedClock bool
	// envHook replaces the host's environment in a start report's test
	// (diagreport_startup.go).
	envHook func() diagreport.Environment
	// keepCodes is Config.KeepOnboardingCodes.
	keepCodes bool
	clock     Clock
	// authority is our certificate authority and resumption the CASE
	// resumption store of the peers and the CASE responder, read only by
	// the test seam internal/controllerseam.StackOf.
	authority  *ca.CA
	resumption *handshake.StoreResumption
	fabric     *Fabric
	// notRenewed is why New kept the stored key and certificate, nil when it
	// renewed them.
	notRenewed error
	mgr        *exchange.Manager
	names      *DiscoveryNames
	// interfaces is [Config].Interfaces.
	interfaces []string
	brs        *BorderRouterRegistry
	threadDiag *ThreadDiagnostics
	peers      *PeerSet
	subs       *interaction.Subscriptions
	com        *Commissioner
	reg        *client.Registry
	// stopping is the registry a Close left with nodes still stopping —
	// report jobs and the store's final flush queued behind a hook that
	// outlasted Close's ctx ([client.Node.Stop]). Erase waits for it
	// before it deletes a row. eraseMu guards it and serialises Erase:
	// concurrent Erases wait and erase one after the other.
	stopping *client.Registry
	eraseMu  sync.Mutex
	udp      *udpserve.Socket
	stop     func()
	// stopTCP closes the TCP listener (tcp.go); tcpAddr is its address;
	// tcp is the configuration they follow.
	stopTCP func()
	tcpAddr *net.TCPAddr
	tcp     TCPConfig
	// announced publishes the controller's DNS-SD records (advertise.go).
	announced *announced
	// served is the controller's own endpoint tree (serve.go), nil
	// without one.
	served *served

	// dcl is the configuration of the ledger services, vendorInfo the
	// vendor information service built on first use (vendorinfo.go).
	dcl        DCLConfig
	vendorMu   sync.Mutex
	vendorInfo *VendorInfoService
	// vendorBuilding is closed when the build of vendorInfo in flight
	// ends; nil while none runs. The build runs without vendorMu, so
	// Close does not wait for the ledger.
	vendorBuilding chan struct{}

	// The OTA push (ota.go): the update manager and the reboot armer;
	// registry is reg for the node hooks, which run while New builds it.
	ota atomic.Pointer[updates.Manager]
	// otaHandoffs are the update manager's NodeDeleted calls the node
	// hooks handed off (ota_handoff.go).
	otaHandoffs otaHandoffs
	registry    atomic.Pointer[client.Registry]
	armer       *peer.RebootResubscribeArmer
	// time gives the nodes the host's time (time.go), nil without
	// Config.Time; New sets it.
	time     *Time
	armerObs atomic.Pointer[armerObserver] // a test seam, nil in production (ota.go)
	// groups is the groups the controller sends to (groups.go).
	groups *Groups
	// links is the controller's link operation (links.go), built on the
	// first [Controller.Links].
	linksOnce sync.Once
	links     *Links
	// otaProvider is the OTA provider on the controller's identity
	// (ota_provider.go), nil without Config.OTA.
	otaProvider *otaProvider
	// otaRec records the provider's update attempts (diagreport_ota.go);
	// it hears nothing without OTA.
	otaRec *otaRecorder

	// The diagnostics (diagnostics.go): the trace, the metrics port, the
	// peer set the observers count sessions over (kept past Close, which
	// clears peers), the nodes whose ICD Check-Ins are watched and the
	// stop of the discovery watch.
	diagRing *diagevent.Ring
	// reach is the reachability recorder (diagreport_reach.go).
	reach   *reachRecorder
	metrics contract.Metrics
	// metricsPort is metrics as the labelled gauge knows it (fixed by
	// New; the controller has no swap seam), and sessionsOpen keeps the
	// attribute sets the sessions.open gauge reported
	// ([Controller.gaugeSessions]).
	metricsPort  *metriclabel.Port
	sessionsOpen metriclabel.Gauge
	// trace is [Config].Tracer's port; the client stack holds the same
	// tracer through exchange.Config.Tracer.
	trace tracing.Port
	// handlers is the handler base ([Config].HandlerContext, without its
	// cancellation; runValues).
	handlers context.Context
	peerSet  atomic.Pointer[PeerSet]
	// live holds the components the background callbacks reach — the
	// reboot armer's timers, the peer set's and the subscriptions'
	// session hooks, the update manager's session lookup. Those run on
	// goroutines Close does not wait for, so they read these instead of
	// the fields Close clears: each is set once its component exists and
	// cleared when Close begins its teardown (clearLive), and a callback
	// that finds nil does nothing.
	live struct {
		mgr   atomic.Pointer[exchange.Manager]
		peers atomic.Pointer[PeerSet]
		subs  atomic.Pointer[interaction.Subscriptions]
	}
	// closeMu is the controller's one closed gate: Close sets closed
	// under it first, and every public method reads closed — and the
	// fields Close clears (reg, peers, com, names, announced, groups,
	// otaProvider) — under it, so a method either saw the controller
	// open and read them before Close began or returns closed. closeDone
	// is closed when the Close that set closed returns; a second Close
	// waits for it. life carries New's values to the work the controller
	// begins on its own, after New returned — the diagnostic reports it
	// cuts without a caller (diagreport_reach.go, diagreport_ota.go), the
	// update manager's lifetime (ota.go) — and ends when Close returns;
	// endLife ends it. Work that must finish within Close (a report being
	// kept) runs under context.WithoutCancel(life): its values, never its
	// end.
	life         context.Context
	endLife      context.CancelFunc
	closeMu      sync.RWMutex
	closed       bool
	closeDone    chan struct{}
	icdMu        sync.Mutex
	icdWatched   map[*client.Node][]func() // guarded by icdMu
	icdClosed    bool                      // guarded by icdMu: Close stopped every watch
	stopDiscover func()
}

// resolveVersion is the profile of the version the host named. A preview is
// logged as one.
func resolveVersion(ctx context.Context, cfg *Config) (*schema.VersionProfile, error) {
	version, err := cfg.Version.Profile()
	if err != nil {
		return nil, fmt.Errorf("%w: Version: %w", ErrConfiguration, err)
	}
	if version.Preview() {
		cmp.Or(cfg.Logger, slog.Default()).WarnContext(ctx, "matter version is a preview: neither complete nor stable", slog.String("version", version.Line()))
	}
	return version, nil
}

// checkRequired refuses a configuration without its required fields or
// with a negative report, image or inbound TCP bound, a TCP message
// bound its roles cannot use, or an interface the host does not have.
func checkRequired(cfg *Config) error {
	switch {
	case cfg.DB == nil:
		return fmt.Errorf("%w: DB is required", ErrConfiguration)
	case cfg.Attestation == nil, cfg.Attestation == PAAStore((*TrustStore)(nil)):
		return fmt.Errorf("%w: Attestation is required (Trust(attestation.Development) for development devices, attestation.Unchecked() to check no chain)", ErrConfiguration)
	case cfg.MaxReportBytesPerSession < 0:
		return fmt.Errorf("%w: MaxReportBytesPerSession %d is negative", ErrConfiguration, cfg.MaxReportBytesPerSession)
	case cfg.MaxImageBytesPerNode < 0:
		return fmt.Errorf("%w: MaxImageBytesPerNode %d is negative", ErrConfiguration, cfg.MaxImageBytesPerNode)
	case cfg.TCP.MaxInboundConnections < 0:
		return fmt.Errorf("%w: TCP.MaxInboundConnections %d is negative", ErrConfiguration, cfg.TCP.MaxInboundConnections)
	case !cfg.TCP.validMessageSize():
		return fmt.Errorf("%w: TCP.MaxMessageSize %d is outside of [%d, %d]", ErrConfiguration, cfg.TCP.MaxMessageSize, exchange.MaxUDPMessageSize, uint64(math.MaxUint32))
	}
	if err := netiface.Check(cfg.Interfaces); err != nil {
		return fmt.Errorf("%w: %w", ErrConfiguration, err)
	}
	return nil
}

// New builds the controller over cfg.DB: the fabric is created on the
// first run (a random fabric ID and node ID, saved) and loaded
// afterwards; then the socket, DNS-SD, the peers, the commissioner and
// the registry, which loads the nodes paired before. A failure tears down
// what was built.
func New(ctx context.Context, cfg Config) (_ *Controller, err error) {
	version, err := resolveVersion(ctx, &cfg)
	if err != nil {
		return nil, err
	}
	if err := checkRequired(&cfg); err != nil {
		return nil, err
	}
	handlers, err := handlerBase(cfg.HandlerContext)
	if err != nil {
		return nil, err
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	// Every logger of the stack goes through the capture handler: while a
	// pairing runs, its records reach the attempt's report at debug level,
	// whatever the host's level (diagreport.go).
	captures := &diagrecord.Hub{}
	log = slog.New(diagrecord.NewHandler(log.Handler(), captures))
	listen := cmp.Or(cfg.Listen, "[::]:0")
	vendor := cmp.Or(cfg.VendorID, DefaultVendorID)
	clk := clock.Or(cfg.Clock)
	c := &Controller{version: version, interfaces: slices.Clone(cfg.Interfaces), db: cfg.DB, sealed: cfg.Sealer != nil, log: log, clock: clk, stop: func() {}, dcl: cfg.DCL, tcp: cfg.TCP, metrics: cfg.Metrics, metricsPort: metriclabel.PortOf(cfg.Metrics), trace: tracing.New(cfg.Tracer), handlers: handlers, diagRing: newTrace(cfg.Diagnostics, clk), keepCodes: cfg.KeepOnboardingCodes, captures: captures, injectedClock: cfg.Clock != nil}
	c.life, c.endLife = context.WithCancel(context.WithoutCancel(ctx))
	// The start's report (diagreport_startup.go): kept at New's end, and
	// carried by a failed New's error before Close tears the rest down.
	rec := diagrecord.NewStartRecorder(diagreport.RoleController, diagreport.TriggerStart, clk.Now, captures)
	defer func() {
		if err = c.finishStart(ctx, rec, err); err != nil {
			// Bounded, as Close waits for host code: the caller gets err.
			undo, cancel := clock.WithTimeout(context.WithoutCancel(ctx), clk, undoTimeout)
			defer cancel()
			_ = c.Close(undo)
		}
	}()
	if err := c.openStateRecorded(ctx, cfg, log, rec); err != nil {
		return nil, err
	}
	keep := ca.SettingStore{Settings: c.st} // "controller.ca" and "controller.ca.fabric"
	if err := c.openAuthority(ctx, cfg, keep); err != nil {
		return nil, err
	}
	if err := c.openFabric(ctx, cfg, vendor, keep, rec); err != nil {
		return nil, err
	}
	// The own fabric row before the socket opens and the CASE responder is
	// registered: a row the former own node left is taken over with its
	// resumption records gone, so no peer resumes with one of them in the
	// start-up window.
	if err := c.readyFabric(ctx, log); err != nil {
		return nil, err
	}
	networks, err := c.openTransportsRecorded(ctx, cfg, listen, namesOpener(&cfg), clk, log, rec) //nolint:contextcheck // the DNS-SD cache outlives New, until Close
	if err != nil {
		return nil, err
	}
	// One resumption record per peer, kept in the database: a controller
	// restarted resumes with a node instead of a full CASE. The records
	// hang on the controller's own fabric row, which ensureFabricRow
	// settled above, before the socket opened and before the peer set and
	// the CASE responder below read the table.
	c.resumption = handshake.NewStoreResumption(c.st)
	fabrics := []*Fabric{c.fabric}
	pctx := peer.Context{
		Exchanges: c.mgr, Names: c.names, Fabrics: c.fabric.Lookup, Resumption: c.resumption, Logger: log, Clock: clk, Networks: networks,
		TransportPreference: cfg.TransportPreference, Timing: cfg.PeerTiming, Interfaces: c.interfaces,
	}
	if cfg.TCP.Outgoing {
		pctx.DialTCP = c.dialTCP()
	}
	if err := c.openPeers(pctx); err != nil {
		return nil, err
	}
	if cfg.OTA != nil {
		c.armer = peer.NewRebootResubscribeArmer(c.armerContext())
	}
	// The registry carries the report bound to every node interaction
	// bound to it (commissioner.Interaction).
	c.openSubscriptions(interaction.SubscriptionsConfig{
		Logger: log, Clock: clk, ReportStarted: c.reportStarted, MaxReportBytesPerSession: cfg.MaxReportBytesPerSession,
		BaseContext: handlers,
	})
	//nolint:contextcheck // the constructors take no context; the peers they adopt resolve on their own
	if c.com, err = commissioner.New(commissioner.Context{
		Exchanges: c.mgr, Peers: c.peers, Attestation: cfg.Attestation, Logger: log, Clock: clk,
		Subscriptions: c.subs, Fabrics: fabrics, Resumption: c.resumption, Scanners: cfg.Scanners,
	}); err != nil {
		return nil, err
	}
	if err := c.openRegistry(ctx, cfg, fabrics, clk, log); err != nil {
		return nil, err
	}
	if err := c.serveAndStart(ctx, cfg, log); err != nil {
		return nil, err
	}
	if !cfg.ManualStart {
		if err := c.reg.Start(ctx); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// undoTimeout bounds the Close of a failed [New].
const undoTimeout = 5 * time.Second

// openState migrates cfg.DB, opens the controller's stores and loads the
// kept diagnostic reports.
func (c *Controller) openState(ctx context.Context, cfg Config, log *slog.Logger) (err error) {
	if err := applySchemas(ctx, cfg.DB, cfg.DBMustExist, log); err != nil {
		return err
	}
	if c.st, c.nodeStore, err = openStores(ctx, cfg, log); err != nil {
		return err
	}
	c.reports = newReportKeeper(c.st, log)
	return c.reports.Load(ctx)
}

// applySchemas brings db to the schemas this release writes: store's and the
// node registry's. Both or neither: each refusal comes before the first write
// of either, so a database it refuses is left for the release that reads it.
// store.Apply makes its own first. With mustExist a database that holds no
// store is [store.ErrNoStore].
func applySchemas(ctx context.Context, db *sql.DB, mustExist bool, log *slog.Logger) error {
	if err := sqlstore.CheckSchema(ctx, db); err != nil {
		return err
	}
	if mustExist {
		if found, err := store.Inspect(ctx, db); err != nil {
			return fmt.Errorf("controller: %w", err)
		} else if !found.Initialized {
			return fmt.Errorf("controller: %w: %q", store.ErrNoStore, found.Path)
		}
	}
	if err := store.Apply(ctx, db, log); err != nil {
		return err
	}
	return sqlstore.Apply(ctx, db, log)
}

// openFabric loads the controller's own fabric, its operational key rotated,
// or makes it when keep holds none.
func (c *Controller) openFabric(ctx context.Context, cfg Config, vendor datatype.VendorID, keep ca.SettingStore, rec *diagrecord.StartRecorder) error {
	fcfg := commissioner.FabricConfig{
		VendorID: vendor, Label: cfg.Label, Store: keep, CATs: cfg.CATs, Logger: c.log,
		FabricID:   cmp.Or(cfg.FabricID, datatype.FabricID(max(random(), 1))),
		RootNodeID: cmp.Or(cfg.RootNodeID, datatype.NodeID(random()%0xFFFF_FFEF_FFFF_FFFF+1)),
	}
	_, found, err := keep.LoadFabric(ctx)
	if err != nil {
		return err
	}
	if found {
		// The stored record decides; an id the host names must match it.
		fcfg.FabricID, fcfg.RootNodeID = cfg.FabricID, cfg.RootNodeID
	}
	// The operational key is rotated on every start, as matter.js's
	// controller does for the fabric it keeps itself (FabricAuthority
	// defaultFabric, whose second argument is "rotate the NOC key",
	// packages/matter.js/src/MatterController.ts:402-415 at 2fc8945be). A
	// rotation the database refuses leaves the stored key and waits for the
	// next start.
	fabrics := commissioner.NewFabricAuthority(c.authority, c.log)
	if c.fabric, err = fabrics.DefaultFabric(ctx, fcfg, true); err != nil {
		return err
	}
	c.notRenewed = fabrics.NotRenewed()
	if found {
		return nil
	}
	return c.warnNewFabric(ctx, rec)
}

// warnNewFabric says that New made a fabric because the database held none:
// with devices paired before, they are not on it. The registry's nodes count
// beside it tells a database that lost the fabric alone.
func (c *Controller) warnNewFabric(ctx context.Context, rec *diagrecord.StartRecorder) error {
	found, err := store.Inspect(ctx, c.db)
	if err != nil {
		return fmt.Errorf("controller: %w", err)
	}
	nodes, err := c.nodeStore.NodeIDs(ctx)
	if err != nil {
		return fmt.Errorf("controller: list the nodes: %w", err)
	}
	c.log.WarnContext(ctx, "matter.controller.fabric.new", slog.String("path", found.Path),
		slog.Uint64("fabric_id", uint64(c.fabric.FabricID)), slog.Uint64("node_id", uint64(c.fabric.RootNodeID)), slog.Int("stored_nodes", len(nodes)),
		slog.String("detail", "the database held no fabric: the controller made a new one, and no device paired before belongs to it. Right for a first start; otherwise the database is missing, empty or at another path: stop, put it back and start again, before any device is paired"))
	rec.Body(func(b *diagreport.Startup) {
		if b.Store != nil {
			b.Store.New = true
		}
	})
	return nil
}

// openRegistry builds the node registry over the commissioner and, with
// OTA, starts the OTA push: the steps of [New] after the commissioner.
func (c *Controller) openRegistry(ctx context.Context, cfg Config, fabrics []*Fabric, clk Clock, log *slog.Logger) error {
	nodeCfg := cfg.Node
	if nodeCfg.Logger == nil {
		nodeCfg.Logger = log
	}
	if nodeCfg.Clock == nil {
		nodeCfg.Clock = clk
	}
	rc := client.RegistryConfig{
		Store: c.nodeStore, Commissioner: c.com, Peers: c.peers, Exchanges: c.mgr,
		Fabrics: fabrics, Subscriptions: c.subs, Logger: log, Clock: clk, Node: nodeCfg, AutoStart: true,
		MaxImageBytesPerNode: cfg.MaxImageBytesPerNode,
	}
	if cfg.editRegistry != nil {
		cfg.editRegistry(&rc)
	}
	// The reachability recorder exists before the registry adopts the
	// first peer, whose observers feed it.
	c.reach = newReachRecorder(c)
	c.otaRec = newOTARecorder(c)
	var err error
	if c.reg, err = client.NewRegistry(ctx, rc); err != nil {
		return err
	}
	// The controller observes its nodes as a host does, and first: the
	// trace, then the update manager, then whatever the host registers.
	c.observeTrace(c.reg) //nolint:contextcheck // an offline reachability report is cut on the recorder's own bounded context (cutOnce), as the observers carry none
	if cfg.OTA != nil {
		c.observeOTA(c.reg) //nolint:contextcheck // the observers carry no context; the manager's work runs on its own lifetime
	}
	c.openTime(cfg.Time, c.reg, log) //nolint:contextcheck // the service's pushes run on its own lifetime, until Close
	c.registry.Store(c.reg)
	c.startTrace() //nolint:contextcheck // a missed ICD Check-In cuts the offline report on the recorder's own bounded context (cutOnce), as the observers carry none
	c.reach.observe(c.mgr, c.peers)
	return nil
}

// serveAndStart composes what the controller serves under its own
// identity over the registry — the group sender, the OTA provider, the
// tree they and the camera controller sit on — then starts the manager
// that waits for the tree.
func (c *Controller) serveAndStart(ctx context.Context, cfg Config, log *slog.Logger) error {
	if err := c.openGroups(ctx, cfg, log); err != nil {
		return err
	}
	if cfg.OTA != nil {
		if err := c.openOTA(ctx, cfg); err != nil {
			return err
		}
	}
	//nolint:contextcheck // assembly: the tree's constructors read no request; their own Background is the no-request base
	if err := c.serveEndpoints(cfg, log); err != nil {
		return err
	}
	if err := c.advertiseOperational(ctx, cfg); err != nil {
		return err
	}
	if cfg.OTA != nil {
		return c.startOTA(ctx)
	}
	// A database that ran the own node is migrated whether or not the
	// controller serves OTA.
	return c.retireOwnNode(ctx, c.st, c.log)
}

// openPeers builds the peer set and publishes it to the background
// callbacks (live).
func (c *Controller) openPeers(pctx peer.Context) (err error) {
	if c.peers, err = peer.NewSet(pctx); err != nil {
		return err
	}
	// The controller observes its peers as a host would: the reboot armer
	// first, then the diagnostic trace. Both see every session of a peer,
	// also one an Adopt of the same address hands it while they register:
	// its announcement waits until they returned (peer.Set.OnPeerAdded).
	c.peers.OnPeerAdded(func(p *peer.Peer) {
		p.OnSessionAdded(c.sessionAdded)
	})
	c.peers.OnPeerAdded(c.peerAdded)
	c.peers.OnPeerRemoved(c.peerRemoved)
	c.peers.OnSessionMigrated(c.sessionMigrated)
	c.live.peers.Store(c.peers)
	return nil
}

// sessionMigrated closes the subscriptions of a peer whose session the
// address monitor moved to another of its addresses, so they are
// re-established, as matter.js's address monitor does after it moved the
// session (PeerAddressMonitor.ts:243-246 at 2fc8945be,
// interaction.subscriptions.closeForPeer). It runs on the monitor's
// goroutine, which Close does not wait for: it reads the registry from
// live and does nothing once Close cleared it.
func (c *Controller) sessionMigrated(addr client.PeerAddress) {
	if subs := c.live.subs.Load(); subs != nil {
		subs.CloseForPeer(addr)
	}
}

// openSubscriptions builds the client subscriptions and publishes them to
// the background callbacks (live).
func (c *Controller) openSubscriptions(cfg interaction.SubscriptionsConfig) {
	c.subs = interaction.NewSubscriptions(cfg)
	c.live.subs.Store(c.subs)
}

// clearLive takes the components out of the background callbacks' reach
// before Close closes them: a callback that runs later does nothing.
func (c *Controller) clearLive() {
	c.live.subs.Store(nil)
	c.live.peers.Store(nil)
	c.live.mgr.Store(nil)
}

// closeOTA stops the update manager once the NodeDeleted calls the node
// hooks handed off reached the host's callback or returned, within ctx,
// and refuses further ones (otaHandoffs).
func (c *Controller) closeOTA(ctx context.Context) {
	c.otaRec.stop() // before the manager: its last signals end no report
	m := c.ota.Swap(nil)
	if m == nil {
		return
	}
	c.otaHandoffs.close(ctx)
	m.Close()
}

// openAuthority loads or creates the certificate authority, and leaves
// the former bytes of a root private key that cfg.CAKey keeps now in none of
// the database's files. A sealed store ran the scrub it owed when it
// opened (openStores); one without a sealer runs it here.
func (c *Controller) openAuthority(ctx context.Context, cfg Config, keep ca.SettingStore) error {
	leaves, err := c.oweRootKeyScrub(ctx, cfg, keep)
	if err != nil {
		return err
	}
	c.authority, err = ca.New(ctx, ca.Config{Store: keep, Clock: c.clock, Floor: diagrecord.ClockFloor(ctx, c.st, settingLastKnownGood), RootSigner: cfg.CAKey, IntermediateCA: cfg.IntermediateCA})
	if err != nil {
		return err
	}
	if leaves || cfg.Sealer == nil {
		c.settleScrub(ctx)
	}
	return nil
}

// oweRootKeyScrub records that the database owes a scrub when ca.New is about
// to take the stored root private key out of the CA's record, because
// cfg.CAKey keeps it now: the record is rewritten without the key, and its
// former bytes stay in the file's free pages, its -wal or a kept -journal
// until settleScrub. Recorded before the write, so a process that ends
// between the two still owes it; one recorded for a ca.New that then fails
// costs the next start a scrub. ca itself knows a settings port and no
// file, so the scrub is the controller's.
func (c *Controller) oweRootKeyScrub(ctx context.Context, cfg Config, keep ca.SettingStore) (leaves bool, err error) {
	if cfg.CAKey == nil {
		return false, nil
	}
	stored, found, err := keep.Load(ctx)
	if err != nil {
		return false, err
	}
	if !found || stored.RootKeyPair == nil || len(stored.RootKeyPair.PrivateKey) == 0 {
		return false, nil
	}
	return true, sealseam.StoreOweScrub(ctx, c.db)
}

// settleScrub runs the scrub the database owes, if any. One that does not
// finish — a reader holding the -wal, a full disk — does not keep the
// controller down: it stays owed, is logged, and the next New runs it, with
// or without a sealer.
func (c *Controller) settleScrub(ctx context.Context) {
	if owed, err := sealseam.StoreSettleScrub(ctx, c.db); owed || err != nil {
		c.log.WarnContext(ctx, "matter.store.seal_scrub_owed",
			slog.String("detail", "the former bytes of a secret that left the database may remain in its file until a later start scrubs it"),
			slog.Any("err", err))
	}
}

// openStores builds the controller's store and node registry on cfg.DB,
// sealed with cfg.Sealer when one is set — store.NewSealed, then
// sqlstore.NewSealed, the schemas applied — as node's openCredentials
// opens a node's credential store (node/node.go). A sealing whose scrub
// did not finish opens both and is said once, as node says it
// (node/node.go, matter.store.seal_scrub_owed).
func openStores(ctx context.Context, cfg Config, log *slog.Logger) (st *store.Store, nodes *sqlstore.Store, err error) {
	if cfg.Sealer == nil {
		return store.New(cfg.DB), sqlstore.New(cfg.DB), nil
	}
	if st, err = store.NewSealed(ctx, cfg.DB, cfg.Sealer); err != nil {
		return nil, nil, fmt.Errorf("controller: open the sealed store: %w", err)
	}
	if nodes, err = sqlstore.NewSealed(ctx, cfg.DB, cfg.Sealer); err != nil {
		return nil, nil, fmt.Errorf("controller: open the sealed node registry: %w", err)
	}
	// The rows are sealed; the old bytes may remain in the file until a
	// later open scrubs them.
	for _, owed := range []func(context.Context) (bool, error){st.ScrubOwed, nodes.ScrubOwed} {
		if o, err := owed(ctx); err != nil || o {
			log.WarnContext(ctx, "matter.store.seal_scrub_owed",
				slog.String("detail", "the sealed values' former bytes may remain in the database file until a later start scrubs it"),
				slog.Any("err", err))
			break
		}
	}
	return st, nodes, nil
}

// noneDialable reports whether a device has addresses and a controller held to
// interfaces may dial none of them. A device without an address is not the
// interfaces' to refuse.
func noneDialable(interfaces []string, addrs []discovery.Address) bool {
	return len(addrs) > 0 && !slices.ContainsFunc(addrs, func(a discovery.Address) bool { return netiface.Dialable(interfaces, a.IP) })
}

// namesOpener opens the DNS-SD cache: the host's Names, else the module's on
// the interfaces the controller is held to.
func namesOpener(cfg *Config) func(*slog.Logger) (*DiscoveryNames, error) {
	if cfg.Names != nil {
		return cfg.Names
	}
	interfaces := slices.Clone(cfg.Interfaces)
	return func(log *slog.Logger) (*DiscoveryNames, error) { return discovery.OpenOn(interfaces, log) }
}

// openTransports builds the network profiles and opens the network over
// the own profile's margin, the TCP listener with TCP.Incoming and the
// commissioner advertisement with Advertise: the steps of [New] between
// the fabric and the peers.
func (c *Controller) openTransports(ctx context.Context, cfg Config, listen string, openNames func(*slog.Logger) (*DiscoveryNames, error), clk Clock, log *slog.Logger) (*peer.NetworkProfiles, error) {
	networks := peer.NewNetworkProfiles(clk, nil, log)
	if cfg.Networks != nil {
		networks.SetDefaults(*cfg.Networks)
	}
	own, err := networks.Get(cmp.Or(cfg.OwnNetworkProfile, peer.NetworkFast))
	if err != nil {
		return nil, fmt.Errorf("%w: OwnNetworkProfile: %w", ErrConfiguration, err)
	}
	if err := validSessions(cfg.Sessions); err != nil {
		return nil, err
	}
	var l *UDPListener
	if cfg.OpenListener != nil {
		if l, err = cfg.OpenListener(); err != nil {
			return nil, fmt.Errorf("controller: the UDP socket: %w", err)
		}
	}
	var tl *tcp.Listener
	if cfg.TCP.Incoming {
		// The pair is bound before the exchanges take the UDP socket, so
		// a port taken for TCP is retried with a fresh UDP socket.
		bound, twin, err := c.bindTransports(listen, l)
		if err != nil {
			if l != nil {
				_ = l.Close()
			}
			return nil, err
		}
		l, tl = bound, twin
	}
	if err := c.openNetwork(ctx, listen, l, cfg.OpenListener, openNames, exchange.Config{
		Version: c.version, Logger: log, Clock: clk, LocalAdditionalMrpDelay: own.Margins.Messaging, LocalParameters: localParameters(c.version, cfg.TCP, cfg.Sessions),
		Retransmitted: c.retransmitted, Tracer: cfg.Tracer,
	}); err != nil {
		if tl != nil {
			_ = tl.Close()
		}
		return nil, err
	}
	if !cfg.BorderRouters.Disabled {
		c.brs = brdiscovery.New(c.names, brdiscovery.Config{Clock: clk, Logger: log})
	}
	c.openThreadDiagnostics(cfg, clk)
	if tl != nil {
		c.serveTCP(ctx, tl)
	}
	c.announced = c.openAnnounced(cfg.Advertiser)
	if cfg.Advertise != nil {
		if err := c.advertise(ctx, *cfg.Advertise, c.fabric.RootVendorID); err != nil {
			return nil, err
		}
	}
	return networks, nil
}

// openNetwork opens the socket (or takes l, which [Config].OpenListener
// opened), the exchanges over it and DNS-SD: the steps of [New] between
// the fabric and the peers.
func (c *Controller) openNetwork(ctx context.Context, listen string, l *UDPListener, openListener func() (*UDPListener, error), openNames func(*slog.Logger) (*DiscoveryNames, error), xcfg exchange.Config) error {
	log := c.log
	if l == nil {
		var err error
		if l, err = udp.New(udp.Config{LocalAddr: listen, Interfaces: c.interfaces, Logger: log}); err != nil {
			return err
		}
	}
	c.udp = udpserve.NewSocket(l, udpserve.Config{
		Clock: c.clock, Logger: log, Role: "controller",
		Open: udpserve.SameAddress(openListener, udp.Config{Interfaces: c.interfaces, Logger: log}),
	})
	var err error
	if c.mgr, err = exchange.NewManager(c.udp, xcfg); err != nil {
		_ = c.udp.Close()
		return err
	}
	c.live.mgr.Store(c.mgr)
	serveCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	served := make(chan struct{})
	mgr, socket := c.mgr, c.udp // bound here: Close clears c.mgr while Serve runs
	// A secure session's datagrams are handled in arrival order
	// (message.SessionOrderKey), as the node's are: matter.js runs one
	// unawaited chain per datagram (ExchangeManager.ts:670 at 2fc8945be) and
	// its runtime finishes the earlier datagram's non-I/O continuation
	// before the next I/O callback (a runtime property); chip dispatches
	// run-to-completion on its one thread (ExchangeMgr.cpp:295-302 at
	// 043d5633). So a request on a later exchange cannot overtake the
	// acknowledgement that finished a BDX transfer. HandleMessage never
	// waits for a later datagram of its own session — protocol handlers run
	// on goroutines of their own — so the turn is released on return.
	go func() {
		defer close(served)
		// A socket that fails, or is closed under the controller, is opened
		// again until Close ends the run.
		socket.Serve(serveCtx, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	c.stop = func() { cancel(); <-served; _ = socket.Close() }
	if c.names, err = openNames(log); err != nil {
		return err
	}
	return nil
}

// keepStopping records reg as the registry a Close left with nodes still
// stopping, for Erase to wait for.
func (c *Controller) keepStopping(reg *client.Registry) {
	c.eraseMu.Lock()
	c.stopping = reg
	c.eraseMu.Unlock()
}

// Close tears the stack down in the reverse order of [New], once no
// request for the endpoints the controller serves is dispatched any more
// and the one in flight has returned: the update manager and the OTA
// provider, the registry (its nodes and their subscriptions), the client
// subscriptions, the commissioner, the peers, the commissioner record,
// the exchanges, the socket, DNS-SD. The database stays open. It is
// idempotent: a second Close waits for the first to return, within ctx
// (ctx's error when ctx ends first). When the first returned an error
// with nodes still stopping, a later Close waits for those stops within
// its own ctx and returns their error — nil once every node stopped, the
// way a node's Stop finishes its work on the next call; nil otherwise.
func (c *Controller) Close(ctx context.Context) error {
	done, first := c.beginClose()
	if !first {
		return c.awaitLaterClose(ctx, done)
	}
	defer c.finishClose(done)
	var errs []error
	if c.subs != nil {
		// Before a served component stops: a QueryImage that arrived after
		// the OTA provider stopped would be dispatched to it, and the
		// update manager behind it. Blocking new activity closes the
		// request unanswered and waits for one in flight. Its error, ctx's,
		// is the one subs.Close below returns.
		_ = c.subs.BlockNewActivity(ctx)
	}
	errs = append(errs, c.time.close(ctx))
	c.unwatchAllICD()
	c.reach.stop()
	c.clearLive()
	if c.stopDiscover != nil {
		c.stopDiscover()
		c.stopDiscover = nil
	}
	c.closeVendorInfo()
	c.closeOTA(ctx)
	if c.groups != nil {
		c.groups.mgr.SetTransport(nil)
	}
	c.closeOTAProvider()
	if c.armer != nil {
		c.armer.Close()
	}
	if c.reg != nil {
		if err := c.reg.Close(ctx); err != nil {
			errs = append(errs, err)
			c.keepStopping(c.reg)
		}
		c.reg = nil
	}
	if c.subs != nil {
		errs = append(errs, c.subs.Close(ctx))
		c.subs = nil
	}
	if c.com != nil {
		c.com.Close()
		c.com = nil
	}
	if c.peers != nil {
		c.peers.Close(ctx)
		c.peers = nil
	}
	if c.announced != nil {
		errs = append(errs, c.announced.close(ctx))
		c.announced = nil
	}
	if c.stopTCP != nil {
		c.stopTCP()
		c.stopTCP = nil
	}
	if c.mgr != nil {
		errs = append(errs, c.mgr.Close(ctx))
		c.mgr = nil
	}
	c.stop()
	c.stop = func() {}
	errs = append(errs, c.threadDiag.Close(ctx))
	if c.brs != nil {
		c.brs.Close()
	}
	if c.names != nil {
		errs = append(errs, c.names.Close())
		c.names = nil
	}
	// A closed peer's sessions leave without SessionDeleted (its context
	// ends first): the gauge reads none once the stack is down.
	c.sessionsOpen.Zero(c.runValues(), MetricSessionsOpen) //nolint:contextcheck // a metric of the controller's own work: the run's values, not Close's caller's
	return errors.Join(errs...)
}

// finishClose ends the controller's lifetime and releases a later Close,
// as the first Close returns.
func (c *Controller) finishClose(done chan struct{}) {
	if c.endLife != nil {
		c.endLife()
	}
	close(done)
}

// lifeValues is the context of work that must finish once begun, Close
// waiting for it: New's values (life), never its end.
func (c *Controller) lifeValues() context.Context {
	if c == nil || c.life == nil {
		return context.Background()
	}
	return context.WithoutCancel(c.life)
}

// runValues is the handler base ([Config].HandlerContext without its
// cancellation): the context of a host callback that no host operation
// caused — an observer of a peer's session, a metric of the controller's
// own work — as the bridge's runValues. context.Background() before New
// set it.
func (c *Controller) runValues() context.Context {
	if c == nil || c.handlers == nil {
		return context.Background()
	}
	return c.handlers
}

// handlerBase is the base of the context the controller's handlers run
// under ([Config].HandlerContext): context.Background(), or what hook
// derives from it with its cancellation and deadline stripped
// (context.WithoutCancel) — the registry ends its own derivation at
// Close. A hook that returns nil is [ErrConfiguration].
func handlerBase(hook func(context.Context) context.Context) (context.Context, error) {
	base := context.Background()
	if hook == nil {
		return base, nil
	}
	derived := hook(base)
	if derived == nil {
		return nil, fmt.Errorf("%w: HandlerContext returned a nil context", ErrConfiguration)
	}
	return context.WithoutCancel(derived), nil
}

// awaitLaterClose is a Close after the first: it waits for the first to
// return, then for the nodes that Close left stopping.
func (c *Controller) awaitLaterClose(ctx context.Context, done <-chan struct{}) error {
	if err := awaitClose(ctx, done); err != nil {
		return err
	}
	return c.awaitStopping(ctx)
}

// awaitStopping waits, within ctx, for the nodes a Close left stopping
// (keepStopping) and forgets them once they stopped; nil without any.
func (c *Controller) awaitStopping(ctx context.Context) error {
	c.eraseMu.Lock()
	defer c.eraseMu.Unlock()
	reg := c.stopping
	if reg == nil {
		return nil
	}
	if err := reg.Close(ctx); err != nil {
		return fmt.Errorf("controller: nodes still stopping: %w", err)
	}
	c.stopping = nil
	return nil
}

// beginClose sets closed under the gate. first is true for the Close
// that set it, which closes done when it returns; a later Close waits on
// done.
func (c *Controller) beginClose() (done chan struct{}, first bool) {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.closed {
		return c.closeDone, false
	}
	c.closed = true
	c.closeDone = make(chan struct{})
	return c.closeDone, true
}

// closeFinished reports whether a Close began and returned.
func (c *Controller) closeFinished() bool {
	c.closeMu.RLock()
	done := c.closeDone
	c.closeMu.RUnlock()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// awaitClose is a second Close: nil once the first has returned, ctx's
// error when ctx ends first.
func awaitClose(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// closeOTAProvider stops the OTA provider, its BDX handler unregistered
// first, so no BDX exchange is handed to the responder that closes.
func (c *Controller) closeOTAProvider() {
	if c.otaProvider == nil {
		return
	}
	if c.mgr != nil {
		c.mgr.SetProtocolHandler(bdx.ProtocolID, nil)
	}
	c.otaProvider.stop()
	c.otaProvider.restore()
	c.otaProvider.bdx.Close()
	c.otaProvider = nil
}

// BorderRouterConfig configures the controller's border-router registry
// ([Config].BorderRouters).
type BorderRouterConfig struct {
	// Disabled leaves the controller without a registry:
	// [Controller.BorderRouters] is nil.
	Disabled bool
}

// BorderRouters is the passive registry of the Thread border routers the
// controller's DNS-SD cache sees (`_meshcop`, `_trel`), which
// controller/topology classifies Thread neighbours by — matterjs-server's
// controller keeps one always
// (packages/ws-controller/src/controller/MatterController.ts:315 of
// matterjs-server at 9df552b). Nil when [BorderRouterConfig].Disabled;
// the registry's methods are safe on nil (no entries, no events). Nil
// once Close has begun.
func (c *Controller) BorderRouters() *BorderRouterRegistry {
	if _, ok := c.open(); !ok {
		return nil
	}
	return c.brs
}

// Registry is the registry of the paired nodes: Commissioned lists them,
// Get finds one by id, and its OnNode… registrations observe every node's
// events (matter.js gives each paired node its own events,
// packages/matter.js/src/device/PairedNode.ts:279-292 at 2fc8945be,
// attributeChanged and eventTriggered among them). A registration sees
// the events from the moment it is made; [Config].ManualStart says how to
// see a node's from its start. A seam of the role
// (docs/guides/advanced-seams.md). Nil once Close has begun.
func (c *Controller) Registry() *client.Registry {
	st, _ := c.open()
	return st.reg
}

// Nodes are the commissioned nodes, in the registry's order; none once
// Close has begun.
func (c *Controller) Nodes() []*client.Node {
	st, ok := c.open()
	if !ok {
		return nil
	}
	return st.reg.Commissioned()
}

// UnfinishedDecommissions is [client.Registry.UnfinishedDecommissions]: the
// nodes whose removal from the fabric began and whose end is not known.
// They are among [Controller.Nodes] and not started; decommission, forget or
// keep each through the [Controller.Registry]. None once Close has begun.
func (c *Controller) UnfinishedDecommissions() []*client.Node {
	st, ok := c.open()
	if !ok {
		return nil
	}
	return st.reg.UnfinishedDecommissions()
}

// UnfinishedCommissionings is [client.Registry.UnfinishedCommissionings]: the
// nodes whose device may be on the fabric, as the controller stopped, or the
// device fell silent, before the end of their commissioning was known. They
// are among [Controller.Nodes] and not started; resume, decommission or forget
// each through the [Controller.Registry]. None once Close has begun.
func (c *Controller) UnfinishedCommissionings() []*client.Node {
	st, ok := c.open()
	if !ok {
		return nil
	}
	return st.reg.UnfinishedCommissionings()
}

// stack is what Close tears down, as a method read it under closeMu
// while the controller was open.
type stack struct {
	mgr   *exchange.Manager
	reg   *client.Registry
	peers *PeerSet
	com   *Commissioner
	names *DiscoveryNames
	bdx   *BDXResponder
}

// open is the stack of an open controller, read under the closed gate;
// false, and the zero stack, once Close has begun. A method that uses the
// stack after open returned runs against components that Close may be
// closing: each refuses work once closed.
func (c *Controller) open() (stack, bool) {
	c.closeMu.RLock()
	defer c.closeMu.RUnlock()
	if c.closed {
		return stack{}, false
	}
	st := stack{mgr: c.mgr, reg: c.reg, peers: c.peers, com: c.com, names: c.names}
	if c.otaProvider != nil {
		st.bdx = c.otaProvider.bdx
	}
	return st, true
}

// Fabric is our fabric: its ID, our node ID, the root of trust. A seam of
// the role.
func (c *Controller) Fabric() *Fabric { return c.fabric }

// Peers is the peer set the registry and the commissioner reach nodes
// through: a program that talks to a node it did not pair through the
// registry (its own node on a known address, say) adds it here
// (peer.Set.AddKnownPeer) and reaches it with
// Commissioner().Interaction. A seam of the role — matter.js's node
// peers (packages/node/src/node/client/Peers.ts:99 at 2fc8945be).
// Nil once Close has begun.
func (c *Controller) Peers() *PeerSet {
	st, _ := c.open()
	return st.peers
}

// Clock is the time source of the controller's stack ([Config.Clock], the
// system clock without one), for a service composed over the controller
// that paces on the same clock.
func (c *Controller) Clock() Clock { return c.clock }

// TCP is the controller's TCP configuration ([Config.TCP]): whether it
// accepts and whether it opens TCP connections.
func (c *Controller) TCP() TCPConfig { return c.tcp }

// Addr is the controller's UDP address: where its sessions, its
// commissioner record and, with a served tree, its operational record
// point.
func (c *Controller) Addr() *net.UDPAddr { return c.udp.LocalAddr() }

// NetworkErr is why nodes do not reach the controller now, nil while nothing is
// known to be wrong: [udp.ErrReceiveStopped] while its UDP socket is down — the
// controller opens it again, so the error goes away by itself — and the
// advertiser's [mdns.Advertiser.Err]. Both are joined when both hold. It is nil
// once Close has begun.
func (c *Controller) NetworkErr() error {
	c.closeMu.RLock()
	defer c.closeMu.RUnlock()
	if c.closed {
		return nil
	}
	var advertised error
	if c.announced != nil {
		advertised = c.announced.adv.Err()
	}
	return errors.Join(c.udp.Err(), advertised)
}

// Commissioner is the commissioner the registry pairs through. A seam of
// the role. Nil once Close has begun.
func (c *Controller) Commissioner() *Commissioner {
	st, _ := c.open()
	return st.com
}

// PairOptions configure [Controller.Pair]; the zero value pairs with the
// defaults. An option its [PairTarget] cannot use is [ErrConfiguration]
// where the option's doc says so.
type PairOptions struct {
	// AutoSubscribe is whether the new node keeps the default subscription
	// (client.CommissionOptions.AutoSubscribe); the zero value does, as a
	// resident program wants.
	AutoSubscribe client.AutoSubscribe
	// OnAttestationFailure decides about a node whose attestation has
	// findings; the zero value rejects it.
	OnAttestationFailure AttestationPolicy
	// BLE, when set, is the Bluetooth LE central Pair finds the device
	// through, by its advertisement in place of DNS-SD, and commissions it
	// over BTP: PASE over BLE, then the network steps put the device on
	// WiFi or Thread, where CASE finds it over DNS-SD (ADR 0024). A device
	// on BLE has no network yet, so one of WiFi and Thread is required
	// ([ErrConfiguration] otherwise). A [Discovered] target has its
	// addresses, and BLE is [ErrConfiguration] with it. The BlueZ central is
	// ble/bluez's.
	BLE BLECentral
	// Address, when set, is the device's UDP address: Pair dials it
	// without DNS-SD — no advertisement is needed — as a client.Device
	// holding that address alone (no instance id, no TXT record, so the
	// registry never matches it to a node it knows). The target still
	// supplies the passcode; the discriminator of a [ByCode] and the
	// identifier of a [ByPasscode] target are not checked. Mirrors
	// matter.js MatterController.commission, which commissions a
	// discovery's knownAddress through Peers.forDescriptor({addresses})
	// without a scan (packages/matter.js/src/MatterController.ts:539-566 at
	// 2fc8945be; the option is CommissioningController.ts:292). Address
	// and BLE together are [ErrConfiguration], and so is Address with a
	// [Discovered] target, which has its own.
	Address *net.UDPAddr
	// WiFi and Thread are the operational network the commissioning
	// provisions on a device that advertises Wi-Fi or Thread
	// (commissioner.Options.WiFiNetwork, ThreadNetwork); nil provisions
	// none.
	WiFi   *WiFiNetwork
	Thread *ThreadNetwork
	// TermsAndConditions is the user's acknowledgement of the device's
	// terms and conditions (commissioner.Options.TermsAndConditions): the
	// commissioning sends it with SetTCAcknowledgements before
	// CommissioningComplete. A device that requires terms this does not
	// acknowledge — nil, or a Version below the device's
	// TCMinRequiredVersion — fails Pair early, before AddNOC, with a
	// *commissioner.TermsRequiredError naming the version; a caller shows
	// the terms and pairs again with the acknowledgement. nil acknowledges
	// nothing, as a device without terms needs.
	TermsAndConditions *TermsAndConditionsAcknowledgement
	// Progress, when set, is called as each step of the pairing starts
	// and ends ([PairingStep]): the search for the device (skipped with
	// Address), PASE, the commissioning steps under matter.js's names,
	// then the node's start, "Subscribe" 21.1. A failed step is the last
	// report. One report, [PairingUncancelable], says that a cancel comes
	// too late from then on, for a host that offers one.
	// It runs on the pairing's goroutines — Pair's, and in a
	// discovery race each transport's search and each attempt — one call
	// at a time. Pair waits for it, and the device's fail-safe runs on
	// meanwhile, so it must not block. It may call the controller, but not
	// wait for the end of this pairing. Neither a cancel nor
	// [Controller.Close] ends the one call that reports
	// [PairingUncancelable]. ctx is Pair's
	// without its cancellation (an attempt's, within a discovery race): a
	// notification, which the pairing's own ctx keeps governing.
	Progress func(ctx context.Context, step PairingStep)
	// NodeID is the operational node id the commissioning assigns the
	// device (commissioner.Options.NodeID); 0 draws a random one no peer
	// of the fabric has. A peer's id, and the controller's own, is
	// [commissioner.ErrNodeIDConflict]. Any other id outside the operational range
	// ([datatype.NodeID.IsOperational]) is [ErrConfiguration] before
	// anything is sent.
	NodeID datatype.NodeID
	// CATs are the CASE Authenticated Tags the device's NOC carries
	// (commissioner.Options.CATs); nil issues none.
	CATs []uint32
	// JointFabric, when set, runs Joint Commissioning
	// (commissioner.Options.JointFabric, [JointFabricOptions]).
	JointFabric *JointFabricOptions
	// PASETimeout is the PASE budget of one device across every address it
	// has (commissioner.Options.Timeout). 0 is, for a device a search
	// found, the search's own bound — [PairOptions].SearchTimeout or
	// [DefaultPairTimeout] — so that a device which announces addresses
	// nobody answers at is still reached at a later one; for a device at a
	// known address it is [commissioner.DefaultPASETimeout]. Mirrors
	// matter.js, whose CommissioningDiscovery.onDiscovered hands its
	// options to each node's commissioning
	// (packages/node/src/behavior/system/controller/discovery/CommissioningDiscovery.ts:62-78
	// at 2fc8945be), whose timeout is the budget of the
	// LocatedNodeCommissioningOptions
	// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts:300-317
	// at 2fc8945be).
	PASETimeout time.Duration
	// CASEConnectionTimeout bounds the operational CASE connection after
	// the network steps (commissioner.Options.CASEConnectionTimeout); 0 is
	// [commissioner.DefaultCASEConnectionTimeout].
	CASEConnectionTimeout time.Duration
	// CASEConnectionTiming, when set, overrides the peer set's timing for
	// that connection (commissioner.Options.CASEConnectionTiming).
	CASEConnectionTiming *client.Timing
	// RegulatoryLocation and RegulatoryCountryCode are the regulatory
	// configuration the commissioning sends a device
	// (commissioner.Options.RegulatoryLocation, RegulatoryCountryCode);
	// nil and "" are the commissioner's defaults
	// ([commissioner.DefaultRegulatoryLocation],
	// [commissioner.DefaultRegulatoryCountryCode]).
	RegulatoryLocation    *RegulatoryLocation
	RegulatoryCountryCode string
	// CommissionTimeout, when positive, bounds the commissioning of a
	// device once it is reached — from PASE to the commit cut-off, for each
	// device a search found and for one [PairOptions].Address or a
	// [Discovered] target names — on the controller's clock,
	// independently of the search's bound: a ctx without a deadline keeps
	// [DefaultPairTimeout] on the search and this on what follows it. A
	// commissioning that outlasts it is given up as a caller's
	// cancellation is — the fail-safe's expiry waited for at most 2 s
	// (matter.js CANCELED_EXPIRY_WAIT) — and ends with an error that is
	// context.DeadlineExceeded; once CommissioningComplete was sent it no
	// longer ends the commissioning (matter.js's commit cut-off), nor the
	// node's start, as ctx does not ([PairingUncancelable]). matter.js calls node.start()
	// without the abort signal (CommissioningClient.ts:375 at 2fc8945be). It is
	// [client.CommissionOptions].CommissionTimeout's bound: Pair hands
	// that option the rest of its own (go-fabric#675).
	// Zero (or less) sets none, as matter.js's commissionNode sets no
	// overall deadline (CommissioningController.ts:465-511 at 2fc8945be);
	// ctx, the commissioner's own budgets and the fail-safe still apply
	// (go-fabric#554).
	CommissionTimeout time.Duration
	// SearchTimeout, when positive, bounds [Controller.Pair]'s search for
	// the device — one bound for every transport of the discovery race,
	// DNS-SD and the BLE scan of [PairOptions].BLE alike — on the
	// controller's clock, whether or not ctx has a deadline: a target no
	// device answers for within it is [ErrNoDevice]. It does not bound the
	// commissioning of a device that was found; [PairOptions].
	// CommissionTimeout bounds that, so the two compose: the search's
	// bound, then the commissioning's. Zero (or less) is
	// [DefaultPairTimeout]. ctx still bounds all of it, up to
	// [PairingUncancelable]. It mirrors
	// matter.js's discovery timeout, which bounds the scanners of one discovery
	// together (packages/node/src/behavior/system/controller/discovery/
	// Discovery.ts:290-306 at 2fc8945be) and no longer stops the device
	// that won PASE (ParallelPaseDiscovery.ts:167-171, :208-209). Address
	// and a [Discovered] target search nothing, so it has no effect
	// there (go-fabric#666).
	SearchTimeout time.Duration

	// rec is the attempt's diagnostic recorder (diagreport.go), set by
	// the pairing pipeline.
	rec *pairRecorder
	// withoutIP leaves the IP network out of a Pair's search: a package
	// test's seam (WithoutIPSearch) for a device that is on the site's
	// network and must be reached over BLE.
	withoutIP bool
	// onboardingCode is the code of a [ByCode] target, set when
	// Config.KeepOnboardingCodes is on.
	onboardingCode string
	// editForTest adjusts the commissioner's options last; only a package
	// test sets it (export_test.go, WithCommissioningEdit).
	editForTest func(*CommissioningOptions)
}

// PairingStep is one report of [PairOptions].Progress: the step's
// number, sub-step and name — matter.js's step names verbatim
// (packages/protocol/src/peer/ControllerCommissioningFlow.ts:565-685 at
// 2fc8945be), so a UI can show them, "Discovery" 2.1 and "PASE" 2.2,
// this module's names for the steps before matter.js's flow, and
// "Subscribe" 21.1, its name for the node's start after it (the initial
// read and the default subscription) — its
// phase, and the error of a failed step (commissioner.Step).
type PairingStep = commissioner.Step

// PairingPhase is a [PairingStep]'s phase: started, then succeeded,
// failed or skipped (commissioner.StepPhase), and uncancelable in between
// for the one step that sends CommissioningComplete.
type PairingPhase = commissioner.StepPhase

// The phases of a [PairingStep].
const (
	PairingStarted   PairingPhase = commissioner.StepStarted
	PairingSucceeded PairingPhase = commissioner.StepSucceeded
	PairingFailed    PairingPhase = commissioner.StepFailed
	PairingSkipped   PairingPhase = commissioner.StepSkipped
	// PairingUncancelable is reported once, right before
	// CommissioningComplete goes out: from it on the end of Pair's ctx
	// changes nothing any more, the node's start included, which has five
	// minutes ([client.ErrStartOverdue]), and a cancel
	// that came before it ends the pairing without it
	// (commissioner.StepUncancelable).
	PairingUncancelable PairingPhase = commissioner.StepUncancelable
)

// Pair finds the commissionable device target names, commissions it into
// our fabric and returns its node: PASE with the target's passcode,
// attestation against [Config].Attestation, the operational certificate,
// CommissioningComplete. [ByCode] names the device by its QR or manual
// pairing code, [ByPasscode] by a discovery identifier and its setup
// passcode, [Discovered] is one a discovery already found; what follows is
// the same for all three, the attestation policy of
// [PairOptions].OnAttestationFailure included, whose zero value rejects. The
// zero target is [ErrConfiguration], and so is an option the target cannot
// use, before anything is sent.
//
// The search for the device ends after [DefaultPairTimeout], or when ctx
// does; no device before that is [ErrNoDevice]. The search
// runs to its end while no device accepted the passcode: a refusal is then
// one of the errors Pair's error wraps, client/handshake's
// ErrPasscodeMismatch.
// The commissioning of a found device is bounded by ctx and the
// commissioner's own budgets, not by that timeout —
// [PairOptions].CommissionTimeout bounds that, and
// [PairOptions].SearchTimeout replaces the search's bound. With
// [PairOptions].BLE the device is found over BLE too and commissioned over
// BTP; with [PairOptions].Address it is dialled at that address without
// discovery. Mirrors CommissioningController.commissionNode
// (CommissioningController.ts:465-511 at 2fc8945be), whose discovery takes
// BLE when the options name a BLE capability (discoveryCapabilities,
// :283-286).
//
// The pairing enters the diagnostic trace ([Controller.DiagnosticEvents]):
// its start and each failed step (a warning: one discovery transport of a
// race may fail while another wins), recorded through the Progress hook
// before opts.Progress runs, then the paired node, or — when
// Pair returns an error — the failed pairing as an error, counted once as
// pair.failures ([Config].Metrics).
func (c *Controller) Pair(ctx context.Context, target PairTarget, opts PairOptions) (*client.Node, error) {
	prepare := target.request
	if prepare == nil {
		prepare = func() (pairRequest, error) {
			return pairRequest{}, fmt.Errorf("%w: Pair needs a target: ByCode, ByPasscode or Discovered", ErrConfiguration)
		}
	}
	return c.runPairing(ctx, opts, prepare, target.entry)
}

// runPairing is the one pipeline of every [PairTarget]: prepare's request,
// the trace around the progress hook, the commissioning — of the known
// device, or of the one the request's search finds — and the trace's final
// record with pair.failures.
//
// The attempt is recorded into a diagnostic report of
// [diagreport.KindPairing] (diagreport.go): kept once it reported a step
// ([Controller.DiagnosticReport]), and named by the error it returns
// ([diagreport.Error]).
//
// The call is the span matter.controller.pair: the discovery transport
// the device was reached over and, once paired, its node id; failed
// with every error the call returns.
func (c *Controller) runPairing(ctx context.Context, opts PairOptions, prepare func() (pairRequest, error), entry string) (*client.Node, error) {
	ctx, sp := c.trace.Start(ctx, contract.SpanControllerPair, contract.SpanInternal)
	defer tracing.EndOnPanic(&sp)
	rec := c.newPairRecorder(entry)
	n, err := c.runPairingTraced(ctx, opts, prepare, rec)
	if sp.Recording() {
		if t := rec.transport(); t != "" {
			sp.SetAttributes(slog.String(contract.TraceDiscovery, t))
		}
		if err == nil && n != nil {
			if a, ok := n.PeerAddress(); ok {
				sp.SetAttributes(slog.Uint64(contract.TraceNodeID, uint64(a.NodeID)))
			}
		}
	}
	sp.Fail(err)
	sp.End()
	sp = tracing.Span{}
	return n, err
}

// runPairingTraced is [Controller.runPairing] under its span.
func (c *Controller) runPairingTraced(ctx context.Context, opts PairOptions, prepare func() (pairRequest, error), rec *pairRecorder) (*client.Node, error) {
	n, err := c.pair(ctx, opts, prepare, rec)
	report := rec.finish(ctx, err)
	reportID := ""
	if report != nil && c.reports != nil {
		rec.hostSections(context.WithoutCancel(ctx), report)
		reportID = report.ID
		c.reports.Add(context.WithoutCancel(ctx), report)
	}
	switch {
	case err != nil:
		c.recordPairFailed(ctx, rec, err, reportID)
		if reportID != "" {
			err = &diagreport.Error{ReportID: reportID, Err: err}
		}
	case n != nil:
		c.recordPaired(ctx, n)
	}
	return n, err
}

// pair is [Controller.runPairing] without the trace's final record.
func (c *Controller) pair(ctx context.Context, opts PairOptions, prepare func() (pairRequest, error), rec *pairRecorder) (*client.Node, error) {
	if opts.NodeID != 0 && !opts.NodeID.IsOperational() {
		return nil, fmt.Errorf("%w: PairOptions.NodeID %v lies outside the operational node ids", ErrConfiguration, opts.NodeID)
	}
	req, err := prepare()
	if err != nil {
		return nil, err
	}
	st, ok := c.open()
	if !ok {
		return nil, ErrClosed
	}
	opts.Progress = c.traceSteps(req.start, rec, opts.Progress)
	opts.rec = rec
	if c.keepCodes {
		opts.onboardingCode = req.code
	}
	known, err := req.reach(opts)
	if err != nil {
		return nil, err
	}
	if known != nil && noneDialable(c.interfaces, known.Addresses) {
		return nil, fmt.Errorf("%w: the device's address %v is on none of the interfaces %v (Config.Interfaces)", ErrConfiguration, known.Addresses, c.interfaces)
	}
	rec.input(opts, req.input)
	rec.begin(st, attemptSecrets(req.passcode, req.code, opts), opts.BLE != nil)
	if known == nil {
		return c.searchAndPair(ctx, st, req, opts)
	}
	commissioner.DiscoveryStep.Report(ctx, opts.Progress, PairingSkipped, nil)
	ci := rec.candidate(string(discovery.TransportIP), *known)
	bctx, cancel, ended, remaining := opts.commissionContext(ctx, c.clock)
	defer cancel()
	n, err := c.forDevice(bctx, st.reg, *known)
	if err != nil {
		err = ended(err)
		rec.candidateEnded(ci, false, err)
		return nil, err
	}
	rec.setNode(n)
	o := c.pairOptions(req.passcode, nil, opts, opts.Progress)
	err = st.reg.Commission(ctx, n, client.CommissionOptions{Options: o, AutoSubscribe: opts.AutoSubscribe, OnboardingCode: opts.keptCode(o, req.passcode), CommissionTimeout: remaining()})
	rec.candidateEnded(ci, err == nil, err)
	if err != nil {
		return n, err
	}
	return n, nil
}

// commissionContext is ctx bounded by [PairOptions].CommissionTimeout on
// clk, or ctx itself when none is set, for what comes before
// [client.Registry.Commission] — the BLE connection of a race attempt and
// the node's lookup; remaining is the bound's rest, which Pair hands to
// [client.CommissionOptions].CommissionTimeout, so that one
// implementation (internal/commissionbound) bounds the commissioning and
// the bound ends at the commit cut-off on both paths (go-fabric#675).
func (opts PairOptions) commissionContext(ctx context.Context, clk Clock) (bounded context.Context, cancel context.CancelFunc, ended func(error) error, remaining func() time.Duration) {
	return commissionbound.WithRemaining(ctx, clk, opts.CommissionTimeout, "PairOptions.CommissionTimeout")
}

// keptCode is the code to keep for a commissioning with the options o:
// none when the options no longer carry the passcode the code carries
// (only a package test's seam replaces it, export_test.go).
func (opts PairOptions) keptCode(o CommissioningOptions, passcode uint32) string {
	if o.Passcode != passcode {
		return ""
	}
	return opts.onboardingCode
}

// pairOptions are the commissioner's options of a Pair: the passcode,
// the channel (nil over IP), the network, the terms acknowledgement,
// the node id, the regulatory configuration, the CATs, Joint
// Commissioning, the PASE and CASE budgets, progress and the attestation
// policy, then a package test's seam (editForTest).
func (c *Controller) pairOptions(passcode uint32, channel commissioner.Channel, opts PairOptions, progress func(context.Context, PairingStep)) CommissioningOptions {
	o := CommissioningOptions{
		Passcode: passcode, NodeID: opts.NodeID, OnAttestationFailure: opts.OnAttestationFailure,
		Channel: channel, WiFiNetwork: opts.WiFi, ThreadNetwork: opts.Thread,
		RegulatoryLocation: opts.RegulatoryLocation, RegulatoryCountryCode: opts.RegulatoryCountryCode,
		TermsAndConditions: opts.TermsAndConditions, Progress: progress,
		CATs: opts.CATs, JointFabric: opts.JointFabric, Timeout: opts.PASETimeout,
		CASEConnectionTimeout: opts.CASEConnectionTimeout, CASEConnectionTiming: opts.CASEConnectionTiming,
		Logger: opts.rec.logger(c.log),
	}
	if c.time != nil {
		o.Time = &c.time.src
	}
	if opts.editForTest != nil {
		opts.editForTest(&o)
	}
	return o
}

// DeviceAt is the client.Device of a device known by its address alone,
// without a DNS-SD answer: no instance id, no TXT record, addr as its one
// address. It is a supported input of client.Registry.ForDevice — which
// matches it to no known node and creates one, as matter.js's
// Peers.forDescriptor does for a descriptor of addresses only
// (RemoteDescriptor.is matches nothing on an absent identifier,
// packages/node/src/behavior/system/commissioning/RemoteDescriptor.ts:37-50
// at 2fc8945be) — and what [PairOptions].Address pairs. An address without
// an IP or a port is [ErrConfiguration].
func DeviceAt(addr *net.UDPAddr) (client.Device, error) {
	if addr == nil {
		return client.Device{}, fmt.Errorf("%w: no address", ErrConfiguration)
	}
	ap := addr.AddrPort()
	if !ap.Addr().IsValid() || ap.Port() == 0 {
		return client.Device{}, fmt.Errorf("%w: address %v has no IP or no port", ErrConfiguration, addr)
	}
	ip := ap.Addr()
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	return client.Device{Addresses: []discovery.Address{{IP: ip, Port: ap.Port()}}}, nil
}

func random() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint64(b[:])
}
