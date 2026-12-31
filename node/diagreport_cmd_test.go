// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package node_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/transport/mrp"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	admincommdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// The device side's command report: each Invoke and Write with its status and the
// layer that created it, the handler's run, the payload's summary, and whether the
// target attribute took the implied value.

// hostSink is an OnOff host port the test steers.
type hostSink struct {
	mu sync.Mutex
	fn func(ctx context.Context, on bool) error
}

func (s *hostSink) SetOnOff(ctx context.Context, on bool) error {
	s.mu.Lock()
	fn := s.fn
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, on)
}

func (s *hostSink) set(fn func(ctx context.Context, on bool) error) {
	s.mu.Lock()
	s.fn = fn
	s.mu.Unlock()
}

// lampPair is a commissioned pair whose bridged endpoint "lamp" serves an
// OnOff server over sink.
func lampPair(t *testing.T) (*fabrictest.Site, *fabrictest.Pair, *onoff.Server, *hostSink, datatype.EndpointNumber) {
	t.Helper()
	return lampPairWith(t, fabrictest.ControllerOptions{})
}

// lampPairWith is lampPair with the controller configured by ctrl.
func lampPairWith(t *testing.T, ctrl fabrictest.ControllerOptions) (*fabrictest.Site, *fabrictest.Pair, *onoff.Server, *hostSink, datatype.EndpointNumber) {
	t.Helper()
	sink := &hostSink{}
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	site := quietSite(t)
	p := site.CommissionedPair(fabrictest.PairOptions{Controller: ctrl, Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("lamp", device.OnOffLightID, srv)},
	}})
	ep, ok := p.Device.EndpointOf("lamp")
	if !ok {
		t.Fatal("the lamp has no endpoint")
	}
	return site, p, srv, sink, ep
}

func onCmd() spec.CustomRequest {
	return spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: datatype.CommandID(uint32(onoffdef.CmdOn))}
}

// lastEntry is the newest entry of ep's on-demand report.
func lastEntry(t *testing.T, p *fabrictest.Pair, ep datatype.EndpointNumber) (*diagreport.Report, diagreport.CommandEntry) {
	t.Helper()
	r, err := p.Device.Node().DiagnoseCommand(parityCtx(t), ep, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Command.Entries) == 0 {
		t.Fatalf("endpoint %d: no entries", ep)
	}
	return r, r.Command.Entries[len(r.Command.Entries)-1]
}

func wantCode(t *testing.T, r *diagreport.Report, want diagreport.Code) {
	t.Helper()
	if r.Diagnosis.Code != want {
		raw, _ := json.MarshalIndent(r.Command, "", " ")
		t.Fatalf("code %q, want %q; evidence %q\n%s", r.Diagnosis.Code, want, r.Diagnosis.Evidence, raw)
	}
}

// TestNodeCommandOrigins drives one request per origin through the real
// stack and holds each entry to the layer that created its status: the
// same FAILURE is the host's error or a status the host chose, BUSY the
// host's, CONSTRAINT_ERROR the payload's validation, a missing cluster
// the path, an untimed timed command the timed gate, a viewer's command
// the access check.
func TestNodeCommandOrigins(t *testing.T) {
	_, p, _, sink, ep := lampPair(t)
	ctx := parityCtx(t)

	sink.set(func(context.Context, bool) error { return errors.New("radio link down") })
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	r, e := lastEntry(t, p, ep)
	if e.Origin != diagreport.OriginHost || !e.HostError || e.Status != uint8(contract.StatusFailure) || !strings.Contains(e.Text, "radio link down") {
		t.Fatalf("untyped host error: %+v", e)
	}
	wantCode(t, r, diagreport.CodeHostError)

	sink.set(func(context.Context, bool) error {
		return contract.StatusError{Status: contract.StatusBusy, Message: "queue full"}
	})
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	r, e = lastEntry(t, p, ep)
	if e.Origin != diagreport.OriginHost || e.HostError || e.Status != uint8(contract.StatusBusy) {
		t.Fatalf("host status: %+v", e)
	}
	wantCode(t, r, diagreport.CodeHostRefused)
	sink.set(nil)

	// StartUpOnOff 7 is outside its enum.
	path := attrPath(ep, onoffdef.ClusterID, onoffdef.AttrStartUpOnOff)
	_ = fabrictest.Write(ctx, p, path, spec.Uint8(7))
	r, e = lastEntry(t, p, ep)
	if e.Op != "write" || e.Status != uint8(contract.StatusConstraintError) || e.Origin != diagreport.OriginValidation {
		t.Fatalf("constraint: %+v", e)
	}
	wantCode(t, r, diagreport.CodeConstraintRefused)

	_, _ = fabrictest.Invoke(ctx, p, ep, spec.CustomRequest{Cluster: 0x0008, Command: 0})
	r, e = lastEntry(t, p, ep)
	if e.Status != uint8(contract.StatusUnsupportedCluster) || e.Origin != diagreport.OriginPath {
		t.Fatalf("path: %+v", e)
	}
	wantCode(t, r, diagreport.CodePathUnknown)

	_, _ = fabrictest.InvokeUntimed(ctx, p, 0, admincommdef.RevokeCommissioningRequest{})
	r, e = lastEntry(t, p, 0)
	if e.Status != uint8(contract.StatusNeedsTimedInteraction) || e.Origin != diagreport.OriginTimed {
		t.Fatalf("timed: %+v", e)
	}
	wantCode(t, r, diagreport.CodeTimedRequired)

	if err := p.Grant(ctx, datatype.PrivilegeView); err != nil {
		t.Fatal(err)
	}
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	r, e = lastEntry(t, p, ep)
	if e.Status != uint8(contract.StatusUnsupportedAccess) || e.Origin != diagreport.OriginACL {
		t.Fatalf("acl: %+v", e)
	}
	wantCode(t, r, diagreport.CodeACLDenied)
}

