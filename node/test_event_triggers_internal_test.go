// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package node

import (
	"context"
	"errors"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// triggerServer is a cluster server that takes the triggers in codes and
// records every one it is offered.
type triggerServer struct {
	contract.ClusterServer
	name  string
	codes map[uint64]bool
	seen  *[]string
}

func (triggerServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: 0xFFF1_FC02}
}

func (s triggerServer) HandleTestEventTrigger(_ context.Context, trigger uint64) error {
	*s.seen = append(*s.seen, s.name)
	if s.codes[trigger&^contract.TestEventTriggerEndpointMask] {
		return nil
	}
	return contract.ErrUnknownTestEventTrigger
}

// plainServer is a cluster server without test event triggers.
type plainServer struct{ contract.ClusterServer }

func (plainServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: 0xFFF1_FC01}
}

// TestNodeTestEventTriggersDispatch: the node offers a trigger to the
// topology's servers, endpoint by endpoint, then to the host's handlers,
// and stops at the first that takes it (TestEventTriggerDelegate.h:75-88
// at 043d5633); endpoint bits restrict it to that endpoint's servers; code
// 0 reaches no handler; when none takes it, the last error answers.
func TestNodeTestEventTriggersDispatch(t *testing.T) {
	t.Parallel()
	var seen []string
	srv := func(name string, codes ...uint64) triggerServer {
		m := map[uint64]bool{}
		for _, c := range codes {
			m[c] = true
		}
		return triggerServer{name: name, codes: m, seen: &seen}
	}
	ep := func(id uint16, servers ...contract.ClusterServer) *endpoint.Endpoint {
		e := &endpoint.Endpoint{Version: versiontest.Profile(), ID: datatype.EndpointNumber(id)}
		e.PublishClusterServers(servers)
		return e
	}
	// Out of number order, with a nil entry: the dispatcher sorts and
	// skips it.
	topo := &endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{
		ep(0, plainServer{}),
		ep(5, srv("ep5", 0x10, 0x20)),
		nil,
		ep(3, plainServer{}, srv("ep3", 0x10)),
	}}
	hostErr := errors.New("the last host handler's own error")
	host := triggerServer{name: "host", codes: map[uint64]bool{0x30: true}, seen: &seen}
	last := hostFunc(func(context.Context, uint64) error { seen = append(seen, "last"); return hostErr })
	d := nodeTestEventTriggers{topology: func() *endpoint.Topology { return topo }, host: []contract.TestEventTriggerHandler{host, last}}
	ctx := context.Background()

	cases := []struct {
		name    string
		trigger uint64
		want    []string
		err     error
	}{
		{"the first endpoint in number order takes it", 0x10, []string{"ep3"}, nil},
		{"a later endpoint takes what an earlier refuses", 0x20, []string{"ep3", "ep5"}, nil},
		{"endpoint bits restrict it to that endpoint", 0x0000_0005_0000_0010, []string{"ep5"}, nil},
		{"endpoint bits of an endpoint without the trigger reach the host", 0x0000_0003_0000_0020, []string{"ep3", "host", "last"}, hostErr},
		{"the host's handlers follow the servers", 0x30, []string{"ep3", "ep5", "host"}, nil},
		{"code 0 reaches no handler", 0, nil, contract.ErrUnknownTestEventTrigger},
		{"code 0 with endpoint bits reaches no handler", 0x0000_0003_0000_0000, nil, contract.ErrUnknownTestEventTrigger},
	}
	for _, c := range cases {
		seen = nil
		err := d.HandleTestEventTrigger(ctx, c.trigger)
		if c.err == nil && err != nil || c.err != nil && !errors.Is(err, c.err) {
			t.Errorf("%s: err %v, want %v", c.name, err, c.err)
		}
		if len(seen) != len(c.want) {
			t.Errorf("%s: offered to %v, want %v", c.name, seen, c.want)
			continue
		}
		for i := range seen {
			if seen[i] != c.want[i] {
				t.Errorf("%s: offered to %v, want %v", c.name, seen, c.want)
				break
			}
		}
	}

	// With no host handler, the last server's error answers.
	d.host = nil
	if err := d.HandleTestEventTrigger(ctx, 0x40); !errors.Is(err, contract.ErrUnknownTestEventTrigger) {
		t.Errorf("unknown trigger: %v", err)
	}
	// Without a topology only the host's handlers are asked.
	d = nodeTestEventTriggers{topology: func() *endpoint.Topology { return nil }, host: []contract.TestEventTriggerHandler{host}}
	if err := d.HandleTestEventTrigger(ctx, 0x30); err != nil {
		t.Errorf("no topology: %v", err)
	}
}

// hostFunc is a function as a [contract.TestEventTriggerHandler].
type hostFunc func(context.Context, uint64) error

func (f hostFunc) HandleTestEventTrigger(ctx context.Context, trigger uint64) error {
	return f(ctx, trigger)
}

// TestDGGEN23 ports TC-DGGEN-2.3 (Test_TC_DGGEN_2_3.yaml at 043d5633)
// onto the root GeneralDiagnostics with the node's dispatcher behind it,
// a host handler that takes every trigger: step 3 (:65-77), the right key
// and EventTrigger 0, answers INVALID_COMMAND; steps 4 (:80-91) and 5
// (:94-105), a key of 16 and of 8 zero bytes, answer CONSTRAINT_ERROR.
func TestDGGEN23(t *testing.T) {
	t.Parallel()
	key := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	g, err := mattercore.NewGeneralDiagnostics(mattercore.GeneralDiagnosticsConfig{
		Version:       versiontest.Profile(),
		BootReason:    gendiagdef.BootReasonPowerOnReboot,
		TestEnableKey: key,
		TestEventTriggers: nodeTestEventTriggers{
			topology: func() *endpoint.Topology { return nil },
			host:     []contract.TestEventTriggerHandler{hostFunc(func(context.Context, uint64) error { return nil })},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	status := func(key []byte, trigger uint64) contract.Status {
		t.Helper()
		_, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.CmdTestEventTrigger,
			gendiagdef.TestEventTriggerRequest{EnableKey: key, EventTrigger: trigger})
		if err == nil {
			return contract.StatusSuccess
		}
		var sc interface{ MatterStatusCode() contract.Status }
		if !errors.As(err, &sc) {
			t.Fatalf("error %v is not a status", err)
		}
		return sc.MatterStatusCode()
	}
	if s := status(key, 0); s != contract.StatusInvalidCommand {
		t.Errorf("step 3, EventTrigger 0: %v, want INVALID_COMMAND", s)
	}
	if s := status(make([]byte, 16), 0x1); s != contract.StatusConstraintError {
		t.Errorf("step 4, 16 zero bytes: %v, want CONSTRAINT_ERROR", s)
	}
	if s := status(make([]byte, 8), 0x1); s != contract.StatusConstraintError {
		t.Errorf("step 5, 8 zero bytes: %v, want CONSTRAINT_ERROR", s)
	}
	if s := status(key, 0x1); s != contract.StatusSuccess {
		t.Errorf("the right key and a taken trigger: %v", s)
	}
}
