// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

const testPasscode uint32 = 20202021

// startNode starts an uncommissioned node on IPv4 loopback with the
// system clock — a fabrictest device, as these tests drive a controller
// manager of their own on a loopback socket — and returns it with its UDP
// address.
func startNode(t *testing.T) (*node.Node, *net.UDPAddr) {
	t.Helper()
	_, n, addr := startNodeOnSite(t)
	return n, addr
}

// startNodeOnSite is [startNode] that also returns the node's site, whose
// [fabrictest.Site.Eventually] a test waits on.
func startNodeOnSite(t *testing.T) (*fabrictest.Site, *node.Node, *net.UDPAddr) {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Clock: clock.System{}})
	d := site.AddDevice(fabrictest.Topology{Configure: func(c *node.Config) {
		c.Network = node.Network{Listen: "127.0.0.1:0", PreferIPv4: true}
		c.Commissioning.Passcode = testPasscode
		c.BasicInformation = node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "handshake test", NodeLabel: "handshake node", SerialNumber: "HS-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		}
	}})
	return site, d.Node(), d.Addr()
}

// recorder is the manager's socket: a udp.Listener whose sends are kept
// and optionally observed, and optionally refused as a socket refuses a
// send (refuse returns the error).
type recorder struct {
	l      *udp.Listener
	mu     sync.Mutex
	sent   [][]byte
	onSend func(datagram []byte)
	refuse func(datagram []byte) error
	// beforeHandle, when set, runs before a received datagram is handled.
	beforeHandle func(datagram []byte)
}

// handleHook is the hook set with [recorder.setBeforeHandle].
func (r *recorder) handleHook() func([]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.beforeHandle
}

func (r *recorder) setBeforeHandle(f func([]byte)) {
	r.mu.Lock()
	r.beforeHandle = f
	r.mu.Unlock()
}

func (r *recorder) Send(dst *net.UDPAddr, payload []byte) error {
	r.mu.Lock()
	refuse := r.refuse
	r.mu.Unlock()
	if refuse != nil {
		if err := refuse(payload); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.sent = append(r.sent, append([]byte(nil), payload...))
	hook := r.onSend
	r.mu.Unlock()
	if hook != nil {
		hook(payload)
	}
	return r.l.Send(dst, payload)
}

func (r *recorder) setRefuse(f func([]byte) error) {
	r.mu.Lock()
	r.refuse = f
	r.mu.Unlock()
}

func (r *recorder) setHook(f func([]byte)) {
	r.mu.Lock()
	r.onSend = f
	r.mu.Unlock()
}

// unsecuredStatusReports returns the Secure Channel StatusReports the
// manager sent on the unsecured session, a retransmission (the same
// message counter) once.
func (r *recorder) unsecuredStatusReports() []mrp.StatusReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []mrp.StatusReport
	seen := map[uint32]bool{}
	for _, d := range r.sent {
		opcode, payload, ok := unsecuredMessage(d)
		if !ok || opcode != mrp.SCOpcodeStatusReport {
			continue
		}
		hdr, _, _ := message.UnmarshalHeader(d)
		if seen[uint32(hdr.MessageCounter)] {
			continue
		}
		seen[uint32(hdr.MessageCounter)] = true
		if sr, ok := mrp.DecodeStatusReport(payload); ok {
			out = append(out, sr)
		}
	}
	return out
}

// opcodesSent lists the opcodes of the unsecured messages sent.
func (r *recorder) opcodesSent() []mrp.SCOpcode {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []mrp.SCOpcode
	for _, d := range r.sent {
		if opcode, _, ok := unsecuredMessage(d); ok {
			out = append(out, opcode)
		}
	}
	return out
}

// unsecuredMessage splits an unsecured datagram into opcode and payload.
func unsecuredMessage(d []byte) (opcode mrp.SCOpcode, payload []byte, ok bool) {
	hdr, hl, err := message.UnmarshalHeader(d)
	if err != nil || hdr.SessionID != 0 {
		return 0, nil, false
	}
	proto, pl, err := message.UnmarshalProtocolHeader(d[hl:])
	if err != nil {
		return 0, nil, false
	}
	return mrp.SCOpcode(proto.Opcode), d[hl+pl:], true
}

// newManager opens a controller socket on loopback and its manager.
func newManager(t *testing.T) (*exchange.Manager, *recorder) {
	t.Helper()
	return newManagerWith(t, exchange.Config{Version: versiontest.Profile()})
}

// newManagerWith is newManager with the manager's configuration cfg. The socket
// is served in order per session, as a controller serves its own.
func newManagerWith(t *testing.T, cfg exchange.Config) (*exchange.Manager, *recorder) {
	t.Helper()
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{l: l}
	m, err := exchange.NewManager(rec, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = l.ServeOrdered(ctx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) {
			if hook := rec.handleHook(); hook != nil {
				hook(buf)
			}
			m.HandleMessage(buf, route.FromUDPAddr(src))
		})
	}()
	t.Cleanup(func() {
		_ = m.Close(context.Background())
		cancel()
		<-done
	})
	return m, rec
}

// readNodeLabel reads BasicInformation.NodeLabel over s: one IM exchange
// that proves the session's keys in both directions.
func readNodeLabel(t *testing.T, m *exchange.Manager, s *exchange.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	x, err := m.Initiate(s, im.InteractionModelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	enc := tlv.NewEncoder()
	im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{
		Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005, HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}}, FabricFiltered: true}.MarshalTLV(enc, versiontest.IM())
	req, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Send(ctx, im.OpcodeReadRequest, req, exchange.SendOptions{}); err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	msg, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		t.Fatalf("ReportData: %v", err)
	}
	if msg.Opcode != im.OpcodeReportData || !bytes.Contains(msg.Payload, []byte("handshake node")) {
		t.Fatalf("reply opcode 0x%02X payload %x, want a ReportData with the NodeLabel", msg.Opcode, msg.Payload)
	}
}

// invalidParams counts the StatusReports (Failure, InvalidParam) sent.
func invalidParams(reports []mrp.StatusReport) int {
	n := 0
	for _, r := range reports {
		if r.General == mrp.GeneralStatusFailure && mrp.SecureChannelStatusCode(r.Protocol) == mrp.SecureChannelStatusInvalidParam {
			n++
		}
	}
	return n
}
