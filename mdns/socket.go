// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from grandcat/zeroconf, Copyright 2016 Stefan Smarzly, Copyright 2014 Oleksandr Lobunets, MIT.

package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/udperr"
)

// The responder's sockets: one IPv4 and one IPv6 UDP socket on port 5353,
// joined to 224.0.0.251 and ff02::fb on every multicast interface, with the
// interface of each received packet reported (on Windows judged from its
// source, socket_iface_windows.go) so the answer goes out where
// the query came in (matter.js answers per interface, MdnsServer.ts:122 and
// InterfaceResponder.ts:743-789 (#transmit, the send on its own interface
// :751) at 2fc8945be). The wildcard multicast bind coexists with the OS
// responder (avahi, mDNSResponder) and with the
// module's own querier (query_conn.go).
//
// The bind to the wildcard multicast address, the join of the group on each
// interface (bindMcast4, bindMcast6) and listMulticastInterfaces are taken
// from grandcat/zeroconf connection.go at e4f60f8 (joinUdp4Multicast,
// joinUdp6Multicast, listMulticastInterfaces; MIT,
// licenses/LICENSE-grandcat-zeroconf.txt).

var (
	mdnsGroup4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	mdnsGroup6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

// sockets is the production [wire].
type sockets struct {
	log *slog.Logger
	// querier, when set, makes them a querier's sockets, whose read errors it
	// has: they take a message from the links of the host alone
	// ([onHostLink]), and one whose interface is not known too, since nothing
	// is answered on it.
	querier *slog.Logger
	// clk paces the read-error backoff (the responder's clock).
	clk     *clockvar.Var
	exclude func(string) bool
	// interfaces, when non-empty, are the names of the interfaces the sockets
	// join and list; empty is every one.
	interfaces []string
	// handle receives every inbound packet with its interface and source.
	handle func(buf []byte, ifIndex int, src *net.UDPAddr)

	cancel context.CancelFunc
	wg     sync.WaitGroup

	// mu guards pc4, pc6 and closed against the sends: close nils the
	// handles under the write lock.
	mu     sync.RWMutex
	pc4    *ipv4.PacketConn
	pc6    *ipv6.PacketConn
	closed bool
	// iface names each datagram's interface the platform's way: the
	// control messages, or on Windows the source address and the
	// multicast-interface option (socket_iface_*.go, #744).
	iface ifaceIO
	table ifaceTable
	// joined4 and joined6 are the interfaces (by index) whose group
	// membership each socket holds; links joins the ones that came up
	// since (joinNew).
	joined4, joined6 map[int]bool
	// stopped is the terminal read error of each receive loop that gave
	// up, wrapped in [ErrReceiveStopped] ([Responder.Err]).
	stopped []error
	// loops is how many receive loops were started.
	loops int
}

// err is the joined terminal error of the receive loops that gave up.
func (s *sockets) err() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return errors.Join(s.stopped...)
}

// deaf is the error of the receive loops once every one gave up, nil while one
// reads.
func (s *sockets) deaf() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.stopped) < s.loops {
		return nil
	}
	return errors.Join(s.stopped...)
}

// openSockets binds both families and starts their receive loops. Either
// family alone suffices; the error says why neither bound. A socket that
// joined the group on no interface stays open: a host without a network
// at start — a node commissioned over BLE onto Wi-Fi — has none up yet,
// and links joins each interface as it comes (joinNew). matter.js keeps
// its sockets when a membership fails too: NodeJsUdpSocket.addMembership
// logs the failure per interface and goes on (NodeJsUdpSocket.ts:189-205
// at 2fc8945be), and UdpMulticastServer.create fails only when the IPv6
// socket cannot be created (UdpMulticastServer.ts:70-83).
func openSockets(exclude func(string) bool, log *slog.Logger, clk *clockvar.Var, handle func([]byte, int, *net.UDPAddr)) (*sockets, error) {
	return openSocketsOn(listMulticastInterfaces(), exclude, log, clk, handle)
}

