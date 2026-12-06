// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

func encode(t *testing.T, f func(e *tlv.Encoder)) []byte {
	t.Helper()
	e := tlv.NewEncoder()
	f(e)
	b, err := e.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func tlvNode(f func(e *tlv.Encoder, tag tlv.Tag)) spec.Node {
	e := tlv.NewEncoder()
	f(e, tlv.AnonymousTag())
	b, _ := e.Bytes()
	n, _ := spec.ReadElement(tlv.NewDecoder(b))
	return n
}

func listN(vs ...uint64) spec.Node {
	return tlvNode(func(e *tlv.Encoder, tag tlv.Tag) {
		e.StartArray(tag)
		for _, v := range vs {
			e.PutUint(tlv.AnonymousTag(), v)
		}
		_ = e.EndContainer()
	})
}

func attrPath(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// dataReport encodes a ReportData of values (each a spec.Node) and events.
func dataReport(t *testing.T, subscription uint32, reports []im.AttributeReport, events ...im.EventReport) []byte {
	t.Helper()
	return encode(t, func(e *tlv.Encoder) {
		im.ReportData{SubscriptionID: subscription, HasSubscription: subscription != 0, Reports: reports, EventReports: events, SuppressResponse: true}.MarshalTLV(e,
			func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
				interaction.Raw(v.Value.(spec.Node)).EncodeTLV(e, tag)
				return nil
			})
	})
}

func value(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID, version uint32, v spec.Node) im.AttributeReport {
	return im.AttributeReport{Path: attrPath(ep, cluster, attr), DataVersion: datatype.DataVersion(version), Value: im.AttributeValue{Value: v}}
}

// image is a node's report: a root with Descriptor and BasicInformation, a
// light on endpoint 1 with OnOff at version onOffVersion.
func image(onOffVersion uint32) []im.AttributeReport {
	dts := func(dt uint64) spec.Node {
		return tlvNode(func(e *tlv.Encoder, tag tlv.Tag) {
			e.StartArray(tag)
			e.StartStruct(tlv.AnonymousTag())
			e.PutUint(tlv.ContextTag(0), dt)
			e.PutUint(tlv.ContextTag(1), 1)
			_ = e.EndContainer()
			_ = e.EndContainer()
		})
	}
	return []im.AttributeReport{
		value(0, descriptor.ClusterID, descriptor.AttrDeviceTypeList, 2, dts(0x0016)),
		value(0, descriptor.ClusterID, descriptor.AttrServerList, 2, listN(uint64(descriptor.ClusterID), uint64(basicinfo.ClusterID))),
		value(0, descriptor.ClusterID, descriptor.AttrPartsList, 2, listN(1)),
		value(0, descriptor.ClusterID, spec.AttrAttributeList, 2, listN(0, 1, 3, 0xFFFB)),
		value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel, 3, tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, "n") })),
		value(1, descriptor.ClusterID, descriptor.AttrDeviceTypeList, 4, dts(0x0100)),
		value(1, descriptor.ClusterID, descriptor.AttrServerList, 4, listN(uint64(descriptor.ClusterID), uint64(onoff.ClusterID))),
		value(1, descriptor.ClusterID, descriptor.AttrPartsList, 4, listN()),
		value(1, onoff.ClusterID, onoff.AttrOnOff, onOffVersion, tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, false) })),
	}
}

func startUp(number uint64) im.EventReport {
	return im.EventReport{
		Path:   im.ConcreteEventPath{Endpoint: 0, Cluster: basicinfo.ClusterID, Event: basicinfo.EventStartUp, HasEndpoint: true, HasCluster: true, HasEvent: true},
		Number: datatype.EventNumber(number), Priority: im.EventPriorityCritical, Timestamp: 1,
		Data: im.AttributeValue{Value: tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { basicinfo.StartUpEvent{SoftwareVersion: 3}.EncodeTLV(e, tag) })},
	}
}

