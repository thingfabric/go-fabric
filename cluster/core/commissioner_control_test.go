// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2026 Project CHIP Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	commctrldef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
)

type approverFunc func(context.Context, CommissioningApprovalRequest) (bool, error)

func (f approverFunc) Approve(ctx context.Context, r CommissioningApprovalRequest) (bool, error) {
	return f(ctx, r)
}

type reverseCommissionerFunc func(context.Context, ReverseCommissioning) error

func (f reverseCommissionerFunc) CommissionNode(ctx context.Context, rc ReverseCommissioning) error {
	return f(ctx, rc)
}

// ccEvents records the CommissioningRequestResult events.
type ccEvents struct {
	mu  sync.Mutex
	got []commctrldef.CommissioningRequestResultEvent
	eps []datatype.EndpointNumber
	ch  chan struct{}
}

func newCCEvents() *ccEvents { return &ccEvents{ch: make(chan struct{}, 16)} }

func (e *ccEvents) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, eventID datatype.EventID, data any, _ contract.EventPriority) {
	if clusterID != commctrldef.ClusterID || eventID != commctrldef.EventCommissioningRequestResult {
		return
	}
	e.mu.Lock()
	e.got = append(e.got, data.(commctrldef.CommissioningRequestResultEvent))
	e.eps = append(e.eps, endpoint)
	e.mu.Unlock()
	e.ch <- struct{}{}
}

func (e *ccEvents) next(t *testing.T) commctrldef.CommissioningRequestResultEvent {
	t.Helper()
	select {
	case <-e.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no CommissioningRequestResult")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.got[len(e.got)-1]
}

// ccHarness is a server whose approver answers from a channel and whose
// commissioner records what it was asked.
type ccHarness struct {
	c         *CommissionerControl
	events    *ccEvents
	decisions chan bool
	approved  chan CommissioningApprovalRequest
	commissed chan ReverseCommissioning
}

func newCCHarness(t *testing.T, edit func(*CommissionerControlConfig)) *ccHarness {
	t.Helper()
	h := &ccHarness{events: newCCEvents(), decisions: make(chan bool, 4), approved: make(chan CommissioningApprovalRequest, 4), commissed: make(chan ReverseCommissioning, 4)}
	cfg := CommissionerControlConfig{
		Version: versiontest.Profile(),
		Approver: approverFunc(func(ctx context.Context, r CommissioningApprovalRequest) (bool, error) {
			h.approved <- r
			select {
			case d := <-h.decisions:
				return d, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}),
		Commissioner: reverseCommissionerFunc(func(_ context.Context, rc ReverseCommissioning) error {
			h.commissed <- rc
			return nil
		}),
	}
	if edit != nil {
		edit(&cfg)
	}
	c, err := NewCommissionerControl(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.SetMatterEventEmitter(h.events)
	c.SetEndpoint(1)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	h.c = c
	return h
}

// caseCtx is a request over CASE from nodeID on fabric 1.
func caseCtx(nodeID datatype.NodeID) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: nodeID, FabricFiltered: true})
}

func (h *ccHarness) request(ctx context.Context, id uint64) error {
	label := "Test Ecosystem"
	_, err := h.c.MatterInvoke(ctx, commctrldef.CmdRequestCommissioningApproval,
		commctrldef.RequestCommissioningApprovalRequest{RequestId: id, VendorId: 0xFFF1, ProductId: 0x8001, Label: &label})
	return err
}

func (h *ccHarness) commission(ctx context.Context, id uint64, timeout uint16) (any, error) {
	return h.c.MatterInvoke(ctx, commctrldef.CmdCommissionNode, &commctrldef.CommissionNodeRequest{RequestId: id, ResponseTimeoutSeconds: timeout})
}

const (
	goodRequest uint64          = 0x1234567887654321
	badRequest  uint64          = 0x1234567887654322
	clientNode  datatype.NodeID = 112233
)

