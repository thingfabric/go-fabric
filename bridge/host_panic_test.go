// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// onceBroken returns what a lamp does before its first command: a panic.
func onceBroken() func(context.Context) {
	broken := true
	return func(context.Context) {
		if broken {
			broken = false
			panic("the driver is broken")
		}
	}
}

// TestAPanicOfAGroupCommandIsNotAnswered: the host's driver panics in the command of a
// group's first member. The second member carries the command out, nobody is answered,
// the panic is counted once, and the next group command reaches both.
func TestAPanicOfAGroupCommandIsNotAnswered(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		gh := newGroupsHarness(t, 2)
		gh.bridge.AttachGroupMessaging(gh.groups)
		m := &recordingMetrics{}
		gh.bridge.AttachMetrics(m)
		lamps := gh.lampIDs()
		key := bytes.Repeat([]byte{0xA1}, 16)
		gh.provisionGroup(t, 0x01A1, key, 0x0101, "Kitchen", lamps[0], lamps[1])
		if err := gh.store.ReplaceACL(t.Context(), gh.fabric, []store.ACLEntry{
			{FabricIndex: gh.fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{0x0101}},
		}); err != nil {
			t.Fatal(err)
		}
		gh.lamps[uint16(lamps[0])].work = onceBroken()

		sender := newGroupSender(t, key)
		toggle := groupInvoke(t, 0x0006, 0x02, nil)
		gh.send(t, sender.seal(0x0101, im.OpcodeInvokeRequest, toggle))
		gh.expectSilence(t)
		if got := gh.counts(); got[uint16(lamps[0])] != 0 || got[uint16(lamps[1])] != 1 {
			t.Errorf("commands per lamp %v, want none on the broken %d and one on %d", got, lamps[0], lamps[1])
		}
		if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
			t.Errorf("%d panics counted, want 1", got)
		}
		gh.send(t, sender.seal(0x0101, im.OpcodeInvokeRequest, toggle))
		gh.expectSilence(t)
		if got := gh.counts(); got[uint16(lamps[0])] != 1 || got[uint16(lamps[1])] != 2 {
			t.Errorf("commands per lamp after the next group command %v, want 1 and 2", got)
		}
	})
}

// TestAPanicOfASuppressedCommandIsNotAnswered: a command that asks for no response and
// panics in the host's driver gets none, FAILURE included; the panic is counted once and
// the next command on the session is answered.
func TestAPanicOfASuppressedCommandIsNotAnswered(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		gh := newGroupsHarness(t, 1)
		gh.allowAll()
		m := &recordingMetrics{}
		gh.bridge.AttachMetrics(m)
		lamp := gh.lampIDs()[0]
		gh.lamps[uint16(lamp)].work = onceBroken()
		payload := encodeInvokeRequestSuppress(t, true, im.ConcreteCommandPath{Endpoint: lamp, Cluster: 0x0006, Command: 0x02})
		if op, _, ok := gh.exchange(im.OpcodeInvokeRequest, payload); ok {
			t.Errorf("answered with opcode %#x, want no answer", op)
		}
		if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
			t.Errorf("%d panics counted, want 1", got)
		}
		if _, _, status, _ := invokeResult(t, gh.invoke(lamp, 0x0006, 0x02, nil)); status != 0 {
			t.Errorf("the next command answered %#x, want SUCCESS", status)
		}
	})
}