func subscribeResponse(t *testing.T, id uint32) []byte {
	t.Helper()
	return encode(t, func(e *tlv.Encoder) { im.SubscribeResponse{SubscriptionID: id, MaxInterval: 60}.MarshalTLV(e) })
}

func readRequestOf(t *testing.T, m msg) im.ReadRequest {
	t.Helper()
	if m.proto.Opcode != im.OpcodeReadRequest {
		t.Fatalf("opcode 0x%02X, want a ReadRequest", m.proto.Opcode)
	}
	r, err := im.UnmarshalReadRequestTLV(tlv.NewDecoder(m.payload))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func subscribeRequestOf(t *testing.T, m msg) im.SubscribeRequest {
	t.Helper()
	if m.proto.Opcode != im.OpcodeSubscribeRequest {
		t.Fatalf("opcode 0x%02X, want a SubscribeRequest", m.proto.Opcode)
	}
	r, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(m.payload))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func hasFilter(fs []im.DataVersionFilter, ep datatype.EndpointNumber, cluster datatype.ClusterID, version uint32) bool {
	return slices.ContainsFunc(fs, func(f im.DataVersionFilter) bool {
		return f.Endpoint == ep && f.Cluster == cluster && f.DataVersion == datatype.DataVersion(version)
	})
}

// hookLog records the node hooks of the network half.
type hookLog struct {
	mu     sync.Mutex
	states []client.ConnectionState
	events []any
	alive  int
	status []bool
	seeded int
	state  chan client.ConnectionState
}

func newHookLog() *hookLog { return &hookLog{state: make(chan client.ConnectionState, 32)} }

func (h *hookLog) hooks() client.Hooks {
	return client.Hooks{
		ConnectionStateChanged: func(s client.ConnectionState) {
			h.mu.Lock()
			h.states = append(h.states, s)
			h.mu.Unlock()
			h.state <- s
		},
		Event: func(_ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, _ interaction.EventData, v any) {
			h.mu.Lock()
			h.events = append(h.events, v)
			h.mu.Unlock()
		},
		SubscriptionAlive: func() {
			h.mu.Lock()
			h.alive++
			h.mu.Unlock()
		},
		SubscriptionStatusChanged: func(a bool) {
			h.mu.Lock()
			h.status = append(h.status, a)
			h.mu.Unlock()
		},
		Seeded: func() {
			h.mu.Lock()
			h.seeded++
			h.mu.Unlock()
		},
	}
}

func (h *hookLog) wait(t *testing.T, want client.ConnectionState) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-h.state:
			if s == want {
				return
			}
		case <-deadline:
			t.Fatalf("no transition to %v", want)
		}
	}
}