// openSocketsOn is openSockets joining ifaces at open.
func openSocketsOn(ifaces []net.Interface, exclude func(string) bool, log *slog.Logger, clk *clockvar.Var, handle func([]byte, int, *net.UDPAddr)) (*sockets, error) {
	s := &sockets{log: log, clk: clk, exclude: exclude, handle: handle}
	if err := s.open(ifaces); err != nil {
		return nil, err
	}
	return s, nil
}

// open binds the sockets of s, which has its configuration, and joins ifaces.
func (s *sockets) open(ifaces []net.Interface) error {
	log := s.log
	pc4, joined4, err4 := bindMcast4(ifaces)
	if err4 != nil {
		log.Debug("mdns.responder.udp4_join_failed", slog.Any("err", err4))
	} else {
		s.pc4, s.joined4 = pc4, joined4
	}
	pc6, joined6, err6 := bindMcast6(ifaces)
	if err6 != nil {
		log.Debug("mdns.responder.udp6_join_failed", slog.Any("err", err6))
	} else {
		s.pc6, s.joined6 = pc6, joined6
	}
	if (s.pc4 != nil || s.pc6 != nil) && len(joined4) == 0 && len(joined6) == 0 {
		log.Info("mdns.responder.no_interface", slog.String("hint", "no multicast interface is up; the responder joins each one as it comes"))
	}
	if s.pc4 == nil && s.pc6 == nil {
		return fmt.Errorf("bind udp4 and udp6 port 5353: %w / %w", err4, err6)
	}
	s.start()
	log.Info("mdns.responder.started", slog.Bool("ipv4", s.pc4 != nil), slog.Bool("ipv6", s.pc6 != nil))
	return nil
}

// start begins a receive loop on each socket there is.
func (s *sockets) start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	if s.pc4 != nil {
		s.loops++
		s.wg.Go(func() { s.serve(ctx, "v4", s.read4) })
	}
	if s.pc6 != nil {
		s.loops++
		s.wg.Go(func() { s.serve(ctx, "v6", s.read6) })
	}
}

// close ends the receive loops and releases both sockets. Idempotent.
func (s *sockets) close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	// A read in progress ends now, not at its deadline.
	if s.pc4 != nil {
		_ = s.pc4.SetReadDeadline(time.Unix(1, 0))
	}
	if s.pc6 != nil {
		_ = s.pc6.SetReadDeadline(time.Unix(1, 0))
	}
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	if s.pc4 != nil {
		err = errors.Join(err, s.pc4.Close())
		s.pc4 = nil
	}
	if s.pc6 != nil {
		err = errors.Join(err, s.pc6.Close())
		s.pc6 = nil
	}
	return err
}

// read4 / read6 read one packet with a one-second deadline, so a closed
// responder winds down without a packet to wake it. Raw time.Now: the
// kernel judges a socket deadline against the wall clock, so no injected
// clock can stand in (clock/noraw_test.go).
func (s *sockets) read4(buf []byte) (n, ifIndex int, src net.Addr, err error) {
	_ = s.pc4.SetReadDeadline(time.Now().Add(time.Second))
	n, cm, src, err := s.pc4.ReadFrom(buf)
	if cm != nil {
		ifIndex = cm.IfIndex
	}
	if err == nil {
		ifIndex = s.iface.receivedOn(ifIndex, src, &s.table, s.clk.Load())
	}
	return n, ifIndex, src, err
}

func (s *sockets) read6(buf []byte) (n, ifIndex int, src net.Addr, err error) {
	_ = s.pc6.SetReadDeadline(time.Now().Add(time.Second))
	n, cm, src, err := s.pc6.ReadFrom(buf)
	if cm != nil {
		ifIndex = cm.IfIndex
	}
	if err == nil {
		ifIndex = s.iface.receivedOn(ifIndex, src, &s.table, s.clk.Load())
	}
	return n, ifIndex, src, err
}