// TestAServerThatCannotDescribeItselfFailsTheMessage: a cluster server whose
// MatterDescribe panics in the access check, before the dispatcher has the command, has
// the message answered FAILURE, or not at all when it suppresses its response.
func TestAServerThatCannotDescribeItselfFailsTheMessage(t *testing.T) {
	t.Parallel()
	for name, suppress := range map[string]bool{"answered": false, "suppressed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				gh := newGroupsHarness(t, 1)
				gh.allowAll()
				m := &recordingMetrics{}
				gh.bridge.AttachMetrics(m)
				lamp := gh.lampIDs()[0]
				gh.lamps[uint16(lamp)].undescribed.Store(true)
				payload := encodeInvokeRequestSuppress(t, suppress, im.ConcreteCommandPath{Endpoint: lamp, Cluster: 0x0006, Command: 0x02})
				gh.exchangeID++
				xid := gh.exchangeID
				_ = gh.bridge.dispatch(t.Context(), gh.sealOn(xid, im.OpcodeInvokeRequest, payload), routeOf(gh.conn.LocalAddr()))
				op, reply, ok := gh.replyOn(xid)
				switch {
				case suppress && ok:
					t.Errorf("answered with opcode %#x, want no answer", op)
				case !suppress && (!ok || op != im.OpcodeStatusResponse || !bytes.Contains(reply, []byte{0x24, 0x00, byte(contract.StatusFailure)})):
					t.Errorf("answered %t opcode %#x payload %x, want a StatusResponse of FAILURE", ok, op, reply)
				}
				if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
					t.Errorf("%d panics counted, want 1", got)
				}
				gh.lamps[uint16(lamp)].undescribed.Store(false)
				if _, _, status, _ := invokeResult(t, gh.invoke(lamp, 0x0006, 0x02, nil)); status != 0 {
					t.Errorf("the next command answered %#x, want SUCCESS", status)
				}
			})
		})
	}
}

// TestASessionHookThatPanicsRefusesTheSession: a hook that panics while it takes the
// session of a Sigma3 refused it, as one that answers an error: the step fails, the
// secret is cleared and the adapter does not read established.
func TestASessionHookThatPanicsRefusesTheSession(t *testing.T) {
	t.Parallel()
	a, s3, w := sigma3AdapterA7(t)
	a.setOnEstablished(func(sigma.Established) error { panic("the host's table") })
	var log bytes.Buffer
	m := &recordingMetrics{}
	b := newUnstartedBridge(t)
	b.AttachMetrics(m)
	b.logger = slog.New(slog.NewTextHandler(&log, nil))
	res, err := b.caseStep(a, caseAwaitSigma3, s3)
	if err == nil || res.outcome != stepRefused {
		t.Fatalf("outcome %v, err %v; want the step refused", res.outcome, err)
	}
	if a.stage == caseEstablished {
		t.Error("the adapter reads established")
	}
	zeroedA7(t, w.built)
	if got := m.counter(contract.MetricPanicsRecovered); got != 1 || !strings.Contains(log.String(), "the host's table") {
		t.Errorf("%d panics counted, want 1 and a log of it:\n%s", got, log.String())
	}
}

// claimedRecords is resumeRecords of which one claim at a time is granted.
type claimedRecords struct {
	resumeRecords
	held bool
}

func (r *claimedRecords) ClaimResumptionID([]byte) (release func(), ok bool) {
	if r.held {
		return nil, false
	}
	r.held = true
	return func() { r.held = false }, true
}

// TestAResumptionWhoseHookPanicsGivesTheClaimBack: the record a resumption presented is
// free again after the hook that takes its session panicked, so the next Sigma1 resumes.
func TestAResumptionWhoseHookPanicsGivesTheClaimBack(t *testing.T) {
	t.Parallel()
	s1, secret, rid := buildResumeSigma1(t)
	records := &claimedRecords{resumeRecords: resumeRecords{string(rid): secret}}
	a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          newCaseTestIdentity(t, 0xBBBB, 1, newCaseTestIPK(t)), Verifier: caseTestVerifier{}, SessionID: 0x2001,
		Resumption: records,
	}})
	a.setOnEstablished(func(sigma.Established) error { panic("the host's table") })
	if _, err := a.ProcessSigma1(s1); err == nil {
		t.Fatal("a resume whose hook panicked: want an error")
	}
	if records.held {
		t.Error("the record is still claimed after the hook panicked")
	}
	a.setOnEstablished(func(sigma.Established) error { return nil })
	if op, _, err := replyParts(a.ProcessSigma1(s1)); err != nil || op != mrp.SCOpcodeSigma2Resume {
		t.Fatalf("the next resume: opcode %#x, err %v; want a Sigma2_Resume", op, err)
	}
}