// TestNodeCommandHostFailureCutsWithSection: a host's refusal cuts the
// endpoint's report on its own, with the host's section.
func TestNodeCommandHostFailureCutsWithSection(t *testing.T) {
	site, p, _, sink, ep := lampPair(t)
	ctx := parityCtx(t)
	n := p.Device.Node()
	stop := n.AddDiagnosticSection(diagreport.KindCommand, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{{Title: "host", Text: "lamp driver refused: bulb offline"}}
	})
	defer stop()
	sink.set(func(context.Context, bool) error {
		return contract.StatusError{Status: contract.StatusFailure, Message: "bulb offline"}
	})
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	var got *diagreport.Report
	if err := site.Eventually(ctx, "the host-failure report", func() bool {
		for _, s := range n.DiagnosticReports(diagreport.KindCommand) {
			if r, ok := n.DiagnosticReport(s.ID); ok && r.Command != nil && r.Command.Trigger == diagreport.TriggerHostFailure {
				got = r
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, got, diagreport.CodeHostRefused)
	if len(got.Sections) != 1 || got.Sections[0].Title != "host" {
		t.Fatalf("sections %+v, want the host's", got.Sections)
	}
}

// TestNodeCommandHostSlow: a handler slower than the controller's budget
// is host-slow, though it succeeded.
func TestNodeCommandHostSlow(t *testing.T) {
	site, p, _, sink, ep := lampPair(t)
	ctx := parityCtx(t)
	sink.set(func(context.Context, bool) error {
		site.Fake().Advance(20 * time.Second)
		return nil
	})
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	r, e := lastEntry(t, p, ep)
	if time.Duration(e.HandlerMS)*time.Millisecond < 20*time.Second || r.Command.BudgetMS <= 0 || e.HandlerMS <= r.Command.BudgetMS {
		t.Fatalf("handler %d ms, budget %d ms", e.HandlerMS, r.Command.BudgetMS)
	}
	wantCode(t, r, diagreport.CodeHostSlow)
}

// TestNodeCommandAcceptedThenReverted: the host accepts On and the
// device's state goes back within the window: reverted. A later On the
// device keeps is applied, which the same record holds apart.
func TestNodeCommandAcceptedThenReverted(t *testing.T) {
	site, p, srv, _, ep := lampPair(t)
	ctx := parityCtx(t)
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the change seen", func() bool {
		_, e := lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Changed || e.Target != nil && e.Target.Applied != diagreport.AppliedPending
	}); err != nil {
		t.Fatal(err)
	}
	_ = p.Device.Act(func(*node.Node) error { srv.Set(context.Background(), false); return nil })
	var r *diagreport.Report
	if err := site.Eventually(ctx, "the verdict", func() bool {
		var e diagreport.CommandEntry
		r, e = lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Applied != diagreport.AppliedPending
	}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r, diagreport.CodeAcceptedThenReverted)
	if tg := r.Command.Entries[len(r.Command.Entries)-1].Target; tg.Before != "false" || tg.Expect != "true" || tg.After != "false" {
		t.Fatalf("target %+v", tg)
	}

	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the second verdict", func() bool {
		_, e := lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Applied == diagreport.AppliedYes
	}); err != nil {
		t.Fatal(err)
	}
}

