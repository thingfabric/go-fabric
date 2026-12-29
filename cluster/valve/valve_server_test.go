// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// fakeHost is the host port under test. It records what the server sent
// so a command can be shown to have reached the host rather than to have
// been absorbed by the cluster server.
type fakeHost struct {
	currentState    valvedef.ValveStateEnum
	currentKnown    bool
	targetState     valvedef.ValveStateEnum
	targetKnown     bool
	openDuration    uint32
	openKnown       bool
	remaining       uint32
	remainingKnown  bool
	defaultDuration uint32
	defaultKnown    bool

	openCalls   []valvedef.OpenRequest
	closeCalls  int
	defaultSets []*uint32

	openErr  error
	closeErr error
}

func (h *fakeHost) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) {
	return h.currentState, h.currentKnown
}

func (h *fakeHost) TargetState(context.Context) (valvedef.ValveStateEnum, bool) {
	return h.targetState, h.targetKnown
}

func (h *fakeHost) OpenDuration(context.Context) (uint32, bool) { return h.openDuration, h.openKnown }

func (h *fakeHost) RemainingDuration(context.Context) (uint32, bool) {
	return h.remaining, h.remainingKnown
}

func (h *fakeHost) DefaultOpenDuration(context.Context) (uint32, bool) {
	return h.defaultDuration, h.defaultKnown
}

func (h *fakeHost) SetDefaultOpenDuration(_ context.Context, seconds *uint32) error {
	h.defaultSets = append(h.defaultSets, seconds)
	return nil
}

func (h *fakeHost) Open(_ context.Context, req valvedef.OpenRequest) error {
	if h.openErr != nil {
		return h.openErr
	}
	h.openCalls = append(h.openCalls, req)
	return nil
}

func (h *fakeHost) Close(_ context.Context) error {
	if h.closeErr != nil {
		return h.closeErr
	}
	h.closeCalls++
	return nil
}

func fullyObservedHost() *fakeHost {
	return &fakeHost{
		currentState:    valvedef.ValveStateOpen,
		currentKnown:    true,
		targetState:     valvedef.ValveStateClosed,
		targetKnown:     true,
		openDuration:    600,
		openKnown:       true,
		remaining:       120,
		remainingKnown:  true,
		defaultDuration: 300,
		defaultKnown:    true,
	}
}

func TestServer_ClusterIdentity(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	if got := srv.MatterDescribe().ID; got != 0x0081 {
		t.Fatalf("description ID = 0x%04X, want 0x0081", got)
	}
	rev, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if rev != valvedef.Definition(versiontest.Profile()).Revision {
		t.Fatalf("ClusterRevision = %v, want %v", rev, valvedef.Definition(versiontest.Profile()).Revision)
	}
	fm, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	// No optional feature is advertised, so neither level attribute may
	// be claimed by the FeatureMap.
	if fm != uint32(0) {
		t.Fatalf("FeatureMap = %v, want 0", fm)
	}
}

// TestServer_MandatoryAttributesReadBackFromPort measures that each of
// the five conformance-M attributes carries the host's own value.
func TestServer_MandatoryAttributesReadBackFromPort(t *testing.T) {
	t.Parallel()
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))

	cases := []struct {
		name   string
		attrID datatype.AttributeID
		want   any
	}{
		{"OpenDuration", valvedef.AttrOpenDuration, uint32(600)},
		{"DefaultOpenDuration", valvedef.AttrDefaultOpenDuration, uint32(300)},
		{"RemainingDuration", valvedef.AttrRemainingDuration, uint32(120)},
		{"CurrentState", valvedef.AttrCurrentState, uint8(valvedef.ValveStateOpen)},
		{"TargetState", valvedef.AttrTargetState, uint8(valvedef.ValveStateClosed)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID)
			if !ok {
				t.Fatalf("MatterRead(0x%04X): ok=false", tc.attrID)
			}
			if got != tc.want {
				t.Fatalf("MatterRead(0x%04X) = %#v, want %#v", tc.attrID, got, tc.want)
			}
		})
	}
}

// TestServer_UnobservedAttributesReadNull pins the quality-X behaviour:
// a host that has not observed a value yields TLV null (value nil with
// ok=true), not a fabricated Closed / zero duration.
func TestServer_UnobservedAttributesReadNull(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: &fakeHost{}}))

	for _, attrID := range []datatype.AttributeID{
		valvedef.AttrOpenDuration,
		valvedef.AttrDefaultOpenDuration,
		valvedef.AttrRemainingDuration,
		valvedef.AttrCurrentState,
		valvedef.AttrTargetState,
	} {
		got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
		if !ok {
			t.Fatalf("MatterRead(0x%04X): ok=false, want ok=true with a null value", attrID)
		}
		if got != nil {
			t.Fatalf("MatterRead(0x%04X) = %#v, want nil (null)", attrID, got)
		}
	}
}