// serve is one receive loop. A packet without an interface is dropped on a
// responder: the answer could not be scoped to the link it came from. On a
// querier a packet is judged by its source instead ([sockets.querier]). A
// datagram longer than the buffer is dropped, on every system: where the read
// reports it ([udperr.Oversized]) the socket is well, so it neither counts as a
// read error nor pauses the loop.
func (s *sockets) serve(ctx context.Context, family string, read func([]byte) (int, int, net.Addr, error)) {
	buf := make([]byte, 9000)
	consecutive := 0
	for ctx.Err() == nil {
		n, ifIndex, src, err := read(buf)
		if err != nil {
			if isTimeout(err) || udperr.Oversized(err) {
				continue
			}
			if !s.survivesReadError(ctx, family, err, &consecutive) {
				return
			}
			continue
		}
		consecutive = 0
		from, _ := src.(*net.UDPAddr)
		if from == nil {
			continue
		}
		if s.querier != nil {
			if !onHostLink(from.IP, s.table.interfaces(s.clk.Load())) {
				continue
			}
		} else if ifIndex <= 0 {
			continue
		}
		s.handle(buf[:n], ifIndex, from)
	}
}

// survivesReadError decides whether a receive loop continues after a
// non-timeout read error: false once the socket is closed, the context
// is done, or the error repeated [maxConsecutiveReadErrors] times.
func (s *sockets) survivesReadError(ctx context.Context, family string, err error, consecutive *int) bool {
	if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
		return false
	}
	*consecutive++
	attrs := []any{slog.String("family", family), slog.Any("err", err), slog.Int("consecutive_errors", *consecutive)}
	if *consecutive >= maxConsecutiveReadErrors {
		if s.querier != nil {
			s.querier.Error("mdns.querier.receive_stopped", append(attrs,
				slog.String("hint", "mDNS answers over this address family are not heard until the querier is opened again"))...)
		} else {
			s.log.Error("mdns.responder.read_giving_up", append(attrs,
				slog.String("hint", "mDNS answering stopped; commissioners will not discover this node until it restarts"))...)
		}
		s.mu.Lock()
		s.stopped = append(s.stopped, fmt.Errorf("%w (%s): %w", ErrReceiveStopped, family, err))
		s.mu.Unlock()
		return false
	}
	if s.querier != nil {
		s.querier.Warn("mdns.querier.read_err", attrs...)
	} else {
		s.log.Warn("mdns.responder.read_err", attrs...)
	}
	select {
	case <-ctx.Done():
		return false
	case <-clock.After(s.clk.Load(), readErrorBackoff):
	}
	return true
}

// links implements [wire]: one listing of the host's interfaces, each
// up, multicast-capable one with what the advertise policy publishes
// there.
func (s *sockets) links() []link {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	ifaces = netiface.Select(s.interfaces, ifaces)
	s.joinNew(ifaces)
	out := make([]link, 0, len(ifaces))
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		out = append(out, s.linkOf(ifi))
	}
	return out
}

// joinNew joins the mDNS groups on every up, multicast-capable interface
// of ifaces whose membership a socket does not hold yet, and forgets the
// interfaces that are gone (the kernel drops their memberships). The
// sockets join at open only the interfaces up then; an interface that
// comes up later — the Wi-Fi interface of a node that joins its network
// during commissioning — would otherwise never receive a query. It runs on
// every listing of the interfaces, which the responder takes before each
// publication and at each interface check.
func (s *sockets) joinNew(ifaces []net.Interface) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	present := make(map[int]bool, len(ifaces))
	for i := range ifaces {
		ifi := ifaces[i]
		present[ifi.Index] = true
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		var v4, v6 bool
		if s.pc4 != nil && !s.joined4[ifi.Index] {
			if err := s.pc4.JoinGroup(&ifi, &net.UDPAddr{IP: mdnsGroup4.IP}); err == nil {
				s.joined4[ifi.Index], v4 = true, true
			} else {
				s.log.Debug("mdns.responder.join_failed", slog.String("iface", ifi.Name), slog.Bool("ipv4", true), slog.Any("err", err))
			}
		}
		if s.pc6 != nil && !s.joined6[ifi.Index] {
			if err := s.pc6.JoinGroup(&ifi, &net.UDPAddr{IP: mdnsGroup6.IP}); err == nil {
				s.joined6[ifi.Index], v6 = true, true
			} else {
				s.log.Debug("mdns.responder.join_failed", slog.String("iface", ifi.Name), slog.Bool("ipv6", true), slog.Any("err", err))
			}
		}
		if v4 || v6 {
			s.log.Info("mdns.responder.joined", slog.String("iface", ifi.Name), slog.Bool("ipv4", v4), slog.Bool("ipv6", v6))
		}
	}
	// A vanished interface's membership is left before it is forgotten:
	// a device created again under the same index would otherwise find
	// the socket still a member there and refuse the join (EADDRINUSE).
	for index := range s.joined4 {
		if !present[index] {
			_ = s.pc4.LeaveGroup(&net.Interface{Index: index}, &net.UDPAddr{IP: mdnsGroup4.IP})
			delete(s.joined4, index)
		}
	}
	for index := range s.joined6 {
		if !present[index] {
			_ = s.pc6.LeaveGroup(&net.Interface{Index: index}, &net.UDPAddr{IP: mdnsGroup6.IP})
			delete(s.joined6, index)
		}
	}
}

