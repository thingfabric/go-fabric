// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/observe"
)

// theHostsDriver is what the log's stack has to name.
func theHostsDriver() { panic("the driver is broken") }

// brokenServer is a cluster server every call of which panics while broken is set.
type brokenServer struct {
	id     datatype.ClusterID
	broken bool
	// returns: a broken write or command answers the panic as its error, as the
	// module's servers do after they undid their own change.
	returns bool
}

func (s *brokenServer) call() {
	if s.broken {
		theHostsDriver()
	}
}

func (s *brokenServer) change() error {
	if s.returns {
		if err := observe.Caught(func() error { s.call(); return nil }); err != nil {
			return fmt.Errorf("the change: %w", err)
		}
		return nil
	}
	s.call()
	return nil
}

func (s *brokenServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: s.id, Attributes: []datatype.AttributeID{0}, AcceptedCommands: []datatype.CommandID{1}}
}

func (s *brokenServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	s.call()
	return []uint8{1}, true
}

func (s *brokenServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, s.change()
}

func (s *brokenServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, s.change()
}

// brokenSource serves one brokenServer.
type brokenSource struct{ srv *brokenServer }

func (brokenSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s brokenSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

// TestAPanicFailsOneElement: a cluster server that panics answers FAILURE for the
// command, the write or the read it panicked in, and the other endpoints of the same
// message are served. Each panic is counted and logged with its place and the stack of
// the code that raised it.
func TestAPanicFailsOneElement(t *testing.T) {
	t.Parallel()
	for name, returns := range map[string]bool{"raised": false, "returned as an error": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testAPanicFailsOneElement(t, returns)
		})
	}
}

func testAPanicFailsOneElement(t *testing.T, returns bool) {
	t.Helper()
	const cluster = datatype.ClusterID(0xFFF1_FC30)
	var log bytes.Buffer
	endpoints := make([]*Endpoint, 2)
	for i := range endpoints {
		endpoints[i] = makeEndpointFull(uint16(2 + i)) //nolint:gosec // two
		endpoints[i].Source = brokenSource{srv: &brokenServer{id: cluster, broken: i == 0, returns: returns}}
		endpoints[i].log = slog.New(slog.NewTextHandler(&log, nil))
	}
	d := NewTopologyDispatcher(makeTopology(endpoints...))
	panics := 0
	d.OnPanicRecovered(func() { panics++ })
	view := d.ForRequest()
	ctx, subject := t.Context(), contract.InternalSubject()
	attribute := func(ep datatype.EndpointNumber) im.ConcreteAttributePath { return concreteAttrPath(ep, cluster, 0) }
	every := attribute(0)
	every.Endpoint, every.HasEndpoint = 0, false
	appended := attribute(2)
	appended.ListAppend = true
	for name, tc := range map[string]struct {
		call func() []contract.Status
		want []contract.Status
	}{
		"invoke": {func() (out []contract.Status) {
			for ep := datatype.EndpointNumber(2); ep < 4; ep++ {
				out = append(out, view.Invoke(ctx, subject, im.ConcreteCommandPath{Endpoint: ep, Cluster: cluster, Command: 1}, nil).Status)
			}
			return out
		}, []contract.Status{contract.StatusFailure, contract.StatusSuccess}},
		"write": {func() (out []contract.Status) {
			for _, r := range view.Write(ctx, subject, every, im.AttributeValue{Value: []uint8{2}}) {
				out = append(out, r.Status)
			}
			return out
		}, []contract.Status{contract.StatusFailure, contract.StatusSuccess}},
		"write of a list's entry": {func() []contract.Status {
			return []contract.Status{view.Write(ctx, subject, appended, im.AttributeValue{Value: uint8(2)})[0].Status}
		}, []contract.Status{contract.StatusFailure}},
		"read": {func() (out []contract.Status) {
			for ep := datatype.EndpointNumber(2); ep < 4; ep++ {
				out = append(out, view.Read(ctx, subject, attribute(ep))[0].Status)
			}
			return out
		}, []contract.Status{contract.StatusFailure, contract.StatusSuccess}},
	} {
		log.Reset()
		panics = 0
		got := tc.call()
		if len(got) != len(tc.want) {
			t.Fatalf("%s: answered %v, want %v", name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: answered %v, want %v", name, got, tc.want)
			}
		}
		if panics != 1 {
			t.Errorf("%s: %d panics counted, want 1", name, panics)
		}
		for _, part := range []string{"matter.endpoint.panic", "endpoint=2", "the driver is broken", "theHostsDriver"} {
			if !strings.Contains(log.String(), part) {
				t.Errorf("%s: the log has no %q:\n%s", name, part, log.String())
			}
		}
	}
}
