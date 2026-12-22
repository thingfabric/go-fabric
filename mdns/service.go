// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/bits"
	"net"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// defaultHostName is the SRV target host name when none is configured:
// the hardware address of the first up, non-loopback, multicast interface
// with addresses and a non-zero MAC, kept while that MAC stays present
// ([hostNameChooser]), as 12 uppercase hex digits, followed by "0000" — matter.js
// hostnameForMac (MdnsServer.ts:620-622 at effbe2151: the MAC without
// colons, upper case, and "0000"), which satisfies the Matter host-name
// rule TC-SC-4.3 checks (12 or 16 uppercase hexadecimal characters derived
// from the MAC). Without a hardware address the name is the same 16-digit
// shape, derived from the OS host name so it is stable across restarts. It
// is the same on every platform and asks no resolver: the Build* helpers
// put it in and mark the Service ([Service] hostNameDefaulted).
//
// On macOS the [Responder] takes the verdict on the OS host name for a
// Service so marked, at Publish and again on every interface change
// ([hostNamePolicy]): it keeps the OS host name in place of this one, and
// leaves its address records to mDNSResponder, when the system resolver
// answers `<OS host name>.local` with an address of this host. There
// mDNSResponder owns the host's address records, and a separately
// published name was observed to lose its A/AAAA records, so Apple Home
// tore the fabric down after CommissioningComplete. That is a recorded
// divergence (notes/parity/by_design.md L7-D03); a product certifies on its
// own platform. mDNSResponder serves the Bonjour LocalHostName, which a
// conflict rename moves off the kernel host name (issue 465); the kernel
// name then goes unanswered, and this MAC-derived name applies with the
// module's own A/AAAA records — matter.js's behaviour on every platform
// (MdnsServer.ts:87 `hostnameFor`, :620-622 `hostnameForMac` at effbe2151).
func defaultHostName() string {
	h, _ := macHostName(listHostNameIfaces, &defaultHostNames)
	return h
}

// macHostName is the MAC-derived host name of chooser over the interfaces
// list reads, or the 16-digit name hashed from the OS host name without a
// usable MAC; addressed reports that the chooser found an up interface
// with addresses and a non-zero MAC.
func macHostName(list func() ([]hostNameIface, error), chooser *hostNameChooser) (name string, addressed bool) {
	ifaces, err := list()
	if h := chooser.choose(ifaces, err == nil); h != "" {
		return h, true
	}
	h, _ := os.Hostname()
	sum := sha256.Sum256([]byte("go-fabric host " + h))
	return strings.ToUpper(hex.EncodeToString(sum[:8])), false
}

// osHostNameLookupTimeout bounds the system resolver's answer for the OS
// host name: a name mDNSResponder serves resolves in milliseconds, an
// unanswered one runs into the deadline (issue 465).
const osHostNameLookupTimeout = time.Second

// lookupIPAddrFunc is the shape of [net.Resolver.LookupIPAddr].
type lookupIPAddrFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// hostNameVerdict is the system resolver's verdict on the OS host name.
type hostNameVerdict int

const (
	// verdictNone is no verdict taken yet.
	verdictNone hostNameVerdict = iota
	// verdictServed: `<name>.local` resolves to an address of this host.
	verdictServed
	// verdictUnanswered: `<name>.local` does not resolve in time.
	verdictUnanswered
	// verdictForeign: `<name>.local` resolves, but to no address of this
	// host — another host answers the name.
	verdictForeign
)

// hostNamePolicy is the macOS verdict on the OS host name, the
// [Responder]'s for a Service whose host name the Build* helpers
// defaulted. The verdict is kept until the next [hostNamePolicy.retake] —
// the Responder re-takes it on every interface change, as matter.js
// chooses its host name again on every one (MdnsServer.ts:44-47, :328-346
// at effbe2151) — so a name does not flip between two publications and
// re-announce every service. A verdict that drops the OS host name is
// kept only while an interface with addresses and a hardware address
// exists; before that, the next request asks again.
type hostNamePolicy struct {
	// goos is runtime.GOOS, read once where the policy is built.
	goos string
	// lookup is the system resolver the macOS verdict asks; tests inject
	// the verdict here.
	lookup lookupIPAddrFunc
	// localAddrs lists this host's interface addresses, which a served
	// name must resolve to.
	localAddrs func() ([]net.Addr, error)
	// clock measures the lookup's deadline; nil is [clock.System].
	clock clock.Clock
	// list reads the host's interfaces ([listHostNameIfaces]).
	list func() ([]hostNameIface, error)
	// chooser keeps the MAC-derived name stable.
	chooser *hostNameChooser

	// mu guards everything below and serialises the lookups.
	mu sync.Mutex
	// verdict is the kept verdict, verdictNone when none is kept.
	verdict hostNameVerdict
	// kept is the OS host name kept as the SRV target, "" when the
	// MAC-derived name applies.
	kept string
	// logged is the verdict last logged, so a re-take that confirms it
	// does not log it again.
	logged hostNameVerdict
}

// defaultHostPolicy is the process's policy; one advertiser per process
// stands for matter.js's one MdnsServer.
var defaultHostPolicy = &hostNamePolicy{
	goos:       runtime.GOOS,
	lookup:     net.DefaultResolver.LookupIPAddr,
	localAddrs: net.InterfaceAddrs,
	list:       listHostNameIfaces,
	chooser:    &defaultHostNames,
}

