// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// stuckServer is a notifyingCounterServer whose command waits for release before it
// counts, and reports nothing by itself.
type stuckServer struct {
	notifyingCounterServer
	release chan struct{}

	calls struct {
		sync.Mutex
		n    int
		errs []error
	}
}

func (s *stuckServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	s.stay(ctx)
	return nil, nil
}

func (s *stuckServer) MatterWrite(ctx context.Context, id datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	s.stay(ctx)
	return []datatype.AttributeID{id}, nil
}

func (s *stuckServer) stay(ctx context.Context) {
	s.calls.Lock()
	s.calls.n++
	s.calls.Unlock()
	<-s.release
	s.n.Add(1)
	s.calls.Lock()
	s.calls.errs = append(s.calls.errs, ctx.Err())
	s.calls.Unlock()
}

// answers records what the controller got, by exchange.
type answers struct {
	mu  sync.Mutex
	got map[uint16][]uint8
	raw map[uint16][]byte
}

func (a *answers) opcodes(exchange uint16) []uint8 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got[exchange])
}

// answersOn records what c gets on the exchanges it opens; its reports are left to it.
func (c *fakeController) answersOn() *answers {
	a := &answers{got: map[uint16][]uint8{}, raw: map[uint16][]byte{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.secureHook = func(hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
		if proto.Initiator || proto.ProtocolID != im.InteractionModelProtocolID {
			return false
		}
		a.mu.Lock()
		a.got[uint16(proto.ExchangeID)] = append(a.got[uint16(proto.ExchangeID)], proto.Opcode)
		a.raw[uint16(proto.ExchangeID)] = slices.Clone(payload)
		a.mu.Unlock()
		return true
	}
	return a
}

// request sends one request on an exchange of its own.
func (c *fakeController) request(exchange uint16, opcode uint8, payload []byte) {
	c.sendSecure(message.ProtocolHeader{ExchangeID: datatype.ExchangeID(exchange), ProtocolID: im.InteractionModelProtocolID}, opcode, payload)
}

func commandPayload(t *testing.T, cluster datatype.ClusterID) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	im.MarshalInvokeRequestTLV(enc, versiontest.IM(), im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: im.ConcreteCommandPath{Cluster: cluster}}}}, defaultCommandFieldsWriter)
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func oneWritePayload(t *testing.T, cluster datatype.ClusterID) []byte {
	t.Helper()
	return writeRequestBytes(t, im.WriteRequest{Writes: []im.AttributeWrite{{Path: attributeOf(0, cluster, 0), Value: im.AttributeValue{Value: uint64(1)}}}})
}

// TestACallThatDoesNotReturn: a command or a write that does not come back costs its
// session an order, not its life. The session's next message waits for a bounded time,
// then it is answered; what the cluster reports meanwhile reaches its subscriber; and
// when it returns after all, it is answered and its change reported.
func TestACallThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		opcode, answer uint8
		payload        func(t *testing.T, cluster datatype.ClusterID) []byte
	}{
		"command": {im.OpcodeInvokeRequest, im.OpcodeInvokeResponse, commandPayload},
		"write":   {im.OpcodeWriteRequest, im.OpcodeWriteResponse, oneWritePayload},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testACallThatDoesNotReturn(t, c.opcode, c.answer, c.payload)
		})
	}
}

func testACallThatDoesNotReturn(t *testing.T, opcode, answer uint8, payload func(t *testing.T, cluster datatype.ClusterID) []byte) {
	t.Helper()
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		nw := newTestNet()
		ctrl := newFakeController(t, nw, fab)
		srv := &stuckServer{release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(srv.release) })
		cluster := srv.MatterDescribe().ID
		dev := startResumeDeviceWith(t, nw, newMemSubscriptionStore(), []store.ACLEntry{{FabricIndex: resumeFabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}, []contract.ClusterServer{srv}, nil)
		t.Cleanup(release)
		ctrl.setBridge(dev.addr(t))
		subscribeOverCASEWith(t, dev, ctrl, im.SubscribeRequest{
			KeepSubscriptions: true, MaxIntervalCeiling: 120,
			AttributeRequests: []im.ConcreteAttributePath{attributeOf(0, cluster, 0)},
		})
		got := ctrl.answersOn()

		ctrl.request(0x801, opcode, payload(t, cluster))
		ctrl.request(0x802, im.OpcodeReadRequest, readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}}))
		synctest.Wait()
		if got := got.opcodes(0x802); len(got) != 0 {
			t.Errorf("the read behind the command was answered at once: %#x", got)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := got.opcodes(0x802); !slices.Equal(got, []uint8{im.OpcodeReportData}) {
			t.Errorf("the read behind a call that does not return was answered %#x, want its report", got)
		}
		ctrl.drainReports()
		srv.n.Add(1)
		srv.fire(contract.OriginHostSet)
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case <-ctrl.reports:
		default:
			t.Error("a change the host set while the command runs was not reported")
		}

		release()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := got.opcodes(0x801); !slices.Equal(got, []uint8{answer}) {
			t.Errorf("the call that returned late was answered %#x, want its response", got)
		}
		select {
		case <-ctrl.reports:
		default:
			t.Error("what the call changed in the end was not reported")
		}
	})
}