// TestServer_UnknownAttributeMatchesSiblingServers measures the unknown-
// attribute result against two sibling cluster servers rather than
// against a convention: the dispatcher turns (nil, false) into
// UnsupportedAttribute, so all three must agree on that shape.
func TestServer_UnknownAttributeMatchesSiblingServers(t *testing.T) {
	t.Parallel()
	const unknown datatype.AttributeID = 0x1234

	servers := map[string]interface {
		MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool)
	}{
		"valve":          mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()})),
		"closurecontrol": mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()})),
		"doorlock":       mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile()})),
	}
	for name, srv := range servers {
		value, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), unknown)
		if ok || value != nil {
			t.Fatalf("%s.MatterRead(0x%04X) = (%#v, %v), want (nil, false)", name, unknown, value, ok)
		}
	}
}

// TestServer_OpenReachesPort pins the point of the value-port pattern:
// Open is not answered by the cluster server, it is forwarded.
func TestServer_OpenReachesPort(t *testing.T) {
	t.Parallel()
	sixty := &spec.Nullable[uint32]{Value: 60}
	null := &spec.Nullable[uint32]{Null: true}

	cases := []struct {
		name   string
		fields any
		want   valvedef.OpenRequest
	}{
		{"no fields", nil, valvedef.OpenRequest{}},
		{
			"OpenDuration from the wire",
			map[uint8]any{0: uint64(60)},
			valvedef.OpenRequest{OpenDuration: sixty},
		},
		{
			"explicit null OpenDuration stays distinct from absence",
			map[uint8]any{0: nil},
			valvedef.OpenRequest{OpenDuration: null},
		},
		{
			"typed request from a host-side decoder",
			valvedef.OpenRequest{OpenDuration: sixty},
			valvedef.OpenRequest{OpenDuration: sixty},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := fullyObservedHost()
			srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))

			resp, err := invokeWire(context.Background(), srv, valvedef.CmdOpen, tc.fields)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if resp != nil {
				t.Fatalf("Open response = %#v, want nil (status-only command)", resp)
			}
			if len(host.openCalls) != 1 {
				t.Fatalf("host saw %d Open calls, want 1", len(host.openCalls))
			}
			got := host.openCalls[0]
			switch {
			case tc.want.OpenDuration == nil && got.OpenDuration != nil:
				t.Fatalf("OpenDuration = %+v, want absent", *got.OpenDuration)
			case tc.want.OpenDuration != nil && got.OpenDuration == nil:
				t.Fatalf("OpenDuration absent, want %+v", *tc.want.OpenDuration)
			case tc.want.OpenDuration != nil && *got.OpenDuration != *tc.want.OpenDuration:
				t.Fatalf("OpenDuration = %+v, want %+v", *got.OpenDuration, *tc.want.OpenDuration)
			}
		})
	}
}

// TestServer_CloseReachesPort is the Close half of the same claim.
func TestServer_CloseReachesPort(t *testing.T) {
	t.Parallel()
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))

	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdClose, nil); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if host.closeCalls != 1 {
		t.Fatalf("host saw %d Close calls, want 1", host.closeCalls)
	}
	if len(host.openCalls) != 0 {
		t.Fatalf("Close reached the port as %d Open call(s)", len(host.openCalls))
	}
}

// TestServer_HostRefusalIsNotSuccess covers the failure direction: a
// port that refuses must not produce a Success InvokeResult.
func TestServer_HostRefusalIsNotSuccess(t *testing.T) {
	t.Parallel()
	want := errors.New("device unreachable")

	t.Run("Open", func(t *testing.T) {
		t.Parallel()
		host := fullyObservedHost()
		host.openErr = want
		srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdOpen, nil); !errors.Is(err, want) {
			t.Fatalf("Open error = %v, want wrapped %v", err, want)
		}
	})
	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		host := fullyObservedHost()
		host.closeErr = want
		srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdClose, nil); !errors.Is(err, want) {
			t.Fatalf("Close error = %v, want wrapped %v", err, want)
		}
	})
	t.Run("no host port", func(t *testing.T) {
		t.Parallel()
		srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile()}))
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdOpen, nil); err == nil {
			t.Fatal("Open without a host port returned success")
		}
	})
}

// TestServer_OpenRejectsFieldsTheFeatureSetCannotHonour keeps a
// controller from being told a level was applied.
func TestServer_OpenRejectsFieldsTheFeatureSetCannotHonour(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields any
	}{
		{"TargetLevel needs the LVL feature", map[uint8]any{1: uint64(50)}},
		{"OpenDuration violates min 1", map[uint8]any{0: uint64(0)}},
		{"OpenDuration exceeds uint32", map[uint8]any{0: uint64(1) << 40}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := fullyObservedHost()
			srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
			_, err := invokeWire(context.Background(), srv, valvedef.CmdOpen, tc.fields)
			if err == nil {
				t.Fatal("Open accepted a request it cannot honour")
			}
			if got := statusOf(t, err); got != contract.StatusConstraintError {
				t.Fatalf("status = %v, want ConstraintError", got)
			}
			if len(host.openCalls) != 0 {
				t.Fatalf("rejected Open still reached the port %d time(s)", len(host.openCalls))
			}
		})
	}
}