// TestCommissionerControlCASEOnly: both commands over PASE, a group or a
// session without a subject are UNSUPPORTED_ACCESS (CommissionerControlCluster.cpp:141-148,
// CommissionerControlCluster.cpp:196-201; TC_CCTRL_2_2.py steps 7-8).
func TestCommissionerControlCASEOnly(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, nil)
	for name, ctx := range map[string]context.Context{
		"PASE": contract.WithSubject(caseCtx(clientNode), func() contract.Subject {
			s := contract.SubjectOf(caseCtx(clientNode))
			s.AuthMode = datatype.AuthModePASE
			return s
		}()),
		"group": contract.WithSubject(caseCtx(clientNode), func() contract.Subject {
			s := contract.SubjectOf(caseCtx(clientNode))
			s.AuthMode = datatype.AuthModeGroup
			s.Group = contract.GroupSubject{GroupID: 7}
			return s
		}()),
		"no subject": contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}),
	} {
		if err := h.request(ctx, goodRequest); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("%s RequestCommissioningApproval: %v", name, err)
		}
		if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("%s CommissionNode: %v", name, err)
		}
	}
	// ResponseTimeoutSeconds is checked before the session (CommissionerControlCluster.cpp:189-201).
	for _, timeout := range []uint16{29, 121} {
		if _, err := h.commission(contract.WithSubject(caseCtx(clientNode), func() contract.Subject {
			s := contract.SubjectOf(caseCtx(clientNode))
			s.AuthMode = datatype.AuthModePASE
			return s
		}()), goodRequest, timeout); statusOf(err) != contract.StatusConstraintError {
			t.Errorf("timeout %d: %v", timeout, err)
		}
	}
	if _, err := h.c.MatterInvoke(caseCtx(clientNode), commctrldef.CmdCommissionNode, "nope"); statusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("bad payload: %v", err)
	}
	if _, err := h.c.MatterInvoke(caseCtx(clientNode), commctrldef.CmdRequestCommissioningApproval, (*commctrldef.RequestCommissioningApprovalRequest)(nil)); statusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("nil payload: %v", err)
	}
}

// TestCommissionerControlApproved: the request is answered SUCCESS at
// once, the approver asked with the request, the client's node id and the
// fabric; its approval is a SUCCESS event on the server's endpoint
// (examples/fabric-sync/bridge/CommissionerControlDelegate.cpp:79-83).
// CommissionNode then refuses an unknown request id, another
// client and another fabric with FAILURE and keeps the request
// (CommissionerControlDelegate.cpp:139-145, TC_CCTRL_2_2.py step 14), and with the right id answers
// the window: a 97-byte verifier of the passcode the commissioner gets,
// 1000 iterations, a 32-byte salt, a 12-bit discriminator, 300 s
// (CommissionerControlDelegate.cpp:154-175); the commissioner runs after it and the state resets
// (CommissionerControlDelegate.cpp:200-201), so a new request is taken.
func TestCommissionerControlApproved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newCCHarness(t, nil)
		ctx := caseCtx(clientNode)
		if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusFailure {
			t.Fatalf("CommissionNode before a request: %v", err)
		}
		if err := h.request(ctx, goodRequest); err != nil {
			t.Fatalf("RequestCommissioningApproval: %v", err)
		}
		asked := <-h.approved
		if asked.RequestID != goodRequest || asked.ClientNodeID != clientNode || asked.FabricIndex != 1 || asked.VendorID != 0xFFF1 ||
			asked.ProductID != 0x8001 || asked.Label == nil || *asked.Label != "Test Ecosystem" {
			t.Fatalf("approver asked %+v", asked)
		}
		// Open: another request is refused (CommissionerControlDelegate.cpp:77).
		if err := h.request(caseCtx(clientNode+1), goodRequest+1); statusOf(err) != contract.StatusFailure {
			t.Fatalf("a second request while one is open: %v", err)
		}
		// Not yet approved.
		if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusFailure {
			t.Fatalf("CommissionNode before the approval: %v", err)
		}
		h.decisions <- true
		ev := h.events.next(t)
		if ev.RequestId != goodRequest || ev.ClientNodeId != clientNode || ev.FabricIndex != 1 || ev.StatusCode != contract.StatusSuccess || h.events.eps[0] != 1 {
			t.Fatalf("event %+v on %v", ev, h.events.eps)
		}

		for name, try := range map[string]func() error{
			"unknown request id": func() error { _, err := h.commission(ctx, badRequest, 30); return err },
			"another client":     func() error { _, err := h.commission(caseCtx(clientNode+1), goodRequest, 30); return err },
			"another fabric": func() error {
				_, err := h.commission(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: clientNode, FabricFiltered: true}), goodRequest, 30)
				return err
			},
		} {
			if err := try(); statusOf(err) != contract.StatusFailure {
				t.Errorf("%s: %v", name, err)
			}
		}

		resp, err := h.commission(ctx, goodRequest, 45)
		if err != nil {
			t.Fatalf("CommissionNode: %v", err)
		}
		win, ok := resp.(commctrldef.ReverseOpenCommissioningWindowResponse)
		if !ok {
			t.Fatalf("response %T", resp)
		}
		if len(win.PakePasscodeVerifier) != 97 || win.Iterations != 1000 || len(win.Salt) != 32 || win.Discriminator > 0x0FFF || win.CommissioningTimeout != 300 {
			t.Fatalf("window %+v", win)
		}
		rc := <-h.commissed
		if rc.Request.RequestID != goodRequest || rc.Discriminator != win.Discriminator || !bytes.Equal(rc.Salt, win.Salt) ||
			rc.Iterations != win.Iterations || rc.ResponseTimeout != 45*time.Second || rc.CommissioningTimeout != 300*time.Second || !setup.IsValidSetupPIN(rc.Passcode) {
			t.Fatalf("commissioner asked %+v", rc)
		}
		// The verifier is the passcode's.
		vc, err := spake2.NewVerifierContext(rc.Passcode, rc.Salt, int(rc.Iterations))
		if err != nil {
			t.Fatal(err)
		}
		l, _ := vc.L.Bytes()
		if !bytes.Equal(win.PakePasscodeVerifier, append(vc.W0.FillBytes(make([]byte, 32)), l...)) {
			t.Fatal("the verifier is not the passcode's")
		}
		// The state resets after the commissioner: a new request is taken; the
		// used one is gone.
		synctest.Wait() // the commissioner's goroutine has finished with the request
		if err := h.request(ctx, goodRequest+2); err != nil {
			t.Fatalf("the state did not reset: %v", err)
		}
		if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusFailure {
			t.Fatalf("a used request: %v", err)
		}
	})
}

