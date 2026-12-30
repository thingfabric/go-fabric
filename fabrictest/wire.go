// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// The wire helpers: a test speaks to a commissioned pair's device over the
// wire through the pair's controller, one interaction per call, after
// matter.js's node-helpers.ts `interaction` namespace
// (packages/node/src/testing/node-helpers.ts: connect :381, write :392,
// read :411, invoke :438, subscribe :476). matter.js's helpers call the
// device's InteractionServer directly over a mock exchange; these send the
// messages over the site's network, so the device's whole receive path —
// session, MRP, the IM gates, the dispatcher, ACL — is in the test. Every
// helper runs under [Site.Run], so a fake site clock moves when the
// interaction waits on a timer. A status other than Success is returned
// as an *StatusError carrying the IM status (and the path, for
// an attribute or event).

// ErrNotCommissioned is returned by the wire helpers for a pair whose
// device is not commissioned.
var ErrNotCommissioned = errors.New("fabrictest: the pair is not commissioned")

// run runs fn under the pair's site's clock.
func run(ctx context.Context, p *Pair, fn func(ctx context.Context) error) error {
	if p == nil || (!p.Commissioned() && p.paseSession == nil) {
		return ErrNotCommissioned
	}
	return p.Controller.site.Run(ctx, fn)
}

// runFor is [run] for an fn with a result, returned as [runValue] returns
// it.
func runFor[T any](ctx context.Context, p *Pair, fn func(ctx context.Context) (T, error)) (T, error) {
	if p == nil || (!p.Commissioned() && p.paseSession == nil) {
		var zero T
		return zero, ErrNotCommissioned
	}
	return runValue(ctx, p.Controller.site, fn)
}

// connect returns the controller's interaction with the pair's device
// (internal/fabrictestseam.Pair.Connect),
// opening a CASE session first when the peer holds none —
// node-helpers.ts interaction.connect (:381), which creates a secure
// session on the node.
func connect(ctx context.Context, p *Pair) (*interaction.Interaction, error) {
	err := run(ctx, p, func(ctx context.Context) error {
		if p.peer == nil || p.peer.HasSession() {
			return nil
		}
		_, err := p.peer.Connect(ctx, peer.ConnectOptions{})
		return err
	})
	if err != nil {
		return nil, err
	}
	return p.interaction, nil
}

// Read reads one attribute and returns its data — node-helpers.ts
// interaction.read (:411), which returns the first attribute data's
// payload. The read is fabric-filtered. An attribute status in place of
// the data is an *StatusError with the path.
func Read(ctx context.Context, p *Pair, path client.AttributePath) (client.AttributeData, error) {
	r, err := ReadWith(ctx, p, client.ReadRequest{Attributes: []client.AttributePath{path}})
	if err != nil {
		return client.AttributeData{}, err
	}
	for _, st := range r.Statuses {
		if st.Status != contract.StatusSuccess {
			at := st.Path
			return client.AttributeData{}, &client.StatusError{Status: st.Status, ClusterStatus: st.ClusterStatus, Path: &at, Received: true}
		}
	}
	if len(r.Attributes) == 0 {
		return client.AttributeData{}, &client.StatusError{Status: contract.StatusUnsupportedAttribute, Path: &path}
	}
	return r.Attributes[0], nil
}

// ReadWith runs one read request — attribute and event paths, wildcards
// and filters — and returns the whole report.
func ReadWith(ctx context.Context, p *Pair, req client.ReadRequest) (*client.Report, error) {
	return runFor(ctx, p, func(ctx context.Context) (*client.Report, error) {
		return p.interaction.Read(ctx, req)
	})
}

// ReadCluster reads every attribute of one cluster of an endpoint and
// returns its values — the input of the generated <cluster>def.StateFrom,
// the controller's typed read of the State the device's typed server
// holds:
//
//	v, err := fabrictest.ReadCluster(ctx, pair, 1, onoffdef.ClusterID)
//	state, absent := onoffdef.StateFrom(v)
//
// The read is fabric-filtered. The path is a wildcard over the attributes,
// so a cluster the endpoint does not serve answers nothing (a wildcard's
// expansion leaves out the paths that do not exist): the values are empty and StateFrom reports every attribute
// absent. A status the device does send is an *StatusError with its path.
func ReadCluster(ctx context.Context, p *Pair, endpoint datatype.EndpointNumber, cluster datatype.ClusterID) (spec.AttributeValues, error) {
	path := client.ClusterAt(endpoint, cluster)
	r, err := ReadWith(ctx, p, client.ReadRequest{Attributes: []client.AttributePath{path}})
	if err != nil {
		return spec.AttributeValues{}, err
	}
	for _, st := range r.Statuses {
		if st.Status != contract.StatusSuccess {
			at := st.Path
			return spec.AttributeValues{}, &client.StatusError{Status: st.Status, ClusterStatus: st.ClusterStatus, Path: &at, Received: true}
		}
	}
	return r.Values(endpoint, cluster), nil
}