func TestServer_UnknownCommand(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x07, nil)
	if err == nil {
		t.Fatal("unknown command returned success")
	}
	if !errors.Is(err, im.ErrUnsupportedCommand) {
		t.Fatalf("error = %v, want im.ErrUnsupportedCommand", err)
	}
	if got := statusOf(t, err); got != contract.StatusUnsupportedCommand {
		t.Fatalf("status = %v, want UnsupportedCommand", got)
	}
}

func TestServer_WriteDefaultOpenDurationReachesPort(t *testing.T) {
	t.Parallel()
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))

	// Unsigned TLV writes arrive as uint64.
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrDefaultOpenDuration, uint64(900)); err != nil {
		t.Fatalf("write DefaultOpenDuration: %v", err)
	}
	// A null write clears the default.
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrDefaultOpenDuration, nil); err != nil {
		t.Fatalf("write null DefaultOpenDuration: %v", err)
	}
	if len(host.defaultSets) != 2 {
		t.Fatalf("host saw %d SetDefaultOpenDuration calls, want 2", len(host.defaultSets))
	}
	if host.defaultSets[0] == nil || *host.defaultSets[0] != 900 {
		t.Fatalf("first write = %v, want 900", host.defaultSets[0])
	}
	if host.defaultSets[1] != nil {
		t.Fatalf("second write = %d, want nil (null)", *host.defaultSets[1])
	}
}

func TestServer_WriteStatuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		attrID datatype.AttributeID
		value  any
		want   contract.Status
	}{
		{"read-only OpenDuration", valvedef.AttrOpenDuration, uint64(10), contract.StatusUnsupportedWrite},
		{"read-only CurrentState", valvedef.AttrCurrentState, uint64(1), contract.StatusUnsupportedWrite},
		{"unknown attribute", 0x1234, uint64(1), contract.StatusUnsupportedAttribute},
		{"DefaultOpenDuration min 1", valvedef.AttrDefaultOpenDuration, uint64(0), contract.StatusConstraintError},
		{"DefaultOpenDuration not numeric", valvedef.AttrDefaultOpenDuration, "600", contract.StatusConstraintError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := fullyObservedHost()
			srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
			_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID, tc.value)
			if err == nil {
				t.Fatal("write was accepted")
			}
			if got := statusOf(t, err); got != tc.want {
				t.Fatalf("status = %v, want %v", got, tc.want)
			}
			if len(host.defaultSets) != 0 {
				t.Fatalf("rejected write still reached the port %d time(s)", len(host.defaultSets))
			}
		})
	}
}

func TestServer_AdvertisedSurface(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))

	wantAttrs := []datatype.AttributeID{
		valvedef.AttrOpenDuration,
		valvedef.AttrDefaultOpenDuration,
		valvedef.AttrRemainingDuration,
		valvedef.AttrCurrentState,
		valvedef.AttrTargetState,
	}
	gotAttrs := srv.MatterDescribe().Attributes
	if len(gotAttrs) != len(wantAttrs) {
		t.Fatalf("description Attributes = %v, want %v", gotAttrs, wantAttrs)
	}
	for i, want := range wantAttrs {
		if gotAttrs[i] != want {
			t.Fatalf("description Attributes[%d] = 0x%04X, want 0x%04X", i, gotAttrs[i], want)
		}
	}
	// Every advertised attribute must be answerable, or a wildcard read
	// reports UnsupportedAttribute for something the server claims.
	for _, attrID := range gotAttrs {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID); !ok {
			t.Fatalf("advertised attribute 0x%04X is not readable", attrID)
		}
	}
	gotCmds := srv.MatterDescribe().AcceptedCommands
	if len(gotCmds) != 2 || gotCmds[0] != valvedef.CmdOpen || gotCmds[1] != valvedef.CmdClose {
		t.Fatalf("description AcceptedCommands = %v, want [Open Close]", gotCmds)
	}
	if got := srv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Fatalf("description GeneratedCommands = %v, want none", got)
	}
}

func TestServer_DataVersionAdvancesOnCommand(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	before := srv.MatterDataVersion()
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdOpen, nil); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if after := srv.MatterDataVersion(); after == before {
		t.Fatalf("DataVersion stayed at %d after a successful Open", after)
	}
}

// statusOf extracts the Matter status an error carries, so a test
// asserts the code that reaches the wire rather than the message.
func statusOf(t *testing.T, err error) contract.Status {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no im.StatusCodeError", err)
	}
	return sce.MatterStatusCode()
}