// TestCommissionerControlDenied: a denial and an approver error are
// FAILURE results; the request is gone.
func TestCommissionerControlDenied(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, nil)
	ctx := caseCtx(clientNode)
	if err := h.request(ctx, goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	h.decisions <- false
	if ev := h.events.next(t); ev.StatusCode != contract.StatusFailure || ev.RequestId != goodRequest {
		t.Fatalf("denied: %+v", ev)
	}
	if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusFailure {
		t.Fatalf("CommissionNode after a denial: %v", err)
	}

	failing := newCCHarness(t, func(c *CommissionerControlConfig) {
		c.Approver = approverFunc(func(context.Context, CommissioningApprovalRequest) (bool, error) { return true, errors.New("no user") })
	})
	if err := failing.request(ctx, goodRequest); err != nil {
		t.Fatal(err)
	}
	if ev := failing.events.next(t); ev.StatusCode != contract.StatusFailure {
		t.Fatalf("approver error: %+v", ev)
	}

	panicking := newCCHarness(t, func(c *CommissionerControlConfig) {
		c.Approver = approverFunc(func(context.Context, CommissioningApprovalRequest) (bool, error) { panic("approver") })
	})
	if err := panicking.request(ctx, goodRequest); err != nil {
		t.Fatal(err)
	}
	if ev := panicking.events.next(t); ev.StatusCode != contract.StatusFailure {
		t.Fatalf("approver panic: %+v", ev)
	}
}

// TestCommissionerControlTimeout: an approver that does not decide within
// ApprovalTimeout is a TIMEOUT result.
func TestCommissionerControlTimeout(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, func(c *CommissionerControlConfig) { c.ApprovalTimeout = 30 * time.Millisecond })
	if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
		t.Fatal(err)
	}
	if ev := h.events.next(t); ev.StatusCode != contract.StatusTimeout {
		t.Fatalf("timed out: %+v", ev)
	}
	if _, err := h.commission(caseCtx(clientNode), goodRequest, 30); statusOf(err) != contract.StatusFailure {
		t.Fatalf("CommissionNode after a timeout: %v", err)
	}
}

