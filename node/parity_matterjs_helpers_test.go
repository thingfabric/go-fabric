// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

// Shared support of the ports of matter.js packages/node/test/node at
// 2fc8945be: the Go counterparts of MockServerNode.createOnline
// (packages/node/src/testing/mock-server-node.ts:203-267) and of
// read-helpers.ts countAttrs, on fabrictest.

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
)

// mockVendorName is the VendorName of matter.js's mock node, the value
// "Matter.js Test Vendor" AttributeReadResponseTest.ts:53 reads back.
const mockVendorName = "Matter.js Test Vendor"

// parityCtx bounds one port on the wall clock.
func parityCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// maxSites is how many of the package's fabrictest sites run beside each other.
// A site's own work holds its clock by its counters, but while another one works
// the check of the process's goroutines makes each step wait (fabrictest, the
// docs' "Limits"): more sites than this gain no time and starve each other's
// clocks under the race detector.
const maxSites = 2

// siteSlots holds the package's sites to maxSites. A slot belongs to a test and
// its subtests: a test that builds several sites, or a parent whose subtests
// build their own, takes one.
var siteSlots = struct {
	mu      sync.Mutex
	free    *sync.Cond
	holders map[string]bool
}{holders: map[string]bool{}}

func init() { siteSlots.free = sync.NewCond(&siteSlots.mu) }

// holdSite takes one of the package's site slots until the test ends; a test
// inside a holder's tree goes ahead.
func holdSite(t *testing.T) {
	t.Helper()
	name := t.Name()
	siteSlots.mu.Lock()
	defer siteSlots.mu.Unlock()
	for h := range siteSlots.holders {
		if name == h || strings.HasPrefix(name, h+"/") {
			return
		}
	}
	for len(siteSlots.holders) >= maxSites {
		siteSlots.free.Wait()
	}
	siteSlots.holders[name] = true
	t.Cleanup(func() {
		siteSlots.mu.Lock()
		delete(siteSlots.holders, name)
		siteSlots.mu.Unlock()
		siteSlots.free.Broadcast()
	})
}

// quietSite is a site whose hosts log nowhere; it holds the site slot
// until the test ends.
func quietSite(t *testing.T) *fabrictest.Site {
	t.Helper()
	holdSite(t)
	return fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
}

// loggedSite is quietSite whose hosts log at debug into a buffer the test
// prints only when it fails (keptDebugLog), for a test whose rare failure
// would leave nothing to read at the level a quiet site keeps.
func loggedSite(t *testing.T) *fabrictest.Site {
	t.Helper()
	holdSite(t)
	return fabrictest.NewSite(t, fabrictest.Options{Logger: keptDebugLog(t, "site log")})
}

// keptDebugLog is a debug logger whose output the test prints under what
// when it fails, and discards when it passes. Its cleanup is registered
// before the caller builds the node or site it hands the logger to, so it
// runs after theirs and reads the whole log.
func keptDebugLog(t *testing.T, what string) *slog.Logger {
	t.Helper()
	w := &lockedLog{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s:\n%s", what, w.String())
		}
	})
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// lockedLog is a log buffer safe to read while a straggling goroutine still
// writes to it.
type lockedLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// steppedSite is a quiet site whose settle period is short, for a test
// that steps the clock deadline by deadline itself.
func steppedSite(t *testing.T) *fabrictest.Site {
	t.Helper()
	holdSite(t)
	return fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler), Settle: 2 * time.Millisecond})
}

// mockOptions shapes a mock pair.
type mockOptions struct {
	// light adds an OnOffLight — MockServerNode.createOnline's default
	// device (mock-server-node.ts:223-226); without it the node is the
	// root and the Aggregator only, `{ device: undefined }`.
	light bool
	// configure edits the node's configuration after the mock defaults.
	configure func(*node.Config)
	// commission edits the commissioner's options.
	commission func(*commissioner.Options)
}

// mockPair is a commissioned pair whose device carries MockServerNode's
// vendor name, and with o.light an OnOffLight under the Aggregator.
type mockPair struct {
	site  *fabrictest.Site
	pair  *fabrictest.Pair
	light *device.OnOffLight
	// lightEP is the light's endpoint, 0 without one.
	lightEP datatype.EndpointNumber
}

func newMockPair(t *testing.T, o mockOptions) *mockPair {
	t.Helper()
	site := quietSite(t)
	m := &mockPair{site: site}
	topo := fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.BasicInformation.VendorName = mockVendorName
		if o.configure != nil {
			o.configure(cfg)
		}
	}}
	if o.light {
		m.light = newLight(t, site, "light:1")
		topo.Bridged = []node.Endpoint{m.light}
	}
	m.pair = site.CommissionedPair(fabrictest.PairOptions{Device: topo, Commission: fabrictest.CommissionOptions{Edit: o.commission}})
	if o.light {
		ep, ok := m.pair.Device.EndpointOf("light:1")
		if !ok {
			t.Fatal("the light has no endpoint")
		}
		m.lightEP = ep
	}
	return m
}