// keptHostName is the OS host name kept as the SRV target in place of
// fallback, the MAC-derived name the Service carries, or "" when fallback
// applies. Off darwin it is always "" and the resolver is not asked. The
// verdict is taken on the first call after construction or a retake and
// logged on log (nil is slog.Default()) when it differs from the last one
// logged. The lookup may take up to [osHostNameLookupTimeout]: no caller
// holds a lock the network path needs.
func (p *hostNamePolicy) keptHostName(log *slog.Logger, fallback string) string {
	if p.goos != "darwin" {
		return ""
	}
	osName := osHostName()
	if osName == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verdict != verdictNone {
		return p.kept
	}
	log = cmp.Or(log, slog.Default())
	v, resolved := osHostNameVerdict(p.clock, p.lookup, p.localAddrs, osName)
	if v == verdictServed {
		p.verdict, p.kept = v, osName
		if p.logged != v {
			log.Debug("mdns.hostname.os_served", slog.String("name", osName))
		}
		p.logged = v
		return osName
	}
	p.kept = ""
	if _, addressed := macHostName(p.list, p.chooser); !addressed {
		log.Debug("mdns.hostname.verdict_deferred", slog.String("name", osName),
			slog.String("reason", "no up interface with addresses and a hardware address yet; asked again on the next publication"))
		return ""
	}
	p.verdict = v
	if p.logged != v {
		if v == verdictForeign {
			log.Warn("mdns.hostname.os_foreign", slog.String("name", osName),
				slog.String("addresses", joinIPAddrs(resolved)), slog.String("fallback", fallback))
		} else {
			log.Warn("mdns.hostname.os_unanswered", slog.String("name", osName), slog.String("fallback", fallback))
		}
	}
	p.logged = v
	return ""
}

// retake drops the kept verdict; the next [hostNamePolicy.keptHostName]
// asks the resolver again.
func (p *hostNamePolicy) retake() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.verdict, p.kept = verdictNone, ""
}

// osHostNameVerdict asks lookup for `<name>.local` within
// [osHostNameLookupTimeout] on c (nil is [clock.System]): served when one
// of the resolved addresses is an address of this host (localAddrs; zones
// ignored), foreign when none is, unanswered without an answer. resolved is
// what the lookup returned. The verdict outlives the caller, so no
// caller's context may cut it short: the lookup runs on its own.
//
//nolint:contextcheck // the verdict outlives the caller; see above
func osHostNameVerdict(c clock.Clock, lookup lookupIPAddrFunc, localAddrs func() ([]net.Addr, error), name string) (v hostNameVerdict, resolved []net.IPAddr) {
	ctx, cancel := clock.WithTimeout(context.Background(), clock.Or(c), osHostNameLookupTimeout)
	defer cancel()
	addrs, err := lookup(ctx, name+".local")
	if err != nil || len(addrs) == 0 {
		return verdictUnanswered, nil
	}
	local, _ := localAddrs()
	for _, a := range addrs {
		for _, l := range local {
			var ip net.IP
			switch l := l.(type) {
			case *net.IPNet:
				ip = l.IP
			case *net.IPAddr:
				ip = l.IP
			}
			if ip != nil && ip.Equal(a.IP) {
				return verdictServed, addrs
			}
		}
	}
	return verdictForeign, addrs
}

// joinIPAddrs is addrs for a log line.
func joinIPAddrs(addrs []net.IPAddr) string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.String())
	}
	return strings.Join(out, ",")
}

// hostNameIface is what the host-name choice reads of one interface.
type hostNameIface struct {
	flags net.Flags
	mac   net.HardwareAddr
	addrs int
	// err is set when the interface's addresses cannot be read.
	err error
}

// listHostNameIfaces reads the host's interfaces.
func listHostNameIfaces() ([]hostNameIface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]hostNameIface, 0, len(ifaces))
	for _, ifi := range ifaces {
		addrs, err := ifi.Addrs()
		out = append(out, hostNameIface{flags: ifi.Flags, mac: ifi.HardwareAddr, addrs: len(addrs), err: err})
	}
	return out, nil
}

// hostNameChooser keeps the MAC-derived host name stable: the current name
// while an interface still carries its MAC, otherwise the first candidate —
// an up, multicast, non-loopback interface with addresses and a non-zero
// 6-byte MAC. "" when there is none; when the interfaces cannot be listed
// the current name stays. Mirrors matter.js
// packages/protocol/src/mdns/MdnsServer.ts:461-489 (#chooseHostname) at
// effbe2151: a querier that hears the node on several interfaces must see
// one host, so the name may not follow interface order.
type hostNameChooser struct {
	// mu guards current.
	mu      sync.Mutex
	current string
}

// defaultHostNames is the process's choice; one advertiser per process
// stands for matter.js's one MdnsServer.
var defaultHostNames hostNameChooser