// TestNodeCommandAcceptedNotApplied: a command whose target attribute
// never moves is "not applied" once the window ends. OnOff's server
// stores the value its host consents to, so no real host port leaves it
// unmoved: the interaction is handed to the recorder as the bridge hands
// it, and the recorder reads the real attribute.
func TestNodeCommandAcceptedNotApplied(t *testing.T) {
	site, p, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	n := p.Device.Node()
	node.CommandSignal(n, pairsignal.Event{
		Kind: pairsignal.Interaction, Op: pairsignal.OpInvoke, Endpoint: uint16(ep), Cluster: uint32(onoffdef.ClusterID), Element: uint32(onoffdef.CmdOn),
		FabricIndex: uint8(fabricIndexOf(t, p)), PeerNodeID: uint64(p.Controller.Fabric().RootNodeID),
		Target: &pairsignal.Target{Cluster: uint32(onoffdef.ClusterID), Attribute: uint32(onoffdef.AttrOnOff), Before: "false", Expect: "true"},
	})
	var r *diagreport.Report
	if err := site.Eventually(ctx, "the verdict", func() bool {
		var e diagreport.CommandEntry
		r, e = lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Applied != diagreport.AppliedPending
	}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r, diagreport.CodeAcceptedNotApplied)
}

// TestNodeCommandSecretsAndTwoFabrics: a DoorLock PinCode (isSecret) is in
// neither variant — not in the JSON, the Markdown, the evidence or the
// findings — and each entry carries the fabric of its own controller.
func TestNodeCommandSecretsAndTwoFabrics(t *testing.T) {
	site, p, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	if err := p.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	cb := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001})
	b, err := cb.Commission(ctx, p.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pin := []byte("135792")
	_, _ = fabrictest.Invoke(ctx, b, ep, spec.CustomRequest{Cluster: doorlockdef.ClusterID, Command: doorlockdef.CmdLockDoor, Fields: doorlockdef.LockDoorRequest{PinCode: &pin}})
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	r, err := p.Device.Node().DiagnoseCommand(ctx, ep, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	ai, bi := fabricIndexOf(t, p), fabricIndexOf(t, b)
	var lock, on *diagreport.CommandEntry
	for i := range r.Command.Entries {
		switch e := &r.Command.Entries[i]; e.Cluster {
		case uint32(doorlockdef.ClusterID):
			lock = e
		case uint32(onoffdef.ClusterID):
			on = e
		}
	}
	if lock == nil || on == nil {
		t.Fatalf("entries %+v", r.Command.Entries)
	}
	if lock.FabricIndex != uint8(bi) || on.FabricIndex != uint8(ai) || ai == bi {
		t.Fatalf("lock on fabric %d (want %d), on on fabric %d (want %d)", lock.FabricIndex, bi, on.FabricIndex, ai)
	}
	if lock.Request == nil || len(lock.Request.Fields) != 1 || lock.Request.Fields[0] != "PinCode" || lock.Request.Size == 0 || lock.Request.Hash == "" {
		t.Fatalf("lock payload %+v", lock.Request)
	}
	leaks := []string{string(pin), hex.EncodeToString(pin), base64.StdEncoding.EncodeToString(pin)}
	for _, v := range []*diagreport.Report{r, r.Public()} {
		raw, _ := json.Marshal(v)
		parts := []string{string(raw), v.Markdown(v.Variant), strings.Join(v.Diagnosis.Evidence, " ")}
		for _, f := range v.Findings {
			parts = append(parts, f.Diagnosis.Evidence...)
		}
		text := strings.Join(parts, " ")
		for _, s := range leaks {
			if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
				t.Errorf("%s variant holds the PIN as %q", v.Variant, s)
			}
		}
	}
	pub := r.Public()
	for _, e := range pub.Command.Entries {
		if e.Subject != "" && !strings.HasPrefix(e.Subject, "node-") {
			t.Errorf("public subject %q", e.Subject)
		}
		if e.Request != nil && e.Request.Value != "" {
			t.Errorf("public payload value %q", e.Request.Value)
		}
	}
}

// countedLabels is a UserLabel server whose LabelList reads as a flag, which
// the command recorder watches as it does any scalar, and whose changes state
// the list.
type countedLabels struct{ *specserver.Server }