// TestCommissionerControlExpired: an approved request past
// ApprovalValidity is FAILURE and dropped.
func TestCommissionerControlExpired(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC))
	h := newCCHarness(t, func(c *CommissionerControlConfig) {
		c.ApprovalValidity = time.Minute
		c.Clock = clk
	})
	ctx := caseCtx(clientNode)
	if err := h.request(ctx, goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	h.decisions <- true
	h.events.next(t)
	clk.Advance(2 * time.Minute)
	if _, err := h.commission(ctx, goodRequest, 30); statusOf(err) != contract.StatusFailure {
		t.Fatalf("expired: %v", err)
	}
	// Dropped: a new request is taken.
	if err := h.request(ctx, goodRequest+1); err != nil {
		t.Fatalf("after the expiry: %v", err)
	}
}

// TestCommissionerControlSlotIsBounded: with a config that states no lengths, a
// request nobody decides and an approval nobody uses each free the node's one
// slot for another client, of another fabric, once the default is over; with
// NoApprovalLimit they hold it.
func TestCommissionerControlSlotIsBounded(t *testing.T) {
	t.Parallel()
	other := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 445566, FabricFiltered: true})
	for name, edit := range map[string]func(*CommissionerControlConfig){
		"default": nil,
		"no limit": func(c *CommissionerControlConfig) {
			c.ApprovalTimeout, c.ApprovalValidity = NoApprovalLimit, NoApprovalLimit
		},
	} {
		for _, approved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/approved=%v", name, approved), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					h := newCCHarness(t, edit)
					if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
						t.Fatal(err)
					}
					limit := DefaultApprovalTimeout
					if approved {
						h.decisions <- true
						limit = DefaultApprovalValidity
					}
					synctest.Wait()
					time.Sleep(limit - time.Nanosecond)
					synctest.Wait()
					if err := h.request(other, goodRequest+1); statusOf(err) != contract.StatusFailure {
						t.Fatalf("another client within %v: %v, want the slot held", limit, err)
					}
					time.Sleep(2 * time.Nanosecond)
					synctest.Wait()
					err := h.request(other, goodRequest+1)
					if edit == nil && err != nil {
						t.Errorf("another client after %v: %v", limit, err)
					}
					if edit != nil && statusOf(err) != contract.StatusFailure {
						t.Errorf("another client after %v: %v, want the slot held", limit, err)
					}
				})
			})
		}
	}
}

// TestCommissionerControlClose: Close cancels an open approval without a
// result and refuses what follows.
func TestCommissionerControlClose(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, nil)
	if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	if err := h.c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.events.ch:
		t.Fatal("a result after Close")
	default:
	}
	if err := h.request(caseCtx(clientNode), goodRequest); statusOf(err) != contract.StatusFailure {
		t.Fatalf("after Close: %v", err)
	}
}

// TestCommissionerControlCloseBounded: a ReverseCommissioner that ignores
// its cancelled context holds Close only until Close's own context ends
// (ADR 0026 principle 5); a later Close, once the call returned, waits it
// out.
func TestCommissionerControlCloseBounded(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{})
	h := newCCHarness(t, func(c *CommissionerControlConfig) {
		c.Commissioner = reverseCommissionerFunc(func(context.Context, ReverseCommissioning) error {
			close(started)
			<-release
			return nil
		})
	})
	if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	h.decisions <- true
	h.events.next(t)
	if _, err := h.commission(caseCtx(clientNode), goodRequest, 30); err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.c.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close with the commissioning held: %v, want the deadline", err)
	}
	close(release)
	if err := h.c.Close(context.Background()); err != nil {
		t.Fatalf("Close after the commissioning returned: %v", err)
	}
}

// TestCommissionerControlRandFailure: a window that cannot be minted is
// FAILURE.
func TestCommissionerControlRandFailure(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, func(c *CommissionerControlConfig) { c.Rand = bytes.NewReader(nil) })
	if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	h.decisions <- true
	h.events.next(t)
	if _, err := h.commission(caseCtx(clientNode), goodRequest, 30); statusOf(err) != contract.StatusFailure {
		t.Fatalf("no randomness: %v", err)
	}
}

