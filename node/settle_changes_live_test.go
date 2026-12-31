// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// settlingCover says when a request begins to wait for its change to be told.
type settlingCover struct {
	*cover.WindowCoveringServer
	waits chan struct{}
	once  *sync.Once
}

func (c settlingCover) SettleChanges(ctx context.Context) {
	c.once.Do(func() { close(c.waits) })
	c.WindowCoveringServer.SettleChanges(ctx)
}

// TestAListenerMayReassembleWhileARequestWaits: a host's change of a covering is
// heard by a listener that adds an endpoint to the running node, while a
// controller's command on the same covering waits for its own change to be told.
// Neither waits for the other: the endpoint is added, then the command answered,
// and the cluster's version has advanced once for the host's change and once for
// all the command changed.
func TestAListenerMayReassembleWhileARequestWaits(t *testing.T) {
	t.Parallel()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	held := settlingCover{srv, make(chan struct{}), new(sync.Once)}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("cover", device.WindowCoveringID, held)},
	}})
	ep, ok := p.Device.EndpointOf("cover")
	if !ok {
		t.Fatal("the covering has no endpoint")
	}
	ctx := observeContext(t)
	version := func() datatype.DataVersion {
		t.Helper()
		got, err := fabrictest.Read(ctx, p, client.AttributeAt(ep, wcdef.ClusterID, wcdef.AttrOperationalStatus))
		if err != nil || got.DataVersion == nil {
			t.Fatalf("read the data version: %+v, %v", got, err)
		}
		return *got.DataVersion
	}
	before := version()
	listening := make(chan struct{})
	added := make(chan error, 1)
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if _, ok := c.Value(wcdef.AttrOperationalStatus); !ok {
			return
		}
		close(listening)
		select {
		case <-held.waits:
		case <-ctx.Done():
		}
		added <- p.Device.Node().Aggregator().Add(ctx, fabrictest.Endpoint("lamp", device.OnOffLightID))
	})()
	var host sync.WaitGroup
	host.Go(func() { srv.SetOperationalStatus(ctx, 5) })
	<-listening
	if _, err := fabrictest.Invoke(ctx, p, ep, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 4000}); err != nil {
		t.Errorf("the command: %v", err)
	}
	host.Wait()
	select {
	case err := <-added:
		if err != nil {
			t.Errorf("the listener's Add: %v", err)
		}
	default:
		t.Error("the command was answered before the listener returned")
	}
	if _, ok := p.Device.EndpointOf("lamp"); !ok {
		t.Error("the endpoint the listener added is not served")
	}
	if d := version() - before; d != 2 {
		t.Errorf("the version advanced %d times, want once for the host's change and once for the command's", d)
	}
}

// blockedCover is a commissioned node with a covering and a lamp. The covering's
// first listener runs listen for a change of OperationalStatus, which hostChange
// makes on a goroutine of its own and waits for.
type blockedCover struct {
	pair        *fabrictest.Pair
	cover       settlingCover
	lamp        *onoff.Server
	coverEp     datatype.EndpointNumber
	lampEp      datatype.EndpointNumber
	lampChanged chan struct{}
}

func newBlockedCover(t *testing.T, listen func(ctx context.Context, b *blockedCover)) *blockedCover {
	t.Helper()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	lamp, err := onoff.New(onoff.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	b := &blockedCover{cover: settlingCover{srv, make(chan struct{}), new(sync.Once)}, lamp: lamp, lampChanged: make(chan struct{}, 8)}
	b.pair = fabrictest.NewSite(t, fabrictest.Options{}).CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{
			fabrictest.Endpoint("cover", device.WindowCoveringID, b.cover), fabrictest.Endpoint("lamp", device.OnOffLightID, lamp),
		},
		Configure: func(cfg *node.Config) { cfg.Limits.MaxPathsPerInvoke = 2 },
	}})
	b.coverEp, _ = b.pair.Device.EndpointOf("cover")
	b.lampEp, _ = b.pair.Device.EndpointOf("lamp")
	t.Cleanup(lamp.OnAttributeChange(func(context.Context, contract.Change) { b.lampChanged <- struct{}{} }))
	t.Cleanup(srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		if _, ok := c.Value(wcdef.AttrOperationalStatus); ok {
			listen(ctx, b)
		}
	}))
	return b
}

