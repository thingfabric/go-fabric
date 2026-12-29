// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// secretField is a command field's value: no line may show it.
const secretField = "marker-field"

// debugLog is a slog destination a test reads back.
type debugLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *debugLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *debugLog) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func debugLogger(b *debugLog) *slog.Logger {
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// linesOf are the lines of event in log, without what precedes msg=.
func linesOf(log, event string) []string {
	var out []string
	for l := range strings.SplitSeq(log, "\n") {
		if _, rest, ok := strings.Cut(l, "msg="+event+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func wantLines(t *testing.T, log, event string, want ...string) {
	t.Helper()
	got := linesOf(log, event)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n%s\nwant\n%s", event, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestInvokeIsLogged: an invoke and its answer name the same peer, session and
// exchange, the answer its status, whether it comes as an InvokeResponse or as
// a StatusResponse; the command's fields are in no line.
func TestInvokeIsLogged(t *testing.T) {
	t.Parallel()
	path := im.ConcreteCommandPath{Endpoint: 1, Cluster: groups.ClusterID, Command: groups.CmdAddGroup}
	for name, tc := range map[string]struct {
		opcode uint8
		answer func(t *testing.T) []byte
		status string
	}{
		"an InvokeResponse": {im.OpcodeInvokeResponse, func(t *testing.T) []byte {
			t.Helper()
			return invokeResponse(t, false, im.InvokeResponseEntry{Path: path, IsStatus: true, Status: im.StatusIB{Status: contract.StatusConstraintError}})
		}, "endpoint=1 cluster=4 command=0 status=" + contract.StatusConstraintError.String()},
		"a StatusResponse": {im.OpcodeStatusResponse, func(t *testing.T) []byte {
			t.Helper()
			return statusResponse(t, contract.StatusBusy)
		}, "status=" + contract.StatusBusy.String()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, log := newScripted(t), &debugLog{}
			c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Logger: debugLogger(log)})
			done := invokeAsync(c, path, groups.AddGroupRequest{GroupId: 1, GroupName: secretField}, interaction.InvokeOptions{})
			req := s.next(t)
			s.reply(t, req, im.InteractionModelProtocolID, tc.opcode, tc.answer(t))
			if r := await(t, done); r.err == nil {
				t.Fatal("the refused invoke succeeded")
			}
			exchange := fmt.Sprintf("fabric_index=1 node_id=%d session_id=%d exchange_id=%d ", 0x2222, 0x0101, req.proto.ExchangeID)
			wantLines(t, log.String(), "matter.controller.interaction.invoke", exchange+"endpoint=1 cluster=4 command=0")
			wantLines(t, log.String(), "matter.controller.interaction.invoke_response", exchange+tc.status)
			if strings.Contains(log.String(), secretField) {
				t.Errorf("a command field is in the log:\n%s", log)
			}
		})
	}
}

// refusingDispatcher answers every command ConstraintError.
type refusingDispatcher struct{ fakeDispatcher }

// Version implements [im.Dispatcher].
func (*refusingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (*refusingDispatcher) Invoke(_ context.Context, _ contract.Subject, p im.ConcreteCommandPath, _ any) im.InvokeResult {
	return im.InvokeResult{Path: p, Status: contract.StatusConstraintError}
}

// TestServedInvokeIsLogged: a served invoke and the status of each command name
// the peer, the session, the exchange and the request's message counter; an
// invoke refused as a whole states its one status, and a suppressed answer is
// logged all the same. The command's fields are in no line.
func TestServedInvokeIsLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, log := newScripted(t), &debugLog{}
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock, Logger: debugLogger(log)})
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: &refusingDispatcher{}})
		add := func(suppress, timed bool) []byte {
			req := im.InvokeRequest{SuppressResponse: suppress, TimedRequest: timed, Invokes: []im.CommandInvocation{{
				Path:   im.ConcreteCommandPath{Endpoint: 1, Cluster: groups.ClusterID, Command: groups.CmdAddGroup},
				Fields: groups.AddGroupRequest{GroupId: 1, GroupName: secretField},
			}}}
			return encode(t, func(e *tlv.Encoder) { im.MarshalInvokeRequestTLV(e, versiontest.IM(), req, wire.CommandFieldsWriter) })
		}
		request := func(exchange int) string {
			return fmt.Sprintf("fabric_index=1 node_id=%d session_id=%d exchange_id=%d message_id=%d ", 0x2222, 0x0101, exchange, s.sent)
		}
		s.push(t, 0x7001, im.OpcodeInvokeRequest, add(false, false))
		answered := request(0x7001)
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeInvokeResponse))
		s.push(t, 0x7002, im.OpcodeInvokeRequest, add(true, false))
		suppressed := request(0x7002)
		synctest.Wait()
		s.push(t, 0x7003, im.OpcodeInvokeRequest, add(false, true))
		mismatched := request(0x7003)
		s.ackPushed(t, expectStatus(t, s, contract.StatusTimedRequestMismatch))
		synctest.Wait()

		const command = "endpoint=1 cluster=4 command=0"
		refused := command + " status=" + contract.StatusConstraintError.String()
		wantLines(t, log.String(), "matter.controller.interaction.server.invoke", answered+command, suppressed+command, mismatched+command)
		wantLines(t, log.String(), "matter.controller.interaction.server.invoke_response", answered+refused, suppressed+refused,
			mismatched+"status="+contract.StatusTimedRequestMismatch.String())
		if strings.Contains(log.String(), secretField) {
			t.Errorf("a command field is in the log:\n%s", log)
		}
	})
}
