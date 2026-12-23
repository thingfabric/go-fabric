// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

// logReceiver is the BDX receiver on the controller's exchanges.
type logReceiver struct {
	mu  sync.Mutex
	got bytes.Buffer
	// session is the session of the transfer that began last.
	session *exchange.Session
	// onWrite, when set, runs before a block is taken.
	onWrite func()
	done    chan error
}

func (r *logReceiver) Write(p []byte) (int, error) {
	if r.onWrite != nil {
		r.onWrite()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got.Write(p)
}

func (*logReceiver) Close(error) error { return nil }

// serve takes the transfer the device opens with first.
func (r *logReceiver) serve(x *exchange.Exchange, first *exchange.Message) {
	r.mu.Lock()
	r.session = x.Session()
	r.mu.Unlock()
	init, err := bdx.DecodeInit(first.Payload)
	if err == nil {
		_, err = bdx.Serve(context.Background(), bdx.NewMessenger(exchange.NewBDXExchange(x), nil, 30*time.Second), bdx.ServeOptions{
			InitType: bdx.MessageSendInit, Init: init, TransferFileDesignator: bdx.FileDesignator("logs.txt"), Sink: r,
		})
	}
	r.done <- err
}

// retrieveLogs asks the device for its logs over BDX.
func retrieveLogs(t *testing.T, p *fabrictest.Pair) diaglogsdef.RetrieveLogsResponse {
	t.Helper()
	designator := "logs.txt"
	res, err := fabrictest.Invoke(parityCtx(t), p, 0, diaglogsdef.RetrieveLogsRequestRequest{
		Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolBdx, TransferFileDesignator: &designator,
	})
	if err != nil {
		t.Fatalf("RetrieveLogsRequest: %v", err)
	}
	resp, err := spec.DecodeStruct[diaglogsdef.RetrieveLogsResponse](res.Fields)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestLogsOverBDXOnAClientSession: a RetrieveLogsRequest for BDX on the
// session the device opened is answered Success and the logs follow on a new
// exchange of that session, as on a session the controller opened
// (TestLiveDiagnosticLogsBDX). A transfer whose session ends halfway ends
// with it: the next request, on a new session of the device, is not Busy and
// gets the whole log.
func TestLogsOverBDXOnAClientSession(t *testing.T) {
	site, p, ctlAddr := controllerOnClientSession(t)
	marker := strings.Repeat("0123456789abcdef", 32)
	for range 10 {
		node.RecordDiagnostic(p.Device.Node(), node.DiagnosticEvent{Kind: "test", Message: marker})
	}
	mgr := fabrictestseam.ControllerOf(p.Controller).Exchanges()

	cut := &logReceiver{done: make(chan error, 1)}
	var once sync.Once
	cut.onWrite = func() {
		once.Do(func() {
			cut.mu.Lock()
			s := cut.session
			cut.mu.Unlock()
			mgr.CloseSession(context.Background(), s)
		})
	}
	mgr.SetProtocolHandler(bdx.ProtocolID, cut.serve)
	if r := retrieveLogs(t, p); r.Status != diaglogsdef.StatusSuccess || len(r.LogContent) != 0 {
		t.Fatalf("answered %+v, want Success and the logs over BDX", r)
	}
	if err := <-cut.done; err == nil {
		t.Fatal("the transfer completed on a session that ended")
	}
	eventuallyNoClientSession(t, p.Device, ctlAddr)

	deviceConnects(t, site, p, ctlAddr)
	whole := &logReceiver{done: make(chan error, 1)}
	mgr.SetProtocolHandler(bdx.ProtocolID, whole.serve)
	if r := retrieveLogs(t, p); r.Status != diaglogsdef.StatusSuccess {
		t.Fatalf("after the session's end: %+v, want Success", r)
	}
	if err := <-whole.done; err != nil {
		t.Fatalf("receiver: %v", err)
	}
	if n := strings.Count(whole.got.String(), marker); n != 10 {
		t.Errorf("received %d of the 10 recorded events", n)
	}
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the device's server holds %d sessions: the test shows nothing", n)
	}
}

// heldSink holds the transfer at its first block until released.
type heldSink struct {
	bytes.Buffer
	once          sync.Once
	first, resume chan struct{}
}

func (s *heldSink) Write(p []byte) (int, error) {
	s.once.Do(func() { close(s.first); <-s.resume })
	return s.Buffer.Write(p)
}

func (*heldSink) Close(error) error { return nil }

// TestOTAProviderOnAClientSession: a requestor that queries the node's OTA
// provider on the session the node opened downloads the image on it, and a
// query it repeats there while the transfer runs is Busy and leaves the
// transfer alone: it is no restart. Mirrors matter.js
// packages/protocol/src/bdx/BdxProtocol.ts:166-187 (a BDX exchange of any
// secure session) and
// packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1826-1866
// (admitQuery) at effbe2151.
func TestOTAProviderOnAClientSession(t *testing.T) {
	image, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 2, SoftwareVersionString: "2", Payload: bytes.Repeat([]byte{0x5A, 0xA5}, 2500),
	})
	if err != nil {
		t.Fatal(err)
	}
	site, p, _ := controllerOnClientSession(t, func(cfg *node.Config) {
		cfg.OTAProvider = &node.OTAProviderConfig{
			ImageSource: &oneImage{img: mattercore.OTAImage{FileDesignator: bdx.FileDesignator("fff1-8001-v2.ota"), SoftwareVersion: 2, SoftwareVersionString: "2"}, bytes: image},
			GrantFabric: func(node.FabricInfo) bool { return true },
		}
	})
	ep := providerEndpoint(t, p.Device.Node())
	query := func() provdef.QueryImageResponse {
		t.Helper()
		res, err := fabrictest.Invoke(parityCtx(t), p, ep.ID, provdef.QueryImageRequest{
			VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: 1, ProtocolsSupported: []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous},
		})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := spec.DecodeStruct[provdef.QueryImageResponse](res.Fields)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	offer := query()
	if offer.Status != provdef.StatusUpdateAvailable {
		t.Fatalf("QueryImage: %+v", offer)
	}
	file, _, err := bdx.ParseBdxURI(*offer.ImageUri)
	if err != nil {
		t.Fatal(err)
	}

	sink := &heldSink{first: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- site.Run(parityCtx(t), func(ctx context.Context) error {
			live := fabrictestseam.PairOf(p).Peer().NewestSession()
			if live == nil {
				return errors.New("no session with the device")
			}
			x, err := fabrictestseam.ControllerOf(p.Controller).Exchanges().Initiate(live, bdx.ProtocolID, exchange.Options{})
			if err != nil {
				return err
			}
			defer x.Close()
			_, err = bdx.Receive(ctx, bdx.NewMessenger(exchange.NewBDXExchange(x), nil, 0), bdx.ReceiveOptions{TransferFileDesignator: file, Sink: sink})
			return err
		})
	}()
	select {
	case <-sink.first:
	case err := <-done:
		t.Fatalf("the download ended before its first block: %v", err)
	}
	if r := query(); r.Status != provdef.StatusBusy {
		t.Errorf("QueryImage during the transfer on the same session: %+v, want Busy", r)
	}
	close(sink.resume)
	if err := <-done; err != nil {
		t.Fatalf("the download: %v", err)
	}
	if got, _ := io.ReadAll(&sink.Buffer); !bytes.Equal(got, image) {
		t.Errorf("downloaded %d bytes, want the image's %d", len(got), len(image))
	}
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the device's server holds %d sessions: the test shows nothing", n)
	}
}