// hostChange makes the change the listener holds up; the returned function waits
// for it.
func (b *blockedCover) hostChange(ctx context.Context) (wait func()) {
	var host sync.WaitGroup
	host.Go(func() { b.cover.SetOperationalStatus(ctx, 5) })
	return host.Wait
}

// TestAListenerMayWaitForTheSessionOfARequest: a listener waits for what the next
// message of a session does, while a command of that session waits for the
// listener. The command gives the session's turn up, so the message is handled.
func TestAListenerMayWaitForTheSessionOfARequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(observeContext(t), 15*time.Second)
	defer cancel()
	listening := make(chan struct{})
	b := newBlockedCover(t, func(_ context.Context, b *blockedCover) {
		close(listening)
		select {
		case <-b.lampChanged:
		case <-ctx.Done():
			t.Error("the session's next message was not handled while the listener waited for it")
		}
	})
	wait := b.hostChange(ctx)
	<-listening
	var command sync.WaitGroup
	command.Go(func() {
		if _, err := fabrictest.Invoke(ctx, b.pair, b.coverEp, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 4000}); err != nil {
			t.Errorf("the command that waits: %v", err)
		}
	})
	<-b.cover.waits
	if _, err := fabrictest.Invoke(ctx, b.pair, b.lampEp, onoffdef.OnRequest{}); err != nil {
		t.Errorf("the next message: %v", err)
	}
	command.Wait()
	wait()
}

// TestAListenerMayCommandItsServerOverTheWire: a listener sends the server that
// tells it a command through a controller, and waits for the answer. The answer
// comes once the command waited as long as a request may, ahead of the telling of
// its change, which follows.
func TestAListenerMayCommandItsServerOverTheWire(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(observeContext(t), 15*time.Second)
	defer cancel()
	b := newBlockedCover(t, func(_ context.Context, b *blockedCover) {
		if _, err := fabrictest.Invoke(ctx, b.pair, b.coverEp, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 4000}); err != nil {
			t.Errorf("the listener's command: %v", err)
		}
	})
	told := make(chan struct{})
	defer b.cover.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if v, _ := c.Value(wcdef.AttrTargetPositionLiftPercent100ths); v == uint16(4000) {
			close(told)
		}
	})()
	b.hostChange(ctx)()
	select {
	case <-told:
	case <-ctx.Done():
		t.Error("the command's change was not told after the listener returned")
	}
}

// TestABatchGoesOnBesideTheNextMessage: the first command of a batch waits for a
// blocked listener. The session's next message is answered meanwhile, on the
// state before the batch's second command; once the listener returned the batch
// runs on, and answers each command.
func TestABatchGoesOnBesideTheNextMessage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(observeContext(t), 15*time.Second)
	defer cancel()
	listening, release := make(chan struct{}), make(chan struct{})
	b := newBlockedCover(t, func(context.Context, *blockedCover) {
		close(listening)
		<-release
	})
	wait := b.hostChange(ctx)
	<-listening
	var batch sync.WaitGroup
	batch.Go(func() {
		results, err := fabrictestseam.PairOf(b.pair).Interaction().InvokeBatch(ctx, []interaction.CommandRequest{
			{Endpoint: b.coverEp, Request: wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 4000}},
			{Endpoint: b.lampEp, Request: onoffdef.OnRequest{}},
		}, 2, interaction.InvokeOptions{})
		if err != nil || len(results) != 2 || results[0].Err != nil || results[1].Err != nil {
			t.Errorf("the batch: %+v, %v", results, err)
		}
	})
	<-b.cover.waits
	_, err := fabrictest.Read(ctx, b.pair, client.AttributeAt(b.lampEp, onoffdef.ClusterID, onoffdef.AttrOnOff))
	if err != nil {
		t.Errorf("the next message: %v", err)
	}
	if b.lamp.OnOff() {
		t.Error("the lamp is on: the batch did not wait for the listener")
	}
	close(release)
	batch.Wait()
	wait()
	if !b.lamp.OnOff() {
		t.Error("the batch's second command did not run")
	}
}