func (s countedLabels) MatterRead(ctx context.Context, id datatype.AttributeID) (any, bool) {
	if id == userlabeldef.AttrLabelList {
		return false, true
	}
	return s.Server.MatterRead(ctx, id)
}

// TestNodeCommandReportHasNoValueOfAChange: the recorder listens to the
// changes of a watched attribute and reads the attribute itself; what a
// change states is in neither variant of the report. UserLabel is wired by its
// report view, which carries no values, so the node's observer hears the names
// alone here whatever the bridge does; that the bridge takes the values off a
// change view's change is bridge's TestTheHookHearsNoValues.
func TestNodeCommandReportHasNoValueOfAChange(t *testing.T) {
	labels, err := core.NewUserLabel(core.UserLabelConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	site := quietSite(t)
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("lamp", device.OnOffLightID, countedLabels{labels})},
	}})
	ep, ok := p.Device.EndpointOf("lamp")
	if !ok {
		t.Fatal("the lamp has no endpoint")
	}
	var (
		mu    sync.Mutex
		heard []contract.Change
	)
	defer p.Device.Node().Observe(node.Observers{OnAttributeChanged: func(_ context.Context, c node.AttributeChange) {
		if c.Cluster == userlabeldef.ClusterID {
			mu.Lock()
			heard = append(heard, c.Change)
			mu.Unlock()
		}
	}})()
	const secret = "s3cret-room"
	stated := false
	defer labels.OnAttributeChange(func(_ context.Context, c contract.Change) { _, stated = c.Value(userlabeldef.AttrLabelList) })()
	node.CommandSignal(p.Device.Node(), pairsignal.Event{
		Kind: pairsignal.Interaction, Op: pairsignal.OpWrite, Endpoint: uint16(ep), Cluster: uint32(userlabeldef.ClusterID), Element: uint32(userlabeldef.AttrLabelList),
		FabricIndex: uint8(fabricIndexOf(t, p)), PeerNodeID: uint64(p.Controller.Fabric().RootNodeID),
		Target: &pairsignal.Target{Cluster: uint32(userlabeldef.ClusterID), Attribute: uint32(userlabeldef.AttrLabelList), Before: "false", Expect: "true"},
	})
	if _, e := lastEntry(t, p, ep); e.Target == nil {
		t.Fatal("the attribute is not watched")
	}
	list := []userlabeldef.LabelStruct{{Label: "room", Value: secret}}
	if err := labels.SetAttributes(t.Context(), userlabeldef.Patch{LabelList: &list}); err != nil {
		t.Fatal(err)
	}
	r, e := lastEntry(t, p, ep)
	if e.Target.Applied != diagreport.AppliedReverted {
		t.Fatalf("the recorder heard no change: %+v", e.Target)
	}
	if !stated {
		t.Fatal("the change states no value: the test proves nothing")
	}
	for _, v := range []*diagreport.Report{r, r.Public()} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw)+v.Markdown(v.Variant), secret) {
			t.Errorf("the %s variant holds a value of the change", v.Variant)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(heard) != 1 || len(heard[0].Attributes) != 1 || heard[0].Values != nil {
		t.Errorf("the observer heard %s, want one change of one attribute without values", paritytest.Show(heard...))
	}
}