func newLight(t *testing.T, site *fabrictest.Site, key string) *device.OnOffLight {
	t.Helper()
	l, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// countAttrs is read-helpers.ts countAttrs: the number of attribute values
// per endpoint and cluster.
func countAttrs(r *interaction.Report) map[uint16]map[uint32]int {
	out := map[uint16]map[uint32]int{}
	for i := range r.Attributes {
		a := &r.Attributes[i]
		if out[uint16(a.Path.Endpoint)] == nil {
			out[uint16(a.Path.Endpoint)] = map[uint32]int{}
		}
		out[uint16(a.Path.Endpoint)][uint32(a.Path.Cluster)]++
	}
	return out
}

// listLen is the number of elements of a list value.
func listLen(r *interaction.Report, ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) (int, bool) {
	v, ok := r.Value(ep, cluster, attr)
	if !ok {
		return 0, false
	}
	return len(v.Children), true
}

// strVal, boolVal and uintVal are values a write or a command field sends.
func strVal(v string) spec.Encodable {
	return interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUTF8Str1, String: v}})
}

func boolVal(v bool) spec.Encodable {
	typ := tlv.TypeBoolFalse
	if v {
		typ = tlv.TypeBoolTrue
	}
	return interaction.Raw(spec.Node{El: tlv.Element{Type: typ, Bool: v}})
}

func uintVal(v uint64) spec.Encodable {
	return interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt8, Uint: v}})
}

// rawAnswer is the device's answer to a raw request: the decoded response,
// or the status of a StatusResponse in its place.
type rawAnswer[T any] struct {
	resp   T
	status *contract.Status
}

// rawWrite sends req as it stands — matter.js writeAttrRaw
// (AttributeWriteResponseTest.ts:370-380) and writeAttrRawAsAdmin
// (AttributeWriteResponseTest.ts:397-409) — past the
// controller's own formulation, over fabrictest.Exchange.
func rawWrite(t *testing.T, m *mockPair, req im.WriteRequest) rawAnswer[im.WriteResponse] {
	t.Helper()
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
		if value, ok := v.Value.(spec.Encodable); ok {
			value.EncodeTLV(e, tag)
		}
		return nil
	})
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	msg, err := fabrictestseam.PairOf(m.pair).Exchange(parityCtx(t), im.OpcodeWriteRequest, b)
	if err != nil {
		t.Fatal(err)
	}
	var out rawAnswer[im.WriteResponse]
	switch msg.Opcode {
	case im.OpcodeStatusResponse:
		sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
		if err != nil {
			t.Fatal(err)
		}
		out.status = &sr.Status
	case im.OpcodeWriteResponse:
		out.resp, err = im.UnmarshalWriteResponseTLV(tlv.NewDecoder(msg.Payload))
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("answer opcode 0x%02x", msg.Opcode)
	}
	return out
}

// encodeInvoke encodes req as a client sends it — every field
// im.MarshalInvokeRequestTLV writes, plus DelayReportData (tag 3) when
// set. A nil command field is an empty structure, matter.js's encoding of
// a command without arguments.
func encodeInvoke(t *testing.T, req im.InvokeRequest) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), req.SuppressResponse)
	enc.PutBool(tlv.ContextTag(1), req.TimedRequest)
	enc.StartArray(tlv.ContextTag(2))
	for _, inv := range req.Invokes {
		enc.StartStruct(tlv.AnonymousTag())
		inv.Path.MarshalTLV(enc, tlv.ContextTag(0))
		if f, ok := inv.Fields.(spec.Encodable); ok {
			f.EncodeTLV(enc, tlv.ContextTag(1))
		} else {
			enc.StartStruct(tlv.ContextTag(1))
			_ = enc.EndContainer()
		}
		if inv.HasCommandRef {
			enc.PutUint(tlv.ContextTag(2), uint64(inv.CommandRef))
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	if d := req.DelayReportData; d != nil {
		enc.StartStruct(tlv.ContextTag(3))
		enc.PutUint(tlv.ContextTag(0), uint64(d.DelayMinMs))
		enc.PutUint(tlv.ContextTag(1), uint64(d.DelayJitterWindowMs))
		_ = enc.EndContainer()
	}
	enc.PutUint(tlv.ContextTag(0xFF), uint64(versiontest.IM()))
	_ = enc.EndContainer()
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rawInvoke sends req over p — matter.js invokeCmdRaw
// (CommandInvokeResponseTest.ts:834-863), on the wire — and returns the
// InvokeResponse or the status of a StatusResponse in its place.
func rawInvoke(t *testing.T, p *fabrictest.Pair, req im.InvokeRequest) rawAnswer[im.InvokeResponse] {
	t.Helper()
	msg, err := fabrictestseam.PairOf(p).Exchange(parityCtx(t), im.OpcodeInvokeRequest, encodeInvoke(t, req))
	if err != nil {
		t.Fatal(err)
	}
	var out rawAnswer[im.InvokeResponse]
	switch msg.Opcode {
	case im.OpcodeStatusResponse:
		sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
		if err != nil {
			t.Fatal(err)
		}
		out.status = &sr.Status
	case im.OpcodeInvokeResponse:
		out.resp, err = im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(msg.Payload), func(_ im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
			if !el.IsContainer {
				return el, nil
			}
			return spec.ReadContainer(dec, el)
		})
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("answer opcode 0x%02x", msg.Opcode)
	}
	return out
}

// cmdPath is a concrete command path; wildcardCmd one without endpoint.
func cmdPath(ep datatype.EndpointNumber, cluster datatype.ClusterID, cmd datatype.CommandID) im.ConcreteCommandPath {
	return im.ConcreteCommandPath{Endpoint: ep, Cluster: cluster, Command: cmd}
}

func wildcardCmd(cluster datatype.ClusterID, cmd datatype.CommandID) im.WildcardCommandPath {
	return im.WildcardCommandPath{Cluster: cluster, Command: cmd}
}