// TestDefaultSubscription: a newly commissioned node reads first
// (NetworkClient.ts:137-143) and then subscribes, sustained, with the
// versions the read brought as filters and the event minimum
// (:149-156, ClientNodeInteraction.ts:128); a re-subscription after the
// loss carries the refreshed filters and the event minimum past the
// highest event seen (ClientNodeInteraction.ts:148-155). The next node on
// the store bootstraps with a read carrying them (SustainedSubscription.ts:187-204).
func TestDefaultSubscription(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		st := &client.MemoryStore{}
		hl := newHookLog()
		sn := newScriptedNode(t, client.Config{ID: "peer1", Store: st, AutoSubscribe: true, NewlyCommissioned: true, Hooks: hl.hooks()})
		var mu sync.Mutex
		var observed []interaction.SubscribeRequest
		client.ObserveRequests(sn.node, func(r interaction.SubscribeRequest) {
			mu.Lock()
			observed = append(observed, r)
			mu.Unlock()
		})
		started := make(chan error, 1)
		go func() { started <- sn.node.Start(ctx) }()

		read := sn.next(t)
		rr := readRequestOf(t, read)
		if len(rr.DataVersionFilters) != 0 || len(rr.EventFilters) != 0 || len(rr.AttributeRequests) != 1 || rr.AttributeRequests[0].HasEndpoint ||
			len(rr.EventRequests) != 1 || !rr.EventRequests[0].IsUrgent || !rr.FabricFiltered {
			t.Fatalf("initial read %+v", rr)
		}
		sn.reply(t, read, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, image(5)))
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		if !sn.node.Seeded() {
			t.Fatal("not seeded after the initial read")
		}

		sub := sn.next(t)
		sr := subscribeRequestOf(t, sub)
		if !hasFilter(sr.DataVersionFilters, 1, onoff.ClusterID, 5) || !hasFilter(sr.DataVersionFilters, 0, basicinfo.ClusterID, 3) ||
			len(sr.EventFilters) != 1 || sr.EventFilters[0].EventMin != 1 || sr.KeepSubscriptions || sr.MinIntervalFloor != 0 || sr.MaxIntervalCeiling != 60 {
			t.Fatalf("default subscription %+v", sr)
		}
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 33, []im.AttributeReport{value(1, onoff.ClusterID, onoff.AttrOnOff, 6, tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, true) }))}, startUp(7)))
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 33))
		hl.wait(t, client.Connected)
		if !sn.node.SubscriptionActive() {
			t.Fatal("not active")
		}
		if v, _ := sn.node.Endpoint(1).Cluster(onoff.ClusterID).Decoded(onoff.AttrOnOff); v != true {
			t.Fatal("the priming report was not applied")
		}
		// The report's hooks run on the node's job queue, off its exchange
		// (W4-ctlim-04): the event arrives after the image changed, and
		// SubscriptionAlive after the report's own hooks, the event among
		// them (client_alive_order_parity_matterjs_test.go; matter.js
		// NetworkClient.ts:179-190 at db91886c emits subscriptionAlive once
		// the whole update is read) — the wait is for both (issue 467).
		waitUntil(t, "the priming report's event and the alive hook", func() bool {
			hl.mu.Lock()
			defer hl.mu.Unlock()
			return len(hl.events) > 0 && hl.alive > 0
		})
		// Copied under the lock and asserted after it: a Fatalf under hl.mu
		// would leave it held for the cleanup's Close, whose drain of the
		// connection states blocks on it in the hook (issue 459).
		hl.mu.Lock()
		events, seeded, alive, status := slices.Clone(hl.events), hl.seeded, hl.alive, slices.Clone(hl.status)
		hl.mu.Unlock()
		if len(events) != 1 || events[0].(basicinfo.StartUpEvent).SoftwareVersion != 3 || seeded != 1 || alive == 0 || !slices.Equal(status, []bool{true}) {
			t.Fatalf("events %v seeded %d alive %d status %v", events, seeded, alive, status)
		}
		// The delivered event is in the node's history (G-C2, issue #388).
		if h := sn.node.EventHistory(0, 0); len(h) != 1 || h[0].Number != 7 || h[0].Decoded.(basicinfo.StartUpEvent).SoftwareVersion != 3 {
			t.Fatalf("event history %+v, want StartUp 7", h)
		}
		if h := sn.node.EventHistory(8, 0); len(h) != 0 {
			t.Fatalf("event history since 8: %+v", h)
		}

		// The underlying subscription is lost: the replacement is refreshed.
		// It lasted less than the retry schedule's first interval, so the
		// replacement waits it (review II, R2-P6-fsm-2110).
		sn.reg.CloseForPeer(sn.reg.Active()[0].Peer())
		hl.wait(t, client.Reconnecting)
		again := sn.nextAdvancing(t)
		ar := subscribeRequestOf(t, again)
		if !hasFilter(ar.DataVersionFilters, 1, onoff.ClusterID, 6) || len(ar.EventFilters) != 1 || ar.EventFilters[0].EventMin != 8 {
			t.Fatalf("re-subscription %+v", ar)
		}
		sn.reply(t, again, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 34, nil))
		sn.reply(t, again, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 34))
		hl.wait(t, client.Connected)
		mu.Lock()
		seen := slices.Clone(observed)
		mu.Unlock()
		// The refreshed request keeps the default subscription's own event
		// filter; the sustained subscription raises it past the event it
		// delivered on the wire (ar above) — ClientNodeInteraction.ts:162-168,
		// SustainedSubscription.ts:379-384 (W4-ctlim-05).
		if len(seen) != 2 || len(seen[1].EventFilters) != 1 || seen[1].EventFilters[0].EventMin != 1 {
			t.Fatalf("observed requests %d", len(seen))
		}
		if err := sn.node.Close(ctx); err != nil {
			t.Fatal(err)
		}
		hl.wait(t, client.Disconnected)

		// The next node on the store: autoSubscribe persisted, a bootstrap read
		// with the cached versions and the event minimum first.
		hl2 := newHookLog()
		sn2 := newScriptedNode(t, client.Config{ID: "peer1", Store: st, Hooks: hl2.hooks()})
		if err := sn2.node.Start(ctx); err != nil {
			t.Fatal(err)
		}
		boot := sn2.next(t)
		br := readRequestOf(t, boot)
		if !hasFilter(br.DataVersionFilters, 1, onoff.ClusterID, 6) || len(br.EventFilters) != 1 || br.EventFilters[0].EventMin != 8 {
			t.Fatalf("bootstrap read %+v", br)
		}
		sn2.reply(t, boot, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, []im.AttributeReport{value(1, onoff.ClusterID, onoff.AttrOnOff, 9, tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, false) }))}))
		after := subscribeRequestOf(t, sn2.next(t))
		if !hasFilter(after.DataVersionFilters, 1, onoff.ClusterID, 9) || after.EventFilters[0].EventMin != 8 {
			t.Fatalf("subscription after the bootstrap read %+v", after)
		}
	})
}