// TestNodeCommandOnThenOff: On and then Off within the window is normal
// use — the On's watch ends applied when the Off arrives (it had
// changed), not reverted, and no host-failure report is cut. A target
// that never moved before a newer request on it is superseded.
func TestNodeCommandOnThenOff(t *testing.T) {
	site, p, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	n := p.Device.Node()
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	off := spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: datatype.CommandID(uint32(onoffdef.CmdOff))}
	if _, err := fabrictest.Invoke(ctx, p, ep, off); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the Off's verdict", func() bool {
		_, e := lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Applied != diagreport.AppliedPending
	}); err != nil {
		t.Fatal(err)
	}
	r, err := n.DiagnoseCommand(ctx, ep, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Command.Entries) != 2 {
		t.Fatalf("entries %+v", r.Command.Entries)
	}
	if on := r.Command.Entries[0].Target; on == nil || on.Applied != diagreport.AppliedYes {
		t.Fatalf("the On's target %+v, want applied", on)
	}
	if r.Diagnosis.Code != "" {
		t.Fatalf("diagnosis %+v, want none", r.Diagnosis)
	}
	for _, s := range n.DiagnosticReports(diagreport.KindCommand) {
		if got, ok := n.DiagnosticReport(s.ID); ok && got.Command != nil && got.Command.Trigger == diagreport.TriggerHostFailure {
			t.Fatalf("a host-failure report was cut on normal use: %+v", got.Diagnosis)
		}
	}

	// The server keeps Off; an On whose value never arrived, then another
	// request on the attribute: superseded.
	fab, peer := uint8(fabricIndexOf(t, p)), uint64(p.Controller.Fabric().RootNodeID)
	target := func(before, expect string) *pairsignal.Target {
		return &pairsignal.Target{Cluster: uint32(onoffdef.ClusterID), Attribute: uint32(onoffdef.AttrOnOff), Before: before, Expect: expect}
	}
	signal := func(cmd uint32, tg *pairsignal.Target) {
		node.CommandSignal(n, pairsignal.Event{
			Kind: pairsignal.Interaction, Op: pairsignal.OpInvoke, Endpoint: uint16(ep), Cluster: uint32(onoffdef.ClusterID), Element: cmd,
			FabricIndex: fab, PeerNodeID: peer, Target: tg,
		})
	}
	signal(uint32(onoffdef.CmdOn), target("false", "true"))
	if got := node.CommandWatches(ctx, n); got != 1 {
		t.Fatalf("watches %d, want the On's", got)
	}
	signal(uint32(onoffdef.CmdOff), target("false", "false"))
	if got := node.CommandWatches(ctx, n); got != 0 {
		t.Fatalf("watches %d after the Off, want none", got)
	}
	r, err = n.DiagnoseCommand(ctx, ep, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if on := r.Command.Entries[len(r.Command.Entries)-2].Target; on == nil || on.Applied != diagreport.AppliedSuperseded {
		t.Fatalf("the unmoved On's target %+v, want superseded", on)
	}
}

// TestNodeCommandQuickRevert: a change and its revert that both happen
// before the recorder reads the attribute are still a revert: the
// server's change report says it moved.
func TestNodeCommandQuickRevert(t *testing.T) {
	site, p, srv, _, ep := lampPair(t)
	ctx := parityCtx(t)
	n := p.Device.Node()
	node.CommandSignal(n, pairsignal.Event{
		Kind: pairsignal.Interaction, Op: pairsignal.OpInvoke, Endpoint: uint16(ep), Cluster: uint32(onoffdef.ClusterID), Element: uint32(onoffdef.CmdOn),
		FabricIndex: uint8(fabricIndexOf(t, p)), PeerNodeID: uint64(p.Controller.Fabric().RootNodeID),
		Target: &pairsignal.Target{Cluster: uint32(onoffdef.ClusterID), Attribute: uint32(onoffdef.AttrOnOff), Before: "false", Expect: "true"},
	})
	if got := node.CommandWatches(ctx, n); got != 1 {
		t.Fatalf("watches %d", got)
	}
	_ = p.Device.Act(func(*node.Node) error {
		srv.Set(context.Background(), true)
		srv.Set(context.Background(), false)
		return nil
	})
	var r *diagreport.Report
	if err := site.Eventually(ctx, "the verdict", func() bool {
		var e diagreport.CommandEntry
		r, e = lastEntry(t, p, ep)
		return e.Target != nil && e.Target.Applied != diagreport.AppliedPending
	}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r, diagreport.CodeAcceptedThenReverted)
}