// link implements [wire].
func (s *sockets) link(ifIndex int) link {
	ifi, err := net.InterfaceByIndex(ifIndex)
	if err != nil {
		return link{index: ifIndex}
	}
	l := s.linkOf(*ifi)
	l.listed = ifi.Flags&net.FlagUp != 0 && ifi.Flags&net.FlagMulticast != 0
	return l
}

// linkOf is ifi as a [link]: the advertise policy's addresses, IPv4
// dropped when no IPv4 socket bound (matter.js MdnsAdvertisement.ts:167-170
// supportsIpv4 at 2fc8945be), and the families of all its addresses.
func (s *sockets) linkOf(ifi net.Interface) link {
	h := hostIfaceOf(ifi)
	l := link{index: ifi.Index, name: ifi.Name, listed: true, nets: h.nets}
	for _, ip := range h.ips {
		if ip.To4() != nil {
			l.has4 = true
		} else {
			l.has6 = true
		}
	}
	ips := parseHostIPs(filterPrimaryHostIPs([]hostIface{h}, s.exclude))
	s.mu.RLock()
	has4 := s.pc4 != nil
	s.mu.RUnlock()
	if !has4 {
		ips = slices.DeleteFunc(ips, func(ip net.IP) bool { return ip.To4() != nil })
	}
	l.addrs = ips
	return l
}

// multicast implements [wire]: the IPv4 group when the interface has an
// IPv4 address and an IPv4 socket bound, the IPv6 group likewise. It
// reports how far the datagram reached — matter.js UdpMulticastServer.send's
// reach (packages/general/src/net/dns-sd/MdnsSocket.ts:121-147 at
// 2fc8945be): none when no family was usable, failed when every family it
// tried refused it, with the refusals joined.
func (s *sockets) multicast(pkt []byte, l link) (Reach, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ReachNone, nil
	}
	tried, ok := 0, 0
	var errs []error
	if l.has4 && s.pc4 != nil {
		tried++
		if err := s.iface.multicast4(s.pc4, pkt, l.index); err != nil {
			errs = append(errs, fmt.Errorf("%s (IPv4): %w", l.name, err))
		} else {
			ok++
		}
	}
	if l.has6 && s.pc6 != nil {
		tried++
		if err := s.iface.multicast6(s.pc6, pkt, l.index); err != nil {
			errs = append(errs, fmt.Errorf("%s (IPv6): %w", l.name, err))
		} else {
			ok++
		}
	}
	return reachOf(tried, ok), errors.Join(errs...)
}

// multicastByDefault sends pkt once per address family, on the interface the
// socket's multicast goes out on.
func (s *sockets) multicastByDefault(pkt []byte) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return net.ErrClosed
	}
	var errs []error
	sent := false
	if s.pc4 != nil {
		_, err := s.pc4.WriteTo(pkt, nil, mdnsGroup4)
		sent, errs = sent || err == nil, append(errs, err)
	}
	if s.pc6 != nil {
		_, err := s.pc6.WriteTo(pkt, nil, mdnsGroup6)
		sent, errs = sent || err == nil, append(errs, err)
	}
	if sent {
		return nil
	}
	return errors.Join(errs...)
}