// TestIncludeKnownVersions: a read carries the cached versions unless
// IncludeKnownVersions (ClientNodeInteraction.ts:103-108), and not when
// its fabric filter differs from the default subscription's.
func TestIncludeKnownVersions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		sn := newScriptedNode(t, client.Config{ID: "peer1"})
		wildcard := interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{{}}}
		read := func(req client.ReadRequest) im.ReadRequest {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := sn.node.Read(ctx, req)
				done <- err
			}()
			m := sn.next(t)
			rr := readRequestOf(t, m)
			sn.reply(t, m, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, image(5)))
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return rr
		}
		if rr := read(client.ReadRequest{ReadRequest: wildcard}); len(rr.DataVersionFilters) != 0 {
			t.Fatal("filters on an empty image")
		}
		if rr := read(client.ReadRequest{ReadRequest: wildcard}); !hasFilter(rr.DataVersionFilters, 1, onoff.ClusterID, 5) {
			t.Fatalf("no filters %+v", rr.DataVersionFilters)
		}
		if rr := read(client.ReadRequest{ReadRequest: wildcard, IncludeKnownVersions: true}); len(rr.DataVersionFilters) != 0 {
			t.Fatal("IncludeKnownVersions sent filters")
		}
		unfiltered := wildcard
		unfiltered.NoFabricFilter = true
		if rr := read(client.ReadRequest{ReadRequest: unfiltered}); len(rr.DataVersionFilters) != 0 {
			t.Fatal("an unfiltered read sent filters")
		}
		// Errors pass through.
		ctxDone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := sn.node.Read(ctxDone, client.ReadRequest{ReadRequest: wildcard}); err == nil {
			t.Fatal("a cancelled read succeeded")
		}
	})
}

