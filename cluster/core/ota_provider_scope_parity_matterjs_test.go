// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The provider lets a requestor read only the image it offered: matter.js
// packages/node/test/behaviors/ota/OtaTest.ts "refuses a requestor that …
// after an offer" and "downloads the offered image to two requestors at
// the same time" (at effbe2151), ported by meaning. The offer registers
// the peer for the offered file and ReceiveInit only
// (OtaSoftwareUpdateProviderServer.ts:252-307 at effbe2151).

// otaRequestorTransfer runs a whole BDX transfer of the requestor peer on
// a new exchange against the provider's responder.
func otaRequestorTransfer(t *testing.T, f *otaFixture, peer bdx.Peer, upload bool, fd bdx.FileDesignator, sink *bytes.Buffer) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, resp := newOTAPipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		first, err := resp.Receive(ctx)
		if err == nil {
			f.bdx.HandleExchange(ctx, peer, first, resp)
		}
	}()
	defer func() { <-done }()
	m := bdx.NewMessenger(req, nil, 5*time.Second)
	if upload {
		local := bytes.Repeat([]byte{0x55}, 1024)
		n := uint64(len(local))
		_, err := bdx.Send(ctx, m, bdx.SendOptions{TransferFileDesignator: fd, Data: bytes.NewReader(local), Length: &n})
		return err
	}
	_, err := bdx.Receive(ctx, m, bdx.ReceiveOptions{TransferFileDesignator: fd, Sink: &bufferSink{b: sink}, PreferredDriverModes: []bdx.DriverMode{bdx.ReceiverDrive}})
	return err
}

type bufferSink struct{ b *bytes.Buffer }

func (s *bufferSink) Write(p []byte) (int, error) { return s.b.Write(p) }
func (s *bufferSink) Close(error) error           { return nil }

func TestOTAProviderRefusesARequestorAfterAnOfferParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what       string
		upload     bool
		designator func(offered string) string
		status     bdx.StatusCode
	}{
		{"sends the offered image into the update storage", true, func(o string) string { return o }, bdx.StatusUnexpectedMessage},
		{"sends a new file into the update storage", true, func(string) string { return "ota/injected" }, bdx.StatusUnexpectedMessage},
		{"reads a stored image it was not offered", false, func(string) string { return "ota/fff1-8001-v3.ota" }, bdx.StatusFileDesignatorUnknown},
	} {
		t.Run("refuses a requestor that "+tc.what+" after an offer", func(t *testing.T) {
			t.Parallel()
			f := newOTAFixture(t, nil)
			notOffered := bytes.Repeat([]byte{0x77}, 500)
			f.src.stored = map[string][]byte{"fff1-8001-v3.ota": notOffered}
			r := f.query(t, 7, bdxQuery())
			if r.Status != provdef.StatusUpdateAvailable || r.ImageUri == nil {
				t.Fatalf("response %+v", r)
			}
			offered, _, err := bdx.ParseBdxURI(*r.ImageUri)
			if err != nil {
				t.Fatal(err)
			}
			peer := bdx.Peer{FabricIndex: datatype.FabricIndex(otaTestFabric), NodeID: datatype.NodeID(otaTestPeerNode), SessionID: 7}
			var got bytes.Buffer
			err = otaRequestorTransfer(t, f, peer, tc.upload, bdx.FileDesignator(tc.designator(string(offered))), &got)
			var se *bdx.StatusResponseError
			if !errors.As(err, &se) || se.ProtocolStatus != tc.status {
				t.Fatalf("transfer ended with %v, want the provider's %s", err, tc.status)
			}
			if got.Len() != 0 {
				t.Fatalf("the requestor received %d bytes", got.Len())
			}
			// The requestor's own download of the offered image still works.
			got.Reset()
			if err := otaRequestorTransfer(t, f, peer, false, offered, &got); err != nil {
				t.Fatalf("the offered image: %v", err)
			}
			if !bytes.Equal(got.Bytes(), f.src.bytes) {
				t.Fatalf("the offered image arrived as %d bytes", got.Len())
			}
		})
	}
}

// Characterization test in matter.js.
func TestOTAProviderDownloadsTheOfferedImageToTwoRequestorsAtTheSameTimeParity(t *testing.T) {
	t.Parallel()
	f := newOTAFixture(t, nil)
	const otherNode = otaTestPeerNode + 1
	first := f.query(t, 7, bdxQuery())
	otherCtx := WithInvokeSessionID(contract.WithSubject(context.Background(), contract.Subject{
		AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(otaTestFabric), NodeID: datatype.NodeID(otherNode),
	}), 9)
	resp, err := f.p.MatterInvoke(otherCtx, provdef.CmdQueryImage, bdxQuery())
	if err != nil {
		t.Fatal(err)
	}
	second, ok := resp.(provdef.QueryImageResponse)
	if !ok || first.ImageUri == nil || second.ImageUri == nil {
		t.Fatalf("responses %+v %+v", first, resp)
	}
	var mu sync.Mutex
	running, maxRunning := 0, 0
	release := make(chan struct{})
	off := f.bdx.OnSessionStarted(func(_ context.Context, s *bdx.ServerSession, _ string) {
		mu.Lock()
		running++
		maxRunning = max(maxRunning, running)
		if running == 2 {
			close(release)
		}
		mu.Unlock()
		s.OnProgress(func(context.Context, uint64, *uint64) { <-release })
		s.OnFinished(func(context.Context, uint64) {
			mu.Lock()
			running--
			mu.Unlock()
		})
	})
	defer off()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	bufs := make([]bytes.Buffer, 2)
	for i, p := range []struct {
		node    uint64
		session datatype.SessionID
		uri     string
	}{{otaTestPeerNode, 7, *first.ImageUri}, {otherNode, 9, *second.ImageUri}} {
		fd, _, err := bdx.ParseBdxURI(p.uri)
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			errs[i] = otaRequestorTransfer(t, f, bdx.Peer{FabricIndex: datatype.FabricIndex(otaTestFabric), NodeID: datatype.NodeID(p.node), SessionID: p.session}, false, fd, &bufs[i])
		})
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || !bytes.Equal(bufs[i].Bytes(), f.src.bytes) {
			t.Fatalf("requestor %d: %v, %d bytes", i, errs[i], bufs[i].Len())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if maxRunning != 2 {
		t.Fatalf("at most %d transfers ran at once, want 2", maxRunning)
	}
}