// unicast implements [wire]: the packet goes to dst, the query's source
// address and port. The responder answers by unicast only questions that
// carry the QU bit (answer.go); it does not branch on the
// source port, so a legacy querier (RFC 6762 §6.7, a source port other
// than 5353) is not recognised and gets no answer in that section's
// legacy shape — a query of its without the QU bit is answered by
// multicast like any other.
func (s *sockets) unicast(pkt []byte, ifIndex int, dst *net.UDPAddr) (Reach, error) {
	if dst == nil {
		return ReachNone, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ReachNone, nil
	}
	var err error
	switch {
	case dst.IP.To4() != nil && s.pc4 != nil:
		err = s.iface.unicast4(s.pc4, pkt, ifIndex, dst)
	case dst.IP.To4() == nil && s.pc6 != nil:
		err = s.iface.unicast6(s.pc6, pkt, ifIndex, dst)
	default:
		return ReachNone, nil
	}
	if err != nil {
		return ReachFailed, fmt.Errorf("to %s: %w", dst, err)
	}
	return ReachAll, nil
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if ne, ok := errors.AsType[net.Error](err); ok {
		return ne.Timeout()
	}
	return false
}

// maxConsecutiveReadErrors bounds how many back-to-back non-timeout read
// errors a receive loop tolerates before it gives up. A transient socket
// error must not end answering — the node would drop out of every
// commissioner's browse, a querier would find nothing more — but a socket that fails on every read would
// otherwise spin.
const maxConsecutiveReadErrors = 20

// readErrorBackoff paces the retry after a non-timeout read error so a
// permanently broken socket cannot burn a core before the give-up cap is
// reached.
const readErrorBackoff = 100 * time.Millisecond

// hostIface is the testable shape of one network interface: its name,
// the flags the filter consults, and its unicast IPs. Decoupled from
// net.Interface so filterPrimaryHostIPs can be unit-tested without
// real interfaces.
type hostIface struct {
	name         string
	up           bool
	multicast    bool
	loopback     bool
	pointToPoint bool
	ips          []net.IP
	// nets are the addresses with their prefixes, the on-link check's.
	nets []*net.IPNet
}

// primaryHostIPs returns the curated host-IP list the Matter mDNS
// records should publish (see filterPrimaryHostIPs for the policy).
// exclude may be nil; see filterPrimaryHostIPs.
func primaryHostIPs(exclude func(string) bool) []string {
	return filterPrimaryHostIPs(hostIfaces(), exclude)
}

// parseHostIPs turns the advertised address strings back into net.IP so a
// published [Service] reports the same addresses the A/AAAA records carry.
func parseHostIPs(ips []string) []net.IP {
	if len(ips) == 0 {
		return nil
	}
	out := make([]net.IP, 0, len(ips))
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil {
			out = append(out, ip)
		}
	}
	return out
}

// filterPrimaryHostIPs applies the advertise policy: the routable IPv4 +
// globally-routable IPv6 addresses (an interface's link-local IPv6 only when
// it has no routable one) from every non-loopback, non-tunnel,
// multicast-capable interface that is currently UP — excluding container /
// virtualisation bridges by interface name. A controller tries the published
// addresses one after the other (connectedhomeip
// src/app/OperationalSessionSetup.cpp:477 at 043d5633), so every unreachable
// one (loopback, link-local duplicates, tunnels) costs it a failed handshake.
// Container bridges (docker0, hassio, br-<hex>, veth*, …) pass the flag checks
// — they are UP and multicast-capable — but their addresses are unroutable from
// LAN peers, so they are dropped by exclude — nil means
// [DefaultInterfaceFilter], which holds the same policy the daemon's
// client-discovery advertiser applies.
//
// Collecting from all valid NICs (multi-homed hosts have multiple
// physical or VLAN interfaces) ensures the bridge is reachable from
// any network segment. Duplicates are deduplicated by string value.
//
// Returns string form, IPv4 before IPv6: the order of the
// [Service.Addresses] Active reports. The A/AAAA records order the
// addresses by selection preference (records.go addressRecords).
func filterPrimaryHostIPs(ifaces []hostIface, exclude func(string) bool) []string {
	if exclude == nil {
		exclude = DefaultInterfaceFilter
	}
	seen := make(map[string]struct{})
	var v4s, v6s []string
	for _, ifi := range ifaces {
		if !ifi.up || !ifi.multicast || ifi.loopback || ifi.pointToPoint {
			continue
		}
		if exclude(ifi.name) {
			continue
		}
		// An interface whose only IPv6 is link-local still publishes it:
		// Matter is IPv6-first — chip-tool resolves operational nodes over
		// IPv6 only — and chip and matter.js (NodeJsNetwork) publish every
		// IPv6 address of the interface. Where a routable IPv6 exists the
		// link-local one stays out, the policy above.
		keepLinkLocal6 := !hasRoutableIPv6(ifi.ips)
		for _, ip := range ifi.ips {
			if ip == nil || ip.IsLoopback() {
				continue
			}
			s := ip.String()
			if _, dup := seen[s]; dup {
				continue
			}
			if four := ip.To4(); four != nil {
				if !four.IsLinkLocalUnicast() {
					seen[s] = struct{}{}
					v4s = append(v4s, four.String())
				}
				continue
			}
			if ip.IsUnspecified() || (ip.IsLinkLocalUnicast() && !keepLinkLocal6) {
				continue
			}
			seen[s] = struct{}{}
			v6s = append(v6s, s)
		}
	}
	return append(v4s, v6s...)
}