// TestNodeCommandWatchesEnd: a watch ends when its endpoint is removed —
// its ring goes with it — and when the node stops; a removed fabric's
// entries leave with it.
func TestNodeCommandWatchesEnd(t *testing.T) {
	_, p, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	n := p.Device.Node()
	fab := uint8(fabricIndexOf(t, p))
	watch := func() {
		node.CommandSignal(n, pairsignal.Event{
			Kind: pairsignal.Interaction, Op: pairsignal.OpInvoke, Endpoint: uint16(ep), Cluster: uint32(onoffdef.ClusterID), Element: uint32(onoffdef.CmdOn),
			FabricIndex: fab, PeerNodeID: uint64(p.Controller.Fabric().RootNodeID),
			Target: &pairsignal.Target{Cluster: uint32(onoffdef.ClusterID), Attribute: uint32(onoffdef.AttrOnOff), Before: "false", Expect: "true"},
		})
	}
	watch()
	if got := node.CommandWatches(ctx, n); got != 1 {
		t.Fatalf("watches %d", got)
	}
	if err := p.Device.Act(func(n *node.Node) error {
		return n.Aggregator().Remove(context.Background(), endpoint.StringKey("lamp"))
	}); err != nil {
		t.Fatal(err)
	}
	if got := node.CommandWatches(ctx, n); got != 0 {
		t.Fatalf("watches %d after the endpoint's removal", got)
	}
	if _, err := n.DiagnoseCommand(ctx, ep, time.Time{}); !errors.Is(err, node.ErrUnknownEndpoint) {
		t.Fatalf("a removed endpoint's report: %v, want ErrUnknownEndpoint", err)
	}

	_, p2, _, _, ep2 := lampPair(t)
	n2 := p2.Device.Node()
	node.CommandSignal(n2, pairsignal.Event{
		Kind: pairsignal.Interaction, Op: pairsignal.OpInvoke, Endpoint: uint16(ep2), Cluster: uint32(onoffdef.ClusterID), Element: uint32(onoffdef.CmdOn),
		FabricIndex: uint8(fabricIndexOf(t, p2)), Target: &pairsignal.Target{Cluster: uint32(onoffdef.ClusterID), Attribute: uint32(onoffdef.AttrOnOff), Before: "false", Expect: "true"},
	})
	if got := node.CommandWatches(ctx, n2); got != 1 {
		t.Fatalf("watches %d", got)
	}
	if err := n2.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if got := node.CommandWatches(ctx, n2); got != 0 {
		t.Fatalf("watches %d after Stop", got)
	}
	if _, err := (&node.Node{}).DiagnoseCommand(ctx, ep2, time.Time{}); !errors.Is(err, diagreport.ErrNoRecorder) {
		t.Fatalf("a node New did not build: %v, want ErrNoRecorder", err)
	}
}

// TestNodeCommandFabricRemoved: the entries of a removed fabric leave
// the record, so a fabric later given the same index inherits none.
func TestNodeCommandFabricRemoved(t *testing.T) {
	site, p, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	if err := p.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	cb := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001})
	b, err := cb.Commission(ctx, p.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	// Fabric B's command still waits on the recorder's queue when the
	// fabric is removed: its entry must not outlive the removal.
	release := node.HoldCommandQueue(p.Device.Node())
	defer release()
	if _, err := fabrictest.Invoke(ctx, b, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	bi := fabricIndexOf(t, b)
	if err := p.Device.Act(func(n *node.Node) error { return n.RemoveFabric(context.Background(), bi) }); err != nil {
		t.Fatal(err)
	}
	release()
	r, err := p.Device.Node().DiagnoseCommand(ctx, ep, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range r.Command.Entries {
		if e.FabricIndex == uint8(bi) {
			t.Fatalf("an entry of the removed fabric stayed: %+v", e)
		}
	}
	if len(r.Command.Entries) != 1 {
		t.Fatalf("entries %+v, want fabric A's", r.Command.Entries)
	}
}

// TestNodeCommandBudgetFollowsTheController: the budget's receipt leg is
// at the active interval the controller stated for the session, so a
// handler slower than the budget at the default intervals but faster
// than this controller's is not host-slow; the ack leg is at the node's
// advertised idle interval.
func TestNodeCommandBudgetFollowsTheController(t *testing.T) {
	const active = 5 * time.Second
	site, p, _, sink, ep := lampPairWith(t, fabrictest.ControllerOptions{Sessions: &controller.SessionIntervals{Active: active}})
	ctx := parityCtx(t)
	n := p.Device.Node()
	short, long := node.CommandBudget(n, mrp.SessionActiveIntervalDefault), node.CommandBudget(n, active)
	if long <= short {
		t.Fatalf("budgets %v, %v", short, long)
	}
	// Just past the default budget, not midway to long: long models a
	// chip controller's round trip (cmdRecorder.budget), but this
	// module's own controller gives up after its response wait
	// (exchange.MaxPeerResponseTime). A handler past that wait
	// fails the Invoke, and the entry may not be recorded yet when the
	// report is read.
	handler := short + time.Second
	sink.set(func(context.Context, bool) error {
		site.Fake().Advance(handler)
		return nil
	})
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatalf("invoke (handler %v): %v", handler, err)
	}
	r, e := lastEntry(t, p, ep)
	if r.Command.BudgetMS != long.Milliseconds() || time.Duration(e.HandlerMS)*time.Millisecond < short {
		t.Fatalf("budget %d ms (want %d), handler %d ms", r.Command.BudgetMS, long.Milliseconds(), e.HandlerMS)
	}
	if d := diagreport.Classify(r); d.Code == diagreport.CodeHostSlow {
		t.Fatalf("host-slow within this controller's budget: %+v", d)
	}
}
