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
	s.calls.Lock()
	s.calls.n++
	s.calls.Unlock()
	<-s.release
	s.n.Add(1)
	s.calls.Lock()
	s.calls.errs = append(s.calls.errs, ctx.Err())
	s.calls.Unlock()
	return nil, nil
}

func (s *stuckServer) began() int {
	s.calls.Lock()
	defer s.calls.Unlock()
	return s.calls.n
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

// TestACommandThatDoesNotReturn: a command handler that does not come back costs its
// session an order, not its life. The session's next message waits for a bounded time,
// then it is answered; what the cluster reports meanwhile reaches its subscriber; and
// when the handler returns after all, its command is answered and its change reported.
func TestACommandThatDoesNotReturn(t *testing.T) {
	t.Parallel()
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

		ctrl.request(0x801, im.OpcodeInvokeRequest, commandPayload(t, cluster))
		ctrl.request(0x802, im.OpcodeReadRequest, readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{accessControlACLPath()}}))
		synctest.Wait()
		if got := got.opcodes(0x802); len(got) != 0 {
			t.Errorf("the read behind the command was answered at once: %#x", got)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := got.opcodes(0x802); !slices.Equal(got, []uint8{im.OpcodeReportData}) {
			t.Errorf("the read behind a command that does not return was answered %#x, want its report", got)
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
		if got := got.opcodes(0x801); !slices.Equal(got, []uint8{im.OpcodeInvokeResponse}) {
			t.Errorf("the command that returned late was answered %#x, want its response", got)
		}
		select {
		case <-ctrl.reports:
		default:
			t.Error("what the command changed in the end was not reported")
		}
	})
}