// hasRoutableIPv6 reports whether ips holds an IPv6 address that is
// neither link-local, loopback nor unspecified.
func hasRoutableIPv6(ips []net.IP) bool {
	for _, ip := range ips {
		if ip == nil || ip.To4() != nil {
			continue
		}
		if !ip.IsLinkLocalUnicast() && !ip.IsLoopback() && !ip.IsUnspecified() {
			return true
		}
	}
	return false
}

// hostIfaceOf is ifi with its unicast addresses; an interface whose
// addresses cannot be read has none.
func hostIfaceOf(ifi net.Interface) hostIface {
	info := hostIface{
		name:         ifi.Name,
		up:           ifi.Flags&net.FlagUp != 0,
		multicast:    ifi.Flags&net.FlagMulticast != 0,
		loopback:     ifi.Flags&net.FlagLoopback != 0,
		pointToPoint: ifi.Flags&net.FlagPointToPoint != 0,
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return info
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			info.ips = append(info.ips, ipn.IP)
			info.nets = append(info.nets, ipn)
		}
	}
	return info
}

// hostAddrsFor returns the address source of the host-name answers: the
// addresses [filterPrimaryHostIPs] publishes for the one interface a query
// arrived on — none for an interface the policy excludes (loopback, tunnel,
// container bridge, down), so a query from such a link is not answered
// with addresses that are not reachable over it.
func hostAddrsFor(exclude func(string) bool) func(ifIndex int) []net.IP {
	return func(ifIndex int) []net.IP {
		ifi, err := net.InterfaceByIndex(ifIndex)
		if err != nil {
			return nil
		}
		return parseHostIPs(filterPrimaryHostIPs([]hostIface{hostIfaceOf(*ifi)}, exclude))
	}
}

// joinMcast4 / joinMcast6 bind a fresh UDP socket to port 5353 and join
// the mDNS group on every multicast interface. The multicast wildcard
// bind (SO_REUSEADDR) coexists with the OS responder and with the
// module's querier; bind + JoinGroup is the approach both Linux and macOS
// support.
func joinMcast4() (*ipv4.PacketConn, error) { return joinMcast4On(listMulticastInterfaces()) }

// joinMcast4On is joinMcast4 on ifaces.
func joinMcast4On(ifaces []net.Interface) (*ipv4.PacketConn, error) {
	pc, joined, err := bindMcast4(ifaces)
	if err != nil {
		return nil, err
	}
	if len(joined) == 0 {
		_ = pc.Close()
		return nil, errors.New("mdns: no multicast interface accepted IPv4 join")
	}
	return pc, nil
}