// TestCommissionerControlPasscodeIsDrawn: the window's passcode is a drawn
// one, not a random number reduced into the range, which would favour the
// low passcodes.
func TestCommissionerControlPasscodeIsDrawn(t *testing.T) {
	t.Parallel()
	h := newCCHarness(t, func(c *CommissionerControlConfig) {
		random := make([]byte, commissionerControlSaltLength+10)                      // the salt, two candidates, the discriminator
		binary.BigEndian.PutUint32(random[commissionerControlSaltLength:], 100000005) // past the range
		binary.BigEndian.PutUint32(random[commissionerControlSaltLength+4:], 20202021)
		c.Rand = bytes.NewReader(random)
	})
	if err := h.request(caseCtx(clientNode), goodRequest); err != nil {
		t.Fatal(err)
	}
	<-h.approved
	h.decisions <- true
	h.events.next(t)
	if _, err := h.commission(caseCtx(clientNode), goodRequest, 30); err != nil {
		t.Fatal(err)
	}
	if rc := <-h.commissed; rc.Passcode != 20202021 {
		t.Errorf("passcode %d, want the second candidate", rc.Passcode)
	}
}

// TestCommissioningApprovalRequestMatches: IdIsPresent
// (SetUpCodePairer.cpp:695-698) and the vendorID and productID checks
// (SetUpCodePairer.cpp:715-729) — a vendor or product id absent on either side does not filter.
func TestCommissioningApprovalRequestMatches(t *testing.T) {
	t.Parallel()
	r := CommissioningApprovalRequest{VendorID: 0xFFF1, ProductID: 0x8001}
	for _, tc := range []struct {
		vid  datatype.VendorID
		pid  uint16
		want bool
	}{
		{0xFFF1, 0x8001, true},
		{0, 0, true},
		{0xFFF1, 0, true},
		{0, 0x8001, true},
		{0x6006, 0x8001, false},
		{0xFFF1, 0x8002, false},
	} {
		if got := r.Matches(tc.vid, tc.pid); got != tc.want {
			t.Errorf("Matches(%#x, %#x) = %v", tc.vid, tc.pid, got)
		}
	}
	if !(CommissioningApprovalRequest{}).Matches(0x6006, 1) {
		t.Error("a request without ids filtered")
	}
}

// TestCommissionerControlDropsTheRequestOfAGoneFabric: with its fabric the
// open request goes, whatever step it is at: a running approval or
// commissioning is cancelled, nothing is reported, and the server takes the
// next request. Another fabric's drop changes nothing.
func TestCommissionerControlDropsTheRequestOfAGoneFabric(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"approving", "approved", "commissioning"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			cancelled := make(chan struct{})
			h := newCCHarness(t, func(cfg *CommissionerControlConfig) {
				cfg.Commissioner = reverseCommissionerFunc(func(ctx context.Context, _ ReverseCommissioning) error {
					<-ctx.Done()
					close(cancelled)
					return ctx.Err()
				})
			})
			ctx := caseCtx(clientNode)
			if err := h.request(ctx, goodRequest); err != nil {
				t.Fatal(err)
			}
			<-h.approved
			if step != "approving" {
				h.decisions <- true
				h.events.next(t)
			}
			if step == "commissioning" {
				if _, err := h.commission(ctx, goodRequest, 30); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.c.MatterDropFabric(t.Context(), 2); err != nil || !slices.Equal(h.c.MatterHeldFabrics(), []datatype.FabricIndex{1}) {
				t.Fatalf("after another fabric's drop: held %v, %v", h.c.MatterHeldFabrics(), err)
			}
			if err := h.c.MatterDropFabric(t.Context(), 1); err != nil || len(h.c.MatterHeldFabrics()) != 0 {
				t.Fatalf("after the drop: held %v, %v", h.c.MatterHeldFabrics(), err)
			}
			if step == "commissioning" {
				<-cancelled
			}
			if _, err := h.commission(ctx, goodRequest, 30); err == nil {
				t.Error("CommissionNode for the dropped request succeeded")
			}
			if err := h.request(ctx, badRequest); err != nil {
				t.Fatalf("the next request: %v", err)
			}
			<-h.approved
			h.decisions <- false
			h.decisions <- false // the cancelled approval may have taken the first
			if ev := h.events.next(t); ev.RequestId != badRequest {
				t.Errorf("event of request %#x, want the next request's alone", ev.RequestId)
			}
		})
	}
}