// TestAPanicAfterTheResponseIsNoSecondAnswer: work a command left for after its response
// panics. The controller has the one answer, the work left after it still runs, and the
// panic is logged and counted once.
func TestAPanicAfterTheResponseIsNoSecondAnswer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		gh := newGroupsHarness(t, 1)
		gh.allowAll()
		m := &recordingMetrics{}
		gh.bridge.AttachMetrics(m)
		lamp := gh.lampIDs()[0]
		ran := false
		gh.lamps[uint16(lamp)].work = func(ctx context.Context) {
			im.DeferAfterResponse(ctx, func() { panic("after the response") })
			im.DeferAfterResponse(ctx, func() { ran = true })
		}
		gh.exchangeID++
		xid := gh.exchangeID
		payload := encodeInvokeRequestSuppress(t, false, im.ConcreteCommandPath{Endpoint: lamp, Cluster: 0x0006, Command: 0x02})
		if err := gh.bridge.dispatch(t.Context(), gh.sealOn(xid, im.OpcodeInvokeRequest, payload), routeOf(gh.conn.LocalAddr())); err != nil {
			t.Errorf("dispatch: %v", err)
		}
		if op, _, ok := gh.replyOn(xid); !ok || op != im.OpcodeInvokeResponse {
			t.Errorf("answered %t with opcode %#x, want an InvokeResponse", ok, op)
		}
		if op, reply, ok := gh.replyOn(xid); ok {
			t.Errorf("a second answer, opcode %#x payload %x", op, reply)
		}
		if !ran {
			t.Error("the work left after the one that panicked did not run")
		}
		if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
			t.Errorf("%d panics counted, want 1", got)
		}
	})
}

// TestAnAnsweredRequestThatPanicsGetsNoSecondAnswer: a panic that comes once a message of
// the answer is out is counted and answered no more, whether the message went out whole
// or as a chunk; before one is out it is answered FAILURE.
func TestAnAnsweredRequestThatPanicsGetsNoSecondAnswer(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(b *Bridge, rx inbound) error{
		"nothing sent": func(*Bridge, inbound) error { return nil },
		"answered": func(b *Bridge, rx inbound) error {
			return b.replyStatus(rx, "test", contract.StatusSuccess)
		},
		"a chunk sent": func(b *Bridge, rx inbound) error {
			_, err := b.replyChunkLeg(context.Background(), "test", rx, im.OpcodeReportData).send(0, []byte{0x15, 0x18})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				gh := newGroupsHarness(t, 1)
				m := &recordingMetrics{}
				gh.bridge.AttachMetrics(m)
				rx := inbound{
					src: routeOf(gh.conn.LocalAddr()), hdr: &message.Header{SessionID: harnessLocalSessionID, MessageCounter: 7},
					proto: message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: im.OpcodeInvokeRequest, ExchangeID: 77, ProtocolID: im.InteractionModelProtocolID},
				}
				_ = gh.bridge.serveIMContained(t.Context(), rx, nil, func(rx inbound) error {
					if err := answer(gh.bridge, rx); err != nil {
						t.Error(err)
					}
					panic("the host's code")
				})
				op, reply, ok := gh.replyOn(77)
				failure := op == im.OpcodeStatusResponse && bytes.Contains(reply, []byte{0x24, 0x00, byte(contract.StatusFailure)})
				if want := name == "nothing sent"; !ok || failure != want {
					t.Errorf("first answer: %t opcode %#x payload %x; FAILURE %t, want %t", ok, op, reply, failure, want)
				}
				if op, reply, ok := gh.replyOn(77); ok {
					t.Errorf("a second answer, opcode %#x payload %x", op, reply)
				}
				if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
					t.Errorf("%d panics counted, want 1", got)
				}
			})
		})
	}
}