// TestConnectionStateTable is NetworkClient.ts:223-235.
func TestConnectionStateTable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			active, session, offline, latch bool
			want                            client.ConnectionState
		}{
			{true, true, false, false, client.Connected},
			{true, true, true, true, client.Connected},
			{true, false, false, false, client.Reconnecting},
			{false, true, false, false, client.Reconnecting},
			{false, true, true, true, client.Disconnected},
			{true, false, true, false, client.Disconnected},
			{false, false, false, true, client.WaitingForDeviceDiscovery},
			{true, false, false, true, client.WaitingForDeviceDiscovery},
		} {
			if got := client.ConnectionStateFor(tc.active, tc.session, tc.offline, tc.latch); got != tc.want {
				t.Errorf("%+v: %v", tc, got)
			}
		}
	})
}

// TestWriteAndInvokeForward: Write and Invoke go to the peer
// (ClientNodeInteraction.ts:175-186, :197-210); the image is not touched.
func TestWriteAndInvokeForward(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		sn := newScriptedNode(t, client.Config{ID: "peer1"})
		path := attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)
		wrote := make(chan error, 1)
		go func() {
			_, err := sn.node.Write(ctx, []interaction.WriteRequest{{Path: path, Value: interaction.Raw(tlvNode(func(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, "x") }))}}, interaction.WriteOptions{})
			wrote <- err
		}()
		w := sn.next(t)
		if w.proto.Opcode != im.OpcodeWriteRequest {
			t.Fatalf("opcode 0x%02X", w.proto.Opcode)
		}
		sn.reply(t, w, im.InteractionModelProtocolID, im.OpcodeWriteResponse, encode(t, func(e *tlv.Encoder) {
			im.WriteResponse{Responses: []im.AttributeStatus{{Path: path, Status: im.StatusIB{Status: im.StatusSuccess}}}}.MarshalTLV(e)
		}))
		if err := <-wrote; err != nil {
			t.Fatal(err)
		}
		invoked := make(chan error, 1)
		go func() {
			_, err := sn.node.Invoke(ctx, im.ConcreteCommandPath{Endpoint: 1, Cluster: onoff.ClusterID, Command: onoff.CmdToggle}, nil, interaction.InvokeOptions{})
			invoked <- err
		}()
		inv := sn.next(t)
		if inv.proto.Opcode != im.OpcodeInvokeRequest {
			t.Fatalf("opcode 0x%02X", inv.proto.Opcode)
		}
		sn.reply(t, inv, im.InteractionModelProtocolID, im.OpcodeStatusResponse, encode(t, func(e *tlv.Encoder) { im.StatusResponse{Status: im.StatusUnsupportedCommand}.MarshalTLV(e) }))
		if err := <-invoked; err == nil {
			t.Fatal("the refused invoke succeeded")
		}
		if len(sn.node.Endpoints()) != 1 {
			t.Fatal("the image changed")
		}
	})
}

// TestSustainedHostSubscriptionKeepsEventFilters (W4-ctlim-05): a host's
// sustained subscription re-subscribes with its own event filters until it
// delivered an event itself; the node-wide event cursor does not replace
// them. Mirrors matter.js ClientNodeInteraction.ts:162-168 (refresh touches
// the version filters only) and SustainedSubscription.ts:379-384.
func TestSustainedHostSubscriptionKeepsEventFilters(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		sn := newScriptedNode(t, client.Config{ID: "peer1", Store: &client.MemoryStore{}})
		client.DeliverEvent(sn.node, interaction.EventData{Number: 41}) // the node-wide cursor at 41
		var mu sync.Mutex
		var observed []interaction.SubscribeRequest
		client.ObserveRequests(sn.node, func(r interaction.SubscribeRequest) {
			mu.Lock()
			observed = append(observed, r)
			mu.Unlock()
		})
		type result struct {
			sub *client.Subscription
			err error
		}
		done := make(chan result, 1)
		go func() {
			s, err := sn.node.Subscribe(ctx, client.SubscribeRequest{SubscribeRequest: interaction.SubscribeRequest{
				Events: []im.ConcreteEventPath{{}}, EventFilters: []im.EventMinimumNumber{{EventMin: 0}}, Sustain: true,
			}})
			done <- result{s, err}
		}()
		sub := sn.next(t)
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 61, nil))
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 61))
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		t.Cleanup(r.sub.Close)
		sn.reg.CloseForPeer(sn.reg.Active()[0].Peer())
		// The re-subscription waits on timers; their timing is not the subject.
		again := subscribeRequestOf(t, sn.nextAdvancing(t))
		if len(again.EventFilters) != 1 || again.EventFilters[0].EventMin != 0 {
			t.Fatalf("re-subscription event filters %+v, want the host's EventMin 0", again.EventFilters)
		}
	})
}