func (c *hostNameChooser) choose(ifaces []hostNameIface, listed bool) string {
	if !listed {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.current
	}
	var candidates []string
	for _, ifi := range ifaces {
		if ifi.err != nil || ifi.addrs == 0 || ifi.flags&net.FlagUp == 0 || ifi.flags&net.FlagLoopback != 0 ||
			ifi.flags&net.FlagMulticast == 0 || len(ifi.mac) != 6 || slices.Equal(ifi.mac, make(net.HardwareAddr, 6)) {
			continue
		}
		candidates = append(candidates, strings.ToUpper(hex.EncodeToString(ifi.mac))+"0000")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == "" || !slices.Contains(candidates, c.current) {
		c.current = ""
		if len(candidates) > 0 {
			c.current = candidates[0]
		}
	}
	return c.current
}

// Errors.
var (
	// ErrInvalidService is returned when [Service.Validate] rejects
	// a service-record bundle.
	ErrInvalidService = errors.New("mdns: invalid service")
)

// Service is a typed mDNS service record. The Advertiser converts it
// to wire-format DNS messages.
type Service struct {
	// InstanceName is the leftmost label of the SRV / TXT record
	// (e.g. "9C71D38FBE48F2E5-0000000012345678"). 1..63 octets.
	InstanceName string
	// ServiceType is the service-type label
	// ("_matter._tcp" / "_matterc._udp").
	ServiceType string
	// Domain is typically "local". Empty defaults to "local".
	Domain string
	// Port is the operational TCP / commissioning UDP port.
	Port uint16
	// HostName is the bridge's hostname (sans domain) — same value
	// for both service records.
	HostName string
	// Addresses are the local IP addresses the bridge is reachable at.
	// IPv6 first: Matter is reached over IPv6 (§4.2).
	Addresses []net.IP
	// TXT records carry the discovery metadata. Order is not
	// significant — [Service.MarshalTXT] sorts before emit.
	TXT []TXTRecord
	// Subtypes are the additional service-type labels the responder
	// announces (e.g. `_L<long-discriminator>` for commissionable
	// service). Each subtype is the bare label without the
	// `._sub.<service-type>` suffix.
	Subtypes []string

	// hostNameDefaulted is set by the builders when HostName was left
	// empty and they filled in the MAC-derived default ([defaultHostName]);
	// a Service built by hand never has it. Only for such a Service does
	// the [Responder] take the macOS verdict on the OS host name.
	hostNameDefaulted bool
}

// TXTRecord is one (key, value) entry. Matter TXT records use ASCII
// keys with case-insensitive lookup; values are ASCII text.
type TXTRecord struct {
	Key   string
	Value string
}

// Operational + Commissionable service-type labels per Matter §4.3.1.
const (
	ServiceTypeOperational    = "_matter._tcp"
	ServiceTypeCommissionable = "_matterc._udp"
)

// Validate checks the service record for the constraints common to
// every Advertiser implementation.
func (s Service) Validate() error {
	if s.InstanceName == "" {
		return fmt.Errorf("%w: instance name is empty", ErrInvalidService)
	}
	if len(s.InstanceName) > 63 {
		return fmt.Errorf("%w: instance name length=%d (max 63)", ErrInvalidService, len(s.InstanceName))
	}
	if s.ServiceType != ServiceTypeOperational && s.ServiceType != ServiceTypeCommissionable && s.ServiceType != ServiceTypeCommissioner {
		return fmt.Errorf("%w: unknown service type %q", ErrInvalidService, s.ServiceType)
	}
	if s.Port == 0 {
		return fmt.Errorf("%w: port must be non-zero", ErrInvalidService)
	}
	if s.HostName == "" {
		return fmt.Errorf("%w: hostname is empty", ErrInvalidService)
	}
	if err := s.validateNames(s.HostName); err != nil {
		return err
	}
	for i, txt := range s.TXT {
		if txt.Key == "" {
			return fmt.Errorf("%w: TXT[%d] key is empty", ErrInvalidService, i)
		}
		if len(txt.Key)+len(txt.Value)+1 > 255 {
			return fmt.Errorf("%w: TXT[%d] %s=... exceeds 255 bytes", ErrInvalidService, i, txt.Key)
		}
	}
	return nil
}

// validateNames checks that every name the record set of s carries with
// host as the SRV target — the instance, the service type, each subtype
// and the host — can go on the wire: every label 1..63 octets and every
// name at most 255 octets in wire form (RFC 1035 §2.3.4). A name that
// fails would make every message carrying it fail to pack, so the service
// would be listed as published while nothing is announced or answered.
func (s Service) validateNames(host string) error {
	n := namesOf(s, host)
	check := func(what, name string) error {
		labels := strings.Split(strings.TrimSuffix(name, "."), ".")
		wire := 1 // the root label
		for _, l := range labels {
			if l == "" {
				return fmt.Errorf("%w: %s %q has an empty label", ErrInvalidService, what, name)
			}
			if len(l) > 63 {
				return fmt.Errorf("%w: %s label length=%d (max 63)", ErrInvalidService, what, len(l))
			}
			wire += 1 + len(l)
		}
		if wire > 255 {
			return fmt.Errorf("%w: %s length=%d (max 255)", ErrInvalidService, what, wire)
		}
		return nil
	}
	if err := check("host name", n.host); err != nil {
		return err
	}
	if err := check("service instance name", n.instance); err != nil {
		return err
	}
	for _, sub := range n.subtypes {
		if err := check("subtype name", sub); err != nil {
			return err
		}
	}
	return check("enumeration name", n.enumeration)
}

// MarshalTXT returns the TXT records as `key=value` strings sorted by
// key (case-insensitive). Sorting keeps the wire form deterministic
// across re-emit cycles — convenient for golden-vector tests.
func (s Service) MarshalTXT() []string {
	out := make([]string, len(s.TXT))
	for i, t := range s.TXT {
		out[i] = t.Key + "=" + t.Value
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}

// FQDN returns the fully-qualified service-instance name in DNS form:
// "<instance>.<service-type>.<domain>.".
func (s Service) FQDN() string {
	domain := s.Domain
	if domain == "" {
		domain = "local"
	}
	return fmt.Sprintf("%s.%s.%s.", s.InstanceName, s.ServiceType, domain)
}

// HostFQDN returns the host's fully-qualified name: "<host>.<domain>.".
func (s Service) HostFQDN() string {
	domain := s.Domain
	if domain == "" {
		domain = "local"
	}
	return fmt.Sprintf("%s.%s.", s.HostName, domain)
}

// OperationalServiceConfig drives [BuildOperationalService].
type OperationalServiceConfig struct {
	// CompressedFabricID is the 8-byte derived fabric identifier
	// (HKDF over the root public key + fabric ID, Matter §4.3.2.2).
	CompressedFabricID [8]byte
	// NodeID is the 64-bit operational node identifier.
	NodeID datatype.NodeID
	// Port is the TCP listener port (typically 5540).
	Port uint16
	// HostName is the bridge hostname.
	HostName string
	// Addresses are the local IPv6 / IPv4 addresses.
	Addresses []net.IP
	// SessionActiveThreshold is the Matter 1.4 SAT TXT key — the
	// minimum time the node SHOULD stay active after network activity
	// (matter.js packages/protocol/src/session/SessionIntervals.ts:48
	// default 4000 ms). Apple Home + chip-tool's MRP timer reads SAT
	// to size its retry budget; absence collapses retries to a stale
	// 4000 ms hardcode. Zero triggers the matter.js default.
	SessionActiveThreshold uint32
	// SessionIdleInterval / SessionActiveInterval are the MRP idle /
	// active retransmission tuning hints (Matter §4.3.4 SII / SAI).
	SessionIdleInterval   uint32
	SessionActiveInterval uint32
	// TCPClient / TCPServer flag bits (Matter 1.5 §4.3.4 TCPCommon).
	// 0 = unsupported, 1 = supported (TCPSupport feature).
	TCPClient bool
	TCPServer bool
	// ICD, when non-nil, emits the `ICD` TXT key in the operational
	// record: the node's ICD operating mode, 0 SIT or 1 LIT (matter.js
	// MdnsAdvertisement.ts:217-219). nil for a node that is no ICD.
	ICD *uint8
	// OmitSessionIdleInterval leaves the SII key out: a LIT ICD SHOULD
	// NOT advertise it (Core §9.15.1.6.2; matter.js
	// IcdManagementServer.ts:490-494 sets no idleInterval for LIT).
	OmitSessionIdleInterval bool
	// Logger receives the builder's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// BuildOperationalService constructs the operational `_matter._tcp`
// record from the bridge's runtime state.
func BuildOperationalService(cfg OperationalServiceConfig) Service {
	instance := fmt.Sprintf("%s-%016X", strings.ToUpper(hex.EncodeToString(cfg.CompressedFabricID[:])), cfg.NodeID)
	// Matter §4.3.4 `T` (TCP Support) bitmap: bit0 is reserved/deprecated,
	// bit1 = TCP client supported, bit2 = TCP server supported. Mirrors chip
	// src/lib/dnssd/Advertiser.h:63-64 (kTCPClient=1<<1, kTCPServer=1<<2).
	// The key is written only when a mode is advertised: matter.js sets the
	// advertiser's supportedTransports only when TCP is configured
	// (packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:342-346)
	// and emits `T` only then, and only on the operational record
	// (packages/protocol/src/advertisement/mdns/MdnsAdvertisement.ts:212-215 at effbe2151);
	// chip at 043d5633 writes it only for a mode other than kNone
	// (src/lib/dnssd/Advertiser_ImplMinimalMdns.cpp:290-297). The
	// commissionable record never carries it.
	tcpFlag := uint8(0)
	if cfg.TCPClient {
		tcpFlag |= 1 << 1
	}
	if cfg.TCPServer {
		tcpFlag |= 1 << 2
	}
	sat := cfg.SessionActiveThreshold
	if sat == 0 {
		sat = defaultSessionActiveThreshold
	}
	// Matter §4.3.4: SII (SessionIdleInterval) and SAI
	// (SessionActiveInterval) are the MRP retransmission tuning hints.
	// Apple Home reads them post-CommissioningComplete to size its CASE
	// retry budget; SII=0 / SAI=0 on the wire collapses to a default
	// the controller cannot interpret and the bridge appears
	// "Reachable: NO / Nodeid: (null)" in the iPhone Home app. matter.js
	// writes each key only off its default, an ICD apart
	// (MdnsAdvertisement.ts:192-208 at effbe2151); here SII, SAI and SAT
	// are always written (BD-mDNS-SAT-AlwaysEmitted).
	//
	// The operational defaults are SII=500ms / SAI=300ms
	// (defaultOperationalSII / defaultOperationalSAI), the same values the
	// commissionable record uses (defaultCommissionableSII /
	// defaultCommissionableSAI); there is no separate 5000ms default.
	sii := cfg.SessionIdleInterval
	if sii == 0 {
		sii = defaultOperationalSII
	}
	sai := cfg.SessionActiveInterval
	if sai == 0 {
		sai = defaultOperationalSAI
	}
	sii, sai, sat = capAdvertisedIntervals(cmp.Or(cfg.Logger, slog.Default()), sii, sai, sat)
	txt := []TXTRecord{
		{Key: "SII", Value: strconv.FormatUint(uint64(sii), 10)},
		{Key: "SAI", Value: strconv.FormatUint(uint64(sai), 10)},
		{Key: "SAT", Value: strconv.FormatUint(uint64(sat), 10)},
	}
	if cfg.OmitSessionIdleInterval {
		txt = txt[1:]
	}
	if tcpFlag != 0 {
		txt = append(txt, TXTRecord{Key: "T", Value: strconv.FormatUint(uint64(tcpFlag), 10)})
	}
	// ICD operating-mode hint per Matter §4.3.4, matter.js
	// MdnsAdvertisement.ts:217-219. A node that is no ICD omits it (nil).
	if cfg.ICD != nil {
		txt = append(txt, TXTRecord{Key: "ICD", Value: strconv.FormatUint(uint64(*cfg.ICD), 10)})
	}
	host, defaulted := cfg.HostName, false
	if host == "" {
		host, defaulted = defaultHostName(), true
	}
	return Service{
		InstanceName: instance,
		ServiceType:  ServiceTypeOperational,
		Port:         cfg.Port,
		HostName:     host,
		Addresses:    append([]net.IP(nil), cfg.Addresses...),
		TXT:          txt,
		// `_I<COMPRESSED-FABRIC-ID>` per Matter §4.3.2.5 + matter.js
		// MdnsConsts.ts:34. Apple Home / chip-tool's operational
		// discovery scans `_I<myCompressedFabric>._sub._matter._tcp.local`
		// to enumerate every node belonging to its fabric — the
		// scan target is the COMPRESSED FABRIC ID, NOT the NodeID.
		// Publishing `_I<NodeID>` makes the freshly-paired bridge
		// invisible to the controller's post-CommissioningComplete
		// reachability probe and triggers RemoveFabric.
		Subtypes:          []string{"_I" + strings.ToUpper(hex.EncodeToString(cfg.CompressedFabricID[:]))},
		hostNameDefaulted: defaulted,
	}
}

// CommissionableServiceConfig drives [BuildCommissionableService].
type CommissionableServiceConfig struct {
	// InstanceID is the 8-byte randomly-generated identifier (16 hex
	// digits on the wire) the bridge advertises while the commissioning
	// window is open.
	// Caller is responsible for cycling it on every window-open.
	InstanceID [8]byte
	// Discriminator is the 12-bit short discriminator (Matter
	// §4.3.1.3). Embedded in the `_S<short>` subtype.
	Discriminator uint16
	// VendorID is the bridge's IANA-assigned vendor identifier.
	VendorID datatype.VendorID
	// ProductID is the vendor-assigned product identifier.
	ProductID uint16
	// CommissioningMode per Matter §4.3.1.6 (`CM` TXT key):
	//   0 = not in commissioning mode (should never appear on this
	//       service — the service is only emitted while open),
	//   1 = standard commissioning,
	//   2 = enhanced commissioning.
	CommissioningMode uint8
	// DeviceTypeID is the device type the node advertises as a hint for
	// a commissioner's UI: the `DT` TXT key and the `_T<id>` subtype
	// (matter.js CommissionableMdnsAdvertisement.ts:48, :87 at effbe2151).
	// The node facade states it, or infers it from its endpoints
	// (node.ProductDescription.DeviceType).
	DeviceTypeID datatype.DeviceTypeID
	// DeviceName is the operator-visible name (`DN` TXT key, max 32
	// utf-8 bytes).
	DeviceName string
	// Hints and PairingInstruction follow Matter §4.3.1.11 (`PH`) and
	// §4.3.1.12 (`PI`).
	// Hints is the full pairing hint bitmap ([PairingHints]); zero sends
	// [PairingHintsDefault] (powerCycle | deviceManual = 0x21), matching
	// matter.js CommissionableMdnsAdvertisement.ts:81 at effbe2151
	// (DEFAULT_PAIRING_HINT, MdnsConsts.ts:15). A hint and an instruction
	// that do not belong together fail
	// [CommissionableServiceConfig.Validate].
	Hints              PairingHints
	PairingInstruction string
	// RotatingID is the optional Rotating Device Identifier (Matter
	// §4.3.1.6 `RI` TXT key). When non-empty, emitted verbatim so
	// controllers that use the rotating ID for "already added?"
	// checks can correlate devices.
	// matter.js CommissionableMdnsAdvertisement.ts (Scanner.ts:47
	// `RI?: string`) and chip
	// Advertiser_ImplMinimalMdns.cpp:889-892 both emit RI only when
	// the platform supplies it; go-fabric does the same.
	RotatingID string
	// ICD, when non-nil, emits the `ICD` TXT key with the given
	// operating-mode value per Matter §4.3.1.6.
	// matter.js MdnsAdvertisement.ts:217-219 at effbe2151; chip
	// TxtFields.cpp:311-312 at 043d5633.
	ICD *uint8
	// Port is the commissioning listener UDP port (typically 5540).
	Port uint16
	// HostName / Addresses mirror OperationalServiceConfig.
	HostName  string
	Addresses []net.IP
	// SessionIdleInterval / SessionActiveInterval are the MRP tuning
	// hints added to the commissioning TXT record in Matter 1.4
	// (`SII` / `SAI` keys per §4.3.1.6 and matter.js
	// packages/protocol/src/session/SessionIntervals.ts). Zero
	// triggers the defaults, SII=500 ms (defaultCommissionableSII) and
	// SAI=300 ms (defaultCommissionableSAI).
	SessionIdleInterval   uint32
	SessionActiveInterval uint32
	// SessionActiveThreshold is the SAT TXT key (Matter 1.4) — see
	// the operational config; default 4000 ms when zero.
	SessionActiveThreshold uint32
	// Logger receives the builder's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// PairingHints is the pairing hint bitmap of the commissionable record's
// `PH` key (Matter §4.3.1.6): bits 0 to 22, each one a way to put the
// device into commissioning mode. matter.js models all 23 bits
// (packages/protocol/src/advertisement/PairingHintBitmap.ts, the last
// at :145 at effbe2151). connectedhomeip keeps the hint in 16 bits
// (src/lib/dnssd/Types.h:240 at 043d5633) and reads a PH value above
// 65535 as 0 (MakeU16FromAsciiDecimal, src/lib/dnssd/TxtFields.cpp:104-108,
// called at :195-198, stored at :274-275): a hint with any of bits 16 to
// 22 set is no hint at all to a commissioner built on chip — not its low
// 16 bits. Bits 23 to 31 are outside the bitmap and fail
// [CommissionableServiceConfig.Validate].
type PairingHints uint32

// The pairing hints, one bit each, in the order of the bitmap. The hints
// of matter.js's instruction set (PAIRING_HINTS_REQUIRING_INSTRUCTION,
// packages/protocol/src/mdns/MdnsConsts.ts:20-32 at effbe2151: bits 4, 8
// to 12 and 15 to 19) need [CommissionableServiceConfig].PairingInstruction,
// and at most one of them may be set ([CommissionableServiceConfig.Validate]).
// Bits 20 to 22 are not in that set, although matter.js's bitmap comments
// say PairingInstruction carries their value too
// (packages/protocol/src/advertisement/PairingHintBitmap.ts:128-145): as
// matter.js, Validate refuses a PairingInstruction beside one of them alone.
const (
	PairingHintPowerCycle PairingHints = 1 << iota
	PairingHintDeviceManufacturerURL
	PairingHintAdministrator
	PairingHintSettingsMenuOnNode
	PairingHintCustomInstruction
	PairingHintDeviceManual
	PairingHintPressResetButton
	PairingHintPressResetButtonWithApplicationOfPower
	PairingHintPressResetButtonForNumberOfSeconds
	PairingHintPressResetButtonUntilLightBlinks
	PairingHintPressResetButtonForNumberOfSecondsWithApplicationOfPower
	PairingHintPressResetButtonUntilLightBlinksWithApplicationOfPower
	PairingHintPressResetButtonNumberOfTimes
	PairingHintPressSetupButton
	PairingHintPressSetupButtonWithApplicationOfPower
	PairingHintPressSetupButtonForNumberOfSeconds
	PairingHintPressSetupButtonUntilLightBlinks
	PairingHintPressSetupButtonForNumberOfSecondsWithApplicationOfPower
	PairingHintPressSetupButtonUntilLightBlinksWithApplicationOfPower
	PairingHintPressSetupButtonNumberOfTimes
	PairingHintPressAndReleaseSetupButtonNumberOfTimes
	PairingHintPressButtonForNumberOfSecondsWithIndication
	PairingHintPowerCycleUntilIndication
)

// PairingHintsDefault is the hint sent when none is given:
// powerCycle | deviceManual (0x21), as [PairingHintDefault].
const PairingHintsDefault = PairingHintPowerCycle | PairingHintDeviceManual

// PairingHintDefault is the bitmask go-fabric emits for PH when the
// caller leaves Hints zero. Mirrors matter.js
// packages/protocol/src/mdns/MdnsConsts.ts:15-18 DEFAULT_PAIRING_HINT:
// { powerCycle: true, deviceManual: true }. Per
// packages/protocol/src/advertisement/PairingHintBitmap.ts, powerCycle
// is bit 0 (0x01) and deviceManual is bit 5 (0x20) of the Matter
// §4.3.1.11 PairingHintBitmap — combined value 0x21. Bit 4
// (customInstruction) is NOT part of the default: it requires a PI
// (custom instruction) value the bridge never supplies, so setting it
// without one is non-conformant.
const PairingHintDefault uint16 = 0x21

// pairingHintsRequiringInstruction is the pairing hints whose meaning
// needs the `PI` key: matter.js PAIRING_HINTS_REQUIRING_INSTRUCTION
// (packages/protocol/src/mdns/MdnsConsts.ts:20-32 at effbe2151), each at
// its bit of PairingHintBitmap
// (packages/protocol/src/advertisement/PairingHintBitmap.ts at effbe2151):
// customInstruction 4, pressResetButtonForNumberOfSeconds 8,
// pressResetButtonUntilLightBlinks 9,
// pressResetButtonForNumberOfSecondsWithApplicationOfPower 10,
// pressResetButtonUntilLightBlinksWithApplicationOfPower 11,
// pressResetButtonNumberOfTimes 12, pressSetupButtonForNumberOfSeconds 15,
// pressSetupButtonUntilLightBlinks 16,
// pressSetupButtonForNumberOfSecondsWithApplicationOfPower 17,
// pressSetupButtonUntilLightBlinksWithApplicationOfPower 18,
// pressSetupButtonNumberOfTimes 19.
const pairingHintsRequiringInstruction uint32 = 1<<4 | 1<<8 | 1<<9 | 1<<10 | 1<<11 | 1<<12 |
	1<<15 | 1<<16 | 1<<17 | 1<<18 | 1<<19

// pairingHintsAll are the bits of the bitmap, 0 to 22.
const pairingHintsAll PairingHints = 1<<23 - 1

// Validate checks that the pairing hint and the pairing instruction
// belong together; a config that fails is not advertised
// ([ErrInvalidService]). Mirrors matter.js
// packages/protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts
// :106-135 at effbe2151 (#validatePairingInstructions, called from the
// constructor at :40): at most one hint that requires an instruction;
// such a hint needs the instruction; an instruction needs such a hint,
// and a hint at all. A zero hint is "no hint given" (the default
// goes out), so matter.js's first refusal — a hint object with every
// flag false — has no form here. A Hints bit above 22, which names no
// hint, is refused too (Go's own: the bitmap ends at bit 22).
func (c CommissionableServiceConfig) Validate() error {
	if extra := c.Hints &^ pairingHintsAll; extra != 0 {
		return fmt.Errorf("%w: pairing hint bits 0x%X are outside the bitmap (bits 0 to 22)", ErrInvalidService, uint32(extra))
	}
	hints := c.pairingHints()
	if hints == 0 {
		if c.PairingInstruction != "" {
			return fmt.Errorf("%w: pairing instructions provided but no pairing hint set", ErrInvalidService)
		}
		return nil
	}
	needsInstruction := bits.OnesCount32(uint32(hints) & pairingHintsRequiringInstruction)
	switch {
	case needsInstruction > 1:
		return fmt.Errorf("%w: only one pairing hint requiring instructions can be set, but got %d", ErrInvalidService, needsInstruction)
	case needsInstruction == 1 && c.PairingInstruction == "":
		return fmt.Errorf("%w: pairing instructions are required when a pairing hint requiring instructions is set", ErrInvalidService)
	case needsInstruction == 0 && c.PairingInstruction != "":
		return fmt.Errorf("%w: pairing instructions provided but no pairing hint requiring instructions set", ErrInvalidService)
	}
	return nil
}

// pairingHints is the hint the config states, zero when none is set.
func (c CommissionableServiceConfig) pairingHints() PairingHints {
	return c.Hints
}

// defaultCommissionableSII is the Session Idle Interval in milliseconds
// advertised on the commissionable record (Matter §4.3.4). matter.js
// uses the same idle interval for every advertisement — 500 ms per
// packages/protocol/src/session/SessionIntervals.ts
// (SessionIntervals.defaults.idleInterval = Millis(500)); there is no
// separate 5000 ms commissioning default. A too-large SII makes
// commissioners space their PASE retransmits ~10× too slowly on a lossy
// link, slowing pairing.
const defaultCommissionableSII uint32 = 500

// defaultCommissionableSAI is the recommended Session Active Interval
// in milliseconds per Matter §4.3.4 and matter.js
// SessionIntervals.defaults.activeInterval
// (packages/protocol/src/session/SessionIntervals.ts:47 at effbe2151).
const defaultCommissionableSAI uint32 = 300

// defaultOperationalSII is the recommended Session Idle Interval for
// the operational `_matter._tcp` record (Matter §4.3.4). chip emits
// 500 ms (src/lib/dnssd/Advertiser_ImplMinimalMdns.cpp) and matter.js
// defaults to 500 ms (SessionIntervals.defaults.idleInterval,
// packages/protocol/src/session/SessionIntervals.ts:46 at effbe2151). It
// equals defaultCommissionableSII; the two constants are kept apart because
// the two records are configured apart.
const defaultOperationalSII uint32 = 500

// defaultOperationalSAI is the recommended Session Active Interval for
// the operational record (matter.js SessionIntervals.defaults.activeInterval,
// packages/protocol/src/session/SessionIntervals.ts:47 at effbe2151, chip
// Advertiser_ImplMinimalMdns.cpp).
const defaultOperationalSAI uint32 = 300

// defaultSessionActiveThreshold is the recommended Session Active
// Threshold (matter.js packages/protocol/src/session/
// SessionIntervals.ts:29 default 4000 ms). The value is the minimum
// time a node SHOULD stay active after network activity; controllers
// read SAT to size their MRP retry budget.
const defaultSessionActiveThreshold uint32 = 4000

// Advertised interval bounds: SII and SAI at most one hour, SAT at most
// 65535 ms. Mirrors matter.js effbe2151 packages/protocol/src/session/
// SessionIntervals.ts:57 (maxAdvertisedInterval = Hours.one) and :63
// (maxActiveThreshold = Millis(65535)).
const (
	maxAdvertisedInterval uint32 = 3_600_000
	maxActiveThreshold    uint32 = 65535
)

// capAdvertisedIntervals reduces SII, SAI and SAT above their bound to the
// bound, logging matter.mdns.interval_capped once per capped value; a
// value within its bound is kept. Mirrors matter.js effbe2151
// packages/protocol/src/session/SessionIntervals.ts:69-91
// (forAdvertisement: "Out-of-range values are reduced to the maximum
// rather than rejected", each cap logged at :72-83), applied to every
// advertisement by packages/protocol/src/advertisement/mdns/
// MdnsAdvertisement.ts:53. matter.js logs the cap at info level; here it
// is a warning, since it means a host configured an interval the record
// cannot carry.
func capAdvertisedIntervals(log *slog.Logger, sii, sai, sat uint32) (cappedSII, cappedSAI, cappedSAT uint32) {
	capped := func(key string, v, bound uint32) uint32 {
		if v <= bound {
			return v
		}
		log.Warn("matter.mdns.interval_capped",
			slog.String("key", key),
			slog.Uint64("configured_ms", uint64(v)),
			slog.Uint64("advertised_ms", uint64(bound)))
		return bound
	}
	return capped("SII", sii, maxAdvertisedInterval),
		capped("SAI", sai, maxAdvertisedInterval),
		capped("SAT", sat, maxActiveThreshold)
}

// BuildCommissionableService constructs the `_matterc._udp` record.
// Subtypes:
//   - `_L<long>`         long discriminator  (always)
//   - `_S<short>`        short discriminator (always)
//   - `_V<vendor-id>`    vendor filter       (always)
//   - `_CM`              commissioning-mode  (per Matter §4.3.1.3)
//   - `_T<deviceTypeID>` device-type filter  (per Matter §4.3.1.3)
//
// TXT keys include `SII` and `SAI` per §4.3.1.6 and matter.js
// packages/protocol/src/session/SessionIntervals.ts:45-49 at effbe2151
// where the config leaves them zero; matter.js omits a key at its default
// (BD-mDNS-SAT-AlwaysEmitted).
func BuildCommissionableService(cfg CommissionableServiceConfig) Service {
	instance := strings.ToUpper(hex.EncodeToString(cfg.InstanceID[:]))
	long := cfg.Discriminator
	short := (cfg.Discriminator >> 8) & 0x0F

	sii := cfg.SessionIdleInterval
	if sii == 0 {
		sii = defaultCommissionableSII
	}
	sai := cfg.SessionActiveInterval
	if sai == 0 {
		sai = defaultCommissionableSAI
	}
	sat := cfg.SessionActiveThreshold
	if sat == 0 {
		sat = defaultSessionActiveThreshold
	}
	sii, sai, sat = capAdvertisedIntervals(cmp.Or(cfg.Logger, slog.Default()), sii, sai, sat)

	txt := []TXTRecord{
		{Key: "D", Value: strconv.FormatUint(uint64(long), 10)},
		{Key: "CM", Value: strconv.FormatUint(uint64(cfg.CommissioningMode), 10)},
		{Key: "DT", Value: strconv.FormatUint(uint64(cfg.DeviceTypeID), 10)},
		// SII / SAI / SAT on the commissionable record so commissioners
		// can tune MRP timers before the operational session is up.
		// Mirrors matter.js packages/protocol/src/session/SessionIntervals.ts defaults.
		{Key: "SII", Value: strconv.FormatUint(uint64(sii), 10)},
		{Key: "SAI", Value: strconv.FormatUint(uint64(sai), 10)},
		{Key: "SAT", Value: strconv.FormatUint(uint64(sat), 10)},
	}
	// VP (Vendor+Product) only when a vendor id is set: VendorID 0 is
	// reserved/invalid, so "VP=0+0" is non-conformant. chip emits the
	// vendor-only form when ProductID is absent and omits VP entirely when
	// no vendor (Advertiser_ImplMinimalMdns.cpp AddCommonTxtEntries).
	if cfg.VendorID != 0 {
		vp := strconv.FormatUint(uint64(cfg.VendorID), 10)
		if cfg.ProductID != 0 {
			vp = fmt.Sprintf("%d+%d", cfg.VendorID, cfg.ProductID)
		}
		txt = append(txt, TXTRecord{Key: "VP", Value: vp})
	}
	if cfg.DeviceName != "" {
		txt = append(txt, TXTRecord{Key: "DN", Value: cfg.DeviceName})
	}
	// PH (PairingHint): always emitted per matter.js
	// CommissionableMdnsAdvertisement.ts:90 at effbe2151 —
	// DEFAULT_PAIRING_HINT (:81)
	// (powerCycle=true, deviceManual=true → 0x21) used when the
	// caller leaves the hint zero.
	ph := cfg.pairingHints()
	if ph == 0 {
		ph = PairingHintsDefault
	}
	txt = append(txt, TXTRecord{Key: "PH", Value: strconv.FormatUint(uint64(ph), 10)})
	if cfg.PairingInstruction != "" {
		txt = append(txt, TXTRecord{Key: "PI", Value: cfg.PairingInstruction})
	}
	// RI (Rotating Device Identifier) per Matter §4.3.1.10, matter.js
	// Scanner.ts:47 `RI?: string` — emitted only when the platform
	// supplies it. Absent on a non-RI bridge; present once a rotating
	// ID generator is wired.
	if cfg.RotatingID != "" {
		txt = append(txt, TXTRecord{Key: "RI", Value: cfg.RotatingID})
	}
	// ICD operating-mode hint per Matter §4.3.4.
	if cfg.ICD != nil {
		txt = append(txt, TXTRecord{Key: "ICD", Value: strconv.FormatUint(uint64(*cfg.ICD), 10)})
	}
	subtypes := []string{
		fmt.Sprintf("_L%d", long),
		fmt.Sprintf("_S%d", short),
		// _CM._sub._matterc._udp.local — commissioners filtering by
		// commissioning-mode browse for this subtype per Matter §4.3.1.3.
		// Mirrors matter.js CommissionableMdnsAdvertisement.ts:43-71 (ptrRecords)
		// at effbe2151.
		"_CM",
		// _T<deviceTypeID>._sub._matterc._udp.local — device-type subtype
		// per Matter §4.3.1.3; lets commissioners pre-filter bridge vs.
		// sensor vs. plug. Mirrors the same ptrRecords (:48, :60).
		fmt.Sprintf("_T%d", cfg.DeviceTypeID),
	}
	// _V<vendor> vendor-filter subtype only when a vendor id is set
	// (consistent with the VP TXT gating above).
	if cfg.VendorID != 0 {
		subtypes = append(subtypes, fmt.Sprintf("_V%d", cfg.VendorID))
	}
	host, defaulted := cfg.HostName, false
	if host == "" {
		host, defaulted = defaultHostName(), true
	}
	return Service{
		InstanceName:      instance,
		ServiceType:       ServiceTypeCommissionable,
		Port:              cfg.Port,
		HostName:          host,
		Addresses:         append([]net.IP(nil), cfg.Addresses...),
		TXT:               txt,
		Subtypes:          subtypes,
		hostNameDefaulted: defaulted,
	}
}