// Events reads the events of paths and returns them in report order. An
// event status other than Success is an *StatusError; its Path
// is nil, the event path is in the error's text.
func Events(ctx context.Context, p *Pair, paths ...client.EventPath) ([]client.EventData, error) {
	r, err := ReadWith(ctx, p, client.ReadRequest{Events: paths})
	if err != nil {
		return nil, err
	}
	for _, st := range r.EventStatuses {
		if st.Status != contract.StatusSuccess {
			return r.Events, &eventStatusError{StatusError: client.StatusError{Status: st.Status, ClusterStatus: st.ClusterStatus, Received: true}, path: st.Path}
		}
	}
	return r.Events, nil
}

// eventStatusError is an event path's status.
type eventStatusError struct {
	client.StatusError
	path client.EventPath
}

func (e *eventStatusError) Error() string {
	return e.StatusError.Error() + " for event " + eventPathString(e.path)
}

// Unwrap lets errors.As find the *StatusError.
func (e *eventStatusError) Unwrap() error { return &e.StatusError }

// Write writes one attribute — node-helpers.ts interaction.write (:392), a
// single-item write request. The path's status other than Success is an
// *StatusError with the path.
func Write(ctx context.Context, p *Pair, path client.AttributePath, value spec.Encodable) error {
	return write(ctx, p, path, value, client.WriteOptions{})
}

// WriteTimed is [Write] as a timed write: a TimedRequest first.
func WriteTimed(ctx context.Context, p *Pair, path client.AttributePath, value spec.Encodable) error {
	return write(ctx, p, path, value, client.WriteOptions{Timed: true})
}

func write(ctx context.Context, p *Pair, path client.AttributePath, value spec.Encodable, opts client.WriteOptions) error {
	return run(ctx, p, func(ctx context.Context) error {
		res, err := p.interaction.Write(ctx, []client.WriteRequest{{Path: path, Value: value}}, opts)
		if err != nil {
			return err
		}
		return res.Err()
	})
}

// Invoke invokes one command and returns the device's answer —
// node-helpers.ts interaction.invoke (:438), which hands the first invoke
// response to its responder. fields is the request payload, nil for an
// empty one; a command status other than Success is an
// *StatusError.
func Invoke(ctx context.Context, p *Pair, ep datatype.EndpointNumber, req spec.RequestPayload) (client.Result, error) {
	return invoke(ctx, p, ep, req, client.InvokeOptions{})
}

// InvokeUntimed is [Invoke] sent untimed even for a command whose model is
// timed-required — interaction.invoke with options.timed false
// (Invoke.ts:140-143), the request a device answers
// NEEDS_TIMED_INTERACTION.
func InvokeUntimed(ctx context.Context, p *Pair, ep datatype.EndpointNumber, req spec.RequestPayload) (client.Result, error) {
	return invoke(ctx, p, ep, req, client.InvokeOptions{TimedOff: true})
}

// InvokeTimed is [Invoke] as a timed invoke — interaction.invoke with
// options.timed (node-helpers.ts:443-458).
func InvokeTimed(ctx context.Context, p *Pair, ep datatype.EndpointNumber, req spec.RequestPayload) (client.Result, error) {
	return invoke(ctx, p, ep, req, client.InvokeOptions{Timed: true})
}

func invoke(ctx context.Context, p *Pair, ep datatype.EndpointNumber, req spec.RequestPayload, opts client.InvokeOptions) (client.Result, error) {
	return runFor(ctx, p, func(ctx context.Context) (client.Result, error) {
		return p.interaction.Invoke(ctx, ep, req, opts)
	})
}

// Subscribe subscribes and returns once the device has answered with its
// priming report and SubscribeResponse — node-helpers.ts
// interaction.subscribe (:476). The reports that follow arrive through
// req.Updated as the site's clock reaches the subscription's intervals.
func Subscribe(ctx context.Context, p *Pair, req client.SubscribeRequest) (*client.Subscription, error) {
	return runFor(ctx, p, func(ctx context.Context) (*client.Subscription, error) {
		return p.interaction.Subscribe(ctx, req)
	})
}

func eventPathString(p client.EventPath) string {
	return fmt.Sprintf("%d/0x%04X/0x%02X", p.Endpoint, p.Cluster, p.Event)
}