// within returns the next message the manager sends within d, skipping
// standalone acknowledgements; false when none came.
func (s *scripted) within(t *testing.T, d time.Duration) (msg, bool) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case b := <-s.conn.ch:
			hdr, hl, err := message.UnmarshalHeader(b)
			if err != nil {
				t.Fatal(err)
			}
			plain, _, err := s.peer.Decrypt(&hdr, hdr.NonceSecurityFlags(), b[hl:])
			if err != nil {
				t.Fatal(err)
			}
			proto, pl, err := message.UnmarshalProtocolHeader(plain)
			if err != nil {
				t.Fatal(err)
			}
			if proto.ProtocolID == 0 && proto.Opcode == 0x10 {
				continue
			}
			return msg{hdr: hdr, proto: proto, payload: plain[pl:]}, true
		case <-deadline:
			return msg{}, false
		}
	}
}

// quiet fails the test when the manager sends anything but a standalone
// acknowledgement within d.
func (s *scripted) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	if m, ok := s.within(t, d); ok {
		t.Fatalf("the manager sent opcode 0x%02X of protocol 0x%04X", m.proto.Opcode, m.proto.ProtocolID)
	}
}

// nextAdvancing is next for a message that waits on timers: while the
// manager stays silent, the clock moves to the earliest armed deadline and
// no further ([clocktest.Fake.AdvanceToNext]), and within lets the work
// that deadline started run until the bubble blocks. A fixed step is not
// safe: Advance also fires the timers that work arms while Advance still
// runs, so a minute's step over the sustained subscription's 15 s retry
// wait fired the replacement's MRP retransmissions and its exchange
// timeout (15.039 s) inside the same call whenever the sustain goroutine
// armed them before Advance returned — the replacement failed before the
// test's reply reached it (TestDefaultSubscription's "no transition to
// Connected"; 3 of 400 under -race with the minute's step, phase 7).
func (s *scripted) nextAdvancing(t *testing.T) msg {
	t.Helper()
	for range 600 {
		if m, ok := s.within(t, 20*time.Millisecond); ok {
			return m
		}
		s.clock.AdvanceToNext()
	}
	t.Fatal("the manager sent nothing")
	return msg{}
}

// TestStopDuringInitialReadEstablishesNothing (W4-ctlim-09): a Stop while
// a newly commissioned node's initial read runs leaves the node without a
// default subscription — the sync re-checks the node after the read, and
// a subscription that completes after the Stop closes. Mirrors matter.js
// NetworkClient.ts:113-131 and :207-221 (isCurrent after subscribe).
func TestStopDuringInitialReadEstablishesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		sn := newScriptedNode(t, client.Config{ID: "peer1", Store: &client.MemoryStore{}, AutoSubscribe: true, NewlyCommissioned: true})
		started := make(chan error, 1)
		go func() { started <- sn.node.Start(ctx) }()
		read := sn.next(t)
		readRequestOf(t, read)
		if err := sn.node.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		sn.reply(t, read, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, image(5)))
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		sn.quiet(t, 200*time.Millisecond)
		if sn.node.SubscriptionActive() || len(sn.reg.Active()) != 0 {
			t.Fatal("a default subscription on a stopped node")
		}
	})
}