// bindMcast4 / bindMcast6 are joinMcast4 / joinMcast6 without the demand
// that an interface accepted the join: the socket and the interfaces
// (by index) that joined.
func bindMcast4(ifaces []net.Interface) (*ipv4.PacketConn, map[int]bool, error) {
	addr := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 0), Port: 5353}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return nil, nil, err
	}
	pc := ipv4.NewPacketConn(conn)
	if err := reportInterface4(pc); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251)}
	joined := map[int]bool{}
	var primaryIface *net.Interface
	// One snapshot: the loop bound and the indexed slice must come from
	// the same enumeration. Re-reading the interface list per iteration
	// indexes a second, independently-taken snapshot — an interface going
	// down (container churn on the host) or a transient net.Interfaces()
	// error between the two syscalls then panics with index out of range
	// on the daemon's boot goroutine, where nothing recovers.
	for i := range ifaces {
		ifi := ifaces[i]
		if jerr := pc.JoinGroup(&ifi, group); jerr == nil {
			joined[ifi.Index] = true
			// First non-loopback, non-tunnel interface with an IPv4
			// address wins. Used as the default outgoing interface
			// for multicast sends — without this, macOS rejects
			// `WriteTo(224.0.0.251:5353)` with `network unreachable`
			// because the wildcard listen socket has no implicit
			// route into a multicast group.
			if primaryIface == nil && isPrimaryV4(&ifi) {
				primaryIface = &ifi
			}
		}
	}
	if primaryIface != nil {
		_ = pc.SetMulticastInterface(primaryIface)
	}
	return pc, joined, nil
}

func joinMcast6() (*ipv6.PacketConn, error) { return joinMcast6On(listMulticastInterfaces()) }

// joinMcast6On is joinMcast6 on ifaces.
func joinMcast6On(ifaces []net.Interface) (*ipv6.PacketConn, error) {
	pc, joined, err := bindMcast6(ifaces)
	if err != nil {
		return nil, err
	}
	if len(joined) == 0 {
		_ = pc.Close()
		return nil, errors.New("mdns: no multicast interface accepted IPv6 join")
	}
	return pc, nil
}

func bindMcast6(ifaces []net.Interface) (*ipv6.PacketConn, map[int]bool, error) {
	addr := &net.UDPAddr{IP: net.ParseIP("ff02::"), Port: 5353}
	conn, err := net.ListenUDP("udp6", addr)
	if err != nil {
		return nil, nil, err
	}
	pc := ipv6.NewPacketConn(conn)
	if err := reportInterface6(pc); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	group := &net.UDPAddr{IP: net.ParseIP("ff02::fb")}
	joined := map[int]bool{}
	var primaryIface *net.Interface
	// One snapshot — see joinMcast4 for why the list must not be
	// re-enumerated inside the loop.
	for i := range ifaces {
		ifi := ifaces[i]
		if jerr := pc.JoinGroup(&ifi, group); jerr == nil {
			joined[ifi.Index] = true
			if primaryIface == nil && isPrimaryV6(&ifi) {
				primaryIface = &ifi
			}
		}
	}
	if primaryIface != nil {
		_ = pc.SetMulticastInterface(primaryIface)
	}
	return pc, joined, nil
}

// isPrimaryV4 reports whether the interface looks like the host's
// primary IPv4 multicast egress: not a loopback, has at least one
// non-loopback IPv4 address, not a point-to-point tunnel. The first
// one matched becomes the SetMulticastInterface target.
func isPrimaryV4(ifi *net.Interface) bool {
	if ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagPointToPoint != 0 {
		return false
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() {
			continue
		}
		if v4 := ipn.IP.To4(); v4 != nil && !v4.IsLinkLocalUnicast() {
			return true
		}
	}
	return false
}

func isPrimaryV6(ifi *net.Interface) bool {
	if ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagPointToPoint != 0 {
		return false
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() {
			continue
		}
		if ipn.IP.To4() == nil && !ipn.IP.IsUnspecified() {
			return true
		}
	}
	return false
}

// listMulticastInterfaces returns the system interfaces that are up
// and multicast-capable.
func listMulticastInterfaces() []net.Interface {
	out := make([]net.Interface, 0, 4)
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifi := range ifaces {
		if (ifi.Flags & net.FlagUp) == 0 {
			continue
		}
		if (ifi.Flags & net.FlagMulticast) == 0 {
			continue
		}
		out = append(out, ifi)
	}
	return out
}
