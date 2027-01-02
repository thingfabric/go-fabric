// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// settleRig is a dispatcher over one covering whose first listener blocks on the
// change of OperationalStatus until release is closed.
type settleRig struct {
	srv     *cover.WindowCoveringServer
	d       *TopologyDispatcher
	release chan struct{}
	told    []datatype.AttributeID
	calls   uint16 // each request asks for another value
}

func newSettleRig(t *testing.T) *settleRig {
	t.Helper()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	r := &settleRig{srv: srv, release: make(chan struct{})}
	// A listener that blocks is left behind after a second; three in a row hold a
	// change up for longer than a request waits.
	for range 2 {
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if _, blocked := c.Value(wcdef.AttrOperationalStatus); blocked {
				<-r.release
			}
		})
	}
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if _, blocked := c.Value(wcdef.AttrOperationalStatus); blocked {
			<-r.release
		}
		r.told = append(r.told, c.Attributes...)
	})
	r.d = NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{
		{Version: versiontest.Profile(), ID: 0},
		{Version: versiontest.Profile(), ID: 1, DeviceType: 0x0202, FriendlyName: "C", SourceKey: StringKey("c"), Source: deviceTypeSource{dt: 0x0202, servers: []contract.ClusterServer{srv}}},
	}})
	r.d.SetACLLister(UnenforcedACL{})
	return r
}

var settlePeer = contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 1}

func (r *settleRig) next() uint16 {
	r.calls++
	return r.calls
}

// ways are the dispatcher's two entries for a command and the one for a write.
func (r *settleRig) ways() map[string]func(ctx context.Context, subject contract.Subject) contract.Status {
	return map[string]func(ctx context.Context, subject contract.Subject) contract.Status{
		"Invoke": func(ctx context.Context, subject contract.Subject) contract.Status {
			path := im.ConcreteCommandPath{Endpoint: 1, Cluster: wcdef.ClusterID, Command: wcdef.CmdGoToLiftPercentage}
			return r.d.Invoke(contract.WithSubject(ctx, subject), subject, path, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 1000 * r.next()}).Status
		},
		"InvokeAuthorized": func(ctx context.Context, subject contract.Subject) contract.Status {
			path := im.WildcardCommandPath{Cluster: wcdef.ClusterID, Command: wcdef.CmdGoToLiftPercentage}
			res := r.d.InvokeAuthorized(contract.WithSubject(ctx, subject), subject, path, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 1000 * r.next()},
				func(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) contract.Status {
					return contract.StatusSuccess
				})
			if len(res) != 1 {
				return contract.StatusFailure
			}
			return res[0].Status
		},
		"Write": func(ctx context.Context, subject contract.Subject) contract.Status {
			path := im.ConcreteAttributePath{Endpoint: 1, Cluster: wcdef.ClusterID, Attribute: wcdef.AttrMode, HasEndpoint: true, HasCluster: true, HasAttribute: true}
			res := r.d.Write(contract.WithSubject(ctx, subject), subject, path, im.AttributeValue{Value: uint64(r.next() % 2)})
			if len(res) != 1 {
				return contract.StatusFailure
			}
			return res[0].Status
		},
	}
}

// TestAPeerIsAnsweredAfterItsChangeWasTold: while another goroutine's change is
// held up by a listener, a peer's command or write that changed the server is not
// answered: its change is told first. A request that waited for [settleBound] is
// answered without it, and the node's own call, which a listener may make, does
// not wait.
func TestAPeerIsAnsweredAfterItsChangeWasTold(t *testing.T) {
	t.Parallel()
	for name := range (&settleRig{}).ways() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newSettleRig(t)
				go r.srv.SetOperationalStatus(t.Context(), 5)
				synctest.Wait()

				if got := r.ways()[name](t.Context(), contract.InternalSubject()); got != contract.StatusSuccess {
					t.Fatalf("the node's own call: %v", got)
				}
				start := time.Now()
				if got := r.ways()[name](t.Context(), settlePeer); got != contract.StatusSuccess {
					t.Fatalf("a peer's call: %v", got)
				}
				if waited := time.Since(start); waited != settleBound {
					t.Errorf("a peer's call waited %v for the blocked change, want %v", waited, settleBound)
				}

				answered := false
				go func() {
					if got := r.ways()[name](t.Context(), settlePeer); got != contract.StatusSuccess {
						t.Errorf("a peer's call: %v", got)
					}
					answered = true
				}()
				synctest.Wait()
				if answered || len(r.told) != 0 {
					t.Fatalf("answered %v with %v told, while the change before is held up", answered, r.told)
				}
				close(r.release)
				synctest.Wait()
				if !answered || len(r.told) < 2 {
					t.Errorf("answered %v with %v told after the listener returned", answered, r.told)
				}
			})
		})
	}
}

// TestAWaitingRequestGivesItsTurnUp: a request whose change is held up keeps its
// session's turn for [settleGrace] and then gives it up; one that must keep the
// turn stops waiting instead.
func TestAWaitingRequestGivesItsTurnUp(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keep         bool
		waits, holds time.Duration
	}{
		"left": {false, settleBound, settleGrace},
		"kept": {true, settleGrace, -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newSettleRig(t)
				defer close(r.release)
				go r.srv.SetOperationalStatus(t.Context(), 5)
				synctest.Wait()
				start, held := time.Now(), time.Duration(-1)
				ctx := sessionturn.With(t.Context(), func() { held = time.Since(start) })
				if tc.keep {
					ctx = sessionturn.Keep(ctx)
				}
				if got := r.ways()["Invoke"](ctx, settlePeer); got != contract.StatusSuccess {
					t.Fatalf("the command: %v", got)
				}
				if waited := time.Since(start); waited != tc.waits || held != tc.holds {
					t.Errorf("waited %v and gave the turn up after %v, want %v and %v", waited, held, tc.waits, tc.holds)
				}
			})
		})
	}
}

// TestARequestWaitsOnce: the commands and writes of one request share one bound.
func TestARequestWaitsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newSettleRig(t)
		defer close(r.release)
		go r.srv.SetOperationalStatus(t.Context(), 5)
		synctest.Wait()
		r.d = r.d.ForRequest()
		start := time.Now()
		for name, way := range r.ways() {
			if got := way(t.Context(), settlePeer); got != contract.StatusSuccess {
				t.Fatalf("%s: %v", name, got)
			}
		}
		if waited := time.Since(start); waited != settleBound {
			t.Errorf("three operations of one request waited %v, want %v", waited, settleBound)
		}
	})
}
